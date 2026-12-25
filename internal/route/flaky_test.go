package route

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
)

// attemptsSrc is a Source that also lists job attempts.
type attemptsSrc struct {
	Source
	attempts []codehost.JobAttempt
	tests    map[int64][]string
	err      error
	reads    int
}

func (a *attemptsSrc) JobAttempts(ctx context.Context, owner, name, sha string) ([]codehost.JobAttempt, error) {
	a.reads++
	return a.attempts, a.err
}

func (a *attemptsSrc) FailedTests(ctx context.Context, owner, name string, id int64) ([]string, error) {
	return a.tests[id], nil
}

func at(min int, id int64, job, conclusion string) codehost.JobAttempt {
	r := ended(codehost.Run{}, conclusion)
	return codehost.JobAttempt{ID: id, Job: job, Status: codehost.RunFinished, Result: r.Result, Failure: r.Failure,
		Skipped: conclusion == "skipped" || conclusion == "neutral", Started: time.Date(2026, 11, 16, 10, min, 0, 0, time.UTC)}
}

func TestNoteFlakyRecordsFailThenPass(t *testing.T) {
	t.Parallel()
	src := &attemptsSrc{
		attempts: []codehost.JobAttempt{
			at(0, 1, "test", "failure"), at(10, 2, "test", "success"),
			at(0, 3, "lint", "success"),
			at(0, 4, "build", "failure"), at(10, 5, "build", "failure"), // still red: not flaky
			at(20, 6, "docs", "success"), at(30, 7, "docs", "failure"), // pass then fail: not flaky
			at(0, 8, "e2e", "cancelled"), at(10, 9, "e2e", "success"), // cancelled says nothing
			at(0, 10, OwnCheck, "failure"), at(10, 11, OwnCheck, "success"),
		},
		tests: map[int64][]string{1: {"TestRace", "TestB"}},
	}
	r := &Router{Src: src}
	got, err := r.NoteFlaky(context.Background(), "acme/app", codehost.Run{SHA: "0123456789abcdef", Result: codehost.RunPassed, Attempt: 2}, 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("events = %+v, want one (test)", got)
	}
	e := got[0]
	if e.Kind != "flaky" || e.Repo != "acme/app" || e.PR != 7 || e.Detail != "0123456789ab test :: TestRace | TestB" {
		t.Fatalf("event = %+v", e)
	}
}

func TestNoteFlakyJobOnlyWithoutTestNames(t *testing.T) {
	t.Parallel()
	src := &attemptsSrc{attempts: []codehost.JobAttempt{at(0, 1, "test", "timed_out"), at(5, 2, "test", "success")}}
	got, _ := (&Router{Src: src}).NoteFlaky(context.Background(), "acme/app", codehost.Run{SHA: "abc", Result: codehost.RunPassed, Attempt: 3}, 0)
	if len(got) != 1 || got[0].Detail != "abc test" || got[0].PR != 0 {
		t.Fatalf("events = %+v", got)
	}
}

func TestNoteFlakyReadsOnlyAfterAPassingRerun(t *testing.T) {
	t.Parallel()
	src := &attemptsSrc{attempts: []codehost.JobAttempt{at(0, 1, "test", "failure"), at(5, 2, "test", "success")}}
	r := &Router{Src: src}
	for _, run := range []codehost.Run{
		{SHA: "abc", Result: codehost.RunPassed, Attempt: 1}, // first attempt: nothing failed before
		{SHA: "abc", Result: codehost.RunFailed, Failure: codehost.FailureTests, Attempt: 2},
		{SHA: "", Result: codehost.RunPassed, Attempt: 2},
	} {
		if got, err := r.NoteFlaky(context.Background(), "acme/app", run, 0); got != nil || err != nil || src.reads != 0 {
			t.Fatalf("%+v: events %v, err %v, reads %d", run, got, err, src.reads)
		}
	}
	// A Source that can't list attempts records nothing.
	if got, err := (&Router{Src: noAttempts{}}).NoteFlaky(context.Background(), "acme/app", codehost.Run{SHA: "abc", Result: codehost.RunPassed, Attempt: 2}, 0); got != nil || err != nil {
		t.Fatalf("got %v, %v", got, err)
	}
}

