package taskhelp

import "testing"

func TestDropped(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"Won't do", "Won’t do", "CANCELLED", "Declined", "Marked as duplicate"} {
		if !Dropped(name) {
			t.Errorf("%q reads as work that was done", name)
		}
	}
	for _, name := range []string{"Done", "complete", "Released", ""} {
		if Dropped(name) {
			t.Errorf("%q reads as work that was dropped", name)
		}
	}
}
