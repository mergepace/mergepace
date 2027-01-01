package sim

// The fake code host: the parts of the GitHub REST API Mergepace and the
// fake agents use, over repositories kept in memory, with an hourly call
// budget and secondary limits per installation (one per owner), and fake CI
// (runners, run time, failures and flaky runs). Its clock is the
// simulation's, so a simulated hour passes in a moment.

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
)

// Tokens the fake host tells apart: Mergepace's own (counted per
// installation against the limits) and the agents' (their person's token,
// counted on its own).
const (
	serverToken = "sim-mergepace"
	agentToken  = "sim-agents"
)

// agentLogin is the account the fake agents work as: they open the pull
// requests and write and commit their commits.
const agentLogin = "sim-agent"

// accountID is the fake host's account ID for login.
func accountID(login string) int64 {
	if login == agentLogin {
		return 7
	}
	return int64(fnv64([]byte(login))%1_000_000) + 1000
}

// account is login as the API shows an account.
func account(login string) jsonObj {
	return jsonObj{"login": login, "id": accountID(login), "type": "User"}
}

// commit is who made a commit: the accounts of its author and committer.
type commit struct {
	Author, Committer string
}

// status is a commit status, as an outside CI (or anyone) posts it.
type status struct {
	State, Context, Creator string
	At                      time.Time
}

// HostLimits are the code host's limits on Mergepace's own calls, per
// installation.
type HostLimits struct {
	// Hourly is the call budget an hour (GitHub: 5,000 to 15,000).
	Hourly int
	// WritesPerMinute and WritesPerHour are the secondary limits on calls
	// that create content (GitHub: about 80 and 500).
	WritesPerMinute int
	WritesPerHour   int
	// Concurrent is how many of Mergepace's calls may be in flight at once
	// per installation (GitHub's secondary limit on requests at once: about
	// 100); a call over it is refused as a secondary limit. 0 means no
	// limit.
	Concurrent int
}

// CI is the fake CI.
type CI struct {
	// RunTime is how long one run takes once it has a runner.
	RunTime time.Duration
	// Runners is how many runs can go at once per repository; 0 means no
	// limit.
	Runners int
	// FailRate is the share of pushes whose CI fails until they are fixed.
	FailRate float64
	// FlakyRate is the share of runs that fail and pass when run again.
	FlakyRate float64
}

type ciRun struct {
	id       int64
	sha      string
	branch   string // "main" for pushes to main
	queued   time.Time
	started  time.Time // zero while queued
	done     time.Time // zero while running
	end      time.Time // when it will be done, once started
	failing  bool      // decided when queued
	conclude string    // "success" or "failure" once done
	// workflow is the workflow run this is an attempt of (0: its own id),
	// attempt which attempt (0: the first), tests the tests a failed
	// attempt names (flaky.go), rerun whether a re-run of it is made when
	// it fails.
	workflow int64
	attempt  int
	tests    []string
	rerun    bool
}

type review struct {
	ID     int64
	State  string
	Commit string
	Login  string
	At     time.Time
}

type pull struct {
	Number int
	Branch string
	Head   string
	Base   string // its base branch; "" is main
	// BaseChanges are when its base was changed (PATCH base), oldest
	// first: its timeline's base_ref_changed events.
	BaseChanges []time.Time
	Body        string
	Title       string
	Files       []string
	Created     time.Time
	Updated     time.Time
	Closed      *time.Time
	Merged      *time.Time
	Reviews     []review
	// Commits are its commits' SHAs, oldest first; the last is Head.
	Commits []string
	// broken is true while the head would fail CI for real (not a flake).
	broken bool
}

type issue struct {
	Number  int
	Title   string
	Body    string
	Labels  []string
	Created time.Time
	Closed  bool
}

type repo struct {
	name    string
	id      int
	next    int // next issue or pull request number
	issues  map[int]*issue
	pulls   map[int]*pull
	runs    []*ciRun // newest last
	files   []string // the files on main
	mainSHA string
	shas    int
	// commits is who made each commit pushed to a pull request; a commit
	// not in it (main's) was made by agentLogin.
	commits map[string]commit
	// statuses are the commit statuses posted on each SHA, oldest first.
	statuses map[string][]status
	// posted are the check runs Mergepace's App posted (Config.Checks), by
	// head SHA, oldest first.
	posted map[string][]jsonObj
	// redSince is when main's CI last turned red (zero while it is green);
	// redTotal and redLongest are the red time of the runs that ended it.
	mainRuns             int         // runs queued on main so far
	mainDoneID           int64       // the newest run on main that has finished
	mainBroken           bool        // main's code is broken (Config.MainRedAt) until a fix-main pull request merges
	fixMainAt            []time.Time // when fix-main pull requests were opened
	flaky                flakyMain
	redSince             time.Time
	redTotal, redLongest time.Duration
	// branches are the branches made through the API (a merge train's),
	// by name; trees the tree of each commit a merge into one, or a commit
	// made through the API, made, and made the message and parents of
	// each.
	branches map[string]*branch
	trees    map[string]string
	made     map[string]madeCommit
	// ciStarts counts the CI runs started on each branch made through the
	// API (#1168). CI runs on every branch: each push to one starts a run,
	// unless its head commit's message says "[skip ci]", as GitHub
	// Actions does.
	ciStarts map[string]int
}

// madeCommit is a commit made through the API: its message and parents.
type madeCommit struct {
	message string
	parents []string
	files   []string // what it changes, when a test says so
}

// branch is a branch made through the API: its head, the pull request
// heads merged into it, oldest first, and the files they changed.
type branch struct {
	head   string
	merged []string
	files  map[string]bool
}

type install struct {
	calls       int // all of Mergepace's calls
	hourStart   time.Time
	hourCalls   int
	writesMin   []time.Time
	writesHour  []time.Time
	limited     int // answers that were a limit
	notModified int // 304 answers, not counted against the budget
	secondary   int // of which secondary
	agentCalls  int
	inFlight    int       // Mergepace's calls in flight now
	limitedAt   time.Time // when the hourly budget last refused a call
}

// Host is the fake code host.
type Host struct {
	now    func() time.Time
	limits HostLimits
	ci     CI
	// upToDate: the default branch requires pull requests to be up to date
	// (Config.UpToDate). Set before the host serves.
	upToDate bool
	// redAt: from the nth run on each repository's main, main's runs fail until a fix-main pull request merges (Config.MainRedAt).
	// Set before the host serves.
	redAt int
	// flakyCfg: main's flaky tests (Config.FlakyMain). Set before the host serves.
	flakyCfg FlakyMain
	// taskLabel is the label of the repositories' task issues.
	taskLabel string

	mu       sync.Mutex
	rng      *rand.Rand
	repos    map[string]*repo // lower-case owner/name
	installs map[string]*install
	runID    int64
	reviewID int64
	unknown  map[string]int // paths it doesn't serve, by shape
	srv      *httptest.Server
	hc       *http.Client    // trusts srv's certificate (Client)
	waits    []time.Duration // runner waits of runs started
	// events are what the host would send as webhooks (Config.Checks),
	// oldest first, until the run takes them (takeEvents).
	events     []hostEvent
	hooks      bool // events are kept (Config.Checks)
	checkPosts int  // check runs the App created or changed
}

func newHost(now func() time.Time, limits HostLimits, ci CI, seed uint64) *Host {
	h := &Host{now: now, limits: limits, ci: ci, rng: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)),
		repos: map[string]*repo{}, installs: map[string]*install{}, unknown: map[string]int{}}
	// The host serves TLS, as GitHub does: its address is https://.
	h.srv = httptest.NewTLSServer(http.HandlerFunc(h.serve))
	tr := h.srv.Client().Transport.(*http.Transport).Clone()
	tr.MaxIdleConnsPerHost = 256
	h.hc = &http.Client{Timeout: time.Minute, Transport: tr}
	return h
}

