package web

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/match"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/web/panels"
)

// hasOf lists the kinds of conditions c sets, in condKinds order.
func hasOf(c mergerule.Cond) []string {
	var out []string
	for _, k := range condKinds {
		set := false
		switch k {
		case condTouches:
			set = len(c.Touches) > 0
		case condOnly:
			set = len(c.OnlyIn) > 0
		case condLines:
			set = c.MaxLines > 0
		case condFiles:
			set = c.MaxFiles > 0
		case condLabels:
			set = len(c.Labels) > 0
		case condBy:
			set = c.OpenedBy != ""
		case condAlerts:
			set = c.Alerts != ""
		case condCI:
			set = c.CI != ""
		case condOutside:
			set = c.OutsidePaths
		}
		if set {
			out = append(out, k)
		}
	}
	return out
}

// withCond is c with kind k added at its starting value (a list stays empty
// until something is picked).
func withCond(c mergerule.Cond, k string) mergerule.Cond {
	switch k {
	case condLines:
		c.MaxLines = defaultMaxLines
	case condFiles:
		c.MaxFiles = defaultMaxFiles
	case condBy:
		c.OpenedBy = mergerule.ByAgent
	case condAlerts:
		c.Alerts = mergerule.HasAlerts
	case condCI:
		c.CI = mergerule.NotPassing
	case condOutside:
		c.OutsidePaths = true
	}
	return c
}

// withoutCond is c without kind k.
func withoutCond(c mergerule.Cond, k string) mergerule.Cond {
	switch k {
	case condTouches:
		c.Touches = nil
	case condOnly:
		c.OnlyIn = nil
	case condLines:
		c.MaxLines = 0
	case condFiles:
		c.MaxFiles = 0
	case condLabels:
		c.Labels = nil
	case condBy:
		c.OpenedBy = ""
	case condAlerts:
		c.Alerts = ""
	case condCI:
		c.CI = ""
	case condOutside:
		c.OutsidePaths = false
	}
	return c
}

// outcomeValue is an outcome as one pick: "agent_merges", "reviewer:2",
// "people:1" or "never".
func outcomeValue(o mergerule.Outcome) string {
	switch o.Kind {
	case mergerule.ReviewerAgent:
		return "reviewer:" + strconv.Itoa(o.ReviewersNeeded())
	case mergerule.People:
		return "people:" + strconv.Itoa(o.PeopleNeeded())
	}
	return o.Kind
}

// parseOutcome reads one pick of outcomeChoices; ok is false for anything
// else.
func parseOutcome(v string) (mergerule.Outcome, bool) {
	kind, n, _ := strings.Cut(v, ":")
	num, err := strconv.Atoi(n)
	switch {
	case v == mergerule.AgentMerges || v == mergerule.Never:
		return mergerule.Outcome{Kind: v}, true
	case kind == "reviewer" && err == nil && num >= 1 && num <= mergerule.MaxReviewers:
		return mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: num}, true
	case kind == "people" && err == nil && num >= 1 && num <= mergerule.MaxPeople:
		return mergerule.Outcome{Kind: mergerule.People, People: num}, true
	}
	return mergerule.Outcome{}, false
}

// outcomeChoices are the outcomes as one sentence each: the agent merges
// it; 1 to 5 reviewer agents approve; 1 to 10 people approve; nobody merges
// it. Read-only pages draw them; posts with these values still work.
var outcomeChoices = func() []choice {
	out := []choice{{mergerule.AgentMerges, "the agent merges it"}}
	for n := 1; n <= mergerule.MaxReviewers; n++ {
		t := "a reviewer agent approves"
		if n > 1 {
			t = fmt.Sprintf("%d reviewer agents approve", n)
		}
		out = append(out, choice{fmt.Sprintf("reviewer:%d", n), t})
	}
	for n := 1; n <= mergerule.MaxPeople; n++ {
		t := "1 person approves"
		if n > 1 {
			t = fmt.Sprintf("%d people approve", n)
		}
		out = append(out, choice{fmt.Sprintf("people:%d", n), t})
	}
	return append(out, choice{mergerule.Never, "nobody merges it"})
}()

// The outcomes that take a count, as the page picks them.
const (
	outcomeReviewer = "reviewer"
	outcomePeople   = "people"
)

