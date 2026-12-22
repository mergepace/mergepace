package web

// The daily digest (#155; docs/digest.md): what happened in a repository
// since its last digest time (merged pull requests, Stuck now, what waits
// for people, tasks ready, agents seen, main and the running version),
// built from what Mergepace already holds. It is shown at
// /r/{owner}/{name}/digest, across a person's repositories at
// /account/digest, answered as JSON at GET /api/v1/digest, and sent once a
// day (on Mondays with "This week", #2382) by the digest webhook (digest.Webhook, a notifier connected through
// the integrations API) at the time and in the time zone the repository's
// admin picks on the Rules tab. Nothing is sent on a day when nothing
// happened and nothing is stuck.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/store"
)

const (
	// digestEvery is how often each repository is looked at for a digest
	// that is due, the repositories spread over it.
	digestEvery = 10 * time.Minute
	// digestTimeout bounds one repository's look and send.
	digestTimeout = time.Minute
	// digestQuietEvery is how often a repository with no digest webhook is
	// looked at again in requests mode (a read of saved settings only).
	digestQuietEvery = 3 * time.Hour
	// digestMergedFor is how long a read of the merged pull requests is
	// reused by the pages and the API.
	digestMergedFor = 5 * time.Minute
	// digestMax bounds the repositories whose reads and sends are kept in
	// memory.
	digestMax = 10000
	// digestPageWait bounds the reads of one repository for a page.
	digestPageWait = 20 * time.Second
)

// digestState keeps, per repository, the latest read of its merged pull
// requests (for pages and the API) and how its last send went (for the
// Rules tab). Both are bounded by digestMax.
type digestState struct {
	mu     sync.Mutex
	merged map[string]digestMerged
	sent   map[string]digestSent
	ideas  map[string]digestIdeas
	// built is each repository's last digest built for the pages and the
	// API (never the one sent, which may carry usage): the pages show it at
	// once while the newest loads (#3175). In memory only: rebuilt from the
	// code host after a restart.
	built map[string]digest.Digest
	// applied is where the changes Mergepace made for suggestions are read
	// (set by SuggestApplier): the digest and the status issue say them.
	applied atomic.Pointer[func() SuggestApplyStore]
	// facts, when set (tests), is what digestFacts answers.
	facts func(repo string, since, until time.Time, weekly bool) digest.Facts
}

// digestIdeas is the last read of a repository's improvements.
type digestIdeas struct {
	at, since time.Time
	im        *digest.Improvements
}

type digestMerged struct {
	at, since time.Time
	pulls     []digest.Pull
}

// digestSent is how the last send of a repository's digest went: its day
// (the key that sends it once), when, and the error ("" when it worked).
type digestSent struct {
	day     string
	at      time.Time
	problem string
	quiet   bool
}

func (st *digestState) init() {
	if st.merged == nil {
		st.merged, st.sent, st.ideas = map[string]digestMerged{}, map[string]digestSent{}, map[string]digestIdeas{}
	}
	if st.built == nil {
		st.built = map[string]digest.Digest{}
	}
}

// evict makes room for one more entry in m.
func evict[V any](m map[string]V) {
	if len(m) < digestMax {
		return
	}
	for k := range m { // any one: the next read or send puts it back
		delete(m, k)
		return
	}
}

// kept is repo's last digest built for the pages, if any.
func (st *digestState) kept(repo string) (digest.Digest, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.init()
	d, ok := st.built[strings.ToLower(repo)]
	return d, ok
}

// keep keeps d as its repository's last digest, unless a newer one is
// kept already, or d has parts it couldn't read (Unread) and the one kept
// has none: a half-read digest never replaces a whole one (#3214), but is
// kept when none is kept yet. At most digestMax are kept, the oldest built
// dropped first.
func (st *digestState) keep(d digest.Digest) {
	if d.Repo == "" {
		return
	}
	key := strings.ToLower(d.Repo)
	st.mu.Lock()
	defer st.mu.Unlock()
	st.init()
	if old, ok := st.built[key]; ok {
		if old.Until.After(d.Until) || (len(d.Unread) > 0 && len(old.Unread) == 0) {
			return
		}
	} else if len(st.built) >= digestMax {
		oldest, first := "", true
		for k, v := range st.built {
			if first || v.Until.Before(st.built[oldest].Until) {
				oldest, first = k, false
			}
		}
		delete(st.built, oldest)
	}
	st.built[key] = d
}

func (st *digestState) getSent(repo string) (digestSent, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.init()
	v, ok := st.sent[strings.ToLower(repo)]
	return v, ok
}

func (st *digestState) putSent(repo string, v digestSent) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.init()
	evict(st.sent)
	st.sent[strings.ToLower(repo)] = v
}

// digestSchedule is repo's send time and time zone: its digest webhook's,
// or the defaults (20:30 UTC) when it has none or they can't be read.
func digestSchedule(conn *store.Connection) digest.Schedule {
	if conn != nil {
		if sch, err := digest.ParseSchedule(conn.Options[digest.OptionAt], conn.Options[digest.OptionZone]); err == nil {
			return sch
		}
	}
	sch, _ := digest.ParseSchedule("", "")
	return sch
}

// digestConnection is repo's digest webhook connection, if any; err when
// it can't be read.
func (s *Server) digestConnection(ctx context.Context, repo string) (*store.Connection, error) {
	db := s.connectionStore()
	if db == nil {
		return nil, nil
	}
	ref, ok := s.repoRef(ctx, repo)
	if !ok {
		return nil, errors.New(errRepoIDNow)
	}
	conn, found, err := db.LevelConnection(ctx, string(levels.Repo), repoLevelID(ref.Name, ref.Host, ref.ID), digest.Name)
	if err != nil || !found {
		return nil, err
	}
	return &conn, nil
}

