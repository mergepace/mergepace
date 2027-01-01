package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/looser"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/safe"
)

// ---- Customize your rules (#283) ------------------------------------------
//
// docs/design/ui/README.md, "Rules and settings without typing", "Customize:
// pick, don't type" (mockup RulesCustomize.dc.html): every saved line, in
// order, as a sentence with its conditions joined by "and"; outcomes and
// numbers picked; folders and labels from the repository; add, remove and
// reorder (drag, or Move up / Move down); "Before you save" lists what
// changes (mergerule.ChangesLines); one Save/Discard bar. Save carries the
// version of the rules the page was first shown with and is checked again,
// with a fresh admin check, under the settings lock; anything looser saves
// only once its "Looser:" lines come back confirmed.
//
// The page works without script: every button posts the whole form, and the
// lines being edited travel in it. With script, a change redraws the page
// (htmx) and lines can be dragged (app.js).

// Condition kinds a line can have, in the order a sentence names them.
const (
	condTouches = "touches"
	condOnly    = "only"
	condLines   = "lines"
	condFiles   = "files"
	condLabels  = "labels"
	condBy      = "by"
	condAlerts  = "alerts"
	condCI      = "ci"
	// condOutside is outside_paths (#1026): it changes files outside its
	// task's Paths. It takes no value: having it is the condition.
	condOutside = "outside"
)

var condKinds = []string{condTouches, condOnly, condLines, condFiles, condLabels, condBy, condAlerts, condCI, condOutside}

// condAdd are the words of each kind's "+ and …" and "Add a rule" buttons.
var condAdd = map[string]string{
	condTouches: "files or folders it changes",
	condOnly:    "files or folders it only changes",
	condLines:   "size in lines",
	condFiles:   "number of files",
	condLabels:  "label",
	condBy:      "who opened it",
	condAlerts:  "security alert",
	condCI:      "tests",
	condOutside: "files its task doesn't name",
}

// newRuleKinds are the "Add a rule" buttons (the mockup's four, then the
// rest), with their words.
var newRuleKinds = []choice{
	{condTouches, "+ by files or folders"}, {condLines, "+ by size"}, {condLabels, "+ by label"}, {condBy, "+ by who opened it"},
	{condAlerts, "+ by security alert"}, {condCI, "+ by tests"}, {condOutside, "+ by files its task doesn't name"},
}

// The size pickers start at the current defaults (300 lines, 15 files).
const (
	defaultMaxLines = 300
	defaultMaxFiles = 15
)

// anyMarkdown is the "Any README or .md file" choice of the file pickers.
const anyMarkdown = "**/*.md"

// editLine is one line as it is being edited: the rule, which conditions it
// has (a files or label condition may still be empty, so it is kept as a
// kind; Save refuses it until something is picked), and whether the person
// moved it (dragged or Move up / Move down), so "Moved:" names it.
type editLine struct {
	Rule    mergerule.Rule
	Has     []string
	Dragged bool
	// Opened are the folders whose own folders the person asked to see in
	// a files picker ("Show folders in …"), by condition kind.
	Opened map[string][]string
	// BadNumber holds what was typed in a size field that isn't a number
	// from 1 to maxSizeLimit, by condition kind: shown back with an error,
	// and Save refuses it (never saved as "no limit").
	BadNumber map[string]string
	// BadThen is the outcome picked when its count (how many reviewer
	// agents or people) wasn't a number in range: shown back with an
	// error, and Save refuses it (the line has no outcome).
	BadThen *outcomePick
	// Typed and TypedWhy hold, by condition kind, a pattern typed in a
	// files picker's box that covers no file in the repository, and why:
	// shown back in the box with why, left out of the rule, and Save
	// refuses it (#1790).
	Typed, TypedWhy map[string]string
}

// maxSizeLimit is the most a lines or files limit can be (what the rules
// accept).
const maxSizeLimit = 1_000_000

// maxOpened caps the folders one files picker keeps opened.
const maxOpened = 20

// maxDepth is the deepest a folder is indented in a picker.
const maxDepth = 5

