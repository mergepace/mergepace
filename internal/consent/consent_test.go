package consent

import "testing"

var groups = []Group{
	{Tools: []string{"read"}},
	{Words: "it takes tasks", Tools: []string{"take", "give"}},
	{Words: "approves pull requests", Tools: []string{"approve"}},
	{Words: "can pause Mergepace", Tools: []string{"pause"}},
	{Words: "It can suggest a change of settings, never make one.", Own: true, Tools: []string{"suggest"}},
}

// #1799: the sentence names each group that has a tool given, with the
// number of repositories when it is known.
func TestAllows(t *testing.T) {
	t.Parallel()
	all := []string{"read", "take", "give", "approve", "pause", "suggest"}
	for _, c := range []struct {
		tools []string
		repos int
		want  string
	}{
		{all, 12, "It acts as you in Mergepace, in all 12 repositories you can open there: it takes tasks, approves pull requests, and can pause Mergepace. It can suggest a change of settings, never make one."},
		{all, 1, "It acts as you in Mergepace, in the one repository you can open there: it takes tasks, approves pull requests, and can pause Mergepace. It can suggest a change of settings, never make one."},
		{[]string{"give", "approve"}, 0, "It acts as you in Mergepace, in every repository you can open there: it takes tasks and approves pull requests."},
		{[]string{"take"}, 0, "It acts as you in Mergepace, in every repository you can open there: it takes tasks."},
		{[]string{"read", "suggest"}, 3, "It acts as you in Mergepace, in all 3 repositories you can open there. It can suggest a change of settings, never make one."},
	} {
		if got := Allows(groups, c.tools, c.repos); got != c.want {
			t.Errorf("%v in %d:\n got %q\nwant %q", c.tools, c.repos, got, c.want)
		}
	}
}
