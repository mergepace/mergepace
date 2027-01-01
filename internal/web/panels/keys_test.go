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