// customizeFor builds the page for lines (and def) being edited, against
// cur, the rules in force. canEdit: the controls are shown.
func (s *Server) customizeFor(ctx context.Context, repo string, lines []editLine, def mergerule.Outcome, cur mergerule.Policy, canEdit bool) *customizeView {
	v := &customizeView{Repo: repo, Default: outcomeValue(def), Outcomes: outcomeChoices, Picks: outcomePicks, CanEdit: canEdit, Full: len(lines) >= mergerule.MaxRules}
	dp := pickOf(def)
	v.DefaultPick, v.DefaultCount = dp.Kind, outcomeStepper("default_then", "for everything else", dp)
	if canEdit {
		v.NewRule = newRuleKinds
	}
	fixed := testsFixed(lines)
	now := editedPolicy(lines, def, cur)
	risky := cur.RiskyPaths()
	inForce := riskyInForce(cur)
	// As the rules in force read them: under a lock from above, the
	// level's list, not the repository's own.
	foundOff := s.foundOffInForce(ctx, repo)
	// The slow reads (folders, labels, counts, approvers) start together.
	// The first load of the page waits for them only a moment, then shows
	// what is held and says it is still reading (v.Reading); a redraw after
	// a change waits for them as it always did.
	rd := s.startCustomizeReads(ctx, repo, now, cur, canEdit, def, lines)
	deadline := ctx
	if customizeQuick(ctx) {
		var cancel context.CancelFunc
		deadline, cancel = context.WithTimeout(ctx, s.customizeWaitFor())
		defer cancel()
	}
	var tree *pickerTree
	var repoLabels []string
	counts := make([]int, len(now.Rules)+1)
	if canEdit {
		if r, ok := takeRead(deadline, rd.tree); ok {
			if r.tree != nil {
				tree, v.FoldersOK = r.tree, true
				switch more := tree.MoreFolders(); {
				case more > 0 && !tree.Complete:
					v.FoldersNote = fmt.Sprintf("and at least %d more folders", more)
				case more > 0:
					v.FoldersNote = fmt.Sprintf("and %d more folders", more)
				case !tree.Complete:
					v.FoldersNote = "This repository is too big to list whole: some folders may be missing. Type a pattern for them."
				}
			}
		} else {
			v.Reading = true
		}
		if r, ok := takeRead(deadline, rd.labels); ok {
			repoLabels = r
		} else {
			v.Reading = true
		}
	}
	if c, ok := takeRead(deadline, rd.counts); ok {
		counts = c.counts
		v.Counted, v.Uncounted, v.CountMore = c.view.Counted, c.view.Uncounted, c.view.CountMore
	} else {
		v.Reading = true
	}
	if n := len(counts); n > 0 {
		v.ElseCount = counts[n-1]
		v.AnyCount = v.ElseCount > 0
	}
	needsPerson := def.Kind == mergerule.People
	for i, l := range lines {
		cl := customLine{N: i + 1, Name: l.Rule.Name, Fixed: i == 0 && fixed, Then: outcomeValue(l.Rule.Then), Raw: l,
			First: i == 0 || (i == 1 && fixed), Last: i == len(lines)-1, Count: counts[i]}
		v.AnyCount = v.AnyCount || counts[i] > 0
		p := pickOf(l.Rule.Then)
		if l.BadThen != nil {
			p = *l.BadThen
		}
		cl.Pick, cl.Many = p.Kind, outcomeStepper(fmt.Sprintf("r%d_then", i+1), fmt.Sprintf("for rule %d", i+1), p)
		needsPerson = needsPerson || l.Rule.Then.Kind == mergerule.People
		c := l.Rule.When
		for _, k := range l.Has {
			cc := customCond{Kind: k, Lead: condLead(k), Key: fmt.Sprintf("%d:%s", i+1, k)}
			switch k {
			case condTouches, condOnly:
				list := c.Touches
				if k == condOnly {
					list = c.OnlyIn
				}
				if k == condTouches {
					// The box is the marker: the default list as it grows
					// (the list in force, which RiskyMarker means here).
					// A full copy of the default list (saved before the
					// marker existed) reads as the box ticked: its patterns
					// are kept, so the next Save stores the marker and only
					// adds patterns (#2932).
					cc.Risky = len(inForce)
					cc.RiskyOn = slices.Contains(list, mergerule.RiskyMarker) || holdsAll(list, mergerule.Sensitive)
					own := list
					if cc.RiskyOn {
						cc.Kept, own = riskyKept(list)
						cc.Summary = riskySummary(cc.Risky, len(own))
					} else {
						cc.Summary = listSummary(list, nil, false)
						if missing := riskyNewOf(list); len(missing) > 0 && canEdit {
							cc.NewRisky = len(missing)
						}
					}
					cc.Boxes, cc.Opened = fileBoxes(own, tree, nil, false, l.Opened[k])
				} else {
					// The count is the risky-files list in force here
					// (the saved rules' own "touches" lines and the
					// repository's found patterns included), not the default
					// list's length.
					cc.Risky, cc.RiskyOn = len(risky), holdsAll(list, risky)
					cc.Summary = listSummary(list, risky, cc.RiskyOn)
					cc.Boxes, cc.Opened = fileBoxes(list, tree, risky, cc.RiskyOn, l.Opened[k])
				}
				if cc.RiskyOn {
					cc.FoundOff = foundOff
				}
				cc.Open = len(list) == 0
			case condLabels:
				cc.Summary = listSummary(c.Labels, nil, false)
				cc.Boxes = labelBoxes(c.Labels, repoLabels)
				cc.Open = len(c.Labels) == 0
			case condLines:
				cc.Number, cc.Unit = c.MaxLines, "lines"
			case condFiles:
				cc.Number, cc.Unit = c.MaxFiles, "files"
			case condBy:
				cc.Value, cc.Picks = c.OpenedBy, byPicks
			case condAlerts:
				cc.Value, cc.Picks = c.Alerts, alertPicks
			case condCI:
				cc.Value, cc.Picks = c.CI, ciPicks
			}
			if typed, bad := l.BadNumber[k]; bad {
				cc.Bad, cc.Typed = true, typed
			}
			cc.Pattern, cc.PatternWhy = l.Typed[k], l.TypedWhy[k]
			if k == condLines || k == condFiles {
				cc.Stepper = sizeStepper(fmt.Sprintf("r%d_%s", i+1, k), i+1, cc)
			}
			cc.Part = condPart(cc)
			cl.Conds = append(cl.Conds, cc)
		}
		for _, k := range condKinds {
			if !slices.Contains(l.Has, k) {
				cl.More = append(cl.More, choice{k, condAdd[k]})
			}
		}
		v.Lines = append(v.Lines, cl)
	}
	s.reviewersHint(ctx, repo, lines, def, v)
	if needsPerson {
		if a, ok := takeRead(deadline, rd.approvers); !ok {
			v.Reading = true
		} else if a.ok && a.n == 0 {
			v.NoApprovers = true
		}
	}
	return v
}