// mergedSince is repo's pull requests merged since since and before
// until, read through the code host (route.TeamSource), the read reused
// for digestMergedFor unless fresh. ok is false when they can't be read.
func (s *Server) mergedSince(ctx context.Context, repo string, since, until time.Time, fresh bool) ([]digest.Pull, bool) {
	if s.Router == nil {
		return nil, false
	}
	src, isTeam := s.Router.Src.(route.TeamSource)
	if !isTeam {
		return nil, false
	}
	key := strings.ToLower(repo)
	now := s.Now()
	s.digests.mu.Lock()
	s.digests.init()
	m, ok := s.digests.merged[key]
	s.digests.mu.Unlock()
	if !ok || fresh || now.Sub(m.at) > digestMergedFor || m.since.After(since) {
		owner, name, _ := strings.Cut(repo, "/")
		list, err := src.MergedSince(ctx, owner, name, since)
		if err != nil {
			s.Log.Warn("digest: couldn't read the merged pull requests", "repo", repo, "err", err)
			return nil, false
		}
		m = digestMerged{at: now, since: since}
		for _, p := range list {
			if p.MergedAt == nil {
				continue
			}
			m.pulls = append(m.pulls, digest.Pull{Number: p.Number, Title: p.Title, MergedAt: *p.MergedAt})
		}
		s.digests.mu.Lock()
		evict(s.digests.merged)
		s.digests.merged[key] = m
		s.digests.mu.Unlock()
	}
	var out []digest.Pull
	for _, p := range m.pulls {
		if !p.MergedAt.Before(since) && p.MergedAt.Before(until) {
			out = append(out, p)
		}
	}
	return out, true
}

// digestFacts gathers what repo's digest from since to until is built
// from, each part from the same reads as the repository's page. A part
// that can't be read is named in Unread, never taken as "nothing".
//
// weekly adds "This week" (weeklyReview, the numbers the Report shows).
func (s *Server) digestFacts(ctx context.Context, repo string, since, until time.Time, fresh, weekly bool) digest.Facts {
	if s.digests.facts != nil {
		return s.digests.facts(repo, since, until, weekly)
	}
	f := digest.Facts{Repo: repo, Since: since, Until: until, Running: s.commit(), Link: s.mergepaceLink(repoPath(repo) + "/digest")}
	unread := func(what string) { f.Unread = append(f.Unread, what) }
	if pulls, ok := s.mergedSince(ctx, repo, since, until, fresh); ok {
		f.Merged = pulls
	} else {
		unread("merged")
	}
	if s.Router == nil {
		f.Unread = append(f.Unread, "stuck", "needs_you", "tasks", "questions")
	} else {
		// Questions waiting: the open items with the question label (the
		// router's shared, cached list). A list that can't be read is named.
		if refs, bad, _ := s.Router.Asked(ctx, repo); bad {
			unread("questions")
		} else {
			// Questions already answered aren't waiting (as the team
			// report counts them).
			settled := s.settledQuestions(ctx, repo)
			for ref := range refs {
				if !settled[ref] {
					f.QuestionsWaiting++
				}
			}
		}
		if im, known, ok := s.improvements(ctx, repo, since, until, fresh); !ok {
			unread("improvements")
		} else if known {
			f.Improvements = im
		}
		// Tasks ready, Stuck now and Needs you are Today's own cards (the
		// same cached read and the same count, d.Waiting), so the two pages
		// never disagree (#5650).
		if d, ok := s.digestCards(ctx, repo); ok {
			f.TasksReady = d.Ready
			f.MainRed = d.Status.MainRed
			f.Stuck, f.NeedsYou = s.digestLines(repo, d)
			if d.Err != "" || d.Limited {
				unread("stuck")
				unread("needs_you")
				unread("tasks")
			} else if d.PullsUnread {
				unread("needs_you")
			}
		} else {
			unread("stuck")
			unread("needs_you")
			unread("tasks")
		}
	}
	f.Applied = s.appliedLines(ctx, repo, since, until, s.Now())
	if dp, ok := s.deployState(ctx, repo, until); !ok {
		unread("deploy")
	} else {
		f.Deploy = dp
	}
	if weekly && s.statsStore() != nil {
		if w, ok := s.digestWeek(ctx, repo, usageInDigest(ctx), func(href string) string { return s.mergepaceLink(href) }); ok {
			f.Week = w
		} else {
			unread("week")
		}
	}
	if s.SeenAgents != nil {
		list, err := s.SeenAgents.Listed(ctx, repo, s.Now)
		if err != nil {
			unread("agents")
		}
		onlyKnown := s.Settings != nil && s.Settings.For(repo).OnlyKnownAgents
		for _, a := range list {
			if !a.LastSeen.Before(since) && a.LastSeen.Before(until) {
				f.Agents = append(f.Agents, a.Name)
			}
			if !a.FirstSeen.Before(since) && a.FirstSeen.Before(until) {
				f.NewAgents = append(f.NewAgents, a.Name)
			}
			if onlyKnown && !a.Accepted() {
				f.WaitingAgents++
			}
		}
		if f.WaitingAgents > 0 {
			f.AgentsLink = s.mergepaceLink(teamPath(repo))
		}
	}
	return f
}

// withUsageKey marks a context whose digest may carry usage: the one sent
// to the destination the repository chose. The page and the API answer to
// anyone who can read the repository, and usage is for people with write
// access, so they leave it out.
type withUsageKey struct{}

func usageInDigest(ctx context.Context) bool { return ctx.Value(withUsageKey{}) != nil }

