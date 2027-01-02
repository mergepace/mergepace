package approvals

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
)

func sha(c byte) string { return strings.Repeat(string(c), 40) }

var (
	shaA  = sha('a') // the approved head
	shaH  = sha('c') // the new head
	shaM  = sha('d') // a merge between them
	mainB = sha('1') // A's merge base
	mainC = sha('2') // main merged in
	mainD = sha('3') // main merged in later
)

// cleanMove is a new head that merges main into the approved one and
// changes nothing else.
func cleanMove() codehost.HeadMove {
	return codehost.HeadMove{
		Approved: shaA, Head: shaH, Base: "main",
		Links:         []codehost.CommitLink{{SHA: shaH, Parents: []string{shaA, mainC}}},
		LinksComplete: true,
		OnBase:        map[string]bool{mainC: true},
		ApprovedDiff:  codehost.OwnDiff{MergeBase: mainB, Files: map[string]string{"a.go": "p1", "b.go": "p2"}, Complete: true},
		HeadDiff:      codehost.OwnDiff{MergeBase: mainC, Files: map[string]string{"a.go": "p1", "b.go": "p2"}, Complete: true},
	}
}

func TestCarries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		edit  func(m *codehost.HeadMove)
		base  string
		carry bool
		why   CarryReason
	}{
		{name: "a clean merge of main carries", carry: true, why: CarryClean},
		{name: "a chain of clean merges carries", carry: true, why: CarryClean, edit: func(m *codehost.HeadMove) {
			m.Links = []codehost.CommitLink{{SHA: shaH, Parents: []string{shaM, mainD}}, {SHA: shaM, Parents: []string{shaA, mainC}}}
			m.OnBase = map[string]bool{mainC: true, mainD: true}
		}},
		{name: "a resolved conflict", why: CarryPatchesDiffer, edit: func(m *codehost.HeadMove) {
			m.HeadDiff.Files = map[string]string{"a.go": "p1", "b.go": "resolved"}
		}},
		{name: "a new file", why: CarryFilesDiffer, edit: func(m *codehost.HeadMove) {
			m.HeadDiff.Files = map[string]string{"a.go": "p1", "b.go": "p2", "c.go": "p3"}
		}},
		{name: "a file swapped for another", why: CarryFilesDiffer, edit: func(m *codehost.HeadMove) {
			m.HeadDiff.Files = map[string]string{"a.go": "p1", "c.go": "p2"}
		}},
		{name: "a cut-short compare", why: CarryDiffCut, edit: func(m *codehost.HeadMove) { m.HeadDiff.Complete = false }},
		{name: "a cut-short compare of the approved head", why: CarryDiffCut, edit: func(m *codehost.HeadMove) { m.ApprovedDiff.Complete = false }},
		{name: "an unread diff", why: CarryDiffCut, edit: func(m *codehost.HeadMove) { m.HeadDiff = codehost.OwnDiff{} }},
		{name: "a patch the host didn't give", why: CarryDiffCut, edit: func(m *codehost.HeadMove) {
			m.ApprovedDiff.Files = map[string]string{"a.go": "", "b.go": "p2"}
			m.HeadDiff.Files = map[string]string{"a.go": "", "b.go": "p2"}
		}},
		{name: "an unread merge base", why: CarryNoMergeBase, edit: func(m *codehost.HeadMove) { m.HeadDiff.MergeBase = "" }},
		{name: "an unread parent", why: CarryParentUnread, edit: func(m *codehost.HeadMove) { m.OnBase = nil }},
		{name: "a parent not on the base branch", why: CarryNotOnBase, edit: func(m *codehost.HeadMove) { m.OnBase[mainC] = false }},
		{name: "an octopus merge with one parent off the base", why: CarryNotOnBase, edit: func(m *codehost.HeadMove) {
			m.Links[0].Parents = []string{shaA, mainC, mainD}
			m.OnBase[mainD] = false
		}},
		{name: "a base other than the pull request's", base: "release", why: CarryOtherBase},
		{name: "facts read with no base", why: CarryOtherBase, edit: func(m *codehost.HeadMove) { m.Base = "" }},
		{name: "a non-merge commit", why: CarryNotMerge, edit: func(m *codehost.HeadMove) {
			m.Links = []codehost.CommitLink{{SHA: shaH, Parents: []string{shaA}}}
		}},
		// #5101: a commit of its own under the merges is a new commit, not
		// a rewritten branch.
		{name: "a new commit on the approved one, then a merge", why: CarryNewCommit, edit: func(m *codehost.HeadMove) {
			m.Links = []codehost.CommitLink{{SHA: shaH, Parents: []string{shaM, mainC}}, {SHA: shaM, Parents: []string{shaA}}}
			m.LinksComplete = false
		}},
		{name: "new commits, then a merge", why: CarryNewCommit, edit: func(m *codehost.HeadMove) {
			m.Links = []codehost.CommitLink{{SHA: shaH, Parents: []string{shaM, mainC}}, {SHA: shaM, Parents: []string{mainB}}}
			m.LinksComplete = false
		}},
		{name: "a rewritten branch", why: CarryRewritten, edit: func(m *codehost.HeadMove) {
			m.Links = []codehost.CommitLink{{SHA: shaH, Parents: []string{shaM, mainC}}}
			m.LinksComplete = false
		}},
		{name: "a merge on top of another commit", why: CarryRewritten, edit: func(m *codehost.HeadMove) {
			m.Links[0].Parents = []string{shaM, mainC}
		}},
		{name: "a walk cut short", why: CarryTooLong, edit: func(m *codehost.HeadMove) {
			m.Links = nil
			for i := range codehost.MaxMoveLinks {
				m.Links = append(m.Links, codehost.CommitLink{SHA: strings.Repeat(string(rune('a'+i%6)), 39) + "f", Parents: []string{"x", mainC}})
			}
			m.Links[0].SHA = shaH
			for i := 0; i+1 < len(m.Links); i++ {
				m.Links[i].Parents[0] = m.Links[i+1].SHA
			}
			m.LinksComplete = false
		}},
		{name: "links that don't follow first parents", why: CarryUnread, edit: func(m *codehost.HeadMove) {
			m.Links = []codehost.CommitLink{{SHA: shaH, Parents: []string{mainD, mainC}}, {SHA: shaM, Parents: []string{shaA, mainC}}}
		}},
		{name: "nothing read", why: CarryUnread, edit: func(m *codehost.HeadMove) { m.Links = nil; m.LinksComplete = false }},
		{name: "facts read for another head", why: CarryUnread, edit: func(m *codehost.HeadMove) { m.Head = shaM }},
		{name: "complete claimed but the last link isn't on the approved head", why: CarryRewritten, edit: func(m *codehost.HeadMove) {
			m.Links[0].Parents = []string{mainB, mainC}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := cleanMove()
			if tc.edit != nil {
				tc.edit(&m)
			}
			base := tc.base
			if base == "" {
				base = "main"
			}
			carry, why := Carries(m, shaA, shaH, base)
			if carry != tc.carry || why != tc.why {
				t.Fatalf("Carries = %v, %q; want %v, %q", carry, why, tc.carry, tc.why)
			}
		})
	}
}

