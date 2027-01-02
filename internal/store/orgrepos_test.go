package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/testdb"
)

// #1569: repositories are capped per organization: at the cap a new one is
// refused naming only its organization; one already recorded is never
// refused; an override wins both ways; a lowered cap keeps what is there;
// freeing one makes room.
func TestOrgReposCap(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	db.SetOrgLimits(orglimits.From(config.OrgLimits{Repositories: capOf(3),
		Orgs: map[string]config.OrgCaps{"Big": {Repositories: capOf(5)}, "tiny": {Repositories: capOf(1)}}}))
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Microsecond)
	take := func(repo string) error {
		taken, err := db.TakeOnRepo(ctx, repo, now, false)
		if err == nil && !taken {
			return fmt.Errorf("%s: no error, but not taken", repo)
		}
		return err
	}
	for _, r := range []string{"acme/one", "Acme/two", "acme/three", "other/x"} {
		if err := take(r); err != nil {
			t.Fatalf("below the cap, %s: %v", r, err)
		}
	}
	// Taken again (any case): recorded, never refused, counted once.
	if err := take("ACME/One"); err != nil {
		t.Fatalf("again: %v", err)
	}
	err := take("Acme/four")
	fe := fullOf(err)
	if fe == nil || fe.Org != "Acme" || fe.Kind != orglimits.Repositories || fe.Cap != 3 {
		t.Fatalf("at the cap: %v", err)
	}
	want := "Acme already has 3 repositories on this server, the most it allows. Turn Mergepace off on one you no longer use, or ask whoever runs this server for more."
	if msg := fe.Error(); msg != want || strings.Contains(msg, "other") {
		t.Fatalf("refusal: %q", msg)
	}
	// Checking only records nothing, and says whether it holds a place.
	if held, err := db.CheckRepoAt(ctx, "acme/one", now); err != nil || !held {
		t.Fatalf("check, recorded: %v %v", held, err)
	}
	if _, err := db.CheckRepoAt(ctx, "acme/four", now); fullOf(err) == nil || fullOf(err).Org != "acme" {
		t.Fatalf("check at the cap: %v", err)
	}
	if held, err := db.CheckRepoAt(ctx, "other/z", now); err != nil || held {
		t.Fatalf("check with room: %v %v", held, err)
	}
	// Another organization isn't held by acme's count.
	if err := take("other/y"); err != nil {
		t.Fatalf("another organization: %v", err)
	}

	// An override wins both ways.
	for i := range 5 {
		if err := take(fmt.Sprintf("big/r%d", i)); err != nil {
			t.Fatalf("big, repository %d of 5: %v", i+1, err)
		}
	}
	if fe := fullOf(take("big/r5")); fe == nil || fe.Cap != 5 {
		t.Fatalf("big at its 5: %v", fe)
	}
	if err := take("tiny/r"); err != nil {
		t.Fatal(err)
	}
	if fe := fullOf(take("tiny/s")); fe == nil || fe.Cap != 1 || fe.Org != "tiny" {
		t.Fatalf("tiny at its 1: %v", fe)
	}

	// "Stop using Mergepace" frees a place.
	if err := db.FreeRepo(ctx, "ACME/two", now); err != nil {
		t.Fatal(err)
	}
	if err := take("acme/four"); err != nil {
		t.Fatalf("after freeing one: %v", err)
	}
	if err := db.FreeRepo(ctx, "acme/never", now); err != nil {
		t.Fatalf("freeing one not recorded: %v", err)
	}

	// A lowered cap keeps the repositories there and refuses more.
	db.SetOrgLimits(orglimits.From(config.OrgLimits{Repositories: capOf(1)}))
	for _, r := range []string{"acme/one", "acme/three", "acme/four"} {
		if err := take(r); err != nil {
			t.Fatalf("lowered, %s already recorded: %v", r, err)
		}
	}
	if fe := fullOf(take("acme/five")); fe == nil || fe.Cap != 1 {
		t.Fatalf("lowered: %v", fe)
	}

	if err := take("noslash"); err == nil || fullOf(err) != nil {
		t.Fatalf("not owner/name: %v", err)
	}
}

