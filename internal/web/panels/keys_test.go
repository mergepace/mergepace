package panels

import (
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/settings"
)

// Turning off that Mergepace opens an agent's pull request is kept as a
// choice, apart from nobody having set it.
func TestOpenPullsOffIsKept(t *testing.T) {
	t.Parallel()
	var st settings.Settings
	for _, c := range []struct {
		text    string
		on, off bool
	}{{on, true, false}, {off, false, true}, {on, true, false}} {
		if p := SetKey(&st, config.Config{}, "handoff.open_pull_request", c.text); p != "" || bool(st.OpenPulls) != c.on || bool(st.OpenPullsOff) != c.off {
			t.Errorf("%s: %q on %v off %v", c.text, p, st.OpenPulls, st.OpenPullsOff)
		}
	}
	if p := SetKey(&st, config.Config{}, "handoff.open_pull_request", "maybe"); p == "" || !bool(st.OpenPulls) || bool(st.OpenPullsOff) {
		t.Errorf("a value that isn't one: %q %+v", p, st)
	}
}

// branch_updates is saved as picked, "off" as "off" also where the server
// says off, so a person's "off" never turns on with the default (#1916).
func TestBranchUpdatesSavedAsPicked(t *testing.T) {
	t.Parallel()
	for _, server := range []string{"", "off", "on"} {
		base := config.Default()
		base.BranchUpdates = server
		for _, text := range []string{"off", "on"} {
			st := settings.From("acme/app", base)
			if problem := SetKey(&st, base, "branch_updates", text); problem != "" || st.BranchUpdates != text {
				t.Errorf("server %q, %s: saved %q (%s)", server, text, st.BranchUpdates, problem)
			}
		}
		st := settings.From("acme/app", base)
		if problem := SetKey(&st, base, "branch_updates", "maybe"); problem == "" || st.BranchUpdates != "" {
			t.Errorf("server %q: maybe saved %q", server, st.BranchUpdates)
		}
	}
}
