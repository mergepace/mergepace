package store

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/usage"
)

// Projects of acme's organization (github.com:1) for the level key tests.
const (
	projectOne = "0192f0a0-0000-7000-8000-000000000001"
	projectTwo = "0192f0a0-0000-7000-8000-000000000002"
)

// addProjects makes projectOne and projectTwo and puts repository
// github.com:7, named name, in in.
func addProjects(t *testing.T, db *DB, in, name string) {
	t.Helper()
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `INSERT INTO projects (id, host, owner_id, name) VALUES ($1, 'github.com', '1', 'One'), ($2, 'github.com', '1', 'Two')`,
		projectOne, projectTwo); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO project_repos (host, repo_id, project_id, repo_name) VALUES ('github.com', '7', $1, $2)`, in, name); err != nil {
		t.Fatal(err)
	}
}

// sharedCounted is what each budget of chain counts now, in its order.
func sharedCounted(t *testing.T, db *DB, chain ReserveChain) []int64 {
	t.Helper()
	states, err := db.BudgetStates(context.Background(), chain)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]int64, len(states))
	for i, s := range states {
		out[i] = s.Counted
	}
	return out
}

// TestReservationCountsAfterRenames: a reservation open while its
// repository, then its organization, is renamed still counts in the
// organization's budget (#2825). A project holds no budget (#327): a
// workspace budget's renames are tested with migration 0212's data.
func TestReservationCountsAfterRenames(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	addProjects(t, db, projectOne, "acme/app")
	budgets := []ReserveBudget{repoBudget(10000), orgBudget(10000)}
	if r := reserveIn(t, db, ReserveChain{Repo: "acme/app", Budgets: budgets, Now: now},
		ReserveItem{StartID: "s-r1", Kind: usage.ReserveTask, Tier: "strong", HighEnd: 300}); r.Held {
		t.Fatalf("held: %+v", r.Hold)
	}
	var org, project, repo string
	if err := db.pool.QueryRow(ctx, `SELECT org_key, project_key, repo_key FROM usage_reservations WHERE start_id = 's-r1'`).Scan(&org, &project, &repo); err != nil {
		t.Fatal(err)
	}
	if org != "github.com:1" || project != "" || repo != "github.com:7" {
		t.Fatalf("keys %q %q %q, want the chain's levels", org, project, repo)
	}

	shared := func(name string) []int64 {
		return sharedCounted(t, db, ReserveChain{Repo: name, Budgets: []ReserveBudget{orgBudget(10000)}, Now: now})
	}
	// The repository is renamed (its project row follows, AddProjectRepo).
	if _, err := db.pool.Exec(ctx, `UPDATE project_repos SET repo_name = 'acme/web'`); err != nil {
		t.Fatal(err)
	}
	if got := shared("acme/web"); got[0] != 300 {
		t.Errorf("after the repository's rename: %v, want 300 in the organization's budget", got)
	}
	// Then the organization is renamed.
	if _, err := db.pool.Exec(ctx, `UPDATE project_repos SET repo_name = 'acme-labs/web'`); err != nil {
		t.Fatal(err)
	}
	if got := shared("acme-labs/web"); got[0] != 300 {
		t.Errorf("after the organization's rename: %v, want 300", got)
	}
	// Another organization that takes the old name doesn't count it.
	other := ReserveBudget{Level: BudgetLevel{Kind: BudgetOrg, Key: "github.com:2"},
		Budget: usage.ChainBudget{Level: "github.com:2", Budget: settings.Budget{Amount: 10000, Window: settings.WindowRolling, Hours: 5}}}
	if got := sharedCounted(t, db, ReserveChain{Repo: "acme/app", Budgets: []ReserveBudget{other}, Now: now}); got[0] != 0 {
		t.Errorf("an organization that took the old name counts %v, want 0", got)
	}
}

// TestReservationKeysFromStore: levels without a budget when the
// reservation is made get their keys from what the store has under the
// repository's name, so a budget set there later still counts the
// reservation after a rename; a name that matches two keys gets none and
// is matched by name.
func TestReservationKeysFromStore(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	addProjects(t, db, projectTwo, "acme/app")
	if _, err := db.pool.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '1', 'acme'), ('github.com', '3', 'dup'), ('github.com', '4', 'Dup')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO repo_settings (repo, settings, updated_at, host, repo_id) VALUES
		('dup/x', '{}', now(), 'github.com', '20'), ('dup/y', '{}', now(), 'github.com', '21')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO project_repos (host, repo_id, project_id, repo_name) VALUES ('github.com', '22', $1, 'dup/x')`, projectOne); err != nil {
		t.Fatal(err)
	}
	keys := func(repo string) levelKeys {
		t.Helper()
		tx, err := db.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		k, err := reservationKeys(ctx, tx, repo, nil)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	if got, want := keys("ACME/App"), (levelKeys{org: "github.com:1", project: projectTwo, repo: "github.com:7"}); got != want {
		t.Errorf("acme/app: %+v, want %+v", got, want)
	}
	// Two logins and two repositories match: nothing is guessed.
	if got := keys("dup/x"); got != (levelKeys{}) {
		t.Errorf("dup/x: %+v, want no keys", got)
	}
	if got, want := keys("dup/y"), (levelKeys{repo: "github.com:21"}); got != want {
		t.Errorf("dup/y: %+v, want %+v", got, want)
	}

	// Reserved with only the repository's budget, then renamed: the
	// organization's budget set later counts it.
	if r := reserveIn(t, db, ReserveChain{Repo: "acme/app", Budgets: []ReserveBudget{repoBudget(10000)}, Now: now},
		ReserveItem{StartID: "s-k1", Kind: usage.ReserveTask, HighEnd: 200}); r.Held {
		t.Fatalf("held: %+v", r.Hold)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE project_repos SET repo_name = 'acme-labs/web' WHERE repo_id = '7'`); err != nil {
		t.Fatal(err)
	}
	if got := sharedCounted(t, db, ReserveChain{Repo: "acme-labs/web", Budgets: []ReserveBudget{orgBudget(10000)}, Now: now}); got[0] != 200 {
		t.Errorf("after the renames: %v, want 200", got)
	}
}

// addRepo saves settings for repository id of github.com under name, as
// the code host's rename and transfer webhooks find it (RenameRepo).
func addRepo(t *testing.T, db *DB, name, id string) {
	t.Helper()
	if _, err := db.pool.Exec(context.Background(), `INSERT INTO repo_settings (repo, settings, updated_at, host, repo_id)
		VALUES (lower($1), jsonb_build_object('repo', $1::text), now(), 'github.com', $2)`, name, id); err != nil {
		t.Fatal(err)
	}
}

// repoBudgetOf is a budget of amount every 5 hours at repository id.
func repoBudgetOf(id string, amount int64) ReserveBudget {
	key := "github.com:" + id
	return ReserveBudget{Level: BudgetLevel{Kind: BudgetRepo, Key: key},
		Budget: usage.ChainBudget{Level: key, Budget: settings.Budget{Amount: amount, Window: settings.WindowRolling, Hours: 5}}}
}

// TestRepoBudgetAfterRename: a repository's own budget keeps its buckets
// under its key, and after a rename still counts its open reservations
// and earlier buckets; a report under the new name fills and releases
// the run's reservations made under the old one without counting its
// earlier reports again, and the run's start and launcher still give its
// tier; ending runs finds the old name's runs; a repository that takes
// the old name counts none of it.
func TestRepoBudgetAfterRename(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 19, 10, 3, 0, 0, time.UTC)
	addRepo(t, db, "acme/app", "7")
	addLauncher(t, db, "l-strong", "strong")
	if _, err := db.pool.Exec(ctx, `UPDATE launchers SET host = 'github.com', repo_id = '7'`); err != nil {
		t.Fatal(err)
	}
	addStart(t, db, "s-e1", "l-strong", "builder", "")
	addStart(t, db, "s-e2", "l-strong", "builder", "")
	c := &BudgetCount{Levels: []BudgetLevel{{Kind: BudgetRepo, Key: "github.com:7"}}}
	chain := func(name string) ReserveChain {
		return ReserveChain{Repo: name, Budgets: []ReserveBudget{repoBudgetOf("7", 10000)}, Now: at.Add(10 * time.Minute)}
	}
	for _, s := range []string{"s-e1", "s-e2"} {
		if r := reserveIn(t, db, chain("acme/app"), ReserveItem{StartID: s, Kind: usage.ReserveTask, Tier: "strong", HighEnd: 300}); r.Held {
			t.Fatalf("held: %+v", r.Hold)
		}
	}
	addCounted(t, db, budgetReport("n1", "s-e1", "snapshot", 100), at, c)
	if got, _ := bucketSum(t, db, BudgetRepo, "github.com:7"); got != 100 {
		t.Errorf("buckets under the repository's key: %v, want 100", got)
	}
	if got, _ := bucketSum(t, db, BudgetRepo, "acme/app"); got != 0 {
		t.Errorf("buckets under its name: %v, want none", got)
	}
	before := sharedCounted(t, db, chain("acme/app"))
	if before[0] != 100+200+300 {
		t.Fatalf("before the rename: %v, want 600", before)
	}

	if _, err := db.RenameRepo(ctx, "github.com", "7", "acme/web"); err != nil {
		t.Fatal(err)
	}
	if got := sharedCounted(t, db, chain("acme/web")); got[0] != before[0] {
		t.Errorf("after the rename the repository's budget counts %v, want %v", got, before)
	}
	// Another repository that takes the old name counts none of it.
	addRepo(t, db, "acme/app", "9")
	if got := sharedCounted(t, db, ReserveChain{Repo: "acme/app", Budgets: []ReserveBudget{repoBudgetOf("9", 10000)}, Now: at}); got[0] != 0 {
		t.Errorf("a repository that took the old name counts %v, want 0", got)
	}

	// The run reports under the new name: only what is new is added, to
	// the reservation made under the old name, in the start's tier.
	var first int64
	if err := db.pool.QueryRow(ctx, `SELECT id FROM usage_reservations WHERE start_id = 's-e1'`).Scan(&first); err != nil {
		t.Fatal(err)
	}
	r := budgetReport("n2", "s-e1", "snapshot", 150)
	r.Repo = "acme/web"
	addCounted(t, db, r, at.Add(5*time.Minute), c)
	if got, _ := bucketSum(t, db, BudgetRepo, "github.com:7"); got != 150 {
		t.Errorf("buckets after a report under the new name: %v, want 150 (its earlier report not counted again)", got)
	}
	if got := reservation(t, db, first); got.used != 150 || !got.open {
		t.Errorf("the old name's reservation after a snapshot: %+v, want used 150 and open", got)
	}
	var tiers string
	if err := db.pool.QueryRow(ctx, `SELECT string_agg(DISTINCT tier, ',') FROM usage_buckets WHERE level_kind = 'repo'`).Scan(&tiers); err != nil {
		t.Fatal(err)
	}
	if tiers != "strong" {
		t.Errorf("bucket tiers %q, want strong (the start's launcher)", tiers)
	}
	r = budgetReport("n3", "s-e1", "final", 150)
	r.Repo = "acme/web"
	addCounted(t, db, r, at.Add(6*time.Minute), c)
	if got := reservation(t, db, first); got.open || got.why != "final" {
		t.Errorf("the old name's reservation after the final report: %+v, want released as final", got)
	}

	// The other run never reports: ending the new name's runs ends it.
	n, err := db.EndRuns(ctx, "acme/web", []RunEnd{{StartID: "s-e2"}}, c, at.Add(time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("EndRuns: %d, %v; want 1 run ended", n, err)
	}
	if got, ok := assumedFor(t, db, "s-e2"); !ok || got != 300 {
		t.Errorf("assumed for the old name's run: %v, %v; want 300", got, ok)
	}
	if got, as := bucketSum(t, db, BudgetRepo, "github.com:7"); got != 150 || as != 300 {
		t.Errorf("buckets after ending the run: %v reported, %v assumed; want 150 and 300", got, as)
	}
	var open int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM usage_reservations WHERE released_at IS NULL`).Scan(&open); err != nil {
		t.Fatal(err)
	}
	if open != 0 {
		t.Errorf("%d reservations still open, want none", open)
	}
}

