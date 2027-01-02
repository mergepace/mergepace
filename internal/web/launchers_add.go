package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/store"
)

type addLauncherRequest struct {
	Repo string `json:"repo"`
	Kind string `json:"kind"`
	// Roles: every role the launcher starts; when left out, its kind's
	// default (launcher.DefaultRoles). Role is the older one-role form,
	// still read.
	Roles  []string `json:"roles"`
	Role   string   `json:"role"`
	Tier   string   `json:"tier"`
	URL    string   `json:"url"`
	Secret string   `json:"secret"`
	// RunsAs: the GitHub login whose connector sessions the runs use (#486).
	RunsAs string `json:"runs_as"`
	// Workflow: a start event launcher's workflow file name, instead of
	// "url".
	Workflow string `json:"workflow"`
	// byID is the account ID of who adds it, when known (a signed-in
	// admin on the pages): saved as launcher.Launcher.CreatedByID. Never
	// read from a request body.
	byID int64
	// checked has the store refuse a second launcher of the same kind at
	// the same address, and replaces (a launcher ID) have the store remove
	// that launcher in the same transaction as the add (Set up again, from
	// the Agents page's form): two admins at once leave one launcher.
	checked  bool
	replaces string
	// at, when set at an organization or a project (Shared), is the level
	// the new launcher is saved at: Set up again of a launcher set there
	// (#6272) keeps its organization's login, code host, level and key.
	// Repo is then the repository it was set up again from, for the
	// checks made against a repository (runs_as). Never read from a
	// request body.
	at launcher.Launcher
}

// readLauncherReq reads a JSON body of at most launcherBodyLimit bytes
// into v, which has only fields (named in the error).
func readLauncherReq(w http.ResponseWriter, r *http.Request, v any, fields string) bool {
	r.Body = http.MaxBytesReader(w, r.Body, launcherBodyLimit)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil {
		// One JSON value and nothing after it.
		if err = dec.Decode(&struct{}{}); err == io.EOF {
			return true
		}
		if err == nil {
			err = errors.New("more than one JSON value")
		}
	}
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("The request body is over %d KB. Send only the launcher's fields.", launcherBodyLimit>>10))
		return false
	}
	writeErr(w, http.StatusBadRequest, "The request body must be JSON with only "+fields+".")
	return false
}

