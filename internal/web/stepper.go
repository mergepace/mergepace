package web

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
)

// stepper is one number drawn as − value + (the "stepper" block in
// layout.html), the one markup every number on Rules, Customize and Agents ›
// How much uses (UI design, "Rules and settings without typing"). The box
// also takes typing and the arrow keys; its range shows in the hint beside
// it. Without Post, − and + step the box in the page (app.js) and the form
// around it saves as it always did; with Post, each press saves at once.
type stepper struct {
	// Name is the field's name; ID the box's id, for a <label for> that
	// names it ("" when none does: Label names it then).
	Name, ID string
	// Label names the number for screen readers ("One less: …").
	Label string
	// Value is what the box shows: the saved value, or what was typed when
	// it was refused (Err names the message then).
	Value string
	// Min, Max and Step are the range the server checks, as the box takes
	// them.
	Min, Max, Step string
	// AtMin, AtMax: − or + can't go further.
	AtMin, AtMax bool
	// Form is the form the box belongs to when it sits outside it ("" for
	// the one around it); Unit is said after it ("lines").
	Form, Unit string
	// Err is the id of the error shown beside a refused value.
	Err string
	// Post: − and + are buttons that save at once.
	Post *stepperPost
}

// stepperPost is how a stepper that saves at once posts: to URL, with the
// hidden fields, Down for − and Up for +.
type stepperPost struct {
	URL      string
	Hidden   []stepperField
	Down, Up int
	// Sync is the element whose saves go one at a time ("" for this stepper
	// alone), as hx-sync names it.
	Sync string
}

// stepperField is one hidden field a stepper's posts send.
type stepperField struct{ Name, Value string }

// stepSuffix ends the field − and + send their number in: a browser sends the
// box's own number with the press, so the two can't share a name.
const stepSuffix = ".step"

// StepName is the field s's − and + send.
func (s stepper) StepName() string { return s.Name + stepSuffix }

// pressedSteps puts the number of the − or + pressed in form in place of its
// box's.
func pressedSteps(form url.Values) {
	for name, sent := range form {
		if box, ok := strings.CutSuffix(name, stepSuffix); ok && len(sent) > 0 {
			form.Set(box, sent[0])
		}
	}
}

// intStepper is a whole-number stepper from lo to hi showing v.
func intStepper(name, label string, v, lo, hi int) stepper {
	return stepper{Name: name, Label: label, Value: strconv.Itoa(v), Min: strconv.Itoa(lo), Max: strconv.Itoa(hi), Step: "1", AtMin: v <= lo, AtMax: v >= hi}
}

// Stepper is the stepper of one number of the Rules page's Advanced
// section, by its field name; any other name is an error, so a page that
// names one that doesn't exist fails to draw instead of showing a box that
// saves nothing.
func (f settingsForm) Stepper(name string) (stepper, error) {
	var s stepper
	switch name {
	case "target_merge_hours":
		h := f.TargetMergeHours
		s = stepper{Name: name, Label: "Aim to merge within (hours)", Value: strconv.FormatFloat(h, 'f', -1, 64),
			Min: strconv.FormatFloat(f.Limits.MinHours, 'f', -1, 64), Max: strconv.FormatFloat(f.Limits.MaxHours, 'f', -1, 64), Step: "0.25",
			AtMin: h <= f.Limits.MinHours, AtMax: h >= f.Limits.MaxHours}
	case "claim_minutes":
		s = intStepper(name, "Take a task back after (minutes without news)", f.ClaimMinutes, f.Limits.MinClaim, f.Limits.MaxClaim)
	case "planner_daily":
		s = intStepper(name, "Most planner starts a day", f.PlannerDaily, config.MinPlannerDaily, config.MaxPlannerDaily)
	case "train_size":
		s = intStepper(name, "Most pull requests in a train", f.TrainSize, config.MinTrainSize, config.MaxTrainSize)
	case "improver_daily":
		s = intStepper(name, "Most improver starts a day", f.ImproverDaily, config.MinImproverDaily, config.MaxImproverDaily)
	default:
		return stepper{}, fmt.Errorf("no stepper named %q", name)
	}
	s.ID, s.Form = name, "rules-form"
	return s, nil
}

// Stepper is row's stepper on Agents › How much: each press saves at once.
func (u usageView) Stepper(row usageRow) stepper {
	s := intStepper(row.Key, row.Name, row.Value, row.Min, row.Max)
	s.Post = &stepperPost{URL: "/r/" + u.Repo + "/agents/usage", Down: row.Down, Up: row.Up,
		Hidden: []stepperField{{"v", u.Version}, {"back", u.Back}}}
	return s
}

// sizeStepper is a size condition's stepper on Customize (field name,
// rule n, kind lines or files): 1 to maxSizeLimit, what was typed kept
// when it was refused.
func sizeStepper(name string, n int, c customCond) *stepper {
	label := "Most files for rule " + strconv.Itoa(n)
	if c.Kind == condLines {
		label = "Most lines for rule " + strconv.Itoa(n)
	}
	s := intStepper(name, label, c.Number, 1, maxSizeLimit)
	s.Unit = c.Unit
	if c.Bad {
		s.Value, s.Err = c.Typed, fmt.Sprintf("err-%d-%s", n, c.Kind)
		s.AtMin, s.AtMax = false, false
	}
	return &s
}

// outcomeStepper is how many reviewer agents or people outcome field then
// needs, on Customize ("for rule 2" says whose): nil for the outcomes that
// count nothing.
func outcomeStepper(then, whose string, p outcomePick) *stepper {
	if p.Kind != outcomeReviewer && p.Kind != outcomePeople {
		return nil
	}
	what, most := countWhat(p.Kind)
	name := countField(then, p.Kind)
	s := intStepper(name, "How many "+what+" "+whose, p.Count, 1, most)
	if p.Bad {
		s.Value, s.Err = p.Typed, "err-"+name
		s.AtMin, s.AtMax = false, false
	}
	return &s
}
