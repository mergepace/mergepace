package sim

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/route"
)

// The flaky-test scenarios of the no-stall checks (#4622, the last part of
// #3944): a test on main fails, passes when the same commit is run again,
// and later fails once more. They run the same invariants as every run
// (check.go), with a fifth: main red only in quarantined tests is not
// held as broken. The fake host says only what a CI host says (the job's
// attempts, the tests a failed attempt names, the re-run's webhook); the
// quarantine itself is Mergepace's own code (internal/route/flaky.go).

// flakyConfig is a run on one repository where 2 tests (one fewer than
// route.FlakyTogether: 3 or more get one grouped issue and no quarantine,
// #401) turn flaky on main's
// 2nd run, and fail once more from 3 hours on, for 45 minutes of main's
// runs.
func flakyConfig() Config {
	cfg := Defaults()
	cfg.Agents, cfg.Repos, cfg.Hours = 4, 1, 5
	cfg.Checks = true
	// The only failures are the flaky tests'.
	cfg.FailRate, cfg.CI.FailRate, cfg.CI.FlakyRate = 0, 0, 0
	cfg.FlakyMain = FlakyMain{Tests: route.FlakyTogether - 1, AgainAt: 3 * time.Hour}
	return cfg
}

// A flaky test that fails on main again doesn't stop anything: its tests
// are on the quarantine list, no fixer starts for them, new work isn't
// held (invariant 5), merges go on, and the next task handed out is the
// flaky test's issue. Reverting #3940's "doesn't count main as red"
// (Router.leaveQuarantined) makes the run fail: main is held as broken
// for as long as it stays red; checked on a scratch copy.
func TestFlakyTestOnMainDoesNotStopHandOuts(t *testing.T) {
	t.Parallel()
	rep := runScenario(t, flakyConfig())
	f := onlyFlaky(t, rep)
	wantTests := []string{"TestFlaky01", "TestFlaky02"}
	if !slices.Equal(f.Quarantined, wantTests) {
		t.Errorf("quarantine list %v, want %v:\n%s", f.Quarantined, wantTests, rep.Text())
	}
	if f.AgainAt == 0 {
		t.Fatalf("the tests never failed again on main:\n%s", rep.Text())
	}
	if f.FixMainAfter != 0 {
		t.Errorf("%d fix-main pull requests after the tests failed again: main was counted as red:\n%s", f.FixMainAfter, rep.Text())
	}
	if rep.Merges < 10 {
		t.Errorf("%d merges, want 10 or more:\n%s", rep.Merges, rep.Text())
	}
	if f.FlakyIssue == 0 {
		t.Fatalf("no flaky test issue was opened:\n%s", rep.Text())
	}
	// The flaky test's issue goes first: the task handed out after the
	// failure is that issue (or it was handed out already).
	if want := fmt.Sprintf("#%d", f.FlakyIssue); f.NextHandout != want && (f.IssueHandedOut == 0 || f.IssueHandedOut > f.AgainAt) {
		t.Errorf("the first task handed out after the failure was %q, want the flaky test's issue %s:\n%s", f.NextHandout, want, rep.Text())
	}
}

// Tests that fail together (route.FlakyTogether or more in one job) get one
// issue for the job and are not quarantined (#401): none of them is on the
// list, and when they fail again main counts as red, so a fixer starts.
// Quarantining them again (route.Router.quarantineFlaky) makes this fail.
func TestFlakyTestsThatFailTogetherAreNotQuarantined(t *testing.T) {
	t.Parallel()
	cfg := flakyConfig()
	cfg.FlakyMain = FlakyMain{Tests: route.FlakyTogether, AgainAt: 3 * time.Hour}
	rep := runScenario(t, cfg)
	f := onlyFlaky(t, rep)
	if len(f.Quarantined) != 0 {
		t.Errorf("quarantine list %v, want none for %d tests that failed together:\n%s", f.Quarantined, route.FlakyTogether, rep.Text())
	}
	if f.AgainAt == 0 {
		t.Fatalf("the tests never failed again on main:\n%s", rep.Text())
	}
	if f.FixMainAfter == 0 {
		t.Errorf("no fix-main pull request after tests that failed together failed on main: main wasn't counted as red:\n%s", rep.Text())
	}
}

// The same through a restart (Config.RestartAt): the list, the failed tests
// and the issues come from what the database keeps, so a test that failed
// before the restart is still quarantined after it.
func TestFlakyTestOnMainThroughARestart(t *testing.T) {
	t.Parallel()
	cfg := flakyConfig()
	cfg.RestartAt = 150 * time.Minute // after the tests passed on a re-run, before they fail again
	rep := runScenario(t, cfg)
	f := onlyFlaky(t, rep)
	// (A test leaves the list when an agent fixes it and its issue closes,
	// so the list may be shorter at the end than it was at the restart.)
	if len(f.Quarantined) == 0 {
		t.Errorf("the quarantine list is empty after the restart:\n%s", rep.Text())
	}
	if f.AgainAt <= cfg.RestartAt {
		t.Fatalf("the tests failed again at %s, before the restart at %s:\n%s", f.AgainAt, cfg.RestartAt, rep.Text())
	}
	if f.FixMainAfter != 0 {
		t.Errorf("%d fix-main pull requests after the tests failed again:\n%s", f.FixMainAfter, rep.Text())
	}
	if rep.MergesAfterRestart < 5 {
		t.Errorf("%d merges after the restart, want 5 or more:\n%s", rep.MergesAfterRestart, rep.Text())
	}
}

func onlyFlaky(t *testing.T, rep *Report) FlakyRepo {
	t.Helper()
	if len(rep.Flaky) != 1 {
		t.Fatalf("%d repositories in the flaky report, want 1:\n%s", len(rep.Flaky), rep.Text())
	}
	return rep.Flaky[0]
}

func TestConfigCheckFlakyMain(t *testing.T) {
	t.Parallel()
	for name, mod := range map[string]func(*Config){
		"no check loop": func(c *Config) { c.Checks = false },
		"too many":      func(c *Config) { c.FlakyMain.Tests = 31 },
		"negative":      func(c *Config) { c.FlakyMain.AgainAt = -time.Minute },
	} {
		cfg := flakyConfig()
		mod(&cfg)
		if err := cfg.check(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
