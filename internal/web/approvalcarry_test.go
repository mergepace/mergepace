package web

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/github"
)

// The full SHAs the carry-over tests use: the approved head, the new head
// (a merge of main into it) and main's head.
var (
	carryApproved = strings.Repeat("a", 40)
	carryHead     = strings.Repeat("b", 40)
	carryBase     = strings.Repeat("c", 40)
)

// carryBackend is an approvals database for tests: it keeps approvals
// and carry-over decisions in memory, and counts the decisions saved.
type carryBackend struct {
	mu     sync.Mutex
	list   []approvals.Approval
	saved  map[string]approvals.Carry
	saves  int
	newErr error // NewestApproved fails with it
}

func (b *carryBackend) Add(_ context.Context, a approvals.Approval) (approvals.Approval, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.list = append(b.list, a)
	return approvals.Approval{}, false, nil
}

func (b *carryBackend) For(_ context.Context, repo string, pr int, sha string) ([]approvals.Approval, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []approvals.Approval
	for _, a := range b.list {
		if strings.EqualFold(a.Repo, repo) && a.PR == pr && a.SHA == sha {
			out = append(out, a)
		}
	}
	return out, nil
}

func (b *carryBackend) NewestApproved(_ context.Context, repo string, pr int, base, head string) (string, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.newErr != nil {
		return "", false, b.newErr
	}
	var mine []approvals.Approval
	for _, a := range b.list {
		if strings.EqualFold(a.Repo, repo) && a.PR == pr {
			mine = append(mine, a)
		}
	}
	sha, ok := approvals.NewestOf(mine, base, head, time.Now())
	return sha, ok, nil
}

func (b *carryBackend) ApprovalCarry(_ context.Context, repo string, pr int, approved, head string) (approvals.Carry, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, ok := b.saved[strings.ToLower(repo)+approved+head]
	return c, ok, nil
}

func (b *carryBackend) SaveApprovalCarry(_ context.Context, repo string, pr int, approved, head string, c approvals.Carry) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.saved == nil {
		b.saved = map[string]approvals.Carry{}
	}
	b.saved[strings.ToLower(repo)+approved+head] = c
	b.saves++
	return nil
}

// movingHost is a code host that reads a head's move as a merge of main
// into the approved head, counting its reads; clean false makes the pull
// request's own changes differ (a resolved conflict).
type movingHost struct {
	*codehosttest.Fake
	mu    sync.Mutex
	reads int
	clean bool
	// lookups counts the repository lookups; fail, when set, refuses
	// every read of a move with it.
	lookups int
	fail    error
}

func (h *movingHost) Repo(ctx context.Context, path string) (codehost.Repo, error) {
	h.mu.Lock()
	h.lookups++
	h.mu.Unlock()
	return h.Fake.Repo(ctx, path)
}

func (h *movingHost) ReadHeadMove(_ context.Context, repoID, approved, head, base string) (codehost.HeadMove, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reads++
	if h.fail != nil {
		return codehost.HeadMove{}, h.fail
	}
	if repoID != "1" {
		return codehost.HeadMove{}, codehost.ErrNotFound
	}
	patch := "p1"
	if !h.clean {
		patch = "p2"
	}
	return codehost.HeadMove{
		Approved: approved, Head: head, Base: base,
		Links:         []codehost.CommitLink{{SHA: head, Parents: []string{approved, carryBase}}},
		LinksComplete: true,
		OnBase:        map[string]bool{carryBase: true},
		ApprovedDiff:  codehost.OwnDiff{MergeBase: "m1", Files: map[string]string{"web/app.ts": "p1"}, Complete: true},
		HeadDiff:      codehost.OwnDiff{MergeBase: carryBase, Files: map[string]string{"web/app.ts": patch}, Complete: true},
	}, nil
}

func (h *movingHost) readsMade() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reads
}

// fullSHAs serves next with pull request #42's head as carryHead and its
// base as carryBase, though the fake GitHub names them abc123 and base123.
func fullSHAs(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = strings.NewReplacer(carryHead, "abc123", carryBase, "base123").Replace(r.URL.Path)
		rec := httptest.NewRecorder()
		next(rec, r)
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.Header().Del("Content-Length")
		w.WriteHeader(rec.Code)
		body := bytes.ReplaceAll(rec.Body.Bytes(), []byte(`"abc123"`), []byte(`"`+carryHead+`"`))
		w.Write(bytes.ReplaceAll(body, []byte(`"base123"`), []byte(`"`+carryBase+`"`)))
	}
}