// runsAsID is the account ID of login, the GitHub login a new launcher of
// repo runs as, read from the code host (#796): the launcher then keeps
// that account even if the login is renamed. 0 without a code host client
// (tests): the launcher then compares by login. msg (with its HTTP status)
// says why the launcher can't be added.
func (s *Server) runsAsID(ctx context.Context, repo, login string) (id int64, status int, msg string) {
	if s.GitHub == nil {
		return 0, 0, ""
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	owner, name, _ := strings.Cut(repo, "/")
	_, id, err := s.GitHub.Permission(ctx, owner, name, login)
	if err != nil {
		s.Log.Warn("adding a launcher: reading runs_as's account", "repo", repo, "err", err)
		return 0, http.StatusServiceUnavailable, "Mergepace can't read " + login + "'s GitHub account right now, and needs it for runs_as. Check that GitHub is reachable, then try again in a minute."
	}
	if id <= 0 {
		// No account, or one without access: say which when GitHub can
		// tell (any other answer keeps the general message).
		if _, err := s.GitHub.UserID(ctx, login); errors.Is(err, github.ErrNoSuchAccount) {
			return 0, http.StatusUnprocessableEntity, `GitHub has no account called "` + login + `". Check runs_as: it is the GitHub login of whoever set up the agent's routine.`
		}
		return 0, http.StatusUnprocessableEntity, `GitHub doesn't know "` + login + `" as an account that can open ` + repo + `. Check runs_as: it is the GitHub login of whoever set up the agent's routine.`
	}
	return id, 0, ""
}

// RunsAsIDSetter is a LauncherStore that saves the runs_as account ID
// read for a launcher saved without one (#909), changing only that field
// and only while the launcher still has none and still runs as login.
// *store.DB is one. With a store that isn't, the ID is read from GitHub
// again after runsAsTTL.
type RunsAsIDSetter interface {
	SetLauncherRunsAsID(ctx context.Context, repo, id, login string, accountID int64) (bool, error)
}

const (
	// runsAsUnread is the RunsAsID launcherAccount gives while a
	// launcher's runs_as account can't be read: it matches no account
	// (fail closed).
	runsAsUnread int64 = -1
	// runsAsDisputed is the RunsAsID launcherAccount gives while the
	// account that holds a launcher's runs_as login isn't the one its
	// runs called in as (the login changed hands before Mergepace kept
	// its account): it matches no account (fail closed), and isn't saved.
	runsAsDisputed int64 = -2
	// runsAsRetry is how long a read that found no ID (or couldn't be
	// made) is remembered before GitHub is asked again; runsAsTTL how
	// long a read ID is (it is also saved), and a disputed one: that
	// only changes when the launcher is added again.
	runsAsRetry = time.Minute
	runsAsTTL   = time.Hour
	// runsAsMax caps the remembered reads (a server copy's launchers
	// saved without an ID; when it's reached the oldest of the
	// organization with the most goes, never another's, #3508).
	runsAsMax = 1000
)

// runsAsRead is one remembered read of a launcher's runs_as account.
type runsAsRead struct {
	id int64
	at time.Time
}

// runsAsMemo is the remembered reads of one server.
type runsAsMemo struct {
	reads *listcache.LRU[string, runsAsRead] // lower-case repo, launcher ID, lower-case login
}

// repoOwnerOfKey is the group of a kept key: the owner of the lower-case
// repository it starts with (the part before "/"), so a full cache gives up
// the oldest of the organization with the most, never another's (#3508).
func repoOwnerOfKey(k string) string {
	repo, _, _ := strings.Cut(k, "\x00")
	owner, _, _ := strings.Cut(repo, "/")
	return owner
}

// launcherAccount is the account ID launcher l runs as (RunsAsID): the
// saved one, or for a launcher saved before launchers kept one (#909)
// read from GitHub by its runs_as login and saved, so from then on a
// renamed login keeps it and whoever takes the old login doesn't.
// runsAsUnread while GitHub can't be read: it matches no one (fail
// closed). runsAsDisputed, not saved, when the launcher's starts already
// keep another account than the one that holds the login now (#1159): the
// login changed hands before its first use, so the new holder doesn't get
// the launcher's runs (fail closed). 0 (compare by login) for a launcher without runs_as, without
// a GitHub client (tests), or while GitHub has no account with the login
// (renamed before its ID was kept): nobody can sign in as it then, and
// whoever takes it later is read then.
func (s *Server) launcherAccount(ctx context.Context, l launcher.Launcher) int64 {
	if l.RunsAs == "" || l.RunsAsID != 0 || s.GitHub == nil {
		return l.RunsAsID
	}
	m := s.per.runsAs.get(func() *runsAsMemo {
		return &runsAsMemo{reads: listcache.NewLRU[string, runsAsRead](runsAsMax, runsAsMax, repoOwnerOfKey)}
	})
	k := strings.ToLower(l.Repo) + "\x00" + l.ID + "\x00" + strings.ToLower(l.RunsAs)
	now := s.Now()
	got, ok := m.reads.Get(k)
	ttl := runsAsTTL
	if got.id == 0 || got.id == runsAsUnread {
		ttl = runsAsRetry
	}
	if ok && now.Sub(got.at) < ttl && !now.Before(got.at) {
		return got.id
	}
	// Not cancelled with the request: a caller that hangs up mustn't
	// leave "can't be read" remembered for everyone.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	id, err := s.GitHub.UserID(rctx, l.RunsAs)
	cancel()
	switch {
	case errors.Is(err, github.ErrNoSuchAccount):
		id = 0
	case err != nil:
		s.Log.Warn("launchers: reading a launcher's runs_as account", "repo", l.Repo, "launcher", l.ID, "err", err)
		id = runsAsUnread
	default:
		other, err := s.startsKeepOtherAccount(ctx, l, id)
		if err != nil {
			if !errors.Is(err, ErrNoDatabase) {
				s.Log.Warn("launchers: reading a launcher's starts", "repo", l.Repo, "launcher", l.ID, "err", err)
			}
			id = runsAsUnread
			break
		}
		if other {
			s.Log.Warn("launchers: a launcher's runs_as login belongs to another account than its runs called in as; not keeping it", "repo", l.Repo, "launcher", l.ID)
			id = runsAsDisputed
			break
		}
		if st, ok := s.Launch.Store.(RunsAsIDSetter); ok {
			if _, err := st.SetLauncherRunsAsID(ctx, l.Repo, l.ID, l.RunsAs, id); err != nil && !errors.Is(err, ErrNoDatabase) {
				s.Log.Warn("launchers: saving a launcher's runs_as account", "repo", l.Repo, "launcher", l.ID, "err", err)
			}
		}
	}
	m.reads.Put(k, runsAsRead{id: id, at: now})
	return id
}

// StartAccountChecker is a LauncherStore that tells whether a launcher's
// starts that called in as its runs_as login keep a connector account
// other than accountID (launcher.Start.MCPLogin and MCPID). *store.DB is
// one.
type StartAccountChecker interface {
	StartsKeepOtherAccount(ctx context.Context, repo, launcherID string, accountID int64) (bool, error)
}

// errNoStartCheck: the launcher store can't tell which accounts a
// launcher's starts keep (it isn't a StartAccountChecker).
var errNoStartCheck = errors.New("the launcher store can't check the accounts of a launcher's starts")

// startsKeepOtherAccount reports whether launcher l's starts that called
// in as its runs_as login keep a connector account (launcher.Start.MCPID)
// other than accountID. A store that can't check every start (not a
// StartAccountChecker) gives errNoStartCheck: a capped list could miss
// the start that shows the login changed hands (fail closed).
func (s *Server) startsKeepOtherAccount(ctx context.Context, l launcher.Launcher, accountID int64) (bool, error) {
	c, ok := s.Launch.Store.(StartAccountChecker)
	if !ok {
		return false, errNoStartCheck
	}
	return c.StartsKeepOtherAccount(ctx, l.Repo, l.ID, accountID)
}

// addLauncher is POST /api/v1/launchers.
func (s *Server) addLauncher(w http.ResponseWriter, r *http.Request) {
	if !launcherAdmin(w, r) {
		return
	}
	var req addLauncherRequest
	if !readLauncherReq(w, r, &req, `"repo", "kind", "roles", "tier", "url", "workflow", "secret" and "runs_as"`) {
		return
	}
	l, made, fail := s.addLauncherBy(r.Context(), req, launcherBy)
	if fail != nil {
		if fail.retry {
			w.Header().Set("Retry-After", "60")
		}
		writeErr(w, fail.status, fail.msg)
		return
	}
	s.testNewLauncher(l)
	v := viewOf(l)
	v.SecretShownOnce = made
	// It may carry the secret Mergepace made: never kept by a cache.
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, v)
}