func TestCarriesNeedsFullSHAsAndAnotherHead(t *testing.T) {
	t.Parallel()
	m := cleanMove()
	if c, why := Carries(m, shaA, shaA, "main"); c || why != CarrySameHead {
		t.Errorf("same head: %v, %q", c, why)
	}
	m.Head, m.Links[0].SHA = "main", "main"
	if c, why := Carries(m, shaA, "main", "main"); c || why != CarryNotFullSHA {
		t.Errorf("a branch name for the head: %v, %q", c, why)
	}
}

// fakeMover is a host with HeadMover that counts its reads.
type fakeMover struct {
	*codehosttest.Fake
	mu    sync.Mutex
	reads int
	move  codehost.HeadMove
	err   error
	// during, when set, runs in the middle of a read, after its facts
	// are taken (#5110: a forced push to the base while it reads).
	during func()
}

func (f *fakeMover) ReadHeadMove(_ context.Context, _, approved, head, base string) (codehost.HeadMove, error) {
	f.mu.Lock()
	f.reads++
	m := f.move
	during := f.during
	f.mu.Unlock()
	if during != nil {
		during()
	}
	m.Approved, m.Head, m.Base = approved, head, base
	return m, f.err
}

// memStore is an in-memory CarryStore.
type memStore struct {
	mu      sync.Mutex
	m       map[string]Carry
	readErr error
	saveErr error
}