// carrySite is mergeSite with pull request #42 on full SHAs, approvals in
// a database (be) that rev/r1 approved its earlier head on, and a code
// host that reads how the head moved. on turns carry-over on.
func carrySite(t *testing.T, on bool) (*Server, *carryBackend, *movingHost) {
	t.Helper()
	app, be, host, _ := carrySiteWith(t, on)
	return app, be, host
}

// carrySiteWith is carrySite with the fake GitHub's pull request host, for
// tests that change its reviews or comments.
func carrySiteWith(t *testing.T, on bool) (*Server, *carryBackend, *movingHost, *prHost) {
	t.Helper()
	_, app, h := mergeSite(t)
	gh := httptest.NewTLSServer(fullSHAs(h.serve))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	if on {
		app.Settings.Base.Merge.ApprovalCarriesOver = &on
		app.Config.Merge.ApprovalCarriesOver = &on
	}
	be := &carryBackend{}
	app.Approvals = &approvals.Store{}
	if err := app.Approvals.UseBackend(context.Background(), be); err != nil {
		t.Fatal(err)
	}
	app.Approvals.Add(approvals.Approval{Repo: "acme/app", PR: 42, SHA: carryApproved, Agent: "rev/r1", At: time.Now().Add(-time.Hour), Base: "main", MakerID: 7})
	host := &movingHost{Fake: codehosttest.NewFake(), clean: true}
	host.AddRepo("1", "acme/app")
	app.RevertHost = host
	return app, be, host, h
}

// #5062: with the switch on, rev/r1's approval of the earlier head counts
// for the new head that only merges main in: the decision allows the
// merge of exactly the new head once CI passed there, and says why in one
// line. The head pair is read once and saved; the next decision reads
// nothing.
func TestApprovalCarriesOverAfterMergingMain(t *testing.T) {
	t.Parallel()
	app, be, host := carrySite(t, true)
	ctx := context.Background()
	f, err := app.prFacts(ctx, "acme/app", 42)
	if err != nil || len(f.Reviewers) != 1 || !strings.Contains(f.Reviewers[0], "rev/r1") {
		t.Fatalf("Reviewers = %v (%v), want r1's approval carried over", f.Reviewers, err)
	}
	if host.readsMade() != 1 || be.saves != 1 {
		t.Fatalf("reads %d, saves %d; want the pair read once and saved", host.readsMade(), be.saves)
	}
	ans, err := app.decideMerge(ctx, "acme/app", 42)
	if err != nil {
		t.Fatal(err)
	}
	line := "Approved on aaaaaaa; since then only `main` was merged in."
	if !ans.Allowed || ans.Head != carryHead || !strings.Contains(ans.Why, line) || !strings.Contains(ans.MergeWith, carryHead) {
		t.Fatalf("decision %+v, want allowed for %s, saying %q", ans, carryHead, line)
	}
	if host.readsMade() != 1 {
		t.Errorf("decided again: %d reads, want the saved decision", host.readsMade())
	}
	// The reads after the decision see the same approvals: a hand-out to
	// rev/r1's key counts it as approved, so no reviewer is started for
	// it again.
	list, from, err := app.headApprovals(ctx, "acme/app", 42, carryHead, ans.carryFrom())
	if err != nil || from != carryApproved || len(list) != 1 {
		t.Errorf("headApprovals = %v from %q (%v), want r1's from the approved head", list, from, err)
	}
}

// #5062: with the switch off, or when the head's own changes differ, or
// the approved heads can't be read, nothing carries over: the decision
// needs a reviewer, as before.
func TestApprovalDoesNotCarryOver(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		on   bool
		edit func(*carryBackend, *movingHost)
	}{
		{"switch off", false, nil},
		{"own changes differ", true, func(_ *carryBackend, h *movingHost) { h.clean = false }},
		{"approved heads unread", true, func(b *carryBackend, _ *movingHost) { b.newErr = context.DeadlineExceeded }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			app, be, host := carrySite(t, c.on)
			if c.edit != nil {
				c.edit(be, host)
			}
			ctx := context.Background()
			f, err := app.prFacts(ctx, "acme/app", 42)
			if err != nil || len(f.Reviewers) != 0 {
				t.Fatalf("Reviewers = %v (%v), want none", f.Reviewers, err)
			}
			ans, err := app.decideMerge(ctx, "acme/app", 42)
			if err != nil || ans.Allowed || strings.Contains(ans.Why, "was merged in") {
				t.Fatalf("decision %+v (%v), want not allowed, no carry line", ans, err)
			}
			if !c.on && host.readsMade() != 0 {
				t.Errorf("switch off: %d reads, want none", host.readsMade())
			}
		})
	}
}

