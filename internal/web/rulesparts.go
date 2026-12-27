package web

import (
	"cmp"

	"github.com/mergepace/mergepace/internal/rulefolds"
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
	{"only_docs", "Careful", "A reviewer reads every change, except docs."},
	{"small_changes", "Balanced", "Big or risky changes get a reviewer."},
	{"tests_pass", "Fast", "Green tests are enough, except for risky files."},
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

// CustomizeOpen says the Customize fold starts open: on anything but the
// plain load (a save, a saved line, a link that names a part), so what a
// save says is in sight.
func (f *mergeForm) CustomizeOpen() bool { return f.Jump != "" }

// FoldOpen says a fold inside Customize starts open (rulefolds.Open).
func (f *mergeForm) FoldOpen(id string) bool { return rulefolds.Open(f.Jump, id, f.Swapped) }

// MoreJump says the part the page was asked to show opens More.
func (f *mergeForm) MoreJump() bool { return rulefolds.More(f.Jump, f.Swapped) }

// AnswersNow is what the fold about when agents' pull requests merge says
// while closed: the choice at the top of the page.
func (f *mergeForm) AnswersNow() string {
	if f.Top == nil {
		return ""
	}
	return cmp.Or(f.Top.Chosen, f.Top.Now)
}

// SafetyNow is Merge safety in a line: the pace and each row that is on.
func (f *mergeForm) SafetyNow() string {
	var on []string
	for _, id := range []string{"other-person", "approvers", "carry", "agent-checks"} {
		if row := f.Safety[id]; row.Value == "On" {
			on = append(on, row.Title)
		} else if id == "approvers" && row.Value != "None" {
			on = append(on, row.Title+": "+row.Value)
		}
	}
	return rulefolds.Safety(f.Policy.MergesPerHour(), on)
}
