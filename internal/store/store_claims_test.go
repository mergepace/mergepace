package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/lease"
)

// Claims round-trip through the database: every field comes back, reads
// see only unexpired ones, and the repository matches ignoring case.
func TestClaimsRoundTrip(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	c := db.Claims()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	list := []lease.Lease{
		{ID: "a", Repo: "acme/app", Agent: "octo/b1", Task: "#1", Paths: []string{"web/**"}, Granted: now.Add(-time.Hour), Expires: now.Add(time.Hour), LastSeen: now, Renewed: now.Add(-time.Minute), Holder: "token:n1"},
		{ID: "b", Repo: "acme/app", Agent: "octo/b2", Task: "#2", Granted: now, Expires: now.Add(time.Hour)},
		{ID: "old", Repo: "acme/app", Agent: "x", Task: "#3", Granted: now.Add(-3 * time.Hour), Expires: now.Add(-time.Hour)},
		{ID: "z", Repo: "other/x", Agent: "y", Task: "#1", Granted: now, Expires: now.Add(time.Hour)},
	}
	for _, l := range list {
		if err := c.Change(ctx, l.Repo, func([]lease.Lease) (lease.Changes, error) {
			return lease.Changes{Put: []lease.Lease{l}}, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := c.Active(ctx, "ACME/App", now)
	if err != nil || len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("active: %+v %v", got, err)
	}
	if !reflect.DeepEqual(got[0], list[0]) {
		t.Fatalf("read back %+v, want %+v", got[0], list[0])
	}
	if got[1].Paths != nil || !got[1].LastSeen.IsZero() || !got[1].Renewed.IsZero() {
		t.Fatalf("empty fields came back filled: %+v", got[1])
	}
	if all, _ := c.Active(ctx, "", now); len(all) != 3 {
		t.Fatalf("every repository: %d claims, want 3", len(all))
	}
	if l, ok, err := c.Get(ctx, "old"); err != nil || !ok || l.Task != "#3" {
		t.Fatalf("get an expired claim: %+v %v %v", l, ok, err)
	}
	if _, ok, err := c.Get(ctx, "nope"); err != nil || ok {
		t.Fatalf("get a missing claim: %v %v", ok, err)
	}
	// A change sees expired claims too, oldest first, and an error from it
	// changes nothing.
	boom := errors.New("boom")
	err = c.Change(ctx, "acme/app", func(list []lease.Lease) (lease.Changes, error) {
		if len(list) != 3 || list[0].ID != "old" {
			t.Errorf("change saw %+v", list)
		}
		return lease.Changes{Delete: []string{"a", "b"}}, boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the change's own", err)
	}
	if got, _ := c.Active(ctx, "acme/app", now); len(got) != 2 {
		t.Fatalf("a refused change wrote: %d claims left", len(got))
	}
	// Expiry is a comparison with expires: one call removes each claim.
	gone, err := c.Expire(ctx, now)
	if err != nil || len(gone) != 1 || gone[0].ID != "old" {
		t.Fatalf("expire: %+v %v", gone, err)
	}
	if gone, _ := c.Expire(ctx, now); len(gone) != 0 {
		t.Fatalf("expired twice: %+v", gone)
	}
}

// End records (#2752) are written in the change that ends the claim, read
// by claim ID and by repository (ignoring case) while they last, and
// deleted with the claims that ran out.
func TestClaimEndsRoundTrip(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	c := db.Claims()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	l := lease.Lease{ID: "c1", Repo: "acme/app", Agent: "octo/b1", Task: "#7", Granted: now, Expires: now.Add(time.Hour), Holder: "token:n1"}
	if err := c.Change(ctx, l.Repo, func([]lease.Lease) (lease.Changes, error) {
		return lease.Changes{Put: []lease.Lease{l}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	e := lease.End{ID: "c1", Repo: "acme/app", Agent: "octo/b1", Task: "#7", Holder: "token:n1", Reason: lease.EndTaskClosed, At: now, Expires: now.Add(time.Hour)}
	old := lease.End{ID: "c0", Repo: "acme/app", Agent: "octo/b0", Task: "#6", Reason: lease.EndPRMerged, At: now.Add(-2 * time.Hour), Expires: now.Add(-time.Minute)}
	if err := c.Change(ctx, "ACME/app", func([]lease.Lease) (lease.Changes, error) {
		return lease.Changes{Delete: []string{"c1"}, End: []lease.End{e, old}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := c.Ended(ctx, "c1", now); err != nil || !ok || !reflect.DeepEqual(got, e) {
		t.Fatalf("ended c1: %+v %v %v, want %+v", got, ok, err, e)
	}
	if _, ok, err := c.Ended(ctx, "c0", now); err != nil || ok {
		t.Fatalf("a record that ran out was read: %v %v", ok, err)
	}
	if list, err := c.Ends(ctx, "Acme/App", now); err != nil || len(list) != 1 || list[0].ID != "c1" {
		t.Fatalf("ends: %+v %v", list, err)
	}
	if got, _ := c.Active(ctx, "acme/app", now); len(got) != 0 {
		t.Fatalf("the ended claim is still there: %+v", got)
	}
	// Expire drops the records that ran out, and only those.
	if _, err := c.Expire(ctx, now); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM claim_ends`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("after expire: %d records (%v), want 1", n, err)
	}
	if _, err := c.Expire(ctx, now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM claim_ends`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("after its time: %d records (%v), want 0", n, err)
	}
}

// DropEnds takes back an end record only while it is still the one named
// (claim, reason and time): a record written after it was read stays (#3678).
func TestClaimDropEnds(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	c := db.Claims()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	mark := func(at time.Time) {
		t.Helper()
		e := lease.End{ID: "c1", Repo: "acme/app", Agent: "octo/b1", Task: "feat/6", Reason: lease.EndPRClosed, At: at, Expires: at.Add(time.Hour)}
		if err := c.Change(ctx, "acme/app", func([]lease.Lease) (lease.Changes, error) {
			return lease.Changes{End: []lease.End{e}}, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	drop := func(reason string, at time.Time) {
		t.Helper()
		if err := c.Change(ctx, "acme/app", func([]lease.Lease) (lease.Changes, error) {
			return lease.Changes{DropEnds: []lease.EndRef{{ID: "c1", Reason: reason, At: at}}}, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	first, second := now, now.Add(time.Minute)
	mark(first)
	mark(second) // closed again after the first was read
	drop(lease.EndPRClosed, first)
	if e, ok, err := c.Ended(ctx, "c1", now); err != nil || !ok || !e.At.Equal(second) {
		t.Fatalf("the newer mark: %+v %v %v, want kept", e, ok, err)
	}
	drop(lease.EndPRMerged, second)
	if _, ok, _ := c.Ended(ctx, "c1", now); !ok {
		t.Fatal("a record with another reason was dropped")
	}
	drop(lease.EndPRClosed, second)
	if _, ok, err := c.Ended(ctx, "c1", now); err != nil || ok {
		t.Fatalf("the record that was read is still there: %v %v", ok, err)
	}
}

// Changes to one repository's claims run one at a time across connections
// (the copies of the server): of many grants of one task checked inside
// their change, exactly one gets through.
func TestClaimsChangeIsSerialized(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	other, err := Open(context.Background(), db.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	now := time.Now()
	copies := []*lease.Store{{}, {}}
	for i, b := range []*Claims{db.Claims(), other.Claims()} {
		s, _ := lease.Open("")
		if err := s.UseBackend(b, now); err != nil {
			t.Fatal(err)
		}
		copies[i] = s
	}
	taken := errors.New("taken")
	var wg sync.WaitGroup
	var mu sync.Mutex
	granted := 0
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := copies[i%2]
			_, err := s.GrantChecked("acme/app", fmt.Sprintf("octo/b%d", i), "", "#7", nil, time.Hour, now, func(active []lease.Lease) error {
				for _, l := range active {
					if l.Task == "#7" {
						return taken
					}
				}
				return nil
			})
			switch {
			case err == nil:
				mu.Lock()
				granted++
				mu.Unlock()
			case !errors.Is(err, taken):
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if granted != 1 {
		t.Fatalf("%d grants of one task, want 1", granted)
	}
	// A release on one copy frees the task on the other at once.
	l := copies[1].Active("acme/app", now)
	if len(l) != 1 {
		t.Fatalf("copy B sees %d claims, want 1", len(l))
	}
	if err := copies[0].Release(l[0].ID); err != nil {
		t.Fatal(err)
	}
	if n := len(copies[1].Active("acme/app", now)); n != 0 {
		t.Fatalf("copy B still sees %d claims after copy A released", n)
	}
}

// Two server copies running the claim-expiry tick at the same moment each
// get a share of the claims that ran out, and no claim twice: Expire
// deletes them with FOR UPDATE SKIP LOCKED and returns what it deleted, so
// each copy records claim_expired only for its own share and the tick
// needs no lock (#1200).
func TestClaimsExpireOnceAcrossCopies(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	other, err := Open(context.Background(), db.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	now := time.Now().UTC().Truncate(time.Microsecond)
	copies := []*lease.Store{{}, {}}
	var mu sync.Mutex
	seen := map[string]int{}
	for i, b := range []*Claims{db.Claims(), other.Claims()} {
		s, _ := lease.Open("")
		s.OnEvent = func(kind string, l lease.Lease) {
			if kind == "expired" {
				mu.Lock()
				seen[l.Task]++
				mu.Unlock()
			}
		}
		if err := s.UseBackend(b, now); err != nil {
			t.Fatal(err)
		}
		copies[i] = s
	}
	const n = 40
	for i := range n {
		if _, err := copies[i%2].Grant("acme/app", fmt.Sprintf("octo/b%d", i), fmt.Sprintf("#%d", i), []string{fmt.Sprintf("f%d", i)}, time.Minute, now); err != nil {
			t.Fatal(err)
		}
	}
	later := now.Add(2 * time.Minute)
	var wg sync.WaitGroup
	for round := range 3 {
		for _, s := range copies {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.Expire(later.Add(time.Duration(round) * time.Second))
			}()
		}
	}
	wg.Wait()
	if len(seen) != n {
		t.Fatalf("%d claims recorded as expired, want %d", len(seen), n)
	}
	for task, c := range seen {
		if c != 1 {
			t.Errorf("claim %s recorded as expired %d times, want once", task, c)
		}
	}
}

// The lease store works the same on the database: renewals, news, takeovers
// and releases are kept there, and expiry is reported once.
func TestLeaseStoreOnDatabase(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	s, _ := lease.Open("")
	var events []string
	s.OnEvent = func(kind string, l lease.Lease) { events = append(events, kind+" "+l.Task) }
	// A claim made before the database answered moves to it.
	early, _ := s.Grant("acme/app", "octo/b0", "#0", nil, 4*time.Hour, now)
	if err := s.UseBackend(db.Claims(), now); err != nil {
		t.Fatal(err)
	}
	if got, ok, _ := db.Claims().Get(context.Background(), early.ID); !ok || got.Task != "#0" {
		t.Fatalf("the early claim didn't move: %+v %v", got, ok)
	}
	a, err := s.GrantBy("acme/app", "octo/b1", "token:a", "#1", []string{"a/**"}, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	at := now.Add(30 * time.Minute)
	if _, err := s.RenewBy(a.ID, "token:b", time.Hour, at); !errors.Is(err, lease.ErrNotFound) {
		t.Fatalf("renewed by another holder: %v", err)
	}
	r, err := s.RenewBy(a.ID, "token:a", time.Hour, at)
	if err != nil || !r.Expires.Equal(at.Add(time.Hour)) {
		t.Fatalf("renew: %+v %v", r, err)
	}
	if got, _ := s.Get(a.ID, at); !got.Renewed.Equal(at) || !got.LastSeen.Equal(at) {
		t.Fatalf("renewal not kept: %+v", got)
	}
	seen := at.Add(2 * time.Minute)
	if n, err := s.Seen("acme/app", "octo/b1", "token:a", time.Hour, seen); n != 1 || err != nil {
		t.Fatalf("seen: %d %v", n, err)
	}
	// Quiet for the takeover's limit: the same account's next session takes it.
	later := seen.Add(50 * time.Minute)
	nl, err := s.TakeOverBy([]string{a.ID}, "acme/app", "octo/b2", "token:a", "#1", []string{"a/**"}, time.Hour, 45*time.Minute, later)
	if err != nil || nl.From != "octo/b1" {
		t.Fatalf("take over: %+v %v", nl, err)
	}
	if _, ok := s.Get(a.ID, later); ok {
		t.Fatal("the old claim is still there")
	}
	if n, err := s.ReleaseTask("acme/app", "#1"); n != 1 || err != nil {
		t.Fatalf("release task: %d %v", n, err)
	}
	events = nil
	end := now.Add(5 * time.Hour)
	s.Expire(end)
	s.Expire(end)
	if want := []string{"expired #0"}; !reflect.DeepEqual(events, want) {
		t.Fatalf("events %q, want %q", events, want)
	}
}

// A bound approval under exactly the name of an old row that doesn't count
// (an unbound bare name saved before approvals were bound to a token)
// takes that row's place; a row that counts is never replaced (#742).
func TestAddApprovalsUpgradesRowsThatDontCount(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	later := now.Add(time.Minute)
	old := approvals.Approval{Repo: "acme/app", PR: 7, SHA: "abc", Agent: "reviewer", At: now}
	session := approvals.Approval{Repo: "acme/app", PR: 7, SHA: "abc", Agent: "octo/reviewer", At: now, MakerID: 3}
	bound := approvals.Approval{Repo: "acme/app", PR: 7, SHA: "abc", Agent: "rev", At: now, TokenNonce: "k1", MakerID: 5}
	if err := db.AddApprovals(ctx, []approvals.Approval{old, session, bound}, now); err != nil {
		t.Fatal(err)
	}
	// The same names again, bound to another key, through a mixed-case repo.
	var again []approvals.Approval
	for _, a := range []approvals.Approval{old, session, bound} {
		a.Repo, a.At, a.TokenNonce, a.MakerID = "Acme/App", later, "k2", 6
		again = append(again, a)
	}
	if err := db.AddApprovals(ctx, again, now); err != nil {
		t.Fatal(err)
	}
	got, err := db.LoadApprovals(ctx, now)
	if err != nil || len(got) != 3 {
		t.Fatalf("approvals: %+v %v", got, err)
	}
	for _, a := range got {
		var want approvals.Approval
		switch a.Agent {
		case "reviewer": // upgraded
			want = approvals.Approval{Repo: "acme/app", PR: 7, SHA: "abc", Agent: "reviewer", At: later, TokenNonce: "k2", MakerID: 6}
		case "octo/reviewer": // a connector session counts: kept
			want = session
		case "rev": // bound: kept
			want = bound
		}
		if a.Repo != want.Repo || a.TokenNonce != want.TokenNonce || a.MakerID != want.MakerID || !a.At.Equal(want.At) {
			t.Errorf("%s came back as %+v, want %+v", a.Agent, a, want)
		}
	}
}

func TestApprovalsAndAgentClaimed(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	list := []approvals.Approval{
		{Repo: "Acme/App", PR: 7, SHA: "abc", Agent: "octo/reviewer", At: now, MakerID: 3},
		{Repo: "acme/app", PR: 7, SHA: "abc", Agent: "octo/reviewer", At: now, MakerID: 3},
		{Repo: "acme/app", PR: 8, SHA: "old", Agent: "octo/r", At: now.Add(-approvals.Keep - time.Hour), MakerID: 3},
	}
	if err := db.AddApprovals(ctx, list[:1], now); err != nil {
		t.Fatal(err)
	}
	if err := db.AddApprovals(ctx, list[1:], now); err != nil {
		t.Fatal(err)
	}
	got, err := db.LoadApprovals(ctx, now)
	if err != nil || len(got) != 1 || got[0].Repo != "acme/app" || got[0].Agent != "octo/reviewer" {
		t.Fatalf("approvals: %+v %v", got, err)
	}
	// An approval through an agent token keeps its binding (token nonce and
	// maker's account ID) across a restart.
	// Its setup group too (#654).
	bound := approvals.Approval{Repo: "acme/app", PR: 9, SHA: "def", Agent: "octo/rev-1", At: now, TokenNonce: "n0nce", MakerID: 42, Group: "grp-1"}
	if err := db.AddApprovals(ctx, []approvals.Approval{bound}, now); err != nil {
		t.Fatal(err)
	}
	got, err = db.LoadApprovals(ctx, now)
	if err != nil || len(got) != 2 {
		t.Fatalf("approvals: %+v %v", got, err)
	}
	for _, a := range got {
		if a.PR == 9 && (a.TokenNonce != "n0nce" || a.MakerID != 42 || a.Agent != "octo/rev-1" || a.Group != "grp-1") {
			t.Errorf("bound approval came back as %+v", a)
		}
		if a.PR == 7 && (a.TokenNonce != "" || a.MakerID != 3) {
			t.Errorf("connector approval came back as %+v, want unbound with its account", a)
		}
	}
	if err := db.AddEvents(ctx, []events.Event{
		{At: now, Repo: "Acme/App", Kind: events.ClaimGranted, Agent: "octo/b1", Task: "#5"},
		{At: now, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/b2", Task: "claude/x"},
		{At: now, Repo: "acme/app", Kind: events.ClaimReleased, Agent: "octo/b3", Task: "#5"},
		{At: now, Repo: "acme/web", Kind: events.ClaimGranted, Agent: "octo/b4", Task: "#5"},
	}, now); err != nil {
		t.Fatal(err)
	}
	for agent, want := range map[string]bool{"octo/b1": true, " OCTO/B2 ": true, "octo/b3": false, "octo/b4": false, "octo/r": false} {
		got, err := db.AgentClaimed(ctx, "acme/app", agent)
		if err != nil || got != want {
			t.Errorf("claimed %q: %v %v, want %v", agent, got, err, want)
		}
	}
}

// AgentClaimed ignores the start ID a run Mergepace started carries, in
// both directions, after a restart too (it reads the saved event log): a
// session that claimed as octo/builder-a-s-1111 counts as claimed when it
// asks as octo/builder-a-s-2222 or octo/builder-a, and the other way round.
// Names that only look like a start ID stay whole, and the name is never
// read as a pattern.
func TestAgentClaimedIgnoresStartID(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := db.AddEvents(ctx, []events.Event{
		{At: now, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-a-s-1111", Task: "#5"},
		{At: now, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-b", Task: "#6"},
		{At: now, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-s-a", Task: "#7"},
		{At: now, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-c-s-xyz1", Task: "#8"},
		{At: now, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/b.d-s-2222", Task: "#9"},
		{At: now, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/-s-1111", Task: "#10"},
	}, now); err != nil {
		t.Fatal(err)
	}
	for agent, want := range map[string]bool{
		"octo/builder-a-s-2222":     true, // another start ID of a session that claimed
		"octo/builder-a":            true, // no start ID now
		" Octo/Builder-A-S-ABCD ":   true,
		"octo/builder-a-s-1111":     true,
		"octo/builder-b-s-2222":     true, // claimed with no start ID, asks with one
		"octo/builder-a-s-1111-x":   false,
		"octo/builder-ab-s-2222":    false, // another name
		"octo/builder":              false, // octo/builder-s-a only looks like one
		"octo/builder-s-abcd":       false,
		"octo/builder-c":            false, // octo/builder-c-s-xyz1 isn't hex
		"octo/builder-c-s-xyz1":     true,  // the whole name
		"octo/b_d-s-2222":           false, // "." and "_" are text, not a pattern
		"octo/b%d":                  false,
		"octo/b.d":                  true,
		"octo/":                     false, // octo/-s-1111 has nothing before its start ID
		"octo/-s-1111":              true,  // the whole name
		"octo/-s-2222":              false,
		"rev/builder-a-s-1111":      false, // another owner
		"octo/builder-a-s-" + "123": false, // too short: a whole name nobody claimed
	} {
		got, err := db.AgentClaimed(ctx, "acme/app", agent)
		if err != nil || got != want {
			t.Errorf("claimed %q: %v %v, want %v", agent, got, err, want)
		}
	}
}

// A claim's key nonce (#520) is saved and read back, and KeyClaimed finds
// a key's claims in a repository under any name: only claim_granted, only
// that repository, never by an empty nonce, and older claims (no nonce)
// never match.
// RepoClaimed: any claim in the repository still kept (older than the 30
// days the log restores into memory), any case of its name; other kinds
// and other repositories don't count.
func TestRepoClaimed(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := db.AddEvents(ctx, []events.Event{
		{At: now.Add(-100 * 24 * time.Hour), Repo: "Acme/Old", Kind: events.ClaimGranted, Agent: "octo/b1", Task: "#1"},
		{At: now, Repo: "acme/asked", Kind: events.TaskAsked, Agent: "octo/b2", Detail: "no_free_task"},
		{At: now, Repo: "acme/released", Kind: events.ClaimReleased, Agent: "octo/b3", Task: "#2"},
	}, now); err != nil {
		t.Fatal(err)
	}
	for repo, want := range map[string]bool{"acme/old": true, " ACME/OLD ": true, "acme/asked": false, "acme/released": false, "acme/none": false} {
		got, err := db.RepoClaimed(ctx, repo)
		if err != nil || got != want {
			t.Errorf("%q claimed: %v %v, want %v", repo, got, err, want)
		}
	}
}

// RepoHasEvents: any event of the repository still kept, of any kind and
// age, any case of its name; other repositories don't count.
func TestRepoHasEvents(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := db.AddEvents(ctx, []events.Event{
		{At: now.Add(-100 * 24 * time.Hour), Repo: "Acme/Old", Kind: events.MergeCheck, PR: 3, Detail: "passing"},
		{At: now, Repo: "acme/asked", Kind: events.TaskAsked, Agent: "octo/b2", Detail: "no_free_task"},
	}, now); err != nil {
		t.Fatal(err)
	}
	for repo, want := range map[string]bool{"acme/old": true, " ACME/OLD ": true, "acme/asked": true, "acme/none": false, "acme/ol": false} {
		got, err := db.RepoHasEvents(ctx, repo)
		if err != nil || got != want {
			t.Errorf("%q has events: %v %v, want %v", repo, got, err, want)
		}
	}
}

// AccountClaimed finds a claim made by an account (its maker), in that
// repository only, whatever the case of the repository's name.
func TestAccountClaimed(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := db.AddEvents(ctx, []events.Event{
		{At: now.Add(-100 * 24 * time.Hour), Repo: "Acme/App", Kind: events.ClaimGranted, Agent: "octo/b1", Task: "#5", MakerID: 7, Maker: "octo"},
		{At: now, Repo: "acme/app", Kind: events.ClaimReleased, Agent: "hubot/b2", Task: "#5", MakerID: 8, Maker: "hubot"},
		{At: now, Repo: "acme/other", Kind: events.ClaimGranted, Agent: "mona/b3", Task: "#5", MakerID: 9, Maker: "mona"},
		{At: now, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "old/b4", Task: "#6"},
	}, now); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		repo string
		id   int64
		want bool
	}{
		{"acme/app", 7, true},
		{" ACME/APP ", 7, true},
		{"acme/app", 8, false}, // released, never granted
		{"acme/app", 9, false}, // another repository
		{"acme/other", 9, true},
		{"acme/app", 0, false}, // no maker kept
		{"acme/app", -1, false},
		{"acme/ap", 7, false},
	} {
		got, err := db.AccountClaimed(ctx, c.repo, c.id)
		if err != nil || got != c.want {
			t.Errorf("account %d claimed in %q: %v %v, want %v", c.id, c.repo, got, err, c.want)
		}
	}
}

// AccountClaimed reads the events_claim_maker index, in the generic plan
// a reused prepared statement gets: with sequential scans discouraged, the
// plan names that index and has no sequential scan on events.
func TestAccountClaimedUsesIndex(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	conn, err := db.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	var version int
	if err := conn.QueryRow(ctx, "SELECT current_setting('server_version_num')::int").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version < 160000 {
		t.Skipf("EXPLAIN (GENERIC_PLAN) needs PostgreSQL 16 or later; the test server is %d", version)
	}
	res, err := conn.Conn().PgConn().Exec(ctx, "SET enable_seqscan = off; EXPLAIN (GENERIC_PLAN) "+accountClaimedSQL+"; RESET enable_seqscan").ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	var plan []string
	for _, r := range res {
		for _, row := range r.Rows {
			plan = append(plan, string(row[0]))
		}
	}
	text := strings.Join(plan, "\n")
	if strings.Contains(text, "Seq Scan on events") || !strings.Contains(text, "events_claim_maker") {
		t.Fatalf("plan doesn't use events_claim_maker:\n%s", text)
	}
}

func TestKeyClaimed(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := db.AddEvents(ctx, []events.Event{
		{At: now, Repo: "Acme/App", Kind: events.ClaimGranted, Agent: "octo/builder-1", Task: "#5", Holder: "n1"},
		{At: now, Repo: "acme/app", Kind: events.ClaimReleased, Agent: "octo/builder-2", Task: "#5", Holder: "n2"},
		{At: now, Repo: "acme/other", Kind: events.ClaimGranted, Agent: "octo/builder-3", Task: "#5", Holder: "n3"},
		{At: now, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/old", Task: "#6"},
	}, now); err != nil {
		t.Fatal(err)
	}
	for nonce, want := range map[string]bool{"n1": true, "N1": false, "n2": false, "n3": false, "": false, " ": false, "nope": false} {
		got, err := db.KeyClaimed(ctx, "acme/APP", nonce)
		if err != nil || got != want {
			t.Errorf("key %q claimed: %v %v, want %v", nonce, got, err, want)
		}
	}
	got, err := db.TaskClaims(ctx, "acme/app", []string{"#5"}, 10)
	if err != nil || len(got) != 1 || got[0].Holder != "n1" {
		t.Fatalf("task claims: %+v %v", got, err)
	}
	recent, err := db.RecentEvents(ctx, 10, 100, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range recent {
		if e.Agent == "octo/builder-1" && e.Holder != "n1" {
			t.Errorf("recent event lost its key: %+v", e)
		}
	}
}

// Connector accounts and the server-wide access key are keys too (#1633):
// their claims record "account:<id>" and "shared" as holder, and claims
// saved before that (no holder) match by maker.
func TestKeyClaimedAccountsAndShared(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := db.AddEvents(ctx, []events.Event{
		{At: now, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-1", Task: "#5", Holder: "account:7", MakerID: 7},
		{At: now, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "old/builder", Task: "#6", MakerID: 8},               // before #1633
		{At: now, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "key/builder", Task: "#7", Holder: "n1", MakerID: 9}, // a key account 9 made
		{At: now, Repo: "acme/shared", Kind: events.ClaimGranted, Agent: "builder", Task: "#5", Holder: "shared"},
		{At: now, Repo: "acme/oldshared", Kind: events.ClaimGranted, Agent: "builder", Task: "#5"},                 // before #1633
		{At: now, Repo: "acme/big", Kind: events.ClaimGranted, Agent: "big/builder", Task: "#5", MakerID: 1 << 33}, // before #1633, an ID above 2^31
		{At: now, Repo: "acme/app", Kind: events.ClaimReleased, Agent: "octo/builder-2", Task: "#5", Holder: "account:10", MakerID: 10},
	}, now); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		repo, key string
		want      bool
	}{
		{"acme/app", "account:7", true},
		{"ACME/app", "account:8", true},   // an old claim with that maker
		{"acme/app", "account:9", false},  // only a key it made claimed
		{"acme/app", "account:10", false}, // released, never granted
		{"acme/app", "account:0", false},
		{"acme/app", "account:x", false},
		{"acme/other", "account:7", false},
		{"acme/app", "shared", false},
		{"acme/shared", "shared", true},
		{"acme/oldshared", "shared", true}, // an old claim with no maker
		{"acme/oldshared", "account:7", false},
		{"acme/big", "account:8589934592", true},
		{"acme/big", "account:8589934593", false},
	} {
		got, err := db.KeyClaimed(ctx, c.repo, c.key)
		if err != nil || got != c.want {
			t.Errorf("%s in %s claimed: %v %v, want %v", c.key, c.repo, got, err, c.want)
		}
	}
}

// An agent asking under exactly the name it claimed with is found, even
// with a capital letter outside ASCII, which PostgreSQL's lower() leaves as
// it is under a C character type (PR #451 review): the name is lowered by
// the database on both sides, never by Go on one side only.
func TestAgentClaimedKeepsCase(t *testing.T) {
	t.Parallel()

	for _, c := range []struct{ kind, options string }{
		{"default", ""},
		{"C character type", "TEMPLATE template0 ENCODING 'UTF8' LC_COLLATE 'C' LC_CTYPE 'C'"},
		// ICU lowers "İ" to two characters ("i" and a combining dot), so
		// lower() changes the name's length (#451's review).
		{"ICU", "TEMPLATE template0 ENCODING 'UTF8' LOCALE_PROVIDER icu ICU_LOCALE 'und' LOCALE 'C.UTF-8'"},
	} {
		t.Run(c.kind, func(t *testing.T) {
			if c.kind == "ICU" {
				needICU(t)
			}
			db := testDBWith(t, c.options)
			ctx := context.Background()
			now := time.Now().UTC().Truncate(time.Microsecond)
			if err := db.AddEvents(ctx, []events.Event{
				{At: now, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/Éric-builder", Task: "#5"},
				{At: now, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/Ödön-s-1111", Task: "#6"},
				{At: now, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/İbuilder-s-1111", Task: "#7"},
			}, now); err != nil {
				t.Fatal(err)
			}
			for _, agent := range []string{
				"octo/Éric-builder",        // identical
				" octo/Éric-builder ",      // trimmed
				"octo/Éric-builder-s-2222", // with a start ID now
				"octo/Éric-builder-S-ABCD",
				"OCTO/Éric-BUILDER",    // ASCII letters in another case
				"octo/Ödön-s-1111",     // identical, start ID and all
				"octo/Ödön",            // without it
				"octo/Ödön-s-2222",     // another start ID
				"octo/İbuilder-s-1111", // identical, with a letter ICU lowers to two
				"octo/İbuilder-s-2222", // another start ID
				"octo/İbuilder",        // without it
			} {
				if got, err := db.AgentClaimed(ctx, "acme/app", agent); err != nil || !got {
					t.Errorf("claimed %q: %v %v, want true", agent, got, err)
				}
			}
			for _, agent := range []string{"octo/Eric-builder", "octo/Ödön-x", "octo/Éric", "octo/İbuilder-x", "octo/İbuild"} {
				if got, err := db.AgentClaimed(ctx, "acme/app", agent); err != nil || got {
					t.Errorf("claimed %q: %v %v, want false", agent, got, err)
				}
			}
		})
	}
}

// #1634: claim events keep their paths; ClaimsActive reads the claims
// active in a window, with their paths, and leaves out those that ended
// before it, those granted after it, and other repositories'.
func TestClaimsActive(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	from := now.Add(-3 * time.Hour)
	evs := []events.Event{
		// Ended before the window: left out.
		{At: now.Add(-6 * time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "old", Task: "#1", Paths: "a.go"},
		{At: now.Add(-5 * time.Hour), Repo: "acme/app", Kind: events.ClaimDone, Agent: "OLD ", Task: "#1"},
		// Ended in the window: in.
		{At: now.Add(-4 * time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "mid", Task: "#2", MakerID: 5, Maker: "rev", Paths: "web/\nb.go"},
		{At: now.Add(-2 * time.Hour), Repo: "acme/app", Kind: events.ClaimReleased, Agent: "mid", Task: "#2"},
		// Held now, saved without paths (as before #1634): every file.
		{At: now.Add(-time.Hour), Repo: "Acme/App", Kind: events.ClaimGranted, Agent: "new", Task: "#3"},
		// Another task's end and another repository: no effect.
		{At: now.Add(-6 * time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "keep", Task: "#4", Paths: "c.go"},
		{At: now.Add(-5 * time.Hour), Repo: "acme/app", Kind: events.ClaimReleased, Agent: "keep", Task: "#5"},
		{At: now.Add(-time.Hour), Repo: "acme/other", Kind: events.ClaimGranted, Agent: "x", Task: "#3", Paths: "a.go"},
		// Granted after the window: left out.
		{At: now.Add(time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "later", Task: "#6", Paths: "a.go"},
	}
	if err := db.AddEvents(ctx, evs, now); err != nil {
		t.Fatal(err)
	}
	got, err := db.ClaimsActive(ctx, "acme/APP", from, now, nil, 10, 100)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range got {
		names = append(names, e.Agent+" "+strings.ReplaceAll(string(e.Paths), "\n", ","))
	}
	if want := []string{"new **", "mid web/,b.go", "keep c.go"}; !slices.Equal(names, want) {
		t.Fatalf("claims active: %q, want %q", names, want)
	}
	if got[1].MakerID != 5 || got[1].Maker != "rev" {
		t.Fatalf("maker not kept: %+v", got[1])
	}
	if got, err := db.ClaimsActive(ctx, "acme/app", from, now, nil, 1, 100); err != nil || len(got) != 1 || got[0].Agent != "new" {
		t.Fatalf("capped at 1: %+v %v", got, err)
	}
	// keep filters before the cap: the one kept is past the first.
	onC := func(e events.Event) bool { return strings.Contains(string(e.Paths), "c.go") }
	if got, err := db.ClaimsActive(ctx, "acme/app", from, now, onC, 1, 100); err != nil || len(got) != 1 || got[0].Agent != "keep" {
		t.Fatalf("kept, capped at 1: %+v %v", got, err)
	}
	// Other kinds keep no paths.
	var paths []string
	if err := db.pool.QueryRow(ctx, `SELECT paths FROM events WHERE kind = 'claim_released' AND agent = 'mid'`).Scan(&paths); err != nil || len(paths) != 0 {
		t.Fatalf("an end event's paths: %q %v", paths, err)
	}
}

// #1634: ClaimsActive reads in pages, so the claims keep leaves out don't
// count toward limit, and past scan claims read it is ErrTooManyClaims.
func TestClaimsActivePages(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	n := claimsPage + 20
	evs := make([]events.Event, 0, n+1)
	// The one on a.go is the oldest, so it's on the second page; the
	// others share one time, so paging must go by ID too.
	evs = append(evs, events.Event{At: now.Add(-2 * time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "a", Task: "#1", Paths: "a.go"})
	for i := range n {
		evs = append(evs, events.Event{At: now.Add(-time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: fmt.Sprintf("b%d", i), Task: fmt.Sprintf("#%d", 10+i), Paths: "b.go"})
	}
	if err := db.AddEvents(ctx, evs, now); err != nil {
		t.Fatal(err)
	}
	from := now.Add(-3 * time.Hour)
	onA := func(e events.Event) bool { return e.Paths == "a.go" }
	got, err := db.ClaimsActive(ctx, "acme/app", from, now, onA, 1, 10*claimsPage)
	if err != nil || len(got) != 1 || got[0].Agent != "a" {
		t.Fatalf("the claim on a.go past the first page: %+v %v", got, err)
	}
	all, err := db.ClaimsActive(ctx, "acme/app", from, now, nil, 10*claimsPage, 10*claimsPage)
	if err != nil || len(all) != n+1 {
		t.Fatalf("every claim read once: %d %v", len(all), err)
	}
	seen := map[string]bool{}
	for _, e := range all {
		if seen[e.Agent] {
			t.Fatalf("%s read twice", e.Agent)
		}
		seen[e.Agent] = true
	}
	if _, err := db.ClaimsActive(ctx, "acme/app", from, now, onA, 1, claimsPage); !errors.Is(err, events.ErrTooManyClaims) {
		t.Fatalf("past scan: %v, want ErrTooManyClaims", err)
	}
}

func TestTaskClaimsKeepTheMaker(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	evs := []events.Event{
		{At: now, Repo: "Acme/App", Kind: events.ClaimGranted, Agent: "b1", Task: "#12", MakerID: 42, Maker: "alice"},
		{At: now, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "b2", Task: "Fix-Login"},
		{At: now, Repo: "acme/app", Kind: events.ClaimReleased, Agent: "b1", Task: "#12", MakerID: 42, Maker: "alice"},
		{At: now, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "b3", Task: "#13", MakerID: 7, Maker: "bob"},
		{At: now, Repo: "acme/other", Kind: events.ClaimGranted, Agent: "b4", Task: "#12", MakerID: 9, Maker: "carol"},
	}
	if err := db.AddEvents(ctx, evs, now); err != nil {
		t.Fatal(err)
	}
	got, err := db.TaskClaims(ctx, "acme/APP", []string{"#12", "fix-login", " "}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("claims: %+v", got)
	}
	var alice bool
	for _, e := range got {
		if e.Task == "#12" {
			alice = e.MakerID == 42 && e.Maker == "alice"
		}
	}
	if !alice {
		t.Fatalf("maker not kept: %+v", got)
	}
	if got, err := db.TaskClaims(ctx, "acme/app", nil, 10); err != nil || got != nil {
		t.Fatalf("no tasks: %v, %v", got, err)
	}
	// Read back with their paths (#2055), as ClaimsActive does: a claim
	// saved without paths covers every file.
	paths := []events.Event{
		{At: now, Repo: "acme/paths", Kind: events.ClaimGranted, Agent: "p1", Task: "#20", Paths: "web/\nb.go"},
		{At: now, Repo: "acme/paths", Kind: events.ClaimGranted, Agent: "p2", Task: "#21"},
	}
	if err := db.AddEvents(ctx, paths, now); err != nil {
		t.Fatal(err)
	}
	withPaths, err := db.TaskClaims(ctx, "acme/paths", []string{"#20", "#21"}, 10)
	if err != nil || len(withPaths) != 2 {
		t.Fatalf("claims with paths: %+v, %v", withPaths, err)
	}
	for _, e := range withPaths {
		if want := map[string]events.PathList{"#20": "web/\nb.go", "#21": events.AllPaths}[e.Task]; e.Paths != want {
			t.Errorf("%s: paths %q, want %q", e.Task, e.Paths, want)
		}
	}
	recent, err := db.RecentEvents(ctx, 10, 100, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range recent {
		if e.Agent == "b3" && (e.MakerID != 7 || e.Maker != "bob") {
			t.Fatalf("recent events lost the maker: %+v", e)
		}
	}
}