// addLauncherBy runs every check of POST /api/v1/launchers on req, then
// seals its secret and adds the launcher, with by (who added it) as its
// CreatedBy and in the audit entry. The caller has checked that by may
// (launcherAdmin for the API, a fresh admin check for the Agents page's
// form, addRoutinePage). made is the secret Mergepace made for a kind
// whose secret isn't pasted, to show once; fail says why nothing was
// added. Neither the secret nor fail ever holds the pasted secret.
func (s *Server) addLauncherBy(ctx context.Context, req addLauncherRequest, by string) (l launcher.Launcher, made string, fail *launcherFail) {
	l, made, fail = s.saveNewLauncher(ctx, req, by)
	if fail == nil {
		s.launcherAdded(l.Repo, l, by, describe(l))
	}
	return l, made, fail
}

// launcherAdded records in repo's log that by added l (repo's own, or one
// at its organization or project set up again from repo), with detail as
// the event's (the audit entry), and has the new launcher counted: the
// Setup warning reads it, and the next dispatch run may start it.
func (s *Server) launcherAdded(repo string, l launcher.Launcher, by, detail string) {
	s.Events.Add(events.Event{Repo: repo, Kind: events.LauncherAdded, Agent: by, Launcher: l.ID, Detail: detail})
	s.forgetSameAccount(repo) // the Setup warning reads the new launcher too
	s.Launch.kick(repo)
}

