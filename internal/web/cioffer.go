package web

// "Add agents › CI", its last step (#259; UI design "Setup in the fewest
// steps", section 4, "CI agents in one pull request", with the planner's
// option A of 2026-11-11): Mergepace writes nothing, so when an admin
// presses "Open the file on GitHub" it saves an offer (store.CIOffer): the
// file it made and the launchers to add. Once the file and the
// .mergepace.yml line that turns the start event on have both landed on
// the default branch, Mergepace checks again that this person is still an
// admin and that the merged file is the one it made, then adds the
// launchers on their behalf, recording them as who added them. Otherwise
// Setup shows "Add the connection" for an admin.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/launcher/startevent"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
)

// CIOfferStore keeps the "Add agents › CI" offers, one per repository and
// workflow file (#1623). *store.DB is one; the offers are off with a
// launcher store that isn't.
type CIOfferStore interface {
	SaveCIOffer(ctx context.Context, o store.CIOffer) error
	// CIOffersOf is the repository's offers, oldest first.
	CIOffersOf(ctx context.Context, repo string) ([]store.CIOffer, error)
	// TakeCIOffer deletes the offer for workflow made at created; only one
	// caller (on any server copy) gets true, and only that one adds the
	// launchers.
	TakeCIOffer(ctx context.Context, repo, workflow string, created time.Time) (bool, error)
	SetCIOfferFailed(ctx context.Context, repo, workflow string, created time.Time, why string) (bool, error)
}

// keyCILauncher is the Setup row an offer that couldn't be added by
// itself shows: "Add the connection".
const keyCILauncher = "ci_launcher"

// ciProblemExpired is that row's Problem for an offer too old to add:
// its one action opens the launcher file again (Agents, In my CI).
const ciProblemExpired = "expired"

// ciProblemPasses is that row's Problem for an offer that failed for a
// reason that passes (ciWhyPasses): Mergepace checks it again by itself.
const ciProblemPasses = "try_again"

// The Setup buttons of that row.
const (
	setupAddLauncher  = "add-launcher"
	setupDropLauncher = "drop-launcher"
)

// ciOffers is the offer store, or nil when an offer couldn't be checked
// and added here: no database or no sealing key, a store that keeps no
// offers, or no way to read the repository's files and Setup checks (a
// server without the GitHub App). Then the Agents step says how to add
// the launcher by hand.
func (s *Server) ciOffers() CIOfferStore {
	if s.RepoFiles == nil || s.Setup == nil {
		return nil
	}
	return s.ciOfferStore()
}

// ciOfferStore is the offer store whether or not offers can be checked
// here, for dropping one left from before (Stop using).
func (s *Server) ciOfferStore() CIOfferStore {
	if s.Launch.Store == nil || s.Launch.Sealer == nil {
		return nil
	}
	o, _ := s.Launch.Store.(CIOfferStore)
	return o
}

