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

func TestPlain(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ in, want string }{
		{"feat: add a page", "Add a page"},
		{"fix(web): stop the flicker", "Stop the flicker"},
		{"docs!: rewrite", "Rewrite"},
		{"Feat(a-b): x", "X"},
		{"Login: keep the name", "Login: keep the name"},
		{"feat:", "feat:"},
		{"fix(: x", "fix(: x"},
		{"fix(): x", "fix(): x"},
		{"plain title", "plain title"},
	} {
		if got := Plain(c.in); got != c.want {
			t.Errorf("Plain(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if got := PullTitle("fix: a bug", 7); got != "A bug" {
		t.Errorf("PullTitle = %q", got)
	}
}

func TestRunTitle(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		pr, task string
		review   bool
		want     string
	}{
		{"Fix login", "Task", false, "Fix login"},
		{"", "Roles", false, "Roles"},
		{"#55", "", false, "Fixing pull request #55"},
		{"", "", true, "Reviewing pull request #55"},
	} {
		if got := RunTitle(c.pr, c.task, 55, c.review); got != c.want {
			t.Errorf("RunTitle(%q, %q) = %q, want %q", c.pr, c.task, got, c.want)
		}
	}
}
