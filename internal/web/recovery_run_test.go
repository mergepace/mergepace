package web

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/recovery/askwho"
	"github.com/mergepace/mergepace/internal/recovery/savedfacts"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/watchdog"
)

// fakeRecoveryStore keeps recovery's state in memory, one open check per
// repository, as the database does.
type fakeRecoveryStore struct {
	mu     sync.Mutex
	checks []store.RecoveryCheck
	counts map[string]int
}

func (f *fakeRecoveryStore) OpenRecoveryCheck(_ context.Context, repo, key, helper, conn string, due, now time.Time) (int64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.checks {
		if c.Repo == repo && c.Open() {
			return 0, false, nil
		}
	}
	id := int64(len(f.checks) + 1)
	f.checks = append(f.checks, store.RecoveryCheck{ID: id, Repo: repo, Opened: now, Due: due, StuckKey: key, Helper: helper, Connection: conn})
	return id, true, nil
}

func (f *fakeRecoveryStore) CloseRecoveryCheck(_ context.Context, id int64, end store.RecoveryEnd, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := &f.checks[id-1]
	if !c.Open() {
		return store.ErrRecoveryNotOpen
	}
	c.Closed, c.Answer, c.Action, c.Target, c.Sure, c.Decision, c.Result, c.Told = now, end.Answer, end.Action, end.Target, end.Sure, end.Decision, end.Result, end.Told
	return nil
}

func (f *fakeRecoveryStore) LastRecoveryCheck(_ context.Context, repo string) (store.RecoveryCheck, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.checks) - 1; i >= 0; i-- {
		if f.checks[i].Repo == repo {
			return f.checks[i], true, nil
		}
	}
	return store.RecoveryCheck{}, false, nil
}

func (f *fakeRecoveryStore) CountModelCheck(_ context.Context, conn string, perMonth int, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.counts == nil {
		f.counts = map[string]int{}
	}
	if f.counts[conn] >= perMonth {
		return false, nil
	}
	f.counts[conn]++
	return true, nil
}

type fakeAsker struct {
	answer   string
	err      error
	asked    []string
	perMonth int // the host's checks a month; 0 means 1000 here
}

func (a *fakeAsker) ChecksAMonth() int {
	if a.perMonth == 0 {
		return 1000
	}
	return a.perMonth
}

func (a *fakeAsker) Ask(_ context.Context, _, _, system, user string) (string, error) {
	a.asked = append(a.asked, system+"\n"+user)
	return a.answer, a.err
}

func (a *fakeAsker) Name(string) string { return "the test model" }

func recoveryServer(t *testing.T, now *time.Time, asker askwho.Asker) (*Server, *fakeRecoveryStore) {
	t.Helper()
	db := &fakeRecoveryStore{}
	s := &Server{Recovery: Recovery{Store: db, Hosted: asker}, Log: slog.New(slog.DiscardHandler)}
	s.Now = func() time.Time { return *now }
	return s, db
}

// A watchdog finding whose self-heal didn't help makes a check due: the
// hosted model is asked once with the case (no outside text), its cause
// is told as a held line while the same things are stuck, the check is
// saved closed, and no second check opens for the same stuck things.
func TestRecoveryTellsTheHelpersCause(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	asker := &fakeAsker{answer: `{"cause":"The builder ends at once; its sign-in may have expired.","action":"ask_person","sure":"medium"}`}
	s, db := recoveryServer(t, &now, asker)
	cfg := config.Config{Recovery: config.Recovery{Helper: string(recovery.HelperHosted)}}
	findings := []watchdog.Finding{{Invariant: watchdog.IdleTeam, Since: now.Add(-time.Hour), NeedsYou: "Needs you: ready tasks wait and no agent works"}}
	facts := savedfacts.From(dispatch.RepoFacts{PaceTarget: 3, DailyStarts: 24}, findings, now)

	if err := s.recoveryCheckFor(context.Background(), "acme/app", cfg, facts); err != nil {
		t.Fatal(err)
	}
	if len(asker.asked) != 1 || !strings.Contains(asker.asked[0], "ready tasks wait and no agent works") || strings.Contains(asker.asked[0], "Needs you:") {
		t.Fatalf("asked: %q", asker.asked)
	}
	c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app")
	if c.Open() || c.Decision != "tell" || c.Action != string(recovery.AskPerson) || c.Helper != string(recovery.HelperHosted) {
		t.Fatalf("saved check: %+v", c)
	}
	line := s.recoveryHeldLine(context.Background(), "acme/app", recovery.StuckKey(facts), now)
	if line != `Stuck. Suggested by the test model: “The builder ends at once; its sign-in may have expired.”` {
		t.Fatalf("held line %q", line)
	}
	if s.recoveryHeldLine(context.Background(), "acme/app", "other stuck things", now) != "" {
		t.Fatal("cause told for other stuck things")
	}
	// The same stuck things later: no new check.
	now = now.Add(2 * time.Hour)
	facts.Now = now
	if err := s.recoveryCheckFor(context.Background(), "acme/app", cfg, facts); err != nil || len(asker.asked) != 1 {
		t.Fatalf("checked again for the same stuck things: %v, %d asks", err, len(asker.asked))
	}
}

