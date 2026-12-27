package events

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestLog(t *testing.T) {
	var nilLog *Log
	nilLog.Add(Event{Repo: "a/b", Kind: PROpened}) // no panic
	nilLog.Written(1)
	l := &Log{}
	t0 := time.Unix(1000, 0)
	l.Add(Event{At: t0, Repo: "acme/app", Kind: ClaimGranted, Agent: "octo/b1", Task: "#5"})
	l.Add(Event{At: t0.Add(time.Minute), Repo: "acme/web", Kind: PROpened, PR: 3})
	l.Add(Event{At: t0.Add(2 * time.Minute), Repo: "ACME/app", Kind: PRMerged, PR: 7})
	l.Add(Event{Repo: "acme/app"}) // no kind: ignored
	if r := l.Recent("acme/app", 10); len(r) != 2 || r[0].Kind != PRMerged || r[1].Kind != ClaimGranted {
		t.Fatalf("recent: %+v", r)
	}
	p, mark := l.Pending()
	if len(p) != 3 {
		t.Fatalf("pending: %d", len(p))
	}
	// An event added while the batch is being written stays pending.
	l.Add(Event{Repo: "acme/app", Kind: CIPassed, PR: 7})
	l.Written(mark)
	if p, _ := l.Pending(); len(p) != 1 || p[0].Kind != CIPassed {
		t.Fatalf("after writing: %+v", p)
	}
	l.Restore([]Event{
		{At: t0.Add(-time.Hour), Repo: "acme/app", Kind: CIFailed},
		{At: t0.Add(-2 * time.Hour), Repo: "acme/app", Kind: PROpened}, // newest first, as the database gives them
	})
	if r := l.Recent("acme/app", 10); len(r) != 5 || r[3].Kind != CIFailed || r[4].Kind != PROpened {
		t.Fatalf("restored: %+v", r)
	}
	if p, _ := l.Pending(); len(p) != 1 {
		t.Fatal("restored events would be written again")
	}
}

func TestLogBounds(t *testing.T) {
	l := &Log{}
	// Text the database refuses is cleaned; long text is cut.
	l.Add(Event{Repo: "a/b", Kind: ClaimGranted, Agent: "b\x00ad", Task: strings.Repeat("é", 300), Detail: "x\xff"})
	p, _ := l.Pending()
	if p[0].Agent != "bad" || len(p[0].Task) > 200 || p[0].Detail != "x" {
		t.Fatalf("cleaned: %+v", p[0])
	}
	// A busy repository doesn't push another one's events out.
	l.Add(Event{Repo: "quiet/one", Kind: PRMerged})
	for i := 0; i < 3*KeepPerRepo; i++ {
		l.Add(Event{Repo: "busy/one", Kind: CanMerge})
	}
	if len(l.Recent("quiet/one", 5)) != 1 || len(l.Recent("busy/one", 1000)) > 2*KeepPerRepo {
		t.Fatal("per-repository limits")
	}
	// Pending is bounded; the drop is reported once.
	for i := 0; i < keepPending; i++ {
		l.Add(Event{Repo: "x/y", Kind: CanMerge})
	}
	if d := l.Written(0); d == 0 {
		t.Fatal("drops not reported")
	}
	if p, _ := l.Pending(); len(p) > keepPending {
		t.Fatalf("pending %d", len(p))
	}
	if l.Written(0) != 0 {
		t.Fatal("drop reported twice")
	}
}

func TestOnAdd(t *testing.T) {
	var l Log
	var got []Event
	l.OnAdd = func(e Event) {
		// The lock is free: the listener may read the log.
		_ = l.Recent(e.Repo, 1)
		got = append(got, e)
	}
	l.Add(Event{Repo: "acme/app", Kind: PRMerged, PR: 3})
	if !l.AddOnce(Event{Repo: "acme/app", Kind: PRClosed, PR: 4}, "k", time.Time{}) {
		t.Fatal("AddOnce didn't record")
	}
	if l.AddOnce(Event{Repo: "acme/app", Kind: PRClosed, PR: 4}, "k", time.Time{}) {
		t.Fatal("AddOnce recorded twice")
	}
	l.Add(Event{Kind: PRMerged}) // no repository: not recorded
	if len(got) != 2 || got[0].Kind != PRMerged || got[1].Kind != PRClosed {
		t.Fatalf("OnAdd got %+v", got)
	}
	var nilLog *Log
	nilLog.Add(Event{Repo: "acme/app", Kind: PRMerged}) // doesn't panic
}

