package route

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
)

var now = time.Date(2026, 10, 31, 15, 0, 0, 0, time.UTC)

type fake struct {
	issues     []github.Issue
	open       []github.PullRequest
	files      map[int][]string
	recent     []github.PullRequest
	runs       []codehost.Run
	queued     int
	mu         sync.Mutex
	reads      int
	down       bool   // the git host can't be reached
	during     func() // runs inside OpenPulls, e.g. a webhook arriving mid-read
	pulls      int
	issueReads int // reads of the task list (any label but the urgent one)
	// urgent are the issues carrying the default urgent label; urgentErr
	// fails that read, urgentReads counts it.
	urgent      []int
	urgentErr   error
	urgentReads int
	// labelled are other labels' issues (by number), read like urgent.
	labelled map[string][]int
	// questionReads counts reads of the default question label's issues
	// (those in issues carrying it); questionErr fails them.
	questionReads int
	questionErr   error
	// issuesErr fails reads of the task list.
	issuesErr error
}

func (f *fake) DefaultBranch(context.Context, string, string) (string, error) {
	f.mu.Lock()
	f.reads++
	f.mu.Unlock()
	return "main", nil
}

func (f *fake) OpenIssues(_ context.Context, _, _, label string) ([]github.Issue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	nums, other := f.labelled[label]
	if label == config.Default().Tasks.QuestionLabel && !other {
		f.questionReads++
		if f.questionErr != nil {
			return nil, f.questionErr
		}
		var out []github.Issue
		for _, is := range f.issues {
			for _, l := range is.Labels {
				if l.Name == label {
					out = append(out, is)
					break
				}
			}
		}
		return out, nil
	}
	if label == config.Default().Tasks.UrgentLabel || other {
		f.urgentReads++
		if f.urgentErr != nil {
			return nil, f.urgentErr
		}
		if !other {
			nums = f.urgent
		}
		var out []github.Issue
		for _, is := range f.issues {
			if slices.Contains(nums, is.Number) {
				out = append(out, is)
			}
		}
		return out, nil
	}
	f.issueReads++
	if f.issuesErr != nil {
		return nil, f.issuesErr
	}
	return f.issues, nil
}

func (f *fake) OpenPulls(context.Context, string, string) ([]github.PullRequest, error) {
	if f.down {
		return nil, errors.New("host down")
	}
	f.mu.Lock()
	f.pulls++
	during := f.during
	f.during = nil
	f.mu.Unlock()
	if during != nil {
		during()
	}
	return f.open, nil
}

func (f *fake) OpenChanges(ctx context.Context, owner, name string) ([]codehost.Change, error) {
	return github.NeutralPulls(f.OpenPulls(ctx, owner, name))
}

func (f *fake) PullFiles(_ context.Context, _, _ string, n int) ([]string, error) {
	return f.files[n], nil
}

func (f *fake) PullsActiveSince(context.Context, string, string, time.Time) ([]github.PullRequest, error) {
	return f.recent, nil
}

func (f *fake) ChangesActiveSince(ctx context.Context, owner, name string, since time.Time) ([]codehost.Change, error) {
	return github.NeutralPulls(f.PullsActiveSince(ctx, owner, name, since))
}

func (f *fake) CIRuns(context.Context, string, string, string, int) ([]codehost.Run, error) {
	return f.runs, nil
}

func (f *fake) QueuedRuns(context.Context, string, string) (int, error) { return f.queued, nil }

func merged(hoursToMerge float64) github.PullRequest {
	m := now.Add(-time.Hour)
	return github.PullRequest{CreatedAt: m.Add(-time.Duration(hoursToMerge * float64(time.Hour))), MergedAt: &m}
}

func newRouter(t *testing.T, f *fake) *Router {
	t.Helper()
	s, _ := lease.Open("")
	cfg := config.Default()
	cfg.Agents.Authors = []string{"claude[bot]"} // a listed agent account: its pull requests are any claimer's own
	r := &Router{Src: f, Leases: s, Config: cfg, Now: func() time.Time { return now }}
	s.Now = func() time.Time { return r.now() } // claims given back at the router's time
	return r
}