// saveNewLauncher is addLauncherBy without the event: every check, then
// the sealed secret and the launcher saved. Set up again (handover.go)
// records its own one event once the old launcher is removed.
func (s *Server) saveNewLauncher(ctx context.Context, req addLauncherRequest, by string) (l launcher.Launcher, made string, fail *launcherFail) {
	refuse := func(status int, msg string) (launcher.Launcher, string, *launcherFail) {
		return launcher.Launcher{}, "", &launcherFail{status: status, msg: msg}
	}
	req.Repo, req.Kind, req.Role, req.URL = strings.TrimSpace(req.Repo), strings.TrimSpace(req.Kind), strings.TrimSpace(req.Role), strings.TrimSpace(req.URL)
	req.Tier = strings.ToLower(strings.TrimSpace(req.Tier))
	if !validRepo(req.Repo) {
		return refuse(http.StatusUnprocessableEntity, launchersBadRepo)
	}
	kind, ok := s.Launch.kindFor(req.Kind)
	if !ok {
		names := s.Launch.kinds()
		if len(names) == 0 {
			return refuse(http.StatusUnprocessableEntity, "This server has no launcher kinds to add. Check that it was built with them.")
		}
		return refuse(http.StatusUnprocessableEntity, fmt.Sprintf(`"kind" must be one of: %s.`, strings.Join(names, ", ")))
	}
	// A kind that starts agents through the repository's code host (the
	// start event) names a workflow file instead of an address, and keeps
	// no secret.
	hostKind, onHost := kind.(launcher.CodeHostKind)
	// A kind that starts agents by a label names its label in
	// "url" and keeps no secret either.
	_, byLabel := kind.(launcher.LabelKind)
	if req.Workflow = strings.TrimSpace(req.Workflow); req.Workflow != "" {
		if !onHost || req.URL != "" {
			return refuse(http.StatusUnprocessableEntity, `Give "workflow" only for the start event kind, and then leave "url" out.`)
		}
		req.URL = req.Workflow
	}
	if err := kind.CheckURL(req.URL); err != nil {
		if onHost {
			return refuse(http.StatusUnprocessableEntity, `The workflow file can't be used: `+err.Error())
		}
		if byLabel {
			return refuse(http.StatusUnprocessableEntity, `The label in "url" can't be used: `+err.Error())
		}
		return refuse(http.StatusUnprocessableEntity, "The URL can't be used: "+err.Error())
	}
	if why := agentStopped(ctx, s, kindAgent(s, kind.Name())); why != "" {
		return refuse(http.StatusConflict, "This connection can't be added now: "+why+". Add another agent, or ask whoever runs this server.")
	}
	switch {
	case onHost && req.Secret != "":
		return refuse(http.StatusUnprocessableEntity, `Leave "secret" out: this kind needs none. The agent's sign-in stays in your CI's secrets.`)
	case byLabel && req.Secret != "":
		return refuse(http.StatusUnprocessableEntity, `Leave "secret" out: this kind needs none. Mergepace only adds the label.`)
	case onHost, byLabel:
		// Launchers are stored with a sealed secret; this one is never
		// used or shown (as for workers).
		req.Secret = newLauncherSecret()
	case kind.PastedSecret() && req.Secret == "":
		return refuse(http.StatusUnprocessableEntity, `Paste the launcher's token in "secret".`)
	case !kind.PastedSecret() && req.Secret != "":
		return refuse(http.StatusUnprocessableEntity, `Leave "secret" out: Mergepace makes this kind's secret and shows it once.`)
	case !kind.PastedSecret():
		made = newLauncherSecret()
		req.Secret = made
	}
	l = launcher.Launcher{ID: launcher.NewID(), Repo: req.Repo, Kind: kind.Name(), Tier: req.Tier,
		URL: req.URL, Secret: req.Secret, Created: s.Now().UTC(), CreatedBy: by, CreatedByID: req.byID, RunsAs: strings.TrimSpace(req.RunsAs)}
	shared := req.at.Shared()
	if shared {
		// Set up again at its organization or project: saved at the same
		// level, as the one it replaces is (Validate checks the level).
		l.Repo, l.Host, l.Level, l.LevelKey = req.at.Repo, req.at.Host, req.at.Level, req.at.LevelKey
	}
	roles, msg := newRoles(req.Roles, req.Role, kind.Name(), l.RunsAs, s.plannerOn(req.Repo), s.improverOn(req.Repo))
	if byLabel {
		roles, msg = labelRoles(req.Roles, req.Role)
	}
	if msg != "" {
		return refuse(http.StatusUnprocessableEntity, msg)
	}
	l.Role = roles[0]
	if len(roles) > 1 {
		l.Roles = roles
	}
	if err := l.Validate(); err != nil {
		return refuse(http.StatusUnprocessableEntity, err.Error())
	}
	if !shared {
		// The launcher is for the repository at this name now, by its ID.
		ref, ok := s.repoRef(ctx, l.Repo)
		if !ok {
			return launcher.Launcher{}, "", &launcherFail{status: http.StatusServiceUnavailable, msg: errRepoIDNow, retry: true}
		}
		l.Host, l.RepoID = ref.Host, ref.ID
	}
	if l.RunsAs != "" {
		id, status, msg := s.runsAsID(ctx, req.Repo, l.RunsAs)
		if msg != "" {
			return launcher.Launcher{}, "", &launcherFail{status: status, msg: msg, retry: status == http.StatusServiceUnavailable}
		}
		l.RunsAsID = id
	}
	if onHost {
		// Opted in, and the file is on the default branch: read-only
		// checks on the code host, after the launcher's own.
		if err := hostKind.CheckTarget(ctx, l.Repo, l.URL); err != nil {
			return refuse(http.StatusUnprocessableEntity, err.Error())
		}
	}
	if ac, ok := kind.(addChecker); ok {
		// Mergepace may write what the kind needs (a label kind: Issues:
		// write), read without writing anything.
		if err := ac.CheckAdd(ctx, l.Repo, l.URL); err != nil {
			return refuse(http.StatusUnprocessableEntity, err.Error())
		}
	}
	// A repository has at most maxRepoLaunchers, so each can be found to
	// pause, remove or test (RepoLaunchers returns no more).
	// One at a level is counted at its level, by the store, with the
	// insert.
	full := fmt.Sprintf("%s already has %d launchers, the most a repository can have. Remove one you no longer use (DELETE /api/v1/launchers/{id}), then add this one.", l.Repo, maxRepoLaunchers)
	if shared {
		full = fmt.Sprintf("Its %s already has %d launchers, the most it can have. Remove one it no longer uses there, then set this one up again.", strings.TrimSuffix(levelFrom(l), " "+l.Repo), maxRepoLaunchers)
	} else {
		mine, err := s.Launch.Store.RepoLaunchers(ctx, l.Repo)
		if err != nil {
			return launcher.Launcher{}, "", s.storeFail(err, "add", launchersCantRead)
		}
		if len(mine) >= maxRepoLaunchers {
			return refuse(http.StatusUnprocessableEntity, full)
		}
	}
	plain := l.Secret
	l.Secret, req.Secret = "", ""
	// The count above is read before the add: the store's AddLauncher
	// checks it again with the insert, so two adds at once can't go past
	// the cap.
	var orgFull *orglimits.FullError
	if err := s.addNewLauncherChecked(ctx, &l, plain, req.checked, req.replaces); errors.Is(err, store.ErrRepoLaunchersFull) {
		return refuse(http.StatusUnprocessableEntity, full)
	} else if errors.Is(err, store.ErrLauncherGone) {
		return refuse(http.StatusConflict, setUpAgainRaced)
	} else if errors.Is(err, store.ErrLauncherDuplicate) {
		return refuse(http.StatusConflict, launcherDuplicate)
	} else if errors.As(err, &orgFull) {
		// The organization's cap (#1539), counted with the insert.
		return refuse(http.StatusUnprocessableEntity, orgFull.Error())
	} else if err != nil {
		return launcher.Launcher{}, "", s.storeFail(err, "add", launchersCantSave)
	}
	if req.replaces != "" {
		// The store removed the old launcher with the add: its start keys
		// stop working as they do for a removal (dropLauncher).
		s.cancelLauncherKeys(launcher.Launcher{ID: req.replaces, Repo: l.Repo})
	}
	return l, made, nil
}