func (s *memStore) ApprovalCarry(_ context.Context, repo string, pr int, a, h string) (Carry, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.m[repo+a+h]
	return c, ok, s.readErr
}

func (s *memStore) SaveApprovalCarry(_ context.Context, repo string, pr int, a, h string, c Carry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.saveErr != nil {
		return s.saveErr
	}
	if s.m == nil {
		s.m = map[string]Carry{}
	}
	// As the database: one with the same base head stands, one with
	// another is replaced (#5110).
	if old, ok := s.m[repo+a+h]; ok && old.BaseHead == c.BaseHead {
		return nil
	}
	s.m[repo+a+h] = c
	return nil
}

func (s *memStore) forget() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.m)
}

var now = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

func ask() CarryAsk {
	return CarryAsk{Repo: "acme/app", RepoID: "1", PR: 5, Approved: shaA, Head: shaH, Base: "main", BaseHead: mainC}
}

// #5061: a host without the optional read never carries, and nothing is
// saved for it.
func TestCarryOverHostWithoutHeadMover(t *testing.T) {
	t.Parallel()
	st := &memStore{}
	c, err := CarryOver(context.Background(), codehosttest.NewFake(), st, ask(), now)
	if err != nil || c.Carries || c.Reason != CarryHostCantTell {
		t.Fatalf("%+v, %v; want no carry: the host can't tell", c, err)
	}
	if len(st.m) != 0 {
		t.Fatalf("saved %v for a host that read nothing", st.m)
	}
	if c, err := CarryOver(context.Background(), nil, st, ask(), now); err != nil || c.Carries {
		t.Fatalf("no host: %+v, %v", c, err)
	}
}

// #5061: a head pair is read once; a second ask is served from the store.
func TestCarryOverReadsOnce(t *testing.T) {
	t.Parallel()
	h := &fakeMover{Fake: codehosttest.NewFake(), move: cleanMove()}
	st := &memStore{}
	ctx := context.Background()
	c, err := CarryOver(ctx, h, st, ask(), now)
	if err != nil || !c.Carries || c.Reason != CarryClean || c.Base != "main" || c.BaseHead != mainC || !c.Saved.Equal(now) {
		t.Fatalf("%+v, %v; want a carry", c, err)
	}
	again, err := CarryOver(ctx, h, st, ask(), now.Add(time.Hour))
	if err != nil || again != c || h.reads != 1 {
		t.Fatalf("asked again: %+v, %v after %d reads; want the saved answer and one read", again, err, h.reads)
	}
	// A saved decision read against another base never carries.
	other := ask()
	other.Base = "release"
	if c, err := CarryOver(ctx, h, st, other, now); err != nil || c.Carries || c.Reason != CarryOtherBase || h.reads != 1 {
		t.Fatalf("another base: %+v, %v, %d reads", c, err, h.reads)
	}
}

