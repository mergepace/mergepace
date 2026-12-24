package why

import "testing"

func TestHoldLine(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		code  string
		limit int
		want  string
	}{
		{"most_agents", 3, "Waiting for a free agent: 3 of 3 are working."},
		{"most_agents", 0, "Waiting for a free agent: all of them are working."},
		{"review_parallel", 2, "Waiting for a free reviewer: 2 of 2 are working."},
		{"budget", 5, ""},
	} {
		if got := HoldLine(c.code, c.limit); got != c.want {
			t.Errorf("HoldLine(%q, %d) = %q, want %q", c.code, c.limit, got, c.want)
		}
	}
}