// #5062 (folded from #5110): a saved "carries" read when main's head was
// another commit (a forced push whose webhook was missed) counts as
// unknown: the pair is read again against main's head now, and that read
// decides.
func TestApprovalCarryStaleAfterForcedPush(t *testing.T) {
	t.Parallel()
	app, be, host := carrySite(t, true)
	host.clean = false
	be.SaveApprovalCarry(context.Background(), "acme/app", 42, carryApproved, carryHead,
		approvals.Carry{Carries: true, Reason: approvals.CarryClean, Base: "main", BaseHead: strings.Repeat("d", 40), Saved: time.Now()})
	f, err := app.prFacts(context.Background(), "acme/app", 42)
	if err != nil || len(f.Reviewers) != 0 {
		t.Fatalf("Reviewers = %v (%v), want none: the stale decision doesn't count", f.Reviewers, err)
	}
	if host.readsMade() != 1 {
		t.Errorf("%d reads, want the pair read again", host.readsMade())
	}
}

// An approval on the head itself is read as before, without looking past
// it; one on another pull request's head never stands in.
func TestHeadApprovalsOwnFirst(t *testing.T) {
	t.Parallel()
	app, _, host := carrySite(t, true)
	ctx := context.Background()
	app.Approvals.Add(approvals.Approval{Repo: "acme/app", PR: 42, SHA: carryHead, Agent: "rev/r2", At: time.Now(), Base: "main", MakerID: 8})
	app.Approvals.Add(approvals.Approval{Repo: "acme/app", PR: 43, SHA: carryApproved, Agent: "rev/r3", At: time.Now(), Base: "main", MakerID: 9})
	c := carryFrom{on: true, base: "main", baseSHA: carryBase}
	list, from, err := app.headApprovals(ctx, "acme/app", 42, carryHead, c)
	if err != nil || from != "" || len(list) != 1 || list[0].Agent != "rev/r2" {
		t.Fatalf("headApprovals = %v from %q (%v), want r2's own", list, from, err)
	}
	if list, from, _ := app.headApprovals(ctx, "acme/app", 44, carryHead, c); len(list) != 0 || from != "" {
		t.Errorf("another pull request: %v from %q, want none", list, from)
	}
	// A base head that isn't known carries nothing, with no read.
	if list, _, _ := app.headApprovals(ctx, "acme/app", 42, carryApproved+"x", carryFrom{on: true, base: "main"}); len(list) != 0 {
		t.Errorf("unknown base head: %v, want none", list)
	}
	if host.readsMade() != 0 {
		t.Errorf("%d reads, want none", host.readsMade())
	}
}

// #5291: a head pair the code host refuses is read once per wait, not on
// every read of the head's approvals: within the wait no read is made
// (nor the repository lookup) and the approval doesn't carry; after it,
// the pair is read again, and a read that works is saved as before. A new
// base head is another pair, read at once.
func TestApprovalCarryWaitsAfterRefusedRead(t *testing.T) {
	t.Parallel()
	app, be, host := carrySite(t, true)
	clock := &testClock{at: time.Now()}
	app.Now = clock.Now
	host.fail = codehost.ErrNotFound
	ctx := context.Background()
	c := carryFrom{on: true, base: "main", baseSHA: carryBase}
	for range 10 {
		if list, from, err := app.headApprovals(ctx, "acme/app", 42, carryHead, c); err != nil || from != "" || len(list) != 0 {
			t.Fatalf("headApprovals = %v from %q (%v), want none: the read failed", list, from, err)
		}
	}
	if host.readsMade() != 1 || host.lookups != 1 || be.saves != 0 {
		t.Fatalf("%d reads, %d lookups, %d saves; want one read and nothing saved", host.readsMade(), host.lookups, be.saves)
	}
	// A new base head is read at once.
	moved := c
	moved.baseSHA = strings.Repeat("d", 40)
	app.headApprovals(ctx, "acme/app", 42, carryHead, moved)
	if host.readsMade() != 2 {
		t.Fatalf("new base head: %d reads, want it read at once", host.readsMade())
	}
	// After the wait, the pair is read again; this time the host answers.
	host.mu.Lock()
	host.fail = nil
	host.mu.Unlock()
	clock.Add(approvals.CarryRetryFirst)
	list, from, err := app.headApprovals(ctx, "acme/app", 42, carryHead, c)
	if err != nil || from != carryApproved || len(list) != 1 || host.readsMade() != 3 || be.saves != 1 {
		t.Fatalf("after the wait: %v from %q (%v), %d reads, %d saves; want r1's carried, read and saved", list, from, err, host.readsMade(), be.saves)
	}
	app.headApprovals(ctx, "acme/app", 42, carryHead, c)
	if host.readsMade() != 3 {
		t.Errorf("%d reads, want the saved decision used", host.readsMade())
	}
}