// Fix mode with no saved tries (no database) tells: nothing is done.
func TestRecoveryFixTellsForNow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	asker := &fakeAsker{answer: `{"cause":"Merge it again.","action":"recheck_merge","target":"PR #4","sure":"high"}`}
	s, db := recoveryServer(t, &now, asker)
	cfg := config.Config{Recovery: config.Recovery{Mode: string(recovery.ModeFix), Helper: string(recovery.HelperHosted)}}
	findings := []watchdog.Finding{{Invariant: watchdog.ApprovedNotMerged, PR: 4, Since: now.Add(-time.Hour), NeedsYou: "x"}}
	if err := s.recoveryCheckFor(context.Background(), "acme/app", cfg, savedfacts.From(dispatch.RepoFacts{}, findings, now)); err != nil {
		t.Fatal(err)
	}
	c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app")
	if c.Decision != "tell" || !strings.Contains(c.Result, "would recheck_merge PR #4") {
		t.Fatalf("saved check: %+v", c)
	}
}

// A helper that fails, or the month's checks used up, tells with the
// rules' words: no cause line, the check still closes.
func TestRecoveryHelperFailureTellsWithRules(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	for name, asker := range map[string]*fakeAsker{
		"error":   {err: errors.New("the service answered 503")},
		"garbage": {answer: "Sure! Merge everything."},
	} {
		t.Run(name, func(t *testing.T) {
			s, db := recoveryServer(t, &now, asker)
			cfg := config.Config{Recovery: config.Recovery{Helper: string(recovery.HelperHosted)}}
			findings := []watchdog.Finding{{Invariant: watchdog.IdleTeam, Since: now.Add(-time.Hour), NeedsYou: "x"}}
			facts := savedfacts.From(dispatch.RepoFacts{}, findings, now)
			if err := s.recoveryCheckFor(context.Background(), "acme/app", cfg, facts); err != nil {
				t.Fatal(err)
			}
			c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app")
			if c.Open() || c.Action != string(recovery.AskPerson) {
				t.Fatalf("saved check: %+v", c)
			}
			if s.recoveryHeldLine(context.Background(), "acme/app", recovery.StuckKey(facts), now) != "" {
				t.Fatal("a cause was told from a failed or refused answer")
			}
		})
	}
	s, db := recoveryServer(t, &now, &fakeAsker{answer: `{"cause":"x","action":"ask_person","sure":"low"}`})
	db.counts = map[string]int{"hosted:acme": 1}
	cfg := config.Config{Recovery: config.Recovery{Helper: string(recovery.HelperHosted), ChecksAMonth: 1}}
	findings := []watchdog.Finding{{Invariant: watchdog.IdleTeam, Since: now.Add(-time.Hour), NeedsYou: "x"}}
	if err := s.recoveryCheckFor(context.Background(), "acme/app", cfg, savedfacts.From(dispatch.RepoFacts{}, findings, now)); err != nil {
		t.Fatal(err)
	}
	if a := s.Recovery.Hosted.(*fakeAsker); len(a.asked) != 0 {
		t.Fatal("asked past the month's checks")
	}
}