// shaAttempts is a Source whose job attempts are per commit, as the code
// host keeps them.
type shaAttempts struct {
	Source
	bySHA map[string][]codehost.JobAttempt
	read  []string
}

func (a *shaAttempts) JobAttempts(_ context.Context, _, _, sha string) ([]codehost.JobAttempt, error) {
	a.read = append(a.read, sha)
	return a.bySHA[sha], nil
}

func (a *shaAttempts) FailedTests(context.Context, string, string, int64) ([]string, error) {
	return []string{"TestEveryStartReason"}, nil
}

// A job that failed on one commit of a pull request and passed on the next
// commit isn't flaky (#6271): the fix was pushed, nothing was re-run. Only
// attempts of the re-run's own commit count; the same commit failing and
// then passing still is flaky.
func TestNoteFlakyNeverMixesCommits(t *testing.T) {
	t.Parallel()
	a, b := "bcce655000000000000000000000000000000000", "a6ca552000000000000000000000000000000000"
	src := &shaAttempts{bySHA: map[string][]codehost.JobAttempt{
		a: {at(0, 1, "test (all)", "failure")},
		b: {at(10, 2, "test (all)", "success"), at(20, 3, "test (all)", "success")},
	}}
	r := &Router{Src: src}
	got, err := r.NoteFlaky(context.Background(), "acme/app", codehost.Run{SHA: b, Result: codehost.RunPassed, Attempt: 2}, 6252)
	if err != nil || len(got) != 0 {
		t.Fatalf("a pass on the next commit: events %+v, err %v, want none", got, err)
	}
	if !slices.Equal(src.read, []string{b}) {
		t.Fatalf("read commits %v, want only the re-run's %s", src.read, b)
	}
	src.bySHA[b] = append(src.bySHA[b], at(5, 4, "test (all)", "failure"))
	got, err = r.NoteFlaky(context.Background(), "acme/app", codehost.Run{SHA: b, Result: codehost.RunPassed, Attempt: 2}, 6252)
	if err != nil || len(got) != 1 || got[0].PR != 6252 || !strings.HasPrefix(got[0].Detail, b[:12]+" test (all)") {
		t.Fatalf("a fail then pass on the same commit: events %+v, err %v, want one", got, err)
	}
}

type noAttempts struct{ Source }