func baseFake() *fake {
	return &fake{
		issues: []github.Issue{
			{Number: 10, Title: "Edit the API", Body: "Paths: api/openapi.yaml, backend/api/**"},
			{Number: 11, Title: "New settings screen", Body: "Some text\nPaths:\n- web/src/settings/**\n- `web/src/i18n/en.ts`\n"},
			{Number: 12, Title: "Docs", Body: "no paths here"},
		},
		open:   []github.PullRequest{{Number: 7}},
		files:  map[int][]string{7: {"api/openapi.yaml", "backend/api/users.go"}},
		recent: []github.PullRequest{merged(1), merged(1.5), merged(2)},
	}
}

func without(issues []github.Issue, n int) []github.Issue {
	var out []github.Issue
	for _, is := range issues {
		if is.Number != n {
			out = append(out, is)
		}
	}
	return out
}

// failingIssues serves the cached snapshot but can't list issues.
type failingIssues struct{ *fake }

func (f *failingIssues) OpenIssues(context.Context, string, string, string) ([]github.Issue, error) {
	return nil, errors.New("host down")
}

// samePull is an open pull request from a branch in acme/app itself (not a
// fork), opened by author, saying it closes closes.
func samePull(n int, branch, author string, closes ...int) github.PullRequest {
	p := github.PullRequest{Number: n, Closes: closes}
	p.Head.Ref, p.User.Login = branch, author
	p.Head.Repo, p.Base.Repo = &github.Repo{FullName: "acme/app"}, &github.Repo{FullName: "acme/app"}
	return p
}

// addStrangers adds open pull requests that say they fix #35 but must never
// be named as its own: #4 from a fork on the task's branch name, #5 from a
// fork on its main (Closes #35), #6 on the default branch (Closes #35), each
// opened by octo (the claimers' owner) and touching only README.md.
func addStrangers(f *fake) {
	base := &github.Repo{FullName: "acme/app"}
	fork := &github.Repo{FullName: "mallory/app"}
	for _, s := range []struct {
		n    int
		ref  string
		head *github.Repo
	}{{4, "claude/35-reviewer-count", fork}, {5, "main", fork}, {6, "main", base}} {
		p := github.PullRequest{Number: s.n, Closes: []int{35}}
		p.Head.Ref, p.Head.Repo, p.Base.Repo = s.ref, s.head, base
		p.User.Login = "octo"
		f.open = append(f.open, p)
		f.files[s.n] = []string{"README.md"}
	}
}

// ownFake has #36, a listed agent account's pull request that closes #35 (its description
// only mentions #12), and #7, alice's pull request that closes #10.
func ownFake() *fake {
	f := baseFake()
	f.open = []github.PullRequest{samePull(36, "claude/35-reviewer-count", "claude[bot]", 35), samePull(7, "feature", "alice", 10)}
	f.files[36] = []string{"internal/web/merge.go", "docs/merge-rules.md"}
	return f
}

// pullCounter wraps the fake to count git host reads, and fails the test if
// the router asks for one pull request again.
type pullCounter struct {
	*fake
	t *testing.T
}

func (p pullCounter) GetPull(context.Context, string, string, int) (github.PullDetail, error) {
	p.t.Error("the router read a single pull request; the list must be enough")
	return github.PullDetail{}, errors.New("not expected")
}

// blockingIssues serves the fake, but a list read waits until release is
// closed (a slow git host).
type blockingIssues struct {
	*fake
	entered chan struct{}
	release chan struct{}
}

func (b *blockingIssues) OpenIssues(ctx context.Context, owner, name, label string) ([]github.Issue, error) {
	b.entered <- struct{}{}
	<-b.release
	return b.fake.OpenIssues(ctx, owner, name, label)
}