// #5061: every failure is no carry: a failed read (a commit not found
// included) or store is an error and saves nothing; a branch name or the
// same head is answered with no read.
func TestCarryOverFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	h := &fakeMover{Fake: codehosttest.NewFake(), move: cleanMove(), err: errors.New("limit used up")}
	st := &memStore{}
	if c, err := CarryOver(ctx, h, st, ask(), now); err == nil || c.Carries || len(st.m) != 0 {
		t.Fatalf("a failed read: %+v, %v, saved %v", c, err, st.m)
	}

	h.err = codehost.ErrNotFound
	if c, err := CarryOver(ctx, h, st, ask(), now); err == nil || c.Carries || len(st.m) != 0 {
		t.Fatalf("a commit not found: %+v, %v, saved %v", c, err, st.m)
	}

	h = &fakeMover{Fake: codehosttest.NewFake(), move: cleanMove()}
	if c, err := CarryOver(ctx, h, &memStore{readErr: errors.New("down")}, ask(), now); err == nil || c.Carries || h.reads != 0 {
		t.Fatalf("a store that can't be read: %+v, %v, %d reads", c, err, h.reads)
	}
	if c, err := CarryOver(ctx, h, &memStore{saveErr: errors.New("down")}, ask(), now); err == nil || c.Carries {
		t.Fatalf("a store that can't save: %+v, %v", c, err)
	}
	if c, err := CarryOver(ctx, h, nil, ask(), now); err == nil || c.Carries {
		t.Fatalf("no store: %+v, %v", c, err)
	}

	h = &fakeMover{Fake: codehosttest.NewFake(), move: cleanMove()}
	branch := ask()
	branch.Head = "feature"
	if c, err := CarryOver(ctx, h, &memStore{}, branch, now); err != nil || c.Carries || c.Reason != CarryNotFullSHA || h.reads != 0 {
		t.Fatalf("a branch name: %+v, %v, %d reads", c, err, h.reads)
	}
	same := ask()
	same.Head = shaA
	if c, err := CarryOver(ctx, h, &memStore{}, same, now); err != nil || c.Carries || c.Reason != CarrySameHead || h.reads != 0 {
		t.Fatalf("the same head: %+v, %v, %d reads", c, err, h.reads)
	}
}

// #5110: facts read before a forced push to the base, but saved after the
// push forgot the saved decisions, never count once the new base head is
// known: they are read again, and what the new read says stands.
func TestCarryOverForcedPushDuringRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := &memStore{}
	h := &fakeMover{Fake: codehosttest.NewFake(), move: cleanMove()}
	h.during = func() {
		// The base is force-pushed to mainD while the read runs: main
		// merged in (mainC) is no longer on it, and the webhook forgets
		// what was saved.
		h.mu.Lock()
		h.move.OnBase = map[string]bool{mainC: false}
		h.during = nil
		h.mu.Unlock()
		st.forget()
	}
	c, err := CarryOver(ctx, h, st, ask(), now)
	if err != nil || !c.Carries || c.BaseHead != mainC {
		t.Fatalf("the read before the push: %+v, %v; want its (old) carry, saved with the old base head", c, err)
	}
	if got := st.m["acme/app"+shaA+shaH]; !got.Carries || got.BaseHead != mainC {
		t.Fatalf("saved %+v; want the old facts kept with the old base head", got)
	}
	after := ask()
	after.BaseHead = mainD
	c, err = CarryOver(ctx, h, st, after, now.Add(time.Minute))
	if err != nil || c.Carries || c.Reason != CarryNotOnBase || h.reads != 2 {
		t.Fatalf("after the push: %+v, %v, %d reads; want it read again and no carry", c, err, h.reads)
	}
	if got := st.m["acme/app"+shaA+shaH]; got.Carries || got.BaseHead != mainD {
		t.Fatalf("saved %+v; want the new read with the new base head", got)
	}
	// Asked again on the new base head: served from the store.
	if again, err := CarryOver(ctx, h, st, after, now.Add(2*time.Minute)); err != nil || again != c || h.reads != 2 {
		t.Fatalf("asked again: %+v, %v, %d reads", again, err, h.reads)
	}
}