// outcomePicks are what the outcome picker offers; reviewer agents and
// people come with a stepper for how many.
var outcomePicks = []choice{{mergerule.AgentMerges, "the agent merges it"}, {outcomeReviewer, "reviewer agents approve"},
	{outcomePeople, "people approve"}, {mergerule.Never, "nobody merges it"}}

// outcomePick is an outcome as the page draws it: Kind one of
// outcomePicks, Count how many for reviewer agents and people. Bad: the
// count sent (Typed) wasn't a number in range.
type outcomePick struct {
	Kind  string
	Count int
	Bad   bool
	Typed string
}

// pickOf is o as the page draws it.
func pickOf(o mergerule.Outcome) outcomePick {
	switch o.Kind {
	case mergerule.ReviewerAgent:
		return outcomePick{Kind: outcomeReviewer, Count: o.ReviewersNeeded()}
	case mergerule.People:
		return outcomePick{Kind: outcomePeople, Count: o.PeopleNeeded()}
	}
	return outcomePick{Kind: o.Kind}
}

// countField is the name of the field that holds how many reviewer agents
// or people the outcome field then needs: one per kind, so switching from
// people to reviewer agents starts at 1 instead of carrying a count over.
func countField(then, kind string) string { return then + "_" + kind }

// readOutcome reads the outcome a post picked in field then: one of
// outcomeChoices ("reviewer:2", as older pages send), or one of
// outcomePicks with its count field (1 when the field isn't sent: the
// picker was just switched to it). ok is false, with the pick and Bad set,
// when the count isn't a number in range: nothing saves it.
func readOutcome(r *http.Request, then string) (mergerule.Outcome, outcomePick, bool) {
	v := r.PostFormValue(then)
	if o, ok := parseOutcome(v); ok {
		return o, pickOf(o), true
	}
	if v != outcomeReviewer && v != outcomePeople {
		return mergerule.Outcome{}, outcomePick{}, false
	}
	n := 1
	typed, sent := strings.TrimSpace(r.PostFormValue(countField(then, v))), r.PostForm.Has(countField(then, v))
	if sent {
		var err error
		if n, err = strconv.Atoi(typed); err != nil {
			n = 0
		}
	}
	if o, ok := parseOutcome(v + ":" + strconv.Itoa(n)); ok {
		return o, pickOf(o), true
	}
	return mergerule.Outcome{}, outcomePick{Kind: v, Bad: true, Typed: typed}, false
}

// countWhat names what an outcome pick counts, for its stepper and error.
func countWhat(kind string) (what string, most int) {
	if kind == outcomeReviewer {
		return "reviewer agents", mergerule.MaxReviewers
	}
	return "people", mergerule.MaxPeople
}

// Picks of the conditions that take one value.
var (
	byPicks    = []choice{{mergerule.ByAgent, "an agent"}, {mergerule.ByPerson, "a person"}}
	alertPicks = []choice{{mergerule.HasAlerts, "a security alert is open"}, {mergerule.NoAlerts, "no security alert is open"}}
	ciPicks    = []choice{{mergerule.NotPassing, "tests fail or haven't run"}, {mergerule.Passing, "tests pass"}}
)

// customizeForm reads the lines the page sent. In "touches", the "Risky
// files" box stands for mergerule.RiskyMarker, so the line follows the
// risky-files list as it grows, and brings back the patterns it kept beside
// the marker (_kept); in "only touches", where the marker can't go, it
// stands for risky, the list as it is now. files are the repository's files
// as kept: a typed pattern that covers none of them is refused and kept as
// typed (#1790). problem names the first line with a condition still to
// pick, or a typed pattern refused (Save refuses it).
func customizeForm(r *http.Request, risky []string, files panels.Files) (lines []editLine, def mergerule.Outcome, problem string) {
	n, _ := strconv.Atoi(r.PostFormValue("n"))
	n = min(max(n, 0), mergerule.MaxRules)
	for i := 1; i <= n; i++ {
		l, p := readLine(r, i, risky, files)
		if problem == "" {
			problem = p
		}
		lines = append(lines, l)
	}
	def, p, ok := readOutcome(r, "default_then")
	switch {
	case ok || problem != "":
	case p.Bad:
		what, most := countWhat(p.Kind)
		problem = fmt.Sprintf(`"Everything else": the number of %s must be from 1 to %d.`, what, most)
	default:
		problem = `"Everything else": pick what happens.`
	}
	return lines, def, problem
}