// listing adds a file list to the fake, like *github.Client.
type listing struct {
	*fake
	head      string
	files     []string
	cut       bool  // the host cut the list short
	headErr   error // reading the branch head fails
	heads     int   // branch head reads
	trees     int   // file list reads
	headFor   string
	treeAtSHA string
}

func (l *listing) BranchHead(_ context.Context, _, _, branch string) (string, error) {
	l.heads++
	l.headFor = branch
	if l.headErr != nil {
		return "", l.headErr
	}
	return l.head, nil
}

func (l *listing) TreePaths(_ context.Context, _, _, commit string) ([]string, bool, error) {
	l.trees++
	l.treeAtSHA = commit
	return l.files, !l.cut, nil
}

var _ Pickers = (*github.Client)(nil) // the real client lists files and labels

func listedRouter(t *testing.T, f *fake, files ...string) (*Router, *listing) {
	t.Helper()
	l := &listing{fake: f, head: "c1", files: files}
	s, _ := lease.Open("")
	return &Router{Src: l, Leases: s, Config: config.Default(), Now: func() time.Time { return now }}, l
}

const unmatchedWords = "1 of this task's paths matches no file yet (listed in unmatched_paths). If the task creates them, that's fine; otherwise ask for the issue to be corrected."

// checking adds the single-task read to the fake, like *github.Client: a
// task is ready while the fake still lists it and it isn't closed.
type checking struct {
	*fake
	closed map[int]bool
	fail   bool
	checks []int
}

var _ taskReader = (*github.Client)(nil) // the real client reads one task

func (c *checking) ReadyTask(_ context.Context, _, _ string, n int, label, question string, held []string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.checks = append(c.checks, n)
	if c.fail {
		return false, errors.New("host down")
	}
	if label != "agent-ready" || c.closed[n] {
		return false, nil
	}
	for _, is := range c.issues {
		if is.Number == n {
			if len(is.Assignees) > 0 {
				return false, nil
			}
			for _, l := range is.Labels {
				if question != "" && strings.EqualFold(l.Name, question) {
					return false, nil
				}
				for _, h := range held {
					if strings.EqualFold(l.Name, h) {
						return false, nil
					}
				}
			}
			return true, nil
		}
	}
	return false, nil
}

func (c *checking) checked() []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]int(nil), c.checks...)
}

func checkingRouter(t *testing.T, f *fake) (*Router, *checking) {
	t.Helper()
	c := &checking{fake: f, closed: map[int]bool{}}
	r := newRouter(t, f)
	r.Src = c
	return r, c
}

// redRuns are default-branch runs whose newest one failed.
func redRuns() []codehost.Run {
	return []codehost.Run{
		{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: now.Add(-time.Minute)},
		{Name: "ci", Result: codehost.RunPassed, Created: now.Add(-time.Hour)},
	}
}

// redRunsWithIDs are failing default-branch runs of two workflows, with
// run IDs and commits, plus a passing workflow.
func redRunsWithIDs() []codehost.Run {
	return []codehost.Run{
		{ID: "41", Name: "lint", Result: codehost.RunFailed, Failure: codehost.FailureTests, SHA: "0123456789abcdef", Created: now.Add(-3 * time.Minute)},
		{ID: "42", Name: "test", Result: codehost.RunFailed, Failure: codehost.FailureTests, SHA: "fedcba9876543210", Created: now.Add(-time.Minute)},
		{ID: "40", Name: "test", Result: codehost.RunPassed, SHA: "aaaaaaaaaaaaaaaa", Created: now.Add(-time.Hour)},
		{ID: "43", Name: "docs", Result: codehost.RunPassed, SHA: "fedcba9876543210", Created: now.Add(-time.Minute)},
		{ID: "44", Name: "test", Status: codehost.RunRunning, Created: now},
	}
}