func TestAddOnceEvictsOldestKey(t *testing.T) {
	var l Log
	// PRSize isn't kept in Recent, so only the keys decide.
	add := func(i int) bool {
		return l.AddOnce(Event{Repo: "acme/app", Kind: PRSize, PR: i}, fmt.Sprint("k", i), time.Time{})
	}
	for i := 0; i < keepOnce; i++ {
		if !add(i) {
			t.Fatalf("key %d not recorded", i)
		}
	}
	if add(5) {
		t.Fatal("a kept key recorded twice")
	}
	if !add(keepOnce) { // one over: only k0 goes
		t.Fatal("new key not recorded")
	}
	if n := len(l.once["acme/app"].set); n != keepOnce {
		t.Fatalf("%d keys kept, want %d", n, keepOnce)
	}
	for i := 1; i <= keepOnce; i++ {
		if add(i) {
			t.Fatalf("key %d forgotten", i)
		}
	}
	if !add(0) {
		t.Fatal("the oldest key wasn't the one to go")
	}
	if add(keepOnce) || !add(1) { // k0 came back, so k1 went
		t.Fatal("eviction order")
	}
}

func TestAddOnceFallsBackToEvents(t *testing.T) {
	var l Log
	t0 := time.Unix(1000, 0)
	// Restored after a restart: the event is kept, its key is gone.
	l.Add(Event{At: t0, Repo: "Acme/App", Kind: Review, PR: 3, Agent: "Octo/Rev", Detail: "d"})
	e := Event{At: t0.Add(time.Hour), Repo: "acme/app", Kind: Review, PR: 3, Agent: "octo/rev", Detail: "d"}
	if l.AddOnce(e, "c1", t0) {
		t.Fatal("recorded again though a kept event matches (any case)")
	}
	if l.AddOnce(e, "c1", time.Time{}) {
		t.Fatal("the key wasn't remembered after the fallback matched")
	}
	if !l.AddOnce(e, "c2", t0.Add(time.Second)) {
		t.Fatal("a kept event older than since blocked the add")
	}
	other := e
	other.Detail = "other"
	if !l.AddOnce(other, "c3", t0) {
		t.Fatal("a different detail blocked the add")
	}
	other = e
	other.Agent = "octo/someone"
	if !l.AddOnce(other, "c4", t0) {
		t.Fatal("a different agent blocked the add")
	}
}

// #970: a stats-only kind is never kept among the events the fallback
// reads, so for it only the key counts, whatever since says.
func TestAddOnceStatsOnlyKeyOnly(t *testing.T) {
	var l Log
	t0 := time.Unix(1000, 0)
	e := Event{At: t0, Repo: "acme/app", Kind: TestRun, PR: 3, Detail: "go test failure 3"}
	if !l.AddOnce(e, "r1", time.Time{}) {
		t.Fatal("first add not recorded")
	}
	if l.AddOnce(e, "r1", time.Time{}) {
		t.Fatal("recorded twice under one key")
	}
	if !l.AddOnce(e, "r2", time.Time{}) {
		t.Fatal("a new key with the same event wasn't recorded: since counted for a stats-only kind")
	}
}

func TestDroppedEventsMarkTheirDays(t *testing.T) {
	var l Log
	at := time.Date(2026, 11, 5, 23, 59, 0, 0, time.UTC)
	for i := 0; i <= keepPending+1; i++ {
		l.Add(Event{At: at, Repo: "Acme/App", Kind: PROpened, PR: i + 1})
	}
	got := l.LostDays("acme/app")
	if len(got) != 1 || !got[0].Equal(time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("LostDays = %v", got)
	}
	if l.LostDays("other/repo") != nil {
		t.Error("another repository lost nothing")
	}
}

// Restore leaves the stats-only kinds (pr_phase and the rest) out of the
// events pages show, as Add does.
func TestRestoreSkipsStatsOnlyKinds(t *testing.T) {
	var l Log
	t0 := time.Unix(1000, 0)
	list := []Event{{At: t0.Add(time.Hour), Repo: "acme/app", Kind: CIPassed, PR: 7}}
	for i, k := range StatsOnly() {
		list = append(list, Event{At: t0.Add(-time.Duration(i) * time.Minute), Repo: "acme/app", Kind: k, PR: 7, Detail: "x"})
	}
	list = append(list, Event{At: t0.Add(-time.Hour), Repo: "acme/app", Kind: PROpened, PR: 7})
	l.Restore(list)
	r := l.Recent("acme/app", 100)
	if len(r) != 2 || r[0].Kind != CIPassed || r[1].Kind != PROpened {
		t.Fatalf("restored %+v, want only ci_passed and pr_opened", r)
	}
}

func TestStatsOnlyListsTheKinds(t *testing.T) {
	list := StatsOnly()
	if len(list) != len(statsOnly) {
		t.Fatalf("%v, want %d kinds", list, len(statsOnly))
	}
	for _, k := range list {
		if !statsOnly[k] {
			t.Errorf("%q is not stats only", k)
		}
	}
}

