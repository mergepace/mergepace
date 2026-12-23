package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/events"
)

// sharedApprovals is an approvals.Backend every server copy in a test
// shares, as they share the database (#919).
type sharedApprovals struct {
	mu                sync.Mutex
	rows              []approvals.Approval
	failAdd, failRead bool
	adds, reads       int
}

var errDown = errors.New("database down")

func (b *sharedApprovals) Add(_ context.Context, a approvals.Approval) (approvals.Approval, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.adds++
	if b.failAdd {
		return approvals.Approval{}, false, errDown
	}
	var mine []approvals.Approval
	for _, r := range b.rows {
		if strings.EqualFold(r.Repo, a.Repo) && r.PR == a.PR {
			mine = append(mine, r)
		}
	}
	act, _, earlier, clash := approvals.Decide(mine, a)
	if act != approvals.Skip {
		b.rows = append(b.rows, a)
	}
	return earlier, clash, nil
}

func (b *sharedApprovals) For(_ context.Context, repo string, pr int, sha string) ([]approvals.Approval, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reads++
	if b.failRead {
		return nil, errDown
	}
	var out []approvals.Approval
	for _, r := range b.rows {
		if strings.EqualFold(r.Repo, repo) && r.PR == pr && r.SHA == sha {
			out = append(out, r)
		}
	}
	return out, nil
}

func (b *sharedApprovals) set(f func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f()
}

// approvalCopies is two server copies on one shared approvals database, each
// with its own GitHub fake showing the same pull request #42.
func approvalCopies(t *testing.T) (srvA, srvB string, appA, appB *Server, be *sharedApprovals) {
	t.Helper()
	be = &sharedApprovals{}
	a, sa, _ := mergeSite(t)
	b, sb, _ := mergeSite(t)
	for _, app := range []*Server{sa, sb} {
		app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
		if err := app.Approvals.UseBackend(context.Background(), be); err != nil {
			t.Fatal(err)
		}
	}
	return a.URL, b.URL, sa, sb, be
}

func approveOn(t *testing.T, srv string) (int, map[string]any) {
	t.Helper()
	return post(t, srv+"/api/v1/approve", "tok", `{"repo":"acme/app","pr":42,"agent":"reviewer","head":"abc123"}`)
}

// #919 Done when: approve on copy A, can_merge on copy B counts it at
// once, although B answered "not yet" a moment before (an answer B reuses
// for a while): B sees the approval came in after that answer and decides
// again.
func TestApproveOnOneCopyCanMergeOnAnother(t *testing.T) {
	t.Parallel()

	srvA, srvB, _, _, be := approvalCopies(t)
	if _, out := canMerge(t, srvB, 42); out["allowed"] != false {
		t.Fatalf("copy B before the approval: %v", out)
	}
	// Reused on B as long as nothing came in.
	be.set(func() { be.reads = 0 })
	if _, out := canMerge(t, srvB, 42); out["allowed"] != false {
		t.Fatalf("copy B, asked again: %v", out)
	}
	be.set(func() {
		if be.reads != 1 {
			t.Errorf("%d reads of the approvals asking again, want 1 (the check for new ones; the answer reused)", be.reads)
		}
	})
	if code, out := approveOn(t, srvA); code != http.StatusOK || out["status"] != "approved" {
		t.Fatalf("approving on copy A: %d %v", code, out)
	}
	_, out := canMerge(t, srvB, 42)
	if out["allowed"] != true || !strings.Contains(out["why"].(string), "reviewer") {
		t.Fatalf("copy B after the approval on A: %v", out)
	}
	// The same approval again, on B: the same one, kept once.
	if code, _ := approveOn(t, srvB); code != http.StatusOK {
		t.Fatalf("the same approval again on B: %d", code)
	}
	be.set(func() {
		if len(be.rows) != 1 {
			t.Errorf("%d approvals saved, want 1", len(be.rows))
		}
	})
}

