package events

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// Review hand-outs, approvals, reviews and pull requests opened are kept
// apart from the busy kinds: hundreds of CI events don't push them out of
// KeptLonger, though they leave Recent's window.
func TestKeptLongerOutlivesBusyKinds(t *testing.T) {
	var l Log
	at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	l.Add(Event{At: at, Repo: "Acme/App", Kind: ReviewHandedOut, PR: 8, Detail: "bbb111 s-1"})
	l.Add(Event{At: at.Add(time.Second), Repo: "acme/app", Kind: Approved, PR: 9, Detail: "ccc222"})
	l.Add(Event{At: at.Add(2 * time.Second), Repo: "acme/app", Kind: PROpened, PR: 10})
	for i := range 3 * KeepPerRepo {
		l.Add(Event{At: at.Add(time.Minute), Repo: "acme/app", Kind: CIPassed, PR: i})
	}
	for _, e := range l.Recent("acme/app", KeepPerRepo) {
		if e.Kind != CIPassed {
			t.Fatalf("Recent still holds %+v", e)
		}
	}
	got := l.KeptLonger("ACME/app")
	if len(got) != 3 || got[0].Kind != PROpened || got[1].Kind != Approved || got[2].Kind != ReviewHandedOut {
		t.Fatalf("KeptLonger: %+v", got)
	}
	if other := l.KeptLonger("acme/other"); len(other) != 0 {
		t.Fatalf("other repo: %+v", other)
	}
	var nilLog *Log
	if nilLog.KeptLonger("acme/app") != nil {
		t.Fatal("nil log")
	}
}

// KeptLonger is bounded per repository: its newest KeepLongerPerRepo once
// they are older than KeepLongerFor, and never more than KeepLongerMost.
func TestKeptLongerBounded(t *testing.T) {
	var l Log
	at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	// Spread over more than KeepLongerFor: only the newest
	// KeepLongerPerRepo, and those younger than it, stay.
	step := 2 * KeepLongerFor / time.Duration(5*KeepLongerPerRepo)
	for i := range 5 * KeepLongerPerRepo {
		l.Add(Event{At: at.Add(time.Duration(i) * step), Repo: "acme/app", Kind: Review, PR: i})
	}
	got := l.KeptLonger("acme/app")
	newest := at.Add(time.Duration(5*KeepLongerPerRepo-1) * step)
	if got[0].PR != 5*KeepLongerPerRepo-1 || len(got) < KeepLongerPerRepo {
		t.Fatalf("got %d, newest %+v", len(got), got[0])
	}
	for _, e := range got[KeepLongerPerRepo:] {
		if newest.Sub(e.At) >= KeepLongerFor {
			t.Fatalf("kept %+v, older than %v and beyond the newest %d", e, KeepLongerFor, KeepLongerPerRepo)
		}
	}
	if oldest := got[len(got)-1]; newest.Sub(oldest.At) < KeepLongerFor-2*step {
		t.Fatalf("dropped young events: oldest kept %+v", oldest)
	}
	// All within KeepLongerFor: at most KeepLongerMost stay.
	var busy Log
	for i := range 2 * KeepLongerMost {
		busy.Add(Event{At: at.Add(time.Duration(i) * time.Millisecond), Repo: "acme/app", Kind: Review, PR: i})
	}
	if got := busy.KeptLonger("acme/app"); len(got) != KeepLongerMost || got[0].PR != 2*KeepLongerMost-1 {
		t.Fatalf("busy: got %d, newest %+v", len(got), got[0])
	}
	busy.mu.Lock()
	n := len(busy.longer["acme/app"])
	busy.mu.Unlock()
	if n >= KeepLongerMost+longerSlack {
		t.Fatalf("%d kept in memory", n)
	}
}

// A hand-out stays among the events kept longer while it can matter, however
// many reviews and pushes come after it (#761).
func TestKeptLongerKeepsYoungHandout(t *testing.T) {
	var l Log
	at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	l.Add(Event{At: at, Repo: "acme/app", Kind: ReviewHandedOut, PR: 1, Detail: "abc s-1"})
	for i := range 3 * KeepLongerPerRepo {
		l.Add(Event{At: at.Add(time.Second), Repo: "acme/app", Kind: PRPushed, PR: 100 + i, Detail: "def"})
	}
	got := l.KeptLonger("acme/app")
	if got[len(got)-1].Kind != ReviewHandedOut {
		t.Fatalf("the hand-out was dropped: oldest kept %+v", got[len(got)-1])
	}
}