// URL is the host's API address (https://).
func (h *Host) URL() string { return h.srv.URL }

// Client is the client for calling the host: it trusts the host's
// certificate and keeps up to 256 connections to it. Its Transport may be
// shared, with a copy of the client's other fields.
func (h *Host) Client() *http.Client { return h.hc }

// Close stops the host's server.
func (h *Host) Close() { h.srv.Close() }

// addRepo makes a repository with files under each of areas, and tasks.
func (h *Host) addRepo(name string, areas []string, tasks int, label string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.taskLabel = label
	r := &repo{name: name, id: len(h.repos) + 1000, next: 1, issues: map[int]*issue{}, pulls: map[int]*pull{},
		commits: map[string]commit{}, statuses: map[string][]status{}, branches: map[string]*branch{}, trees: map[string]string{},
		made: map[string]madeCommit{}, ciStarts: map[string]int{}}
	for _, a := range areas {
		r.files = append(r.files, a+"/main.go", a+"/main_test.go")
	}
	r.mainSHA = r.newSHA()
	h.repos[strings.ToLower(name)] = r
	for range tasks {
		h.addTaskLocked(r, areas, label)
	}
}

func (r *repo) newSHA() string {
	r.shas++
	return fmt.Sprintf("%040x", uint64(r.id)<<32|uint64(r.shas))
}

// commitOf is who made sha.
func (r *repo) commitOf(sha string) commit {
	if c, ok := r.commits[sha]; ok {
		return c
	}
	return commit{Author: agentLogin, Committer: agentLogin}
}

// pushCommit adds a new head to p, written by author and committed by
// committer (both agentLogin when ""), and gives its SHA.
func (r *repo) pushCommit(p *pull, author, committer string) string {
	if author == "" {
		author = agentLogin
	}
	if committer == "" {
		committer = author
	}
	sha := r.newSHA()
	r.commits[sha] = commit{Author: author, Committer: committer}
	p.Head = sha
	p.Commits = append(p.Commits, sha)
	return sha
}

// statusesOf is the statuses on sha, newest first, as GitHub lists them.
func (r *repo) statusesOf(sha string) []status {
	list := r.statuses[sha]
	out := make([]status, len(list))
	for i, st := range list {
		out[len(list)-1-i] = st
	}
	return out
}

func statusJSON(st status) jsonObj {
	return jsonObj{"state": st.State, "context": st.Context, "created_at": st.At, "updated_at": st.At, "creator": account(st.Creator)}
}

func (h *Host) addTaskLocked(r *repo, areas []string, label string) {
	n := r.next
	r.next++
	area := areas[h.rng.IntN(len(areas))]
	r.issues[n] = &issue{Number: n, Title: fmt.Sprintf("Task %d", n), Labels: []string{label}, Created: h.now(),
		Body: fmt.Sprintf("Something to build in %s.\n\nPaths: %s/**\n", area, area)}
}

// addTask adds one more ready task to repo.
func (h *Host) addTask(name string, areas []string, label string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r := h.repos[strings.ToLower(name)]; r != nil {
		h.addTaskLocked(r, areas, label)
	}
}

// addHeldTasks adds an open issue with no task label (#1) and n ready tasks
// that each wait for it ("After: #1"), so none can be handed out.
func (h *Host) addHeldTasks(name string, n int, label string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.repos[strings.ToLower(name)]
	if r == nil {
		return
	}
	first := r.next
	r.next++
	r.issues[first] = &issue{Number: first, Title: "Not a task yet", Created: h.now(), Body: "Still being written."}
	for range n {
		num := r.next
		r.next++
		r.issues[num] = &issue{Number: num, Title: fmt.Sprintf("Task %d", num), Labels: []string{label}, Created: h.now(),
			Body: fmt.Sprintf("Waits for the first issue.\n\nPaths: area1/**\nAfter: #%d\n", first)}
	}
}

// readyTasks counts repo's open task issues with no open pull request
// closing them.
func (h *Host) readyTasks(name string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.repos[strings.ToLower(name)]
	if r == nil {
		return 0
	}
	taken := map[int]bool{}
	for _, p := range r.pulls {
		if p.Closed == nil {
			for _, n := range closes(p.Body) {
				taken[n] = true
			}
		}
	}
	n := 0
	for _, is := range r.issues {
		if !is.Closed && !taken[is.Number] {
			n++
		}
	}
	return n
}

// tick moves CI on to now: queued runs take free runners, running ones
// finish.
func (h *Host) tick() {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	// In a fixed order: starting runs draws from h.rng.
	for _, r := range h.sortedRepos() {
		for _, run := range r.runs {
			if !run.started.IsZero() && run.done.IsZero() && !run.end.After(now) {
				run.done = run.end
				run.conclude = "success"
				if run.failing {
					run.conclude = "failure"
				}
				if run.rerun && run.failing {
					h.rerunLocked(r, run)
				}
				if run.branch == "main" {
					h.mainDoneLocked(r, run)
				} else {
					h.noteEventLocked(r, hostEvent{kind: "workflow_run", action: "completed", repo: r.name, branch: run.branch, sha: run.sha, conclude: run.conclude})
				}
			}
		}
		h.startRunsLocked(r)
		// Keep the list short: finished runs of old heads aren't read.
		if len(r.runs) > 400 {
			r.runs = append([]*ciRun(nil), r.runs[len(r.runs)-200:]...)
		}
	}
}

// mainResultLocked records a run on main that ended at at: a red one starts
// the red time, a green one ends it (h.mu held).
func (r *repo) mainResultLocked(id int64, failing bool, at time.Time) {
	if id < r.mainDoneID {
		return // a newer commit on main already has its result
	}
	r.mainDoneID = id
	switch {
	case failing && r.redSince.IsZero():
		r.redSince = at
	case !failing && !r.redSince.IsZero():
		d := at.Sub(r.redSince)
		r.redTotal += d
		r.redLongest = max(r.redLongest, d)
		r.redSince = time.Time{}
	}
}

// MainRed is how long main's CI was red, added up over the repositories,
// and the longest single stretch in one, up to now (a stretch still open
// counts up to now).
func (h *Host) MainRed() (total, longest time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	for _, r := range h.repos {
		t, l := r.redTotal, r.redLongest
		if !r.redSince.IsZero() {
			d := now.Sub(r.redSince)
			t += d
			l = max(l, d)
		}
		total += t
		longest = max(longest, l)
	}
	return total, longest
}

// watched is what the no-stall checker reads of repo at one round: the
// open pull requests that are green and approved on their newest commit
// (not yet merged), the ready tasks, and whether main's CI is red.
type watched struct {
	ready      int
	approvedPR []int
	mainRed    bool
	// flakyRed: main is red only in tests that failed and then passed on a
	// re-run of the same commit, and that the quarantine list can hold:
	// Mergepace must not count main as red for them (#4622).
	flakyRed bool
	// hostLimited: the code host refused Mergepace's own calls for its
	// hourly budget within the last hour, so Mergepace can't read what it
	// would decide from. That is a named cause outside Mergepace.
	hostLimited bool
	// heldPR: the pull requests a held line of the dispatcher names (set by
	// the checker, not the host). Only a line that names a pull request
	// excuses that pull request.
	heldPR []int
}

