package web

import (
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/web/merging"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// moreJump is ?open= (and the fold's id suffix) for Rules › More: a closed
// More isn't in the page, it fills when it is opened (#6056, the shared
// "lazyfold" of #6055). ?open=more draws it in the page, which is also what
// a person without script gets from "Show it".
const moreJump = "more"

// The top of Rules (docs/design/app, Screens › Rules; mockup Rules.dc.html;
// #195): one choice (Careful, Balanced, Fast), the gates each change passes
// under the rules in force, and when work gets stuck. What agents should know
// is on Knowledge (knowledgepage.go). The rest of the page folds under
// Customize. Nothing here saves on its own: a pick posts the one pick every
// answer takes (saveAnswer), with its "Looser:" confirmation. Everything shown
// comes from saved settings and the database, never a new read of the code
// host.

// rulesLevels are the three choices, each the ready-made rules it picks
// (mergerule's presets). "Only people approve", stricter than Careful,
// stays one pick away on Change who may merge.
var rulesLevels = []struct{ name, title, line string }{
	{"only_docs", "Careful", "A reviewer agent reads every change, except small document changes. Risky files need a person."},
	{"small_changes", "Balanced", "Small changes merge once tests pass. A reviewer agent reads bigger ones. Risky files need a person."},
	{"tests_pass", "Fast", "Changes merge once tests pass. Risky files need a person."},
}

// levelChoices is the one "How careful" choice, the same on Rules and the
// first run: the three levels (rulesLevels), the one in force (on, from
// answerOf) picked and keeping its risky-files reviewer; chosen is its
// title, "" when none of the three is in force.
func levelChoices(on string, riskyReviewer, canPick bool) (levels *uiChoices, chosen string) {
	levels = &uiChoices{Name: "action", Label: "How careful"}
	for _, l := range rulesLevels {
		c := uiChoice{Value: "answer:" + l.name, Title: l.title, Line: l.line, On: l.name == on, Disabled: !canPick}
		if c.On {
			chosen = l.title
			if riskyReviewer {
				c.Line = merging.LevelLineFor(c.Line, mergerule.Outcome{Kind: mergerule.ReviewerAgent})
				c.Value += ":" + riskyReviewerChoice
			}
		}
		levels.Items = append(levels.Items, c)
	}
	return levels, chosen
}

// levelNow names the rules in force when none of the three levels is: the
// answer's own title ("Only people approve"), or "your own rules".
func levelNow(on string) string {
	if on != "" {
		return answerTitles[on]
	}
	return "your own rules"
}

// rulesTop is the top of the Rules page.
type rulesTop struct {
	Repo string
	// Differs is the line at the top: the workspace defaults this repository
	// changes (nil: none).
	Differs *repoDiffers
	// Levels is the choice; CanPick lets it be picked (an admin, saved
	// settings loaded, nothing locking the rules). Version and Held go with
	// a pick, as on Change who may merge.
	Levels         *uiChoices
	CanPick        bool
	Version, Held  string
	Chosen, Now    string // the level in force; what is in force when none is
	Note           string // why the choice can't be picked, when it can't
	Gates          ui.Gates
	Stuck          []uiRow
	Helper         string
	StuckUnknown   bool
	CanSeeSecurity bool
}
