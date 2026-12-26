package web

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/recovery/askwho"
	"github.com/mergepace/mergepace/internal/rulefolds"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Folds that start closed on the Rules page fill when they are opened
// (#6056), through the shared "lazyfold" (layout.html; Team's folds use it
// too, teamparts.go). The page carries a placeholder; opening the fold asks
// GET /r/{owner}/{name}/rules/fold?part=<name> for the body, built from the
// same page data and the same template block the page would have used, read
// fresh. A save, or the address (?open=<name>), names a fold open and then
// its body is in the page.
//
// Only folds with a form of their own are lazy. The settings under "How work
// is handed out" are not: the page's one Save reads all their fields, so a
// field that was never drawn would be saved as empty.
//
// To make another fold lazy, add its name here, put its body in a block of
// its own ("rules-part-<name>" in rules.html) and wrap it in "lazyfold".
var rulesFolds = map[string]string{
	"agent-rules": "rules-part-agent-rules",
	"no-tests":    "rules-part-no-tests",
	"tasks":       "rules-part-tasks",
	"ci-statuses": "rules-part-ci-statuses",
}

// rulesPartBlock is the block of the fold the request asks for
// (GET …/rules/fold?part=), or "" for any other request.
func rulesPartBlock(r *http.Request) string {
	if r.Method != http.MethodGet || r.PathValue("owner") == "" || r.URL.Path != "/r/"+r.PathValue("owner")+"/"+r.PathValue("name")+"/rules/fold" {
		return ""
	}
	return rulesFolds[r.URL.Query().Get("part")]
}

// rulesFoldPart is GET /r/{owner}/{name}/rules/fold?part=<name>: the body of
// one closed fold, asked for when it is opened. Whoever may open the Rules
// page may open it (pathRepo); without htmx the person goes to the page with
// the fold open. The page is built as for a load, with the fold named open.
func (s *Server) rulesFoldPart(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	part := r.URL.Query().Get("part")
	if _, known := rulesFolds[part]; !known {
		http.Error(w, "No such part of the Rules page. Open it from the page.", http.StatusNotFound)
		return
	}
	if !isHX(r) {
		http.Redirect(w, r, repoPath(repo)+"/rules?open="+part, http.StatusSeeOther)
		return
	}
	s.rulesPageWith(w, r, "")
}

// moreLoaded is mergeForm.Jump when More stays closed but its contents are in
// the page: any load but the plain one (a save, a saved line, a link with a
// part named) draws them, as the page always did, so what a save says is
// there. Only the plain load leaves them out (#6056).
const moreLoaded = "loaded"

// onlyRefresh says the address has nothing but the page's own refresh count.
func onlyRefresh(r *http.Request) bool {
	q := r.URL.Query()
	q.Del("refreshed")
	return len(q) == 0
}

// moreJump is ?open= (and the fold's id suffix) for Rules › More: a closed
// More isn't in the page, it fills when it is opened (#6056, the shared
// "lazyfold" of #6055). ?open=more draws it in the page, which is also what
// a person without script gets from "Show it".
const moreJump = "more"

// rulesMorePart is GET /r/{owner}/{name}/rules/more: what Rules › More holds,
// asked for when the fold is opened. It is the Rules page built as always
// (renderRules reads fresh facts for it) and answers only that part, so what
// the part shows and what a save sends are the page's own. Without htmx it
// goes to the page with More open.
func (s *Server) rulesMorePart(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	if !isHX(r) {
		http.Redirect(w, r, repoPath(repo)+"/rules?open="+moreJump+"#more-settings", http.StatusSeeOther)
		return
	}
	s.rulesPageWith(w, r, "")
}

// isRulesMorePart says r asks for the More part alone (rulesMorePart).
func isRulesMorePart(r *http.Request) bool {
	return r.Method == http.MethodGet && isHX(r) && r.URL.Path == repoPath(r.PathValue("owner")+"/"+r.PathValue("name"))+"/rules/more"
}

// The top of Rules (docs/design/app, Screens › Rules; mockup Rules.dc.html;
// #195): one choice (Careful, Balanced, Fast), the gates each change passes
// under the rules in force, what agents should know (decisions, the
// "Decision:" comments waiting, house rules) and when work gets stuck. The
// rest of the page folds under Customize. Nothing here saves on its own: a
// pick posts the one pick every answer takes (saveAnswer), with its
// "Looser:" confirmation; Confirm and Dismiss post to the Decisions page's
// own handlers, which check who may. Everything shown comes from saved
// settings and the database, never a new read of the code host.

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

// rulesKnowShown is how many standing decisions the page shows; the rest are
// on the Decisions page.
const rulesKnowShown = 3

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
	Decisions      []uiRow
	Suggestions    []uiRow
	KnowProblem    string
	Stuck          []uiRow
	Helper         string
	StuckUnknown   bool
	CanSeeSecurity bool
}

