package settings

import (
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

// #1918: a person's choice on the repository's page, on or off, leaves the
// re-run to nobody's default; with none saved it is Mergepace's default.
// What a settings file turns on stays on.
func TestRerunChoiceLeavesNoDefault(t *testing.T) {
	t.Parallel()
	base := config.Default()
	off := false
	for _, tc := range []struct {
		name string
		st   Settings
		left map[string]bool
		on   map[string]bool
	}{
		{"nothing saved", Settings{}, map[string]bool{config.RerunFailedOnMainKey: true, config.RerunStoppedOnPullsKey: true, config.RerunReportedFlakyOnPullsKey: true}, nil},
		{"stopped off", Settings{RerunStoppedOff: true}, map[string]bool{config.RerunFailedOnMainKey: true, config.RerunReportedFlakyOnPullsKey: true}, nil},
		{"flaky off", Settings{RerunFlakyOff: true}, map[string]bool{config.RerunFailedOnMainKey: true, config.RerunStoppedOnPullsKey: true}, nil},
		{"main off", Settings{RerunFailedOnMain: &off}, map[string]bool{config.RerunStoppedOnPullsKey: true, config.RerunReportedFlakyOnPullsKey: true}, nil},
		{"stopped on", Settings{RerunStopped: true}, map[string]bool{config.RerunFailedOnMainKey: true, config.RerunReportedFlakyOnPullsKey: true}, map[string]bool{config.RerunStoppedOnPullsKey: true}},
	} {
		c := tc.st.Apply(base)
		for _, key := range config.RerunKeys {
			if got := c.RerunDefault(key); got != tc.left[key] {
				t.Errorf("%s: %s left to the default %v, want %v", tc.name, key, got, tc.left[key])
			}
		}
		if c.CI.RerunStoppedOnPulls != tc.on[config.RerunStoppedOnPullsKey] {
			t.Errorf("%s: stopped on %v", tc.name, c.CI.RerunStoppedOnPulls)
		}
	}
	// The server's file turns it on: the page's off doesn't turn it off.
	server := config.Default()
	server.CI.RerunStoppedOnPulls = true
	if c := (Settings{RerunStoppedOff: true}).Apply(server); !c.CI.RerunStoppedOnPulls {
		t.Error("the page's off turned off what the server's file turns on")
	}
}

// A lock that holds ci.rerun_failed_on_main off, or allows only stricter
// with no server value, keeps the default off for every repository.
func TestRerunDefaultHeldOffBySettingsLock(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{config.LockLocked, config.LockStricter} {
		base := config.Default()
		base.Lock.Modes = map[string]string{"ci.rerun_failed_on_main": mode}
		if c := (Settings{}).Apply(base); c.RerunDefault(config.RerunFailedOnMainKey) {
			t.Errorf("mode %s: left to the default", mode)
		}
	}
}