// #5110: an unknown base head never carries: an ask without one is
// answered with no read and saves nothing, and a decision saved without
// one (before base heads were saved) is read again.
func TestCarryOverUnknownBaseHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, bh := range []string{"", "main", "1234567"} {
		h := &fakeMover{Fake: codehosttest.NewFake(), move: cleanMove()}
		st := &memStore{m: map[string]Carry{"acme/app" + shaA + shaH: {Carries: true, Reason: CarryClean, Base: "main", BaseHead: bh, Saved: now}}}
		unknown := ask()
		unknown.BaseHead = bh
		if c, err := CarryOver(ctx, h, st, unknown, now); err != nil || c.Carries || c.Reason != CarryBaseUnknown || h.reads != 0 {
			t.Fatalf("base head %q: %+v, %v, %d reads; want no carry and no read", bh, c, err, h.reads)
		}
		if c, err := CarryOver(ctx, h, &memStore{}, unknown, now); err != nil || c.Carries {
			t.Fatalf("base head %q, nothing saved: %+v, %v", bh, c, err)
		}
		// The saved one has an unknown base head: not served, read again.
		h.move.OnBase = map[string]bool{mainC: false}
		c, err := CarryOver(ctx, h, st, ask(), now)
		if err != nil || c.Carries || c.Reason != CarryNotOnBase || h.reads != 1 {
			t.Fatalf("saved with base head %q: %+v, %v, %d reads; want it read again", bh, c, err, h.reads)
		}
	}
}

// #5061: a patch ID leaves out line numbers and whitespace-only context,
// and keeps every changed line, the file's status and its old name. #5101:
// it keeps a "\r" at a line's end, so a change that only touches line
// endings is a different change.
func TestPatchID(t *testing.T) {
	t.Parallel()
	base := codehost.PatchID("modified", "", "@@ -1,3 +1,3 @@ func f()\n ctx\n-old\n+new\n \n")
	for _, same := range []string{
		"@@ -40,3 +40,3 @@ func g()\n ctx\n-old\n+new\n \n",
		"@@ -1,3 +1,3 @@\r\n ctx\n-old\n+new\n \r\n",
		"@@ -1,3 +1,3 @@\n ctx\n\n-old\n+new\n   \t\n",
	} {
		if got := codehost.PatchID("modified", "", same); got != base {
			t.Errorf("%q: %s, want %s", same, got, base)
		}
	}
	for _, other := range []struct{ status, old, patch string }{
		{"modified", "", "@@ -1,3 +1,3 @@\n ctx\n-old\n+other\n"},
		{"modified", "", "@@ -1,3 +1,3 @@\n other ctx\n-old\n+new\n"},
		{"modified", "", "@@ -1,3 +1,3 @@\n ctx\n-old\n+new\n+more\n"},
		{"modified", "", "@@ -1,3 +1,3 @@\n ctx\n-old\n+new\r\n"},
		{"modified", "", "@@ -1,3 +1,3 @@\n ctx\n-old\r\n+new\n"},
		{"modified", "", "@@ -1,3 +1,3 @@\r\n ctx\r\n-old\r\n+new\r\n"},
		{"renamed", "old.go", "@@ -1,3 +1,3 @@\n ctx\n-old\n+new\n"},
		{"added", "", "@@ -1,3 +1,3 @@\n ctx\n-old\n+new\n"},
	} {
		if got := codehost.PatchID(other.status, other.old, other.patch); got == base {
			t.Errorf("%+v: same ID as a different change", other)
		}
	}
}

// #5101: approvals kept in memory have no saved decisions to forget.
func TestForgetCarriesWithoutDatabase(t *testing.T) {
	t.Parallel()
	var none *Store
	if err := none.ForgetCarries(context.Background(), "acme/app", "main"); err != nil {
		t.Fatal(err)
	}
	if err := (&Store{}).ForgetCarries(context.Background(), "acme/app", "main"); err != nil {
		t.Fatal(err)
	}
}

