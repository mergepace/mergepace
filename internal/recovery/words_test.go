package recovery

import (
	"strings"
	"testing"
)

// Words says a stuck kind or watchdog invariant in the case's fixed words,
// for people (the Needs-you item's Why), never the kind's own token.
func TestWords(t *testing.T) {
	t.Parallel()
	got := []string{Words("main_red"), Words("idle_team"), Words("new_kind"), Words("<b>")}
	want := []string{"tests fail on main", "ready tasks wait and no agent works", "stuck (new_kind)", "stuck"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("Words = %q, want %q", got, want)
	}
}
