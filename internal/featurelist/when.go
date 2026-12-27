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
	// Part says when it runs, and what it says while it is off, when it has a
	// choice (Off); Choices are the words of each value once it is on.
	Part, Off string
	Choices   map[string]string
	// Instead is where to go to have a say before a merge, "" when there is
	// no such place; Holds is for the agents that do hold one.
	Instead string
	Holds   bool
}

var whenOf = map[string]whenWords{
	"builders":  {Part: TaskFree},
	"reviewers": {Part: BeforeMerge, Holds: true},
	"planner":   {Part: AfterMerge},
	"security": {Part: OnSchedule, Off: "Weekly, or after a risky merge", Instead: "Use the Reviewers panel for a look before a merge.",
		Choices: map[string]string{"weekly": "Weekly", "risky_merges": "After a risky merge"}},
	"qa": {Part: AfterDeploy, Off: "After a deploy, or daily",
		Choices: map[string]string{"after_deploy": "After a deploy", "daily": "Once a day"}},
	"docs":     {Part: AfterMerge, Instead: "To hold a merge until the docs change, use the rule check for docs on Knowledge."},
	"sorter":   {Part: Outsider},
	"improver": {Part: OnSchedule, Off: "Once a day, or every 6 hours", Choices: map[string]string{"daily": "Once a day", "every_6h": "Every 6 hours"}},
	"helper":   {Part: WhenStuck},
}

// When is when feature f runs, as its row says it: text is the value of its
// first question in force ("" or "off" while it is off). "" for a feature
// that is no agent of "Who does what".
func (f Feature) When(text string, on bool) string {
	w, ok := whenOf[f.ID]
	if !ok {
		return ""
	}
	if len(w.Choices) == 0 {
		return w.Part
	}
	if !on {
		return w.Off
	}
	if c, ok := w.Choices[text]; ok {
		return c
	}
	return w.Part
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

// WhenAll lists every agent's name and when it runs, for the docs table.
func WhenAll() []string {
	var out []string
	for _, f := range agentsFeatures {
		if _, ok := whenOf[f.ID]; ok {
			when := f.When("", false)
			out = append(out, f.Name+": "+strings.ToLower(when[:1])+when[1:])
		}
	}
	return out
}