// #5062: NewestOf picks the newest approval that may count, on the base
// asked about, on another commit than head, younger than Keep. One that
// didn't record its base never stands in.
func TestNewestOf(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC() // approvals in memory are aged by the real clock
	ok := func(sha string, ago time.Duration, base string) Approval {
		return Approval{SHA: sha, Agent: "rev/r1", MakerID: 7, At: now.Add(-ago), Base: base}
	}
	list := []Approval{
		ok("a", 3*time.Hour, "main"),
		ok("b", 2*time.Hour, "main"),
		ok("c", time.Hour, ""),
		{SHA: "d", Agent: "bare", At: now.Add(-time.Minute), Base: "main"},
		ok("e", Keep+time.Hour, "main"),
		ok("h", 0, "main"),
	}
	if sha, found := NewestOf(list, "main", "h", now); !found || sha != "b" {
		t.Errorf("NewestOf = %q %v, want b", sha, found)
	}
	if sha, found := NewestOf(list, "release", "h", now); found {
		t.Errorf("other base: %q, want none", sha)
	}
	// In memory: the same pick, and no decision can be saved.
	st := &Store{}
	for _, a := range list {
		a.Repo, a.PR = "acme/app", 5
		st.Add(a)
	}
	if sha, found, err := st.NewestApproved(context.Background(), "acme/app", 5, "main", "h"); err != nil || !found || sha != "b" {
		t.Errorf("in memory: %q %v (%v), want b", sha, found, err)
	}
	if st.Carries() != nil {
		t.Error("approvals in memory have somewhere to save decisions")
	}
}

// #5291: once the host refuses a pair's read, the pair isn't read again
// until the wait has passed (5 minutes, then doubling up to an hour), and
// it doesn't carry meanwhile. A read that works after the wait is saved as
// before and ends the wait; a new head or base head is read at once.
func TestCarryOverWaitsAfterFailedRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := &fakeMover{Fake: codehosttest.NewFake(), move: cleanMove(), err: errors.New("limit used up")}
	st := &memStore{}
	w := &carryWaits{max: CarryWaitsCap}
	owner := &Store{}
	at := now
	call := func(a CarryAsk) (Carry, error) { return carryOver(ctx, h, st, w, owner, a, at) }

	if c, err := call(ask()); err == nil || c.Carries || h.reads != 1 {
		t.Fatalf("first read: %+v, %v, %d reads; want the failure", c, err, h.reads)
	}
	for range 10 {
		if c, err := call(ask()); err != nil || c.Carries || c.Reason != CarryWaiting {
			t.Fatalf("during the wait: %+v, %v; want no carry, waiting", c, err)
		}
	}
	if h.reads != 1 {
		t.Fatalf("%d reads during the wait, want 1", h.reads)
	}
	// A new head, or a new base head, is another pair: read at once.
	newHead := ask()
	newHead.Head = shaM
	newBase := ask()
	newBase.BaseHead = mainD
	call(newHead)
	call(newBase)
	if h.reads != 3 {
		t.Fatalf("%d reads, want the new head and the new base head read at once", h.reads)
	}

	// The waits: 5, 10, 20, 40 minutes, then an hour at most.
	for i, wait := range []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 40 * time.Minute, time.Hour, time.Hour} {
		reads := h.reads
		at = at.Add(wait - time.Second)
		if call(ask()); h.reads != reads {
			t.Fatalf("wait %d: read %v early", i, wait)
		}
		at = at.Add(time.Second)
		if call(ask()); h.reads != reads+1 {
			t.Fatalf("wait %d: not read again after %v", i, wait)
		}
	}

	// The host answers again: the read is saved as before, and the wait
	// is over.
	h.err = nil
	at = at.Add(time.Hour)
	c, err := call(ask())
	if err != nil || !c.Carries || st.m["acme/app"+shaA+shaH] != c {
		t.Fatalf("after the wait: %+v, %v, saved %+v; want the carry, saved", c, err, st.m)
	}
	if w.size() != 2 {
		t.Fatalf("%d waits, want only the two other pairs'", w.size())
	}
	// A failed save waits too: the host was read, and would be again.
	saveFails := &memStore{saveErr: errors.New("down")}
	reads := h.reads
	carryOver(ctx, h, saveFails, w, owner, newHead, at.Add(time.Hour))
	if c, err := carryOver(ctx, h, saveFails, w, owner, newHead, at.Add(time.Hour)); err != nil || c.Carries || h.reads != reads+1 {
		t.Fatalf("after a failed save: %+v, %v, %d reads; want one read, then the wait", c, err, h.reads-reads)
	}
	// A read cut short by the caller (its context ended) starts no wait.
	gone, cancel := context.WithCancel(ctx)
	cancel()
	h.err = context.Canceled
	carryOver(gone, h, st, w, owner, newBase, at.Add(time.Hour))
	if w.waiting(owner, newBase, at.Add(time.Hour)) {
		t.Fatal("a cancelled read started a wait")
	}
	h.err = nil
	// Another Store's waits are its own.
	reads = h.reads
	if carryOver(ctx, h, saveFails, w, &Store{}, newHead, at.Add(time.Hour)); h.reads != reads+1 {
		t.Fatalf("another Store: %d reads, want its own read", h.reads-reads)
	}
}