func (h *Host) watch(name string) watched {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.repos[strings.ToLower(name)]
	if r == nil {
		return watched{}
	}
	w := watched{mainRed: !r.redSince.IsZero(), flakyRed: r.flakyOnlyRedLocked()}
	owner, _, _ := strings.Cut(name, "/")
	if in := h.installs[strings.ToLower(owner)]; in != nil && !in.limitedAt.IsZero() && h.now().Sub(in.limitedAt) < time.Hour {
		w.hostLimited = true
	}
	taken := map[int]bool{}
	for _, p := range r.pulls {
		if p.Closed != nil {
			continue
		}
		for _, n := range closes(p.Body) {
			taken[n] = true
		}
		run := latestRun(r, p.Head)
		if run == nil || run.conclude != "success" {
			continue
		}
		for _, rv := range p.Reviews {
			if rv.State == "APPROVED" && rv.Commit == p.Head {
				w.approvedPR = append(w.approvedPR, p.Number)
				break
			}
		}
	}
	slices.Sort(w.approvedPR)
	for _, is := range r.issues {
		if !is.Closed && !taken[is.Number] {
			w.ready++
		}
	}
	return w
}

// seedBrokenPulls opens n pull requests in repo whose CI fails, as if agents
// had opened them. Each changes a file of its own in dir, and its task's
// Paths is all of dir, so a fixer's claim on the task covers the files of
// the other pull requests: each needs a fixer, and the fixers need each
// other's files (#3847). (Pull requests changing the same file would not
// clash: a pull request's own files never block its fix.)
func (h *Host) seedBrokenPulls(name, dir, label string, n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	rp := h.repos[strings.ToLower(name)]
	if rp == nil {
		return
	}
	base := strings.TrimSuffix(strings.TrimSuffix(dir, "**"), "/")
	now := h.now()
	for i := range n {
		// Each has its task, which names the files (Paths:) the pull
		// request holds.
		is := &issue{Number: rp.next, Title: fmt.Sprintf("Task %d", rp.next), Labels: nil, Created: now,
			Body: fmt.Sprintf("Something to build in %s.\n\nPaths: %s\n", dir, dir)}
		rp.issues[is.Number] = is
		rp.next++
		p := &pull{Number: rp.next, Branch: fmt.Sprintf("claude/%d-shared", is.Number), Title: is.Title, Body: "Closes #" + fmt.Sprint(is.Number),
			Files: []string{base + "/seeded" + map[bool]string{false: ".go", true: "_test.go"}[i%2 == 1], base + "/shared.go"}, Created: now, Updated: now, broken: true}
		rp.pushCommit(p, "", "")
		rp.next++
		rp.pulls[p.Number] = p
		h.pushLocked(rp, p.Head, p.Branch, true)
	}
}

// aFile is a file on repo's main ("" when it has none).
func (h *Host) aFile(name string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r := h.repos[strings.ToLower(name)]; r != nil && len(r.files) > 0 {
		return r.files[0]
	}
	return ""
}

// sortedRepos is the repositories by name (h.mu held).
func (h *Host) sortedRepos() []*repo {
	names := make([]string, 0, len(h.repos))
	for k := range h.repos {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]*repo, len(names))
	for i, k := range names {
		out[i] = h.repos[k]
	}
	return out
}

// pushLocked queues CI for a new head on branch.
func (h *Host) pushLocked(r *repo, sha, branch string, broken bool) {
	h.runID++
	failing := broken || h.rng.Float64() < h.ci.FlakyRate
	if branch == "main" {
		r.mainRuns++
		if h.redAt > 0 && r.mainRuns == h.redAt {
			r.mainBroken = true
		}
		failing = failing || r.mainBroken
	}
	run := &ciRun{id: h.runID, sha: sha, branch: branch, queued: h.now(), failing: failing}
	if branch == "main" {
		h.flakyMainRunLocked(r, run)
	}
	r.runs = append(r.runs, run)
	if branch != "main" {
		h.noteEventLocked(r, hostEvent{kind: "pull_request", action: "synchronize", repo: r.name, branch: branch, sha: sha})
	}
	h.startRunsLocked(r)
}

// startRunsLocked gives queued runs the free runners, oldest first.
func (h *Host) startRunsLocked(r *repo) {
	now := h.now()
	busy := 0
	for _, run := range r.runs {
		if !run.started.IsZero() && run.done.IsZero() {
			busy++
		}
	}
	for _, run := range r.runs {
		if h.ci.Runners > 0 && busy >= h.ci.Runners {
			return
		}
		if run.started.IsZero() {
			run.started = now
			run.end = now.Add(jitter(h.rng, h.ci.RunTime))
			h.waits = append(h.waits, now.Sub(run.queued))
			busy++
		}
	}
}

// jitter spreads d by ±25%, so runs and agents don't move in step.
func jitter(rng *rand.Rand, d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	return time.Duration(float64(d) * (0.75 + 0.5*rng.Float64()))
}

// limitAnswer says whether this call of Mergepace's is over a limit, and
// counts it.
func (h *Host) limitAnswer(in *install, write bool) (status int, msg string, retry time.Duration) {
	now := h.now()
	if now.Sub(in.hourStart) >= time.Hour {
		in.hourStart, in.hourCalls = now, 0
	}
	in.hourCalls++
	if h.limits.Hourly > 0 && in.hourCalls > h.limits.Hourly {
		in.limited++
		in.limitedAt = now
		return http.StatusForbidden, "API rate limit exceeded", in.hourStart.Add(time.Hour).Sub(now)
	}
	if h.limits.Concurrent > 0 && in.inFlight > h.limits.Concurrent {
		in.limited++
		in.secondary++
		return http.StatusForbidden, "You have exceeded a secondary rate limit", time.Minute
	}
	if write {
		in.writesMin = keepSince(in.writesMin, now.Add(-time.Minute))
		in.writesHour = keepSince(in.writesHour, now.Add(-time.Hour))
		if (h.limits.WritesPerMinute > 0 && len(in.writesMin) >= h.limits.WritesPerMinute) ||
			(h.limits.WritesPerHour > 0 && len(in.writesHour) >= h.limits.WritesPerHour) {
			in.limited++
			in.secondary++
			return http.StatusForbidden, "You have exceeded a secondary rate limit", time.Minute
		}
		in.writesMin = append(in.writesMin, now)
		in.writesHour = append(in.writesHour, now)
	}
	return 0, "", 0
}

func keepSince(list []time.Time, since time.Time) []time.Time {
	i := sort.Search(len(list), func(i int) bool { return list[i].After(since) })
	return list[i:]
}