// keptRepoFiles are repo's files as Mergepace keeps them, to count what a typed
// pattern covers: never read from the code host for it, so a box can say it
// while a person types (#1790). Not kept yet: unknown, and nothing is
// refused.
func keptRepoFiles(s *Server, repo string) panels.Files {
	if t, ok := s.trees().Cached(repo); ok {
		return panels.Files{Paths: t.Files, Whole: t.Whole()}
	}
	return panels.Files{}
}

// readLine reads line i (from 1) of a post of Customize (customizeForm), and
// what it still misses, "" when nothing.
func readLine(r *http.Request, i int, risky []string, files panels.Files) (l editLine, problem string) {
	pre := fmt.Sprintf("r%d_", i)
	l.Dragged = r.PostFormValue(pre+"dragged") == "1"
	l.Rule.Name = strings.TrimSpace(r.PostFormValue(pre + "name"))
	if o, p, ok := readOutcome(r, pre+"then"); ok {
		l.Rule.Then = o
	} else if p.Bad {
		l.BadThen = &p
	}
	c := &l.Rule.When
	for _, k := range r.PostForm[pre+"has"] {
		if !slices.Contains(condKinds, k) || slices.Contains(l.Has, k) {
			continue
		}
		l.Has = append(l.Has, k)
		if k == condTouches || k == condOnly {
			for _, d := range r.PostForm[pre+k+"_open"] {
				l.open(k, d)
			}
		}
		switch k {
		case condTouches:
			c.Touches = l.readList(r, pre, k, risky, files)
		case condOnly:
			c.OnlyIn = l.readList(r, pre, k, risky, files)
		case condLabels:
			c.Labels = l.readList(r, pre, k, risky, files)
		case condLines:
			c.MaxLines = l.readSize(r, pre, k)
		case condFiles:
			c.MaxFiles = l.readSize(r, pre, k)
		case condBy:
			c.OpenedBy = r.PostFormValue(pre + k)
		case condAlerts:
			c.Alerts = r.PostFormValue(pre + k)
		case condCI:
			c.CI = r.PostFormValue(pre + k)
		case condOutside:
			c.OutsidePaths = true
		}
		switch why := l.TypedWhy[k]; {
		case problem != "":
		case why != "":
			problem = fmt.Sprintf("Line %d: %s", i, why)
		case !slices.Contains(hasOf(*c), k):
			problem = fmt.Sprintf("Line %d: pick %s, or remove that part of the line.", i, pickWhat(k))
		}
	}
	if problem == "" && l.BadThen != nil {
		what, most := countWhat(l.BadThen.Kind)
		problem = fmt.Sprintf("Line %d: the number of %s must be from 1 to %d.", i, what, most)
	}
	if problem == "" && l.Rule.Then.Kind == "" {
		problem = fmt.Sprintf("Line %d: pick what happens.", i)
	}
	return l, problem
}

// readList reads a list condition of kind k: what is ticked, then what is
// typed. Typed file patterns are saved as the folders they mean
// (match.FolderPatterns), as a ticked folder is; one that covers no file of
// files leaves the typed text out of the list and keeps it, with why, to
// show back in the box.
func (l *editLine) readList(r *http.Request, pre, k string, risky []string, files panels.Files) []string {
	var out []string
	if k == condTouches && r.PostFormValue(pre+k+"_risky") == "1" {
		out = append([]string{mergerule.RiskyMarker}, r.PostForm[pre+k+"_kept"]...)
	}
	for _, v := range r.PostForm[pre+k] {
		out = append(out, splitList(v)...)
	}
	raw := r.PostFormValue(pre + k + "_typed")
	typed := splitList(raw)
	if k != condLabels {
		typed = match.FolderPatterns(typed) // a folder is everything in it, as a ticked one
		if bad := files.Uncovered(typed, out); bad != "" {
			l.keepTyped(k, raw, panels.NoFile(bad))
			typed = nil
		}
	}
	out = append(out, typed...)
	if k == condOnly && r.PostFormValue(pre+k+"_risky") == "1" {
		out = append(out, risky...)
	}
	return dedupFold(out)
}

