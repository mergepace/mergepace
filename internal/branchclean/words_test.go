package branchclean

import (
	"strings"
	"testing"
	"time"
)

// The confirmation counts and lists what turning it on would delete, marks
// commits that never merged, and says when it can't tell.
func TestLines(t *testing.T) {
	t.Parallel()
	at := now.Add(-3 * time.Hour)
	look := Look{At: at, Count: 2, Branches: []Leftover{{Branch: "feat/12-x", NeverMerged: Yes}, {Branch: "fix/13-y-2", NeverMerged: No}}}
	got := Lines(look, true, now)
	if len(got) != 1 || !strings.HasPrefix(got[0], "Looser: Mergepace would delete 2 leftover branches now (it looked 3 h ago): feat/12-x (has commits that never merged), fix/13-y-2.") ||
		!strings.Contains(got[0], "1 of them has commits that never merged") {
		t.Errorf("two branches: %q", got)
	}
	look.More, look.Count = true, 25
	if got := Lines(look, true, now); !strings.Contains(got[0], "at least 25 leftover branches") || !strings.Contains(got[0], "and 23 more") {
		t.Errorf("more than it read: %q", got)
	}
	for name, tc := range map[string]struct {
		l     Look
		found bool
		want  string
	}{
		"nothing saved": {Look{}, false, "hasn't looked"},
		"no host":       {Look{NoHost: true}, true, "can't list or delete branches"},
		"none":          {Look{At: at}, true, "would delete no branches now"},
	} {
		if got := Lines(tc.l, tc.found, now); len(got) != 1 || !strings.Contains(got[0], tc.want) || strings.HasPrefix(got[0], "Looser:") {
			t.Errorf("%s: %q", name, got)
		}
	}
}