func TestNoteFlakyReadFailureRecordsNothing(t *testing.T) {
	t.Parallel()
	src := &attemptsSrc{err: errors.New("down")}
	got, err := (&Router{Src: src}).NoteFlaky(context.Background(), "acme/app", codehost.Run{SHA: "abc", Result: codehost.RunPassed, Attempt: 2}, 0)
	if err == nil || got != nil {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestFlakyJobsOrder(t *testing.T) {
	t.Parallel()
	got := flakyJobs([]codehost.JobAttempt{at(0, 1, "b", "failure"), at(1, 2, "a", "failure"), at(2, 3, "b", "failure"), at(9, 4, "a", "success"), at(9, 5, "b", "success")})
	if len(got) != 2 || got[0].job != "b" || got[1].job != "a" || !reflect.DeepEqual(got[0].failed, []int64{3, 1}) {
		t.Fatalf("got %+v", got)
	}
}

// attemptsFilesSrc also says each test's file.
type attemptsFilesSrc struct{ attemptsSrc }

func (a *attemptsFilesSrc) FailedTestFiles(ctx context.Context, owner, name string, id int64) ([]events.FailedTest, error) {
	return []events.FailedTest{{Name: "TestRace", Path: "pkg/race_test.go"}, {Name: "TestB"}}, nil
}

func TestNoteFlakyCarriesTheTestFile(t *testing.T) {
	t.Parallel()
	src := &attemptsFilesSrc{attemptsSrc{attempts: []codehost.JobAttempt{at(0, 1, "test", "failure"), at(10, 2, "test", "success")}}}
	got, err := (&Router{Src: src}).NoteFlaky(context.Background(), "acme/app", codehost.Run{SHA: "0123456789abcdef", Result: codehost.RunPassed, Attempt: 2}, 0)
	if err != nil || len(got) != 1 {
		t.Fatalf("events = %+v, err %v", got, err)
	}
	if want := "0123456789ab test :: TestRace | TestB @@ pkg/race_test.go | "; got[0].Detail != want {
		t.Fatalf("detail = %q, want %q", got[0].Detail, want)
	}
}

// attemptsRunnerSrc says, for each failed attempt, whether only its runner failed.
type attemptsRunnerSrc struct {
	attemptsSrc
	runner map[int64]bool
	fail   map[int64]bool
}

func (a *attemptsRunnerSrc) FailedAttempt(ctx context.Context, owner, name string, id int64) ([]events.FailedTest, bool, error) {
	if a.fail[id] {
		return nil, false, errors.New("boom")
	}
	return nil, a.runner[id], nil
}

func TestNoteFlakyIgnoresRunnerProblems(t *testing.T) {
	t.Parallel()
	run := codehost.Run{SHA: "0123456789abcdef", Result: codehost.RunPassed, Attempt: 2}
	pass := func(job string, id int64) codehost.JobAttempt { return at(50, id, job, "success") }
	cases := []struct {
		name     string
		attempts []codehost.JobAttempt
		runner   map[int64]bool
		fail     map[int64]bool
		want     int
	}{
		{"only failure was the runner", []codehost.JobAttempt{at(0, 1, "a", "failure"), pass("a", 2)}, map[int64]bool{1: true}, nil, 0},
		{"all failures were the runner", []codehost.JobAttempt{at(0, 1, "a", "failure"), at(5, 3, "a", "failure"), pass("a", 2)}, map[int64]bool{1: true, 3: true}, nil, 0},
		{"four set-up failures then a pass", []codehost.JobAttempt{at(0, 1, "a", "failure"), at(1, 3, "a", "failure"), at(2, 4, "a", "failure"), at(3, 5, "a", "failure"), pass("a", 2)}, map[int64]bool{1: true, 3: true, 4: true, 5: true}, nil, 0},
		{"one real failure", []codehost.JobAttempt{at(0, 1, "a", "failure"), at(5, 3, "a", "failure"), pass("a", 2)}, map[int64]bool{1: true}, nil, 1},
		{"read failed", []codehost.JobAttempt{at(0, 1, "a", "failure"), pass("a", 2)}, map[int64]bool{1: true}, map[int64]bool{1: true}, 1},
		{"real failure", []codehost.JobAttempt{at(0, 1, "a", "failure"), pass("a", 2)}, nil, nil, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src := &attemptsRunnerSrc{attemptsSrc: attemptsSrc{attempts: tc.attempts}, runner: tc.runner, fail: tc.fail}
			got, err := (&Router{Src: src}).NoteFlaky(context.Background(), "acme/app", run, 0)
			if err != nil || len(got) != tc.want {
				t.Fatalf("events = %+v, err %v; want %d", got, err, tc.want)
			}
		})
	}
}

func TestNoteFlakyCountsUnreadRunnerFailures(t *testing.T) {
	t.Parallel()
	var attempts []codehost.JobAttempt
	runner := map[int64]bool{}
	for i := int64(1); i <= flakyTestReads+1; i++ { // one more failed attempt than the read cap
		attempts = append(attempts, at(int(i), i, "a", "failure"))
		runner[i] = true
	}
	attempts = append(attempts, at(50, 99, "a", "success"))
	src := &attemptsRunnerSrc{attemptsSrc: attemptsSrc{attempts: attempts}, runner: runner}
	got, err := (&Router{Src: src}).NoteFlaky(context.Background(), "acme/app", codehost.Run{SHA: "0123456789abcdef", Result: codehost.RunPassed, Attempt: 2}, 0)
	if err != nil || len(got) != 1 {
		t.Fatalf("events = %+v, err %v; want one (an attempt wasn't read)", got, err)
	}
}

// memQuarantine is a QuarantineStore in memory; err fails every call.
type memQuarantine struct {
	mu      sync.Mutex
	list    []QuarantinedTest
	reads   map[int64][]string // saved failed tests (named when listed)
	unnamed map[int64]bool
	err     error
}

func (m *memQuarantine) AddQuarantined(_ context.Context, q QuarantinedTest, most int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return false, m.err
	}
	for _, o := range m.list {
		if o.Repo == q.Repo && o.Test == q.Test {
			return true, nil
		}
	}
	if len(m.list) >= most {
		return false, nil
	}
	m.list = append(m.list, q)
	return true, nil
}

