package web

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/watchdog"
)

// kickLog records the repositories the dispatcher is asked to run.
type kickLog struct {
	mu    sync.Mutex
	repos []string
}

func (k *kickLog) kick(repo string) {
	k.mu.Lock()
	k.repos = append(k.repos, repo)
	k.mu.Unlock()
}

func (k *kickLog) list() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]string(nil), k.repos...)
}

// countingDue counts the saved due times written for one job.
type countingDue struct {
	*memDueWork
	mu    sync.Mutex
	wakes []time.Time
}

func (c *countingDue) WakeDueWork(ctx context.Context, job, repo string, at time.Time) error {
	c.mu.Lock()
	c.wakes = append(c.wakes, at)
	c.mu.Unlock()
	return c.memDueWork.WakeDueWork(ctx, job, repo, at)
}

var dueCfg = config.Config{Recovery: config.Recovery{Helper: string(recovery.HelperHosted), AfterMinutes: 30}}

func mainRedFacts(now, since time.Time) recovery.Facts {
	return recovery.Facts{Now: now, MainRed: true, MainRedSince: since, Items: []recovery.Item{{Kind: "main_red", Ref: "main", Since: since}}}
}

// Requests mode: an item that hasn't lasted Recover after yet is saved as
// due at since + Recover after, no check opens early, and the pair runs
// then, on this copy or another one after a restart, asking the
// dispatcher for a run: no event needed. Saved again with the same time,
// nothing is written.
func TestRecoveryDueTimeIsSavedAndRunsTheDispatcher(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	asker := &fakeAsker{answer: `{"cause":"x","action":"ask_person","sure":"low"}`}
	s, db := recoveryServer(t, &now, asker)
	s.Background = duework.Requests
	mem := &countingDue{memDueWork: newMemDueWork()}
	kicks := &kickLog{}
	s.Launch.Kick = kicks.kick
	repos := func(context.Context) ([]string, error) { return []string{"acme/app"}, nil }
	clock := now
	mk := func(holder string) *duework.Scheduler {
		d, err := duework.New(mem, duework.Options{Holder: holder, Now: func() time.Time { return clock }, Log: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		if err := d.Register(s.recoveryJob(repos)); err != nil {
			t.Fatal(err)
		}
		return d
	}
	first := mk("copy-a")
	s.Due = first
	ctx := context.Background()
	if err := first.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := first.RunDue(ctx, time.Minute); err != nil { // the first sight of the pair
		t.Fatal(err)
	}
	kicks.repos = nil

	since := now.Add(-5 * time.Minute)
	for range 3 {
		if err := s.recoveryCheckFor(ctx, "acme/app", dueCfg, mainRedFacts(now, since)); err != nil {
			t.Fatal(err)
		}
	}
	want := since.Add(30 * time.Minute)
	if len(asker.asked) != 0 || len(db.checks) != 0 {
		t.Fatalf("a check opened before Recover after: %d asks, %d checks", len(asker.asked), len(db.checks))
	}
	if len(mem.wakes) != 1 || !mem.wakes[0].Equal(want) {
		t.Fatalf("saved due times %v, want once %v", mem.wakes, want)
	}
	// Before the time nothing runs, after a restart (another copy) too.
	clock = want.Add(-time.Minute)
	second := mk("copy-b")
	if _, err := second.RunDue(ctx, time.Minute); err != nil || len(kicks.list()) != 0 {
		t.Fatalf("ran before it was due: %v, %v", kicks.list(), err)
	}
	clock = want
	if _, err := second.RunDue(ctx, time.Minute); err != nil {
		t.Fatal(err)
	}
	if got := kicks.list(); len(got) != 1 || got[0] != "acme/app" {
		t.Fatalf("dispatcher runs asked for: %v, want one for acme/app", got)
	}
	// That run finds the check due and opens it.
	now = want
	if err := s.recoveryCheckFor(ctx, "acme/app", dueCfg, mainRedFacts(now, since)); err != nil || len(asker.asked) != 1 {
		t.Fatalf("due check: %v, %d asks", err, len(asker.asked))
	}
}

// Always mode: a timer in memory (bounded, one per repository, the earlier
// time kept) asks the dispatcher for a run when it ends. The timer is
// never left to run here: firing it is called directly.
func TestRecoveryDueTimerAsksTheDispatcher(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s, _ := recoveryServer(t, &now, &fakeAsker{})
	kicks := &kickLog{}
	s.Launch.Kick = kicks.kick
	ctx := context.Background()
	since := now.Add(-5 * time.Minute)
	if err := s.recoveryCheckFor(ctx, "Acme/App", dueCfg, mainRedFacts(now, since)); err != nil {
		t.Fatal(err)
	}
	m := s.recoveryMemory()
	m.mu.Lock()
	tm := m.timers["acme/app"]
	m.mu.Unlock()
	if tm == nil || !tm.at.Equal(since.Add(30*time.Minute)) {
		t.Fatalf("timer %+v, want one at %v", tm, since.Add(30*time.Minute))
	}
	t.Cleanup(func() { tm.t.Stop() })
	// A later time doesn't replace it; the same time sets nothing again.
	if err := s.recoveryCheckFor(ctx, "Acme/App", dueCfg, mainRedFacts(now, now)); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	same := m.timers["acme/app"] == tm
	m.mu.Unlock()
	if !same {
		t.Fatal("a later time replaced the earlier timer")
	}
	s.recoveryFire("acme/app", tm)
	settleBackground(t, s)
	if got := kicks.list(); len(got) != 1 || got[0] != "acme/app" {
		t.Fatalf("dispatcher runs asked for: %v", got)
	}
	m.mu.Lock()
	left := len(m.timers) + len(m.armed)
	m.mu.Unlock()
	if left != 0 {
		t.Fatalf("a fired timer is still kept: %d entries", left)
	}
}

// Through the dispatcher's own path: main red for Recover after opens the
// check with nothing else happening but the timer's run.
func TestRecoveryMainRedBecomesDueWithNoEvent(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	asker := &fakeAsker{answer: `{"cause":"x","action":"ask_person","sure":"low"}`}
	s, db := recoveryServer(t, &now, asker)
	s.Events = &events.Log{}
	s.Router = &route.Router{ConfigFor: func(string) (config.Config, error) { return dueCfg, nil }}
	repo := "acme/due-main-red" // mainRedSeen is shared by the package: a repository of its own
	run := func() {
		s.recoveryNote(context.Background(), repo, &dispatch.RepoFacts{MainRed: true}, nil, nil, nil, nil)
	}
	kicks := &kickLog{}
	s.Launch.Kick = func(r string) { kicks.kick(r); run() } // the dispatcher's run
	run()                                                   // first seen red: not due yet
	settleBackground(t, s)
	if len(db.checks) != 0 {
		t.Fatalf("a check opened at once: %+v", db.checks)
	}
	m := s.recoveryMemory()
	m.mu.Lock()
	tm := m.timers[repo]
	m.mu.Unlock()
	if tm == nil || !tm.at.Equal(now.Add(30*time.Minute)) {
		t.Fatalf("timer %+v, want one at %v", tm, now.Add(30*time.Minute))
	}
	t.Cleanup(func() { tm.t.Stop() })
	now = tm.at // the timer ends
	s.recoveryFire(repo, tm)
	settleBackground(t, s)
	if len(kicks.list()) != 1 || len(db.checks) != 1 || len(asker.asked) != 1 {
		t.Fatalf("kicks %v, checks %d, asks %d: want one each", kicks.list(), len(db.checks), len(asker.asked))
	}
}

// No fixed time and nothing stuck keep nothing, and the saved due time of a
// check the setting delays is kept too.
func TestRecoveryDueKeepsNothingForNothingStuck(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s, _ := recoveryServer(t, &now, &fakeAsker{})
	ctx := context.Background()
	s.recoveryDueAt(ctx, "acme/app", time.Time{})
	s.recoveryDueAt(ctx, "acme/app", now) // already due: the dispatcher's run is the one asking
	m := s.recoveryMemory()
	m.mu.Lock()
	n := len(m.timers) + len(m.armed)
	m.mu.Unlock()
	if n != 0 {
		t.Fatalf("kept %d times for nothing due later", n)
	}
}

// The admins are told once for the month that the checks are used up: not
// again however many checks are refused, not a person who only writes, and
// not when the plan never had any checks; next month is a new notice.
func TestRecoveryToldOnceWhenChecksAreUsedUp(t *testing.T) {
	t.Parallel()
	_, s, h, _ := signedInMergeSite(t)
	st := notify.NewMemory()
	s.Notify, s.App = st, nil
	ctx := context.Background()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	_ = st.SeeRepo(ctx, notify.Viewer{Person: 1, Login: "octo", Repo: "acme/app", Access: "admin", Seen: now})
	asker := &fakeAsker{answer: `{"cause":"x","action":"ask_person","sure":"low"}`, perMonth: 2}
	db := &fakeRecoveryStore{counts: map[string]int{"hosted:acme": 2}}
	s.Recovery = Recovery{Store: db, Hosted: asker}
	cfg := config.Config{Recovery: config.Recovery{Helper: string(recovery.HelperHosted), ChecksAMonth: 2}}
	ask := func() {
		t.Helper()
		picks, why := s.asking().Picks(ctx, "acme/app", string(recovery.HelperHosted), "", cfg)
		_, _, ans := s.asking().AskCase(ctx, db, "acme/app", picks, why, recovery.BuildCase(recovery.Facts{Now: now}))
		if ans.Refused == "" || len(asker.asked) != 0 {
			t.Fatalf("asked with no checks left: %+v, %d asks", ans, len(asker.asked))
		}
	}
	for range 3 {
		ask()
	}
	s.heldSent = heldSent{} // as an hour later, or a restart: the store still keeps one
	now = now.Add(2 * time.Hour)
	ask()
	items, _ := st.Items(ctx, 1, time.Time{}, 10)
	if len(items) != 1 || items[0].Kind != notify.KindModelChecksUsedUp || items[0].Repo != "acme/app" {
		t.Fatalf("notifications %+v, want one model_checks_used_up", items)
	}
	// The next month the checks are used up again: told again.
	now = time.Date(2027, 1, 5, 12, 0, 0, 0, time.UTC)
	db.counts["hosted:acme"] = 2
	_ = st.SeeRepo(ctx, notify.Viewer{Person: 1, Login: "octo", Repo: "acme/app", Access: "admin", Seen: now})
	ask()
	if items, _ = st.Items(ctx, 1, time.Time{}, 10); len(items) != 2 {
		t.Fatalf("next month: %+v, want a second notice", items)
	}
	// A plan without hosted checks never had any to use up: no notice.
	db2, st2 := &fakeRecoveryStore{}, notify.NewMemory()
	s.Notify = st2
	_ = st2.SeeRepo(ctx, notify.Viewer{Person: 1, Login: "octo", Repo: "acme/app", Access: "admin", Seen: now})
	s.heldSent = heldSent{}
	hostless := hostless{&fakeAsker{}}
	s.Recovery.Hosted = hostless
	picks, why := s.asking().Picks(ctx, "acme/app", string(recovery.HelperHosted), "", cfg)
	if pick, raw, _ := s.asking().AskCase(ctx, db2, "acme/app", picks, why, recovery.BuildCase(recovery.Facts{Now: now})); raw != "" || pick.Helper != string(recovery.HelperRules) {
		t.Fatalf("asked with no checks at all: %+v %q", pick, raw)
	}
	if items, _ := st2.Items(ctx, 1, time.Time{}, 10); len(items) != 0 {
		t.Fatalf("told about checks that never existed: %+v", items)
	}
}

// Two due times for one repository in the same run (recovery's check and
// the operator cases', #735) save the earlier one once, not both on every
// run; an earlier one still replaces it.
func TestRecoveryDueKeepsTheEarlierOfTwo(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s, _ := recoveryServer(t, &now, &fakeAsker{})
	s.Background = duework.Requests
	mem := &countingDue{memDueWork: newMemDueWork()}
	d, err := duework.New(mem, duework.Options{Holder: "copy-a", Now: func() time.Time { return now }, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Register(s.recoveryJob(func(context.Context) ([]string, error) { return []string{"acme/app"}, nil })); err != nil {
		t.Fatal(err)
	}
	s.Due = d
	ctx := context.Background()
	early, late := now.Add(10*time.Minute), now.Add(40*time.Minute)
	for range 3 {
		s.recoveryDueAt(ctx, "acme/app", early)
		s.recoveryDueAt(ctx, "acme/app", late)
	}
	if len(mem.wakes) != 1 || !mem.wakes[0].Equal(early) {
		t.Fatalf("saved due times %v, want once %v", mem.wakes, early)
	}
	sooner := now.Add(5 * time.Minute)
	s.recoveryDueAt(ctx, "acme/app", sooner)
	if len(mem.wakes) != 2 || !mem.wakes[1].Equal(sooner) {
		t.Fatalf("saved due times %v, want %v added", mem.wakes, sooner)
	}
}

// An agent's call never waits for the helper: in requests mode a check
// that is due is saved as due work and nothing is asked in the call; the
// dispatcher run that work asks for then runs the check, once.
func TestRecoveryRequestsModeCheckRunsAsDueWork(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	asker := &fakeAsker{answer: `{"cause":"x","action":"ask_person","sure":"low"}`}
	s, db := recoveryServer(t, &now, asker)
	s.Background = duework.Requests
	mem := &countingDue{memDueWork: newMemDueWork()}
	kicks := &kickLog{}
	s.Launch.Kick = kicks.kick
	repos := func(context.Context) ([]string, error) { return []string{"acme/app"}, nil }
	job := s.recoveryJob(repos)
	d, err := duework.New(mem, duework.Options{Holder: "copy-a", Now: func() time.Time { return now }, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Register(job); err != nil {
		t.Fatal(err)
	}
	s.Due = d
	s.Router = &route.Router{Src: &fakeSuites{}, Config: dueCfg}
	findings := []watchdog.Finding{{Invariant: watchdog.IdleTeam, Since: now.Add(-time.Hour), NeedsYou: "Needs you: ready tasks wait and no agent works"}}
	ctx := context.Background()

	s.recoveryNote(ctx, "acme/app", &dispatch.RepoFacts{}, findings, nil, nil, nil)
	if len(asker.asked) != 0 || len(db.checks) != 0 {
		t.Fatalf("the call waited for the helper: %d asks, %d checks", len(asker.asked), len(db.checks))
	}
	if len(mem.wakes) != 1 || !mem.wakes[0].Equal(now) {
		t.Fatalf("saved as due work at %v, want once at %v", mem.wakes, now)
	}
	// Another request meanwhile still doesn't ask.
	s.recoveryNote(ctx, "acme/app", &dispatch.RepoFacts{}, findings, nil, nil, nil)
	if len(asker.asked) != 0 {
		t.Fatal("a second call asked")
	}
	// The due work runs: it asks for the dispatcher's run, which asks.
	if _, err := job.Run(ctx, "acme/app", now); err != nil || len(kicks.list()) != 1 {
		t.Fatalf("due work: %v, kicks %v", err, kicks.list())
	}
	s.recoveryNote(ctx, "acme/app", &dispatch.RepoFacts{}, findings, nil, nil, nil)
	if len(asker.asked) != 1 || len(db.checks) != 1 || db.checks[0].Open() {
		t.Fatalf("due work's run: %d asks, checks %+v", len(asker.asked), db.checks)
	}
}