// reviewersHint fills v's hints for the lines (and "Everything else") whose
// outcome, as edited, asks for 2 or more reviewer agents that can't be
// given now (reviewersShort over reviewersFact, the check Setup and Rules ›
// What's on now use). A count typed wrong (BadThen) gets no hint: its error
// shows instead. Rules that can't be read show none (unknown).
func (s *Server) reviewersHint(ctx context.Context, repo string, lines []editLine, def mergerule.Outcome, v *customizeView) {
	outs := []mergerule.Outcome{def}
	for _, l := range lines {
		if l.BadThen == nil {
			outs = append(outs, l.Rule.Then)
		}
	}
	if !needsReviewers(outs...) {
		return
	}
	r := s.reviewersFact(ctx, repo)
	for i, l := range lines {
		if l.BadThen == nil && reviewersShort(r, l.Rule.Then) {
			v.Lines[i].Short = l.Rule.Then.ReviewersNeeded()
		}
	}
	if reviewersShort(r, def) {
		v.DefaultShort = def.ReviewersNeeded()
	}
	v.ReviewersFix = reviewersFixHref(repo)
}

// lineCounts is how many open pull requests each line of p decides (the
// last entry is "Everything else"), from the facts Mergepace already holds
// (the same as "What this means for your open pull requests"), over the
// newest rulesPRsShown. Pull requests whose facts can't be read now aren't
// counted (v.Uncounted).
func (s *Server) lineCounts(ctx context.Context, repo string, p mergerule.Policy, v *customizeView) []int {
	counts := make([]int, len(p.Rules)+1)
	if s.Router == nil || p.Validate() != nil {
		return counts
	}
	open, err := s.Router.OpenPulls(ctx, repo)
	if err != nil {
		return counts
	}
	slices.SortFunc(open, func(a, b codehost.Change) int { return b.Created.Compare(a.Created) })
	if len(open) > rulesPRsShown {
		open, v.CountMore = open[:rulesPRsShown], true
	}
	facts, _ := s.openFacts(ctx, repo, open)
	for i := range open {
		h, ok := facts[i]
		if !ok || h.cut {
			v.Uncounted++
			continue
		}
		v.Counted++
		if d := p.Decide(h.facts); d.Rule > 0 {
			counts[d.Rule-1]++
		} else {
			counts[len(p.Rules)]++
		}
	}
	return counts
}