// #919, #1284: the reads before an approval is written (here
// review.other_person's claim history) can take seconds. A "not yet"
// another copy decided during them doesn't hide the approval once it is
// written: that copy sees an approval it didn't decide with (compared by
// which approvals it saw, not by time) and decides again.
func TestApprovalDuringSlowApproveCall(t *testing.T) {
	t.Parallel()

	srvA, srvB, appA, appB, _ := approvalCopies(t)
	var mu sync.Mutex
	now := time.Now().UTC()
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	appA.Now, appB.Now = clock, clock
	// review.other_person on A: approving reads the claim history, and
	// counts only a key a signed-in person made (lead's, on both copies).
	appA.Settings.Base.Merge.Review.OtherPerson = true
	signer, _ := agenttoken.NewSigner(testKey)
	lead, c, err := signer.MakeBy("acme/app", "lead", 9, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, app := range []*Server{appA, appB} {
		app.Tokens = signer
		app.KeyClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
		if err := app.Issued.Add(c, now); err != nil {
			t.Fatal(err)
		}
	}
	appA.TaskClaims = func(context.Context, string, []string) ([]events.Event, error) {
		// A slow claim-history read on A; meanwhile B decides afresh.
		advance(3 * time.Second)
		if _, out := canMerge(t, srvB, 42); out["allowed"] != false {
			t.Errorf("copy B before the approval is written: %v", out)
		}
		advance(time.Second)
		return nil, nil
	}
	code, out := post(t, srvA+"/api/v1/approve", lead, `{"repo":"acme/app","pr":42,"agent":"reviewer","head":"abc123"}`)
	if code != http.StatusOK || out["status"] != "approved" {
		t.Fatalf("approving on copy A: %d %v", code, out)
	}
	advance(time.Second)
	if _, out := canMerge(t, srvB, 42); out["allowed"] != true {
		t.Fatalf("copy B after the approval on A was written: %v", out)
	}
}

// #919: an approval that can't be written to the database isn't answered
// "approved" (503, try again), and counts nowhere.
func TestApprovalNotSavedIsNotApproved(t *testing.T) {
	t.Parallel()

	srvA, srvB, appA, _, be := approvalCopies(t)
	be.set(func() { be.failAdd = true })
	code, out := approveOn(t, srvA)
	if code != http.StatusServiceUnavailable || !strings.Contains(out["error"].(string), "Approve again in a minute") {
		t.Fatalf("approval the database refused: %d %v", code, out)
	}
	be.set(func() { be.failAdd = false })
	appA.forgetPR("acme/app", 42)
	for name, srv := range map[string]string{"A": srvA, "B": srvB} {
		if _, out := canMerge(t, srv, 42); out["allowed"] != false {
			t.Fatalf("copy %s counts an approval that wasn't saved: %v", name, out)
		}
	}
}

// #919: when the approvals can't be read, none counts (fail closed), on
// the copy that made it too, and a cached "not yet" is decided again
// rather than trusted.
func TestApprovalsUnreadableCountNone(t *testing.T) {
	t.Parallel()

	srvA, srvB, appA, appB, be := approvalCopies(t)
	if code, _ := approveOn(t, srvA); code != http.StatusOK {
		t.Fatalf("approving: %d", code)
	}
	be.set(func() { be.failRead = true })
	appA.forgetPR("acme/app", 42)
	appB.forgetPR("acme/app", 42)
	for name, srv := range map[string]string{"A": srvA, "B": srvB} {
		if _, out := canMerge(t, srv, 42); out["allowed"] != false {
			t.Fatalf("copy %s with approvals unreadable: %v", name, out)
		}
	}
	if !appB.approvedSince("acme/app", 42, &mergeEntry{ans: mergeAnswer{Head: "abc123"}, seen: map[string]bool{}}) {
		t.Fatal("approvals unreadable: a cached decision would be reused")
	}
	be.set(func() { be.failRead = false })
	if _, out := canMerge(t, srvB, 42); out["allowed"] != true {
		t.Fatalf("copy B once the approvals can be read: %v", out)
	}
}

// downEvents is an events.Backend that can't be read.
type downEvents struct{}

func (downEvents) Recent(context.Context, string, int, time.Time) ([]events.Event, error) {
	return nil, errDown
}

func (downEvents) KeptLonger(context.Context, string, time.Time) ([]events.Event, error) {
	return nil, errDown
}

// #919: while what the other copies recorded (their merges, their
// hand-outs) can't be read, can_merge fails closed: the rules allow the
// merge, but it waits.
func TestEventsUnreadableHoldMerge(t *testing.T) {
	t.Parallel()

	srvA, srvB, _, appB, _ := approvalCopies(t)
	if code, out := approveOn(t, srvA); code != http.StatusOK || out["status"] != "approved" {
		t.Fatalf("approving on copy A: %d %v", code, out)
	}
	appB.Events.UseBackend(downEvents{})
	// Nobody claimed #42's task through Mergepace, so Mergepace won't
	// merge it once this ends: the answer says who does (#1622).
	_, out := canMerge(t, srvB, 42)
	if out["allowed"] != false || !strings.Contains(out["why"].(string), "couldn't check just now what its other copies merged") ||
		!strings.HasSuffix(out["why"].(string), holdEndsOthers) {
		t.Fatalf("copy B with events unreadable: %v", out)
	}
}

// emptyEvents is an events.Backend that reads, with nothing in it.
type emptyEvents struct{}

func (emptyEvents) Recent(context.Context, string, int, time.Time) ([]events.Event, error) {
	return nil, nil
}

func (emptyEvents) KeptLonger(context.Context, string, time.Time) ([]events.Event, error) {
	return nil, nil
}

// #919: Mergepace's own merges fail closed too while what the other copies
// recorded can't be read: another copy's merges may already have reached
// the merges-per-hour cap. Once it can be read, the next check merges.
func TestEventsUnreadableNoOwnMerge(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	app.Events.UseBackend(downEvents{})
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged with the other copies' events unreadable: %v", got)
	}
	app.Events.UseBackend(emptyEvents{})
	app.forgetPR("acme/app", 42)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 1 || got[0] != "PUT squash abc123" {
		t.Fatalf("merges once the events can be read: %v", got)
	}
}