// RestoreLonger brings back the kinds kept longer (newest first from the
// database), ignores other kinds, and puts what happened since the start
// after them.
func TestRestoreLonger(t *testing.T) {
	var l Log
	at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	l.Add(Event{At: at.Add(time.Hour), Repo: "acme/app", Kind: ReviewHandedOut, PR: 3, Detail: "new s-3"})
	l.RestoreLonger([]Event{
		{At: at.Add(time.Minute), Repo: "acme/app", Kind: Review, PR: 2, Detail: "approved abc"},
		{At: at.Add(time.Second), Repo: "acme/app", Kind: CIPassed, PR: 9},
		{At: at, Repo: "acme/app", Kind: ReviewHandedOut, PR: 1, Detail: "old s-1"},
	})
	got := l.KeptLonger("acme/app")
	if len(got) != 3 || got[0].PR != 3 || got[1].PR != 2 || got[2].PR != 1 {
		t.Fatalf("KeptLonger: %+v", got)
	}
	if r := l.Recent("acme/app", 10); len(r) != 1 {
		t.Fatalf("RestoreLonger changed Recent: %+v", r)
	}
	var nilLog *Log
	nilLog.RestoreLonger([]Event{{Repo: "a/b", Kind: Review}})
}

// KeptLongerKinds lists the kinds a query reads back.
func TestKeptLongerKinds(t *testing.T) {
	got := KeptLongerKinds()
	want := []string{AgentAccepted, AgentForgotten, AgentMergedInHandOut, AgentPaused, AgentResumed, ApproveRefused, Approved, AutoReverted, AwayEnded, AwayStarted, BranchDeleted, BuilderAsked, CheckRequired, CIFixed, CIHoldCleared, CIHoldEnded, CIHoldStarted, FixerEnded, FixerStarted, Flaky, HandoffPROpened, IssueChanged, IssueClosed, LauncherAddressChanged, LauncherRemoved, LauncherResumed, LauncherRolesChanged, LauncherRunsAsChanged, LauncherRunsAsSeen, LauncherTierChanged, MainGreen, MainRed, MergeRecorded, MergeResumed, MergeUndone, ModeChanged, PauseUntilChanged, PausedEverything, PRClosed, PRFlakyRerun, PRMerged, PROpened, PRPushed, PRRerunAfterMain, PRReverts, ProposalAgreed, ProposalApplied, ProposalDropped, ProposalSkipped, ResumedEverything, Review, ReviewHandedOut, ReviewHandoutEnded, RiskyMerged, RunStopped, ServerVersionChanged, SettingChanged, StuckSeen, TaskAccepted, TaskClosed, TokenCancelled, TokenCancelledAll, TriageAsked, WouldHave}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("kinds: %v", got)
	}
}

// The CI hold is read from the events kept longer, back to its last
// clearing; a run passing after it began (in Recent) ends it too.
func TestReadCIHold(t *testing.T) {
	t0 := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	from := t0.Add(-time.Hour).Format(time.RFC3339)
	l := &Log{}
	add := func(min int, kind, detail string) {
		l.Add(Event{At: t0.Add(time.Duration(min) * time.Minute), Repo: "acme/a", Kind: kind, Detail: detail})
	}
	read := func() CIHoldState { return ReadCIHold(l.KeptLonger("acme/a"), l.Recent("acme/a", KeepPerRepo)) }
	if h := read(); !h.Start.IsZero() || h.Ended || !h.Moved.IsZero() {
		t.Fatalf("no events: %+v", h)
	}
	add(0, CIHoldStarted, from)
	add(10, CIHoldStarted, t0.Format(time.RFC3339)) // a second copy: the oldest counts
	add(20, CIHoldEnded, from)
	for i := range 2 * KeepPerRepo {
		add(30, ClaimGranted, fmt.Sprint(i))
	}
	h := read()
	if h.Start.Format(time.RFC3339) != from || !h.Ended || h.EndedFrom.Format(time.RFC3339) != from || !h.Last.Equal(t0.Add(20*time.Minute)) || !h.Moved.IsZero() {
		t.Fatalf("after the busy kinds: %+v", h)
	}
	add(40, CIPassed, "")
	if h := read(); !h.Moved.Equal(t0.Add(40 * time.Minute)) {
		t.Fatalf("a run passed: %+v", h)
	}
	l.Add(Event{At: t0.Add(40 * time.Minute), Repo: "acme/a", Kind: CIHoldCleared, Detail: CIPassed})
	if h := read(); !h.Start.IsZero() || h.Ended || !h.Moved.IsZero() || !h.Cleared.Equal(t0.Add(40*time.Minute)) {
		t.Fatalf("cleared: %+v", h)
	}
	add(50, CIHoldStarted, t0.Format(time.RFC3339))
	add(60, CIFixed, "")
	if h := read(); !h.Start.IsZero() || !h.Cleared.Equal(t0.Add(60*time.Minute)) {
		t.Fatalf("CI is fixed: %+v", h)
	}
}