// rulesTopFor builds the top for f, the page's rules form. While the page
// is still reading (f.Reading) it shows the saved rules and can't be
// picked yet.
func (s *Server) rulesTopFor(ctx context.Context, repo string, f *mergeForm) *rulesTop {
	t := &rulesTop{Repo: repo, Held: f.Held, Differs: s.repoDiffersOf(ctx, repo, rulesSettings())}
	cfg, err := s.repoConfigSaved(ctx, repo)
	known := !settingsStop(err)
	p := f.Policy
	if f.Reading {
		p = cfg.Merge
	}
	if a := f.Answers; a != nil && !f.Reading {
		t.CanPick, t.Version = a.CanEdit, a.Version
		t.CanSeeSecurity = f.CanEdit
		switch {
		case a.FromFile:
			t.Note = "These rules come from the server's settings file, so they can't be changed here."
		case a.LockText != "":
			t.Note = a.LockText
		case a.Loading:
			t.Note = "Saved settings are still loading. You can pick in a minute."
		case !t.CanPick && f.EditNote != "":
			t.Note = f.EditNote
		case !t.CanPick:
			t.Note = "Only the repository's admins can change this."
		}
	}
	on, riskyReviewer := "", false
	if f.Reading && !known {
		t.Note = "Reading the rules in force…"
	} else {
		on, riskyReviewer = answerOf(p)
	}
	t.Levels, t.Chosen = levelChoices(on, riskyReviewer, t.CanPick)
	if f.Level != nil && f.Level.Pick != nil {
		showPick(t.Levels, f.Level.Pick.Name)
	}
	if t.Chosen == "" && (on != "" || known || !f.Reading) {
		t.Now = levelNow(on)
	}
	t.Gates = rulesGates(p, on, riskyReviewer)
	s.addRulesKnow(ctx, repo, t, f.CanEdit && !f.Reading)
	mode := ""
	if known {
		mode = cfg.RecoveryMode()
		h, _ := cfg.RecoveryHelper()
		t.Helper = strings.ToLower(askwho.HelperWords(h))
	} else {
		t.StuckUnknown = true
	}
	// Shown, not picked: this page saves nothing for it (it is set in the
	// settings file), so the one in force is marked "On" in words.
	for _, m := range []struct{ value, title, line string }{
		{"tell", "Tell me", "You get one item that says what is stuck, why, and the one button to fix it."},
		{"fix", "Fix what's safe, then tell me", "Mergepace does one safe action first, then tells you what it did."},
		{"off", "Off", "Only the built-in checks."},
	} {
		row := uiRow{Title: m.title, Line: m.line, ID: "stuck-" + m.value}
		if m.value == mode {
			row.Pill = &uiPill{Text: "On", Tone: toneOK}
		}
		t.Stuck = append(t.Stuck, row)
	}
	return t
}

// rulesGates is the picture of the gates a change passes under p, the
// rules in force; on is the level they are (answerOf), "" for none.
func rulesGates(p mergerule.Policy, on string, riskyReviewer bool) ui.Gates {
	g := ui.Gates{Label: "What happens to each change", End: "main"}
	tests := ui.Gate{Title: "Tests pass", Line: "Every check is green."}
	if !testsGuard(p) {
		tests.Line = "Your rules say when tests must pass."
	}
	risky := "they wait for a person."
	if riskyReviewer {
		risky = "they get a reviewer agent."
	}
	careful := "Risky files: " + risky
	if riskyReviewer {
		careful = "Risky files always get one."
	}
	review := ui.Gate{Title: "Reviewer reads it"}
	switch on {
	case "people_approve":
		review.Line = "A person approves every change."
	case "only_docs":
		review.Line = "A reviewer agent reads every change. Docs merge on their own. " + careful
	case "small_changes":
		review.Line = "Only big or risky changes. Risky files: " + risky
	case "tests_pass":
		review.Line = "Only risky files: " + risky
	default:
		review.Line = "As your own rules say."
	}
	fresh := ui.Gate{Title: "Up to date with main", Line: "Re-tested on the newest main."}
	if !p.FreshBaseOn() {
		fresh.Line, fresh.Off = "Skipped: merges without waiting for the newest main.", true
	}
	turn := ui.Gate{Title: "One at a time", Line: fmt.Sprintf("Merges wait their turn: at most %d an hour, and none while main is broken.", p.MergesPerHour())}
	g.Items = []ui.Gate{tests, review, fresh, turn}
	return g
}

// addRulesKnow fills What agents should know from the database: the newest
// standing decisions and the "Decision:" comments waiting, with Confirm
// and Dismiss for someone who may change the rules (the handlers check
// again who may record).
func (s *Server) addRulesKnow(ctx context.Context, repo string, t *rulesTop, canWrite bool) {
	list, err := s.RepoDecisions(ctx, repo, decisionsShown)
	if err != nil {
		t.KnowProblem = sentenceOf(decisionProblem(err))
		return
	}
	for _, d := range list {
		if d.Struck != nil {
			continue
		}
		row := decisionRow(repo, d, false)
		row.LineHTML = cells(cellText("Decision · "), when(d.When))
		t.Decisions = append(t.Decisions, row)
		if len(t.Decisions) == rulesKnowShown {
			break
		}
	}
	v := &decisionsView{CanWrite: canWrite}
	s.addSuggestions(ctx, repo, v)
	for _, row := range v.Suggestions {
		if row.Action != nil {
			row.Action.Primary = false // the page's one filled button stays its own
		}
		t.Suggestions = append(t.Suggestions, row)
	}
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