// keepTyped keeps what was typed in kind k's box, refused for why.
func (l *editLine) keepTyped(k, raw, why string) {
	if l.Typed == nil {
		l.Typed, l.TypedWhy = map[string]string{}, map[string]string{}
	}
	l.Typed[k], l.TypedWhy[k] = strings.TrimSpace(raw), why
}

// readSize reads a size condition of kind k; one that isn't a number from 1
// to maxSizeLimit is kept as typed (BadNumber) and reads as 0.
func (l *editLine) readSize(r *http.Request, pre, k string) int {
	typed := strings.TrimSpace(r.PostFormValue(pre + k))
	v, err := strconv.Atoi(typed)
	if err != nil || v < 1 || v > maxSizeLimit {
		if l.BadNumber == nil {
			l.BadNumber = map[string]string{}
		}
		l.BadNumber[k] = typed
		return 0
	}
	return v
}

// open adds dir to the folders opened in l's kind k picker (at most
// maxOpened, no repeats).
func (l *editLine) open(k, dir string) {
	dir = strings.Trim(strings.TrimSpace(dir), "/")
	if dir == "" || len(l.Opened[k]) >= maxOpened || slices.Contains(l.Opened[k], dir) {
		return
	}
	if l.Opened == nil {
		l.Opened = map[string][]string{}
	}
	l.Opened[k] = append(l.Opened[k], dir)
}

// isListKind reports whether kind k is picked from a list (files, folders
// or labels), in a panel under the line.
func isListKind(k string) bool { return k == condTouches || k == condOnly || k == condLabels }

// pickWhat is what is still to pick for kind k.
func pickWhat(k string) string {
	switch k {
	case condTouches, condOnly:
		return "at least one folder or file"
	case condLabels:
		return "at least one label"
	case condLines:
		return "how many lines"
	case condFiles:
		return "how many files"
	}
	return "a choice from the list"
}

// dedupFold drops repeats, ignoring case.
func dedupFold(s []string) []string {
	var out []string
	for _, v := range s {
		if !slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(o, v) }) {
			out = append(out, v)
		}
	}
	return out
}

// linesOf is p's lines for editing.
func linesOf(p mergerule.Policy) []editLine {
	out := make([]editLine, len(p.Rules))
	for i, r := range p.Rules {
		out[i] = editLine{Rule: r, Has: hasOf(r.When)}
	}
	return out
}

// editedPolicy is the lines as rules (the rest of p, the rules in force, kept:
// review.*, the trusted reviewer accounts and the brake aren't edited here).
func editedPolicy(lines []editLine, def mergerule.Outcome, p mergerule.Policy) mergerule.Policy {
	p.Preset, p.Default = "", def
	p.Rules = make([]mergerule.Rule, len(lines))
	for i, l := range lines {
		p.Rules[i] = l.Rule
	}
	return p.Normalize()
}

// riskyNewOf are the patterns of today's default risky-files list that
// list, a copy of it saved earlier, lacks (mergerule.RiskyCopy); none when
// list isn't such a copy. It is the one count behind Customize's "N new
// risky patterns since you saved" and Today's Needs you row (riskyNew,
// #5656).
func riskyNewOf(list []string) []string {
	missing, ok := mergerule.RiskyCopy(list)
	if !ok {
		return nil
	}
	return missing
}

// riskyNew are riskyNewOf of each of p's "touches" lists together, each
// pattern once, in the default list's order.
func riskyNew(p mergerule.Policy) []string {
	var out []string
	for _, r := range p.Rules {
		for _, pat := range riskyNewOf(r.When.Touches) {
			if !slices.Contains(out, pat) {
				out = append(out, pat)
			}
		}
	}
	return out
}