func (h *Host) serve(w http.ResponseWriter, r *http.Request) {
	if h.serveApp(w, r) {
		return
	}
	tok := strings.TrimPrefix(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), "token ")
	if tok != serverToken && tok != agentToken {
		// Not this simulation's call: a client another test left running
		// against a closed test server whose port this host now has (every
		// test TLS server shares one certificate, so its client trusts this
		// one too). Counting it would add that test's owner to the report.
		http.Error(w, "Bad credentials", http.StatusUnauthorized)
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/repos/")
	parts := strings.SplitN(rest, "/", 3)
	h.mu.Lock()
	if !ok || len(parts) < 2 {
		h.unknown[r.Method+" "+shape(r.URL.Path)]++
		h.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	owner, name := parts[0], parts[1]
	sub := ""
	if len(parts) == 3 {
		sub = parts[2]
	}
	in := h.installs[strings.ToLower(owner)]
	if in == nil {
		in = &install{hourStart: h.now()}
		h.installs[strings.ToLower(owner)] = in
	}
	rp := h.repos[strings.ToLower(owner+"/"+name)]
	write := r.Method != http.MethodGet && r.Method != http.MethodHead
	server := tok == serverToken
	if !server {
		in.agentCalls++
	} else {
		// In flight until just before the answer is written (done), so a
		// client that sends its next call at once isn't counted twice; the
		// agents' own calls aren't counted against Mergepace's limits.
		in.inFlight++
	}
	// done ends the call's time in flight (h.mu held).
	done := func() {
		if server {
			in.inFlight--
		}
	}
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(io.LimitReader(r.Body, 1<<20))
	}
	// A read is answered first, so an unchanged answer can be a 304, which
	// GitHub doesn't count against the hourly budget. A write is checked
	// against the limits before it changes anything.
	code, out := 0, any(nil)
	if rp != nil && !write {
		code, out = h.route(rp, r, sub, body)
	}
	var raw []byte
	if out != nil {
		raw, _ = json.Marshal(out)
	}
	etag := ""
	if code == http.StatusOK && raw != nil {
		etag = fmt.Sprintf(`"%x"`, fnv64(raw))
	}
	if server {
		in.calls++
		if etag != "" && r.Header.Get("If-None-Match") == etag {
			in.notModified++
			done()
			h.mu.Unlock()
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if st, msg, retry := h.limitAnswer(in, write); st != 0 {
			h.setLimitHeaders(w, in, retry)
			done()
			h.mu.Unlock()
			w.Header().Set("Retry-After", strconv.Itoa(max(int(retry.Seconds()), 1)))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(st)
			fmt.Fprintf(w, `{"message":%q}`, msg)
			return
		}
		h.setLimitHeaders(w, in, 0)
	}
	if rp != nil && write {
		code, out = h.route(rp, r, sub, body)
		raw, _ = json.Marshal(out)
	}
	if rp == nil || (code == http.StatusNotFound && out == nil) {
		h.unknown[r.Method+" "+shape(sub)]++
		code, raw = http.StatusNotFound, []byte(`{"message":"Not Found"}`)
	}
	done()
	h.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if etag != "" {
		w.Header().Set("ETag", etag)
	}
	w.WriteHeader(code)
	w.Write(raw)
}

func (h *Host) setLimitHeaders(w http.ResponseWriter, in *install, retry time.Duration) {
	if h.limits.Hourly <= 0 {
		return
	}
	reset := in.hourStart.Add(time.Hour)
	if retry > 0 {
		reset = h.now().Add(retry)
	}
	w.Header().Set("X-RateLimit-Limit", strconv.Itoa(h.limits.Hourly))
	w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(max(h.limits.Hourly-in.hourCalls, 0)))
	w.Header().Set("X-RateLimit-Used", strconv.Itoa(in.hourCalls))
	w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
	w.Header().Set("X-RateLimit-Resource", "core")
}

func fnv64(b []byte) uint64 {
	h := uint64(14695981039346656037)
	for _, c := range b {
		h ^= uint64(c)
		h *= 1099511628211
	}
	return h
}

// shape is a path with its numbers and SHAs taken out, to group unknown
// calls.
func shape(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		if _, err := strconv.Atoi(s); err == nil || len(s) == 40 {
			parts[i] = "*"
		}
	}
	return strings.Join(parts, "/")
}

type jsonObj = map[string]any

func (h *Host) repoJSON(rp *repo) jsonObj {
	owner, name, _ := strings.Cut(rp.name, "/")
	return jsonObj{"id": rp.id, "node_id": fmt.Sprintf("R_%d", rp.id), "name": name, "full_name": rp.name,
		"owner": jsonObj{"login": owner}, "default_branch": "main", "private": true,
		"permissions": jsonObj{"admin": true, "push": true, "pull": true}}
}

func (h *Host) pullJSON(rp *repo, p *pull, detail bool) jsonObj {
	state := "open"
	if p.Closed != nil {
		state = "closed"
	}
	o := jsonObj{"number": p.Number, "title": p.Title, "state": state, "draft": false, "body": p.Body,
		"created_at": p.Created, "updated_at": p.Updated, "closed_at": p.Closed, "merged_at": p.Merged,
		"html_url": fmt.Sprintf("https://sim.invalid/%s/pull/%d", rp.name, p.Number),
		"user":     jsonObj{"login": "sim-agent", "id": 7, "type": "User"},
		"head":     jsonObj{"ref": p.Branch, "sha": p.Head, "repo": h.repoJSON(rp)},
		"base":     jsonObj{"ref": p.baseRef(), "sha": rp.mainSHA, "repo": h.repoJSON(rp)},
		"labels":   []any{}}
	if detail {
		o["merged"] = p.Merged != nil
		o["mergeable"] = true
		o["additions"] = 10 * len(p.Files)
		o["deletions"] = 2 * len(p.Files)
		o["changed_files"] = len(p.Files)
	}
	return o
}

// baseRef is p's base branch.
func (p *pull) baseRef() string {
	if p.Base == "" {
		return "main"
	}
	return p.Base
}

func (h *Host) runJSON(rp *repo, run *ciRun) jsonObj {
	status, concl := "queued", any(nil)
	switch {
	case !run.done.IsZero():
		status, concl = "completed", run.conclude
	case !run.started.IsZero():
		status = "in_progress"
	}
	started := run.started
	if started.IsZero() {
		started = run.queued
	}
	return jsonObj{"id": run.workflowID(), "name": "ci", "head_branch": run.branch, "head_sha": run.sha, "event": "push",
		"status": status, "conclusion": concl, "created_at": run.queued, "updated_at": h.now(), "run_started_at": started,
		"workflow_id": 1, "run_attempt": max(run.attempt, 1), "html_url": fmt.Sprintf("https://sim.invalid/%s/actions/runs/%d", rp.name, run.workflowID())}
}

// latestRun is the newest run for sha.
func latestRun(rp *repo, sha string) *ciRun {
	for i := len(rp.runs) - 1; i >= 0; i-- {
		if rp.runs[i].sha == sha {
			return rp.runs[i]
		}
	}
	return nil
}