// #5291: the waits are bounded (the oldest failure dropped first) and safe
// for concurrent use; a nil one never waits.
func TestCarryWaitsBounded(t *testing.T) {
	t.Parallel()
	w := &carryWaits{max: 3}
	pair := func(i int) CarryAsk { a := ask(); a.PR = i; return a }
	for i := range 5 {
		w.failed(nil, pair(i), now.Add(time.Duration(i)*time.Second))
	}
	if w.size() != 3 {
		t.Fatalf("%d waits, want 3", w.size())
	}
	for i := range 5 {
		if got, want := w.waiting(nil, pair(i), now.Add(time.Minute)), i >= 2; got != want {
			t.Errorf("pair %d waiting = %v, want %v (the oldest dropped)", i, got, want)
		}
	}
	// A repository's name in another case is the same pair.
	upper := pair(4)
	upper.Repo = "Acme/App"
	if !w.waiting(nil, upper, now.Add(time.Minute)) {
		t.Error("Acme/App: not waiting, want the same pair as acme/app")
	}

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 200 {
				a := pair(g*1000 + i%7)
				w.failed(nil, a, now)
				w.waiting(nil, a, now)
				if i%3 == 0 {
					w.done(nil, a)
				}
			}
		})
	}
	wg.Wait()
	if w.size() > 3 {
		t.Fatalf("%d waits after concurrent use, want at most 3", w.size())
	}

	var none *carryWaits
	none.failed(nil, ask(), now)
	if none.waiting(nil, ask(), now) {
		t.Error("a nil carryWaits waits")
	}
}

// NewestOf looks at the general reviewer's approvals only and NewestOfKind
// at one kind's, so neither hides or stands in for the other (#1235).
func TestNewestOfKind(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	of := func(sha, kind string, ago time.Duration) Approval {
		return Approval{SHA: sha, Kind: kind, Agent: "rev/r1", MakerID: 7, At: now.Add(-ago), Base: "main"}
	}
	list := []Approval{of("a", "", 3*time.Hour), of("b", "Database", 2*time.Hour), of("c", "Security", time.Hour), of("h", "Database", 0)}
	if sha, ok := NewestOf(list, "main", "h", now); !ok || sha != "a" {
		t.Errorf("general: %q %v, want a", sha, ok)
	}
	if sha, ok := NewestOfKind(list, "main", "h", " database", now); !ok || sha != "b" {
		t.Errorf("database: %q %v, want b", sha, ok)
	}
	for _, c := range []struct{ base, kind string }{{"main", ""}, {"main", "Docs"}, {"release", "Database"}} {
		if sha, ok := NewestOfKind(list, c.base, "h", c.kind, now); ok {
			t.Errorf("%+v: %q, want none", c, sha)
		}
	}
}

// kindMoves is a KindStore for tests that keeps moves in memory.
type kindMoves struct {
	Backend
	KindStore
	m     map[KindMoveAsk]KindMove
	saves int
}

func (k *kindMoves) KindMove(_ context.Context, ask KindMoveAsk) (KindMove, bool, error) {
	m, ok := k.m[ask]
	return m, ok, nil
}

func (k *kindMoves) SaveKindMove(_ context.Context, ask KindMoveAsk, m KindMove) error {
	k.m[ask] = m
	k.saves++
	return nil
}

