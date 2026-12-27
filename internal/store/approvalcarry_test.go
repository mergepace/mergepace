package store

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
)

// carryHost is a code host that answers how a head moved (a clean merge
// of main) and counts its reads.
type carryHost struct {
	*codehosttest.Fake
	mu    sync.Mutex
	reads int
	// onBase is whether main merged in is on the base branch; a forced
	// push can take it off (#5110).
	onBase bool
}

func (h *carryHost) ReadHeadMove(_ context.Context, _, approved, head, base string) (codehost.HeadMove, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reads++
	diff := func(mb string) codehost.OwnDiff {
		return codehost.OwnDiff{MergeBase: mb, Files: map[string]string{"a.go": "p1"}, Complete: true}
	}
	return codehost.HeadMove{
		Approved: approved, Head: head, Base: base,
		Links:         []codehost.CommitLink{{SHA: head, Parents: []string{approved, "m2"}}},
		LinksComplete: true,
		OnBase:        map[string]bool{"m2": h.onBase},
		ApprovedDiff:  diff("m1"), HeadDiff: diff("m2"),
	}, nil
}

// #5061: a decision is saved per (repository in any case, pull request,
// approved head, new head); the first saved stands; a head pair is read
// from the code host once and then served from the database, also by
// another server copy; old decisions go with old approvals.
func TestApprovalCarrySavedPerHeadPair(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	a, h := strings.Repeat("a", 40), strings.Repeat("c", 40)

	if _, ok, err := db.ApprovalCarry(ctx, "acme/app", 5, a, h); err != nil || ok {
		t.Fatalf("nothing saved yet: ok %v, %v", ok, err)
	}
	bh := strings.Repeat("1", 40)
	ask := approvals.CarryAsk{Repo: "Acme/App", RepoID: "1", PR: 5, Approved: a, Head: h, Base: "main", BaseHead: bh}
	host := &carryHost{Fake: codehosttest.NewFake(), onBase: true}
	got, err := approvals.CarryOver(ctx, host, db, ask, now)
	if err != nil || !got.Carries || got.Reason != approvals.CarryClean {
		t.Fatalf("%+v, %v; want a carry", got, err)
	}
	// Another server copy (a fresh host, the same database) asks again:
	// no read.
	other := &carryHost{Fake: codehosttest.NewFake(), onBase: true}
	again, err := approvals.CarryOver(ctx, other, db, ask, now.Add(time.Minute))
	if err != nil || again != got || host.reads != 1 || other.reads != 0 {
		t.Fatalf("asked again: %+v, %v (reads %d, %d); want the saved %+v and no read", again, err, host.reads, other.reads, got)
	}
	saved, ok, err := db.ApprovalCarry(ctx, "ACME/app", 5, a, h)
	if err != nil || !ok || saved != got || saved.Base != "main" || saved.BaseHead != bh {
		t.Fatalf("read back %+v, %v, %v; want %+v", saved, ok, err, got)
	}
	// The first decision on a base head stands.
	if err := db.SaveApprovalCarry(ctx, "acme/app", 5, a, h, approvals.Carry{Reason: approvals.CarryPatchesDiffer, Base: "main", BaseHead: bh, Saved: now}); err != nil {
		t.Fatal(err)
	}
	if c, _, _ := db.ApprovalCarry(ctx, "acme/app", 5, a, h); !c.Carries {
		t.Fatalf("a second save replaced the first: %+v", c)
	}
	// Another pull request, or the pair the other way round, isn't it.
	for _, k := range []struct {
		pr   int
		a, h string
	}{{6, a, h}, {5, h, a}} {
		if _, ok, err := db.ApprovalCarry(ctx, "acme/app", k.pr, k.a, k.h); err != nil || ok {
			t.Errorf("%+v: ok %v, %v; want none", k, ok, err)
		}
	}
	// Kept as long as approvals are.
	if n, err := db.DeleteOldApprovalCarries(ctx, now.Add(approvals.Keep-time.Hour)); err != nil || n != 0 {
		t.Fatalf("deleted %d, %v before its time", n, err)
	}
	if n, err := db.DeleteOldApprovalCarries(ctx, now.Add(approvals.Keep+time.Hour)); err != nil || n != 1 {
		t.Fatalf("deleted %d, %v; want the old one", n, err)
	}
}