// route answers one call on rp; sub is the path after /repos/owner/name/.
// h.mu is held.
func (h *Host) route(rp *repo, r *http.Request, sub string, body []byte) (int, any) {
	q := r.URL.Query()
	seg := strings.Split(sub, "/")
	num := func(i int) int {
		if i >= len(seg) {
			return 0
		}
		n, _ := strconv.Atoi(seg[i])
		return n
	}
	get := r.Method == http.MethodGet
	if code, out, ok := h.branchRoute(rp, r, sub, body); ok {
		return code, out
	}
	switch {
	case sub == "" && get:
		return 200, h.repoJSON(rp)

	case sub == "issues" && get:
		label := q.Get("labels")
		out := []any{}
		var nums []int
		for n, is := range rp.issues {
			if !is.Closed && (label == "" || hasAnyLabel(is.Labels, label)) {
				nums = append(nums, n)
			}
		}
		sort.Ints(nums)
		for _, n := range page(nums, q) {
			out = append(out, issueJSON(rp, rp.issues[n]))
		}
		return 200, out
	case len(seg) == 2 && seg[0] == "issues" && get:
		if is := rp.issues[num(1)]; is != nil {
			return 200, issueJSON(rp, is)
		}
		if p := rp.pulls[num(1)]; p != nil {
			return 200, jsonObj{"number": p.Number, "title": p.Title, "body": p.Body, "state": "open", "pull_request": jsonObj{}}
		}
		return 404, nil
	case len(seg) == 3 && seg[0] == "issues" && seg[2] == "comments":
		if get {
			return 200, []any{}
		}
		return 201, jsonObj{"id": 1, "body": ""}
	case len(seg) >= 3 && seg[0] == "issues" && seg[2] == "labels":
		return 200, []any{}
	case len(seg) == 3 && seg[0] == "issues" && seg[2] == "timeline" && get:
		// approve_pr and the merge rules read a pull request's base
		// changes here (#1836, #1837): one base_ref_changed event for each
		// change of its base (PATCH base), all on the first page.
		p := rp.pulls[num(1)]
		if p == nil && rp.issues[num(1)] == nil {
			return 404, nil
		}
		out := []any{}
		if p != nil && (q.Get("page") == "" || q.Get("page") == "1") {
			for _, at := range p.BaseChanges {
				out = append(out, jsonObj{"event": "base_ref_changed", "created_at": at})
			}
		}
		return 200, out

	case sub == "pulls" && get:
		var list []*pull
		for _, p := range rp.pulls {
			switch q.Get("state") {
			case "", "open":
				if p.Closed != nil {
					continue
				}
			case "closed":
				if p.Closed == nil {
					continue
				}
			}
			list = append(list, p)
		}
		if q.Get("sort") == "updated" || q.Get("state") == "closed" || q.Get("state") == "all" {
			// Newest first; equal times by number, so the order never
			// depends on the map's.
			sort.Slice(list, func(i, j int) bool {
				if !list[i].Updated.Equal(list[j].Updated) {
					return list[i].Updated.After(list[j].Updated)
				}
				return list[i].Number > list[j].Number
			})
		} else {
			sort.Slice(list, func(i, j int) bool { return list[i].Number < list[j].Number })
		}
		idx := make([]int, len(list))
		for i := range idx {
			idx[i] = i
		}
		out := []any{}
		for _, i := range page(idx, q) {
			out = append(out, h.pullJSON(rp, list[i], false))
		}
		return 200, out
	case sub == "pulls" && r.Method == http.MethodPost:
		var in struct {
			Title, Body, Head string
			Files             []string `json:"sim_files"`
			Broken            bool     `json:"sim_broken"`
			// Who made its first commit (default agentLogin).
			Author    string `json:"sim_author"`
			Committer string `json:"sim_committer"`
		}
		if json.Unmarshal(body, &in) != nil || in.Head == "" {
			return 422, jsonObj{"message": "Validation Failed"}
		}
		now := h.now()
		p := &pull{Number: rp.next, Branch: in.Head, Title: in.Title, Body: in.Body, Files: in.Files,
			Created: now, Updated: now, broken: in.Broken}
		rp.pushCommit(p, in.Author, in.Committer)
		rp.next++
		rp.pulls[p.Number] = p
		if strings.Contains(p.Branch, "fix-main") {
			rp.fixMainAt = append(rp.fixMainAt, now)
		}
		h.pushLocked(rp, p.Head, p.Branch, p.broken)
		return 201, h.pullJSON(rp, p, true)
	case len(seg) == 2 && seg[0] == "pulls" && get:
		if p := rp.pulls[num(1)]; p != nil {
			return 200, h.pullJSON(rp, p, true)
		}
		return 404, nil
	case len(seg) == 3 && seg[0] == "pulls" && seg[2] == "files" && get:
		p := rp.pulls[num(1)]
		if p == nil {
			return 404, nil
		}
		out := []any{}
		if q.Get("page") == "" || q.Get("page") == "1" {
			for _, f := range p.Files {
				out = append(out, jsonObj{"filename": f, "status": "modified", "additions": 10, "deletions": 2, "changes": 12,
					"patch": "@@ -1,2 +1,10 @@\n-old\n+new"})
			}
		}
		return 200, out
	case len(seg) == 3 && seg[0] == "pulls" && seg[2] == "commits" && get:
		// The pull request's commits, oldest first, each with the accounts
		// of its author and committer.
		p := rp.pulls[num(1)]
		if p == nil {
			return 404, nil
		}
		out := []any{}
		for _, sha := range page(p.Commits, q) {
			out = append(out, commitJSON(sha, rp.commitOf(sha), h.now()))
		}
		return 200, out
	case len(seg) == 3 && seg[0] == "pulls" && seg[2] == "reviews":
		p := rp.pulls[num(1)]
		if p == nil {
			return 404, nil
		}
		if get {
			out := []any{}
			if q.Get("page") == "" || q.Get("page") == "1" {
				for _, rv := range p.Reviews {
					out = append(out, jsonObj{"id": rv.ID, "state": rv.State, "commit_id": rv.Commit, "submitted_at": rv.At,
						"user": jsonObj{"login": rv.Login, "id": 9, "type": "User"}, "body": ""})
				}
			}
			return 200, out
		}
		var in struct{ Event, CommitID string }
		json.Unmarshal(body, &in)
		h.reviewID++
		state := map[string]string{"APPROVE": "APPROVED", "REQUEST_CHANGES": "CHANGES_REQUESTED"}[in.Event]
		if state == "" {
			state = "COMMENTED"
		}
		if in.CommitID == "" {
			in.CommitID = p.Head
		}
		p.Reviews = append(p.Reviews, review{ID: h.reviewID, State: state, Commit: in.CommitID, Login: "sim-reviewer", At: h.now()})
		p.Updated = h.now()
		return 200, jsonObj{"id": h.reviewID, "state": state}
	case len(seg) == 3 && seg[0] == "pulls" && seg[2] == "merge" && r.Method == http.MethodPut:
		p := rp.pulls[num(1)]
		if p == nil || p.Closed != nil {
			return 405, jsonObj{"message": "Pull Request is not mergeable"}
		}
		var in struct {
			SHA string `json:"sha"`
		}
		json.Unmarshal(body, &in)
		if in.SHA != "" && in.SHA != p.Head {
			return 409, jsonObj{"message": "Head branch was modified. Review and try the merge again."}
		}
		now := h.now()
		p.Closed, p.Merged, p.Updated = &now, &now, now
		for _, n := range closes(p.Body) {
			// A simulated agent's work never mends a flaky test, so its
			// issue stays open (a closed one takes the test off the
			// quarantine list: internal/route's own tests cover that).
			if is := rp.issues[n]; is != nil && !strings.HasPrefix(is.Title, route.FlakyIssueTitlePrefix) {
				is.Closed = true
			}
		}
		if strings.Contains(p.Branch, "fix-main") {
			rp.mainBroken = false // the fixer's pull request mends it
		}
		rp.mainSHA = rp.newSHA()
		h.pushLocked(rp, rp.mainSHA, "main", false)
		return 200, jsonObj{"merged": true, "sha": rp.mainSHA, "message": "Pull Request successfully merged"}
	case len(seg) == 2 && seg[0] == "pulls" && r.Method == http.MethodPatch:
		// The fake agents push a new head through here (sim_push); a
		// scenario changes the base as GitHub takes it (base), which adds
		// a base_ref_changed event to the timeline.
		p := rp.pulls[num(1)]
		if p == nil {
			return 404, nil
		}
		var in struct {
			Base   string `json:"base"`
			Push   bool   `json:"sim_push"`
			Broken bool   `json:"sim_broken"`
			// Who made the pushed commit (default agentLogin).
			Author    string `json:"sim_author"`
			Committer string `json:"sim_committer"`
		}
		json.Unmarshal(body, &in)
		if in.Base != "" && p.Closed != nil {
			// GitHub refuses a base change on a closed pull request.
			return 422, jsonObj{"message": "Validation Failed"}
		}
		if in.Base != "" && in.Base != p.baseRef() {
			p.Base = in.Base
			p.Updated = h.now()
			p.BaseChanges = append(p.BaseChanges, h.now())
		}
		if in.Push && p.Closed == nil {
			rp.pushCommit(p, in.Author, in.Committer)
			p.Updated = h.now()
			p.broken = in.Broken
			h.pushLocked(rp, p.Head, p.Branch, p.broken)
		}
		return 200, h.pullJSON(rp, p, true)

	case len(seg) == 3 && seg[0] == "commits" && seg[2] == "check-runs" && get:
		run := latestRun(rp, seg[1])
		if q.Get("page") != "" && q.Get("page") != "1" {
			return 200, jsonObj{"total_count": 0, "check_runs": []any{}}
		}
		if run == nil {
			posted := []any{}
			for _, c := range rp.posted[seg[1]] {
				posted = append(posted, c)
			}
			return 200, jsonObj{"total_count": len(posted), "check_runs": posted}
		}
		status, concl := "queued", any(nil)
		switch {
		case !run.done.IsZero():
			status, concl = "completed", run.conclude
		case !run.started.IsZero():
			status = "in_progress"
		}
		started := run.started
		if started.IsZero() {
			started = run.queued
		}
		runs := []any{jsonObj{"id": run.id, "name": "ci", "status": status,
			"conclusion": concl, "started_at": started, "completed_at": nilTime(run.done), "head_sha": run.sha,
			"app": jsonObj{"id": 15368, "slug": "github-actions"}}}
		if q.Get("filter") == "all" {
			runs = rp.attemptsJSON(seg[1]) // every attempt, oldest first
		}
		for _, c := range rp.posted[seg[1]] {
			runs = append(runs, c)
		}
		return 200, jsonObj{"total_count": len(runs), "check_runs": runs}
	case len(seg) == 3 && seg[0] == "check-runs" && seg[2] == "annotations" && get:
		return 200, rp.annotationsJSON(int64(atoi(seg[1])))
	case len(seg) == 3 && seg[0] == "commits" && seg[2] == "status" && get:
		// The combined status: each name's newest status counts, whoever
		// made it.
		seen := map[string]bool{}
		state, list := "success", []any{}
		for _, st := range rp.statusesOf(seg[1]) {
			if seen[st.Context] {
				continue
			}
			seen[st.Context] = true
			list = append(list, statusJSON(st))
			switch {
			case st.State == "error" || st.State == "failure":
				state = "failure"
			case st.State == "pending" && state == "success":
				state = "pending"
			}
		}
		if len(list) == 0 {
			state = "pending"
		}
		return 200, jsonObj{"state": state, "sha": seg[1], "total_count": len(list), "statuses": list}
	case len(seg) == 3 && seg[0] == "commits" && seg[2] == "statuses" && get:
		out := []any{}
		for _, st := range page(rp.statusesOf(seg[1]), q) {
			out = append(out, statusJSON(st))
		}
		return 200, out
	case len(seg) == 2 && seg[0] == "statuses" && r.Method == http.MethodPost:
		// A commit status, as an outside CI posts it; sim_creator is who
		// posts it (default agentLogin).
		var in struct {
			State   string `json:"state"`
			Context string `json:"context"`
			Creator string `json:"sim_creator"`
		}
		if json.Unmarshal(body, &in) != nil || in.State == "" {
			return 422, jsonObj{"message": "Validation Failed"}
		}
		if in.Context == "" {
			in.Context = "default"
		}
		if in.Creator == "" {
			in.Creator = agentLogin
		}
		st := status{State: in.State, Context: in.Context, Creator: in.Creator, At: h.now()}
		rp.statuses[seg[1]] = append(rp.statuses[seg[1]], st)
		return 201, statusJSON(st)
	case len(seg) == 3 && seg[0] == "commits" && seg[2] == "check-suites" && get:
		// One suite per CI run, as GitHub Actions makes it.
		run := latestRun(rp, seg[1])
		if run == nil || (q.Get("page") != "" && q.Get("page") != "1") {
			return 200, jsonObj{"total_count": 0, "check_suites": []any{}}
		}
		status := "queued"
		switch {
		case !run.done.IsZero():
			status = "completed"
		case !run.started.IsZero():
			status = "in_progress"
		}
		return 200, jsonObj{"total_count": 1, "check_suites": []any{jsonObj{"status": status, "created_at": run.queued,
			"latest_check_runs_count": 1, "app": jsonObj{"id": 15368, "slug": "github-actions"}}}}
	case len(seg) == 3 && seg[0] == "commits" && seg[2] == "pulls" && get:
		var nums []int
		for n, p := range rp.pulls {
			if p.Head == seg[1] {
				nums = append(nums, n)
			}
		}
		sort.Ints(nums)
		out := []any{}
		for _, n := range nums {
			out = append(out, h.pullJSON(rp, rp.pulls[n], false))
		}
		return 200, out
	case len(seg) == 2 && seg[0] == "commits" && get:
		o := commitJSON(seg[1], rp.commitOf(seg[1]), h.now())
		o["files"] = []any{}
		if m, ok := rp.made[seg[1]]; ok {
			o["commit"].(jsonObj)["message"] = m.message
		}
		return 200, o
	case len(seg) == 2 && seg[0] == "compare" && get:
		// The merge decision's fresh-base read (#3757, #3807): compare of a
		// pull request's head with its base branch. A pull request's base
		// is main as it is now (pullJSON), so its head has every commit of
		// main: "behind". A commit this fake doesn't know as a head or as
		// main is not found, as for any old SHA.
		from, to, _ := strings.Cut(seg[1], "...")
		if from == rp.mainSHA && (to == "main" || to == rp.mainSHA) {
			return 200, jsonObj{"status": "identical", "ahead_by": 0, "commits": []any{}, "files": []any{}}
		}
		// A commit made with files (a run's own push, or a save of its
		// work) has them all over the commit it builds on.
		if m, ok := rp.made[to]; ok && len(m.files) > 0 {
			if from == "main" {
				from = rp.mainSHA
			}
			if !slices.Contains(m.parents, from) {
				return 200, jsonObj{"status": "diverged", "ahead_by": 1, "behind_by": 1, "commits": []any{}, "files": []any{}}
			}
			files := []any{}
			for _, f := range m.files {
				files = append(files, jsonObj{"filename": f, "status": "modified"})
			}
			return 200, jsonObj{"status": "ahead", "ahead_by": 1, "commits": []any{}, "files": files}
		}
		for _, p := range rp.pulls {
			if p.Head == from && (to == p.baseRef() || to == rp.mainSHA) {
				return 200, jsonObj{"status": "behind", "ahead_by": 0, "behind_by": 1, "commits": []any{}, "files": []any{}}
			}
		}
		return 404, jsonObj{"message": "Not Found"}

	case sub == "actions/runs" && get:
		out := []any{}
		total := 0
		for i := len(rp.runs) - 1; i >= 0; i-- {
			run := rp.runs[i]
			if b := q.Get("branch"); b != "" && run.branch != b {
				continue
			}
			if rp.supersededAttempt(run) {
				continue // GitHub lists a workflow run once, as its newest attempt
			}
			if sha := q.Get("head_sha"); sha != "" && run.sha != sha {
				continue // the real API lists only the runs on that commit
			}
			if q.Get("status") == "queued" && !run.started.IsZero() {
				continue
			}
			if c := q.Get("created"); strings.HasPrefix(c, ">=") {
				if since, err := time.Parse(time.RFC3339, c[2:]); err == nil && run.queued.Before(since) {
					continue
				}
			}
			total++
			if len(out) < 100 && (q.Get("per_page") == "" || len(out) < atoi(q.Get("per_page"))) {
				out = append(out, h.runJSON(rp, run))
			}
		}
		return 200, jsonObj{"total_count": total, "workflow_runs": out}
	case len(seg) == 4 && seg[0] == "actions" && seg[1] == "runs" && seg[3] == "cancel" && r.Method == http.MethodPost:
		return h.cancelRunLocked(rp, seg[2])
	case len(seg) == 3 && seg[0] == "actions" && seg[1] == "runs" && get:
		for _, run := range rp.runs {
			if strconv.FormatInt(run.id, 10) == seg[2] {
				return 200, h.runJSON(rp, run)
			}
		}
		return 404, nil
	case len(seg) == 4 && seg[0] == "actions" && seg[1] == "runs" && seg[3] == "jobs" && get,
		len(seg) == 6 && seg[0] == "actions" && seg[1] == "runs" && seg[3] == "attempts" && seg[5] == "jobs" && get:
		// One job per run, queued when the run was and started when a
		// runner took it: the times the runner wait is read from.
		for _, run := range rp.runs {
			if strconv.FormatInt(run.id, 10) != seg[2] {
				continue
			}
			return 200, jsonObj{"total_count": 1, "jobs": []any{runJobJSON(run)}}
		}
		return 200, jsonObj{"total_count": 0, "jobs": []any{}}

	case len(seg) == 3 && seg[0] == "actions" && seg[1] == "jobs" && get:
		// A job by its check run's id (github.Client reads it to tell a
		// failure that couldn't start from one that ran): the run's one job.
		for _, run := range rp.runs {
			if strconv.FormatInt(run.id, 10) == seg[2] {
				return 200, runJobJSON(run)
			}
		}
		return 404, nil

	case len(seg) == 3 && seg[0] == "collaborators" && seg[2] == "permission" && get:
		return 200, jsonObj{"permission": "write", "role_name": "write", "user": jsonObj{"login": seg[1], "id": accountID(seg[1])}}
	case sub == "collaborators" && get:
		return 200, []any{}

	case len(seg) >= 2 && seg[0] == "git" && seg[1] == "trees" && get:
		tree := []any{}
		for _, f := range rp.files {
			tree = append(tree, jsonObj{"path": f, "type": "blob", "mode": "100644"})
		}
		return 200, jsonObj{"sha": rp.mainSHA, "tree": tree, "truncated": false}
	case len(seg) == 4 && seg[0] == "branches" && seg[2] == "protection" && seg[3] == "required_status_checks" && get:
		// "Require branches to be up to date" (Config.UpToDate): every
		// merge then makes the other pull requests run their CI again.
		if !h.upToDate {
			return 404, jsonObj{"message": "Branch not protected"}
		}
		return 200, jsonObj{"strict": true, "contexts": []any{}}
	case len(seg) == 2 && seg[0] == "branches" && get:
		return 200, jsonObj{"name": seg[1], "protected": false, "commit": jsonObj{"sha": rp.mainSHA}}
	case len(seg) >= 2 && seg[0] == "rules" && get, sub == "rulesets" && get:
		return 200, []any{}
	case len(seg) >= 2 && (seg[0] == "dependabot" || seg[0] == "code-scanning" || seg[0] == "secret-scanning") && get:
		return 200, []any{}
	case sub == "labels" && get:
		return 200, []any{jsonObj{"name": h.taskLabel}}
	case strings.HasPrefix(sub, "labels"):
		return 200, jsonObj{"name": "label"}
	case len(seg) == 1 && seg[0] == "check-runs" && r.Method == http.MethodPost:
		return h.postCheckRun(rp, 0, body)
	case len(seg) == 2 && seg[0] == "check-runs" && r.Method == http.MethodPatch:
		return h.postCheckRun(rp, int64(atoi(seg[1])), body)
	}
	return 404, nil
}