// #1569: two server copies adding an organization's 500th repository at
// once add one.
func TestOrgReposCapTwoCopies(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	one, two := openTest(t, url), openTest(t, url)
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Microsecond)
	// The default cap: 500.
	for i := range 499 {
		if _, err := one.TakeOnRepo(ctx, fmt.Sprintf("fabrikam/r%d", i), now, false); err != nil {
			t.Fatal(err)
		}
	}
	const racers = 16
	errs := make(chan error, racers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range racers {
		db := one
		if i%2 == 1 {
			db = two
		}
		repo := fmt.Sprintf("FABRIKAM/x%d", i)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := db.TakeOnRepo(ctx, repo, now, i%4 < 2)
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	added := 0
	for err := range errs {
		switch fe := fullOf(err); {
		case err == nil:
			added++
		case fe == nil:
			t.Fatalf("not a refusal: %v", err)
		case fe.Cap != 500 || !strings.HasPrefix(fe.Error(), "FABRIKAM already has 500 repositories"):
			t.Fatalf("refusal: %v", fe)
		}
	}
	if added != 1 {
		t.Fatalf("%d repositories added at once with room for one", added)
	}
	// Freeing one lets the 500th in again.
	if err := one.FreeRepo(ctx, "fabrikam/r0", now); err != nil {
		t.Fatal(err)
	}
	if _, err := two.TakeOnRepo(ctx, "fabrikam/again", now, false); err != nil {
		t.Fatalf("the 500th after one was turned off: %v", err)
	}
}

// #1569: a delivery takes its repository on like any other use, but one
// "Stop using Mergepace" freed isn't taken back by a delivery (refused only
// when its organization is full); using Mergepace there takes it back.
// Removing the app drops repositories in one go.
func TestOrgReposDeliveries(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	db.SetOrgLimits(orglimits.From(config.OrgLimits{Repositories: capOf(2)}))
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Microsecond)
	if taken, err := db.TakeOnRepo(ctx, "acme/one", now, true); err != nil || !taken {
		t.Fatalf("a delivery: %v %v", taken, err)
	}
	if err := db.FreeRepo(ctx, "acme/one", now); err != nil {
		t.Fatal(err)
	}
	if taken, err := db.TakeOnRepo(ctx, "acme/one", now, true); err != nil || taken {
		t.Fatalf("a delivery after Stop using: %v %v", taken, err)
	}
	if held, err := db.CheckRepoAt(ctx, "acme/one", now); err != nil || held {
		t.Fatalf("freed, check: %v %v", held, err)
	}
	for _, r := range []string{"acme/two", "acme/three"} {
		if _, err := db.TakeOnRepo(ctx, r, now, false); err != nil {
			t.Fatal(err)
		}
	}
	// Full: a delivery for the freed one is refused, using it too.
	if _, err := db.TakeOnRepo(ctx, "acme/one", now, true); fullOf(err) == nil {
		t.Fatalf("freed, full, a delivery: %v", err)
	}
	if _, err := db.TakeOnRepo(ctx, "acme/one", now, false); fullOf(err) == nil {
		t.Fatalf("freed, full, used: %v", err)
	}
	if err := db.DropRepos(ctx, []string{"ACME/two", "acme/never"}); err != nil {
		t.Fatal(err)
	}
	if taken, err := db.TakeOnRepo(ctx, "acme/one", now, false); err != nil || !taken {
		t.Fatalf("used again with room: %v %v", taken, err)
	}
	got, err := db.TakenRepos(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "acme/three,acme/one" && strings.Join(got, ",") != "acme/one,acme/three" {
		t.Fatalf("taken: %v", got)
	}
	if got, err := db.TakenRepos(ctx, 1); err != nil || len(got) != 1 {
		t.Fatalf("taken, at most 1: %v %v", got, err)
	}
}

// #1569: a rename keeps the repository's place (or its freed mark) under
// its new name; a transfer to another organization frees the old one.
func TestOrgReposMove(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	db.SetOrgLimits(orglimits.From(config.OrgLimits{Repositories: capOf(2)}))
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Microsecond)
	for _, r := range []string{"acme/one", "acme/two", "beta/x", "beta/y"} {
		if _, err := db.TakeOnRepo(ctx, r, now, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.MoveRepo(ctx, "Acme/one", "acme/uno"); err != nil {
		t.Fatal(err)
	}
	if held, err := db.CheckRepoAt(ctx, "acme/uno", now); err != nil || !held {
		t.Fatalf("renamed: %v %v", held, err)
	}
	if _, err := db.CheckRepoAt(ctx, "acme/one", now); fullOf(err) == nil {
		t.Fatalf("the old name holds no place and acme is still full: %v", err)
	}
	// Freed, then renamed: still freed.
	if err := db.FreeRepo(ctx, "acme/two", now); err != nil {
		t.Fatal(err)
	}
	if err := db.MoveRepo(ctx, "acme/two", "acme/dos"); err != nil {
		t.Fatal(err)
	}
	if taken, err := db.TakeOnRepo(ctx, "acme/dos", now, true); err != nil || taken {
		t.Fatalf("freed and renamed, a delivery: %v %v", taken, err)
	}
	// Transferred to a full organization: the old place is freed, and the
	// new name is counted against beta's cap.
	if err := db.MoveRepo(ctx, "acme/uno", "beta/uno"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.TakeOnRepo(ctx, "beta/uno", now, false); fullOf(err) == nil {
		t.Fatalf("transferred into a full organization: %v", err)
	}
	for _, r := range []string{"acme/a", "acme/b"} {
		if _, err := db.TakeOnRepo(ctx, r, now, false); err != nil {
			t.Fatalf("acme after the transfer, %s: %v", r, err)
		}
	}
}

// #1569: the upgrade takes on every repository already in use (settings,
// keys not cancelled, launchers, recent agent pull requests), so none is
// refused after it, and leaves out cancelled keys and names marked gone.
func TestOrgReposBackfill(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx, now := context.Background(), time.Now().UTC()
	for _, q := range []string{
		`INSERT INTO repo_settings (repo, settings, updated_at) VALUES ('acme/settings', '{}', now())`,
		`INSERT INTO repo_settings (repo, settings, updated_at, repo_id) VALUES ('acme/gone', '{}', now(), '-')`,
		`INSERT INTO agent_tokens (nonce, repo, issued, expires) VALUES ('n1', 'Acme/Key', now(), now() + interval '1 day')`,
		`INSERT INTO agent_tokens (nonce, repo, issued, expires, cancelled) VALUES ('n2', 'acme/cancelled', now(), now() + interval '1 day', now())`,
		`INSERT INTO agent_tokens (nonce, repo, issued, expires, repos) VALUES ('n3', '', now(), now() + interval '1 day', '{acme/worker,beta/worker}')`,
		`INSERT INTO launchers (id, repo, kind, role, url, secret, created) VALUES ('l1', 'acme/launcher', 'webhook', 'builder', 'https://x', '\x00', now())`,
		`INSERT INTO stats_pulls (repo, pr, opened, computed_at) VALUES ('acme/checks', 1, now(), now())`,
		`INSERT INTO stats_pulls (repo, pr, opened, computed_at) VALUES ('acme/old', 1, now() - interval '200 days', now())`,
	} {
		if _, err := db.pool.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	sql, err := migrations.ReadFile("migrations/0054_org_repos.sql")
	if err != nil {
		t.Fatal(err)
	}
	ran := false
	for _, stmt := range splitSQL(string(sql)) {
		if strings.Contains(stmt, "INSERT INTO org_repos") {
			if _, err := db.pool.Exec(ctx, stmt); err != nil {
				t.Fatal(err)
			}
			ran = true
		}
	}
	if !ran {
		t.Fatal("no backfill in the migration")
	}
	got, err := db.TakenRepos(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, r := range got {
		have[r] = true
	}
	for _, r := range []string{"acme/settings", "acme/key", "acme/worker", "beta/worker", "acme/launcher", "acme/checks"} {
		if !have[r] {
			t.Errorf("%s in use but not taken on: %v", r, got)
		}
	}
	for _, r := range []string{"acme/gone", "acme/cancelled", "acme/old"} {
		if have[r] {
			t.Errorf("%s taken on: %v", r, got)
		}
	}
	// Above any cap, they are all served.
	db.SetOrgLimits(orglimits.From(config.OrgLimits{Repositories: capOf(1)}))
	if taken, err := db.TakeOnRepo(ctx, "acme/key", now, true); err != nil || !taken {
		t.Fatalf("backfilled, above the cap: %v %v", taken, err)
	}
}

// #2074: the keys are sorted, so overlapping drops lock rows in one order.
func TestOrgRepoKeysSorted(t *testing.T) {
	t.Parallel()
	got := orgRepoKeys([]string{"b/x", "A/y", "a/y", "c/z", "nope", "a/b"})
	if strings.Join(got, ",") != "a/b,a/y,b/x,c/z" {
		t.Fatalf("keys: %v", got)
	}
}

// A move to another organization queues the recheck of the repository's
// open pull requests under its new name, in the move's transaction, and
// tells this copy at once; a rename within its organization changes no
// rules and queues none (#219).
func TestMoveRepoQueuesRecheckOnTransfer(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	var kicks atomicCount
	db.OnRechecks(kicks.add)
	if _, err := db.TakeOnRepo(ctx, "acme/app", time.Now(), false); err != nil {
		t.Fatal(err)
	}
	if err := db.MoveRepo(ctx, "acme/app", "acme/app2"); err != nil {
		t.Fatal(err)
	}
	if q := pendingRechecks(t, db); len(q) != 0 || kicks.take() != 0 {
		t.Fatalf("a rename queued %q", q)
	}
	if err := db.MoveRepoOwned(ctx, "acme/app2", "Beta/app2", 7); err != nil {
		t.Fatal(err)
	}
	v, err := db.SettingsVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if q := pendingRechecks(t, db); !slices.Equal(q, []string{fmt.Sprintf("repo name:beta/app2 Beta/app2@%d", v)}) {
		t.Errorf("rechecks = %q", q)
	}
	if n := kicks.take(); n != 1 {
		t.Errorf("%d kicks, want 1", n)
	}
	// A repository Mergepace holds no place for is rechecked too: its
	// pull requests may have been decided under the old rules.
	if err := db.MoveRepo(ctx, "gamma/x", "delta/x"); err != nil {
		t.Fatal(err)
	}
	if q := pendingRechecks(t, db); len(q) != 2 {
		t.Errorf("rechecks = %q, want 2", q)
	}
}

// #2006: a repository replaced by a new one under the same name keeps the
// old one's saved settings, so no owner is recorded for the new one, and
// the answer says so: a row of an earlier repository holds the name, not
// another owner. Another owner recorded, and a name not taken on, are told
// apart from it; nothing is recorded in either.
func TestFillRepoOwnerWhy(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Microsecond)
	for _, r := range []string{"acme/app", "octo/a", "octo/b"} {
		if _, err := db.TakeOnRepo(ctx, r, now, false); err != nil {
			t.Fatal(err)
		}
	}
	// acme/app's settings are the old repository's (ID 11); the one under
	// the name now is ID 12.
	if _, err := db.pool.Exec(ctx, `INSERT INTO repo_settings (repo, settings, updated_at, host, repo_id)
		VALUES ('Acme/app', '{"repo":"Acme/app"}', now(), 'github.com', '11')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO agent_tokens (nonce, repo, made_by, issued, expires, host, repo_id)
		VALUES ('n1', 'acme/app', 'ana', now(), now() + interval '1 day', 'github.com', '11')`); err != nil {
		t.Fatal(err)
	}
	if o, err := db.FillRepoOwner(ctx, "octo/a", "github.com", "20", 7); err != nil || o != 7 {
		t.Fatalf("octo/a: %d %v", o, err)
	}
	for _, c := range []struct {
		repo, id string
		owner    int64
		want     OwnerFill
	}{
		{"acme/app", "12", 5, OwnerFill{Taken: true, Earlier: []string{"settings", "access key"}}},
		{"octo/a", "20", 9, OwnerFill{Owner: 7, Taken: true, OtherOwner: true}},
		{"octo/b", "21", 9, OwnerFill{Taken: true, OtherOwner: true}},
		{"acme/new", "30", 5, OwnerFill{}},
	} {
		got, err := db.FillRepoOwnerWhy(ctx, c.repo, "github.com", c.id, c.owner)
		if err != nil || got.Owner != c.want.Owner || got.Taken != c.want.Taken || got.OtherOwner != c.want.OtherOwner || !slices.Equal(got.Earlier, c.want.Earlier) {
			t.Errorf("%s by %d: %+v %v; want %+v", c.repo, c.owner, got, err, c.want)
		}
	}
	if o := mustOwners(t, db, "acme"); len(o.IDs) != 0 || !o.Unrecorded {
		t.Errorf("acme: %+v, want nothing recorded while the old repository's rows hold the name", o)
	}
	// The same repository as the rows: recorded.
	if got, err := db.FillRepoOwnerWhy(ctx, "acme/app", "github.com", "11", 5); err != nil || got.Owner != 5 || len(got.Earlier) != 0 {
		t.Errorf("the rows' own repository: %+v %v", got, err)
	}
}