// #5061: "Delete this account's data" takes its saved decisions and
// leaves other organizations' alone.
func TestDeleteOrgApprovalCarries(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for _, repo := range []string{"Acme/app", "acme/web", "acme-two/app"} {
		if err := db.SaveApprovalCarry(ctx, repo, 1, "a", "b", approvals.Carry{Base: "main", Saved: now}); err != nil {
			t.Fatal(err)
		}
		if err := db.Approvals().SaveKindMove(ctx, approvals.KindMoveAsk{Repo: repo, PR: 1, Approved: "a", Head: "b"}, approvals.KindMove{Saved: now}); err != nil {
			t.Fatal(err)
		}
		if err := db.Approvals().SaveKindVersion(ctx, approvals.Approval{Repo: repo, PR: 1, SHA: "a", Agent: "rev/r1", Kind: "Database", At: now}, "v1"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	for range 200 {
		d, _, err := db.DeleteOrgBatch(ctx, now, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Finished.IsZero() {
			break
		}
	}
	rows, err := db.pool.Query(ctx, `SELECT DISTINCT repo FROM (SELECT repo FROM approval_carries
		UNION ALL SELECT repo FROM approval_kind_moves UNION ALL SELECT repo FROM approval_kind_versions) kept ORDER BY repo`)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(left, []string{"acme-two/app"}) {
		t.Errorf("saved approval facts left = %v, %v; want only acme-two/app's", left, err)
	}
}

// #5101: a forced push to a base branch forgets the decisions read
// against it, for that repository (any case) only, through the database or
// the approvals' store on it; the next CarryOver reads again.
func TestForgetApprovalCarries(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	a, h := strings.Repeat("a", 40), strings.Repeat("c", 40)
	host := &carryHost{Fake: codehosttest.NewFake(), onBase: true}
	ask := func(repo, base string, pr int) approvals.CarryAsk {
		return approvals.CarryAsk{Repo: repo, RepoID: "1", PR: pr, Approved: a, Head: h, Base: base, BaseHead: strings.Repeat("1", 40)}
	}
	for _, k := range []approvals.CarryAsk{ask("acme/app", "main", 1), ask("acme/app", "release", 2), ask("acme/web", "main", 1)} {
		if _, err := approvals.CarryOver(ctx, host, db, k, now); err != nil {
			t.Fatal(err)
		}
	}
	st := &approvals.Store{}
	if err := st.UseBackend(ctx, db.Approvals()); err != nil {
		t.Fatal(err)
	}
	if err := st.ForgetCarries(ctx, "Acme/App", "main"); err != nil {
		t.Fatal(err)
	}
	for _, k := range []struct {
		repo string
		pr   int
		kept bool
	}{{"acme/app", 1, false}, {"acme/app", 2, true}, {"acme/web", 1, true}} {
		if _, ok, err := db.ApprovalCarry(ctx, k.repo, k.pr, a, h); err != nil || ok != k.kept {
			t.Errorf("%s #%d: saved %v, %v; want %v", k.repo, k.pr, ok, err, k.kept)
		}
	}
	reads := host.reads
	if c, err := approvals.CarryOver(ctx, host, db, ask("acme/app", "main", 1), now); err != nil || host.reads != reads+1 || !c.Carries {
		t.Fatalf("after the forced push: %+v, %v, reads %d; want it read again", c, err, host.reads-reads)
	}
	if err := db.ForgetApprovalCarries(ctx, "acme/web", "main"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := db.ApprovalCarry(ctx, "acme/web", 1, a, h); err != nil || ok {
		t.Fatalf("acme/web still saved: %v, %v", ok, err)
	}
}

// #5110: a decision keeps the base head its facts were read with. Facts
// read before a forced push to the base, saved after the push forgot the
// others, never count once the new base head is known: the pair is read
// again and the new decision replaces the old one, also for another
// server copy. A row saved before base heads were (none) is unknown.
func TestApprovalCarryBaseHead(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	a, h := strings.Repeat("a", 40), strings.Repeat("c", 40)
	oldHead, newHead := strings.Repeat("1", 40), strings.Repeat("2", 40)
	ask := approvals.CarryAsk{Repo: "acme/app", RepoID: "1", PR: 5, Approved: a, Head: h, Base: "main", BaseHead: oldHead}

	// Read, forced push (forgets what's saved) while it reads, then save.
	read, err := (&carryHost{Fake: codehosttest.NewFake(), onBase: true}).ReadHeadMove(ctx, "1", a, h, "main")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ForgetApprovalCarries(ctx, "acme/app", "main"); err != nil {
		t.Fatal(err)
	}
	carries, why := approvals.Carries(read, a, h, "main")
	if err := db.SaveApprovalCarry(ctx, "acme/app", 5, a, h, approvals.Carry{Carries: carries, Reason: why, Base: "main", BaseHead: oldHead, Saved: now}); err != nil || !carries {
		t.Fatalf("saving the old facts: %v, %v", carries, err)
	}
	// Decide on the new base head: read again, not the old facts.
	host := &carryHost{Fake: codehosttest.NewFake()}
	ask.BaseHead = newHead
	c, err := approvals.CarryOver(ctx, host, db, ask, now.Add(time.Minute))
	if err != nil || c.Carries || c.Reason != approvals.CarryNotOnBase || host.reads != 1 {
		t.Fatalf("after the push: %+v, %v, %d reads; want it read again and no carry", c, err, host.reads)
	}
	saved, ok, err := db.ApprovalCarry(ctx, "acme/app", 5, a, h)
	if err != nil || !ok || saved != c || saved.BaseHead != newHead {
		t.Fatalf("saved %+v, %v, %v; want %+v", saved, ok, err, c)
	}
	// Another copy on the new base head: served from the database.
	other := &carryHost{Fake: codehosttest.NewFake(), onBase: true}
	if again, err := approvals.CarryOver(ctx, other, db, ask, now.Add(2*time.Minute)); err != nil || again != c || other.reads != 0 {
		t.Fatalf("another copy: %+v, %v, %d reads", again, err, other.reads)
	}

	// A row from before base heads were saved counts as unknown.
	if _, err := db.pool.Exec(ctx, `INSERT INTO approval_carries (repo, pr, approved, head, base, carries, reason, saved)
		VALUES ('acme/app', 6, $1, $2, 'main', true, $3, $4)`, a, h, string(approvals.CarryClean), now); err != nil {
		t.Fatal(err)
	}
	if old, ok, err := db.ApprovalCarry(ctx, "acme/app", 6, a, h); err != nil || !ok || old.BaseHead != "" {
		t.Fatalf("an old row: %+v, %v, %v; want no base head", old, ok, err)
	}
	ask.PR = 6
	reads := host.reads
	if c, err := approvals.CarryOver(ctx, host, db, ask, now); err != nil || c.Carries || host.reads != reads+1 {
		t.Fatalf("an old row: %+v, %v, %d reads; want it read again and no carry", c, err, host.reads-reads)
	}
}

// #5186: a decision read on another base head replaces the saved one only
// when it is newer, so a slow read that started on the old base head never
// puts it back over a newer read on the new one; the same base head still
// stands, and a row from before base heads were saved is always replaced.
func TestApprovalCarryOlderSaveKeepsNewer(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	a, h := strings.Repeat("a", 40), strings.Repeat("c", 40)
	oldHead, newHead, nextHead := strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40)
	carry := func(carries bool, baseHead string, saved time.Time) approvals.Carry {
		why := approvals.CarryNotOnBase
		if carries {
			why = approvals.CarryClean
		}
		return approvals.Carry{Carries: carries, Reason: why, Base: "main", BaseHead: baseHead, Saved: saved}
	}
	save := func(pr int, c approvals.Carry) {
		t.Helper()
		if err := db.SaveApprovalCarry(ctx, "acme/app", pr, a, h, c); err != nil {
			t.Fatal(err)
		}
	}
	want := func(step string, pr int, c approvals.Carry) {
		t.Helper()
		if got, ok, err := db.ApprovalCarry(ctx, "Acme/App", pr, a, h); err != nil || !ok || got != c {
			t.Fatalf("%s: saved %+v, %v, %v; want %+v", step, got, ok, err, c)
		}
	}

	newer := carry(false, newHead, now.Add(time.Minute))
	save(5, newer)
	// The slow read on the old base head started first and saves last.
	save(5, carry(true, oldHead, now))
	want("an older save on another base head", 5, newer)
	// One saved at the same time isn't newer either.
	save(5, carry(true, oldHead, now.Add(time.Minute)))
	want("a save as old on another base head", 5, newer)
	// A newer one on another base head replaces it.
	next := carry(true, nextHead, now.Add(2*time.Minute))
	save(5, next)
	want("a newer save on another base head", 5, next)
	// On the same base head the saved one stands, newer or not.
	save(5, carry(false, nextHead, now.Add(3*time.Minute)))
	want("a newer save on the same base head", 5, next)

	// A row from before base heads were saved is replaced even by an
	// older save: its facts are unknown.
	if _, err := db.pool.Exec(ctx, `INSERT INTO approval_carries (repo, pr, approved, head, base, carries, reason, saved)
		VALUES ('acme/app', 6, $1, $2, 'main', true, $3, $4)`, a, h, string(approvals.CarryClean), now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	replaced := carry(false, newHead, now)
	save(6, replaced)
	want("an old row without a base head", 6, replaced)
}

// #5062: the approvals' store reads a pull request's newest approved head
// on a base branch from the approvals table, leaving out the head asked
// about, other bases, approvals that don't count, other pull requests and
// old ones; and it saves carry-over decisions in the same database.
func TestNewestApprovedHead(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	st := &approvals.Store{}
	if err := st.UseBackend(ctx, db.Approvals()); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	sha := func(c string) string { return strings.Repeat(c, 40) }
	for _, a := range []approvals.Approval{
		{Repo: "acme/app", PR: 5, SHA: sha("a"), Agent: "rev/r1", At: now.Add(-3 * time.Hour), Base: "main", MakerID: 7},
		{Repo: "acme/app", PR: 5, SHA: sha("b"), Agent: "rev/r1", At: now.Add(-2 * time.Hour), Base: "main", MakerID: 7},
		{Repo: "acme/app", PR: 5, SHA: sha("c"), Agent: "rev/r1", At: now.Add(-time.Hour), Base: "release", MakerID: 7},
		{Repo: "acme/app", PR: 5, SHA: sha("d"), Agent: "bare", At: now.Add(-30 * time.Minute), Base: "main"},
		{Repo: "acme/app", PR: 5, SHA: sha("e"), Agent: "rev/r1", At: now.Add(-10 * time.Minute), Base: "main", MakerID: 7},
		{Repo: "acme/app", PR: 6, SHA: sha("f"), Agent: "rev/r1", At: now, Base: "main", MakerID: 7},
		{Repo: "acme/app", PR: 5, SHA: sha("9"), Agent: "rev/r1", At: now.Add(-approvals.Keep - time.Hour), Base: "main", MakerID: 7},
	} {
		if _, _, err := st.Record(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		head, base, want string
		ok               bool
	}{
		{sha("0"), "main", sha("e"), true},
		{sha("e"), "main", sha("b"), true}, // the head asked about is left out
		{sha("0"), "release", sha("c"), true},
		{sha("0"), "other", "", false},
	} {
		got, ok, err := st.NewestApproved(ctx, "Acme/App", 5, c.base, c.head)
		if err != nil || ok != c.ok || got != c.want {
			t.Errorf("head %.1s on %s: %q %v (%v), want %q %v", c.head, c.base, got, ok, err, c.want, c.ok)
		}
	}
	carries := st.Carries()
	if carries == nil {
		t.Fatal("no carry store on the database")
	}
	c := approvals.Carry{Carries: true, Reason: approvals.CarryClean, Base: "main", BaseHead: sha("1"), Saved: now.UTC().Truncate(time.Second)}
	if err := carries.SaveApprovalCarry(ctx, "acme/app", 5, sha("e"), sha("0"), c); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := db.ApprovalCarry(ctx, "acme/app", 5, sha("e"), sha("0")); err != nil || !ok || !got.Carries {
		t.Errorf("saved through the approvals' store: %+v %v (%v)", got, ok, err)
	}
}

// #1235: what a kind's approval needs to stay after a new commit is kept
// by repository in any case: its kind's newest approved commit (never
// another kind's or the general reviewer's), what changed since, saved
// once, and the version of the kind it was given for. All of it goes with
// old approvals.
func TestApprovalKindFacts(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	r := db.Approvals()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	old := strings.Repeat("a", 40)
	newer := strings.Repeat("b", 40)
	head := strings.Repeat("c", 40)
	for i, a := range []approvals.Approval{
		{SHA: old, Kind: "Database"}, {SHA: newer}, {SHA: head, Kind: "Database"},
	} {
		a.Repo, a.PR, a.Agent, a.MakerID, a.Base, a.At = "Acme/App", 5, "rev/r1", 7, "main", now.Add(time.Duration(i-10)*time.Minute)
		if _, _, err := r.Add(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	if sha, ok, err := r.NewestKindApproved(ctx, "acme/APP", 5, "main", head, "database", now); err != nil || !ok || sha != old {
		t.Errorf("the kind's newest: %q %v %v, want %q", sha, ok, err, old)
	}
	if sha, ok, err := r.NewestApproved(ctx, "acme/app", 5, "main", head); err != nil || !ok || sha != newer {
		t.Errorf("the general reviewer's newest: %q %v %v, want %q", sha, ok, err, newer)
	}
	for _, kind := range []string{"Security", ""} {
		if sha, ok, err := r.NewestKindApproved(ctx, "acme/app", 5, "main", head, kind, now); err != nil || ok {
			t.Errorf("kind %q: %q %v, want none", kind, sha, err)
		}
	}

	ask := approvals.KindMoveAsk{Repo: "Acme/App", PR: 5, Approved: old, Head: head}
	if _, ok, err := r.KindMove(ctx, ask); err != nil || ok {
		t.Fatalf("nothing saved yet: %v %v", ok, err)
	}
	want := approvals.KindMove{Builds: true, Whole: true, Files: []string{"a.go", "b.go"}, Saved: now}
	for _, m := range []approvals.KindMove{want, {Saved: now}} { // the first stands
		if err := r.SaveKindMove(ctx, ask, m); err != nil {
			t.Fatal(err)
		}
	}
	ask.Repo = "acme/app"
	if m, ok, err := r.KindMove(ctx, ask); err != nil || !ok || !m.Known() || !slices.Equal(m.Files, want.Files) || !m.Saved.Equal(now) {
		t.Errorf("read back %+v %v %v, want %+v", m, ok, err, want)
	}

	a := approvals.Approval{Repo: "Acme/App", PR: 5, SHA: old, Agent: "rev/r1", Kind: "Database", At: now}
	if v, err := r.KindVersion(ctx, a); err != nil || v != "" {
		t.Errorf("no version saved: %q %v", v, err)
	}
	for _, v := range []string{"v1", "v2"} {
		if err := r.SaveKindVersion(ctx, a, v); err != nil {
			t.Fatal(err)
		}
	}
	if v, err := r.KindVersion(ctx, a); err != nil || v != "v2" {
		t.Errorf("version %q %v, want v2", v, err)
	}

	if n, err := db.DeleteOldApprovalCarries(ctx, now.Add(approvals.Keep-time.Hour)); err != nil || n != 0 {
		t.Errorf("deleted %d, %v before their time", n, err)
	}
	if n, err := db.DeleteOldApprovalCarries(ctx, now.Add(approvals.Keep+time.Hour)); err != nil || n != 2 {
		t.Errorf("deleted %d, %v; want both", n, err)
	}
}
