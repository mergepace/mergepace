package web

import (
	"context"
	"log/slog"
	"math"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/recovery/askwho"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// memHelperStore is helperuse.Store in memory.
type memHelperStore struct {
	mu   sync.Mutex
	next int64
	rows []helperuse.Suggestion
	runs map[string]time.Time
}

func (m *memHelperStore) SaveSuggestion(_ context.Context, s helperuse.Suggestion, now time.Time) (helperuse.Suggestion, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next++
	s.ID, s.State, s.Made = m.next, helperuse.StateWaiting, now
	m.rows = append(m.rows, s)
	return s, nil
}

func (m *memHelperStore) Suggestions(_ context.Context, repo string, use helperuse.Use, state helperuse.State, limit int) ([]helperuse.Suggestion, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []helperuse.Suggestion
	for i := len(m.rows) - 1; i >= 0; i-- {
		if r := m.rows[i]; r.Repo == repo && r.Use == use && r.State == state && len(out) < limit {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memHelperStore) DecideSuggestion(_ context.Context, repo string, id int64, state helperuse.State, by string, now time.Time) (helperuse.Suggestion, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, r := range m.rows {
		if r.ID == id && r.Repo == repo && r.State == helperuse.StateWaiting {
			m.rows[i].State, m.rows[i].DecidedBy, m.rows[i].DecidedAt = state, by, now
			return m.rows[i], nil
		}
	}
	return helperuse.Suggestion{}, helperuse.ErrDecided
}

func (m *memHelperStore) LastRun(_ context.Context, repo string, use helperuse.Use) (time.Time, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	at, ok := m.runs[repo+"|"+string(use)]
	return at, ok, nil
}

func (m *memHelperStore) MarkRun(_ context.Context, repo string, use helperuse.Use, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.runs == nil {
		m.runs = map[string]time.Time{}
	}
	m.runs[repo+"|"+string(use)] = at
	return nil
}

func (m *memHelperStore) state(id int64) (helperuse.State, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.rows {
		if r.ID == id {
			return r.State, r.DecidedBy
		}
	}
	return "", ""
}

// tokenUsage is the saved usage the report reads, in memory. It is the
// server's Usage store.
type tokenUsage struct {
	days  []store.UsageDay
	tasks []store.UsageTask
	runs  []store.UsageRun
	pulls []store.StatsPull
	reads int
}

func (u *tokenUsage) AddUsageReport(context.Context, usage.Report, store.UsageMeta) (int64, bool, error) {
	return 0, false, nil
}
func (u *tokenUsage) UsageDays(context.Context, []string, time.Time, time.Time) ([]store.UsageDay, error) {
	u.reads++
	return u.days, nil
}
func (u *tokenUsage) UsageTasks(context.Context, []string, time.Time, time.Time) ([]store.UsageTask, error) {
	return u.tasks, nil
}
func (u *tokenUsage) UsageRuns(context.Context, []string, time.Time, time.Time) ([]store.UsageRun, error) {
	return u.runs, nil
}
func (u *tokenUsage) UsagePulls(context.Context, string, []int) ([]store.UsagePull, error) {
	return nil, nil
}
func (u *tokenUsage) StatsPulls(context.Context, []string, time.Time, time.Time) ([]store.StatsPull, error) {
	return u.pulls, nil
}

func tokenNum(x float64) *float64 { return &x }

// someUsage is a repository with four weeks of usage: two roles, a
// strong task merged, a task set aside and a run that did nothing.
func someUsage(now time.Time) *tokenUsage {
	day := dayOfUTC(now).AddDate(0, 0, -3)
	return &tokenUsage{
		days: []store.UsageDay{
			{Day: day, Role: "builder", Usage: tokenNum(8e6), ThrownAway: map[string]float64{"given_back": 1e6}},
			{Day: day, Role: "reviewer", Usage: tokenNum(1e6)},
		},
		tasks: []store.UsageTask{
			{Task: "#40", Taken: day, Tier: "strong"},
			{Task: "#41", Taken: day, Tier: "light", SetAside: true},
		},
		runs:  []store.UsageRun{{Role: "builder", EndReason: "no_work"}, {Role: "builder", EndReason: "done"}},
		pulls: []store.StatsPull{{PR: 9, Task: "#40", Outcome: "merged", Ended: day}},
	}
}

func reportServer(t *testing.T, now *time.Time, asker askwho.Asker, helper string, uses config.HelperUses) (*Server, *fakeRecoveryStore, *memHelperStore, *tokenUsage) {
	t.Helper()
	s, db := recoveryServer(t, now, asker)
	s.Router = &route.Router{ConfigFor: func(string) (config.Config, error) {
		return config.Config{Recovery: config.Recovery{Helper: helper}, HelperUses: uses}, nil
	}}
	mem := &memHelperStore{}
	s.HelperUses = helperuse.Keeper{Store: mem}
	u := someUsage(*now)
	s.Usage = u
	return s, db, mem, u
}

const tokenAnswer = `{"suggestions":[
 {"kind":"setting","setting":"merge.max_per_hour","value":2,"numbers":[{"label":"tokens per merged pull request, strong","value":412000}]},
 {"kind":"role_text","role":"builder","text":"Run only the tests you touched first.","numbers":[{"label":"runs that did nothing","value":1}]},
 {"kind":"setting","setting":"merge","value":"always"},
 {"kind":"role_text","role":"owner","text":"x"}]}`

// Once a week per repository the helper is asked with the usage numbers
// and nothing else; of its answer only a setting Mergepace knows with a
// value it takes, and a known role's text, are kept, each waiting for a
// person; the run is saved, so the same week asks nothing again.
func TestTokenReportRunKeepsCheckedSuggestions(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	asker := &fakeAsker{answer: tokenAnswer}
	// Four suggestions are more than the three asked for: the answer is
	// refused whole (fail closed).
	s, db, mem, _ := reportServer(t, &now, asker, string(recovery.HelperHosted), config.HelperUses{})
	ctx := context.Background()
	next, err := s.tokenReportRun(ctx, "acme/app", now)
	if err != nil || len(asker.asked) != 1 || len(mem.rows) != 0 {
		t.Fatalf("too many suggestions: next %v err %v asked %d kept %d", next, err, len(asker.asked), len(mem.rows))
	}
	if !strings.Contains(asker.asked[0], recovery.TokenInstructions) || !strings.Contains(asker.asked[0], "strong: 1 merged") || !strings.Contains(asker.asked[0], "Runs that did nothing: 1") {
		t.Fatalf("the case:\n%s", asker.asked[0])
	}
	if len(db.counts) != 1 {
		t.Fatalf("counted %v checks, want 1", db.counts)
	}
	if _, found, _ := mem.LastRun(ctx, "acme/app", helperuse.TokenReport); !found {
		t.Fatal("the run wasn't saved: the next tick asks again")
	}

	// Three: the good two are kept, the bad one dropped.
	now = now.Add(helperuse.Week + tokenReportJitter)
	asker.answer = strings.Replace(tokenAnswer, ",\n {\"kind\":\"role_text\",\"role\":\"owner\",\"text\":\"x\"}", "", 1)
	next, err = s.tokenReportRun(ctx, "acme/app", now)
	if err != nil || len(mem.rows) != 2 || mem.rows[0].Change.Kind != helperuse.KindSetting || mem.rows[1].Change.Kind != helperuse.KindRoleText {
		t.Fatalf("kept %+v (err %v)", mem.rows, err)
	}
	for _, r := range mem.rows {
		if r.State != helperuse.StateWaiting {
			t.Fatalf("a suggestion isn't waiting: %+v", r)
		}
	}
	if !next.After(now.Add(helperuse.Week)) || next.After(now.Add(helperuse.Week+tokenReportJitter)) {
		t.Fatalf("next run %v, want a week on plus a jitter", next)
	}
	// Inside the week: no ask, no check, and it says when it is due.
	asked := len(asker.asked)
	again, err := s.tokenReportRun(ctx, "acme/app", now.Add(24*time.Hour))
	if err != nil || len(asker.asked) != asked || !again.Equal(next) {
		t.Fatalf("inside the week: asked %d more, next %v want %v (%v)", len(asker.asked)-asked, again, next, err)
	}
}

// With the switch off, rules only, no usage, a helper that doesn't answer
// or no checks left, nothing is kept; only a helper that didn't answer is
// tried again soon, and nothing but a real ask spends a check.
func TestTokenReportRunAsksOnlyWhenItShould(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	off := config.HelperUses{TokenReport: config.HelperUseOff}
	a := &fakeAsker{answer: `{"suggestions":[]}`}
	s, _, mem, _ := reportServer(t, &now, a, string(recovery.HelperHosted), off)
	if next, err := s.tokenReportRun(ctx, "acme/app", now); err != nil || len(a.asked) != 0 || !next.Equal(now.Add(tokenReportWaitFor)) {
		t.Fatalf("switch off: asked %d, next %v, %v", len(a.asked), next, err)
	}

	a = &fakeAsker{answer: `{"suggestions":[]}`}
	s, _, _, _ = reportServer(t, &now, a, string(recovery.HelperRules), config.HelperUses{})
	s.Recovery.Hosted = a
	if _, err := s.tokenReportRun(ctx, "acme/app", now); err != nil || len(a.asked) != 0 {
		t.Fatalf("rules only: asked %d, %v", len(a.asked), err)
	}

	a = &fakeAsker{answer: `{"suggestions":[]}`}
	s, db, _, u := reportServer(t, &now, a, string(recovery.HelperHosted), config.HelperUses{})
	u.days, u.pulls = nil, nil
	var logs strings.Builder
	s.Log = slog.New(slog.NewTextHandler(&logs, nil))
	if next, err := s.tokenReportRun(ctx, "acme/app", now); err != nil || len(a.asked) != 0 || len(db.counts) != 0 || !next.Equal(now.Add(tokenReportWaitFor)) {
		t.Fatalf("no usage: asked %d, counted %v, next %v, %v", len(a.asked), db.counts, next, err)
	}
	if !strings.Contains(logs.String(), "token report skipped") || !strings.Contains(logs.String(), "no saved usage") {
		t.Fatalf("no usage: the log doesn't say why nothing was asked:\n%s", logs.String())
	}

	a = &fakeAsker{err: context.DeadlineExceeded}
	s, _, mem, _ = reportServer(t, &now, a, string(recovery.HelperHosted), config.HelperUses{})
	if next, err := s.tokenReportRun(ctx, "acme/app", now); err != nil || !next.Equal(now.Add(tokenReportRetryFor)) || len(mem.rows) != 0 {
		t.Fatalf("no answer: next %v, kept %d, %v", next, len(mem.rows), err)
	}
	if _, found, _ := mem.LastRun(ctx, "acme/app", helperuse.TokenReport); found {
		t.Fatal("a run that got no answer was saved as done")
	}

	a = &fakeAsker{answer: `{"suggestions":[]}`, perMonth: 1}
	s, _, mem, _ = reportServer(t, &now, a, string(recovery.HelperHosted), config.HelperUses{})
	s.tokenReportRun(ctx, "acme/app", now)
	mem.runs = nil // another week
	if next, _ := s.tokenReportRun(ctx, "acme/app", now); len(a.asked) != 1 || !next.Equal(now.Add(tokenReportRetryFor)) {
		t.Fatalf("past the month's checks: asked %d, next %v", len(a.asked), next)
	}
}

// Each repository has its own jitter, the same every time, so repositories
// don't all come due in one tick.
func TestTokenReportAtSpreadsRepositories(t *testing.T) {
	t.Parallel()
	last := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	seen := map[time.Time]bool{}
	for _, r := range []string{"acme/a", "acme/b", "acme/c", "acme/d", "acme/e", "acme/f"} {
		at := tokenReportAt(r, last)
		if at.Before(last.Add(helperuse.Week)) || !at.Before(last.Add(helperuse.Week+tokenReportJitter)) || !at.Equal(tokenReportAt(strings.ToUpper(r), last)) {
			t.Fatalf("%s: %v", r, at)
		}
		seen[at] = true
	}
	if len(seen) < 3 {
		t.Fatalf("only %d different times for 6 repositories", len(seen))
	}
}

// The numbers the helper reads are the rollups': tokens by role, merged
// pull requests by their task's tier, runs that did nothing and tasks set
// aside; a tier with nothing reported is "not known", never zero.
func TestTokenFactsOfSumsTheRollups(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	u := someUsage(now)
	merged := mergedIn(u.pulls, dayOfUTC(now).AddDate(0, 0, -28), dayOfUTC(now))
	cols := map[int]store.UsagePull{9: {PR: 9, Usage: tokenNum(400000), ReviewRounds: 2}}
	f := tokenFactsOf(u.days, u.tasks, u.runs, merged, cols, dayOfUTC(now).AddDate(0, 0, -28))
	if f.TotalTokens != 9e6 || f.ThrownAway != 1e6 || f.EmptyRuns != 1 || f.GivenBack != 1 {
		t.Fatalf("totals %+v", f)
	}
	if len(f.Tiers) != 1 || f.Tiers[0].Name != "strong" || f.Tiers[0].Tokens != 400000 || f.Tiers[0].Rounds != 2 || !f.Tiers[0].Known {
		t.Fatalf("tiers %+v", f.Tiers)
	}
	if len(f.Roles) != 2 || f.Roles[0].Name != "builder" || f.Roles[0].Tokens != 8e6 || f.Roles[0].Merged != 2 {
		t.Fatalf("roles %+v", f.Roles)
	}
	f = tokenFactsOf(u.days, u.tasks, u.runs, merged, nil, dayOfUTC(now).AddDate(0, 0, -28))
	if f.Tiers[0].Known {
		t.Fatalf("a tier without reported usage is known: %+v", f.Tiers[0])
	}
	if !(recovery.TokenFacts{}).Empty() || f.Empty() {
		t.Fatal("Empty")
	}
}

// Only a setting Mergepace knows, other than the role's text, with a value
// of its kind that passes its own checks, may be suggested; a number read
// from JSON becomes the setting's whole number.
func TestTokenSettingChecked(t *testing.T) {
	t.Parallel()
	if name, v, ok := tokenSetting("merge.max_per_hour", float64(2)); !ok || name != levels.MaxPerHour || v != 2 {
		t.Fatalf("a whole number: %v %v %v", name, v, ok)
	}
	for _, c := range []struct {
		setting string
		value   any
	}{
		{"nothing.here", 2.0},
		{string(levels.Instructions), "text"},
		{"merge.max_per_hour", 2.5},
		{"merge.max_per_hour", "two"},
		{"merge.max_per_hour", nil},
		{"merge.max_per_hour", math.Inf(1)},
		{"merge.max_per_hour", -5.0},
		{"merge.max_per_hour", []any{1.0}},
	} {
		if tokenSettingOK(c.setting, c.value) {
			t.Errorf("%q = %v was accepted", c.setting, c.value)
		}
	}
}

// On a server that has CPU all the time the scheduler's loop runs the
// weekly runs: they start by themselves, once a week, and no
// other job on it runs with them. In requests mode they wait for a tick.
func TestWeeklySuggestionsStartByThemselves(t *testing.T) {
	t.Parallel()
	for _, mode := range []duework.Mode{duework.Always, duework.Requests} {
		synctest.Test(t, func(t *testing.T) {
			now := time.Now()
			asker := &fakeAsker{answer: `{"suggestions":[]}`}
			s, _, mem, _ := reportServer(t, &now, asker, string(recovery.HelperHosted), config.HelperUses{})
			s.Now = time.Now
			s.Background = mode
			s.Settings = &settings.Store{Base: config.Default()}
			s.deployRepos = func(context.Context) ([]string, error) { return []string{"acme/app"}, nil }
			due, err := duework.New(newMemDueWork(), duework.Options{Holder: "copy-a", Now: time.Now, Log: slog.New(slog.DiscardHandler)})
			if err != nil {
				t.Fatal(err)
			}
			s.Due = due
			others := 0
			if err := due.Register(duework.Job{Name: "another job", Run: func(_ context.Context, _ string, now time.Time) (time.Time, error) {
				others++
				return now.Add(time.Minute), nil
			}}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); s.KeepTokenReports(ctx) }()
			looped := make(chan struct{})
			if mode == duework.Always {
				go func() { defer close(looped); due.Loop(ctx, 1, nil) }()
			} else {
				close(looped)
			}
			time.Sleep(5 * time.Minute)
			synctest.Wait()
			early := len(asker.asked)
			time.Sleep(24 * time.Hour)
			synctest.Wait()
			cancel()
			<-done
			<-looped
			want := 2 // the token report and the prompt suggestions
			if mode == duework.Requests {
				want = 0
			}
			if early != want || len(asker.asked) != want || others != 0 {
				t.Errorf("%s: asked %d times soon after the start and %d in a day, want %d; another job ran %d times", mode, early, len(asker.asked), want, others)
			}
			if _, found, _ := mem.LastRun(t.Context(), "acme/app", helperuse.PromptSuggestions); found != (want > 0) {
				t.Errorf("%s: the week's run saved: %v", mode, found)
			}
		})
	}
}

// A job that can't be registered is an error: its feature never runs.
func TestRegisterDueRefusalIsAnError(t *testing.T) {
	t.Parallel()
	var buf strings.Builder
	log := slog.New(slog.NewTextHandler(&buf, nil))
	due, err := duework.New(new(store.DB), duework.Options{Holder: "a", Log: log})
	if err != nil {
		t.Fatal(err)
	}
	if registerDue(due, log, "", nil, nil) {
		t.Fatal("a job with no run was registered")
	}
	if !strings.Contains(buf.String(), "level=ERROR") {
		t.Fatalf("not logged as an error: %s", buf.String())
	}
}