// digestNow is repo's digest from its last send time to now, kept for
// the pages (digestState.keep: never a half-read one in place of a whole
// one) unless ctx ended first. It never carries usage (usageInDigest), so
// what is kept may be shown to anyone who can read the repository.
func (s *Server) digestNow(ctx context.Context, repo string) digest.Digest {
	conn, err := s.digestConnection(ctx, repo)
	if err != nil {
		conn = nil // the default time: the page still shows the digest
	}
	now := s.Now()
	last, _ := digestSchedule(conn).Last(now)
	d := digest.Build(s.digestFacts(ctx, repo, last, now, false, conn == nil || digest.WeeklyOn(conn.Options)))
	if ctx.Err() == nil { // reads cut short (the page left, the wait ran out) would replace a whole one
		s.digests.keep(d)
	}
	return d
}

// digestView is what the digest pages show.
type digestView struct {
	Repo    string // "" on the account digest
	Repos   []digest.Digest
	Skipped int
	Unread  string
	// Part is where the page loads the newest digest from, after it shows
	// ("" once it is the newest). Kept: Repos are the last ones built, each
	// saying when. Loading names the repositories with none built yet,
	// shown as "Loading…".
	Part    string
	Kept    bool
	Loading map[string]bool
	// web is the code host's web address, for IssueURL.
	web string
}

// IssueURL is issue n's page on the code host: the best ideas are issues,
// not pull requests.
func (v *digestView) IssueURL(repo string, n int) string { return issueURL(v.web, repo, n) }

// keptView is the digest of each of repos as last built, at once: a repository
// with none built yet shows "Loading…". The newest loads from part.
func (s *Server) keptView(repo string, repos []string, part string) *digestView {
	v := &digestView{Repo: repo, Part: part, Kept: true, Repos: []digest.Digest{}, Loading: map[string]bool{}, web: s.webBase()}
	if len(repos) > digest.MaxAccountRepos {
		v.Skipped = len(repos) - digest.MaxAccountRepos
		repos = repos[:digest.MaxAccountRepos]
	}
	for _, name := range repos {
		d, ok := s.digests.kept(name)
		if !ok {
			d = digest.Digest{Repo: name}
			v.Loading[name] = true
		}
		v.Repos = append(v.Repos, d)
	}
	return v
}

// digestPage is GET /r/{owner}/{name}/digest: the last digest built, at
// once, the newest loading after it (digestPart).
func (s *Server) digestPage(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	s.render(w, "digest", "layout.html", s.page(r, pageData{Title: "Digest for " + repo, Repo: repo, Digest: s.keptView(repo, []string{repo}, repoPath(repo)+"/digest/part")}))
}

// digestPart is GET /r/{owner}/{name}/digest/part, with the page's access
// check: the newest digest, which the page swaps in. Opened without
// script (the page's link), it is the whole page.
func (s *Server) digestPart(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	// Read with the signed-in person's own token when they have one
	// (#4243), so the installation's limit stays for merges and starts.
	ctx, cancel := context.WithTimeout(s.asPerson(integration.WithCaller(r.Context(), "page"), r, repo), digestPageWait)
	defer cancel()
	v := &digestView{Repo: repo, Repos: []digest.Digest{s.digestNow(ctx, repo)}}
	s.digestPartShow(w, r, pageData{Title: "Digest for " + repo, Repo: repo, Digest: v})
}

// accountDigestPage is GET /account/digest: the last digest built of each
// repository the person can see, up to digest.MaxAccountRepos, at once,
// the newest loading after it (accountDigestPart).
func (s *Server) accountDigestPage(w http.ResponseWriter, r *http.Request) {
	repos := s.myReposNow(r)
	s.render(w, "digest", "layout.html", s.page(r, pageData{Title: "Your digest", Repos: repos, Digest: s.keptView("", repos, "/account/digest/part")}))
}

// accountDigestPart is GET /account/digest/part: the newest digest of each
// repository the person can see, built a few at a time.
func (s *Server) accountDigestPart(w http.ResponseWriter, r *http.Request) {
	repos := s.myReposNow(r)
	ctx, cancel := context.WithTimeout(integration.WithCaller(r.Context(), "page"), digestPageWait)
	defer cancel()
	a := s.accountDigest(ctx, r, repos)
	s.digestPartShow(w, r, pageData{Title: "Your digest", Repos: repos, Digest: &digestView{Repos: a.Repos, Skipped: a.Skipped}})
}

// digestPartShow answers a part: the digests alone for the page's script,
// the whole page otherwise.
func (s *Server) digestPartShow(w http.ResponseWriter, r *http.Request, d pageData) {
	w.Header().Set("Cache-Control", "no-store")
	d.Digest.web = s.webBase()
	if isHX(r) {
		s.render(w, "digest", "digest-part", d.Digest)
		return
	}
	s.render(w, "digest", "layout.html", s.page(r, d))
}

// accountDigest is the digest of each of repos, up to
// digest.MaxAccountRepos, built a few at a time. With r (a page request),
// each repository is read with the signed-in person's own token where they
// have one (asPerson); nil reads as the installation (the API).
func (s *Server) accountDigest(ctx context.Context, r *http.Request, repos []string) digest.Account {
	a := digest.Account{Until: s.Now().UTC(), Repos: []digest.Digest{}}
	if len(repos) > digest.MaxAccountRepos {
		a.Skipped = len(repos) - digest.MaxAccountRepos
		repos = repos[:digest.MaxAccountRepos]
	}
	out := make([]digest.Digest, len(repos))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for i, repo := range repos {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			rctx := ctx
			if r != nil {
				rctx = s.asPerson(ctx, r, repo)
			}
			safe.Step(rctx, "digest", func() { out[i] = s.digestNow(rctx, repo) })
		}()
	}
	wg.Wait()
	for _, d := range out {
		if d.Repo != "" {
			a.Repos = append(a.Repos, d)
		}
	}
	return a
}