// ---- Handlers ----------------------------------------------------------------

// customizeStart is the rules in force and how the page starts: those lines,
// with the tests line moved (or added) to the top as a pending change when
// it isn't first.
func (s *Server) customizeStart(r *http.Request, repo string, canEdit bool) (f *mergeForm, lines []editLine, def mergerule.Outcome, moved bool) {
	f = s.mergeFormFor(r, repo, canEdit)
	// A "touches" line with the marker @risky keeps it: the "Risky files"
	// box is ticked, and a save stores the marker, never a copy (#2919).
	start := f.Policy
	if canEdit && !mergerule.TestsLineFirst(start) {
		start, moved = mergerule.MoveTestsFirst(start), true
	}
	return f, linesOf(start), start.Default, moved
}

// customizePage is GET /r/{owner}/{name}/rules/customize.
func (s *Server) customizePage(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	s.rememberRepo(w, r, repo)
	canEdit := s.Settings != nil && s.canEdit(r.Context(), r, repo)
	// A first load answers from what Mergepace holds: the repository's ID
	// as kept (a save reads it fresh, and refuses if the rules changed),
	// and only a moment's wait on the slow reads.
	ctx := customizeQuickCtx(r.Context())
	if s.RepoIDs != nil {
		if _, err := s.RepoIDs.Cached(repo); err == nil {
			ctx = keptIDsOnly(ctx)
		}
	}
	r = r.WithContext(ctx)
	f, lines, def, _ := s.customizeStart(r, repo, canEdit)
	v := s.customizeShow(r, repo, f, lines, def, "")
	q := r.URL.Query()
	// The page's own refresh carries refreshed=1 and asks no more: once.
	v.Refresh = v.Reading && q.Get("refreshed") != "1"
	v.Saved, v.Unchanged = q.Get("saved") == "1", q.Get("unchanged") == "1"
	if v.Saved && !v.Unchanged {
		// The save check of the rules now saved, as the save made it:
		// where they may be looser than a level above's, those decide.
		if ck, p := f.hold.check(s, f.Policy); p == nil {
			v.FloorNotes, v.FloorLooser = ck.notes, ck.looser
		}
	}
	s.renderCustomize(w, r, repo, v)
}

// customizeShow is the page for lines against f (the rules in force), with
// the picker panel open ("2:touches", or "").
func (s *Server) customizeShow(r *http.Request, repo string, f *mergeForm, lines []editLine, def mergerule.Outcome, open string) *customizeView {
	canEdit := f.CanEdit && !f.Loading
	pulls := customizePulls(s, r, repo, f.Policy, editedPolicy(lines, def, f.Policy))
	v := s.customizeFor(r.Context(), repo, lines, def, f.Policy, canEdit)
	wait := r.Context()
	if customizeQuick(wait) {
		var cancel context.CancelFunc
		wait, cancel = context.WithTimeout(wait, s.customizeWaitFor())
		defer cancel()
	}
	if l, ok := takeRead(wait, pulls); ok {
		v.Pulls = l
	} else {
		v.Reading = true
	}
	v.TryPR, v.Try, v.TryMerged, v.TryErr = tryPull(s, r, repo)
	if r.Method == http.MethodPost {
		// A refused count for "Everything else" is shown back as typed.
		if _, p, ok := readOutcome(r, "default_then"); !ok && p.Bad {
			v.DefaultPick, v.DefaultCount, v.DefaultShort = p.Kind, outcomeStepper("default_then", "for everything else", p), 0
		}
	}
	for i := range v.Lines {
		l := &v.Lines[i]
		for j := range l.Conds {
			c := &l.Conds[j]
			c.Open = canEdit && (c.Open || c.Key == open)
			if c.Open && c.Key == open {
				v.OpenPick = open
			}
			l.Picking = l.Picking || c.Open
		}
	}
	v.FromFile, v.Loading, v.Version, v.Problem, v.EditNote = s.Settings == nil, f.Loading, f.Version, f.Problem, f.EditNote
	if canEdit && !f.Custom {
		v.Above = rulesAboveOf(repo, f.hold)
	}
	v.MovedTests = canEdit && testsFixed(lines) && !mergerule.TestsLineFirst(f.Policy)
	if floor, _, ok := s.Config.Lock.MergeFloor(s.Config.Merge); ok && testsGuard(floor) && !mergerule.TestsLineFirst(f.Policy) {
		v.ServerFirst = true
	}
	if canEdit {
		v.Changes = mergerule.ChangesLines(f.Policy, editedPolicy(lines, def, f.Policy), draggedOf(lines)...)
		for _, c := range v.Changes {
			if c.Kind != mergerule.ChangeNothingLooser {
				v.Pending++
			}
		}
	}
	return v
}