// fixMainPull is an open pull request in acme/app (not a fork) whose
// description says "Fixes mergepace:fix-main".
// recordFixClaim records, at at, the claim_granted event of a fix-main
// claim with ID id, as the server does when it grants one (FixMainDetail),
// and returns the branch it names: Mergepace's record of which pull
// request is the fix (fixMainPRs, #3061).
func recordFixClaim(r *Router, id string, at time.Time) string {
	if r.Events == nil {
		r.Events = &events.Log{}
	}
	l := lease.Lease{ID: id, Repo: "acme/app", Agent: "octo/builder-1", Task: FixMainRef}
	r.Events.Add(events.Event{At: at, Repo: "acme/app", Kind: events.ClaimGranted, Agent: l.Agent, Task: FixMainRef, Detail: r.FixMainDetail(l, "")})
	return r.fixBranch("acme/app", id)
}

func fixMainPull(n int) github.PullRequest {
	p := samePull(n, "claude/fix-tests", "octo")
	p.Fixes = []string{FixMainRef}
	return p
}

func must(res Result, err error) Result {
	if err != nil {
		panic(err)
	}
	return res
}

// runsDown is a git host whose runs can't be read.
type runsDown struct{ *fake }

func (runsDown) CIRuns(context.Context, string, string, string, int) ([]codehost.Run, error) {
	return nil, errors.New("runs unavailable")
}

// mustTTL is TTLFor for a repository whose settings can be read.
func (r *Router) mustTTL(repo string) time.Duration {
	ttl, err := r.TTLFor(repo)
	if err != nil {
		panic(err)
	}
	return ttl
}

// commitFake adds CommitChecks to fake: the state of each head SHA.
type commitFake struct {
	*fake
	state map[string]string
	reads int
}

func (c *commitFake) CommitChecks(_ context.Context, _, _, sha, _ string, _ int64) (string, error) {
	c.reads++
	return c.state[sha], nil
}

// mainRunAt builds a finished default-branch run for NoteMainRun tests.
func mainRunAt(id int64, name, concl string, at time.Time) codehost.Run {
	sha := strings.Repeat("0", 12) + string(rune('a'+id))
	return ended(codehost.Run{ID: strconv.FormatInt(id, 10), Name: name, Branch: "main", SHA: sha, Event: "push",
		Status: codehost.RunFinished, Created: at}, concl)
}

// releaseFake is a repository with one free task, #12, and no open pull
// request.
func releaseFake() *fake {
	return &fake{issues: []github.Issue{{Number: 12, Title: "Docs", Body: "Paths: docs/notes.md"}}, files: map[int][]string{}}
}

// countedClaims is sharedClaims counting its reads of the claims (Active).
type countedClaims struct {
	*sharedClaims
	reads atomic.Int64
}

func (b *countedClaims) Active(ctx context.Context, repo string, now time.Time) ([]lease.Lease, error) {
	b.reads.Add(1)
	return b.sharedClaims.Active(ctx, repo, now)
}

// entryFake is a Source that lists file entries: a rename is one entry
// (new name), while PullFiles gives both names.
type entryFake struct {
	*fake
	entries map[int][]string
}

func (e entryFake) PullEntryNames(_ context.Context, _, _ string, n int) ([]string, error) {
	return e.entries[n], nil
}

// countEntryFake counts the host reads of both lists.
type countEntryFake struct {
	*fake
	entries       []string
	files, listed *atomic.Int32
}

func (c countEntryFake) PullFiles(ctx context.Context, o, n string, num int) ([]string, error) {
	c.files.Add(1)
	return c.fake.PullFiles(ctx, o, n, num)
}

func (c countEntryFake) PullEntryNames(context.Context, string, string, int) ([]string, error) {
	c.listed.Add(1)
	return c.entries, nil
}