// #840, item 5: on a busy repository the CI hold's events stay for as long
// as a hold lasts (KeepCIHoldFor), and the newest of each of their kinds
// always, however many hand-outs and pushes come after them.
func TestKeptLongerKeepsTheCIHold(t *testing.T) {
	l := &Log{}
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	l.Add(Event{At: now.Add(-9 * time.Hour), Repo: "acme/app", Kind: CIFixed, Agent: "octo"})
	l.Add(Event{At: now.Add(-8 * time.Hour), Repo: "acme/app", Kind: CIHoldStarted, Detail: "old"})
	l.Add(Event{At: now.Add(-7 * time.Hour), Repo: "acme/app", Kind: CIHoldStarted, Detail: "older than a hold"})
	l.Add(Event{At: now.Add(-5 * time.Hour), Repo: "acme/app", Kind: CIHoldStarted, Detail: "current"})
	l.Add(Event{At: now.Add(-4 * time.Hour), Repo: "acme/app", Kind: PRPushed, PR: 1, Detail: "old push"})
	for i := range KeepLongerPerRepo + 3*longerSlack {
		l.Add(Event{At: now.Add(-time.Hour + time.Duration(i)*time.Second), Repo: "acme/app", Kind: PRPushed, PR: 2, Detail: "abc"})
	}
	got := map[string]bool{}
	pushes := 0
	for _, e := range l.KeptLonger("acme/app") {
		got[e.Kind+" "+e.Detail+e.Agent] = true
		if e.Kind == PRPushed {
			pushes++
		}
	}
	if !got[CIHoldStarted+" current"] || !got[CIFixed+" octo"] {
		t.Fatalf("the CI hold dropped out: %v", got)
	}
	if got[CIHoldStarted+" old"] || got[CIHoldStarted+" older than a hold"] || got[PRPushed+" old push"] {
		t.Fatalf("kept events past their time: %v", got)
	}
	if pushes != KeepLongerPerRepo+3*longerSlack {
		t.Fatalf("%d pushes kept, want the %d younger than KeepLongerFor", pushes, KeepLongerPerRepo+3*longerSlack)
	}
	// Bounded: never more CI hold events than KeepCIHoldMost.
	for i := range 2 * KeepCIHoldMost {
		l.Add(Event{At: now.Add(time.Duration(i) * time.Second), Repo: "acme/app", Kind: CIHoldCleared})
	}
	n := 0
	for _, e := range l.KeptLonger("acme/app") {
		if ciHoldKinds[e.Kind] {
			n++
		}
	}
	if n != KeepCIHoldMost {
		t.Fatalf("%d CI hold events kept, want %d", n, KeepCIHoldMost)
	}
}

