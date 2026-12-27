package featurelist

import "strings"

// When an agent runs, in one short part, and whether it can hold a merge.
// The row, the panel, Find and the docs table all say it from here, once.
//
// The six parts every agent of "Who does what" is one of; a job with a choice
// of when says the choice in force instead (Choices) once it is on.
const (
	BeforeMerge  = "Before a merge"
	AfterMerge   = "After a merge"
	AfterDeploy  = "After a deploy"
	OnSchedule   = "On a schedule"
	Outsider     = "When an outsider opens an issue"
	TaskFree     = "When a task is free"
	WhenStuck    = "When something is stuck"
	cantHoldLine = "It never holds a merge."
)

type whenWords struct {
	// Part says when it runs. Choice marks a job whose first question is
	// when: its choices' own words (the question's labels) say it once it is
	// on, and all of them together while it is off.
	Part   string
	Choice bool
	// Instead is where to go to have a say before a merge, "" when there is
	// no such place; Holds is for the agents that do hold one.
	Instead string
	Holds   bool
}

var whenOf = map[string]whenWords{
	"builders":  {Part: TaskFree},
	"reviewers": {Part: BeforeMerge, Holds: true},
	"planner":   {Part: AfterMerge},
	"security":  {Part: OnSchedule, Choice: true, Instead: "Use the Reviewers panel for a look before a merge."},
	"qa":        {Part: AfterDeploy, Choice: true},
	"docs":      {Part: AfterMerge, Instead: "To hold a merge until the docs change, use the rule check for docs on Knowledge."},
	"sorter":    {Part: Outsider},
	"improver":  {Part: OnSchedule, Choice: true},
	"helper":    {Part: WhenStuck},
}

// When is when feature f runs, as its row says it: text is the value of its
// first question in force ("" or "off" while it is off). "" for a feature
// that is no agent of "Who does what". The words of a choice are the labels
// of the question itself (Asks[0]), so each is written once.
func (f Feature) When(text string, on bool) string {
	w, ok := whenOf[f.ID]
	if !ok {
		return ""
	}
	if !w.Choice || len(f.Asks) == 0 {
		return w.Part
	}
	var names []string
	for _, c := range f.Asks[0].Choices {
		if on && c.Value == text {
			return c.Name
		}
		names = append(names, c.Name)
	}
	if on {
		return w.Part
	}
	return joinOr(names)
}

// joinOr says names as one line: "Once a week, or after a risky merge".
func joinOr(names []string) string {
	for i := 1; i < len(names); i++ {
		names[i] = strings.ToLower(names[i][:1]) + names[i][1:]
	}
	return strings.Join(names, ", or ")
}

// Holding is the one line a panel adds about holding a merge: that the agent
// can't, and where to go instead when there is somewhere. "" for an agent that
// can, and for one that isn't an agent of "Who does what" or is the builder.
func (f Feature) Holding() string {
	w, ok := whenOf[f.ID]
	switch {
	case !ok, w.Holds, f.ID == "builders":
		return ""
	case w.Instead != "":
		return cantHoldLine + " " + w.Instead
	}
	return cantHoldLine
}

// WhenAll lists every agent's name and when it runs while it is off, as
// "Name: when", for the docs table.
func WhenAll() []string {
	var out []string
	for _, f := range agentsFeatures {
		if when := f.When("", false); when != "" {
			out = append(out, f.Name+": "+when)
		}
	}
	return out
}