// Free tasks that share a file can only be claimed one at a time, so only
// the first counts as ready (#3981); the others stay listed.
func TestQueueCountsOnlyFreeTasksThatCanBeClaimedTogether(t *testing.T) {
	t.Parallel()
	f := baseFake()
	f.issues = []github.Issue{
		{Number: 20, Title: "a", Body: "Paths: web/a.go, web/shared.go"},
		{Number: 21, Title: "b", Body: "Paths: web/shared.go"},
		{Number: 22, Title: "c", Body: "Paths: web/c.go"},
	}
	q, err := newRouter(t, f).Queue(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if q.Ready != 2 || q.FreeTiers[TierStandard] != 2 || len(q.Tasks) != 3 {
		t.Fatalf("ready %d, tiers %v, listed %d; want 2, 2 standard, 3", q.Ready, q.FreeTiers, len(q.Tasks))
	}
}

// #4032: FixClaimsHeld answers, for a fixer the dispatcher would start, the
// questions claim_task asks: a task waiting for another open pull request
// (add_files' saved wait) and files another pull request or claim holds.
// Each answer agrees with the claim itself.
func TestFixClaimsHeld(t *testing.T) {
	t.Parallel()
	ctx := WithHolder(context.Background(), "account:1")
	at := now
	f := baseFake()
	f.open = append(f.open, samePull(8, "agent/11-settings", "octo", 11), github.PullRequest{Number: 9})
	f.files[8] = []string{"web/src/settings/a.ts"}
	f.files[9] = []string{"docs/b.md"}
	w := &memWaits{}
	r := waitRouter(t, f, w, &at)
	claim := func(task string, paths ...string) string {
		t.Helper()
		res, err := r.Claim(ctx, "acme/app", "octo/fixer", task, paths)
		if err != nil {
			t.Fatal(err)
		}
		if res.Lease != nil {
			if err := r.Leases.Release(res.Lease.ID); err != nil {
				t.Fatal(err)
			}
			at = at.Add(5 * time.Minute) // past the release's grace
			r.Invalidate("acme/app")
		}
		return res.Status
	}

	// Nothing waits and nothing holds #8's or #9's files.
	held, unread := r.FixClaimsHeld(ctx, "acme/app", map[int]string{8: "#11", 9: "#12"}, nil)
	if len(held) != 0 || len(unread) != 0 {
		t.Fatalf("free: held %v unread %v", held, unread)
	}
	if got := claim("#11", "web/src/settings/a.ts"); got != Assigned {
		t.Fatalf("claim #11 while free: %s", got)
	}

	// #11 waits for #7 (add_files refused a file #7 holds): its fixer
	// would be refused, so #8 is held by PR #7; #9 is not.
	w.rows = append(w.rows, PRWait{Task: "#11", PR: 7, File: "backend/api/users.go", SavedAt: at})
	held, unread = r.FixClaimsHeld(ctx, "acme/app", map[int]string{8: "#11", 9: "#12"}, nil)
	if len(unread) != 0 || len(held) != 1 || held[8] != (FixHold{By: "PR #7", Blocker: "#7"}) {
		t.Fatalf("waiting for #7: held %v unread %v, want #8 held by PR #7", held, unread)
	}
	if got := claim("#11", "web/src/settings/a.ts"); got != Conflict {
		t.Fatalf("claim #11 waiting for #7: %s, want %s", got, Conflict)
	}
	// A wait for the fixer's own pull request holds nothing.
	if held, _ := r.FixClaimsHeld(ctx, "acme/app", map[int]string{7: "#11"}, nil); len(held) != 0 {
		t.Fatalf("own pull request: held %v", held)
	}

	// Another agent's claim on #9's file holds it.
	if _, err := r.Leases.Grant("acme/app", "builder-2", "#40", []string{"docs/**"}, time.Hour, at); err != nil {
		t.Fatal(err)
	}
	held, _ = r.FixClaimsHeld(ctx, "acme/app", map[int]string{9: "#12"}, nil)
	if held[9] != (FixHold{By: "builder-2 on #40", Blocker: "#40"}) {
		t.Fatalf("claimed file: held %v, want #9 held by builder-2 on #40", held)
	}

	// The git host can't be read: every pull request is unread (fail
	// closed), none held.
	f.down = true
	r2 := newRouter(t, f)
	held, unread = r2.FixClaimsHeld(ctx, "acme/app", map[int]string{8: "#11", 9: "#12"}, nil)
	if len(held) != 0 || len(unread) != 2 || unread[8] == nil || unread[9] == nil {
		t.Fatalf("host down: held %v unread %v, want both unread", held, unread)
	}
	// A context that ended leaves them unread too.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, unread := r.FixClaimsHeld(cctx, "acme/app", map[int]string{8: "#11"}, nil); unread[8] == nil {
		t.Fatalf("cancelled: unread %v, want #8", unread)
	}
}