// testNewLauncher starts the new launcher l once as a test, in the
// background after its add was answered: no task, no claim. The Agents
// page shows it as "Testing…", then "Connected" or the cause and the fix
// (launcherTestRow). Nothing starts while starts are paused, and a waiting
// worker has no test. Tests set Launch.testNow to run it at once.
func (s *Server) testNewLauncher(l launcher.Launcher) {
	if l.Kind == launcher.KindWorker || l.Paused || !s.startsAllowed(l.Repo) {
		return
	}
	run := func() {
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout+callInTimeout)
		defer cancel()
		if _, _, terr := s.startTest(ctx, l, l.Role); terr != nil {
			s.Log.Debug("launchers: a new launcher's test start", "launcher", l.ID, "repo", l.Repo, "err", terr.Error())
		}
	}
	if s.Launch.testNow {
		run()
		return
	}
	go run()
}

// addChecker is implemented by kinds that check, before a launcher of
// theirs is added for repo, that Mergepace may do what they need there
// (the label kind: label.Kind.CheckAdd). Its error says what to do.
type addChecker interface {
	CheckAdd(ctx context.Context, repo, target string) error
}

// labelRoles are the roles of a new label launcher: builder, the only one
// an agent started by a label takes, whether named or left out. msg says
// what to fix when another is named.
func labelRoles(names []string, role string) (roles []launcher.Role, msg string) {
	if role != "" && len(names) > 0 {
		return nil, `Give "roles" only: "role" is the older form of it.`
	}
	if role != "" {
		names = []string{role}
	}
	for _, n := range names {
		if launcher.Role(strings.ToLower(strings.TrimSpace(n))) != launcher.RoleBuilder {
			return nil, `Leave "roles" out, or give ["builder"]: an agent started by a label takes tasks, never reviews.`
		}
	}
	return []launcher.Role{launcher.RoleBuilder}, ""
}