func (m *memQuarantine) Quarantined(_ context.Context, repo string, most int) ([]QuarantinedTest, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return nil, m.err
	}
	var out []QuarantinedTest
	for _, q := range m.list {
		if strings.EqualFold(q.Repo, repo) && len(out) < most {
			out = append(out, q)
		}
	}
	return out, nil
}

func (m *memQuarantine) SetQuarantineIssue(_ context.Context, repo, test string, issue int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.list {
		if m.list[i].Test == test {
			m.list[i].Issue = issue
		}
	}
	return m.err
}

func (m *memQuarantine) Unquarantine(_ context.Context, repo, test string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	m.list = slices.DeleteFunc(m.list, func(q QuarantinedTest) bool { return q.Test == test })
	return nil
}

func (m *memQuarantine) SaveFailedTests(_ context.Context, repo string, id int64, tests []string, named bool, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.reads == nil {
		m.reads, m.unnamed = map[int64][]string{}, map[int64]bool{}
	}
	m.reads[id], m.unnamed[id] = tests, !named
	return m.err
}

func (m *memQuarantine) FailedTests(_ context.Context, repo string, id int64) ([]string, bool, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return nil, false, false, m.err
	}
	t, ok := m.reads[id]
	if !ok && !m.unnamed[id] {
		return nil, false, false, nil
	}
	return t, !m.unnamed[id], true, nil
}

func (m *memQuarantine) tests() (out []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.list {
		out = append(out, m.list[i].Test)
	}
	return out
}

// quarantineSrc is the route fake with job attempts by commit, the tests
// each failed attempt names, and issue states; flaky issues are found by
// title in titled.
type quarantineSrc struct {
	*fake
	mu          sync.Mutex
	attempts    map[string][]codehost.JobAttempt
	failed      map[int64][]events.FailedTest
	runner      map[int64]bool
	states      map[int]string
	titled      map[string]int // title → issue number
	failedReads int
	finds       int
}

func (q *quarantineSrc) JobAttempts(_ context.Context, _, _, sha string) ([]codehost.JobAttempt, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.attempts[sha], nil
}

func (q *quarantineSrc) FailedTests(context.Context, string, string, int64) ([]string, error) {
	return nil, errors.New("not used: FailedAttempt is")
}

func (q *quarantineSrc) FailedAttempt(_ context.Context, _, _ string, id int64) ([]events.FailedTest, bool, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.failedReads++
	return q.failed[id], q.runner[id], nil
}

func (q *quarantineSrc) IssueState(_ context.Context, _, _ string, n int) (string, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if s, ok := q.states[n]; ok {
		return s, nil
	}
	return "", errors.New("not found")
}

func (q *quarantineSrc) FindTitledIssue(_ context.Context, _, _, title string) (int, bool, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.finds++
	n := q.titled[title]
	return n, n != 0 && q.states[n] == "open", nil
}

const flakySHA = "fedcba9876543210"

// quarantineRouter is a router whose main has one failing run (ID 42, on
// flakySHA) whose job "test" (attempt 5) failed in TestRace, with TestRace
// quarantined and its flaky issue (#77) open.
func quarantineRouter(t *testing.T) (*Router, *quarantineSrc, *memQuarantine) {
	t.Helper()
	f := baseFake()
	f.runs = []codehost.Run{
		{ID: "42", Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Status: codehost.RunFinished, SHA: flakySHA, Branch: "main", Created: now.Add(-time.Minute)},
		{ID: "40", Name: "ci", Result: codehost.RunPassed, Status: codehost.RunFinished, SHA: "aaaaaaaaaaaa", Branch: "main", Created: now.Add(-time.Hour)},
	}
	src := &quarantineSrc{
		fake: f,
		attempts: map[string][]codehost.JobAttempt{flakySHA: {
			at(0, 4, "lint", "success"), at(0, 5, "test", "failure"),
		}},
		failed: map[int64][]events.FailedTest{5: {{Name: "TestRace"}}},
		states: map[int]string{77: "open"},
		titled: map[string]int{FlakyIssueTitle("TestRace"): 77},
	}
	q := &memQuarantine{list: []QuarantinedTest{{Repo: "acme/app", Test: "TestRace", Job: "test", Added: now.Add(-time.Hour)}}}
	r := newRouter(t, f)
	r.Src, r.Quarantine, r.FlakyIssues = src, q, src
	return r, src, q
}