// memKept is a KeptPathsStore in memory, shared like the database by
// every router given it.
type memKept struct {
	mu    sync.Mutex
	rows  map[string][]string // ref (lower case) → paths
	fail  bool
	drops int
}

func (m *memKept) KeepTaskPaths(_ context.Context, _, task string, paths []string, _ string, _ time.Time, _ int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return errors.New("database down")
	}
	if m.rows == nil {
		m.rows = map[string][]string{}
	}
	m.rows[strings.ToLower(task)] = slices.Clone(paths)
	return nil
}

func (m *memKept) KeptTaskPaths(context.Context, string, int) (map[string][]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return nil, errors.New("database down")
	}
	out := map[string][]string{}
	for k, v := range m.rows {
		out[k] = slices.Clone(v)
	}
	return out, nil
}

func (m *memKept) DropTaskPaths(_ context.Context, _ string, tasks []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range tasks {
		delete(m.rows, strings.ToLower(t))
		m.drops++
	}
	return nil
}

// queued is task ref in repo's queue, failing the test when it isn't.
func queued(t *testing.T, r *Router, ref string) Queued {
	t.Helper()
	q, err := r.Queue(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range q.Tasks {
		if task.Ref == ref {
			return task
		}
	}
	t.Fatalf("%s isn't queued: %+v", ref, q.Tasks)
	return Queued{}
}

// Paths kept for a task with no Paths line (#4123) route it at once
// without reading the git host again, are read back by another copy (a
// restart), and give way to a Paths line added later, which drops them.
func TestKeptPathsRouteTheTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := &fake{issues: []github.Issue{
		{Number: 12, Title: "Docs", Body: "Fix the words in docs/tasks.md"},
		{Number: 13, Title: "API", Body: "Paths: api/**"},
	}}
	m := &memKept{}
	r := newRouter(t, f)
	r.KeptPaths = m
	before := queued(t, r, "#12")
	if len(before.Paths) != 0 || !before.NoPathsLine() || !strings.Contains(before.SuggestText(), "docs/tasks.md") {
		t.Fatalf("before: paths %v, no line %v, text %q", before.Paths, before.NoPathsLine(), before.SuggestText())
	}
	if api := queued(t, r, "#13"); api.NoPathsLine() || api.SuggestText() != "" {
		t.Fatalf("a task with a Paths line counts as without one: %+v", api)
	}
	reads := f.issueReads
	if err := r.KeepPaths(ctx, "acme/app", "#12", []string{"docs/tasks.md"}, "octo"); err != nil {
		t.Fatal(err)
	}
	got := queued(t, r, "#12")
	if !slices.Equal(got.Paths, []string{"docs/tasks.md"}) || got.NoPathsLine() || got.SuggestText() != "" || got.PathsNeedLook {
		t.Fatalf("after keep: %+v", got)
	}
	if f.issueReads != reads {
		t.Fatalf("keeping read the tasks again: %d reads, want %d", f.issueReads, reads)
	}
	res, err := r.Next(WithHolder(ctx, "account:1"), "acme/app", "builder-1")
	if err != nil || res.Status != Assigned || res.Task.Ref != "#12" && res.Task.Ref != "#13" {
		t.Fatalf("next: %+v %v", res, err)
	}
	if res.Task.Ref == "#12" && !slices.Equal(res.Lease.Paths, []string{"docs/tasks.md"}) {
		t.Fatalf("claimed with paths %v", res.Lease.Paths)
	}

	// Another copy, or the same after a restart, reads them back.
	r2 := newRouter(t, f)
	r2.KeptPaths = m
	if got := queued(t, r2, "#12"); !slices.Equal(got.Paths, []string{"docs/tasks.md"}) {
		t.Fatalf("after a restart: %v", got.Paths)
	}

	// A Paths line added later wins and drops the kept ones.
	f.mu.Lock()
	f.issues[0].Body = "Paths: web/words.go"
	f.mu.Unlock()
	r2.Invalidate("acme/app")
	if got := queued(t, r2, "#12"); !slices.Equal(got.Paths, []string{"web/words.go"}) {
		t.Fatalf("with a Paths line: %v", got.Paths)
	}
	if _, ok := m.rows["#12"]; ok || m.drops != 1 {
		t.Fatalf("kept paths not dropped: %v, %d drops", m.rows, m.drops)
	}
}