// followRiskyCopies is p with every "touches" list that riskyNewOf finds
// patterns missing from switched to follow the risky-files list as it
// grows (mergerule.FollowRisky): Customize's "Add them" on each such line
// at once. It only ever adds patterns. p is not changed.
func followRiskyCopies(p mergerule.Policy) mergerule.Policy {
	p.Rules = slices.Clone(p.Rules)
	changed := false
	for i, r := range p.Rules {
		if len(riskyNewOf(r.When.Touches)) > 0 {
			p.Rules[i].When.Touches = mergerule.FollowRisky(r.When.Touches)
			changed = true
		}
	}
	if changed {
		p.Preset = ""
	}
	return p
}

// draggedOf are the indexes of the lines the person moved.
func draggedOf(lines []editLine) []int {
	var out []int
	for i, l := range lines {
		if l.Dragged {
			out = append(out, i)
		}
	}
	return out
}

// testsFixed reports whether line 0 is the tests line, drawn "Always first":
// it can't be moved, removed or changed, and no line goes above it.
func testsFixed(lines []editLine) bool {
	return len(lines) > 0 && mergerule.TestsLineFirst(mergerule.Policy{Rules: []mergerule.Rule{lines[0].Rule}})
}

// keepFixedTests puts the saved "Always first" tests line back as line 1 of
// the posted lines: it can't be moved, removed or changed, so a hand-made
// post that does is ignored and the line stays as saved (line 1 of the post
// is taken to be it, as the page always draws it first). Nothing changes
// when the saved rules don't start with the tests line.
func keepFixedTests(lines []editLine, saved mergerule.Policy, canEdit bool) []editLine {
	if !canEdit || !mergerule.TestsLineFirst(saved) {
		return lines
	}
	first := linesOf(saved)[0]
	if len(lines) == 0 {
		return []editLine{first}
	}
	// The page always draws the fixed line first, so line 1 of a post is it,
	// whatever the post says it is.
	lines[0] = first
	return lines
}

// ---- What the page shows ---------------------------------------------------

// customizeView is the Customize page.
type customizeView struct {
	Repo string
	// Held is the versions of the repository's level the form sends back
	// with a save (heldField), "" when there are none to send.
	Held string
	// Lines in order; the first is drawn "Always first" when Fixed.
	Lines []customLine
	// Default is "Everything else"'s outcome (one of Outcomes, drawn
	// read-only); DefaultPick and DefaultCount are its picker and, for
	// reviewer agents and people, its stepper.
	Default      string
	Outcomes     []choice
	Picks        []choice
	DefaultPick  string
	DefaultCount *stepper
	// NewRule are the "Add a rule" buttons; Full: no more lines fit.
	NewRule []choice
	Full    bool
	// CanEdit: the controls are shown (an admin, settings kept, loaded).
	// Otherwise FromFile (no settings kept: .mergepace.yml) or the hint
	// that only admins change rules.
	CanEdit, FromFile, Loading bool
	// EditNote is why settings can't be changed when it isn't "not an
	// admin" (mergeForm.EditNote).
	EditNote string
	// Above is where the rules come from when the repository has none of
	// its own and can change them (#5860): Add them then says first that
	// it saves them as the repository's own. Nil otherwise.
	Above *rulesAbove
	// OwnSave: a Save was refused for saving rules from above as the
	// repository's own and said so (Problem); the next Save carries the
	// go-ahead (#5897).
	OwnSave bool
	// Version of the rules the page was first shown with, sent with Save.
	Version string
	// Changes is "Before you save" (ChangesLines against the rules in
	// force); Pending how many of them there are (the bar's "N changes").
	Changes []mergerule.Change
	Pending int
	// MovedTests: the saved first line isn't the tests line, so it is
	// shown moved (or added) to the top as a pending change.
	MovedTests bool
	// ServerFirst: the saved rules don't start with the tests line, and
	// the server's minimum holds every merge back while tests fail, so the
	// notice says that comes first (projects design, "The server's
	// floor").
	ServerFirst bool
	// FloorNotes and FloorLooser: after a save under a level above that
	// lets the repository only make its rules stricter, where that level's
	// rules decide and the lines that may be looser (the save check,
	// mergeSaveCheck).
	FloorNotes, FloorLooser []string
	// Looser are the "Looser:" lines a Save stopped on; Confirm sends them
	// back with the yes button.
	Looser  []string
	Confirm string
	// Saved, Unchanged: after a Save. Stale: the rules changed since the
	// page was shown; nothing was saved.
	Saved, Unchanged, Stale bool
	Problem                 string
	// Pulls is what the lines shown mean for the open pull requests; nil
	// while they are read. TryPR is the pull request asked about, with the
	// saved rules' answer (Try) or why there is none (TryErr).
	Pulls  *rulesPRList
	TryPR  int
	Try    *mergeAnswer
	TryErr string
	// TryMerged: the pull request tried was merged (in the last 30 days).
	TryMerged bool
	// NoApprovers: some line needs a person, and nobody but whoever opens
	// a pull request can approve one here.
	NoApprovers bool
	// DefaultShort is how many reviewer agents "Everything else" asks for
	// when that can't be met now (customLine.Short); 0 otherwise.
	DefaultShort int
	// ReviewersFix is where the hint's fix opens (reviewersFixHref).
	ReviewersFix string
	// FoldersOK: the folder picker could read the repository; FoldersNote
	// says when it is cut short.
	FoldersOK   bool
	FoldersNote string
	// Counted is how many open pull requests the counts cover, CountMore
	// whether there are more; Uncounted how many couldn't be checked.
	Counted, Uncounted int
	CountMore          bool
	// AnyCount: some line decides open pull requests, so a count shows
	// beside it; the note about the counts shows only then (#2932).
	AnyCount bool
	// ElseCount is how many open pull requests "Everything else" decides.
	ElseCount int
	// Reading: the first load of the page showed what Mergepace holds while
	// the folders, labels, counts or reviewers are still being read.
	// Refresh: the page asks again once, by itself (a first load only).
	Reading, Refresh bool
	// OpenPick is the picker panel open ("2:touches"), sent back with every
	// post so a redraw keeps it open.
	OpenPick string
	// At is the part a pressed button is answered at (shownPart).
	At string
	// Removed is the line a Remove just took out, drawn in its place with
	// Put it back; nil otherwise.
	Removed *removedLine
	// SavedNow are the rules as saved now, listed when a Save was refused
	// because they changed since the page was opened (Stale), beside what
	// the person had made, which stays.
	SavedNow []uiRow
}