// commitJSON is a commit as the API shows it: its author and committer
// linked to their accounts.
func commitJSON(sha string, c commit, at time.Time) jsonObj {
	person := func(login string) jsonObj {
		return jsonObj{"name": login, "email": login + "@sim.invalid", "date": at}
	}
	return jsonObj{"sha": sha, "commit": jsonObj{"author": person(c.Author), "committer": person(c.Committer)},
		"author": account(c.Author), "committer": account(c.Committer)}
}

func nilTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// page cuts list to the page the query asks for (100 a page by default).
func page[T any](list []T, q map[string][]string) []T {
	per, pg := 100, 1
	if v := first(q["per_page"]); v != "" {
		per = max(atoi(v), 1)
	}
	if v := first(q["page"]); v != "" {
		pg = max(atoi(v), 1)
	}
	from := (pg - 1) * per
	if from >= len(list) {
		return nil
	}
	return list[from:min(from+per, len(list))]
}

func first(v []string) string {
	if len(v) == 0 {
		return ""
	}
	return v[0]
}

func hasAnyLabel(have []string, want string) bool {
	for _, w := range strings.Split(want, ",") {
		for _, l := range have {
			if strings.EqualFold(l, strings.TrimSpace(w)) {
				return true
			}
		}
	}
	return false
}