// KeepPaths refuses what can't be kept (no database, no paths, too many,
// a path that can't be one) and keeps nothing then; a database that can't
// be read leaves tasks with no paths, as without kept paths.
func TestKeepPathsRefusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := &fake{issues: []github.Issue{{Number: 12, Title: "Docs", Body: "docs/tasks.md"}}}
	r := newRouter(t, f)
	if err := r.KeepPaths(ctx, "acme/app", "#12", []string{"docs/tasks.md"}, "octo"); err == nil {
		t.Fatal("kept without a store")
	}
	m := &memKept{}
	r.KeptPaths = m
	many := make([]string, MaxPaths+1)
	for i := range many {
		many[i] = "f" + strings.Repeat("x", i) + ".go"
	}
	for _, bad := range [][]string{nil, {"../etc/passwd"}, {"a.go", ""}, many} {
		if err := r.KeepPaths(ctx, "acme/app", "#12", bad, "octo"); err == nil {
			t.Fatalf("kept %q", bad)
		}
	}
	if err := r.KeepPaths(ctx, "acme/app", "", []string{"a.go"}, "octo"); err == nil {
		t.Fatal("kept for no task")
	}
	if len(m.rows) != 0 {
		t.Fatalf("saved %v", m.rows)
	}
	m.fail = true
	if err := r.KeepPaths(ctx, "acme/app", "#12", []string{"docs/tasks.md"}, "octo"); err == nil {
		t.Fatal("a failed save counted as kept")
	}
	if got := queued(t, r, "#12"); len(got.Paths) != 0 {
		t.Fatalf("paths from a failed save: %v", got.Paths)
	}
}

// Tasks set aside together with other skips: the reason names each kind,
// not only the review rounds (#4414).
func TestNextAsideMixedWithStronger(t *testing.T) {
	t.Parallel()
	f := &fake{
		issues: []github.Issue{
			{Number: 40, Title: "One", Body: "Paths: a/x.go", CreatedAt: now.Add(-3 * time.Minute)},
			{Number: 41, Title: "Auth", Body: "Paths: internal/auth/login.go", CreatedAt: now.Add(-2 * time.Minute)},
		},
		recent: []github.PullRequest{merged(1), merged(1.5), merged(2)},
	}
	r := newRouter(t, f)
	r.Holds = holdsFake{lim: TaskLimits{ReviewRounds: 3}, rounds: map[string]int{"#40": 3}}
	r.Log = slog.New(slog.DiscardHandler)
	res, err := r.Next(WithMaxTier(context.Background(), TierStandard), "acme/app", "builder-1")
	if err != nil || res.Status != Empty || res.Why != NoFreeTask || res.Task != nil || len(res.Skipped) != 2 {
		t.Fatalf("got %+v", res)
	}
	for _, want := range []string{"review rounds", "stronger agent"} {
		if !strings.Contains(res.Reason, want) {
			t.Errorf("reason %q doesn't name %q", res.Reason, want)
		}
	}
}

