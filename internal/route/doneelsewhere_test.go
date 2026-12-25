package route

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
)

// doneByMergeFake has one ready issue (#4324, the stand-in), and a pull
// request (#4341) that merged into main saying "Fixes #4324".
func doneByMergeFake() *fake {
	return &fake{
		issues: []github.Issue{{Number: 4324, Title: "Fix the thing", Body: "Paths: pkg/a.go"}},
		recent: []github.PullRequest{mergedBy(4341, "main", 4324)},
	}
}

// An open issue a merged pull request says it closes is not handed out
// (#4349), and the skip says which pull request did it.
func TestNextSkipsIssueClosedByMergedPull(t *testing.T) {
	t.Parallel()
	r := newRouter(t, doneByMergeFake())
	res, err := r.Next(context.Background(), "acme/app", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status == Assigned {
		t.Fatalf("got %+v, want #4324 not handed out", res)
	}
	if len(res.Skipped) != 1 || res.Skipped[0].Task != "#4324" || res.Skipped[0].Kind != SkipDone ||
		!strings.Contains(res.Skipped[0].With, "#4341") || !strings.Contains(res.Skipped[0].With, "close the issue") {
		t.Fatalf("skipped %+v, want #4324 done by #4341, close the issue", res.Skipped)
	}
}

func TestClaimRefusesIssueClosedByMergedPull(t *testing.T) {
	t.Parallel()
	r := newRouter(t, doneByMergeFake())
	res, err := r.Claim(context.Background(), "acme/app", "builder-1", "#4324", []string{"pkg/a.go"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Wait || res.Lease != nil || len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0].With, "#4341") {
		t.Fatalf("got %+v, want a wait naming #4341", res)
	}
}

// Merges into another branch, or without the issue, don't hide it.
func TestIssueStaysWhenMergeDoesNotClaimIt(t *testing.T) {
	t.Parallel()
	for name, recent := range map[string][]github.PullRequest{
		"another branch": {mergedBy(4341, "release", 4324)},
		"another issue":  {mergedBy(4341, "main", 4325)},
	} {
		f := doneByMergeFake()
		f.recent = recent
		res, err := newRouter(t, f).Next(context.Background(), "acme/app", "builder-1")
		if err != nil || res.Status != Assigned {
			t.Fatalf("%s: got %+v err %v, want assigned", name, res, err)
		}
	}
}

// An issue reopened after the merge is handed out again.
func TestReopenedIssueIsHandedOutAgain(t *testing.T) {
	t.Parallel()
	r := newRouter(t, doneByMergeFake())
	ctx := context.Background()
	if res, _ := r.Next(ctx, "acme/app", "builder-1"); res.Status == Assigned {
		t.Fatalf("before the reopen: got %+v", res)
	}
	r.RestoreTask("acme/app", 4324) // the "reopened" webhook
	res, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil || res.Status != Assigned || res.Task == nil || res.Task.Ref != "#4324" {
		t.Fatalf("after the reopen: got %+v err %v, want #4324 assigned", res, err)
	}
}

func TestDoneByMergeReopenOrder(t *testing.T) {
	t.Parallel()
	r := &Router{}
	at := now.Add(-time.Hour)
	merged := []mergedCloses{{pr: 1, closes: []int{5}, at: at.Add(-time.Hour)}, {pr: 2, closes: []int{5}, at: at}}
	if by := r.doneByMerge("a/b", 5, merged); by != 2 {
		t.Fatalf("by %d, want the newest merge, 2", by)
	}
	r.noteReopened("a/b", 5, at.Add(-30*time.Minute)) // between the two merges
	if by := r.doneByMerge("a/b", 5, merged); by != 2 {
		t.Fatalf("reopened before the newest merge: by %d, want 2", by)
	}
	r.noteReopened("a/b", 5, at.Add(time.Minute))
	if by := r.doneByMerge("a/b", 5, merged); by != 0 {
		t.Fatalf("reopened after the merge: by %d, want 0", by)
	}
	// A merge with no known time can't be compared: the issue stays out.
	if by := r.doneByMerge("a/b", 5, []mergedCloses{{pr: 3, closes: []int{5}}}); by != 3 {
		t.Fatalf("unknown merge time: by %d, want 3", by)
	}
	if by := r.doneByMerge("a/b", 0, merged); by != 0 {
		t.Fatalf("not a GitHub issue: by %d", by)
	}
}

func TestNoteReopenedIsBounded(t *testing.T) {
	t.Parallel()
	r := &Router{}
	for i := 1; i <= maxDropped+20; i++ {
		r.noteReopened("a/b", i, now.Add(time.Duration(i)*time.Second))
	}
	if n := len(r.reopened["a/b"]); n != maxDropped {
		t.Fatalf("%d kept, want %d", n, maxDropped)
	}
	r.noteReopened("a/b", 1, now.Add(48*time.Hour))
	if n := len(r.reopened["a/b"]); n != 1 {
		t.Fatalf("%d kept after a day, want 1", n)
	}
}

// The queue lists an open issue a merged pull request closes (#4359), so a
// person can be told to close it; it is gone once the issue is closed (no
// longer a ready task) or reopened after the merge.
func TestQueueListsIssueDoneElsewhere(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := doneByMergeFake()
	r := newRouter(t, f)
	q, err := r.Queue(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if len(q.IssuesDoneElsewhere) != 1 || q.IssuesDoneElsewhere[0].Issue != 4324 || q.IssuesDoneElsewhere[0].By != 4341 || q.IssuesDoneElsewhere[0].Merged.IsZero() {
		t.Fatalf("listed %+v, want #4324 done by #4341", q.IssuesDoneElsewhere)
	}

	r.RestoreTask("acme/app", 4324) // reopened after the merge
	if q, _ = r.Queue(ctx, "acme/app"); len(q.IssuesDoneElsewhere) != 0 {
		t.Fatalf("after the reopen: listed %+v, want none", q.IssuesDoneElsewhere)
	}

	closed := doneByMergeFake()
	closed.issues = nil // the issue was closed
	if q, _ = newRouter(t, closed).Queue(ctx, "acme/app"); len(q.IssuesDoneElsewhere) != 0 {
		t.Fatalf("closed issue: listed %+v, want none", q.IssuesDoneElsewhere)
	}
}

func TestIssuesDoneElsewhereIsBoundedOldestFirst(t *testing.T) {
	t.Parallel()
	r := newRouter(t, &fake{})
	var tasks []Task
	var merged []mergedCloses
	for i := 1; i <= MaxDoneElsewhere+5; i++ {
		tasks = append(tasks, Task{Number: i})
		merged = append(merged, mergedCloses{pr: 1000 + i, closes: []int{i}, at: now.Add(-time.Duration(i) * time.Minute)})
	}
	got := r.issuesDoneElsewhere("a/b", tasks, merged)
	if len(got) != MaxDoneElsewhere || got[0].Issue != MaxDoneElsewhere+5 {
		t.Fatalf("got %d items, first %+v; want %d, oldest merge first", len(got), got[0], MaxDoneElsewhere)
	}
}

// reopenedMem is a ReopenedStore in memory, shared by router copies as the
// database would be; with down set every call fails.
type reopenedMem struct {
	mu   sync.Mutex
	at   map[string]map[int]time.Time
	down bool
}

func (m *reopenedMem) SaveReopenedIssue(_ context.Context, repo string, n int, at time.Time, _ time.Duration, _ int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return errors.New("database down")
	}
	key := strings.ToLower(repo)
	if m.at == nil {
		m.at = map[string]map[int]time.Time{}
	}
	if m.at[key] == nil {
		m.at[key] = map[int]time.Time{}
	}
	if at.After(m.at[key][n]) {
		m.at[key][n] = at
	}
	return nil
}

func (m *reopenedMem) ReopenedIssues(_ context.Context, repo string, since time.Time, _ int) (map[int]time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return nil, errors.New("database down")
	}
	out := map[int]time.Time{}
	for n, at := range m.at[strings.ToLower(repo)] {
		if at.After(since) {
			out[n] = at
		}
	}
	return out, nil
}

