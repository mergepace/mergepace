package reviewkindsui

import (
	"slices"

	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Try the app's own parts of the panels (docs/design/kinds/tryit.md): what
// Add one says about it, its panel's one next step while the repository has
// no guide to start the app with, and the task that press makes.

// GuideField is the field of the press that makes the task writing the
// guide's "Start it" steps.
const GuideField = "guide"

// guideTask is its value.
const guideTask = "task"

// GuideTaskRef is the ref of that task on Mergepace's own list: one per
// repository, so a second press makes no second task.
const GuideTaskRef = "qa-start-it"

// GuideTask is the task a press on Try the app's panel asks Mergepace to make
// on its own list: a builder writes the guide's "Start it" steps.
type GuideTask struct {
	Ref, Title, DoneWhen string
	Paths                []string
}

// guideTaskOf is the task that writes the guide's steps.
func guideTaskOf() GuideTask {
	return GuideTask{
		Ref:   GuideTaskRef,
		Title: "Write how to start the app in " + reviewkinds.GuideFile,
		Paths: []string{reviewkinds.GuideFile},
		DoneWhen: reviewkinds.GuideFile + " on the default branch has a part called \"" + reviewkinds.StartHeading + "\": the steps to start the app from a fresh copy of the repository, one a line, how to tell it is ready, and the test data it uses, never a live service. " +
			"Take the steps from what the repository already says (its README, scripts and CI), and guess none. The Try the app reviewer follows them, from the default branch only.\n" +
			"Open one pull request. Its description says \"Fixes " + GuideTaskRef + "\".",
	}
}

// tryItLine is what Add one says about Try the app.
func tryItLine(tree []string, whole bool) string {
	line := "Uses the app of each pull request its tests passed, with the steps under " + reviewkinds.StartHeading + " in " + reviewkinds.GuideFile + ". Advice only: it holds nothing."
	if reviewkinds.GuideIn(tree, whole) == reviewkinds.GuideMissing {
		line += " This repository has no " + reviewkinds.GuideFile + " yet: once it is on, its panel makes the task that writes it."
	}
	return line
}

// tryItShow adds Try the app's own parts to p, its panel: while the default
// branch has no guide, the one next step is the task that writes it. Its
// review can't be needed yet (the design's build order), so Review needed
// isn't offered unless it was saved that way.
func (d Desk) tryItShow(p *ui.Panel, closed bool, version ui.Field) {
	for g := range p.Groups {
		if p.Groups[g].Name != neededField {
			continue
		}
		p.Groups[g].Items = slices.DeleteFunc(p.Groups[g].Items, func(c ui.Choice) bool { return c.Value == needed && !c.On })
	}
	if closed || reviewkinds.GuideIn(d.Tree, d.TreeWhole) != reviewkinds.GuideMissing {
		return
	}
	p.About += " This repository has no " + reviewkinds.GuideFile + ", so it can't start your app yet."
	p.Main = &ui.Action{Label: "Make a task that writes it", Post: d.At.Post, Primary: true,
		Beside: "A builder writes the steps to start the app in one pull request.",
		Fields: []ui.Field{{Name: GuideField, Value: guideTask}, version}}
}