// #5040: a wait saved under a "Part of" pull request's branch name (the
// builder claims the branch) holds its fixer, whose task is the issue.
func TestFixClaimsHeldWaitSavedUnderBranch(t *testing.T) {
	t.Parallel()
	ctx := WithHolder(context.Background(), "account:1")
	at := now
	f := baseFake()
	f.open = append(f.open, samePull(8, "agent/11-settings", "octo"))
	f.files[8] = []string{"web/src/settings/a.ts"}
	w := &memWaits{}
	r := waitRouter(t, f, w, &at)
	if held, _ := r.FixClaimsHeld(ctx, "acme/app", map[int]string{8: "#11"}, nil); len(held) != 0 {
		t.Fatalf("no wait: held %v", held)
	}
	w.rows = append(w.rows, PRWait{Task: "agent/11-settings", PR: 7, File: "backend/api/users.go", SavedAt: at})
	held, unread := r.FixClaimsHeld(ctx, "acme/app", map[int]string{8: "#11"}, nil)
	if len(unread) != 0 || held[8] != (FixHold{By: "PR #7", Blocker: "#7"}) {
		t.Fatalf("held %v unread %v, want #8 held by PR #7", held, unread)
	}
}

// A start whose claim was refused never works (#5053): it isn't listed,
// whichever of the four reasons it has, unless its run holds a claim.
func TestRunningAgentsSkipsRefusedStarts(t *testing.T) {
	t.Parallel()
	refusals := map[string]func(*dispatch.Start){
		"held by":     func(s *dispatch.Start) { s.HeldBy = 12 },
		"held main":   func(s *dispatch.Start) { s.HeldMain = true },
		"held claim":  func(s *dispatch.Start) { s.HeldClaim = "other-agent" },
		"held person": func(s *dispatch.Start) { s.HeldPerson = true },
	}
	for name, refuse := range refusals {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := dispatch.Start{ID: "s-0c0c0c0c0c", Role: dispatch.RoleBuilder, Rule: dispatch.RuleNewWork, Task: "#12", At: now.Add(-3 * time.Minute)}
			if got := RunningAgents(nil, []dispatch.Start{s}, now); len(got) != 1 {
				t.Fatalf("not refused: got %+v, want one starting", got)
			}
			refuse(&s)
			if got := RunningAgents(nil, []dispatch.Start{s}, now); len(got) != 0 {
				t.Fatalf("refused, no claim: got %+v, want none", got)
			}
			l := lease.Lease{Repo: "acme/app", Agent: "me-" + s.ID, Task: "#13", Granted: now.Add(-time.Minute), Expires: now.Add(time.Hour)}
			got := RunningAgents([]lease.Lease{l}, []dispatch.Start{s}, now)
			if len(got) != 1 || got[0].State != AgentWorking {
				t.Fatalf("refused, later claimed: got %+v, want one working", got)
			}
		})
	}
}

// #5393: when one free task clashes with files in progress and another
// waits for an After: issue that doesn't exist, the mixed wait reason
// names the missing one too, as the held line does.
func TestMixedWaitNamesMissingPrerequisite(t *testing.T) {
	t.Parallel()
	f := baseFake()
	f.issues = []github.Issue{f.issues[0], {Number: 12, Title: "Docs", Body: "After: #404\nPaths: docs/**"}}
	sf := &stateFake{fake: f, missing: map[int]bool{404: true}}
	r := newRouter(t, sf.fake)
	r.Src = sf
	res := next(t, r, "builder-1")
	if res.Task != nil || res.Status != Wait || res.Why != FilesInUse {
		t.Fatalf("got %+v, want wait files_in_use", res)
	}
	if want := "1 task names an After: issue that doesn't exist: #12 (After #404). Fix its After: line."; !strings.Contains(res.Reason, want) {
		t.Fatalf("reason %q lacks %q", res.Reason, want)
	}
}