// #2234: each launcher's newest fix (launcher_resumed, launcher_tier_changed)
// stays however old and however many kept-longer events come after it, so
// a reviewer hold it lifted doesn't come back; older fixes of the same
// launcher still drop out, and the fixes kept are bounded.
func TestKeptLongerKeepsNewestLauncherFix(t *testing.T) {
	t.Parallel()
	l := &Log{}
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	l.Add(Event{At: now.Add(-10 * time.Hour), Repo: "acme/app", Kind: LauncherResumed, Launcher: "l-1", Detail: "l-1 (webhook) older"})
	l.Add(Event{At: now.Add(-9 * time.Hour), Repo: "acme/app", Kind: LauncherTierChanged, Launcher: "l-1", Detail: "l-1 (webhook): now strong"})
	l.Add(Event{At: now.Add(-8 * time.Hour), Repo: "acme/app", Kind: LauncherResumed, Detail: "l-2 (webhook) before Launcher was kept"})
	for i := range KeepLongerPerRepo + 3*longerSlack {
		l.Add(Event{At: now.Add(-time.Hour + time.Duration(i)*time.Second), Repo: "acme/app", Kind: PRPushed, PR: 2, Detail: "abc"})
	}
	got := map[string]bool{}
	for _, e := range l.KeptLonger("acme/app") {
		got[e.Detail] = true
	}
	if !got["l-1 (webhook): now strong"] || !got["l-2 (webhook) before Launcher was kept"] {
		t.Fatalf("a launcher's newest fix dropped out: %v", got)
	}
	if got["l-1 (webhook) older"] {
		t.Fatalf("kept an older fix of l-1 past its time")
	}
	// Bounded: never more old fixes than KeepLauncherFixesMost.
	for i := range 2 * KeepLauncherFixesMost {
		id := fmt.Sprintf("m-%d", i)
		l.Add(Event{At: now.Add(-6*time.Hour + time.Duration(i)*time.Second), Repo: "acme/app", Kind: LauncherResumed, Launcher: id, Detail: id + " (webhook)"})
	}
	for i := range KeepLongerMost + 3*longerSlack {
		l.Add(Event{At: now.Add(time.Duration(i) * time.Millisecond), Repo: "acme/app", Kind: PRPushed, PR: 3, Detail: "def"})
	}
	n := 0
	for _, e := range l.KeptLonger("acme/app") {
		if launcherFixKinds[e.Kind] {
			n++
		}
	}
	if n != KeepLauncherFixesMost {
		t.Fatalf("%d launcher fixes kept, want %d", n, KeepLauncherFixesMost)
	}
}

// #840, item 7: once a repository's kept-longer list is full of young
// events, adding one doesn't copy the list: it is trimmed once per
// longerSlack events, and stays bounded.
func TestKeptLongerTrimsInBatches(t *testing.T) {
	l := &Log{}
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	add := func(i int) {
		l.Add(Event{At: now.Add(time.Duration(i) * time.Millisecond), Repo: "acme/app", Kind: PRPushed, PR: i, Detail: "abc"})
	}
	i := 0
	for ; i < KeepLongerMost+longerSlack; i++ {
		add(i)
	}
	first := func() *Event {
		l.mu.Lock()
		defer l.mu.Unlock()
		return &l.longer["acme/app"][0]
	}
	before, copies := first(), 0
	for end := i + 2*longerSlack; i < end; i++ {
		add(i)
		if f := first(); f != before {
			before = f
			copies++
		}
	}
	if copies > 2 {
		t.Fatalf("the list was copied %d times in %d events, want at most 2", copies, 2*longerSlack)
	}
	l.mu.Lock()
	n := len(l.longer["acme/app"])
	l.mu.Unlock()
	if n > KeepLongerMost+longerSlack {
		t.Fatalf("%d events held, want at most %d", n, KeepLongerMost+longerSlack)
	}
	if got := len(l.KeptLonger("acme/app")); got != KeepLongerMost {
		t.Fatalf("KeptLonger returned %d, want %d", got, KeepLongerMost)
	}
}