// customizePulls reads, behind the page, what the rules shown (now, over the
// saved cur) mean for the open pull requests, as the person's own reads.
func customizePulls(s *Server, r *http.Request, repo string, cur, now mergerule.Policy) <-chan *rulesPRList {
	changed := !reflect.DeepEqual(cur, now)
	return startRead(s.asPerson(r.Context(), r, repo), func(ctx context.Context) *rulesPRList {
		l := s.rulesPRs(ctx, repo, s.policyWithFound(ctx, repo, now), false, changed)
		if l != nil && now.Validate() != nil {
			l.uncheck()
		}
		return l
	})
}

// tryPull is "Try it on a pull request" (?pr=): what the saved rules, and the
// holds can_merge counts, say about it now. n is 0 when none is asked about.
// One merged in the last 30 days is tried too (merged true): what the rules
// say about it as it was, a try that notes nothing (tryMergedCtx, #1790).
func tryPull(s *Server, r *http.Request, repo string) (n int, ans *mergeAnswer, merged bool, problem string) {
	n, err := strconv.Atoi(r.URL.Query().Get("pr"))
	if err != nil || n <= 0 {
		return 0, nil, false, ""
	}
	got, err := s.decideMerge(r.Context(), repo, n)
	var closed *closedError
	if errors.As(err, &closed) && closed.merged {
		if got, err = s.decideMerge(tryMergedCtx(r.Context()), repo, n); err == nil {
			// Merged: a pause or the brake has nothing left to hold.
			return n, &got, true, ""
		}
		if errors.Is(err, errClosed) {
			return n, nil, true, "It was merged more than 30 days ago. Try one that is open, or merged since."
		}
	}
	if err != nil {
		return n, nil, false, mergeFail(err)
	}
	// A pause, the brake and changes asked hold it as in apiCanMerge: the page
	// never says "can be merged now" while Mergepace wouldn't merge it.
	rulesAllow := got.Allowed
	paused := s.pauseMerge(&got)
	s.holdChangesPaused(&got, paused)
	if rulesAllow && !paused {
		s.modeRulesWords(&got)
	}
	return n, &got, false, ""
}

// renderCustomize draws the page.
func (s *Server) renderCustomize(w http.ResponseWriter, r *http.Request, repo string, v *customizeView) {
	if v != nil {
		v.Held = s.heldShown(r.Context(), repo)
	}
	s.render(w, "customize", "layout.html", s.page(r, pageData{Title: "Folders with their own rule in " + repo, Repo: repo, Repos: s.myRepos(r),
		Tab: tabRules, Customize: v}))
}

// ---- Reads that come after ---------------------------------------------------

// customizeWait is how long a first load of Customize waits for the slow
// reads before it shows what is held.
const customizeWait = 250 * time.Millisecond

// customizeWaitFor is how long a first load of Customize waits for the
// slow reads: customizeWait through pageWait, or the server's own wait
// (customizeWaitTest) in a test of the "still reading" answer.
func (s *Server) customizeWaitFor() time.Duration {
	if s.customizeWaitTest > 0 {
		return s.customizeWaitTest
	}
	return pageWait(customizeWait)
}

type customizeQuickKey struct{}

// customizeQuickCtx marks ctx as a first load: customizeFor waits only
// customizeWait for the slow reads.
func customizeQuickCtx(ctx context.Context) context.Context {
	return context.WithValue(ctx, customizeQuickKey{}, true)
}

func customizeQuick(ctx context.Context) bool {
	q, _ := ctx.Value(customizeQuickKey{}).(bool)
	return q
}

