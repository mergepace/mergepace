package todayline

import "testing"

func TestTitles(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ title, ref, want string }{
		{" Roles ", "#41", "Roles"},
		{"", "#41", "A task with no title yet, #41"},
		{"#41", "#41", "A task with no title yet, #41"},
		{"Task #41", "#41", "A task with no title yet, #41"},
		{"41", "#41", "A task with no title yet, #41"},
		{"404", "#41", "404"}, // its own words, not its number
		{"LIN-4", "LIN-4", "A task with no title yet, LIN-4"},
		{"Pull request #7", "PR #7", "A pull request with no title yet, #7"},
		{"PR #7", "PR #7", "A pull request with no title yet, #7"},
		{"Undo #7", "PR #7", "Undo #7"},
	} {
		if got := TaskTitle(c.title, c.ref); got != c.want {
			t.Errorf("TaskTitle(%q, %q) = %q, want %q", c.title, c.ref, got, c.want)
		}
	}
	if got := PullTitle("", 7); got != "A pull request with no title yet, #7" {
		t.Errorf("PullTitle = %q", got)
	}
}