// apiDigest is GET /api/v1/digest: ?repo=owner/name for one repository
// (with the same access as /api/v1/status, and a worker key only for the
// repositories it serves), or, without it, the digest
// of every repository the caller's own key works on (a person's key, as
// for /api/v1/notifications).
func (s *Server) apiDigest(w http.ResponseWriter, r *http.Request) {
	repo := r.URL.Query().Get("repo")
	if repo != "" {
		if !validRepo(repo) {
			writeErr(w, http.StatusUnprocessableEntity, `Send "repo" as owner/name, for example ?repo=acme/app, or leave it out for all your repositories.`)
			return
		}
		if !inScope(w, r, repo) {
			return
		}
		if c, key := keyClaims(r); key && c.Kind == agenttoken.KindWorker && !c.Serves(repo) {
			writeErr(w, http.StatusForbidden, "This key works only on the repositories you picked when you ran mergepace login. Send one of them as \"repo\".")
			return
		}
		writeJSON(w, http.StatusOK, s.digestNow(r.Context(), repo))
		return
	}
	c, key := keyClaims(r)
	personal := key && c.ID != 0 && !c.Owned &&
		((c.Kind == "" && c.Repo != "") || (c.Kind == agenttoken.KindWorker && len(c.Repos) > 0))
	if !personal {
		writeErr(w, http.StatusForbidden, `The digest of all your repositories is a person's own: call with the key mergepace login made for you while signed in with GitHub, or send "repo" for one repository.`)
		return
	}
	repos := c.Repos
	if c.Kind != agenttoken.KindWorker {
		repos = []string{c.Repo}
	}
	writeJSON(w, http.StatusOK, s.accountDigest(r.Context(), nil, repos))
}

// digestSettings is the Rules tab's "Daily digest" card.
type digestSettings struct {
	Repo      string
	Connected bool
	// CanEdit: the person may set it (an admin, signed in, with the
	// database and MERGEPACE_TOKEN_KEY); Off says why not when an admin
	// can't.
	CanEdit bool
	Off     string
	Fields  integrationFieldsView
	// BrowserZone: nothing is saved yet, so the page picks the browser's
	// time zone in the list (timeScript).
	BrowserZone bool
	// Made is the signing secret, shown this once; Notice and Problem say
	// how the last press went.
	Made    string
	Notice  string
	Problem string
	// Last is how the last send went, in words ("" before any).
	Last string
}

// digestNoticeKey carries a press's outcome to the Rules page it renders.
type digestNoticeKey struct{}

// digestCard is the Rules tab's "Daily digest" card for repo.
func (s *Server) digestCard(r *http.Request, repo string, canEdit bool) *digestSettings {
	if _, ok := s.connectables().Lookup(digest.Name); !ok {
		return nil
	}
	conn, connErr := s.digestConnection(r.Context(), repo)
	spec := (&digest.Webhook{}).Spec()
	if c, ok := s.connectables().Lookup(digest.Name); ok {
		spec = c.Spec()
	}
	v := &digestSettings{Repo: repo, Connected: conn != nil, Fields: s.integrationFields(spec, conn), BrowserZone: conn == nil}
	switch {
	case s.connectionStore() == nil:
		v.Off = integrationsNoDB
	case s.Launch.Sealer == nil:
		v.Off = integrationsNoKey
	case s.Auth == nil:
		v.Off = "The daily digest is set by an admin of the repository, signed in with GitHub. Sign-in with GitHub is off on this server; whoever runs the server can turn it on."
	case connErr != nil:
		v.Off = integrationsNoDBNow
	default:
		v.CanEdit = canEdit
	}
	if sent, ok := s.digests.getSent(repo); ok {
		switch {
		case sent.problem != "":
			v.Last = "The last digest wasn't sent (" + whenText(sent.at) + "): " + sent.problem
		case sent.quiet:
			v.Last = "Nothing happened and nothing was stuck on " + sent.day + ", so no digest was sent."
		default:
			v.Last = "Last sent " + whenText(sent.at) + "."
		}
	}
	if n, ok := r.Context().Value(digestNoticeKey{}).(*digestSettings); ok {
		v.Made, v.Notice, v.Problem = n.Made, n.Notice, n.Problem
	}
	return v
}