type treeRead struct{ tree *pickerTree }
type countRead struct {
	counts []int
	view   customizeView
}
type approverRead struct {
	n  int
	ok bool
}

// customizeReads are the slow reads of one view, under way.
type customizeReads struct {
	tree      <-chan treeRead
	labels    <-chan []string
	counts    <-chan countRead
	approvers <-chan approverRead
}

// customizeReadWait is a read's own deadline: it outlives a page that
// stopped waiting, so the next view finds its answer held.
const customizeReadWait = 15 * time.Second

// startRead runs fn on its own deadline, apart from the request.
func startRead[T any](ctx context.Context, fn func(context.Context) T) <-chan T {
	out := make(chan T, 1)
	base, cancel := context.WithTimeout(context.WithoutCancel(ctx), customizeReadWait)
	// A read that panics sends nothing: its page shows it as not read
	// once its own wait ends (takeRead).
	safe.Go("customize read", func() {
		defer cancel()
		out <- fn(base)
	})
	return out
}

// takeRead is the answer of a read if it comes before ctx ends.
func takeRead[T any](ctx context.Context, ch <-chan T) (v T, ok bool) {
	select {
	case v = <-ch:
		return v, true
	case <-ctx.Done():
		select {
		case v = <-ch:
			return v, true
		default:
			return v, false
		}
	}
}

func (s *Server) startCustomizeReads(ctx context.Context, repo string, now, cur mergerule.Policy, canEdit bool, def mergerule.Outcome, lines []editLine) customizeReads {
	var rd customizeReads
	if canEdit {
		rd.tree = startRead(ctx, func(c context.Context) treeRead {
			t, _ := s.cachedRiskyTree(c, repo)
			return treeRead{t}
		})
		rd.labels = startRead(ctx, func(c context.Context) []string {
			l, _ := s.pickerLabels(c, repo)
			return l
		})
	}
	rd.counts = startRead(ctx, func(c context.Context) countRead {
		var tmp customizeView
		return countRead{counts: s.lineCounts(c, repo, now, &tmp), view: tmp}
	})
	rd.approvers = startRead(ctx, func(c context.Context) approverRead {
		if def.Kind != mergerule.People && !slices.ContainsFunc(lines, func(l editLine) bool { return l.Rule.Then.Kind == mergerule.People }) {
			return approverRead{}
		}
		n, ok := s.approversForRules(c, repo, cur.Reviewers)
		return approverRead{n, ok}
	})
	return rd
}

// StatusUI is the line after a save: "Saved." or "Nothing changed."; nil
// before one.
func (v *customizeView) StatusUI() *uiNotice {
	switch {
	case v.Unchanged:
		return &uiNotice{Text: "Nothing changed. These were already the rules."}
	case v.Saved:
		return &uiNotice{Tone: toneOK, Text: strings.Join(append([]string{"Saved."}, v.FloorNotes...), " ")}
	}
	return nil
}

// TestsNote is the notice for rules that don't start with the tests line:
// for an admin it is moved to the top on Save (MovedTests); with the
// server's minimum on, failing tests block every merge anyway, and the
// notice says so. "" when neither.
func (v *customizeView) TestsNote() string {
	const moved = "\"When tests fail or haven't run → nothing merges\" wasn't your first rule. It goes to the top when you save"
	const first = "Failing tests still block every merge: this server's minimum comes first."
	switch {
	case v.MovedTests && v.ServerFirst:
		return moved + ". " + first
	case v.MovedTests:
		return moved + ": failing tests then block every pull request."
	case v.ServerFirst:
		return "Your rules don't start with \"When tests fail or haven't run → nothing merges\". " + first
	}
	return ""
}

// NoApproversUI says nobody else can approve here and how to fix it.
func (v *customizeView) NoApproversUI() *uiNotice {
	return &uiNotice{Tone: toneBad, Text: noApproversText(" A rule that needs a person can never be met."),
		Action: &uiAction{Label: "Add a reviewer account", Href: reviewersFixHref(v.Repo)}}
}

// LooserUI is what a Save that lets more through asks first: the "Looser:"
// lines with the yes button and Cancel, both submitting the page's form.
func (v *customizeView) LooserUI() *uiLooser {
	if len(v.Looser) == 0 {
		return nil
	}
	use := uiFormAction("", "customize-form", "action", "save")
	use.Primary = true
	return uiLooserAsk("customize-looser", use, uiFormAction("", "customize-form", "action", "cancel"), v.Looser...).In(looser.Of(string(levels.Merge)))
}