// #3940: a test that failed on main and passed on a re-run of the same
// commit goes on the quarantine list; one on a pull request's branch, a
// job that named no tests, or a commit whose branch isn't known doesn't.
func TestNoteFlakyQuarantinesMainTests(t *testing.T) {
	t.Parallel()
	r, src, q := quarantineRouter(t)
	q.list = nil
	src.attempts["0123456789abcdef"] = []codehost.JobAttempt{
		at(0, 1, "test", "failure"), at(10, 2, "test", "success"),
		at(0, 3, "e2e", "failure"), at(10, 6, "e2e", "success"),
	}
	src.failed[1] = []events.FailedTest{{Name: "TestRace"}, {Name: "TestB"}}
	ctx := context.Background()
	run := codehost.Run{SHA: "0123456789abcdef", Branch: "main", Event: "push", Result: codehost.RunPassed, Attempt: 2}
	if _, err := r.NoteFlaky(ctx, "acme/app", run, 0); err != nil {
		t.Fatal(err)
	}
	if got := q.tests(); len(got) != 0 {
		t.Fatalf("listed %v before the default branch was known", got)
	}
	readMainState(t, r) // the router now knows main's name
	for _, other := range []codehost.Run{
		{SHA: run.SHA, Branch: "feature", Event: "pull_request", Result: codehost.RunPassed, Attempt: 2},
		{SHA: run.SHA, Branch: "main", Event: "pull_request", Result: codehost.RunPassed, Attempt: 2}, // a fork's "main"
	} {
		if _, err := r.NoteFlaky(ctx, "acme/app", other, 7); err != nil {
			t.Fatal(err)
		}
	}
	if got := q.tests(); len(got) != 0 {
		t.Fatalf("a pull request's flaky test was listed: %v", got)
	}
	if _, err := r.NoteFlaky(ctx, "acme/app", run, 0); err != nil {
		t.Fatal(err)
	}
	// e2e named no tests: the whole job is never quarantined.
	if got := q.tests(); !slices.Equal(got, []string{"TestRace", "TestB"}) {
		t.Fatalf("listed %v, want TestRace and TestB", got)
	}
	if q.list[0].SHA != "0123456789ab" || q.list[0].Job != "test" {
		t.Fatalf("entry = %+v", q.list[0])
	}
}

// #401: tests that fail together (FlakyTogether or more in one job) get one
// issue for the job and are never quarantined, so main counts as red when
// they fail and they take no place from single tests. Two still are.
func TestNoteFlakyDoesNotQuarantineTestsThatFailTogether(t *testing.T) {
	t.Parallel()
	for _, n := range []int{FlakyTogether - 1, FlakyTogether, 12} {
		r, src, q := quarantineRouter(t)
		q.list = nil
		readMainState(t, r)
		src.attempts["0123456789abcdef"] = []codehost.JobAttempt{at(0, 1, "test", "failure"), at(10, 2, "test", "success")}
		var found []events.FailedTest
		for i := range n {
			found = append(found, events.FailedTest{Name: fmt.Sprintf("TestT%02d", i)})
		}
		src.failed[1] = found
		run := codehost.Run{SHA: "0123456789abcdef", Branch: "main", Event: "push", Result: codehost.RunPassed, Attempt: 2}
		if _, err := r.NoteFlaky(context.Background(), "acme/app", run, 0); err != nil {
			t.Fatal(err)
		}
		want := n
		if n >= FlakyTogether {
			want = 0
		}
		if got := q.tests(); len(got) != want {
			t.Errorf("%d tests failed together: quarantined %v, want %d", n, got, want)
		}
	}
}