// newRoles are the roles of a new launcher of kind from the request's
// "roles" (or its older "role"): when it names none, the kind's default
// (launcher.DefaultRolesFor), with the planner when planner is true (the
// repository's planner setting is on) and the improver when improver is
// true (its improver setting is on). msg says what to fix instead, and
// roles is then nil. Validate checks the roles themselves.
func newRoles(names []string, role, kind, runsAs string, planner, improver bool) (roles []launcher.Role, msg string) {
	if role != "" && len(names) > 0 {
		return nil, `Give "roles" only: "role" is the older form of it.`
	}
	if role != "" {
		names = []string{role}
	}
	for _, n := range names {
		roles = append(roles, launcher.Role(strings.ToLower(strings.TrimSpace(n))))
	}
	if len(roles) > 0 {
		return roles, ""
	}
	roles = launcher.DefaultRolesFor(kind, planner, improver)
	switch {
	case len(roles) == 0:
		return nil, `Give "roles": ["builder"], ["reviewer"] or ["planner"]. This kind of launcher starts one role; add one launcher per role.`
	case len(roles) > 1 && runsAs == "":
		return nil, `Give "runs_as": the GitHub login whose connector sessions the launcher's runs use (e.g. whoever set up its routine). A new launcher starts builders and reviewers (and the planner and the improver, while their settings are on), and needs it to hold each run to its role. To start one role only, give "roles": ["builder"], ["reviewer"], ["planner"] or ["improver"] instead.`
	}
	return roles, ""
}

// plannerOn reports whether repo's planner setting in force is on
// (questions or higher), so its new launchers serve the planner too. No
// router, or settings Mergepace can't read, count as off (fail closed):
// the launcher then serves no planner, and the person adds it by name.
func (s *Server) plannerOn(repo string) bool {
	cfg, ok := s.plannerSettingOf(repo)
	return ok && config.PlannerRank(cfg.PlannerLevel()) >= config.PlannerRank(config.PlannerQuestions)
}

// improverOn reports whether repo's improver setting in force is on (once
// a day or more), so its new launchers serve the improver too. As for
// plannerOn, no router or settings Mergepace can't read count as off
// (fail closed), and so does a value it doesn't know (ImproverLevel).
func (s *Server) improverOn(repo string) bool {
	cfg, ok := s.plannerSettingOf(repo)
	return ok && cfg.ImproverLevel() != config.ImproverOff
}

// addNewLauncher seals plain under l's ID and adds l, never replacing a
// launcher: when its ID is already used it makes a new ID and tries once
// more (the secret is sealed again, as it is bound to the ID). On a hosted
// server the secret is sealed with its organization's key (#983), for a
// launcher at an organization or a project as for a repository's
// (store.SealLauncherSecret, #3596); when that key can't be read, nothing
// is added (secret.ErrNoOrgKey), and a launcher at a level that names no
// organization is refused, never sealed with the server key.
func (s *Server) addNewLauncher(ctx context.Context, l *launcher.Launcher, plain string) error {
	return s.addNewLauncherChecked(ctx, l, plain, false, "")
}