// ChangeNotes are the "Before you save" lines as notices: a looser one is
// a warning.
func (v *customizeView) ChangeNotes() []*uiNotice {
	out := make([]*uiNotice, 0, len(v.Changes))
	for _, c := range v.Changes {
		n := &uiNotice{Text: c.Text}
		if c.Kind == "looser" {
			n.Tone = toneWarn
		}
		out = append(out, n)
	}
	return out
}

// PlainName is the line's name as the page says it.
func (l customLine) PlainName() string { return lineName(l.Name) }

// PullsNote says under which rules the open pull requests are shown, or that
// they are still being read.
func (v *customizeView) PullsNote() *uiNotice {
	l := v.Pulls
	switch {
	case l == nil && v.Reading:
		return &uiNotice{Text: "Reading them. They show here in a moment."}
	case l == nil || l.Err:
		return &uiNotice{Tone: toneWarn, Text: "Can't list your open pull requests right now. Reload in a minute."}
	case len(l.Rows) == 0:
		return nil
	}
	say := "Under the rules above."
	if l.Problem {
		say = "The rules above have a problem: fix it to see what they mean."
	} else if v.Pending > 0 {
		say = "Under the rules above, not saved yet."
	}
	if l.Unread > 0 {
		say += " Pull requests Mergepace can't check right now never count as fine."
	}
	if l.Resorted && !l.Problem {
		say += " Approvals count under the saved reviewer settings until you save."
	}
	if l.Reading {
		say += " Still reading some pull requests: reload in a few seconds."
	}
	if l.More {
		say += fmt.Sprintf(" Showing the newest %d of %d.", len(l.Rows), l.Total)
	}
	return &uiNotice{Text: say}
}

// PullsEmpty is said when no pull request is open.
func (v *customizeView) PullsEmpty() *uiEmpty {
	if v.Pulls == nil || v.Pulls.Err || len(v.Pulls.Rows) > 0 {
		return nil
	}
	return &uiEmpty{Text: "No open pull requests right now."}
}

// PullRows are the open pull requests, each with what would happen to it.
func (v *customizeView) PullRows() (rows []uiRow) {
	if v.Pulls == nil {
		return nil
	}
	for _, p := range v.Pulls.Rows {
		row := uiRow{Title: fmt.Sprintf("#%d %s", p.Number, p.Title), Href: fmt.Sprintf("%s/pr/%d", repoPath(v.Repo), p.Number), Line: strings.TrimSpace(p.Text + " " + p.Decided)}
		if p.Unknown {
			row.Line = "Can't check right now"
		} else if p.Waits {
			row.Pill = &uiPill{Text: "Waits", Tone: toneWarn}
		}
		rows = append(rows, row)
	}
	return rows
}

// TryNote is the answer of "Try it on a pull request"; nil when none was asked.
// For a merged pull request it says what the saved rules say about it as it
// was, and that the try changed nothing.
func (v *customizeView) TryNote() *uiNotice {
	pr := fmt.Sprintf("Pull request #%d", v.TryPR)
	if v.TryMerged {
		pr += " (merged)"
	}
	switch {
	case v.TryErr != "":
		return &uiNotice{Tone: toneBad, Text: pr + ": " + v.TryErr}
	case v.Try == nil:
		return nil
	case v.TryMerged && v.Try.Allowed:
		return &uiNotice{Tone: toneOK, Text: strings.TrimSpace(pr + ": the saved rules would let it merge. " + v.Try.Why + " This was a try: nothing changed.")}
	case v.TryMerged:
		return &uiNotice{Tone: toneWarn, Text: strings.TrimSpace(pr + ": the saved rules would hold it. " + v.Try.Why + " " + v.Try.Needs + " This was a try: nothing changed.")}
	case v.Try.Allowed:
		return &uiNotice{Tone: toneOK, Text: strings.TrimSpace(pr + ": can be merged now. " + v.Try.Why + " " + v.Try.Needs)}
	}
	return &uiNotice{Tone: toneWarn, Text: strings.TrimSpace(pr + ": can't be merged yet. " + v.Try.Why + " " + v.Try.Needs)}
}
