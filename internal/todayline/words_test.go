package todayline

import "testing"

// The line's heading says what is going on, and on a day with nothing
// moving, why and what to do.
func TestHeading(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		in          HeadIn
		title, text string
		add         bool
	}{
		"no agent, landing by label": {HeadIn{NoAgent: true, Land: "land", Waiting: 2}, nothingMoves, "It starts here when a pull request gets the label land.", false},
		"busy":                       {HeadIn{Changes: Changes{More: 5, Moving: 4}}, "5 changes on the way to main", "", false},
		"one":                        {HeadIn{Changes: Changes{More: 1, Moving: 1}}, "1 change on the way to main", "", false},
		"broken":                     {HeadIn{Changes: Changes{More: 3, Moving: 3, Held: 2}, MainRed: true}, "2 changes wait for the fix", "", false},
		"broken, one held":           {HeadIn{Changes: Changes{More: 2, Moving: 2, Held: 1}, MainRed: true}, "1 change waits for the fix", "", false},
		"broken, none held":          {HeadIn{Changes: Changes{More: 2, Moving: 2}, MainRed: true}, "2 changes on the way to main", "", false},
		"only one for you":           {HeadIn{Changes: Changes{More: 2, NeedsYou: 1}}, "1 change waits for you", "", false},
		"only for you":               {HeadIn{Changes: Changes{More: 3, NeedsYou: 3}}, "3 changes wait for you", "", false},
		"no task": {HeadIn{LastAsked: "1 hour ago"}, "Nothing is moving right now",
			"Add a task and an agent starts on it. An agent last asked for work 1 hour ago.", true},
		"no task, a draft": {HeadIn{Changes: Changes{More: 1}}, "Nothing is moving right now", "Add a task and an agent starts on it.", true},
		"tasks wait": {HeadIn{Waiting: 3, Next: "Mergepace starts an agent on a ready task at its next run, in a few minutes."}, "Nothing is moving right now",
			"Mergepace starts an agent on a ready task at its next run, in a few minutes.", false},
		"tasks wait, no reason": {HeadIn{Waiting: 3}, "Nothing is moving right now", "Tasks wait to start.", false},
		"no agent":              {HeadIn{NoAgent: true, Waiting: 2, Next: "x"}, "Nothing is moving right now", "Tasks wait for an agent.", false},
		"no agent, no task":     {HeadIn{NoAgent: true}, "Nothing is moving right now", "It starts here when an agent takes its first task.", false},
		"paused":                {HeadIn{Paused: true, Changes: Changes{More: 2, Moving: 2}}, "Paused", "Nothing merges or starts until someone resumes it.", false},
		"paused, one at work":   {HeadIn{Paused: true, Changes: Changes{Active: 1}}, "Paused", "Nothing new starts or merges. Agents at work stop at their next step.", false},
		"not read":              {HeadIn{Unread: true}, "Changes on the way to main", "Mergepace couldn't read them just now. It tries again by itself.", false},
	} {
		title, text, add := Heading(c.in)
		if title != c.title || text != c.text || add != c.add {
			t.Errorf("%s: %q, %q, add %v; want %q, %q, %v", name, title, text, add, c.title, c.text, c.add)
		}
	}
}