// digestPress is POST /r/{owner}/{name}/digest/settings: Save, Send a
// test or Stop sending, from the Rules tab. Each goes through the
// integrations API's own handler (integrations.go), so the checks are the
// same: an admin signed in with GitHub, asked fresh, the options checked
// against the Spec, the secret made, sealed and shown once.
func (s *Server) digestPress(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	if _, ok := s.connectables().Lookup(digest.Name); !ok {
		s.notFound(w, r)
		return
	}
	var method, suffix, refused string
	var body []byte
	adds, action := true, access.Connect
	var h func(http.ResponseWriter, *http.Request, integrationCall)
	switch r.PostFormValue("action") {
	case "save":
		opts := map[string]string{}
		for _, k := range []string{digest.OptionURL, digest.OptionAt, digest.OptionZone, digest.OptionWeekly} {
			opts[k] = r.PostFormValue("option:" + k)
		}
		// An empty address would save a digest that can't be sent.
		if strings.TrimSpace(opts[digest.OptionURL]) == "" {
			refused = "Add an address to send the digest to."
		}
		body, _ = json.Marshal(map[string]any{"options": opts})
		method, h = http.MethodPut, s.putIntegration
	case "test":
		method, suffix, h = http.MethodPost, "/test", s.testIntegration
	case "remove":
		method, h, adds = http.MethodDelete, s.deleteIntegration, false
	default:
		http.Error(w, "Press Save, Send a test or Stop sending on the Rules tab.", http.StatusBadRequest)
		return
	}
	if refused != "" {
		s.digestShow(w, r, repo, &digestSettings{Problem: refused}, http.StatusUnprocessableEntity)
		return
	}
	req := r.Clone(r.Context())
	req.Method, req.Body, req.ContentLength = method, io.NopCloser(bytes.NewReader(body)), int64(len(body))
	req.URL.Path = "/api/v1/repos/" + repo + "/integrations/" + digest.Name + suffix
	req.SetPathValue("integration", digest.Name)
	rec := &recorded{header: http.Header{}}
	s.integrationAPI(adds, action, h)(rec, req)
	var ans struct {
		Error   string            `json:"error"`
		OK      *bool             `json:"ok"`
		Message string            `json:"message"`
		Made    map[string]string `json:"made"`
	}
	_ = json.Unmarshal(rec.body.Bytes(), &ans)
	n := &digestSettings{}
	switch {
	case rec.code >= 300:
		n.Problem = ans.Error
		if n.Problem == "" {
			n.Problem = integrationsCantDo
		}
	case ans.OK != nil && !*ans.OK:
		n.Problem = ans.Message
	case ans.OK != nil:
		n.Notice = ans.Message
	case method == http.MethodDelete:
		n.Notice = "The daily digest is off, and its signing secret is deleted."
	default:
		wctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		s.wakeDigest(wctx, repo) // requests mode: look at the new time now, not in hours
		cancel()
		n.Notice = "Saved. The digest is sent once a day at the time you picked."
		if made := ans.Made[digest.SecretKey]; made != "" {
			n.Made = made
			n.Notice = "Saved. Copy the signing secret now: Mergepace shows it only this once. Your address can check each message's " + digest.SignatureHeader + " with it."
		}
	}
	code := http.StatusOK
	if rec.code == http.StatusUnprocessableEntity {
		code = rec.code // the options were refused
	}
	s.digestShow(w, r, repo, n, code)
}

// digestShow answers a press with its outcome n. A refused address answers
// 422 on the full page; the card swapped in with script answers 200 whatever the
// outcome, as htmx drops any other answer and the card says why.
func (s *Server) digestShow(w http.ResponseWriter, r *http.Request, repo string, n *digestSettings, code int) {
	page := r.Clone(context.WithValue(r.Context(), digestNoticeKey{}, n))
	page.Method, page.Form, page.PostForm = http.MethodGet, nil, nil
	page.URL.RawQuery = ""
	w.Header().Set("Cache-Control", "no-store") // the secret, shown once
	if isHX(r) && r.Header.Get("HX-Target") == "digest" {
		// With script, only the digest card is swapped, whatever the
		// outcome (a refusal is said inside it: htmx drops other answers).
		admin, _ := s.mayEdit(r.Context(), r, repo)
		if card := s.digestCard(page, repo, admin); card != nil {
			s.renderHX(w, r, "rules", "digest-card", card)
			return
		}
	}
	if code != http.StatusOK {
		w.WriteHeader(code)
	}
	s.renderRules(w, page, repo, nil, nil)
}

// recorded keeps what an integrations API handler answered, for the page.
type recorded struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (r *recorded) Header() http.Header { return r.header }
func (r *recorded) WriteHeader(code int) {
	if r.code == 0 {
		r.code = code
	}
}
func (r *recorded) Write(b []byte) (int, error) {
	if r.code == 0 {
		r.code = http.StatusOK
	}
	return r.body.Write(b)
}

// digestRoutes registers the digest's pages, its API and the Rules tab's
// card.
func (s *Server) digestRoutes(mux *http.ServeMux) {
	mux.Handle("GET /r/{owner}/{name}/digest", s.ui(s.digestPage))
	mux.Handle("GET /r/{owner}/{name}/digest/part", s.ui(s.digestPart))
	mux.Handle("GET /account/digest", s.ui(s.accountDigestPage))
	mux.Handle("GET /account/digest/part", s.ui(s.accountDigestPart))
	mux.Handle("POST /r/{owner}/{name}/digest/settings", s.ui(s.digestPress))
	mux.Handle("GET /api/v1/digest", s.auth(apiCaller(s.apiDigest)))
}

// KeepDigests sends each repository's digest once a day, at its time in
// its time zone (plus its own few minutes, digest.Offset), until ctx
// ends: a round every digestEvery, the repositories spread evenly over it.
// A day's digest is sent once across restarts and server copies
// (EventOnce, the key digest:<repo>:<day>), and not at all when nothing
// happened and nothing is stuck. Only one server copy should run it
// (store.RunAlone); without the GitHub App (the installed repositories),
// the connections store or the digest webhook, it returns at once.
func (s *Server) KeepDigests(ctx context.Context) {
	if s.App == nil || s.connectionStore() == nil || s.Launch.Sealer == nil {
		return
	}
	hook, ok := s.connectables().Lookup(digest.Name)
	if !ok {
		return
	}
	w, ok := hook.(*digest.Webhook)
	if !ok {
		return
	}
	if s.requestsMode() && s.Due != nil {
		s.keepDigestJob(integration.WithPriority(integration.WithCaller(ctx, "digest"), integration.Background), w)
		return
	}
	wait := func(d time.Duration) bool {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
			return true
		}
	}
	if !wait(rand.N(digestEvery / 4)) {
		return
	}
	for {
		lctx, cancel := context.WithTimeout(ctx, digestTimeout)
		repos, err := s.App.InstalledRepos(lctx)
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				s.Log.Warn("digest: couldn't list the installed repositories; trying again next round", "err", err)
			}
			if !wait(digestEvery) {
				return
			}
			continue
		}
		gap := digestEvery
		if len(repos) > 0 {
			gap = digestEvery / time.Duration(len(repos))
		}
		for _, repo := range repos {
			safe.Step(ctx, "digest", func() {
				rctx, cancel := context.WithTimeout(integration.WithPriority(integration.WithCaller(ctx, "digest"), integration.Background), digestTimeout)
				defer cancel()
				s.sendDigest(rctx, w, repo)
			})
			if !wait(gap) {
				return
			}
		}
		if len(repos) == 0 && !wait(gap) {
			return
		}
	}
}