func issueJSON(rp *repo, is *issue) jsonObj {
	labels := []any{}
	for _, l := range is.Labels {
		labels = append(labels, jsonObj{"name": l})
	}
	state := "open"
	if is.Closed {
		state = "closed"
	}
	return jsonObj{"number": is.Number, "title": is.Title, "body": is.Body, "labels": labels, "state": state,
		"created_at": is.Created, "updated_at": is.Created, "html_url": fmt.Sprintf("https://sim.invalid/%s/issues/%d", rp.name, is.Number),
		"user": jsonObj{"login": "sim-planner", "id": 3}}
}

// closes reads "Closes #N" lines from a pull request's description.
func closes(body string) []int {
	var out []int
	for _, line := range strings.Split(body, "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "Closes #"); ok {
			if n, err := strconv.Atoi(strings.TrimSpace(rest)); err == nil {
				out = append(out, n)
			}
		}
	}
	return out
}

// repoID is a repository's stable ID on the fake host.
func (h *Host) repoID(name string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r := h.repos[strings.ToLower(name)]; r != nil {
		return r.id
	}
	return 0
}

// mergedRows are repo's merged pull requests as the stats rows the merge
// ceiling reads (route.Router.MergedPulls): their time from opening to merge
// is their time to ready, and a CI run is their test time.
func (h *Host) mergedRows(name string) []stats.Pull {
	h.mu.Lock()
	defer h.mu.Unlock()
	rp := h.repos[strings.ToLower(name)]
	if rp == nil {
		return nil
	}
	var out []stats.Pull
	for _, p := range rp.pulls {
		if p.Merged == nil {
			continue
		}
		tests := h.ci.RunTime.Seconds()
		out = append(out, stats.Pull{Repo: name, PR: p.Number, Opened: p.Created, Ended: *p.Merged, Outcome: stats.OutcomeMerged,
			Seconds: map[string]float64{stats.PartTests: tests, stats.PartWorking: max(0, p.Merged.Sub(p.Created).Seconds()-tests)},
			Started: map[string]int{stats.PartTests: 1}})
	}
	return out
}

// postCheckRun is a check run Mergepace's App creates (id 0) or changes: it
// is kept on its head and listed with the commit's other check runs.
func (h *Host) postCheckRun(rp *repo, id int64, body []byte) (int, any) {
	var in jsonObj
	if err := json.Unmarshal(body, &in); err != nil {
		return 422, jsonObj{"message": "Invalid request"}
	}
	h.checkPosts++
	if rp.posted == nil {
		rp.posted = map[string][]jsonObj{}
	}
	if id == 0 {
		sha, _ := in["head_sha"].(string)
		h.runID++
		in["id"], in["app"] = h.runID, jsonObj{"id": simAppID, "slug": "mergepace-sim"}
		if in["status"] == nil {
			in["status"] = "queued"
		}
		rp.posted[sha] = append(rp.posted[sha], in)
		return 201, in
	}
	for _, list := range rp.posted {
		for _, c := range list {
			if n, _ := c["id"].(int64); n == id {
				for k, v := range in {
					c[k] = v
				}
				return 200, c
			}
		}
	}
	return 404, jsonObj{"message": "Not Found"}
}

// cancelRunLocked stops workflow run id, as GitHub's cancel does: its
// newest attempt, queued or running, ends cancelled at once and frees its
// runner (202); one already finished is 409 (h.mu held).
func (h *Host) cancelRunLocked(rp *repo, id string) (int, any) {
	for i := len(rp.runs) - 1; i >= 0; i-- {
		run := rp.runs[i]
		if strconv.FormatInt(run.workflowID(), 10) != id {
			continue
		}
		if !run.done.IsZero() {
			return 409, jsonObj{"message": "Cannot cancel a workflow run that is completed."}
		}
		now := h.now()
		if run.started.IsZero() {
			run.started = now
		}
		run.end, run.done, run.conclude = now, now, "cancelled"
		h.noteEventLocked(rp, hostEvent{kind: "workflow_run", action: "completed", repo: rp.name, branch: run.branch, sha: run.sha, conclude: run.conclude})
		h.startRunsLocked(rp)
		return 202, jsonObj{}
	}
	return 404, jsonObj{"message": "Not Found"}
}