// AuditKinds is the trust design's section 6 list: every kind of the
// Report's "Changes and actions" filter and the other audit entries (#5083),
// sorted, and a copy each time. The store's TestAuditEventsReadsEveryKind
// reads each one back from the database, so none lives only among the
// newest events in memory.
func TestAuditKinds(t *testing.T) {
	t.Parallel()
	want := []string{
		// The Report's filter before #5083.
		PRMerged, MergeRecorded, PRReverts, SettingChanged, ModeChanged,
		PausedEverything, ResumedEverything, PauseUntilChanged,
		AgentPaused, AgentResumed, AgentAccepted,
		LaunchPaused, LaunchResumed, LaunchBudgetChanged,
		WorkerKeyMade, TokenCancelled, TokenCancelledAll,
		LauncherAdded, LauncherRemoved, LauncherPaused, LauncherResumed,
		LauncherTierChanged, LauncherRolesChanged, LauncherRunsAsChanged,
		// The audit entries it left out.
		MergeUndone, RunStopped, AgentMergedInHandOut, LauncherSecretReplaced,
		// Mergepace undoing a merge that broke main by itself (#5307).
		AutoReverted,
		UsageReportIgnored, ProposalApplied, TaskAdded, TaskChanged, TaskRemoved,
		// Person actions that went only to the server log (#5085).
		AwayStarted, AwayEnded, AgentForgotten, MergeResumed, CheckRequired,
		// A pin moved by a push (#5298).
		ReferenceMoved,
		// A launcher of a replaced repository moved to this one (#56).
		LauncherRebound,
		// Accept on a held task's page (#5320).
		TaskAccepted,
		// A new address on the Agents page (#843).
		LauncherAddressChanged,
	}
	sort.Strings(want)
	got := AuditKinds()
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("kinds:\n got %v\nwant %v", got, want)
	}
	got[0] = "changed"
	if AuditKinds()[0] != want[0] {
		t.Fatal("changing the list returned changed the next one")
	}
	for _, k := range want {
		if !IsAudit(k) {
			t.Errorf("IsAudit(%q) = false", k)
		}
	}
	for _, k := range []string{ClaimGranted, CIFailed, TaskDone, "", "changed"} {
		if IsAudit(k) {
			t.Errorf("IsAudit(%q) = true", k)
		}
	}
}

// An approval through Mergepace is the general reviewer's or one kind's
// (#1535); a review on the code host, a refused approval and a hand-out
// aren't.
func TestIsApproval(t *testing.T) {
	t.Parallel()
	for _, k := range []string{Approved, KindApproved} {
		if !IsApproval(k) {
			t.Errorf("IsApproval(%q) = false", k)
		}
	}
	for _, k := range []string{Review, ApproveRefused, ReviewHandedOut, CanMerge, ""} {
		if IsApproval(k) {
			t.Errorf("IsApproval(%q) = true", k)
		}
	}
}

// onboarding_step is for the Report only: it never takes a place among a
// repository's newest events, and it is recorded once per key.
func TestOnboardingStepIsStatsOnly(t *testing.T) {
	var l Log
	e := Event{Repo: "acme/app", Kind: OnboardingStep, Detail: OnboardingCode}
	if !l.AddOnce(e, "onboarding code", time.Time{}) || l.AddOnce(e, "onboarding code", time.Time{}) {
		t.Fatal("recorded twice, or not at all")
	}
	if got := l.Recent("acme/app", KeepPerRepo); len(got) != 0 {
		t.Fatalf("in Recent: %v", got)
	}
	if list, _ := l.Pending(); len(list) != 1 || list[0].Detail != OnboardingCode {
		t.Fatalf("pending %v", list)
	}
}

// A stats-only kind is recorded once under one key (written for the
// stats) but never takes a place among a repository's newest events.
func TestStatsOnlyAddOnce(t *testing.T) {
	t.Parallel()
	var l Log
	e := Event{Repo: "acme/app", Kind: TaskSeen, Agent: "octo/b1", Detail: "#12"}
	if !l.AddOnce(e, "seen 1", time.Time{}) || l.AddOnce(e, "seen 1", time.Time{}) {
		t.Fatal("recorded twice under one key, or not at all")
	}
	if got := l.Recent("acme/app", KeepPerRepo); len(got) != 0 {
		t.Fatalf("in Recent: %v", got)
	}
	if list, _ := l.Pending(); len(list) != 1 || list[0].Kind != TaskSeen {
		t.Fatalf("pending %v", list)
	}
}