// digestJobName names the digest's due-work job and its saved rows.
const digestJobName = "daily-digests"

// keepDigestJob is KeepDigests in requests mode (#4895): no timer. The
// digest is one job on the server's scheduler, one pair per installed
// repository, due at that repository's send time (the same hour as the
// loop), so the pair's lease, not store.RunAlone, keeps two copies from
// sending at once; EventOnce still makes a day's digest one send. Saving a
// repository's digest settings wakes its pair. It returns when ctx ends.
func (s *Server) keepDigestJob(ctx context.Context, w *digest.Webhook) {
	s.registerDigestJob(w)
	<-ctx.Done()
}

// registerDigestJob adds the job to the scheduler.
func (s *Server) registerDigestJob(w *digest.Webhook) {
	err := s.Due.Register(duework.Job{
		Name:  digestJobName,
		Repos: s.App.InstalledRepos,
		Run: func(rctx context.Context, repo string, now time.Time) (time.Time, error) {
			return s.digestJobRun(integration.WithPriority(integration.WithCaller(rctx, "digest"), integration.Background), w, repo, now)
		},
	})
	if err != nil {
		s.Log.Warn("digest: couldn't register its job", "err", err)
	}
}

// digestJobRun is one run of the job for repo: it sends the digest when one
// is due, and says when the pair is next due: a retry in digestEvery while
// today's send hasn't gone (the reads ran out of time), else the next send
// time, or digestQuietEvery when the repository has no digest webhook (a
// save wakes it sooner).
func (s *Server) digestJobRun(ctx context.Context, w *digest.Webhook, repo string, now time.Time) (time.Time, error) {
	// A send started in a request's ~200 ms slice is cut off on a slow
	// receiver or a busy server, and a cut-off send is recorded as the day's
	// (at most once: it may have been acted on), so that day's digest would
	// never go out (#6603). While ticks come, leave the send to the next one,
	// which has digestTimeout for it.
	if inSlice(ctx) && s.tickRecently() && s.digestMaySend(ctx, repo, now) {
		return now.Add(digestToTick), nil
	}
	safe.Step(ctx, "digest", func() {
		rctx, cancel := context.WithTimeout(ctx, digestTimeout)
		defer cancel()
		s.sendDigest(rctx, w, repo)
	})
	if ctx.Err() != nil {
		if inSlice(ctx) {
			// A request's slice ran out of time: not the job's failure, so no
			// backoff pushes the next run out (main, 2026-12-15).
			return now.Add(digestToTick), nil
		}
		return time.Time{}, ctx.Err()
	}
	cctx, cancel := context.WithTimeout(ctx, digestTimeout)
	defer cancel()
	conn, err := s.digestConnection(cctx, repo)
	if err != nil {
		return time.Time{}, err
	}
	if conn == nil || conn.RevokedAt != nil || conn.SealedSecret == nil {
		return now.Add(digestQuietEvery), nil
	}
	sch := digestSchedule(conn)
	if due, _, ok := sch.Due(repo, now); ok {
		if last, sent := s.digests.getSent(repo); !sent || last.day != sch.Day(due) {
			return now.Add(digestEvery), nil // not sent yet: try again while it is still due
		}
	}
	last, _ := sch.Last(now.Add(-digest.Offset(repo)))
	next, _ := sch.Last(last.Add(26 * time.Hour)) // the next send time: days are 23 to 25 hours
	return next.Add(digest.Offset(repo)), nil
}

// wakeDigest asks for repo's digest to be looked at now (requests mode),
// after its settings were saved.
func (s *Server) wakeDigest(ctx context.Context, repo string) {
	if !s.requestsMode() || s.Due == nil {
		return
	}
	if err := s.Due.Wake(ctx, digestJobName, strings.ToLower(repo)); err != nil && ctx.Err() == nil {
		s.Log.Warn("digest: couldn't ask for a look; the next run reads the settings", "repo", repo, "err", err)
	}
}

// digestToTick is when a digest left to the tick is due again: the next
// tick, which comes every minute.
const digestToTick = time.Minute

// digestMaySend says whether repo may have a digest due now that hasn't
// been sent (or tried) for its day. A read that fails or runs out of time
// says true: in a slice the job can't tell, so it leaves the send to the
// tick rather than start one it might cut off (main, 2026-12-15).
func (s *Server) digestMaySend(ctx context.Context, repo string, now time.Time) bool {
	conn, err := s.digestConnection(ctx, repo)
	if err != nil {
		return true
	}
	if conn == nil || conn.RevokedAt != nil || conn.SealedSecret == nil {
		return false
	}
	sch := digestSchedule(conn)
	due, _, ok := sch.Due(repo, now)
	if !ok {
		return false
	}
	last, sent := s.digests.getSent(repo)
	return !sent || last.day != sch.Day(due)
}

