package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/testdb"
	"github.com/mergepace/mergepace/internal/web"
)

// #894: the server wired to its database as main.go does it (useDatabase)
// answers start_info for a stored start. With launcherDB missing a method
// start_info needs (web.StartReader, #879), this answered "the database
// isn't available" for every start; tests that used the store directly
// passed.
func TestStartInfoOnTheWiredServer(t *testing.T) {
	p, leases, app := newPersister(t, freshDB(t))
	app.Router = &route.Router{Src: &github.Client{}, Leases: leases, Config: config.Default(), Now: time.Now}
	useDatabase(app, p)
	signer, err := agenttoken.NewSigner("00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff")
	if err != nil {
		t.Fatal(err)
	}
	app.Tokens = signer
	now := time.Now()
	// Only the run Mergepace started may take its start through the API
	// (#1664): ask with the start's own key.
	_, w, err := signer.MakeWorker([]string{"acme/app"}, agenttoken.RoleBuilder, "octo", 1, now)
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(w, now)
	key, c, err := signer.MakeStart(w, "acme/app", "s-00000000a1", now)
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(c, now)
	site := httptest.NewServer(app.Handler())
	t.Cleanup(site.Close)
	get := func() (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, site.URL+"/api/v1/starts/s-00000000a1?repo=acme/app", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	// Before the database connection is up: try again later.
	if code, body := get(); code != http.StatusServiceUnavailable || !strings.Contains(body, "database") {
		t.Fatalf("before the database is up: %d %s", code, body)
	}
	p.conn.Store(p.db)
	st := launcher.Start{ID: "s-00000000a1", Repo: "acme/app", LauncherID: "l-aaaaaaaaaaaa", Role: launcher.RoleBuilder,
		Rule: "changes", Reason: "Mergepace started you.", At: now.Add(-time.Minute), Result: launcher.ResultSent}
	if err := (launcherDB{p}).AddStart(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	code, body := get()
	if code != http.StatusOK || !strings.Contains(body, `"role_text"`) || !strings.Contains(body, `"repo": "acme/app"`) {
		t.Fatalf("start_info on the wired server: %d %s", code, body)
	}
}

// #907: useDatabase registers the worker launcher kind and reads
// MERGEPACE_WAIT_SECONDS (20 or more), and the sweep waits for the database.
// #949: it also records webhook events once on the database (EventOnce).
func TestUseDatabaseWiresWorkers(t *testing.T) {
	t.Setenv("MERGEPACE_WAIT_SECONDS", "45")
	p, _, app := newPersister(t, freshDB(t))
	useDatabase(app, p)
	if _, ok := launcher.KindFor(launcher.KindWorker); !ok {
		t.Fatal("the worker launcher kind isn't registered")
	}
	if app.WaitLength != 45*time.Second {
		t.Fatalf("WaitLength = %v, want 45s", app.WaitLength)
	}
	if app.DatabaseReady == nil || app.DatabaseReady() {
		t.Fatal("the sweep should wait until the database is on")
	}
	if _, ok := app.EventOnce.(launcherDB); !ok {
		t.Fatalf("EventOnce = %T, want the database (launcherDB)", app.EventOnce)
	}
}

// #1320: with a sealer (MERGEPACE_TOKEN_KEY), useDatabase keeps sign-ins
// in the database (app.SignIns), answering nil until it is connected;
// without one, they stay in memory.
func TestUseDatabaseSharesSignIns(t *testing.T) {
	p, _, app := newPersister(t, freshDB(t))
	useDatabase(app, p)
	if app.SignIns != nil {
		t.Fatal("sign-ins kept in the database without a sealer to seal them")
	}
	p, _, app = newPersister(t, freshDB(t))
	sealer, err := secret.NewSealer("00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff")
	if err != nil {
		t.Fatal(err)
	}
	app.Launch.Sealer = sealer
	useDatabase(app, p)
	if app.SignIns == nil {
		t.Fatal("useDatabase didn't set app.SignIns with a sealer set")
	}
	if db := app.SignIns(); db != nil {
		t.Fatalf("before the database is up: %T, want nil", db)
	}
	p.conn.Store(p.db)
	if db := app.SignIns(); db == nil {
		t.Fatal("once the database is up, app.SignIns answers nil")
	}
}

// #1385: useDatabase saves found entries in the database: the wired
// server's tree cache answers nil until it is connected, then the database.
func TestUseDatabaseSavesFoundEntries(t *testing.T) {
	p, _, app := newPersister(t, freshDB(t))
	useDatabase(app, p)
	saved := app.TreeCache().Saved
	if saved == nil {
		t.Fatal("useDatabase didn't set the tree cache's Saved")
	}
	if db := saved(); db != nil {
		t.Fatalf("before the database is up: %T, want nil", db)
	}
	p.conn.Store(p.db)
	if db, ok := saved().(*store.DB); !ok || db != p.db {
		t.Fatalf("once the database is up: %T, want the database", saved())
	}
}

// useDatabase gives /healthz/deep a real ping: no connection or a lost one
// is an error, a live one is not (#1214).
func TestUseDatabaseWiresDatabasePing(t *testing.T) {
	app, _ := web.New(&github.Client{}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	p := &persister{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	useDatabase(app, p)
	if app.DatabasePing == nil {
		t.Fatal("useDatabase left DatabasePing unset")
	}
	if err := app.DatabasePing(context.Background()); err == nil {
		t.Fatal("no connection: want an error")
	}
}

// #2278: with a live database the wired ping succeeds, and once the
// connection is lost it fails again. Runs when MERGEPACE_TEST_DATABASE_URL
// is set. Not parallel: useDatabase registers the worker launcher kind
// (package-level), as above.
func TestUseDatabasePingsLiveDatabase(t *testing.T) {
	url := testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
	p, _, app := newPersister(t, url)
	useDatabase(app, p)
	p.conn.Store(p.db)
	if err := app.DatabasePing(context.Background()); err != nil {
		t.Fatalf("live connection: %v", err)
	}
	p.db.Close()
	if err := app.DatabasePing(context.Background()); err == nil {
		t.Fatal("lost connection: want an error")
	}
}

// #1542: the server wired to its database counts what each organization
// holds of its caps, so the 80% lines show on All repositories and Setup.
// With launcherDB missing OrgUse, the pages' type assertion would fail and
// no line would ever show.
func TestUseDatabaseCountsOrgUse(t *testing.T) {
	p, _, app := newPersister(t, freshDB(t))
	useDatabase(app, p)
	rd, ok := app.Launch.Store.(web.OrgUseReader)
	if !ok {
		t.Fatalf("%T doesn't count organizations' use (web.OrgUseReader)", app.Launch.Store)
	}
	ctx, now := context.Background(), time.Now()
	if _, err := rd.OrgUse(ctx, []string{"acme"}, now); err == nil {
		t.Fatal("counted before the database is up")
	}
	p.conn.Store(p.db)
	if _, err := p.db.TakeOnRepo(ctx, "acme/app", now, false); err != nil {
		t.Fatal(err)
	}
	got, err := rd.OrgUse(ctx, []string{"Acme"}, now)
	if err != nil || got["acme"][orglimits.Repositories] != 1 {
		t.Fatalf("acme: %v %v, want 1 repository", got, err)
	}
}

// #2074: the wired server keeps the marks of repositories the app was
// removed from in the database (web.DroppedRepoStore through launcherDB),
// also without MERGEPACE_TOKEN_KEY (no sealer): a mark one copy makes is
// read by another, an add-back clears it for both, and the flush deletes
// marks past their keep time.
func TestUseDatabaseSharesDroppedRepos(t *testing.T) {
	url := freshDB(t)
	copyOf := func() (*persister, web.DroppedRepoStore) {
		p, _, app := newPersister(t, url)
		useDatabase(app, p)
		if app.Launch.Sealer != nil || app.SignIns != nil {
			t.Fatal("this copy has a sealer: the test is for one without")
		}
		d, ok := app.Launch.Store.(web.DroppedRepoStore)
		if !ok {
			t.Fatalf("the wired launcher store %T keeps no dropped marks", app.Launch.Store)
		}
		return p, d
	}
	a, da := copyOf()
	b, db := copyOf()
	ctx := context.Background()
	if _, err := db.ReposDropped(ctx, []string{"acme/app"}); err == nil {
		t.Fatal("before the database is up: no error, so an unread mark would count as absent")
	}
	a.conn.Store(a.db)
	b.conn.Store(b.db)
	if err := orgStore(a).DropRepos(ctx, []string{"acme/app"}); err != nil {
		t.Fatal(err)
	}
	got, err := db.ReposDropped(ctx, []string{"acme/app"})
	if err != nil || !got["acme/app"] {
		t.Fatalf("another copy reads the mark: %v %v", got, err)
	}
	if err := da.UndropRepos(ctx, []string{"acme/app"}); err != nil {
		t.Fatal(err)
	}
	if got, err := db.ReposDropped(ctx, []string{"acme/app"}); err != nil || got["acme/app"] {
		t.Fatalf("added back on one copy, still dropped on the other: %v %v", got, err)
	}

	// The flush deletes old marks.
	if err := orgStore(a).DropRepos(ctx, []string{"acme/old"}); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `UPDATE org_repos SET dropped = dropped - interval '8 days', taken = taken - interval '8 days' WHERE repo = 'acme/old'`); err != nil {
		t.Fatal(err)
	}
	a.flush(ctx)
	var n int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM org_repos WHERE repo = 'acme/old'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("an old mark after a flush: %d %v", n, err)
	}
}

// orgStore is p's launcher store as the web server uses it.
func orgStore(p *persister) web.OrgRepoStore { return launcherDB{p} }

// #3940: useDatabase keeps the router's quarantine list in the database,
// shared by every server copy, and finds flaky test issues through the
// issue writer; a test added on one copy is on the other's list.
func TestUseDatabaseWiresQuarantine(t *testing.T) {
	t.Parallel()
	url := freshDB(t)
	wire := func() (*persister, *route.Router) {
		p, leases, app := newPersister(t, url)
		app.Router = &route.Router{Src: &github.Client{}, Leases: leases, Config: config.Default(), Now: time.Now}
		app.StatusIssues = github.IssueWriter{C: &github.Client{}}
		useDatabase(app, p)
		return p, app.Router
	}
	p1, one := wire()
	p2, two := wire()
	ctx := context.Background()
	if _, err := one.Quarantine.Quarantined(ctx, "acme/app", route.QuarantineMax); err == nil {
		t.Fatal("before the database is up: no error, so an unread list would count as empty")
	}
	p1.conn.Store(p1.db)
	p2.conn.Store(p2.db)
	if _, ok := one.Quarantine.(quarantineDB); !ok {
		t.Fatalf("Quarantine = %T, want the database (quarantineDB)", one.Quarantine)
	}
	if _, ok := one.FlakyIssues.(github.IssueWriter); !ok {
		t.Fatalf("FlakyIssues = %T, want the issue writer", one.FlakyIssues)
	}
	q := route.QuarantinedTest{Repo: "acme/app", Test: "TestRace", Job: "test", SHA: "0123456789ab", Added: time.Now().UTC().Truncate(time.Second)}
	if ok, err := one.Quarantine.AddQuarantined(ctx, q, route.QuarantineMax); err != nil || !ok {
		t.Fatalf("add = %v, %v", ok, err)
	}
	got, err := two.Quarantine.Quarantined(ctx, "acme/app", route.QuarantineMax)
	if len(got) == 1 && got[0].Added.Equal(q.Added) {
		got[0].Added = q.Added
	}
	if err != nil || len(got) != 1 || got[0] != q {
		t.Fatalf("the other copy's list = %+v, %v; want %+v", got, err, q)
	}
}

// testDueApp is a server without a database, and a due-work scheduler whose
// store is never opened: enough to see which jobs are registered.
func testDueApp(t *testing.T) (*web.Server, *duework.Scheduler) {
	t.Helper()
	app, _ := web.New(&github.Client{}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	due, err := duework.New(dueWorkDB{func() *store.DB { return nil }}, duework.Options{Holder: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return app, due
}

// registered says whether a job of that name is on the scheduler: a second
// registration of a name is refused.
func registered(due *duework.Scheduler, name string) bool {
	run := func(context.Context, string, time.Time) (time.Time, error) { return time.Time{}, nil }
	return due.Register(duework.Job{Name: name, Run: run}) != nil
}

// #4905: the server uses the database for webhook work as soon as the
// due-work scheduler is set (UseWebhookWork comes right after UseDueWork).
func TestUseDueWorkGivesWebhookWorkTheDatabase(t *testing.T) {
	t.Parallel()
	app, due := testDueApp(t)
	if err := useDueWork(app, due, webhookWorkDB{func() *store.DB { return nil }}); err != nil {
		t.Fatal(err)
	}
	if app.Due != due || !registered(due, "webhook work") {
		t.Fatalf("after useDueWork: Due set %v, webhook work job registered %v", app.Due == due, registered(due, "webhook work"))
	}
	// The database not being open is an error to retry, not a crash.
	if _, err := (webhookWorkDB{func() *store.DB { return nil }}).DueWebhookWork(context.Background(), time.Now(), 1); err == nil {
		t.Fatal("a webhook work read without a database should fail")
	}
}

// #4905: in requests mode every background job is registered on the
// scheduler; in always mode none is.
func TestRequestsModeRegistersEveryJob(t *testing.T) {
	t.Parallel()
	app, due := testDueApp(t)
	leases, _ := lease.Open("")
	jobs := dueJobs{App: app, Leases: leases, Runner: &dispatch.Runner{}, RunnerRepos: func(context.Context) []string { return nil },
		Stats: &stats.Worker{}, Rechecker: &levels.Rechecker{}, Reseal: func(context.Context) {}, Purge: func(context.Context) {},
		Setup: &setupcheck.Runner{}, SignIns: true, OrgDeletes: true, OwnedKeys: true}

	_, alwaysDue := testDueApp(t)
	if err := jobs.register(alwaysDue, duework.Always); err != nil {
		t.Fatal(err)
	}
	if registered(alwaysDue, jobClaimExpiry) || registered(alwaysDue, dispatch.JobBackstop) || registered(alwaysDue, stats.RepoJobName) {
		t.Fatal("always mode registered a job each copy has a loop for")
	}
	for _, name := range []string{jobReseal, jobSignIns, jobPurge, jobOrgDeletes, jobOwnedKeys, jobSetup, "merge-check-sweep"} {
		if !registered(alwaysDue, name) {
			t.Errorf("job %q isn't registered in always mode: nothing runs it", name)
		}
	}
	if err := jobs.register(due, duework.Requests); err != nil {
		t.Fatal(err)
	}
	want := []string{dispatch.JobBackstop, dispatch.JobLaunch, dispatch.JobUsage, web.RecoveryJobName, stats.RepoJobName, stats.UpkeepJobName, levels.RecheckJobName,
		jobClaimExpiry, jobReseal, jobSignIns, jobPurge, jobOrgDeletes, jobOwnedKeys, jobSetup}
	for _, j := range app.CheckJobs(nil) {
		want = append(want, j.Name)
	}
	for _, name := range want {
		if !registered(due, name) {
			t.Errorf("job %q isn't registered in requests mode", name)
		}
	}
	// A repeat is refused, not doubled.
	if err := jobs.register(due, duework.Requests); err == nil {
		t.Error("registering the jobs twice should fail")
	}
}

// #4905: no ticker loop starts in requests mode, and in always mode the
// start is as before.
func TestRequestsModeStartsNoLoops(t *testing.T) {
	t.Parallel()
	ran := make(chan string, 4)
	req, always := loopStarter{mode: duework.Requests}, loopStarter{mode: duework.Always}
	if done := req.start(func() { ran <- "loop" }); done != nil {
		t.Fatal("requests mode started a loop")
	}
	if done := always.start(func() { ran <- "loop" }); done == nil {
		t.Fatal("always mode didn't start the loop")
	} else {
		<-done
	}
	if got := <-ran; got != "loop" {
		t.Fatalf("ran %q", got)
	}
	// The dispatcher's loop doesn't start in requests mode.
	select {
	case <-req.dispatcher(nil, context.Background()):
	default:
		t.Fatal("requests mode's dispatcher channel should be closed")
	}
	// What registers its own job does so in requests mode too.
	req.keep(context.Background(), func(context.Context) { ran <- "job" })
	if got := <-ran; got != "job" {
		t.Fatalf("ran %q", got)
	}
	select {
	case got := <-ran:
		t.Fatalf("nothing else should have run, got %q", got)
	default:
	}
}

// #481: deleting an older repository's saved stats needs the database, and
// says so in plain words without it.
func TestStatsDBDeleteBeforeNeedsDatabase(t *testing.T) {
	t.Parallel()
	err := statsDB{func() *store.DB { return nil }}.DeleteBefore(context.Background(), "acme/app", time.Now())
	if err == nil {
		t.Fatal("a delete without a database should fail")
	}
}