// What changed between two commits is read once and saved; a read that
// failed isn't tried again before its wait has passed, and meanwhile
// nothing is known. Commits without their full SHA aren't read (#1235).
func TestKindMoved(t *testing.T) {
	t.Parallel()
	be := &kindMoves{m: map[KindMoveAsk]KindMove{}}
	st := &Store{}
	if err := st.UseBackend(context.Background(), be); err != nil {
		t.Fatal(err)
	}
	ctx, now := context.Background(), time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	ask := KindMoveAsk{Repo: "acme/app", PR: 5, Approved: shaA, Head: shaH}
	reads := 0
	var fail error
	read := func(context.Context) (KindMove, error) {
		reads++
		return KindMove{Builds: true, Whole: true, Files: []string{"a.go"}}, fail
	}
	fail = errors.New("refused")
	if m, err := st.KindMoved(ctx, ask, read, now); err == nil || m.Known() {
		t.Fatalf("a failed read: %+v %v", m, err)
	}
	fail = nil
	if m, err := st.KindMoved(ctx, ask, read, now.Add(time.Minute)); err != nil || m.Known() || reads != 1 {
		t.Fatalf("during the wait: %+v %v, %d reads", m, err, reads)
	}
	for range 2 {
		m, err := st.KindMoved(ctx, ask, read, now.Add(CarryRetryFirst))
		if err != nil || !m.Known() || len(m.Files) != 1 || reads != 2 || be.saves != 1 {
			t.Fatalf("after the wait: %+v %v, %d reads, %d saves", m, err, reads, be.saves)
		}
	}
	for _, a := range []KindMoveAsk{{Repo: "acme/app", PR: 5, Approved: "abc123", Head: shaH}, {Repo: "acme/app", PR: 5, Approved: shaH, Head: shaH}} {
		if m, err := st.KindMoved(ctx, a, read, now); err != nil || m.Known() || reads != 2 {
			t.Errorf("%+v: %+v %v, %d reads; want nothing known and no read", a, m, err, reads)
		}
	}
	// Approvals in memory have nowhere to save it.
	if m, err := (&Store{}).KindMoved(ctx, ask, read, now); err != nil || m.Known() || reads != 2 {
		t.Errorf("in memory: %+v %v, %d reads", m, err, reads)
	}
}

// A request for changes on an earlier head holds on the new one unless the
// move is known to bring a change of the pull request's own (#1996): the
// opposite side to fail on from an approval's carry-over.
func TestRequestStays(t *testing.T) {
	t.Parallel()
	lifted := map[CarryReason]bool{
		CarryNotMerge: true, CarryNewCommit: true, CarryRewritten: true,
		CarryNotOnBase: true, CarryFilesDiffer: true, CarryPatchesDiffer: true,
	}
	for _, why := range []CarryReason{
		CarryClean, CarrySameHead, CarryNotFullSHA, CarryHostCantTell, CarryOtherBase, CarryUnread,
		CarryNotMerge, CarryRewritten, CarryNewCommit, CarryTooLong, CarryParentUnread, CarryNotOnBase,
		CarryDiffCut, CarryFilesDiffer, CarryPatchesDiffer, CarryNoMergeBase, CarryBaseUnknown, CarryWaiting,
		"a reason nobody knows yet",
	} {
		c := Carry{Carries: why == CarryClean, Reason: why}
		if got := RequestStays(c, nil); got == lifted[why] {
			t.Errorf("RequestStays(%q) = %v; want %v", why, got, !lifted[why])
		}
		if !RequestStays(c, errors.New("the host refused")) {
			t.Errorf("RequestStays(%q, an error) = false; a read that failed must keep the request", why)
		}
	}
	// What the move reads as decides it, from the same facts as an approval.
	m := cleanMove()
	carry, why := Carries(m, shaA, shaH, "main")
	if !RequestStays(Carry{Carries: carry, Reason: why}, nil) {
		t.Error("a clean merge of main lifted the request")
	}
	m.HeadDiff.Files = map[string]string{"a.go": "p1", "b.go": "resolved"}
	carry, why = Carries(m, shaA, shaH, "main")
	if RequestStays(Carry{Carries: carry, Reason: why}, nil) {
		t.Error("a resolved conflict kept the request")
	}
}