// The list is capped: past QuarantineMax a new test isn't listed, unless
// a listed test's issue closed (it leaves, and the new one takes its
// place) or one has had no issue for a day.
func TestQuarantineListIsCapped(t *testing.T) {
	t.Parallel()
	r, src, q := quarantineRouter(t)
	q.list = nil
	for i := range QuarantineMax {
		name := fmt.Sprintf("TestOld%d", i)
		q.list = append(q.list, QuarantinedTest{Repo: "acme/app", Test: name, Issue: 100 + i, Added: now.Add(-time.Hour)})
		src.states[100+i] = "open"
	}
	readMainState(t, r)
	src.attempts["0123456789abcdef"] = []codehost.JobAttempt{at(0, 1, "test", "failure"), at(10, 2, "test", "success")}
	src.failed[1] = []events.FailedTest{{Name: "TestNew"}}
	run := codehost.Run{SHA: "0123456789abcdef", Branch: "main", Event: "push", Result: codehost.RunPassed, Attempt: 2}
	if _, err := r.NoteFlaky(context.Background(), "acme/app", run, 0); err != nil {
		t.Fatal(err)
	}
	if got := q.tests(); len(got) != QuarantineMax || slices.Contains(got, "TestNew") {
		t.Fatalf("a full list took a new test: %v", got)
	}
	src.mu.Lock()
	src.states[103] = "closed"
	src.mu.Unlock()
	if _, err := r.NoteFlaky(context.Background(), "acme/app", run, 0); err != nil {
		t.Fatal(err)
	}
	if got := q.tests(); len(got) != QuarantineMax || slices.Contains(got, "TestOld3") || !slices.Contains(got, "TestNew") {
		t.Fatalf("after TestOld3's issue closed: %v, want it replaced by TestNew", got)
	}
}

// #4061: a quarantined test that failed on main is told to
// QuarantinedFailed with its issue, the commit and the run; a failure
// that isn't only quarantined tests tells nothing.
func TestQuarantinedFailureIsReported(t *testing.T) {
	t.Parallel()
	r, src, _ := quarantineRouter(t)
	var got []QuarantinedFailure
	r.QuarantinedFailed = func(_ context.Context, repo string, f QuarantinedFailure) {
		if repo != "acme/app" {
			t.Errorf("repo %q", repo)
		}
		got = append(got, f)
	}
	if ms := readMainState(t, r); ms.Red {
		t.Fatalf("want green: %+v", ms)
	}
	want := QuarantinedFailure{Test: "TestRace", Issue: 77, SHA: flakySHA, RunID: 42}
	if len(got) == 0 || got[0] != want {
		t.Fatalf("told %+v, want %+v", got, want)
	}
	r2, src2, _ := quarantineRouter(t)
	src2.failed[5] = []events.FailedTest{{Name: "TestRace"}, {Name: "TestOther"}}
	r2.QuarantinedFailed = func(context.Context, string, QuarantinedFailure) { t.Error("told about a red main") }
	if ms := readMainState(t, r2); !ms.Red {
		t.Fatalf("want red: %+v", ms)
	}
	_ = src
}

// #4061: the open flaky issue of a quarantined test goes after urgent
// tasks and before the others; the rest keep their order.
func TestQuarantinedIssueGoesFirst(t *testing.T) {
	t.Parallel()
	r, _, q := quarantineRouter(t)
	q.list[0].Issue = 77
	task := func(n int) Task {
		return Task{Ref: "#" + strconv.Itoa(n), SourceName: "github"}
	}
	urgent := task(5)
	urgent.Priority = UrgentPriority
	tasks := []Task{task(3), urgent, task(77), task(4)}
	r.markQuarantined(context.Background(), "acme/app", tasks)
	var refs []string
	for _, tk := range tasks {
		refs = append(refs, tk.Ref)
	}
	if got := strings.Join(refs, " "); got != "#5 #77 #3 #4" {
		t.Fatalf("order %s, want #5 #77 #3 #4", got)
	}
	// With no list, nothing moves.
	r.Quarantine = nil
	tasks = []Task{task(3), task(77)}
	r.markQuarantined(context.Background(), "acme/app", tasks)
	if tasks[0].Ref != "#3" {
		t.Fatalf("moved without a list: %+v", tasks)
	}
}

// #5111: FailedTestNames reads an attempt once and then gives what was
// saved; a list with a test that can't be named is none (a part of the
// failures must not read as all of them).
func TestFailedTestNamesReadsOnceAndFailsClosed(t *testing.T) {
	t.Parallel()
	r, src, _ := quarantineRouter(t)
	src.failed[5] = []events.FailedTest{{Name: "TestRace"}, {Name: "TestB@x"}}
	src.failed[6] = []events.FailedTest{{Name: "TestA"}, {Name: "   "}}
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if got := r.FailedTestNames(ctx, "acme", "app", 5); !slices.Equal(got, []string{"TestRace", "TestB_x"}) {
			t.Fatalf("call %d: names %v", i+1, got)
		}
		if got := r.FailedTestNames(ctx, "acme", "app", 6); got != nil {
			t.Fatalf("call %d: a test that can't be named gave %v, want none", i+1, got)
		}
	}
	if src.failedReads != 2 {
		t.Fatalf("%d reads of the code host for 2 attempts called twice, want 2", src.failedReads)
	}
}