// reopenedFake is doneElsewhereFake (#20 says "Fixes #155", and #30, merged
// an hour ago, closes #155) with #155 a ready task.
func reopenedFake() *fake {
	f := doneElsewhereFake(github.PullRequest{Closes: []int{155}}, mergedBy(30, "main", 155))
	f.issues = []github.Issue{{Number: 155, Title: "Fix the thing", Body: "Paths: cmd/main.go"}}
	return f
}

// doneElsewhereSeen is whether r calls #20 and #155 done by #30: the
// status (#20 holds no files) and the queue (#155 done elsewhere).
func doneElsewhereSeen(t *testing.T, r *Router) (prDone, taskDone bool) {
	t.Helper()
	ctx := context.Background()
	st, err := r.Status(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	prDone = len(st.DoneElsewhere) == 1
	if held := len(st.InFlight) == 1; held == prDone {
		t.Fatalf("done elsewhere %+v, in flight %+v: want #20 in exactly one", st.DoneElsewhere, st.InFlight)
	}
	q, err := r.Queue(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	return prDone, len(q.IssuesDoneElsewhere) == 1
}

// A task reopened after the merge that closed it is no longer done
// elsewhere (#1210): its pull request holds its files again, and neither is
// called done, on this server, after a restart and on a second copy (the
// reopen is saved).
func TestReopenedTaskHoldsItsPullRequestsFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	saved := &reopenedMem{}
	r := newRouter(t, reopenedFake())
	r.Reopened = saved
	if pr, task := doneElsewhereSeen(t, r); !pr || !task {
		t.Fatalf("before the reopen: pull request done %v, task done %v; want both", pr, task)
	}
	r.RestoreTask("acme/app", 155) // the "reopened" webhook
	r.Invalidate("acme/app")
	if pr, task := doneElsewhereSeen(t, r); pr || task {
		t.Fatalf("after the reopen: pull request done %v, task done %v; want neither", pr, task)
	}
	res, err := r.Claim(ctx, "acme/app", "builder-1", "#900", []string{"cmd/main.go"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status == Assigned {
		t.Fatalf("claimed #20's file after the reopen: %+v", res)
	}
	// A restart, or another copy, reads the saved reopen.
	other := newRouter(t, reopenedFake())
	other.Reopened = saved
	if pr, task := doneElsewhereSeen(t, other); pr || task {
		t.Fatalf("another copy: pull request done %v, task done %v; want neither", pr, task)
	}
	// Without the saved reopen, another copy can't know: as before.
	if pr, _ := doneElsewhereSeen(t, newRouter(t, reopenedFake())); !pr {
		t.Fatal("a copy with no store and no reopen should still call #20 done")
	}
}

// A task really done elsewhere (put back before the merge, or never) still
// reads as done; reopens that can't be read leave the pull request holding
// its files (fail closed).
func TestDoneElsewhereWithSavedReopens(t *testing.T) {
	t.Parallel()
	before := &reopenedMem{}
	if err := before.SaveReopenedIssue(context.Background(), "acme/app", 155, now.Add(-2*time.Hour), mergedFor, maxDropped); err != nil {
		t.Fatal(err)
	}
	r := newRouter(t, reopenedFake())
	r.Reopened = before
	if pr, task := doneElsewhereSeen(t, r); !pr || !task {
		t.Fatalf("reopened before the merge: pull request done %v, task done %v; want both", pr, task)
	}
	down := newRouter(t, reopenedFake())
	down.Reopened = &reopenedMem{down: true}
	if pr, _ := doneElsewhereSeen(t, down); pr {
		t.Fatal("reopens unreadable: #20 should hold its files")
	}
}

func TestMarkDoneElsewhereReopenOrder(t *testing.T) {
	t.Parallel()
	at := now.Add(-time.Hour)
	merged := []mergedCloses{{pr: 30, closes: []int{5}, at: at}, {pr: 31, closes: []int{6}}}
	for name, c := range map[string]struct {
		closes   []int
		reopened map[int]time.Time
		known    bool
		by       int
	}{
		"not reopened":                  {[]int{5}, nil, true, 30},
		"reopened before":               {[]int{5}, map[int]time.Time{5: at.Add(-time.Minute)}, true, 30},
		"reopened after":                {[]int{5}, map[int]time.Time{5: at.Add(time.Minute)}, true, 0},
		"reopened at the merge":         {[]int{5}, map[int]time.Time{5: at}, true, 0},
		"merge time unknown":            {[]int{6}, map[int]time.Time{6: at}, true, 0},
		"merge time unknown, no reopen": {[]int{6}, nil, true, 31},
		"one of two reopened":           {[]int{5, 6}, map[int]time.Time{6: at}, true, 0},
		"reopens unreadable":            {[]int{5}, nil, false, 0},
	} {
		in := []InFlight{{PR: 20, closes: c.closes}}
		markDoneElsewhere(in, merged, c.reopened, c.known)
		if in[0].doneBy != c.by {
			t.Errorf("%s: done by %d, want %d", name, in[0].doneBy, c.by)
		}
	}
}

// A reopen read from the database never replaces a later one this copy
// knows, and one past the day the merged list covers is left out.
func TestNoteReopenedAtKeepsTheLatest(t *testing.T) {
	t.Parallel()
	r := &Router{}
	r.noteReopenedAt("a/b", 1, now, now)
	r.noteReopenedAt("a/b", 1, now.Add(-time.Minute), now)
	if got := r.reopened["a/b"][1]; !got.Equal(now) {
		t.Fatalf("an older reopen replaced the later one: %v", got)
	}
	r.noteReopenedAt("a/b", 2, now.Add(-mergedFor), now)
	if _, ok := r.reopened["a/b"][2]; ok {
		t.Fatal("kept a reopen older than the merged list")
	}
}