// branchRoute serves the branch calls of a merge train (#5868): making a
// branch, merging a pull request's head into it, reading the tree of a
// commit it made and deleting it. Two heads that change the same file
// conflict. ok is false for any other call (h.mu held).
func (h *Host) branchRoute(rp *repo, r *http.Request, sub string, body []byte) (code int, out any, ok bool) {
	switch {
	case sub == "git/refs" && r.Method == http.MethodPost:
		var in struct{ Ref, SHA string }
		json.Unmarshal(body, &in)
		name, isBranch := strings.CutPrefix(in.Ref, "refs/heads/")
		switch {
		case !isBranch || name == "":
			return 422, jsonObj{"message": "Reference name is not valid"}, true
		case rp.branches[name] != nil || name == "main":
			return 422, jsonObj{"message": "Reference already exists"}, true
		case !rp.knownCommit(in.SHA):
			return 422, jsonObj{"message": "Object does not exist"}, true
		}
		rp.branches[name] = &branch{head: in.SHA, files: map[string]bool{}}
		rp.pushed(name, in.SHA)
		return 201, jsonObj{"ref": in.Ref, "object": jsonObj{"sha": in.SHA}}, true
	case sub == "git/commits" && r.Method == http.MethodPost:
		var in struct {
			Message, Tree string
			Parents       []string
		}
		json.Unmarshal(body, &in)
		for _, p := range in.Parents {
			if !rp.knownCommit(p) {
				return 422, jsonObj{"message": "Parent SHA does not exist"}, true
			}
		}
		if in.Tree == "" || len(in.Parents) == 0 {
			return 422, jsonObj{"message": "Invalid request"}, true
		}
		sha := rp.newSHA()
		rp.trees[sha] = in.Tree
		rp.made[sha] = madeCommit{message: in.Message, parents: in.Parents}
		return 201, jsonObj{"sha": sha, "tree": jsonObj{"sha": in.Tree}}, true
	case strings.HasPrefix(sub, "git/refs/heads/") && r.Method == http.MethodPatch:
		name := strings.TrimPrefix(sub, "git/refs/heads/")
		var in struct {
			SHA   string
			Force bool
		}
		json.Unmarshal(body, &in)
		b := rp.branches[name]
		switch {
		case b == nil:
			return 422, jsonObj{"message": "Reference does not exist"}, true
		case !rp.knownCommit(in.SHA):
			return 422, jsonObj{"message": "Object does not exist"}, true
		case !in.Force && !rp.buildsOn(in.SHA, b.head):
			return 422, jsonObj{"message": "Update is not a fast forward"}, true
		}
		b.head = in.SHA
		rp.pushed(name, in.SHA)
		return 200, jsonObj{"ref": "refs/heads/" + name, "object": jsonObj{"sha": in.SHA}}, true
	case sub == "merges" && r.Method == http.MethodPost:
		var in struct {
			Base, Head string
			Message    string `json:"commit_message"`
		}
		json.Unmarshal(body, &in)
		b := rp.branches[in.Base]
		if b == nil {
			return 404, jsonObj{"message": "Base does not exist"}, true
		}
		if slices.Contains(b.merged, in.Head) {
			return 204, nil, true
		}
		var p *pull
		for _, x := range rp.pulls {
			if x.Closed == nil && x.Head == in.Head {
				p = x
			}
		}
		if p == nil {
			return 404, jsonObj{"message": "Head does not exist"}, true
		}
		for _, f := range p.Files {
			if b.files[f] {
				return 409, jsonObj{"message": "Merge conflict"}, true
			}
		}
		for _, f := range p.Files {
			b.files[f] = true
		}
		b.merged = append(b.merged, in.Head)
		parent := b.head
		b.head = rp.newSHA()
		rp.trees[b.head] = fmt.Sprintf("tree-%x", fnv64([]byte(strings.Join(b.merged, "+"))))
		rp.made[b.head] = madeCommit{message: in.Message, parents: []string{parent, in.Head}}
		rp.pushed(in.Base, b.head)
		return 201, jsonObj{"sha": b.head, "commit": jsonObj{"tree": jsonObj{"sha": rp.trees[b.head]}}}, true
	case strings.HasPrefix(sub, "git/commits/") && r.Method == http.MethodGet:
		sha := strings.TrimPrefix(sub, "git/commits/")
		tree, known := rp.trees[sha]
		if !known && sha == rp.mainSHA {
			tree, known = "tree-"+sha, true
		}
		if !known {
			return 0, nil, false // as before: only main's head and the commits made through the API
		}
		return 200, jsonObj{"sha": sha, "tree": jsonObj{"sha": tree}}, true
	case strings.HasPrefix(sub, "git/ref/heads/") && r.Method == http.MethodGet:
		name := strings.TrimPrefix(sub, "git/ref/heads/")
		b := rp.branches[name]
		if b == nil {
			return 0, nil, false
		}
		return 200, jsonObj{"ref": "refs/heads/" + name, "object": jsonObj{"sha": b.head}}, true
	case strings.HasPrefix(sub, "git/refs/heads/") && r.Method == http.MethodDelete:
		name := strings.TrimPrefix(sub, "git/refs/heads/")
		if rp.branches[name] == nil {
			return 422, jsonObj{"message": "Reference does not exist"}, true
		}
		delete(rp.branches, name)
		return 204, nil, true
	}
	return 0, nil, false
}

// knownCommit says whether sha is main's head or a commit made through the
// API: the ones a branch may be made at or moved to.
func (rp *repo) knownCommit(sha string) bool {
	_, made := rp.made[sha]
	return sha != "" && (sha == rp.mainSHA || made)
}

// buildsOn says whether commit sha is old or has old among its ancestors,
// following the parents of the commits made through the API.
func (rp *repo) buildsOn(sha, old string) bool {
	seen := map[string]bool{}
	next := []string{sha}
	for len(next) > 0 {
		c := next[0]
		next = next[1:]
		if c == old {
			return true
		}
		if !seen[c] {
			seen[c] = true
			next = append(next, rp.made[c].parents...)
		}
	}
	return false
}

// pushed is a push of head to branch: it starts CI there, unless head's
// message skips it.
func (rp *repo) pushed(branch, head string) {
	if !strings.Contains(rp.made[head].message, "[skip ci]") {
		rp.ciStarts[branch]++
	}
}

// branchCIStarts counts the CI runs started on branch br of repository
// name, deleted or not.
func (h *Host) branchCIStarts(name, br string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	rp := h.repos[strings.ToLower(name)]
	if rp == nil {
		return 0
	}
	return rp.ciStarts[br]
}

// branchHeads is what branch of repository name holds: the pull request
// heads merged into it, oldest first; ok is false when there is no such
// branch.
func (h *Host) branchHeads(name, br string) (heads []string, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	rp := h.repos[strings.ToLower(name)]
	if rp == nil || rp.branches[br] == nil {
		return nil, false
	}
	return slices.Clone(rp.branches[br].merged), true
}

// runJobJSON is the one job of a CI run, queued when the run was and started
// when a runner took it: the times the runner wait is read from.
func runJobJSON(run *ciRun) jsonObj {
	status, concl, started := "queued", any(nil), any(nil)
	switch {
	case !run.done.IsZero():
		status, concl, started = "completed", run.conclude, run.started
	case !run.started.IsZero():
		status, started = "in_progress", run.started
	}
	// A started job ran its steps: a failure isn't one that couldn't start
	// (github.Client.EarlyFailures).
	steps := []any{}
	if !run.started.IsZero() {
		steps = append(steps, jsonObj{"name": "test", "started_at": run.started})
	}
	return jsonObj{"status": status, "conclusion": concl,
		"created_at": run.queued, "started_at": started, "steps": steps}
}