// shownPart is the id of the part to show after the button verb on line i,
// from 0, of n: a new line, where a moved one went (to), the one now in a
// removed one's place, or "Before you save" after Cancel there. "" while
// editing: the page stays where the person is.
func shownPart(verb string, i, to, n int) string {
	switch verb {
	case "", "preview":
		return ""
	case "cancel":
		return "before-save"
	case "add":
		i = n - 1
	case "up":
		i--
	case "down":
		i++
	case "move":
		i = to
	}
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("line-%d", min(max(i, 0), n-1)+1)
}

// customLine is one line on the page.
type customLine struct {
	N     int // 1-based
	Name  string
	Fixed bool
	First bool // no Move up (the first, or the one under the tests line)
	Last  bool
	Conds []customCond
	More  []choice // the kinds it doesn't have yet ("+ and …")
	// Then is its outcome (one of Outcomes, drawn read-only); Pick and
	// Many are its picker and, for reviewer agents and people, its
	// stepper.
	Then  string
	Pick  string
	Many  *stepper
	Count int
	Raw   editLine
	// Picking: one of its picker panels is open.
	Picking bool
	// Short is how many reviewer agents the line asks for when that can't
	// be met now: 2 or more, and only Mergepace's own starts, which count
	// as one, can approve (reviewersShort, the same check as Setup's
	// reviewers row, #2999); 0 otherwise. The hint under the count only
	// informs: saving is still allowed.
	Short int
}