// An agent that asks for work counts as seen (LastAsked) even though
// task_asked stays out of Recent; a newer ask replaces an older one, and
// asks without an agent are left out.
func TestLastAsked(t *testing.T) {
	var l Log
	at := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	if _, ok := l.LastAsked("acme/app"); ok {
		t.Fatal("asked before anything was recorded")
	}
	l.Add(Event{At: at, Repo: "acme/app", Kind: TaskAsked, Agent: "octo/b1", Detail: "no_free_task"})
	l.Add(Event{At: at.Add(-time.Minute), Repo: "acme/app", Kind: TaskAsked, Agent: "octo/old", Detail: "no_free_task"})
	l.Add(Event{At: at.Add(time.Minute), Repo: "acme/app", Kind: TaskAsked, Detail: "no_free_task"})
	e, ok := l.LastAsked("ACME/app")
	if !ok || e.Agent != "octo/b1" || !e.At.Equal(at) {
		t.Fatalf("LastAsked: %+v %v", e, ok)
	}
	if got := l.Recent("acme/app", KeepPerRepo); len(got) != 0 {
		t.Fatalf("task_asked in Recent: %v", got)
	}
	for i := range keepRepos + 5 {
		l.Add(Event{At: at.Add(time.Duration(i+1) * time.Second), Repo: fmt.Sprintf("o/r%d", i), Kind: TaskAsked, Agent: "a"})
	}
	if len(l.asked) > keepRepos {
		t.Fatalf("%d repositories kept, want at most %d", len(l.asked), keepRepos)
	}
}

func TestDroppedTotalCountsOverflowAndDiscard(t *testing.T) {
	t.Parallel()
	var l Log
	if l.DroppedTotal() != 0 {
		t.Fatal("a new log has dropped nothing")
	}
	at := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	for i := 0; i <= keepPending; i++ {
		l.Add(Event{At: at, Repo: "acme/app", Kind: PROpened, PR: i + 1})
	}
	over := l.DroppedTotal()
	if over == 0 {
		t.Fatal("an overflow wasn't counted")
	}
	l.Discard([]Event{{At: at.AddDate(0, 0, 1), Repo: "acme/app", Kind: PROpened, PR: 1}})
	if got := l.DroppedTotal(); got != over+1 {
		t.Errorf("DroppedTotal = %d, want %d", got, over+1)
	}
	if days := l.LostDays("acme/app"); len(days) != 2 {
		t.Errorf("LostDays = %v, want the two days", days)
	}
	if n := l.Written(0); n != over+1 {
		t.Errorf("Written reported %d dropped, want %d", n, over+1)
	}
	if l.DroppedTotal() != over+1 {
		t.Error("Written reset the total")
	}
	(*Log)(nil).Discard([]Event{{}}) // no log: nothing happens
}

func TestPendingMarksLetAPrefixBeWritten(t *testing.T) {
	t.Parallel()
	var l Log
	at := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	for i := 1; i <= 5; i++ {
		l.Add(Event{At: at, Repo: "acme/app", Kind: PROpened, PR: i})
	}
	es, marks := l.PendingMarks()
	if len(es) != 5 || len(marks) != 5 {
		t.Fatalf("%d events, %d marks, want 5 each", len(es), len(marks))
	}
	l.Written(marks[1]) // the first two are saved
	if rest, _ := l.PendingMarks(); len(rest) != 3 || rest[0].PR != 3 {
		t.Errorf("after writing a prefix: %v, want #3-#5 left", rest)
	}
	if e, m := (*Log)(nil).PendingMarks(); e != nil || m != nil {
		t.Error("no log: nothing pending")
	}
}

// A revert opened on the code host (pr_reverts) is kept longer, so the
// Report and a trial still count the merge as undone after busy days or a
// restart, which read only the kept-longer kinds (#960).
func TestPRRevertsKeptLonger(t *testing.T) {
	t.Parallel()
	var l Log
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	l.Add(Event{At: at, Repo: "acme/app", Kind: PRReverts, PR: 52, Detail: "41"})
	for i := range 3 * KeepPerRepo {
		l.Add(Event{At: at.Add(time.Minute), Repo: "acme/app", Kind: CIPassed, PR: i})
	}
	got := l.KeptLonger("acme/app")
	if len(got) != 1 || got[0].Kind != PRReverts || got[0].Detail != "41" {
		t.Fatalf("KeptLonger: %+v", got)
	}
}

func TestFixerDetailRoundTrip(t *testing.T) {
	t.Parallel()
	id, rule := ParseFixerDetail(FixerDetail("s-1", "ci_failing"))
	if id != "s-1" || rule != "ci_failing" {
		t.Fatalf("got %q %q", id, rule)
	}
}