// Rules only, or a helper this server doesn't offer, asks nobody; nothing
// due asks nobody; a check open on another copy isn't doubled.
func TestRecoveryAsksOnlyWhenDueAndOffered(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	asker := &fakeAsker{answer: `{"cause":"x","action":"ask_person","sure":"low"}`}
	tried := []watchdog.Finding{{Invariant: watchdog.IdleTeam, Since: now.Add(-time.Hour), NeedsYou: "x"}}
	untried := []watchdog.Finding{{Invariant: watchdog.IdleTeam, Since: now.Add(-time.Minute)}}

	s, db := recoveryServer(t, &now, asker)
	// Rules set (unset is the hosted model on a server with one:
	// TestRecoveryHostedDefault).
	for _, cfg := range []config.Config{{Recovery: config.Recovery{Helper: string(recovery.HelperRules)}}, {Recovery: config.Recovery{Helper: string(recovery.HelperModel), Connection: "c-1"}}, {Recovery: config.Recovery{Helper: string(recovery.HelperAgent), Connection: "l-1"}}} {
		if err := s.recoveryCheckFor(context.Background(), "acme/"+cfg.Recovery.Helper+"x", cfg, savedfacts.From(dispatch.RepoFacts{}, tried, now)); err != nil {
			t.Fatal(err)
		}
	}
	if len(asker.asked) != 0 {
		t.Fatalf("asked with no offered helper: %d", len(asker.asked))
	}
	cfg := config.Config{Recovery: config.Recovery{Helper: string(recovery.HelperHosted)}}
	if err := s.recoveryCheckFor(context.Background(), "acme/quiet", cfg, savedfacts.From(dispatch.RepoFacts{}, untried, now)); err != nil || len(asker.asked) != 0 {
		t.Fatalf("asked with nothing due: %v", err)
	}
	if _, _, err := db.OpenRecoveryCheck(context.Background(), "acme/busy", "k", "rules", "", now.Add(time.Hour), now); err != nil {
		t.Fatal(err)
	}
	if err := s.recoveryCheckFor(context.Background(), "acme/busy", cfg, savedfacts.From(dispatch.RepoFacts{}, tried, now)); err != nil || len(asker.asked) != 0 {
		t.Fatalf("asked while another check was open: %v", err)
	}
}