// customCond is one condition of a line, with its picker.
type customCond struct {
	Kind, Lead, Summary string
	// Part names the condition in its remove button ("Remove 'only docs/'
	// from rule 4"), so screen readers can tell the buttons apart (#3041).
	Part string
	// Boxes for files, folders and labels; Number for sizes; Value and
	// Picks for the single choices.
	Boxes  []pickBox
	Number int
	Unit   string
	// Bad: the size typed wasn't a number from 1 to maxSizeLimit; Typed is
	// what was typed, shown back beside the error.
	Bad   bool
	Typed string
	// Stepper draws a size.
	Stepper *stepper
	Value   string
	Picks   []choice
	// Open: its picker panel shows (the one picked, or one with nothing
	// picked yet); Key names it ("2:touches").
	Open bool
	Key  string
	// Risky is how many patterns the "Risky files" box (files pickers)
	// stands for; RiskyOn: it is ticked.
	Risky   int
	RiskyOn bool
	// Kept are the patterns of a "touches" line with the box ticked that
	// the default list already has: not shown, sent back with the box
	// (_kept), so nothing it listed is dropped unasked.
	Kept []string
	// NewRisky is how many patterns of today's default risky-files list a
	// copy of it saved earlier lacks (mergerule.RiskyCopy), for "N new
	// risky patterns since you saved. Add them?" (with Above on the view:
	// "since these were saved", and what adding them here does).
	NewRisky int
	// FoundOff are the found files this repository doesn't treat as risky
	// (risky_found_off), shown beside a "Risky files" box that is ticked.
	FoundOff []string
	// Opened are the folders opened on demand, sent back with every post.
	Opened []string
	// Pattern is what was typed in the picker's box and refused, shown back
	// in it; PatternWhy says why (editLine.Typed).
	Pattern, PatternWhy string
}

// pickBox is one entry of a picker: a checkbox, or (More set) a button that
// shows the folders inside More.
type pickBox struct {
	Value, Title string
	On           bool
	Depth        int
	More         string
}

// condLead is the words before kind k's value in a sentence.
func condLead(k string) string {
	switch k {
	case condTouches:
		return "it changes"
	case condOnly:
		return "it only changes"
	case condLines:
		return "it is at most"
	case condFiles:
		return "it changes at most"
	case condLabels:
		return "it has the label"
	case condBy:
		return "it was opened by"
	case condOutside:
		return "it changes files its task doesn't name"
	}
	return ""
}

// condPart is c in a few words, as its remove button names it: "only
// docs/", "at most 300 lines", "label ready", "opened by an agent". A list
// with nothing picked yet, or a size that isn't a number, is named by its
// kind ("files or folders it only changes", "size in lines").
func condPart(c customCond) string {
	switch c.Kind {
	case condTouches, condOnly, condLabels:
		if c.Summary == "" || c.Summary == "pick…" {
			return condAdd[c.Kind]
		}
		switch c.Kind {
		case condOnly:
			return "only " + c.Summary
		case condLabels:
			return "label " + c.Summary
		}
		return c.Summary
	case condLines, condFiles:
		if c.Bad || c.Number <= 0 {
			return condAdd[c.Kind]
		}
		return fmt.Sprintf("at most %d %s", c.Number, c.Unit)
	case condBy, condAlerts, condCI:
		for _, p := range c.Picks {
			if p.Value == c.Value {
				if c.Kind == condBy {
					return "opened by " + p.Title
				}
				return p.Title
			}
		}
	}
	return condAdd[c.Kind]
}

// patternTitle is a pattern as the picker names it: "docs/" for docs/**.
func patternTitle(p string) string {
	if p == anyMarkdown {
		return "Any README or .md file"
	}
	if d, ok := strings.CutSuffix(p, "/**"); ok && !strings.ContainsAny(d, "*?[") {
		return d + "/"
	}
	return p
}

// listSummary is a list's button text: "docs/", "docs/ and 2 more", or
// "risky files (21 patterns)" when it holds the whole risky-files list
// (riskyOn), with "and N more" for anything else it lists.
func listSummary(list, risky []string, riskyOn bool) string {
	if riskyOn {
		return riskySummary(len(risky), len(withoutFold(list, risky)))
	}
	switch {
	case len(list) == 0:
		return "pick…"
	case len(list) == 1:
		return patternTitle(list[0])
	}
	return fmt.Sprintf("%s and %d more", patternTitle(list[0]), len(list)-1)
}

// riskySummary is "risky files (n patterns)", with "and N more" for the
// rest patterns shown beside it.
func riskySummary(n, rest int) string {
	t := fmt.Sprintf("risky files (%d patterns)", n)
	if n == 1 {
		t = "risky files (1 pattern)"
	}
	if rest > 0 {
		t += fmt.Sprintf(" and %d more", rest)
	}
	return t
}

