package why

import "testing"

func TestHoldLine(t *testing.T) {
	t.Parallel()
	check := func(code string, limit int, want string) {
		t.Helper()
		if got := HoldLine(code, limit); got != want {
			t.Errorf("HoldLine(%q, %d) = %q, want %q", code, limit, got, want)
		}
	}
	check("most_agents", 3, "Waiting for a free agent: 3 of 3 are working.")
	check("most_agents", 0, "Waiting for a free agent: all of them are working.")
	check("review_parallel", 2, "Waiting for a free reviewer: 2 of 2 are working.")
	check("budget", 5, "")
}