// sendDigest sends repo's digest through w when one is due and hasn't
// been sent for its day.
func (s *Server) sendDigest(ctx context.Context, w *digest.Webhook, repo string) {
	conn, err := s.digestConnection(ctx, repo)
	if err != nil {
		s.Log.Warn("digest: couldn't read the repository's digest webhook", "repo", repo, "err", err)
		return
	}
	if conn == nil || conn.RevokedAt != nil || conn.SealedSecret == nil {
		return
	}
	now := s.Now()
	sch := digestSchedule(conn)
	due, since, ok := sch.Due(repo, now)
	if !ok {
		return
	}
	day := sch.Day(due)
	if last, ok := s.digests.getSent(repo); ok && last.day == day {
		return
	}
	d := digest.Build(s.digestFacts(context.WithValue(ctx, withUsageKey{}, true), repo, since, now, true, digest.WeeklyOn(conn.Options) && sch.Weekly(due)))
	if ctx.Err() != nil {
		return // the reads ran out of time: tried again next round
	}
	first, ok := s.firstDigest(ctx, repo, day)
	if !ok {
		return // the database didn't answer: tried again next round
	}
	if !first { // sent (or found quiet) before a restart
		s.digests.putSent(repo, digestSent{day: day, at: now, quiet: d.Quiet()})
		return
	}
	if d.Quiet() {
		s.digests.putSent(repo, digestSent{day: day, at: now, quiet: true})
		return
	}
	secrets, err := openSecrets(ctx, s.Launch.Sealer, *conn)
	if err != nil {
		problem := "its signing secret can't be opened. Save the daily digest again on the Rules tab."
		if !errors.Is(err, secret.ErrCantOpen) {
			problem = "Mergepace couldn't read its signing secret."
		}
		s.Log.Warn("digest: couldn't open the signing secret", "repo", repo, "err", err)
		s.digests.putSent(repo, digestSent{day: day, at: now, problem: problem})
		return
	}
	spec := w.Spec()
	g := s.connectionGuard(repo, spec, *conn, "", "Mergepace")
	err = w.Send(integration.WithGuard(ctx, g), integration.Connection{Options: conn.Options, Scope: conn.Scope, Secrets: secrets}, d)
	if err != nil {
		problem := hideSecrets(err.Error(), secrets)
		s.Log.Warn("digest: send failed", "repo", repo, "err", problem)
		s.digests.putSent(repo, digestSent{day: day, at: now, problem: problem})
		return
	}
	s.digests.putSent(repo, digestSent{day: day, at: now})
}

// firstDigest claims the send of repo's digest for day across server
// copies and restarts (EventOnce). Without a database, in memory only
// (the caller's own record). ok is false when the database can't answer:
// nothing is sent now, and the next round tries again.
func (s *Server) firstDigest(ctx context.Context, repo, day string) (first, ok bool) {
	if s.EventOnce == nil {
		return true, true
	}
	cctx, cancel := context.WithTimeout(ctx, eventOnceWait)
	defer cancel()
	first, err := s.EventOnce.ClaimEventOnce(cctx, repo, "digest:"+strings.ToLower(repo)+":"+day, s.Now())
	if errors.Is(err, ErrNoDatabase) {
		return true, true
	}
	if err != nil {
		s.Log.Warn("digest: couldn't check whether today's digest was sent; trying again next round", "repo", repo, "err", err)
		return false, false
	}
	return first, true
}

// ideaIssues is the optional part of the router's source that lists the
// issues carrying a label in any state, changed since a time (the GitHub
// client is one). A source without it leaves the Improvements line out.
type ideaIssues interface {
	LabelledSince(ctx context.Context, owner, name, label string, since time.Time) ([]github.Issue, error)
}

const (
	// maxIdeaReads bounds the ideas whose comments one read opens; more
	// changed ideas in the time and the line isn't given (unread), never a
	// part of it.
	maxIdeaReads = 30
	// maxIdeaLookups bounds the write-access lookups of one read.
	maxIdeaLookups = 20
)