// riskyInForce is the risky-files list in force at this repository, as the
// "Risky files (N patterns)" box counts it: the default list and the
// patterns found in the repository's own files, each once (ignoring case).
// Other lines' own "touches" patterns aren't part of it (#2932).
func riskyInForce(p mergerule.Policy) []string {
	var out []string
	for _, g := range append(slices.Clone(mergerule.Sensitive), p.Found...) {
		if !slices.ContainsFunc(out, func(d string) bool { return strings.EqualFold(g, d) }) {
			out = append(out, g)
		}
	}
	return out
}

// riskyKept splits a "touches" list with mergerule.RiskyMarker into the
// patterns the default list already has (kept, not shown: the "Risky
// files" box stands for them) and the line's own (shown in the picker).
func riskyKept(list []string) (kept, own []string) {
	for _, g := range list {
		switch {
		case g == mergerule.RiskyMarker:
		case slices.ContainsFunc(mergerule.Sensitive, func(d string) bool { return strings.EqualFold(g, d) }):
			kept = append(kept, g)
		default:
			own = append(own, g)
		}
	}
	return kept, own
}

// withoutFold is list without the patterns in drop, ignoring case.
func withoutFold(list, drop []string) []string {
	var out []string
	for _, p := range list {
		if !slices.ContainsFunc(drop, func(d string) bool { return strings.EqualFold(p, d) }) {
			out = append(out, p)
		}
	}
	return out
}

// holdsAll reports whether list holds every pattern of want (a non-empty
// list), ignoring case.
func holdsAll(list, want []string) bool {
	return len(want) > 0 && len(withoutFold(want, list)) == 0
}

// fileBoxes are a files condition's picker: what the line lists beyond the
// boxes below (ticked), then the repository's folders as a checklist tree
// (two levels open, deeper ones on demand: a folder with folders of its own
// gets "Show folders in …" until it is in opened), and "Any README or .md
// file". The "Risky files" box is the template's (riskyOn): while it is
// ticked, the risky patterns are its own and are left out here. used are the
// opened folders the tree has, to send back.
func fileBoxes(list []string, tree *pickerTree, risky []string, riskyOn bool, opened []string) (out []pickBox, used []string) {
	if riskyOn {
		list = withoutFold(list, risky)
	}
	has := func(v string) bool {
		return slices.ContainsFunc(list, func(p string) bool { return strings.EqualFold(p, v) })
	}
	listed := func(v string) bool {
		return slices.ContainsFunc(out, func(b pickBox) bool { return b.More == "" && strings.EqualFold(b.Value, v) })
	}
	if tree != nil {
		var walk func(fs []pickerFolder, depth int)
		walk = func(fs []pickerFolder, depth int) {
			for _, f := range fs {
				out = append(out, pickBox{Value: f.Value, Title: f.Path + "/", On: has(f.Value), Depth: min(depth, maxDepth)})
				switch {
				case len(f.Folders) > 0:
					walk(f.Folders, depth+1)
				case f.Inside && slices.Contains(opened, f.Path):
					used = append(used, f.Path)
					walk(tree.under(f.Path, 1), depth+1)
				case f.Inside:
					out = append(out, pickBox{More: f.Path, Title: "Show folders in " + f.Path + "/", Depth: min(depth+1, maxDepth)})
				}
			}
		}
		walk(tree.under("", pickerLevels), 0)
	}
	if !listed(anyMarkdown) {
		out = append(out, pickBox{Value: anyMarkdown, Title: patternTitle(anyMarkdown), On: has(anyMarkdown)})
	}
	var mine []pickBox
	for _, p := range list {
		if !listed(p) {
			mine = append(mine, pickBox{Value: p, Title: patternTitle(p), On: true})
		}
	}
	return append(mine, out...), used
}

// labelBoxes are a label condition's checkboxes: the line's labels
// (ticked), then the repository's.
func labelBoxes(list, repoLabels []string) []pickBox {
	var out []pickBox
	for _, l := range list {
		out = append(out, pickBox{Value: l, Title: l, On: true})
	}
	for _, l := range repoLabels {
		if !slices.ContainsFunc(list, func(x string) bool { return strings.EqualFold(x, l) }) {
			out = append(out, pickBox{Value: l, Title: l})
		}
	}
	return out
}