// addNewLauncherChecked is addNewLauncher with the store's own checks
// (store.DB.AddLauncherChecked) when checked or replaces is set: no second
// launcher of the same kind and address, and the launcher replaces removed
// in the same transaction. A store without them (LauncherChecker) saves as
// before.
func (s *Server) addNewLauncherChecked(ctx context.Context, l *launcher.Launcher, plain string, checked bool, replaces string) error {
	add, ok := s.Launch.Store.(LauncherAdder)
	checker, okChecked := s.Launch.Store.(LauncherChecker)
	useChecked := okChecked && (checked || replaces != "")
	for tries := 0; ; tries++ {
		sealed, err := store.SealLauncherSecret(ctx, s.Launch.Sealer, *l, plain)
		if err != nil {
			return err
		}
		l.Sealed = sealed
		switch {
		case !ok:
			err = s.Launch.Store.SaveLauncher(ctx, *l)
		case useChecked:
			err = checker.AddLauncherChecked(ctx, *l, replaces)
		default:
			err = add.AddLauncher(ctx, *l)
		}
		if err == nil && !l.Paused && l.ServesRole(launcher.RoleReviewer) {
			// A reviewer that can start here: the checks that asked a
			// person to start one say so no longer (#1806). One queued
			// check per pull request, however many come.
			queueLauncherChecks(s, *l, false)
		}
		if !ok || !errors.Is(err, store.ErrLauncherIDTaken) {
			return err
		}
		if tries == 1 {
			return errors.New("two new launcher IDs in a row were already used")
		}
		l.ID = launcher.NewID()
	}
}

// queueLauncherChecks writes the checks again for the repositories launcher
// l serves, after a reviewer connection was added, resumed or removed: the
// repository's own, or, for one set at an organization or shared, each
// repository of that level Mergepace knows (its settings) that the store
// says l serves. After a removal (removed) l is gone from the store, so the
// "still serves" test is skipped and the level alone picks the repositories.
// It reads only the database, and in the background.
func queueLauncherChecks(s *Server, l launcher.Launcher, removed bool) {
	if !l.ServesRole(launcher.RoleReviewer) {
		return
	}
	if l.Level == "" || l.Level == launcher.LevelRepo {
		s.queueRepoChecks(l.Repo)
		return
	}
	if s.Settings == nil || s.Launch.Store == nil {
		return
	}
	s.goBackground("launcher level checks", func() {
		ctx, cancel := context.WithTimeout(context.Background(), pageWait(launcherLevelWait))
		defer cancel()
		n := 0
		for _, st := range s.Settings.All() {
			if n >= launcherLevelRepos {
				return
			}
			if l.Level == launcher.LevelOrg {
				if o, _, _ := strings.Cut(st.Repo, "/"); !strings.EqualFold(o, l.Repo) {
					continue
				}
			}
			if !removed {
				all, err := s.Launch.Store.RepoLaunchers(ctx, st.Repo)
				if err != nil || !slices.ContainsFunc(all, func(o launcher.Launcher) bool { return o.ID == l.ID }) {
					continue // unread counts as not served: the next event writes it
				}
			}
			n++
			s.queueRepoChecks(st.Repo)
		}
	})
}

// Bounds of queueLauncherChecks: its database reads, and the repositories
// of one level it writes the checks of at once.
const (
	launcherLevelWait  = 20 * time.Second
	launcherLevelRepos = 500
)

// newLauncherSecret makes a signing secret: 32 random bytes, in hex.
func newLauncherSecret() string {
	b := make([]byte, launcherSecretBytes)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand doesn't fail on supported systems
	}
	return hex.EncodeToString(b)
}

// launcherRepo is the repository a request names in ?repo= (or, for an
// access key, its own repository), checked against the token's scope.
func launcherRepo(w http.ResponseWriter, r *http.Request, repo string) (string, bool) {
	repo = strings.TrimSpace(repo)
	if sc := scope(r); sc != "" && repo == "" {
		repo = sc
	}
	if !validRepo(repo) {
		writeErr(w, http.StatusUnprocessableEntity, launchersBadRepo)
		return "", false
	}
	return repo, inScope(w, r, repo)
}

// launcherList is the answer to GET /api/v1/launchers: the repository's
// start budget and whether its starts are paused, then its launchers.
type launcherList struct {
	Repo string `json:"repo"`
	budgetView
	Launchers []launcherView `json:"launchers"`
}
