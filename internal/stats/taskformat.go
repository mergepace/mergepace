package stats

import "strconv"

// MinFirstChecks is how many new tasks a period needs before the Report
// shows a percentage: with fewer it shows the count (design, "One task
// format: The check").
const MinFirstChecks = 20

// FirstChecks counts the new tasks of a period by what the task check said
// when each was first listed (the Detail of its first task_seen). A task
// the check couldn't run for ("unknown") or with no saved result is in
// neither count: it is never a pass, and never a failure either.
type FirstChecks struct {
	Passed, Failed int
}

// Total is how many new tasks have a saved result.
func (c FirstChecks) Total() int { return c.Passed + c.Failed }

// FirstCheckLine says how many new tasks passed the check on the first
// try: "17 of 25 new tasks (68%) passed the check on the first try.", or,
// with fewer than MinFirstChecks, the count alone. before is the period
// before, named by beforeName ("the 7 days before"); it is left out when it
// has no new task with a result. "" when this period has none.
func FirstCheckLine(cur, before FirstChecks, beforeName string) string {
	if cur.Total() == 0 {
		return ""
	}
	line := firstCheckPart(cur) + " passed the check on the first try"
	if before.Total() > 0 && beforeName != "" {
		line += " (" + beforeName + ": " + firstCheckPart(before) + ")"
	}
	return line + "."
}

func firstCheckPart(c FirstChecks) string {
	noun := "tasks"
	if c.Total() == 1 {
		noun = "task"
	}
	s := strconv.Itoa(c.Passed) + " of " + strconv.Itoa(c.Total()) + " new " + noun
	if c.Total() >= MinFirstChecks {
		s += " (" + strconv.Itoa(c.Passed*100/c.Total()) + "%)"
	}
	return s
}