// task_closed events stay KeepClosedFor however many other kinds come
// after them, at most KeepClosedMost, and no longer.
func TestKeptLongerKeepsClosedTasks(t *testing.T) {
	l := &Log{}
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	l.Add(Event{At: now.Add(-26 * time.Hour), Repo: "acme/app", Kind: TaskClosed, Task: "mergepace:docs-1"})
	l.Add(Event{At: now.Add(-20 * time.Hour), Repo: "acme/app", Kind: TaskClosed, Task: "mergepace:docs-2"})
	for i := range KeepLongerMost + 3*longerSlack {
		l.Add(Event{At: now.Add(-time.Hour + time.Duration(i)*time.Second), Repo: "acme/app", Kind: PRPushed, PR: 2})
	}
	got := map[string]bool{}
	for _, e := range l.KeptLonger("acme/app") {
		if e.Kind == TaskClosed {
			got[e.Task] = true
		}
	}
	if !got["mergepace:docs-2"] || got["mergepace:docs-1"] {
		t.Fatalf("closed tasks kept: %v, want only the one younger than KeepClosedFor", got)
	}
	for i := range 2 * KeepClosedMost {
		l.Add(Event{At: now.Add(time.Duration(i) * time.Second), Repo: "acme/app", Kind: TaskClosed, Task: "x"})
	}
	n := 0
	for _, e := range l.KeptLonger("acme/app") {
		if e.Kind == TaskClosed {
			n++
		}
	}
	if n != KeepClosedMost {
		t.Fatalf("%d closed tasks kept, want %d", n, KeepClosedMost)
	}
}

// main_red and main_green are kept longer: the brake's stop after a bad
// merge reads them, and a busy repository's CI events must not push them
// out.
func TestMainTurnsKeptLonger(t *testing.T) {
	var l Log
	at := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	l.Add(Event{At: at, Repo: "acme/app", Kind: MainRed, PR: 4, Detail: "bad0bad0bad0"})
	l.Add(Event{At: at.Add(time.Minute), Repo: "acme/app", Kind: MainGreen, Detail: "good00good00"})
	for i := range 3 * KeepPerRepo {
		l.Add(Event{At: at.Add(2 * time.Minute), Repo: "acme/app", Kind: CIPassed, PR: i})
	}
	got := l.KeptLonger("acme/app")
	if len(got) != 2 || got[0].Kind != MainGreen || got[1].Kind != MainRed {
		t.Fatalf("KeptLonger: %+v", got)
	}
}

// Launchers resumed or their tier changed are kept longer, so a busy
// repository's newer events don't push out what clears a reviewer hold
// (#2146, #2220).
func TestLauncherFixesKeptLonger(t *testing.T) {
	t.Parallel()
	l := &Log{}
	t0 := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	l.Add(Event{At: t0, Repo: "acme/app", Kind: LauncherResumed, Launcher: "l-1", Detail: "l-1 (webhook)"})
	l.Add(Event{At: t0.Add(time.Second), Repo: "acme/app", Kind: LauncherTierChanged, Launcher: "l-1", Detail: "l-1 (webhook): now strong"})
	for i := range KeepPerRepo + 10 {
		l.Add(Event{At: t0.Add(time.Minute + time.Duration(i)*time.Second), Repo: "acme/app", Kind: TaskAsked, Agent: "busy"})
	}
	kept := map[string]bool{}
	for _, e := range l.KeptLonger("acme/app") {
		kept[e.Kind] = true
	}
	if !kept[LauncherResumed] || !kept[LauncherTierChanged] {
		t.Fatalf("kept longer: %v, want launcher_resumed and launcher_tier_changed", kept)
	}
}

// The newest server_version_changed is kept however old and however many
// newer events come, so a restart on the same commit isn't counted as a
// deploy again; older ones go by age.
func TestTrimLongerKeepsTheNewestDeploy(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	l := &Log{}
	l.Add(Event{At: t0, Repo: "a/b", Kind: ServerVersionChanged, Detail: "v1"})
	l.Add(Event{At: t0.Add(time.Minute), Repo: "a/b", Kind: ServerVersionChanged, Detail: "v2"})
	for i := range KeepLongerPerRepo + longerSlack + 10 {
		l.Add(Event{At: t0.Add(30*24*time.Hour + time.Duration(i)*time.Second), Repo: "a/b", Kind: Review, PR: 1, Agent: "r"})
	}
	var got []string
	for _, e := range l.KeptLonger("a/b") {
		if e.Kind == ServerVersionChanged {
			got = append(got, e.Detail)
		}
	}
	if len(got) != 1 || got[0] != "v2" {
		t.Fatalf("kept deploys: %v, want only v2", got)
	}
}
