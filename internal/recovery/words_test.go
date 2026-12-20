package recovery

import "testing"

// Words says a stuck kind or watchdog invariant in the case's fixed words,
// for people (the Needs-you item's Why), never the kind's own token.
func TestWords(t *testing.T) {
	t.Parallel()
	for kind, want := range map[string]string{"main_red": "tests fail on main", "idle_team": "ready tasks wait and no agent works", "new_kind": "stuck (new_kind)", "<b>": "stuck"} {
		if got := Words(kind); got != want {
			t.Errorf("Words(%q) = %q, want %q", kind, got, want)
		}
	}
}
