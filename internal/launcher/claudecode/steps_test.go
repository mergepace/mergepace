package claudecode

import (
	"strings"
	"testing"
)

// The kind's name on claude.ai is one: a routine, with no schedule.
func TestTitleIsRoutine(t *testing.T) {
	t.Parallel()
	if got := (&Kind{}).Spec().Title; got != "Claude Code routine" {
		t.Errorf("title %q", got)
	}
	for _, st := range (&Kind{}).Spec().Steps {
		if strings.Contains(strings.ToLower(st.Title+st.Text), "scheduled") {
			t.Errorf("step %q mentions a schedule", st.Title)
		}
	}
}
