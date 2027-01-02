package config

import "testing"

// #1918: a server's file that leaves a re-run out leaves it to Mergepace's
// default; true or false there is somebody's choice, and false keeps the
// default off. An unknown key is never left to the default.
func TestRerunDefault(t *testing.T) {
	t.Parallel()
	for _, key := range RerunKeys {
		if !Default().RerunDefault(key) {
			t.Errorf("%s: the defaults don't leave it to Mergepace's default", key)
		}
	}
	if Default().RerunDefault("ci.rerun_everything") {
		t.Error("a key that isn't a re-run is left to the default")
	}
	for _, tc := range []struct {
		body string
		left map[string]bool
	}{
		{"pace:\n  max_agents: 3\n", map[string]bool{RerunFailedOnMainKey: true, RerunStoppedOnPullsKey: true, RerunReportedFlakyOnPullsKey: true}},
		{"ci:\n  runners: 2\n", map[string]bool{RerunFailedOnMainKey: true, RerunStoppedOnPullsKey: true, RerunReportedFlakyOnPullsKey: true}},
		{"ci:\n  rerun_failed_on_main: false\n", map[string]bool{RerunStoppedOnPullsKey: true, RerunReportedFlakyOnPullsKey: true}},
		{"ci:\n  rerun_stopped_on_pulls: false\n  rerun_reported_flaky_on_pulls: true\n", map[string]bool{RerunFailedOnMainKey: true}},
		{"ci:\n  rerun_failed_on_main: true\n", map[string]bool{RerunStoppedOnPullsKey: true, RerunReportedFlakyOnPullsKey: true}},
	} {
		c, err := parse(Default(), "x.yml", []byte(tc.body))
		if err != nil {
			t.Fatalf("%q: %v", tc.body, err)
		}
		for _, key := range RerunKeys {
			if got := c.RerunDefault(key); got != tc.left[key] {
				t.Errorf("%q: %s left to the default %v, want %v", tc.body, key, got, tc.left[key])
			}
		}
	}
}

// A lock or "only stricter" on ci.rerun_failed_on_main without a value of
// the server's own holds the default off (defaults design, section 2,
// rule 3); an open lock doesn't.
func TestRerunDefaultHeldOffByLock(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{LockLocked, LockStricter} {
		c, err := parse(Default(), "x.yml", []byte("lock:\n  ci.rerun_failed_on_main: {mode: "+mode+"}\n"))
		if err != nil {
			t.Fatalf("mode %s: %v", mode, err)
		}
		on, held := c.LockedRerunFailedOnMain(false)
		c.CI.RerunFailedOnMain, c.CI.RerunFailedOnMainHeldOff = on, held
		if c.RerunDefault(RerunFailedOnMainKey) {
			t.Errorf("mode %s: left to the default under the lock", mode)
		}
	}
	on, held := Default().LockedRerunFailedOnMain(false)
	c := Default()
	c.CI.RerunFailedOnMain, c.CI.RerunFailedOnMainHeldOff = on, held
	if !c.RerunDefault(RerunFailedOnMainKey) {
		t.Error("an open lock holds the default off")
	}
}

// A repository's own file keeps a re-run off with false, or any value that
// isn't true, or when it can't be read (fail closed); a file without the
// key keeps nothing off, and true keeps nothing off either.
func TestRepoRerunOff(t *testing.T) {
	t.Parallel()
	big := make([]byte, maxRepoFile+1)
	for _, tc := range []struct {
		body string
		off  bool
	}{
		{"", false},
		{"pace:\n  max_agents: 3\n", false},
		{"ci:\n  runners: 2\n", false},
		{"ci:\n  rerun_stopped_on_pulls: false\n", true},
		{"ci:\n  rerun_stopped_on_pulls: true\n", false},
		{"ci:\n  rerun_stopped_on_pulls: \"true\"\n", true},
		{"ci:\n  rerun_stopped_on_pulls: maybe\n", true},
		{"ci: [not, a, map\n", true},
		{string(big), true},
	} {
		if got := RepoRerunOff([]byte(tc.body), RerunStoppedOnPullsKey); got != tc.off {
			t.Errorf("%.40q: off %v, want %v", tc.body, got, tc.off)
		}
	}
	if !RepoRerunOff([]byte("ci:\n  runners: 2\n"), "rerun_stopped_on_pulls") {
		t.Error("a key without ci. isn't kept off")
	}
	if RepoRerunOff([]byte("ci:\n  rerun_failed_on_main: false\n"), RerunStoppedOnPullsKey) {
		t.Error("one re-run's false keeps another off")
	}
}