// #919: the hold while other copies' events can't be read only stops the
// merge. The rules' decision stays as it is: the kept decision still allows
// the approved head (no reviewer is wanted for it), and the posted merge
// rules check stays green, so people's own merges aren't blocked.
func TestEventsUnreadableKeepsDecision(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	app.Events.UseBackend(downEvents{})
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged with the other copies' events unreadable: %v", got)
	}
	q := app.queue()
	q.mu.Lock()
	k, ok := q.answers.get("acme/app", 42)
	q.mu.Unlock()
	if !ok || !k.ans.Allowed || !k.ans.sharedHeld || app.reviewWaits(k.ans) || waitsForReviewer(k.ans) {
		t.Fatalf("kept decision: ok=%v allowed=%v held=%v reviewWaits=%v", ok, k.ans.Allowed, k.ans.sharedHeld, app.reviewWaits(k.ans))
	}
	h.mu.Lock()
	posted := append([]string(nil), h.posted...)
	h.mu.Unlock()
	if len(posted) != 1 || !strings.Contains(posted[0], " completed success Ready to merge") {
		t.Fatalf("posted check: %v", posted)
	}
}

// #1284: whether an approval came in on another copy since a decision
// doesn't compare the copies' clocks: an approving copy whose clock is an
// hour behind still makes the other copy decide again.
func TestApprovalOnCopyWithSlowClock(t *testing.T) {
	t.Parallel()

	srvA, srvB, appA, _, _ := approvalCopies(t)
	appA.Now = func() time.Time { return time.Now().Add(-time.Hour) }
	if _, out := canMerge(t, srvB, 42); out["allowed"] != false {
		t.Fatalf("copy B before the approval: %v", out)
	}
	if code, out := approveOn(t, srvA); code != http.StatusOK || out["status"] != "approved" {
		t.Fatalf("approving on copy A: %d %v", code, out)
	}
	if _, out := canMerge(t, srvB, 42); out["allowed"] != true {
		t.Fatalf("copy B after the approval on A, whose clock is behind: %v", out)
	}
}