// fileSHA is the hex SHA-256 of a workflow file.
func fileSHA(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// ciFileOpen is POST /r/{owner}/{name}/agents/ci-file, the "Open the file
// on GitHub" button: for an admin (asked fresh), it makes the file again
// from the form, saves the offer, and goes on to the file on the code
// host's new-file page. Anything that stops it leads back to the step,
// which says what to change.
func (s *Server) ciFileOpen(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Open In my CI on Agents.", http.StatusForbidden)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Something was missing in what you sent. Go back to Agents and press Open the file again.", http.StatusBadRequest)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	q := url.Values{"where": {whereCI}, "ci_agent": {r.PostForm.Get("ci_agent")},
		"ci_command": {r.PostForm.Get("ci_command")}, "ci_key": {r.PostForm.Get("ci_key")},
		"ci_model": {r.PostForm.Get("ci_model")}, "ci_file": {r.PostForm.Get("ci_file")}, "ci_tier": ciTiers(r.PostForm["ci_tier"])}
	// The roles and tiers the page had go back as an Add link's role and
	// tier, which the step reads (one role only: with both, the plan's
	// defaults stay).
	if roles := ciRoles(r.PostForm["ci_role"]); len(roles) == 1 {
		q.Set("role", roles[0])
		for _, t := range ciTiers(r.PostForm["ci_tier"]) {
			q.Add("tier", t)
		}
	}
	may, problem := s.mayEdit(r.Context(), r, repo)
	switch {
	case problem != "":
		s.ciFileFail(w, r, repo, q, false, problem, http.StatusServiceUnavailable)
		return
	case !may:
		s.ciFileFail(w, r, repo, q, false, "Adding a CI connection needs admin access to "+repo+". Ask an admin to do it.", http.StatusForbidden)
		return
	}
	back := repoPath(repo) + "/agents?" + q.Encode() + "#ci-steps"
	a := &addAgentsData{}
	_, a.CIAgents = agentChoices(agentsOff(r.Context(), s))
	s.ciFile(r.Context(), repo, q, a)
	v := a.CI
	if v.NoServer || v.Err != "" || v.File == "" || v.FileLink == "" && !v.CanPR {
		// The step says what to change.
		if s.ciCardHX(w, r, repo, q, true, "") {
			return
		}
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	roles, tiers := ciRoles(r.PostForm["ci_role"]), ciTiers(r.PostForm["ci_tier"])
	offers := s.ciOffers()
	if offers == nil || len(roles) == 0 {
		// Nothing to add the launcher with later: the file still opens,
		// and the step says how to add it by hand.
		s.ciFileOpened(w, r, repo, q, v)
		return
	}
	ref, ok := s.repoRef(r.Context(), repo)
	if !ok {
		w.Header().Set("Retry-After", "60")
		s.ciFileFail(w, r, repo, q, true, errRepoIDNow, http.StatusServiceUnavailable)
		return
	}
	login, id := s.userID(r)
	o := store.CIOffer{Repo: repo, RepoHost: ref.Host, RepoID: ref.ID, Login: login, AccountID: id, Workflow: v.FileName,
		FileSHA: fileSHA([]byte(v.File)), BaseSHA: s.ciBaseSHA(r.Context(), repo, v.FileName), Roles: roles, Tiers: tiers, Created: s.Now().UTC()}
	if err := offers.SaveCIOffer(r.Context(), o); err != nil {
		s.Log.Warn("ci launcher: saving the offer", "repo", repo, "err", err)
		s.ciFileFail(w, r, repo, q, true, tryAgainText("Couldn't save that Mergepace should add the connection", "Nothing was opened"), http.StatusServiceUnavailable)
		return
	}
	s.ciOffersOf(r.Context(), offers, repo) // the Setup badge, with this file's offer waiting again
	s.Log.Info("ci launcher: offered", "repo", repo, "file", v.FileName, "by", login, "roles", strings.Join(roles, ","), "tiers", strings.Join(tiers, ","))
	s.ciFileOpened(w, r, repo, q, v)
}

// ciFileOpened takes the person to the file: with the Workflows permission
// (v.CanPR) to the pull request Mergepace opens with it, or to the one
// already open (#3025); otherwise to the code host's pre-filled editor.
func (s *Server) ciFileOpened(w http.ResponseWriter, r *http.Request, repo string, q url.Values, v *ciFileView) {
	if !v.CanPR {
		s.ciFileGo(w, r, v.FileLink)
		return
	}
	opened, err := s.openRepoChange(r.Context(), repo, ciWorkflowChange(v.File, v.FileName), s.user(r))
	if err != nil {
		problem := err.Error()
		var stop *changeStop
		if errors.As(err, &stop) && stop.Why == changeNoWrite {
			problem = ciWorkflowNoWrite
		}
		s.ciFileFail(w, r, repo, q, true, problem, http.StatusBadGateway)
		return
	}
	if opened.Same || !strings.HasPrefix(opened.URL, "https://") && !strings.HasPrefix(opened.URL, "http://") {
		// Already on the default branch: the step is done on the next read.
		s.ciFileGo(w, r, repoPath(repo)+"/agents?"+q.Encode()+"#ci-steps")
		return
	}
	s.ciFileGo(w, r, opened.URL)
}

// ciFileGo sends the browser on to the file on the code host: an htmx
// press with HX-Redirect (200), so the whole tab goes there as without
// script, rather than htmx following the redirect itself.
func (s *Server) ciFileGo(w http.ResponseWriter, r *http.Request, to string) {
	if isHX(r) {
		w.Header().Set("HX-Redirect", to)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// ciFileFail answers an Open the file press that stopped: over htmx the
// "In my CI" card, with problem at its top (steps only for an admin);
// otherwise as http.Error, with code.
func (s *Server) ciFileFail(w http.ResponseWriter, r *http.Request, repo string, q url.Values, admin bool, problem string, code int) {
	if s.ciCardHX(w, r, repo, q, admin, problem) {
		return
	}
	http.Error(w, problem, code)
}

// ciCardHX answers an htmx press on Open the file with the "cicard" block:
// for an admin, the steps as the form's choices (q, and the roles and
// tiers it was sent with) leave them, read again, and problem at its top.
// It reports false, and writes nothing, for any other request.
func (s *Server) ciCardHX(w http.ResponseWriter, r *http.Request, repo string, q url.Values, admin bool, problem string) bool {
	if !isHX(r) {
		return false
	}
	d := pageData{Repo: repo, Tab: tabAgents, HXProblem: problem}
	if admin {
		a := &d.Add
		a.Agents, a.CIAgents = agentChoices(agentsOff(r.Context(), s))
		roles := ciRoles(r.PostForm["ci_role"])
		a.Where, a.Tiers = whereCI, ciTiers(r.PostForm["ci_tier"])
		a.Builder, a.Reviewer = slices.Contains(roles, string(launcher.RoleBuilder)), slices.Contains(roles, string(launcher.RoleReviewer))
		if docs := s.docsOutside(); docs != "" {
			a.CIDocs, a.CIStartDocs = docs+"/launchers/github-actions.md", docs+"/launchers/start-event.md"
		}
		s.ciFile(r.Context(), repo, q, a)
	}
	return s.renderHX(w, r, "agents", "cicard", d)
}

// ciBaseSHA is the SHA-256 of the workflow file named workflow already on
// repo's default branch ("" when there's none, or it couldn't be read).
// While that file is still there, the offer waits for the new one to
// merge. "" is the strict answer: any other file then fails the offer.
func (s *Server) ciBaseSHA(ctx context.Context, repo, workflow string) string {
	if s.RepoFiles == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	owner, name, _ := strings.Cut(repo, "/")
	_, head, err := s.RepoFiles.DefaultHead(ctx, owner, name)
	if err != nil {
		return ""
	}
	b, found, err := s.RepoFiles.ReadFile(ctx, owner, name, head, workflowPathOf(workflow))
	if err != nil || !found {
		return ""
	}
	return fileSHA(b)
}

// ciRoles are the roles picked on the form, known ones only, each once,
// builder first.
func ciRoles(in []string) []string {
	var out []string
	for _, r := range []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer} {
		if slices.Contains(in, string(r)) {
			out = append(out, string(r))
		}
	}
	return out
}

// ciTiers are the tiers picked on the form, known ones only, each once, in
// the agents' order; standard when none.
func ciTiers(in []string) []string {
	var out []string
	for _, t := range agentpkg.Tiers {
		if slices.Contains(in, t) {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		out = []string{launcher.TierOf(launcher.Launcher{})}
	}
	return out
}

// ciOfferChecks keeps one check of each repository's offer at a time on
// this server copy, the default branch's head each last looked at, so
// page views don't read the same files again, and which repositories' offers
// were last seen failed ("Add the connection" on Setup), so the Setup badge
// counts that row without a database read per repository.
type ciOfferChecks struct {
	mu sync.Mutex
	// running is closed when repo's running check ends.
	running map[string]chan struct{}
	// head and failed are kept per organization (listcache.LRU): when full,
	// the busiest organization gives up its oldest entry, never another's.
	head   *listcache.LRU[string, string]
	failed *listcache.LRU[string, bool]
}

// maxCIHeads caps the heads and failed offers kept (each cache on its own);
// past it the busiest organization's oldest goes (it costs one more read at
// most, or the badge leaves the row out until the offer is read again).
const maxCIHeads = 5000

// headMap and failedMap make the caches on first use (c.mu held).
func (c *ciOfferChecks) headMap() *listcache.LRU[string, string] {
	if c.head == nil {
		c.head = listcache.NewLRU[string, string](maxCIHeads, maxCIHeads, ownerOf)
	}
	return c.head
}

func (c *ciOfferChecks) failedMap() *listcache.LRU[string, bool] {
	if c.failed == nil {
		c.failed = listcache.NewLRU[string, bool](maxCIHeads, maxCIHeads, ownerOf)
	}
	return c.failed
}

// setFailed records whether repo's offer was just seen failed.
func (c *ciOfferChecks) setFailed(repo string, failed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := strings.ToLower(repo)
	if !failed {
		c.failedMap().Delete(k)
		return
	}
	c.failedMap().Put(k, true)
}

// isFailed says whether repo's offer was last seen failed on this copy.
func (c *ciOfferChecks) isFailed(repo string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	failed, _ := c.failedMap().Get(strings.ToLower(repo))
	return failed
}

// start marks repo's check as running unless it already is, or head (when
// given) was already looked at.
func (c *ciOfferChecks) start(repo, head string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := strings.ToLower(repo)
	if c.running[k] != nil || (head != "" && c.lastHeadLocked(k) == head) {
		return false
	}
	if c.running == nil {
		c.running = map[string]chan struct{}{}
	}
	c.running[k] = make(chan struct{})
	return true
}

// wait waits until repo's running check on this copy ends, at most limit
// (or until ctx ends); false when it was still running then.
func (c *ciOfferChecks) wait(ctx context.Context, repo string, limit time.Duration) bool {
	c.mu.Lock()
	ch := c.running[strings.ToLower(repo)]
	c.mu.Unlock()
	if ch == nil {
		return true
	}
	t := time.NewTimer(limit)
	defer t.Stop()
	select {
	case <-ch:
		return true
	case <-t.C:
	case <-ctx.Done():
	}
	return false
}

// lookedAt says whether repo's check last looked at head.
func (c *ciOfferChecks) lookedAt(repo, head string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return head != "" && c.lastHeadLocked(strings.ToLower(repo)) == head
}

// lastHead is the head repo's check last looked at ("" when none), so a
// look at the Setup page can pass it and not cost a read again.
func (c *ciOfferChecks) lastHead(repo string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastHeadLocked(strings.ToLower(repo))
}

func (c *ciOfferChecks) lastHeadLocked(k string) string {
	h, _ := c.headMap().Get(k)
	return h
}

// noteHead records that repo's check looked at head.
func (c *ciOfferChecks) noteHead(repo, head string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.noteHeadLocked(strings.ToLower(repo), head)
}

func (c *ciOfferChecks) noteHeadLocked(k, head string) {
	if head == "" {
		return
	}
	c.headMap().Put(k, head)
}

func (c *ciOfferChecks) done(repo, head string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := strings.ToLower(repo)
	if ch := c.running[k]; ch != nil {
		close(ch)
		delete(c.running, k)
	}
	c.noteHeadLocked(k, head)
}

// ciOfferAfterPush checks repo's offer after a push to its default branch
// that touched a workflow file or .mergepace.yml.
func (s *Server) ciOfferAfterPush(repo string, changed []webhookCommit) {
	if s.ciOffers() == nil {
		return
	}
	touched := slices.ContainsFunc(changed, func(c webhookCommit) bool {
		hit := func(f string) bool { return f == config.FileName || strings.HasPrefix(f, ".github/workflows/") }
		return slices.ContainsFunc(c.Added, hit) || slices.ContainsFunc(c.Modified, hit)
	})
	if touched {
		s.checkCIOfferSoon(repo, "")
	}
}

// checkCIOfferSoon checks repo's offer in the background, unless a check
// is already running or already looked at head.
func (s *Server) checkCIOfferSoon(repo, head string) {
	if !s.ciChecks.start(repo, head) {
		return
	}
	s.goBackground("ci launcher: check the offer", func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		s.ciChecks.done(repo, s.checkCIOffer(ctx, repo))
	})
}

// The reasons Setup shows when the launcher couldn't be added by itself:
// Mergepace's own fixed words per kind of failure, never an error's text.
const (
	ciWhyExpired   = "Asked more than 30 days ago: open the file again."
	ciWhyNoRepoID  = "Mergepace didn't know which repository this was when the connection was asked for: open the file again."
	ciWhyReplaced  = "The repository was replaced by another of the same name since the connection was asked for."
	ciWhyNoAsker   = "Mergepace doesn't know who asked for it."
	ciWhyNotAdmin  = "Whoever asked for it is no longer an admin of the repository."
	ciWhyNoKind    = "This server can't start agents in CI: it was built without the start event connection."
	ciWhyBadName   = "The workflow file's name can't be used."
	ciWhyIDNow     = "Mergepace couldn't read the repository's ID."
	ciWhyOff       = "The start event is off in .mergepace.yml on the default branch."
	ciWhyNoFile    = "The workflow file isn't on the default branch."
	ciWhyUnchecked = "Mergepace couldn't check the workflow file on the default branch."
	ciWhyCantRead  = "Mergepace couldn't read the repository's connections."
	ciWhyFull      = "The repository already has the most connections it can have: remove one you no longer use on Agents."
	ciWhyCantSave  = "Mergepace couldn't save the connection."
	ciWhyDeleting  = "This account's data is being deleted, so no connection can be added for it now. Add it again once that has finished."
)

// ciChanged is the reason when the merged file isn't the one Mergepace made.
func ciChanged(workflow string) string {
	return ".github/workflows/" + workflow + " on the default branch isn't the file Mergepace made: it was changed before it was merged."
}

// ciOfferMaxAge is how long an offer waits for its changes to land; after
// it, Setup shows "Add the connection" with ciWhyExpired.
const ciOfferMaxAge = 30 * 24 * time.Hour

// errCIOfferChanging is ciOffersOf's error when the offers kept being
// replaced while they were read.
var errCIOfferChanging = errors.New("the CI launcher offers kept changing while they were read")

// ciOffersOf reads repo's offers, one per workflow file, oldest first. One
// that waited more than ciOfferMaxAge is marked failed (ciWhyExpired), and
// whether any is failed is noted for the Setup badge. When a newer offer
// replaced one meanwhile, they are all read again, so one view never shows
// the old offer's reason.
func (s *Server) ciOffersOf(ctx context.Context, offers CIOfferStore, repo string) ([]store.CIOffer, error) {
	for range 3 {
		list, err := offers.CIOffersOf(ctx, repo)
		if err != nil {
			return nil, err
		}
		replaced, unsaved := false, false
		for i := range list {
			o := &list[i]
			if o.Failed != "" || s.Now().Sub(o.Created) <= ciOfferMaxAge {
				continue
			}
			saved, err := offers.SetCIOfferFailed(ctx, repo, o.Workflow, o.Created, ciWhyExpired)
			if err != nil {
				// It is too old all the same (fail closed); the badge waits
				// for a read that could save it.
				s.Log.Warn("ci launcher: saving why it wasn't added", "repo", repo, "err", err)
				o.Failed, unsaved = ciWhyExpired, true
				continue
			}
			if !saved {
				replaced = true // a newer offer replaced this one: read them again
				break
			}
			o.Failed = ciWhyExpired
		}
		if replaced {
			continue
		}
		if failed := slices.ContainsFunc(list, func(o store.CIOffer) bool { return o.Failed != "" }); failed || !unsaved {
			s.ciChecks.setFailed(repo, failed)
		}
		return list, nil
	}
	return nil, errCIOfferChanging
}

// ciFailedOffer is the first of list that couldn't be added by itself: the
// one Setup's row shows and its buttons act on.
func ciFailedOffer(list []store.CIOffer) (store.CIOffer, bool) {
	for _, o := range list {
		if o.Failed != "" {
			return o, true
		}
	}
	return store.CIOffer{}, false
}

// ciWhyPasses says whether why is a reason that passes by itself (a fact
// that couldn't be read or saved just then): such an offer is checked
// again by itself, at most once per head of the default branch.
func ciWhyPasses(why string) bool {
	switch why {
	case ciWhyIDNow, ciWhyUnchecked, ciWhyCantRead, ciWhyCantSave:
		return true
	}
	return false
}

// checkCIOffer adds repo's offered launchers, each offer's once both
// changes have landed on the default branch (checkOneCIOffer). head is the
// default branch's head it looked at, "" when not read or when something
// must be tried again at the same head (a database error).
func (s *Server) checkCIOffer(ctx context.Context, repo string) (head string) {
	offers := s.ciOffers()
	if offers == nil || s.RepoFiles == nil {
		return ""
	}
	list, err := s.ciOffersOf(ctx, offers, repo)
	if err != nil {
		return ""
	}
	list = slices.DeleteFunc(list, func(o store.CIOffer) bool { return o.Failed != "" && !ciWhyPasses(o.Failed) })
	if len(list) == 0 {
		return ""
	}
	owner, name, _ := strings.Cut(repo, "/")
	_, head, err = s.RepoFiles.DefaultHead(ctx, owner, name)
	if err != nil {
		s.Log.Warn("ci launcher: couldn't read the default branch", "repo", repo, "err", err)
		return ""
	}
	looked := s.ciChecks.lookedAt(repo, head)
	if looked && !slices.ContainsFunc(list, func(o store.CIOffer) bool { return o.Failed == "" }) {
		return head // each failed for a reason that passes, and was tried at this head
	}
	cfg, found, err := s.RepoFiles.ReadFile(ctx, owner, name, head, config.FileName)
	if err != nil {
		return ""
	}
	if !found || !config.RepoStartEvent(cfg) {
		return head // the line hasn't landed yet
	}
	again := false
	for _, o := range list {
		if o.Failed != "" && looked {
			// Failed for a reason that passes: tried again at most once per
			// head, every check made again (fail closed).
			continue
		}
		if s.checkOneCIOffer(ctx, offers, repo, head, o) == "" {
			again = true
		}
	}
	// The Setup badge, as the offers are now.
	if _, err := s.ciOffersOf(ctx, offers, repo); err != nil || again {
		return ""
	}
	return head
}

// checkOneCIOffer adds offer o's launchers once its file has landed on the
// default branch at head (the start event is on there), the merged file is
// the one Mergepace made, and whoever asked is still an admin. When the
// file differs, the person isn't an admin any more, or adding fails, the
// offer is marked failed and Setup shows "Add the connection". While the
// file hasn't landed (or the file there is still the one from before the
// offer), or a fact can't be read or saved, it waits (fail closed: nothing
// is added). It answers head, or "" when it must be tried again even at
// the same head.
func (s *Server) checkOneCIOffer(ctx context.Context, offers CIOfferStore, repo, head string, o store.CIOffer) string {
	owner, name, _ := strings.Cut(repo, "/")
	file, found, err := s.RepoFiles.ReadFile(ctx, owner, name, head, workflowPathOf(o.Workflow))
	if err != nil {
		return ""
	}
	if !found {
		return head // the file hasn't landed yet
	}
	// fail marks the offer failed; "" when that couldn't be saved or a
	// newer offer replaced this one (try again, even at the same head).
	fail := func(why string) string {
		saved, err := offers.SetCIOfferFailed(ctx, repo, o.Workflow, o.Created, why)
		if err != nil {
			s.Log.Warn("ci launcher: saving why it wasn't added", "repo", repo, "err", err)
			return ""
		}
		if !saved {
			return "" // a newer offer replaced this one: look at it next time
		}
		s.Log.Info("ci launcher: not added by itself", "repo", repo, "file", o.Workflow, "why", why)
		return head
	}
	if sum := fileSHA(file); sum != o.FileSHA {
		if o.BaseSHA != "" && sum == o.BaseSHA {
			return head // still the file from before: the new one hasn't merged
		}
		return fail(ciChanged(o.Workflow))
	}
	if why, retry := s.ciOfferAsker(ctx, repo, o); retry {
		return "" // try again later; nothing is added meanwhile
	} else if why != "" {
		return fail(why)
	}
	taken, err := offers.TakeCIOffer(ctx, repo, o.Workflow, o.Created)
	if err != nil {
		s.Log.Warn("ci launcher: taking the offer", "repo", repo, "err", err)
		return "" // try again, even at the same head
	}
	if !taken {
		return head // another copy took it, or a newer offer replaced it
	}
	if err := s.addCILaunchers(ctx, repo, o, pagePauseBy(o.Login), o.AccountID); err != nil {
		// Back for Setup, with why.
		o.Failed = ciWhy(err)
		if err := offers.SaveCIOffer(ctx, o); err != nil {
			s.Log.Warn("ci launcher: saving why it wasn't added", "repo", repo, "err", err)
		}
	}
	return head
}

// ciOfferAsker checks, as strictly as for the first file, that offer o is
// still this repository's (same ID) and that whoever asked for it is still
// its admin: why is the fixed reason it fails ("" when it holds), retry is
// true when that couldn't be read just now (nothing is added meanwhile).
func (s *Server) ciOfferAsker(ctx context.Context, repo string, o store.CIOffer) (why string, retry bool) {
	ref, ok := s.repoRef(ctx, repo)
	if !ok {
		return "", true
	}
	if ref.ID != "" {
		// The server reads repository IDs: an offer saved without one
		// can't be matched to this repository (fail closed).
		if o.RepoID == "" {
			return ciWhyNoRepoID, false
		}
		if ref.ID != o.RepoID || ref.Host != o.RepoHost {
			return ciWhyReplaced, false
		}
	}
	if s.Auth == nil {
		return "", false
	}
	if o.Login == "" {
		return ciWhyNoAsker, false
	}
	perm, err := s.permission(ctx, o.Login, o.AccountID, repo, true)
	if err != nil {
		s.Log.Warn("ci launcher: couldn't check the admin", "repo", repo, "err", err)
		return "", true
	}
	if perm != "admin" {
		return ciWhyNotAdmin, false
	}
	return "", false
}

// ciAddError is why addCILaunchers added nothing more: a fixed reason
// (Why, one of the ciWhy constants) and the detail for the log.
type ciAddError struct {
	Why string
	Err error
}

func (e *ciAddError) Error() string { return e.Why }
func (e *ciAddError) Unwrap() error { return e.Err }

// ciWhy is the fixed reason for err from addCILaunchers.
func ciWhy(err error) string {
	var e *ciAddError
	if errors.As(err, &e) {
		return e.Why
	}
	return ciWhyCantSave
}

// addCILaunchers adds o's launchers to repo, one per role and tier, by who
// (whoID their account ID, 0 when unknown; launcher.Launcher.CreatedByID):
// the same checks as the launcher API (the kind's own, the start event on
// and the file on the default branch, the cap). Launchers the repository
// already has for the same file, role and tier are kept, not added twice.
// Its error is a *ciAddError with a fixed reason (ciWhy).
func (s *Server) addCILaunchers(ctx context.Context, repo string, o store.CIOffer, who string, whoID int64) error {
	kind, ok := s.Launch.kindFor(launcher.KindStartEvent)
	host, onHost := kind.(launcher.CodeHostKind)
	if !ok || !onHost {
		return &ciAddError{Why: ciWhyNoKind}
	}
	if err := kind.CheckURL(o.Workflow); err != nil {
		return &ciAddError{Why: ciWhyBadName, Err: err}
	}
	ref, ok := s.repoRef(ctx, repo)
	if !ok {
		return &ciAddError{Why: ciWhyIDNow}
	}
	if err := host.CheckTarget(ctx, repo, o.Workflow); err != nil {
		why := ciWhyUnchecked
		switch {
		case errors.Is(err, startevent.ErrOff):
			why = ciWhyOff
		case errors.Is(err, startevent.ErrNoWorkflow):
			why = ciWhyNoFile
		}
		return &ciAddError{Why: why, Err: err}
	}
	mine, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		return &ciAddError{Why: ciWhyCantRead, Err: err}
	}
	has := func(role launcher.Role, tier string) bool {
		return slices.ContainsFunc(mine, func(l launcher.Launcher) bool {
			return l.Kind == launcher.KindStartEvent && l.URL == o.Workflow && slices.Contains(l.Serves(), role) && launcher.TierOf(l) == tier
		})
	}
	n := len(mine)
	added := false
	// Once, after the loop, and also when a later role or tier fails after
	// one was added: the Setup warning reads the new launchers too (as the
	// launcher API's add), and the dispatcher starts on them.
	defer func() {
		if added {
			s.forgetSameAccount(repo)
			s.Launch.kick(repo)
		}
	}()
	for _, rn := range o.Roles {
		for _, tier := range o.Tiers {
			role := launcher.Role(rn)
			if has(role, tier) {
				continue
			}
			if n >= maxRepoLaunchers {
				return &ciAddError{Why: ciWhyFull}
			}
			l := launcher.Launcher{ID: launcher.NewID(), Repo: repo, Kind: launcher.KindStartEvent, Role: role, Tier: tier,
				URL: o.Workflow, Created: s.Now().UTC(), CreatedBy: who, CreatedByID: whoID, Host: ref.Host, RepoID: ref.ID,
				// Launchers are stored with a sealed secret; this one is
				// never used or shown (as for the launcher API's start
				// event kind).
				Secret: newLauncherSecret()}
			if err := l.Validate(); err != nil {
				return &ciAddError{Why: ciWhyCantSave, Err: err}
			}
			plain := l.Secret
			l.Secret = ""
			var orgFull *orglimits.FullError
			if err := s.addNewLauncher(ctx, &l, plain); errors.Is(err, store.ErrRepoLaunchersFull) {
				return &ciAddError{Why: ciWhyFull, Err: err}
			} else if errors.As(err, &orgFull) {
				// The organization's cap (#1539): its own words, naming it.
				return &ciAddError{Why: orgFull.Error(), Err: err}
			} else if errors.Is(err, secret.ErrOrgDeleting) {
				// Checked before the plain "couldn't save": it matches
				// ErrNoOrgKey too, and trying again can't help (#2610).
				return &ciAddError{Why: ciWhyDeleting, Err: err}
			} else if err != nil {
				s.Log.Warn("ci launcher: adding it", "repo", repo, "err", err)
				return &ciAddError{Why: ciWhyCantSave, Err: err}
			}
			n++
			added = true
			s.Events.Add(events.Event{Repo: repo, Kind: events.LauncherAdded, Agent: who, Launcher: l.ID, Detail: describe(l)})
			s.Log.Info("ci launcher: added", "repo", repo, "by", who, "role", rn, "tier", tier)
		}
	}
	return nil
}

// ciOfferLine is one saved offer as the Agents screen's CI steps show it:
// its file, the roles it adds, and whether it couldn't be added by itself
// (Setup shows "Add the connection").
type ciOfferLine struct {
	File   string
	Roles  []string
	Failed bool
}

// ciOfferState is what the Agents screen's CI steps say about repo's
// offers, one line per file. An offer waiting is checked in the background
// when the start event is on at head (in case a push wasn't delivered).
func (s *Server) ciOfferState(ctx context.Context, repo, head string, startEvent bool) []ciOfferLine {
	offers := s.ciOffers()
	if offers == nil {
		return nil
	}
	list, err := s.ciOffersOf(ctx, offers, repo)
	if err != nil {
		return nil
	}
	var out []ciOfferLine
	check := false
	for _, o := range list {
		out = append(out, ciOfferLine{File: o.Workflow, Roles: o.Roles, Failed: o.Failed != ""})
		check = check || (o.Failed == "" && startEvent && head != "") || ciWhyPasses(o.Failed)
	}
	if check {
		s.checkCIOfferSoon(repo, head)
	}
	return out
}

// ciOfferRow is the Setup row of repo's first offer that couldn't be added
// by itself; ok is false when there's none.
func (s *Server) ciOfferRow(ctx context.Context, repo string) (setupcheck.Row, bool) {
	offers := s.ciOffers()
	if offers == nil {
		return setupcheck.Row{}, false
	}
	list, err := s.ciOffersOf(ctx, offers, repo)
	if err != nil {
		return setupcheck.Row{}, false
	}
	o, ok := ciFailedOffer(list)
	if !ok {
		return setupcheck.Row{}, false
	}
	roles := strings.Join(o.Roles, " and ")
	row := setupcheck.Row{Key: keyCILauncher, State: setupcheck.Problem, Title: "Add the connection",
		Detail: "Mergepace didn't add the connection for your CI by itself: " + o.Failed + " Check " + o.Workflow + " on the default branch, then add the connection. It starts " + roles + " agents."}
	switch {
	case o.Failed == ciWhyExpired:
		// One next action: make the file again (Agents, In my CI).
		row.Problem = ciProblemExpired
		row.Detail = "Mergepace didn't add the connection for " + o.Workflow + " in your CI by itself. " + o.Failed + " It would start " + roles + " agents."
	case ciWhyPasses(o.Failed):
		row.Detail = "Mergepace didn't add the connection for " + o.Workflow + " in your CI by itself: " + o.Failed + " It tries again by itself when the default branch changes; you can also add it now. It starts " + roles + " agents."
		row.Problem = ciProblemPasses
	}
	return row, true
}

// ciOfferFailed says whether repo has an offer that couldn't be added by
// itself, as last seen on this server copy (no database read): the Setup
// badge counts it.
func (s *Server) ciOfferFailed(repo string) bool {
	return s.ciOffers() != nil && s.ciChecks.isFailed(repo)
}

// setupCILauncher is the Setup row's buttons for an admin (asked fresh by
// setupAction), on the offer the row shows (the first that failed, else the
// oldest): add the launcher now, by who (whoID their account ID, the
// signed-in account's, saved as launcher.Launcher.CreatedByID; 0 without
// sign-in), re-reading the file and the start event (the person checked
// the file), or drop the offer.
func (s *Server) setupCILauncher(ctx context.Context, repo, who string, whoID int64, action string) (status int, problem string) {
	offers := s.ciOffers()
	if offers == nil {
		return http.StatusServiceUnavailable, launchersNoDB
	}
	list, err := s.ciOffersOf(ctx, offers, repo)
	if err != nil {
		return http.StatusServiceUnavailable, launchersNoDBNow
	}
	o, ok := ciFailedOffer(list)
	if !ok && len(list) > 0 {
		o, ok = list[0], true
	}
	switch {
	case !ok:
		return 0, "" // already added or dropped: the page shows what is
	case action == setupAddLauncher && o.Failed == ciWhyExpired:
		return http.StatusUnprocessableEntity, "Asked more than 30 days ago, so Mergepace can't add it: open the file again in In my CI on Agents."
	}
	taken, err := offers.TakeCIOffer(ctx, repo, o.Workflow, o.Created)
	switch {
	case err != nil:
		return http.StatusServiceUnavailable, launchersNoDBNow
	case !taken:
		return 0, ""
	}
	defer s.ciOffersOf(ctx, offers, repo) // the Setup badge, as the offers are now
	if action == setupDropLauncher {
		s.Log.Info("ci launcher: offer dropped", "repo", repo, "file", o.Workflow, "by", who)
		return 0, ""
	}
	if err := s.addCILaunchers(ctx, repo, o, pagePauseBy(who), whoID); err != nil {
		o.Failed = ciWhy(err)
		if err := offers.SaveCIOffer(ctx, o); err != nil {
			s.Log.Warn("ci launcher: saving why it wasn't added", "repo", repo, "err", err)
		} else if ciWhyPasses(o.Failed) && s.RepoFiles != nil {
			// Record the head, as the automatic retry does, so the next
			// Setup view doesn't try this reason again at it.
			owner, name, _ := strings.Cut(repo, "/")
			if _, head, err := s.RepoFiles.DefaultHead(ctx, owner, name); err == nil {
				s.ciChecks.noteHead(repo, head)
			}
		}
		return http.StatusUnprocessableEntity, o.Failed
	}
	return 0, ""
}
