package web

import (
	"testing"

	"github.com/mergepace/mergepace/internal/github"
)

// The failed CI check is named from the failed runs the CI read carried;
// a cancelled sibling never reaches Failed, so it can't hide the failed
// one (#328).
func TestFailedJob(t *testing.T) {
	t.Parallel()
	one := []github.FailedCheck{{Name: "test (rest)", URL: "https://git.example/job/1"}}
	for name, c := range map[string]struct {
		in       []github.FailedCheck
		more     bool
		wantName string
		wantURL  string
	}{
		"none":   {nil, false, "", ""},
		"one":    {one, false, "test (rest)", "https://git.example/job/1"},
		"two":    {append(one[:1:1], github.FailedCheck{Name: "lint"}), false, "test (rest) and 1 more", "https://git.example/job/1"},
		"unread": {one, true, "test (rest) and others", "https://git.example/job/1"},
	} {
		n, u := failedJob(c.in, c.more)
		if n != c.wantName || u != c.wantURL {
			t.Errorf("%s: got %q %q, want %q %q", name, n, u, c.wantName, c.wantURL)
		}
	}
}