// TestRepoBudgetHandOutAfterRename: a claim of a run started before its
// repository's rename joins the start's reservation and takes it over by
// the repository's key, and an agent that polls has its claim's
// reservation ended under the new name.
func TestRepoBudgetHandOutAfterRename(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	addRepo(t, db, "acme/app", "7")
	addStart(t, db, "s-f1", "l-1", "builder", "strong")
	chain := func(name string) ReserveChain {
		return ReserveChain{Repo: name, Budgets: []ReserveBudget{repoBudgetOf("7", 1000)}, Now: at}
	}
	if r := reserveIn(t, db, chain("acme/app"), ReserveItem{StartID: "s-f1", Kind: usage.ReserveTask, Tier: "strong", HighEnd: 600}); r.Held {
		t.Fatalf("held: %+v", r.Hold)
	}
	if r := reserveIn(t, db, chain("acme/app"), ReserveItem{ClaimID: "c-poll", Task: "#2", Kind: usage.ReserveTask, HighEnd: 100}); r.Held {
		t.Fatalf("held: %+v", r.Hold)
	}
	if _, err := db.RenameRepo(ctx, "github.com", "7", "acme/web"); err != nil {
		t.Fatal(err)
	}
	// The run's first task joins what its start reserved: nothing more is
	// reserved, so it fits (600 more would not).
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r, err := ReserveClaimTx(ctx, tx, chain("acme/web"), []ReserveItem{{StartID: "s-f1", ClaimID: "c-1", Task: "#1", Kind: usage.ReserveTask, Tier: "strong", HighEnd: 600}})
	if err != nil || r.Held {
		tx.Rollback(ctx)
		t.Fatalf("hand-out after the rename: %+v, %v; want it to join the start's reservation", r, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var claim string
	if err := db.pool.QueryRow(ctx, `SELECT claim_id FROM usage_reservations WHERE start_id = 's-f1'`).Scan(&claim); err != nil {
		t.Fatal(err)
	}
	if claim != "c-1" {
		t.Errorf("the start's reservation joined claim %q, want c-1", claim)
	}
	if n, err := endClaim(t, db, chain("acme/web"), "c-poll"); err != nil || n != 1 {
		t.Errorf("ending the polling claim under the new name: %d, %v; want 1 ended", n, err)
	}
}

// TestOrgBudgetAfterTransfer: after a transfer, the new organization's
// budget counts the repository's open reservations, seen from any of its
// repositories, and a reservation made after it isn't put in a project
// of the old organization the repository's project row still names.
func TestOrgBudgetAfterTransfer(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	addProjects(t, db, projectOne, "acme/app")
	addRepo(t, db, "acme/app", "7")
	addRepo(t, db, "zed/other", "8")
	if _, err := db.pool.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '1', 'acme'), ('github.com', '2', 'zed')`); err != nil {
		t.Fatal(err)
	}
	if r := reserveIn(t, db, ReserveChain{Repo: "acme/app", Budgets: []ReserveBudget{repoBudgetOf("7", 10000)}, Now: now},
		ReserveItem{StartID: "s-t1", Kind: usage.ReserveTask, HighEnd: 300}); r.Held {
		t.Fatalf("held: %+v", r.Hold)
	}
	if _, err := db.RenameRepo(ctx, "github.com", "7", "zed/app"); err != nil {
		t.Fatal(err)
	}
	var name string
	if err := db.pool.QueryRow(ctx, `SELECT repo_name FROM project_repos WHERE repo_id = '7'`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != "zed/app" {
		t.Errorf("the project row's name after the transfer: %q, want zed/app", name)
	}
	zed := ReserveBudget{Level: BudgetLevel{Kind: BudgetOrg, Key: "github.com:2"},
		Budget: usage.ChainBudget{Level: "github.com:2", Budget: settings.Budget{Amount: 10000, Window: settings.WindowRolling, Hours: 5}}}
	for _, repo := range []string{"zed/app", "zed/other"} {
		if got := sharedCounted(t, db, ReserveChain{Repo: repo, Budgets: []ReserveBudget{zed}, Now: now}); got[0] != 300 {
			t.Errorf("the new organization's budget seen from %s: %v, want 300", repo, got)
		}
	}
	// Made after the transfer: the old organization's project isn't its.
	if r := reserveIn(t, db, ReserveChain{Repo: "zed/app", Budgets: []ReserveBudget{repoBudgetOf("7", 10000)}, Now: now},
		ReserveItem{StartID: "s-t2", Kind: usage.ReserveTask, HighEnd: 50}); r.Held {
		t.Fatalf("held: %+v", r.Hold)
	}
	var k levelKeys
	if err := db.pool.QueryRow(ctx, `SELECT org_key, project_key, repo_key FROM usage_reservations WHERE start_id = 's-t2'`).Scan(&k.org, &k.project, &k.repo); err != nil {
		t.Fatal(err)
	}
	if want := (levelKeys{org: "github.com:2", repo: "github.com:7"}); k != want {
		t.Errorf("keys after the transfer: %+v, want %+v", k, want)
	}
	if got := sharedCounted(t, db, ReserveChain{Repo: "zed/other", Budgets: []ReserveBudget{zed}, Now: now}); got[0] != 350 {
		t.Errorf("the new organization's budget: %v, want 350", got)
	}
}