// improvements counts the planner's ideas in [since, until): "idea" issues
// opened, and those the planner accepted ("Accepted:") or didn't take
// ("Not taken:") in a comment written in that time by an account with write
// access (a comment from anyone else is outside text and never counts).
// known is false when the source can't list issues (the line is left
// out); ok is false when a read failed (named in Unread, never taken as
// none). The best are the newest accepted ones. Comment text is never kept.
func (s *Server) improvements(ctx context.Context, repo string, since, until time.Time, fresh bool) (im *digest.Improvements, known, ok bool) {
	if s.Router == nil {
		return nil, false, true
	}
	lister, isLister := s.Router.Src.(ideaIssues)
	commenter, isCommenter := s.Router.Src.(interface {
		IssueComments(ctx context.Context, owner, name string, number int) ([]github.Comment, error)
	})
	trust, isTrust := s.Router.Src.(route.IssueTrust)
	if !isLister || !isCommenter || !isTrust {
		return nil, false, true
	}
	key, now := strings.ToLower(repo), s.Now()
	s.digests.mu.Lock()
	s.digests.init()
	c, cached := s.digests.ideas[key]
	s.digests.mu.Unlock()
	if cached && !fresh && c.since.Equal(since) && now.Sub(c.at) < digestMergedFor {
		return c.im, true, true
	}
	owner, name, _ := strings.Cut(repo, "/")
	issues, err := lister.LabelledSince(ctx, owner, name, route.IdeaLabel, since)
	if err != nil {
		s.Log.Warn("digest: couldn't read the ideas", "repo", repo, "err", err)
		return nil, false, false
	}
	im = &digest.Improvements{Best: []digest.Idea{}}
	// accepted holds each accepted idea with its accepting comment's time:
	// the best are the newest accepted, by that time, not by the issue
	// list's last-updated order.
	type acceptedIdea struct {
		idea digest.Idea
		at   time.Time
	}
	var accepted []acceptedIdea
	writers := map[string]bool{}
	lookups, reads := 0, 0
	// isWriter: every account is looked up, whatever its association (a
	// member or collaborator can have read access only, and GitHub shows
	// a member whose membership is private as a contributor, #524); a
	// failed lookup counts as no write access. ok is false when the
	// lookups ran out: the comment is unchecked, so the line is unread
	// rather than undercounted.
	isWriter := func(cm github.Comment) (writer, ok bool) {
		login := strings.ToLower(cm.User.Login)
		if login == "" || strings.HasSuffix(login, "[bot]") {
			return false, true
		}
		if w, seen := writers[login]; seen {
			return w, true
		}
		if lookups == maxIdeaLookups {
			return false, false
		}
		lookups++
		perm, _, err := trust.Permission(ctx, owner, name, cm.User.Login)
		writers[login] = err == nil && (perm == "write" || perm == "maintain" || perm == "admin")
		return writers[login], true
	}
	for _, is := range issues {
		if is.PullRequest != nil {
			continue
		}
		if !is.CreatedAt.Before(since) && is.CreatedAt.Before(until) {
			im.Ideas++
		}
		if reads == maxIdeaReads {
			s.Log.Warn("digest: too many ideas changed to read their comments", "repo", repo)
			return nil, false, false
		}
		reads++
		comments, err := commenter.IssueComments(ctx, owner, name, is.Number)
		if err != nil {
			s.Log.Warn("digest: couldn't read an idea's comments", "repo", repo, "err", err)
			return nil, false, false
		}
		// The newest decision comment in the time counts: one per idea.
		for i := len(comments) - 1; i >= 0; i-- {
			cm := comments[i]
			if cm.CreatedAt.Before(since) || !cm.CreatedAt.Before(until) {
				continue
			}
			body := strings.TrimSpace(cm.Body)
			isAccept := hasPrefixFold(body, "Accepted:")
			if !isAccept && !hasPrefixFold(body, "Not taken:") {
				continue
			}
			writer, ok := isWriter(cm)
			if !ok {
				s.Log.Warn("digest: too many accounts to check for write access", "repo", repo)
				return nil, false, false
			}
			if !writer {
				continue
			}
			if isAccept {
				im.Accepted++
				accepted = append(accepted, acceptedIdea{digest.Idea{Number: is.Number, Title: is.Title}, cm.CreatedAt})
			} else {
				im.NotTaken++
			}
			break
		}
	}
	sort.SliceStable(accepted, func(i, j int) bool { return accepted[i].at.After(accepted[j].at) })
	for _, a := range accepted {
		if len(im.Best) == digest.MaxBest {
			break
		}
		im.Best = append(im.Best, a.idea)
	}
	s.digests.mu.Lock()
	evict(s.digests.ideas)
	s.digests.ideas[key] = digestIdeas{at: now, since: since, im: im}
	s.digests.mu.Unlock()
	return im, true, true
}

// hasPrefixFold reports whether s starts with prefix, in any case.
func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

// deployState is whether repo's default branch's newest commit is deployed,
// from the saved deploy fact (#860), at until. nil (with ok) when Mergepace
// doesn't know: no fact yet, not read yet, or a repository where no deploy
// was ever seen (then "not deployed" would only mislead). ok is false when
// the fact can't be read.
func (s *Server) deployState(ctx context.Context, repo string, until time.Time) (dp *digest.Deploy, ok bool) {
	if s.Deploys == nil {
		return nil, true
	}
	f, found, err := s.Deploys.DeployFact(ctx, repo)
	if err != nil {
		s.Log.Warn("digest: couldn't read the deploy fact", "repo", repo, "err", err)
		return nil, false
	}
	if !found || f.Commit == "" || f.Checked.IsZero() {
		return nil, true
	}
	if f.Deployed {
		return &digest.Deploy{Live: true}, true
	}
	if f.LastDeploy.IsZero() {
		return nil, true
	}
	from := f.CIPassed // the clock deploy_missing uses; else when it became the newest
	if from.IsZero() {
		from = f.First
	}
	return &digest.Deploy{Minutes: int(until.Sub(from) / time.Minute)}, true
}

// digestCards is repo's Today cards as last read (waiting for the read
// when there are none yet): the one source of the digest's numbers.
func (s *Server) digestCards(ctx context.Context, repo string) (liveData, bool) {
	// The same freshness Today's actions use: cards older than liveMaxAge
	// are read again first, so a digest never shows a number Today dropped.
	res, ok := s.liveWaitFor(ctx, nil, repo)
	return res.d, ok && !res.unreadable
}

// digestLines are Today's Stuck now rows and Needs you rows in the digest's
// lines, in the words Today uses. Needs you has exactly d.Waiting lines.
func (s *Server) digestLines(repo string, d liveData) (stuckNow, needs []digest.Line) {
	home := s.mergepaceLink(repoPath(repo))
	for _, it := range d.Stuck {
		stuckNow = append(stuckNow, digest.Line{Text: it.Why, Link: home})
	}
	for _, p := range d.Over.ForYou {
		needs = append(needs, digest.Line{Text: "#" + strconv.Itoa(p.Number) + " " + p.Needs + ".", Link: p.Link})
	}
	if d.heldItem() > 0 {
		needs = append(needs, digest.Line{Text: d.HeldTitle() + ".", Link: home})
	}
	for _, r := range d.Reached {
		needs = append(needs, digest.Line{Text: r.Text, Link: s.mergepaceLink(r.Link)})
	}
	for _, it := range d.stuckForYou() {
		needs = append(needs, digest.Line{Text: it.Why, Link: home})
	}
	if d.SetupReq() > 0 {
		needs = append(needs, digest.Line{Text: "Setup isn't finished.", Link: s.mergepaceLink(repoPath(repo) + "/setup")})
	}
	return stuckNow, needs
}