// A check left open by a copy that stopped is closed once it is older than
// the helper could take, so recovery doesn't stop for the repository.
func TestRecoveryClosesAnAbandonedCheck(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	asker := &fakeAsker{answer: `{"cause":"x","action":"ask_person","sure":"low"}`}
	s, db := recoveryServer(t, &now, asker)
	cfg := config.Config{Recovery: config.Recovery{Helper: string(recovery.HelperHosted)}}
	if _, _, err := db.OpenRecoveryCheck(context.Background(), "acme/app", "old", "hosted", "", now.Add(-59*time.Minute), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	findings := []watchdog.Finding{{Invariant: watchdog.IdleTeam, Since: now.Add(-time.Hour), NeedsYou: "x"}}
	if err := s.recoveryCheckFor(context.Background(), "acme/app", cfg, savedfacts.From(dispatch.RepoFacts{}, findings, now)); err != nil {
		t.Fatal(err)
	}
	if db.checks[0].Open() || !strings.HasPrefix(db.checks[0].Result, "abandoned") {
		t.Fatalf("old check: %+v", db.checks[0])
	}
	if len(asker.asked) != 1 {
		t.Fatalf("asked %d times, want 1 after the abandoned check closed", len(asker.asked))
	}
	// A check still within its time is left alone.
	s2, db2 := recoveryServer(t, &now, asker)
	db2.OpenRecoveryCheck(context.Background(), "acme/app", "old", "hosted", "", now.Add(time.Minute), now.Add(-10*time.Second))
	if err := s2.recoveryCheckFor(context.Background(), "acme/app", cfg, savedfacts.From(dispatch.RepoFacts{}, findings, now)); err != nil || !db2.checks[0].Open() {
		t.Fatalf("closed a running check: %v %+v", err, db2.checks[0])
	}
}

// The host's monthly number caps the hosted model: a repository setting
// above it doesn't raise it, and a host that gives none allows no checks.
func TestRecoveryHostedLimitIsTheHosts(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	findings := []watchdog.Finding{{Invariant: watchdog.IdleTeam, Since: now.Add(-time.Hour), NeedsYou: "x"}}
	for name, tc := range map[string]struct {
		host, used int
		asks       int
	}{
		"setting above the host's": {host: 2, used: 2, asks: 0},
		"under the host's":         {host: 2, used: 1, asks: 1},
		"host gives none":          {host: -1, used: 0, asks: 0},
	} {
		t.Run(name, func(t *testing.T) {
			asker := &fakeAsker{answer: `{"cause":"x","action":"ask_person","sure":"low"}`, perMonth: tc.host}
			if tc.host < 0 {
				asker.perMonth = 0
				s, _ := recoveryServer(t, &now, hostless{asker})
				cfg := config.Config{Recovery: config.Recovery{Helper: string(recovery.HelperHosted), ChecksAMonth: 1000}}
				if err := s.recoveryCheckFor(context.Background(), "acme/app", cfg, savedfacts.From(dispatch.RepoFacts{}, findings, now)); err != nil {
					t.Fatal(err)
				}
				if len(asker.asked) != tc.asks {
					t.Fatalf("asked %d", len(asker.asked))
				}
				return
			}
			s, db := recoveryServer(t, &now, asker)
			db.counts = map[string]int{"hosted:acme": tc.used}
			cfg := config.Config{Recovery: config.Recovery{Helper: string(recovery.HelperHosted), ChecksAMonth: 1000}}
			if err := s.recoveryCheckFor(context.Background(), "acme/app", cfg, savedfacts.From(dispatch.RepoFacts{}, findings, now)); err != nil {
				t.Fatal(err)
			}
			if len(asker.asked) != tc.asks {
				t.Fatalf("asked %d, want %d", len(asker.asked), tc.asks)
			}
		})
	}
}

// hostless is a helper with no monthly number from the host.
type hostless struct{ a *fakeAsker }

func (h hostless) Ask(ctx context.Context, repo, conn, system, user string) (string, error) {
	return h.a.Ask(ctx, repo, conn, system, user)
}
func (h hostless) Name(c string) string { return h.a.Name(c) }

// The told line is saved with the check: a fresh server on the same store
// (a restart, another copy) shows it while the same things are stuck.
func TestRecoveryToldLineSurvivesARestart(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	asker := &fakeAsker{answer: `{"cause":"Builds end at once.","action":"ask_person","sure":"medium"}`}
	s, db := recoveryServer(t, &now, asker)
	cfg := config.Config{Recovery: config.Recovery{Helper: string(recovery.HelperHosted)}}
	findings := []watchdog.Finding{{Invariant: watchdog.IdleTeam, Since: now.Add(-time.Hour), NeedsYou: "x"}}
	facts := savedfacts.From(dispatch.RepoFacts{}, findings, now)
	if err := s.recoveryCheckFor(context.Background(), "acme/app", cfg, facts); err != nil {
		t.Fatal(err)
	}
	fresh, _ := recoveryServer(t, &now, asker)
	fresh.Recovery.Store = db
	want := `Stuck. Suggested by the test model: “Builds end at once.”`
	if got := fresh.recoveryHeldLine(context.Background(), "acme/app", recovery.StuckKey(facts), now); got != want {
		t.Fatalf("after a restart: %q", got)
	}
	if got := fresh.recoveryHeldLine(context.Background(), "acme/app", "other things", now); got != "" {
		t.Fatalf("told for other stuck things: %q", got)
	}
	if got := fresh.recoveryHeldLine(context.Background(), "acme/app", recovery.StuckKey(facts), now.Add(25*time.Hour)); got != "" {
		t.Fatalf("told after a day: %q", got)
	}
}

// An unreadable setting must not consume a fixer ask: the next run still
// reads it. With recovery off the ask is dropped.
func TestRecoveryNoteKeepsTheFixerAskWhenSettingsFail(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s, _, _, _, _ := threeActionServer(t, now, false)
	fail := true
	s.Router = &route.Router{Src: &fakeSuites{}, ConfigFor: func(string) (config.Config, error) {
		if fail {
			return config.Config{}, errors.New("settings unavailable")
		}
		return config.Config{Recovery: config.Recovery{Mode: string(recovery.ModeFix)}}, nil
	}}
	s.askRecoveryFix("acme/app", 5, "abc")
	f := &dispatch.RepoFacts{}
	s.recoveryNote(context.Background(), "acme/app", f, nil, nil, nil, nil)
	if len(f.RecoveryFix) != 0 {
		t.Fatalf("handed over on a settings error: %v", f.RecoveryFix)
	}
	fail = false
	f = &dispatch.RepoFacts{}
	s.recoveryNote(context.Background(), "acme/app", f, nil, nil, nil, nil)
	if f.RecoveryFix[5] != "abc" {
		t.Fatalf("the ask was lost: %v", f.RecoveryFix)
	}
}