// #1284: the callers waiting on one kept decision ask the database once
// whether an approval came in, and after one did, only the first decides
// again: the others wait on its decision.
func TestApprovalRedecidedOnce(t *testing.T) {
	t.Parallel()

	be := &sharedApprovals{}
	_, appB, h := mergeSite(t)
	srvA, appA, _ := mergeSite(t)
	for _, app := range []*Server{appA, appB} {
		app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
		if err := app.Approvals.UseBackend(context.Background(), be); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Now()
	appB.Now = func() time.Time { return at }
	if ans, err := appB.decideMerge(context.Background(), "acme/app", 42); err != nil || ans.Allowed {
		t.Fatalf("copy B before the approval: %+v %v", ans, err)
	}
	be.set(func() { be.reads = 0 })
	for range 3 {
		if ans, _ := appB.decideMerge(context.Background(), "acme/app", 42); ans.Allowed {
			t.Fatal("allowed before the approval")
		}
	}
	be.set(func() {
		if be.reads != 3 {
			t.Errorf("%d reads of the approvals for 3 callers one after the other, want 3 (the check; the answer reused)", be.reads)
		}
	})
	if code, out := approveOn(t, srvA.URL); code != http.StatusOK {
		t.Fatalf("approving on copy A: %d %v", code, out)
	}
	gate := make(chan struct{})
	var decisions int
	h.mu.Lock()
	h.gate = gate
	h.onRead = func() { decisions++ }
	h.mu.Unlock()
	var wg sync.WaitGroup
	allowed := make(chan bool, 8)
	for range 8 {
		wg.Go(func() {
			ans, err := appB.decideMerge(context.Background(), "acme/app", 42)
			allowed <- err == nil && ans.Allowed
		})
	}
	waitUntil(t, "a decision to wait at the gate", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.gated >= 1 })
	// A caller that comes after the gate opens joins the decision or reads
	// its saved answer: the checks below hold either way.
	close(gate)
	wg.Wait()
	close(allowed)
	for ok := range allowed {
		if !ok {
			t.Error("a caller wasn't allowed after the approval")
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if decisions != 1 {
		t.Fatalf("%d decisions after the approval, want 1", decisions)
	}
}

// #1284: a "yes" decided while the other copies' events could be read
// still doesn't merge when they can't be read by the time the check is
// posted: they are read again right before merging.
func TestEventsUnreadableAfterDecisionNoOwnMerge(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	app.Events.UseBackend(emptyEvents{})
	ans, err := app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil || !ans.Allowed || ans.sharedHeld {
		t.Fatalf("decision: %+v %v", ans, err)
	}
	app.Events.UseBackend(downEvents{})
	app.mergeIfShared(context.Background(), ans)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged with the other copies' events unreadable: %v", got)
	}
	app.Events.UseBackend(emptyEvents{})
	app.mergeIfShared(context.Background(), ans)
	if got := merges(h); len(got) != 1 || got[0] != "PUT squash abc123" {
		t.Fatalf("merges once the events can be read: %v", got)
	}
}

// #1284 line 10: settings changed on another server copy drop what this
// copy worked out from the old ones: the cached merge decisions and the
// router's snapshot. Another repository's are kept.
func TestSettingsChangedElsewhereDropsCaches(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	ctx := context.Background()
	if _, err := app.decideMerge(ctx, "acme/app", 42); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Router.Next(ctx, "acme/app", "builder"); err != nil {
		t.Fatal(err)
	}
	other := &mergeEntry{at: app.Now(), done: make(chan struct{})}
	close(other.done)
	app.mu.Lock()
	_, decided := app.merges["acme/app#42"]
	app.merges["acme/other#7"] = other
	app.mu.Unlock()
	if !decided {
		t.Fatal("no decision cached for #42")
	}
	if _, _, ok := app.Router.CachedReadyTasks("acme/app"); !ok {
		t.Fatal("the router cached no tasks for acme/app")
	}

	app.SettingsChangedElsewhere("ACME/App")
	app.mu.Lock()
	_, still := app.merges["acme/app#42"]
	kept := app.merges["acme/other#7"] == other
	app.mu.Unlock()
	if still {
		t.Error("the cached decision for #42 was kept")
	}
	if !kept {
		t.Error("another repository's decision was dropped")
	}
	if _, _, ok := app.Router.CachedReadyTasks("acme/app"); ok {
		t.Error("the router's snapshot of acme/app was kept")
	}
}

// msgCounter is a log handler that counts the lines starting with prefix.
type msgCounter struct {
	prefix string
	mu     sync.Mutex
	n      int
}

func (c *msgCounter) Enabled(context.Context, slog.Level) bool { return true }
func (c *msgCounter) WithAttrs([]slog.Attr) slog.Handler       { return c }
func (c *msgCounter) WithGroup(string) slog.Handler            { return c }
func (c *msgCounter) Handle(_ context.Context, r slog.Record) error {
	if strings.HasPrefix(r.Message, c.prefix) {
		c.mu.Lock()
		c.n++
		c.mu.Unlock()
	}
	return nil
}

func (c *msgCounter) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// #1287: while the approvals can't be read, "couldn't read approvals made
// through Mergepace" is logged at most once a minute per repository, and
// none is handed every time.
func TestApprovalsUnreadableWarningOncePerMinute(t *testing.T) {
	_, _, appA, _, be := approvalCopies(t)
	logs := &msgCounter{prefix: "couldn't read approvals made through Mergepace"}
	appA.Log = slog.New(logs)
	var mu sync.Mutex
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	appA.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	be.set(func() { be.failRead = true })
	read := func() {
		t.Helper()
		appA.mergepaceApprovalsOn(context.Background(), "acme/app", 42, "abc123", nil, nil, nil, func(approvals.Approval) bool {
			t.Fatal("an approval was handed while they can't be read")
			return true
		})
	}
	for range 5 {
		read()
	}
	advance(59 * time.Second)
	read()
	if n := logs.count(); n != 1 {
		t.Fatalf("logged %d times in the same minute, want 1", n)
	}
	advance(time.Second)
	read()
	if n := logs.count(); n != 2 {
		t.Fatalf("logged %d times after a minute, want 2", n)
	}
}