// #5250: a host list that reached the cut may have more failures behind
// it, so it is never fully named, even when its names collapse to fewer
// once formed; on the first read and on a read from what was saved. One
// name short of the cut still names its tests.
func TestFailedTestNamesCutListIsNeverNamed(t *testing.T) {
	t.Parallel()
	r, src, _ := quarantineRouter(t)
	ctx := context.Background()
	cut := make([]events.FailedTest, dispatch.FailedTestsCut)
	for i := range cut {
		cut[i] = events.FailedTest{Name: "TestA"} // repeats collapse to one name
	}
	src.failed[7] = cut
	src.failed[8] = cut[:dispatch.FailedTestsCut-1]
	for i := 0; i < 2; i++ {
		if got := r.FailedTestNames(ctx, "acme", "app", 7); got != nil {
			t.Fatalf("call %d: a cut list gave %v, want none", i+1, got)
		}
		if got := r.FailedTestNames(ctx, "acme", "app", 8); len(got) != 1 {
			t.Fatalf("call %d: a list below the cut gave %v, want its one name", i+1, got)
		}
	}
	if src.failedReads != 2 {
		t.Fatalf("%d reads for 2 attempts called twice, want 2", src.failedReads)
	}
}

// Which jobs failed on a commit is told only when every job's newest
// attempt says something: a skipped job is fine, a stale one isn't told.
func TestNewestFailedReadsEveryEnd(t *testing.T) {
	t.Parallel()
	for word, want := range map[string]bool{"success": true, "skipped": true, "neutral": true, "failure": true, "timed_out": true,
		"cancelled": false, "startup_failure": false, "stale": false, "action_required": false} {
		ids, ok := newestFailed([]codehost.JobAttempt{at(0, 1, "test", "failure"), at(0, 2, "lint", word)})
		if ok != want || (ok && ids[0] != 1) {
			t.Errorf("%s: ids %v, ok %v; want ok %v", word, ids, ok, want)
		}
	}
}

// attemptsSetupSrc also says which failed attempts failed only in a setup step.
type attemptsSetupSrc struct {
	attemptsRunnerSrc
	setup map[int64]bool
	err   map[int64]bool
}

func (a *attemptsSetupSrc) SetupFailedAttempt(_ context.Context, _, _ string, id int64, _ []string) (bool, error) {
	if a.err[id] {
		return false, errors.New("boom")
	}
	return a.setup[id], nil
}

func TestNoteFlakyIgnoresSetupFailures(t *testing.T) {
	t.Parallel()
	run := codehost.Run{SHA: "0123456789abcdef", Result: codehost.RunPassed, Attempt: 2}
	pass := at(50, 2, "a", "success")
	cases := []struct {
		name     string
		attempts []codehost.JobAttempt
		setup    map[int64]bool
		err      map[int64]bool
		want     int
	}{
		{"failed only in a setup step", []codehost.JobAttempt{at(0, 1, "a", "failure"), pass}, map[int64]bool{1: true}, nil, 0},
		{"one setup failure, one real", []codehost.JobAttempt{at(0, 1, "a", "failure"), at(5, 3, "a", "failure"), pass}, map[int64]bool{1: true}, nil, 1},
		{"failing step can't be read", []codehost.JobAttempt{at(0, 1, "a", "failure"), pass}, map[int64]bool{1: true}, map[int64]bool{1: true}, 1},
		{"failed in a test step", []codehost.JobAttempt{at(0, 1, "a", "failure"), pass}, nil, nil, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src := &attemptsSetupSrc{attemptsRunnerSrc: attemptsRunnerSrc{attemptsSrc: attemptsSrc{attempts: tc.attempts}}, setup: tc.setup, err: tc.err}
			got, err := (&Router{Src: src}).NoteFlaky(context.Background(), "acme/app", run, 0)
			if err != nil || len(got) != tc.want {
				t.Fatalf("events = %+v, err %v; want %d", got, err, tc.want)
			}
		})
	}
}
