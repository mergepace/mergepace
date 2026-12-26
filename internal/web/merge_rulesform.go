package web

import (
	"context"
	"errors"
	"fmt"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
	"html"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ---- Settings page -------------------------------------------------------

// mergeForm is the merge rules page.
type mergeForm struct {
	Repo string
	// Recent is Recent changes; nil when this server keeps no history.
	Recent *recentChanges
	// Held is the versions of the repository's level the page's forms send
	// back with a save (heldField), "" when there are none to send.
	Held   string
	Policy mergerule.Policy
	// ReviewerPicks are the trusted reviewer accounts offered as tick boxes
	// (reviewerPicks).
	ReviewerPicks []reviewerPick
	Custom        bool // the repository has its own rules
	CanEdit       bool
	// EditNote says why the settings can't be changed when that isn't "not
	// an admin" (the admin check couldn't be answered, or the settings
	// didn't load); "" otherwise (editblocked.go).
	EditNote string
	Loading  bool
	// Moving: the repository's saved settings are still being moved to
	// levels, so a save would be refused; the fields draw read-only.
	Moving bool
	Saved  bool
	// Unchanged: the save just made kept the rules as they were, so the
	// page says "Nothing changed." instead of "Saved.".
	Unchanged bool
	// Changes are the Looser/Stricter lines of the save just made that the
	// rules lines don't show (review.other_person, #481).
	Changes []mergerule.Change
	Dirty   bool // changed on the page, not saved yet
	Open    int  // rule shown opened (1-based), e.g. one just added
	// Version is the version of the rules the page was shown with
	// (rulesVersion), sent with the rule lines' Save and "Use the
	// defaults": a save from a page that is out of date saves nothing.
	// Kept as sent while the lines are changed on the page.
	Version string
	// AdvancedOpen: a save of the rule lines failed, so "Advanced" is
	// shown open.
	AdvancedOpen bool
	// Jump is the part a link asked to see (?open=, see rulesJumps): its
	// folds are drawn open, as the server can't see #anchors.
	Jump    string
	Swapped bool // an answer swapped into the page (htmx), not a full load
	Presets []presetChoice
	// Try is a decision for the pull request in ?pr=, or why there isn't one.
	TryPR  int
	Try    *mergeAnswer
	TryErr string
	// CheckOn: Mergepace posts its check here; CheckRefused: GitHub
	// refused it lately (the app lacks Checks permission).
	CheckOn, CheckRefused bool
	// Require: is the check required on the default branch? See
	// requireState.
	Require string
	// Reading: the page is built from nothing the code host must answer
	// yet (rulesPageQuick): only the saved rules show, never a live
	// state, and RefreshHref asks again by itself, in one request that
	// waits for the build ("" once it asked too often, #4200).
	Reading     bool
	RefreshHref string
	// Top is the top of the page: the one choice, the gates, what agents
	// should know and stuck work (rulesparts.go, rulesTopFor).
	Top *rulesTop
	// Level is a pick of that choice that saved nothing: its question, or
	// why (rulespick.go).
	Level *changeMergeView
	// PRsWaiting: the page is drawn from kept state alone (keptHost, #5658);
	// the open pull requests need the code host and come with the page's
	// own refresh (RefreshHref).
	PRsWaiting bool
	// PRsUpdated says how old the saved list is when the page is drawn from
	// it ("Updated 3 minutes ago · updating", rulessnap.go).
	PRsUpdated string
	// SavedLines and SavedKnown (while Reading, #3929): the saved merge
	// rules, read from the database alone: they need no code host answer.
	// SavedKnown is false when they can't be read (nothing is shown then,
	// never a looser rule). Limit is why the code host's part waits when
	// its limit is used up ("" otherwise).
	SavedLines []ruleSentence
	SavedKnown bool
	Limit      string
	Required   bool // just made required
	// Bypassed: admins may now merge by hand while Mergepace is down (the
	// "Let admins merge by hand" choice was just used).
	Bypassed bool
	// BypassLooser is that choice's "Looser:" line.
	BypassLooser string
	// PerHour and Stops are the brake's choices ("Slow merging down"):
	// merges per hour, and what a merge that breaks main stops.
	PerHour []int
	Stops   []choice
	// BrakeLooser are the "Looser:" lines of a save the brake made looser,
	// shown before anything is saved; BrakeConfirm sends them back with
	// "Use it", and BrakeAction is the save to do then ("save" or
	// "reset").
	BrakeLooser []string
	// Base is the server's merge rules: a Merge safety value that differs
	// from it is "Set here" (safetyRows).
	Base mergerule.Policy
	// Safety are the Merge safety rows (safetyRows).
	Safety map[string]safetyRow
	// Standalone is "Folders whose new files stand alone" (#498), Linked
	// "Folders that belong together" (#920).
	Standalone, Linked folderView
	// hold is how the levels above bind the rules (mergeHoldOf): the
	// markers of What's on now and Merge safety come from it.
	hold         mergeHold
	BrakeConfirm string
	BrakeAction  string
	// CanRequire: the "Require Mergepace's check" button can work here (an admin,
	// signed in with GitHub, and GitHub accepts Mergepace's check).
	CanRequire bool
	Kinds      []choice
	CIs        []choice
	Alerts     []choice
	By         []choice
	Max        int
	Problem    string // why the last change failed, shown on this form
	// PRs is "What this means for your open pull requests", decided under
	// Policy (saved or not); nil when Mergepace hands out no tasks here
	// (no API). SetForYou is "Set for you" (rulesset.go).
	PRs       *rulesPRList
	SetForYou []setRow
	// Set is what the "Set for you" controls show besides the rows: the
	// version they send, and what their last change did (rulesset.go).
	Set setState
	// Mode is "What Mergepace does" (mode.go); nil without a settings
	// store.
	Mode *modeView
	// Stop is the stop after a bad merge with "Resume merging" (rules.go),
	// nil when merging isn't stopped.
	Stop *stopView
	// Answers is "When can agents' pull requests merge?": the four answers
	// (rules.go), for the rules in force.
	Answers *answersView
	// Tasks is Rules › More › "Where tasks come from" (tasksources.go);
	// nil without a settings store.
	Tasks *taskSourcesView
	// NoTests is Rules › More › "Needs no tests" (rules.go, #3913).
	NoTests *noTestsView
	// Checklist is Rules › More › "Pull request checklist" (#6112).
	Checklist *checklistView
}

type presetChoice struct{ Name, Title string }

type choice struct{ Value, Title string }

var (
	kindChoices = []choice{{mergerule.AgentMerges, "Agent merges"}, {mergerule.ReviewerAgent, "Reviewer agent approves"},
		{mergerule.People, "People approve"}, {mergerule.Never, "Don't merge"}}
	ciChoices    = []choice{{mergerule.Any, "CI: any"}, {mergerule.Passing, "CI is green"}, {mergerule.NotPassing, "CI isn't green"}}
	alertChoices = []choice{{mergerule.Any, "Alerts: any"}, {mergerule.NoAlerts, "No security alerts"}, {mergerule.HasAlerts, "An alert is open, or alerts can't be read"}}
	byChoices    = []choice{{mergerule.Any, "Opened by anyone"}, {mergerule.ByAgent, "Opened by an agent"}, {mergerule.ByPerson, "Opened by a person"}}
)

// newMergeForm is the merge rules form for showing the page.
func (s *Server) newMergeForm(r *http.Request, repo string) *mergeForm {
	return s.mergeFormFor(r, repo, s.Settings != nil && s.canEdit(r.Context(), r, repo))
}

// mergeFormFor is the merge rules form, with canEdit already decided (fresh
// from GitHub when the form is being saved).
func (s *Server) mergeFormFor(r *http.Request, repo string, canEdit bool) *mergeForm {
	// The rules as saved: found entries are joined in only where the rules
	// are used, so a save never writes them into the lines.
	cfg, err := s.repoConfigSaved(r.Context(), repo)
	policy, merges := cfg.Merge, cfg.Merging.Enabled
	// What a lock holds the rules at (#5087): the rules above the
	// repository's own, as rulesBase gives them, or the server's.
	var locked *mergerule.Policy
	if s.Settings != nil {
		p := s.Settings.Base.Merge
		locked = &p
	}
	if !settingsStop(err) && s.levelsOn(r.Context()) {
		// Once levels are read: the repository's own rules at its level
		// over those it follows otherwise, exactly as a save compares
		// them (saveMergePolicy, saveAnswer).
		st, _, serr := s.editChecked(r.Context(), repo)
		base, berr := s.rulesBase(r.Context(), repo)
		switch {
		case settingsStop(serr):
			err = serr
		case berr != nil:
			err = berr
		default:
			policy = st.Apply(base).Merge
			locked = &base.Merge
		}
	}
	if settingsStop(err) {
		policy, merges = mergerule.Policy{}, false
	}
	moving, _ := s.levelsMoving(r.Context(), repo)
	f := &mergeForm{Repo: repo, Policy: policy, CanEdit: s.Settings != nil && canEdit, Moving: moving,
		Loading: !s.settingsReady(), CheckOn: s.checksOn(), CheckRefused: s.checksOn() && s.checkOff(repo), Kinds: kindChoices, CIs: ciChoices, Alerts: alertChoices, By: byChoices, Max: mergerule.MaxRules}
	if errors.Is(err, settings.ErrNoRepoID) {
		// Saved before IDs were kept: not in force, but they are what a
		// save replaces (and the save records the ID), so show them, not
		// the defaults, which may be looser.
		st, own, _ := s.editChecked(r.Context(), repo)
		f.Policy, f.Custom, f.Problem = st.Apply(s.Settings.Base).Merge, own && st.Merge != nil, s.settingsProblem(repo, err)
	} else if settingsStop(err) {
		// Neither the saved rules nor the defaults are in force until the
		// repository's ID is known: say so. A save is refused while the
		// ID can't be read (Settings.Update).
		f.Policy, f.Problem = s.Settings.Base.Merge, s.settingsProblem(repo, err)
	} else if s.Settings != nil && err == nil {
		// Only the repository's own saved rules are its own (a replaced
		// one has the defaults).
		if st, own, _ := s.editChecked(r.Context(), repo); own && st.Merge != nil {
			f.Custom = true
		}
	}
	if s.Settings != nil {
		b, berr := s.whyNotEdit(r.Context(), r, repo, canEdit, err)
		f.EditNote = s.editNote(repo, b, berr)
	}
	f.Recent = s.recentChangesFor(r.Context(), repo)
	f.ReviewerPicks = s.reviewerPicksFor(repo, f.Policy.Reviewers)
	f.CanRequire = s.Auth != nil && f.CanEdit && f.CheckOn && !f.CheckRefused
	f.Mode = rulesModeWords(s.modeViewFor(repo, f.CanEdit))
	f.Stop = s.stopViewFor(repo, f.Policy, f.CanEdit)
	f.hold = s.mergeHoldOf(r.Context(), repo)
	f.Standalone = standaloneList.viewOf(r, f.hold, f.hold.standalone(cfg.Merging.StandaloneFolders, serverStandalone(s)))
	f.Linked = linkedList.viewOf(r, f.hold, f.hold.linkedLines(cfg.Merging.LinkedFolders, serverLinked(s)))
	canPick := f.CanEdit && !f.Loading && !f.Moving && (err == nil || errors.Is(err, settings.ErrNoRepoID))
	if l := f.hold.lock; l != nil && l.Kind == levels.Server && s.Settings != nil {
		p := s.Settings.Base.Merge // the server's own rules (MergeFloor)
		locked = &p
	}
	if f.hold.lock != nil && locked != nil && !settingsStop(err) {
		// Locked above: the page shows the rules the lock holds, as text,
		// and nothing to change them with (projects design, "Locks": "the
		// value as text, with Locked by [level] and who can unlock"). The
		// trusted reviewers and the brake are settings of their own, so
		// they stay as they are in force.
		lp := *locked
		lp.Reviewers, lp.MaxPerHour, lp.StopAfterBreak, lp.FreshBase, lp.Found = f.Policy.Reviewers, f.Policy.MaxPerHour, f.Policy.StopAfterBreak, f.Policy.FreshBase, f.Policy.Found
		f.Policy, canPick = lp, false
	}
	f.Answers = s.answersViewFor(r.Context(), repo, f.Policy, f.Custom, canPick, merges)
	f.Answers.Marker = f.hold.marker(repo, f.Custom)
	if f.Answers.LockText = f.hold.lockText(repo); f.Answers.LockText != "" && f.Custom {
		f.Answers.KeptNote = "This repository's own rules are kept but don't apply while " + heldPlace(*f.hold.lock) + " locks them. They apply again if they're unlocked."
	}
	s.markReviewersShort(r.Context(), repo, f.Answers.Lines)
	// Why an admin can't pick now, so the card never says only admins can
	// when that isn't why.
	f.Answers.Loading = f.CanEdit && f.Loading
	f.Answers.Blocked = f.CanEdit && !f.Loading && settingsStop(err) && !errors.Is(err, settings.ErrNoRepoID)
	f.Version = f.Answers.Version
	tasksNote := f.EditNote
	if f.CanEdit && !f.Loading && f.Moving {
		tasksNote = "Your settings are being moved; you can change these again in a minute."
	}
	f.Tasks = s.taskSourcesViewFor(r.Context(), repo, cfg, err, f.CanEdit && !f.Loading && !f.Moving, tasksNote)
	f.NoTests = s.noTestsViewFor(r, repo, f)
	f.Checklist = s.checklistViewFor(r, repo, f)
	for _, n := range mergerule.PresetNames {
		f.Presets = append(f.Presets, presetChoice{n, answerTitles[n]})
	}
	if s.Settings != nil {
		f.Base = s.Settings.Base.Merge
	}
	f.brakeChoices()
	return f
}

// brakeChoices fills the brake's pick lists for f.Policy as it is now.
// Every page drawn from a mergeForm needs them: an empty <select> isn't
// sent, and the save would then read the brake as not chosen.
func (f *mergeForm) brakeChoices() {
	f.PerHour, f.Stops = perHourChoices(f.Policy.MergesPerHour()), stopChoices
	f.Safety = f.safetyRows()
}

// safetyRow is one Merge safety row's head: its name, its value in plain
// words, and where the value comes from (#4181).
type safetyRow struct {
	ID, Title, Value string
	// Pill is where the value comes from ("Set here", "From server").
	Pill *uiPill
}

// safetyRows are the Merge safety rows by key ("approvers", "agent-checks",
// "merge-brake-choices"; the keys are the ids of their controls), each with
// where its value comes from: once levels are read, from them (#5087: the
// rules' marker for the values that are part of the rules, the reviewers'
// and the brake's settings for theirs); before, "Set here" for a value the
// repository saved that differs from the server's, else "From server".
func (f *mergeForm) safetyRows() map[string]safetyRow {
	source := func(here bool) *uiPill {
		if f.Custom && here {
			return &uiPill{Text: levelChangedHere}
		}
		return nil
	}
	rules := func(here bool) *uiPill {
		if f.hold.levels {
			if m := f.hold.marker(f.Repo, f.Custom); m != nil {
				return m.UIPill()
			}
			return nil
		}
		return source(here)
	}
	held := func(here bool, keys ...levels.Setting) *uiPill {
		if m, ok := f.hold.safetyMarker(f.Repo, keys...); ok {
			return m.UIPill()
		}
		if f.hold.levels {
			return nil // the levels can't be read: no marker
		}
		return source(here)
	}
	onOff := func(on bool) string {
		if on {
			return "On"
		}
		return "Off"
	}
	reviewers := "None"
	if len(f.Policy.Reviewers) > 0 {
		reviewers = strings.Join(f.Policy.Reviewers, ", ")
	}
	stop := f.Policy.StopAfter()
	for _, c := range f.Stops {
		if c.Value == f.Policy.StopAfter() {
			stop = c.Title
		}
	}
	fresh := strings.ToLower(onOff(f.Policy.FreshBaseOn()))
	if n := len(standaloneList.typed(f.Standalone.Shown)); n > 0 && f.Policy.FreshBaseOn() {
		fresh += ", except for new files in " + plural2(n, "folder", "folders")
	}
	if n := len(linkedList.typed(f.Linked.Shown)); n > 0 && f.Policy.FreshBaseOn() {
		fresh += ", " + plural2(n, "group", "groups") + " of folders that count as one"
	}
	return map[string]safetyRow{
		"other-person": {ID: "row-other-person", Title: "Only another person's approval counts", Value: onOff(f.Policy.Review.OtherPerson), Pill: rules(f.Policy.Review.OtherPerson != f.Base.Review.OtherPerson)},
		"approvers":    {ID: "row-approvers", Title: "Trusted reviewer accounts", Value: reviewers, Pill: held(!slices.Equal(f.Policy.Reviewers, f.Base.Reviewers), levels.Reviewers)},
		"brake": {ID: "row-merge-brake", Title: "Slow merging down", Value: fmt.Sprintf("%d an hour · when a merge breaks main: %s · wait for a fresh base: %s", f.Policy.MergesPerHour(), stop, fresh),
			Pill: held(f.Policy.MergesPerHour() != f.Base.MergesPerHour() || f.Policy.StopAfter() != f.Base.StopAfter() || f.Policy.FreshBaseOn() != f.Base.FreshBaseOn() || f.Policy.AutoRevertOn() != f.Base.AutoRevertOn(),
				levels.MaxPerHour, levels.StopAfterBreak, levels.FreshBase, levels.AutoRevert)},
		"carry": {ID: "row-approval-carry", Title: "An approval counts after main is merged in", Value: onOff(f.Policy.CarryOn()),
			Pill: held(f.Policy.CarryOn() != f.Base.CarryOn(), levels.ApprovalCarriesOver)},
		"agent-checks": {ID: "row-agent-checks", Title: "Agent checks before merging", Value: onOff(f.Policy.AgentChecks), Pill: rules(f.Policy.AgentChecks != f.Base.AgentChecks)},
	}
}

// mergeSafetySettings are the Merge safety settings that are settings of
// their own at every level, not part of the rules: the trusted reviewer
// accounts, the brake, approval carry-over and auto-revert.
var mergeSafetySettings = []levels.Setting{levels.Reviewers, levels.MaxPerHour, levels.StopAfterBreak, levels.FreshBase, levels.ApprovalCarriesOver, levels.AutoRevert}

// mergeHold is how the levels above a repository bind its merge rules
// (#5087; projects design, "Locks" and "Only stricter"), read as a save
// reads them (loadRepoLevel): where the rules in force come from, the lock
// that holds them, if any, and whether a level above lets the repository
// only make them stricter. levels is false when this copy doesn't decide
// on settings at levels: the markers then come from the repository's own
// saved rules, as before. unread: the levels couldn't be read or used, so
// no marker is shown and a save is refused (fail closed).
type mergeHold struct {
	levels, unread bool
	// from is the level whose rules are in force (a zero Ref: the
	// server's); lock the level that locks them, the server included
	// (lock.merge: locked).
	from levels.Ref
	lock *levels.Ref
	// stricter: a level above locks the rules "only stricter".
	stricter bool
	// chain is what was read, for the save check (levelAllowed).
	chain store.StoredChain
	ref   levels.Ref
	// safety are the Merge safety settings that aren't part of the rules
	// (reviewers, the brake), resolved.
	safety map[levels.Setting]levels.Resolved
}

// serverMergeLock is the server's lock.merge when it is locked (the server's
// rules decide every repository's, MergeFloor), else nil.
func (s *Server) serverMergeLock() *levels.Ref {
	if s.Config.Lock.Mode("merge") == config.LockLocked {
		return &levels.Ref{Kind: levels.Server}
	}
	return nil
}

// mergeHoldOf reads how the levels above repo bind its merge rules.
func (s *Server) mergeHoldOf(ctx context.Context, repo string) mergeHold {
	h := mergeHold{lock: s.serverMergeLock()}
	db := s.levelsStore()
	if db == nil || !s.levelsOn(ctx) {
		return h
	}
	h.levels = true
	ctx, cancel := context.WithTimeout(ctx, pageWait(heldSaveWait))
	defer cancel()
	c := &levelCall{db: db}
	if err := s.loadRepoLevel(ctx, c, repo); err != nil {
		s.Log.Warn("levels: couldn't read the settings above the repository, so its merge rules can't be changed", "repo", repo, "err", err)
		h.unread = true
		return h
	}
	server, _ := s.serverLevel()
	eff, err := levels.Resolve(c.chain.Chain(), server)
	if err != nil {
		s.Log.Warn("levels: can't use the settings above the repository, so its merge rules can't be changed", "repo", repo, "err", err)
		h.unread = true
		return h
	}
	h.chain, h.ref = c.chain, c.ref
	res := eff.Get(levels.Merge)
	if res.Set {
		h.from = res.From
	}
	if l := res.LockedBy; l != nil && l.Kind != levels.Repo && h.lock == nil {
		lock := *l
		h.lock = &lock
	}
	if l := c.chain.Org; l != nil && l.Level.Settings[levels.Merge].Lock == levels.Stricter {
		h.stricter = true
	}
	h.safety = map[levels.Setting]levels.Resolved{}
	for _, k := range mergeSafetySettings {
		h.safety[k] = eff.Get(k)
	}
	return h
}

// standalone is the list of folders whose new files stand alone in force for
// a repository whose own is own, the server's being server (#498): it lets
// two pull requests merge on the same tests, so what binds the merge rules
// above binds it. Locked, it is the server's; "only stricter", own's folders
// the server lists too; while the levels can't be read, none (fail closed).
func (h mergeHold) standalone(own, server []string) []string {
	switch {
	case h.unread:
		return nil
	case h.lock != nil:
		return mergerule.StandaloneFoldersIn(server)
	case h.stricter:
		return mergerule.NarrowStandaloneFolders(server, own)
	}
	return mergerule.StandaloneFoldersIn(own)
}

// linked is the list of folders that belong together in force for a
// repository whose own is own, the server's being server (#920), with the
// same locks as standalone: locked, the server's; "only stricter", own's
// with the server's added (more groups is stricter); while the levels can't
// be read, every folder belongs together (fail closed). A list that can't
// be read links every folder too (mergerule.LinkedOf).
func (h mergeHold) linked(own, server []string) mergerule.Linked {
	if h.unread {
		return mergerule.LinkedEvery()
	}
	return mergerule.LinkedOf(h.linkedLines(own, server))
}

// linkedLines are the lines of linked, as the page shows them.
func (h mergeHold) linkedLines(own, server []string) []string {
	switch {
	case h.lock != nil:
		return slices.Clone(server)
	case h.stricter:
		return mergerule.WidenLinkedFolders(server, own)
	}
	return slices.Clone(own)
}

// serverStandalone is the server's own list.
func serverStandalone(s *Server) []string {
	if s.Settings != nil {
		return s.Settings.Base.Merging.StandaloneFolders
	}
	return s.Config.Merging.StandaloneFolders
}

// serverLinked is the server's own list of folders that belong together.
func serverLinked(s *Server) []string {
	if s.Settings != nil {
		return s.Settings.Base.Merging.LinkedFolders
	}
	return s.Config.Merging.LinkedFolders
}

// folderList is one of the lists of folders beside the fresh-base rule:
// "Folders whose new files stand alone" (#498) and "Folders that belong
// together" (#920). Both are saved, shown and refused the same way; this
// says what differs.
type folderList struct {
	// name is the list's name on the page; box and shown its form fields
	// (the box, and the list the page showed).
	name, box, shown string
	clean            func([]string) []string
	problem          func([]string) error
	changes          func(saved, now []string) []mergerule.Change
}

var (
	standaloneList = folderList{"Folders whose new files stand alone", "standalone_folders", "standalone_shown",
		mergerule.CleanStandaloneFolders, mergerule.StandaloneFoldersError, mergerule.StandaloneChanges}
	linkedList = folderList{"Folders that belong together", "linked_folders", "linked_shown",
		mergerule.CleanLinkedFolders, mergerule.LinkedFoldersError, mergerule.LinkedChanges}
)

// linked says whether l is the list of folders that belong together.
func (l folderList) linked() bool { return l.box == linkedList.box }

// inForce is the list in c.
func (l folderList) inForce(c config.Config) []string {
	if l.linked() {
		return c.Merging.LinkedFolders
	}
	return c.Merging.StandaloneFolders
}

// own is the repository's own list in st (nil: the server's).
func (l folderList) own(st *settings.Settings) **[]string {
	if l.linked() {
		return &st.LinkedFolders
	}
	return &st.StandaloneFolders
}

// folderView is a list on the page, an entry a line: Text in the box,
// Shown the one in force, which the form sends back so a save knows whether
// the person changed it. Held: a level above binds it, or it can't be read.
type folderView struct {
	Text, Shown string
	Held        bool
}

// viewOf shows inForce, or what a post typed over it, so a refused save
// doesn't lose it.
func (l folderList) viewOf(r *http.Request, h mergeHold, inForce []string) folderView {
	v := folderView{Shown: strings.Join(inForce, "\n"), Held: h.unread || h.lock != nil || h.stricter}
	v.Text = v.Shown
	if p := l.sent(r); !v.Held && p.changed() && slices.Equal(p.shown, inForce) {
		v.Text = r.PostFormValue(l.box)
	}
	return v
}

// typed reads the list as typed in the box.
func (l folderList) typed(s string) []string { return l.clean(words(s, true)) }

// folderPick is a list a post of the rules form sent, and the one its page
// showed.
type folderPick struct {
	l           folderList
	sent        bool
	list, shown []string
}

func (l folderList) sent(r *http.Request) folderPick {
	return folderPick{l: l, sent: r.PostForm.Has(l.box), list: l.typed(r.PostFormValue(l.box)), shown: l.typed(r.PostFormValue(l.shown))}
}

// changed says whether the person changed the list: a page without it, or
// one that sends it as shown, leaves what is saved.
func (p folderPick) changed() bool { return p.sent && !slices.Equal(p.list, p.shown) }

// apply puts a changed list on st, a repository's settings over base, and
// says what changes. It refuses a list held from above (h), one changed since
// the page was opened, and one that can't be used.
func (p folderPick) apply(st *settings.Settings, base config.Config, h mergeHold) ([]mergerule.Change, error) {
	name := p.l.name + ": "
	was := p.l.inForce(st.Apply(base))
	switch {
	case !p.changed():
		return nil, nil
	case h.unread || h.lock != nil || h.stricter:
		return nil, &heldSaveError{http.StatusConflict, name + "the merge rules are locked above this repository, or can't be read just now, so this list can't be changed here. Ask whoever set the lock.", true}
	case !slices.Equal(p.shown, was):
		return nil, &heldSaveError{http.StatusConflict, name + "the list changed since you opened the page. Here it is as it is now; change it again if you still want to.", false}
	}
	if err := p.l.problem(p.list); err != nil {
		return nil, &heldSaveError{http.StatusUnprocessableEntity, name + err.Error() + ".", false}
	}
	list := slices.Clone(p.list)
	*p.l.own(st) = &list
	return p.l.changes(was, list), nil
}

// folderPicks are both lists a post of the rules form sent.
type folderPicks []folderPick

// foldersSent reads both lists from a post of the rules form.
func foldersSent(r *http.Request) folderPicks {
	return folderPicks{standaloneList.sent(r), linkedList.sent(r)}
}

// apply is folderPick.apply for each list, with what changes in all.
func (ps folderPicks) apply(st *settings.Settings, base config.Config, h mergeHold) ([]mergerule.Change, error) {
	var out []mergerule.Change
	for _, p := range ps {
		ch, err := p.apply(st, base, h)
		if err != nil {
			return nil, err
		}
		out = append(out, ch...)
	}
	return out, nil
}

// saved is apply for a save of the rules; with reset ("Use the server's
// rules") the repository's own lists go too.
func (ps folderPicks) saved(st *settings.Settings, base config.Config, h mergeHold, reset bool) ([]mergerule.Change, error) {
	if !reset {
		return ps.apply(st, base, h)
	}
	var out []mergerule.Change
	for _, p := range ps {
		was := p.l.inForce(st.Apply(base))
		*p.l.own(st) = nil
		out = append(out, p.l.changes(was, p.l.inForce(st.Apply(base)))...)
	}
	return out, nil
}

// folderChanges says what changes in both lists from before to after.
func folderChanges(before, after config.Config) []mergerule.Change {
	var out []mergerule.Change
	for _, l := range []folderList{standaloneList, linkedList} {
		out = append(out, l.changes(l.inForce(before), l.inForce(after))...)
	}
	return out
}

// looserTexts are the "Looser:" lines among changes.
func looserTexts(changes []mergerule.Change) (out []string) {
	for _, c := range changes {
		if c.Kind == mergerule.ChangeLooser {
			out = append(out, c.Text)
		}
	}
	return out
}

// marker is where the rules in force come from, for each line of What's on
// now: "Set here", "From server", "From project X", "From organization X"
// (with "· only stricter" when a level above lets the repository only make
// them stricter) or "Locked by …", linking to that level's Rules tab. own:
// the repository saved rules of its own (used while levels aren't read).
// Nil when the levels can't be read: no marker is better than a wrong one.
func (h mergeHold) marker(repo string, own bool) *levelMarker {
	if h.unread {
		return nil
	}
	from := h.from
	if !h.levels {
		from = levels.Ref{}
		if own {
			from = levels.Ref{Kind: levels.Repo}
		}
	}
	m := repoMarkerAt(h.chain.Slug, repo, orgTabRules, from, h.lock)
	if !m.Locked && h.stricter {
		if m.From = "May only be made stricter"; from.Kind == levels.Repo {
			m.From = levelChangedHere + " · only stricter"
		}
	}
	return &m
}

// lockText is the sentence that takes Change who may merge's and Advanced
// rules' place while the rules are locked ("Locked by organization acme. An
// admin of acme can unlock it."), "" when they aren't.
func (h mergeHold) lockText(repo string) string {
	if h.lock == nil {
		return ""
	}
	m := repoMarkerAt(h.chain.Slug, repo, orgTabRules, levels.Ref{}, h.lock)
	return m.From + ". " + m.Note
}

// safetyMarker is where a Merge safety value held by settings apart from
// the rules (keys) comes from: the first lock among them, else the nearest
// level that sets one. ok is false while levels aren't read.
func (h mergeHold) safetyMarker(repo string, keys ...levels.Setting) (m levelMarker, ok bool) {
	if !h.levels || h.unread {
		return levelMarker{}, false
	}
	from := levels.Ref{}
	for _, k := range keys {
		r := h.safety[k]
		if l := r.LockedBy; l != nil && l.Kind != levels.Repo {
			return repoMarkerAt(h.chain.Slug, repo, orgTabRules, levels.Ref{}, l), true
		}
		if r.Set && levelRank(r.From.Kind) > levelRank(from.Kind) {
			from = r.From
		}
	}
	return repoMarkerAt(h.chain.Slug, repo, orgTabRules, from, nil), true
}

// check is the save check of the repository's own rules save against the
// levels above (levelAllowed, as the organization and project pages check
// theirs): a lock or a looser answer under "only stricter" refuses, and
// hand-written rules that may be looser save with the notes saying where
// the floor decides. A save while the levels can't be read is refused.
func (h mergeHold) check(s *Server, save mergerule.Policy) (levelCheck, *levelProblem) {
	d, _ := levels.Lookup(levels.Merge)
	switch {
	case h.lock != nil:
		return levelCheck{}, &levelProblem{code: http.StatusConflict, detail: "Nothing was saved: " + heldLockedText(d, *h.lock)}
	case h.unread:
		return levelCheck{}, &levelProblem{code: http.StatusServiceUnavailable, detail: "Couldn't read the settings above this repository. Nothing changed. Try again in 1 minute."}
	case !h.levels:
		return levelCheck{}, nil
	}
	server, _ := s.serverLevel()
	return levelAllowed(h.chain, server, h.ref, d, save)
}

// rulesPage is the repository's Rules tab: the merge rules, then how work
// is handed out (the repository's settings). Each form keeps its own Save
// and its own address, and comes back here after saving.
func (s *Server) rulesPage(w http.ResponseWriter, r *http.Request) {
	s.rulesPageWith(w, r, "")
}

// rulesPageWith is rulesPage; refresh, when set, is the address the page
// asks again by itself (a page drawn from kept state: keptHost).
func (s *Server) rulesPageWith(w http.ResponseWriter, r *http.Request, refresh string) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	s.rememberRepo(w, r, repo)
	q := r.URL.Query()
	f := s.newMergeForm(r, repo)
	f.Saved = q.Get("saved") == savedRules
	f.Unchanged = f.Saved && q.Get("unchanged") == "1"
	if q.Get("saved") == savedAnswer {
		f.Answers.Saved, f.Answers.Unchanged = true, q.Get("unchanged") == "1"
	}
	if q.Get("saved") == savedSet {
		f.Set.Saved, f.Set.Unchanged = true, q.Get("unchanged") == "1"
	}
	if f.Saved {
		switch q.Get("review") {
		case "looser":
			f.Changes = mergerule.ReviewChanges(mergerule.Policy{Review: mergerule.Review{OtherPerson: true}}, mergerule.Policy{})
		case "stricter":
			f.Changes = mergerule.ReviewChanges(mergerule.Policy{}, mergerule.Policy{Review: mergerule.Review{OtherPerson: true}})
		}
	}
	f.Required = q.Get("required") == "1"
	f.Bypassed = f.Required && q.Get("bypass") == "1"
	f.BypassLooser = setupcheck.AdminBypassLooser()
	f.Stop = resumedView(r, repo, f.Stop)
	if f.Mode != nil {
		f.Mode.Saved = q.Get("mode") == "saved"
	}
	if f.CheckOn {
		f.Require = s.requireState(r.Context(), repo)
	}
	var sf *settingsForm
	if s.Settings != nil {
		sf = s.formFor(r, repo)
		sf.Saved, sf.Cleared = q.Get("saved") == savedSettings, q.Get("cleared") == "1"
	}
	if n, err := strconv.Atoi(q.Get("pr")); err == nil && n > 0 {
		f.TryPR = n
		if ans, err := s.decideMerge(r.Context(), repo, n); err != nil {
			f.TryErr = mergeFail(err)
		} else {
			// The same holds as can_merge (apiCanMerge): a pause, the
			// brake (main red, the stop after a bad merge, the cap) and
			// changes asked. The page never says "can be merged now"
			// while Mergepace wouldn't merge it.
			rulesAllow := ans.Allowed
			paused := s.pauseMerge(&ans)
			s.holdChangesPaused(&ans, paused)
			if rulesAllow && !paused {
				s.modeRulesWords(&ans)
			}
			f.Try = &ans
		}
	}
	f.RefreshHref = refresh
	s.renderRules(w, r, repo, f, sf)
}

// modeRulesWords keeps the rules' own "allowed" visible on the Rules
// page's check while the mode holds the answer (Watch only, Hand out
// work): the answer stays "can't be merged yet" (modeMerge, fail closed),
// and says first that the rules would allow it.
func (s *Server) modeRulesWords(ans *mergeAnswer) {
	m, known := s.modeOf(ans.Repo)
	switch {
	case !known || m == settings.ModeFull:
		return
	case m == settings.ModeWatch:
		ans.Why = "Mergepace is watching: the rules would allow this. " + ans.Why
	default:
		ans.Why = "The rules would allow this. " + ans.Why
	}
}

// renderMerge shows the Rules page with problem on the merge rules form.
func (s *Server) renderMerge(w http.ResponseWriter, r *http.Request, repo string, f *mergeForm, problem string) {
	if problem != "" { // else the form's own (mergeFormFor's: the ID can't be read)
		f.Problem = problem
	}
	f.brakeChoices() // f.Policy may be what was sent (Add, a preset, a refused save)
	f.ReviewerPicks = s.reviewerPicksFor(repo, f.Policy.Reviewers)
	s.renderRules(w, r, repo, f, nil)
}

// resumeFormFor is the little of the rules form that "Resume merging" on
// Today needs (#4703): who may, whether saved settings are ready and the
// rules as saved. It reads nothing from the code host that isn't kept, so
// the answer comes at once; the rest of the form is for the Rules page.
func (s *Server) resumeFormFor(r *http.Request, repo string, canEdit bool) *mergeForm {
	f := &mergeForm{Repo: repo, CanEdit: s.Settings != nil && canEdit, Loading: !s.settingsReady()}
	cfg, err := s.repoConfigSaved(keptIDsOnly(r.Context()), repo)
	if settingsStop(err) {
		cfg = s.Settings.Base
	}
	f.Policy = cfg.Merge
	return f
}

// saveMerge handles the rules form: every button posts the whole form, so
// changes made on the page are kept until Save.
func (s *Server) saveMerge(w http.ResponseWriter, r *http.Request) {
	w = s.hxRulesBody(w, r)
	if s.Settings == nil {
		http.NotFound(w, r)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	action := r.PostFormValue("action")
	if isSourcesAction(action) {
		// Rules › More › Where tasks come from (tasksources.go): it
		// checks who may change it itself.
		s.saveTaskSources(w, r, repo, action)
		return
	}
	ok, problem := s.mayEdit(r.Context(), r, repo)
	fromToday := action == "resume_merging" && r.PostFormValue("from") == "today"
	var f *mergeForm
	if fromToday && r.Header.Get("HX-Request") == "true" {
		f = s.resumeFormFor(r, repo, ok)
	} else {
		f = s.mergeFormFor(r, repo, ok)
	}
	fail := func(code int, problem string) {
		if fromToday && r.Header.Get("HX-Request") == "true" {
			// "Resume merging" on Today (#3927): the problem takes the
			// button's place there.
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<p class="error" role="alert">%s</p>`, html.EscapeString(problem))
			return
		}
		if strings.HasPrefix(action, "answer:") {
			// A pick of one of the answers: with script, shown inside
			// the answers card (rules.go).
			s.answerProblem(w, r, repo, f, code, problem)
			return
		}
		if r.Header.Get("HX-Request") != "true" {
			// htmx swaps in only a 2xx answer: the Advanced preview
			// (action=preview) shows the problem above the open pull
			// requests (#merge-problem) only when the answer is 200.
			w.WriteHeader(code)
		}
		s.renderMerge(w, r, repo, f, problem)
	}
	if problem != "" {
		fail(http.StatusServiceUnavailable, problem)
		return
	}
	if !f.CanEdit {
		fail(http.StatusForbidden, "Only the repository's admins can change its merge rules.")
		return
	}
	if f.Loading {
		fail(http.StatusServiceUnavailable, "Couldn't read the saved settings. Nothing changed. Try again in 1 minute.")
		return
	}
	confirmed := false
	if action == "confirm_looser" {
		// "Use it" under the brake's "Looser:" lines: the save it
		// confirms, checked again against those lines (saveMergePolicy).
		action, confirmed = r.PostFormValue("looser_action"), true
		if action != "save" && action != "reset" {
			fail(http.StatusUnprocessableEntity, "Couldn't save the merge rules. Nothing changed. Reload the page and try again.")
			return
		}
	}
	if action == "resume_merging" {
		// "Resume merging" after a bad merge stopped it (#1014): admins,
		// as for changing the rules.
		ended, err := s.resumeMerging(repo, s.user(r), f.Policy)
		if err != nil && fromToday {
			fail(http.StatusServiceUnavailable, "Couldn't resume merging just now: "+err.Error())
			return
		}
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			s.renderMerge(w, r, repo, f, "Couldn't resume merging just now: "+err.Error())
			return
		}
		to := repoPath(repo) + "/rules"
		if fromToday {
			// Pressed on Today's stop line (#3927): back to Today.
			to = repoPath(repo)
		}
		if !ended.IsZero() {
			// The stop's end, so the page says "Merging resumed." only
			// for that stop (resumedView).
			to += "?resumed=" + resumedKey(ended)
		}
		if fromToday && r.Header.Get("HX-Request") == "true" {
			w.Header().Set("HX-Redirect", to)
			return
		}
		http.Redirect(w, r, to, http.StatusSeeOther)
		return
	}
	if action == noTestsAdd || action == noTestsRemove {
		// Rules › More › "Needs no tests" (rules.go): "Looser:" first
		// when adding, saved at once when removing.
		s.saveNoTests(w, r, repo, f, action)
		return
	}
	if action == checklistSave || action == checklistReset {
		// Rules › More › "Pull request checklist" (prchecklist_view.go).
		s.saveChecklist(w, r, repo, f, action)
		return
	}
	if action == riskyTwoAction {
		// "Use 2 reviewer agents for risky files" on What's on now
		// (rules.go): only ever stricter, so saved at once.
		s.saveRiskyTwo(w, r, repo, f)
		return
	}
	if name, ok := strings.CutPrefix(action, "answer:"); ok {
		// One of the four answers (rules.go): saved at once, or "Looser:"
		// first.
		s.saveAnswer(w, r, repo, f, name)
		return
	}
	if v := r.PostFormValue("v"); v != "" {
		// The rule lines are changed on the page (Add, Move, a preset)
		// against the rules it was first shown with: keep that version,
		// so Save still checks against it.
		f.Version = v
	}
	// The brake (merge.max_per_hour, merge.stop_after_break) is read from
	// the form when the page has it (brake=1); a looser value saves only
	// with its "Looser:" lines confirmed (saveMergePolicy).
	p, problem := parsePolicy(r)
	verb, arg, _ := strings.Cut(action, ":")
	i, _ := strconv.Atoi(arg)
	if !linesSent(r) {
		// The Rules page sends no rule lines (Customize is the one
		// editor for them): the lines are the ones shown, as saved, never
		// "no lines". Save takes them again from what is saved, under the
		// lock (saveMergePolicy).
		switch verb {
		case "preset", "add", "delete", "up", "down":
			fail(http.StatusUnprocessableEntity, "Nothing was saved: rule lines are changed in Customize. Open Customize from What's on now.")
			return
		}
		p = keepLines(p, f.Policy)
	}
	// "Needs no tests" isn't on this form (Rules › More saves it, #3913):
	// the list shown, and on Save the one saved (saveMergePolicy).
	p.NeedsNoTests = slices.Clone(f.Policy.NeedsNoTests)
	// Nor merge.queue (#4719): the one shown; on Save the one saved
	// (saveMergePolicy).
	p.Queue = f.Policy.Queue
	switch verb {
	case "preset":
		if pre, ok := mergerule.Preset(arg); ok {
			// Not part of a preset: review.other_person stays as ticked,
			// and the accounts typed as trusted reviewer agents stay.
			pre.Review, pre.Reviewers = p.Review, p.Reviewers
			// Nor the brake: its picks stay as chosen on the page.
			pre = pre.WithBrake(&p).WithSwitches(&p)
			// Nor agent checks (#154): kept as ticked; nor "Needs
			// no tests" (#3913).
			pre.AgentChecks = p.AgentChecks
			pre.NeedsNoTests = p.NeedsNoTests
			// Nor merge.queue (#4719).
			pre.Queue = p.Queue
			p, problem = pre, ""
		}
	case "add":
		if len(p.Rules) < mergerule.MaxRules {
			p.Rules = append(p.Rules, mergerule.Rule{Then: mergerule.Outcome{Kind: mergerule.People, People: 1}})
			f.Open = len(p.Rules)
		}
		p.Preset = ""
	case "delete":
		if i >= 1 && i <= len(p.Rules) {
			p.Rules = append(p.Rules[:i-1], p.Rules[i:]...)
		}
		p.Preset = ""
	case "up", "down":
		j := i - 1
		k := j - 1
		if verb == "down" {
			k = j + 1
		}
		if j >= 0 && j < len(p.Rules) && k >= 0 && k < len(p.Rules) {
			p.Rules[j], p.Rules[k] = p.Rules[k], p.Rules[j]
		}
		p.Preset = ""
	case "reset":
		s.saveMergePolicy(w, r, repo, f, nil, confirmed)
		return
	case "save":
		if problem == "" {
			if err := p.Validate(); err != nil {
				problem = err.Error()
			}
		}
		if problem == "" {
			s.saveMergePolicy(w, r, repo, f, &p, confirmed)
			return
		}
	}
	if problem == "" {
		// A preview (or Add, Remove, Move) decides the open pull requests
		// under these rules: rules Save would refuse decide none.
		if err := p.Validate(); err != nil {
			problem = err.Error()
		}
	}
	f.Policy, f.Dirty = p, true
	if problem != "" && r.Header.Get("HX-Request") != "true" {
		// htmx swaps in only a 2xx answer: the redraw the form posts on
		// each change (action=preview) must still replace the list, so it
		// never keeps showing rules that are no longer the ones shown.
		w.WriteHeader(http.StatusUnprocessableEntity)
	}
	s.renderMerge(w, r, repo, f, problem)
}

// saveMergePolicy saves merge as repo's merge rules (nil: the server's)
// and shows the rules page with what changed (review.other_person turned
// on or off) under "Saved.", or "Nothing changed." when the saved rules
// are the ones saved before. The rules are changed in one step
// (settings.Store.Update), so a change to the repository's other settings
// saved meanwhile isn't lost.
//
// Whatever gets looser (the lines, as mergerule.ChangesLines lists them;
// review.*; the brake) is saved only once its "Looser:" lines come back
// confirmed, below.
//
// The brake (merge.max_per_hour, merge.stop_after_break, #1014, and
// merge.fresh_base, #3764) is saved from the form's "Slow merging down"
// choices when the page sent them
// (brake=1): a choice equal to the value in force keeps what is saved
// (unset stays unset, so the server's is inherited, see
// settings.Settings.Apply). A page without them (from before) keeps the
// saved values. Whenever the brake would get looser (a higher cap, a
// weaker stop, no wait for a fresh base, or "Use the server's rules" dropping the repository's own),
// nothing is saved until its "Looser:" lines come back confirmed
// (confirmed, with the same lines): the page lists them first, with
// "Use it". Nothing loosens without them (fail closed).
//
// The page sends the version of the rules it was shown with (v): when the
// rules changed since (an answer picked on this page with script, or
// another tab or person), nothing is saved and the page shows the rules as
// they are now, as for a pick of one of the answers. A post without v (a
// page from before versions) is checked as before.
// looserChanges lists what changes from the rules in force (cur) to next:
// the lines (as mergerule.ChangesLines lists them, with dragged), review.*
// and the brake, and the "Looser:" lines among them. next is checked again
// first: ChangesLines lists nothing for rules that don't pass Validate, and
// that must never read as "nothing gets looser" (fail closed).
func looserChanges(cur, next mergerule.Policy, dragged ...int) (changes []mergerule.Change, looser []string, err error) {
	if err := next.Validate(); err != nil {
		return nil, nil, err
	}
	changes = mergerule.ChangesLines(cur, next, dragged...)
	changes = append(changes, mergerule.ReviewChanges(cur, next)...)
	changes = append(changes, mergerule.BrakeChanges(cur, next)...)
	changes = append(changes, mergerule.SwitchChanges(cur, next)...)
	return changes, looserTexts(changes), nil
}

func (s *Server) saveMergePolicy(w http.ResponseWriter, r *http.Request, repo string, f *mergeForm, merge *mergerule.Policy, confirmed bool) {
	by, at := s.user(r), s.Now().UTC()
	sent := r.PostFormValue("v")
	brakeSent := r.PostFormValue("brake") == "1"
	lines, pick := linesSent(r), foldersSent(r)
	// Browsers send line breaks in form values as CRLF: the lines are
	// compared as they were shown.
	confirm := postedConfirm(r)
	var (
		looser  []string
		stale   bool
		invalid error
	)
	// The rules a repository without its own follows: the server's, or
	// once levels are read, those in force from the levels above.
	base, err := s.rulesBase(r.Context(), repo)
	if err != nil {
		f.AdvancedOpen = true
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusServiceUnavailable)
		s.renderMerge(w, r, repo, f, "Nothing was saved: "+err.Error())
		return
	}
	heldBefore := s.heldVersionsOf(r.Context(), repo)
	before, after, err := s.updateHeld(r.Context(), s.heldByOf(r), repo, func(st *settings.Settings) {
		looser, stale, invalid = nil, false, nil
		if sent != "" && sent != rulesVersion(st.Apply(base).Merge, st.Merge != nil) {
			stale = true
			return
		}
		next := merge
		if next != nil {
			c := *next
			if !lines {
				// No rule lines sent: the saved ones, exactly, as they
				// are now (fail closed: never read as "no lines").
				c = keepSavedLines(c, *st, base)
			}
			// "Needs no tests" is never on this form (#3913): the list
			// as it is now, re-read under the lock, so a save here
			// never drops it, nor one added meanwhile.
			if st.Merge != nil {
				c.NeedsNoTests = slices.Clone(st.Merge.NeedsNoTests)
			} else {
				c.NeedsNoTests = slices.Clone(st.Apply(base).Merge.NeedsNoTests)
			}
			// Nor merge.queue (#4719): as saved, re-read under the lock
			// (unset stays unset, inherited).
			c.Queue = savedQueue(st.Merge)
			if brakeSent {
				// The choice in force kept as it is: what is saved stays
				// (an unset value stays inherited).
				inForce := st.Apply(base).Merge
				c = c.KeepBrakeInForce(st.Merge, inForce).KeepSwitchesInForce(st.Merge, inForce)
			} else {
				c = c.WithBrake(st.Merge).WithSwitches(st.Merge)
			}
			next = &c
		}
		trial := *st
		trial.Merge = next
		// What gets looser, against the rules in force now (re-read under
		// the lock): the lines (ChangesLines, as Customize lists them),
		// review.* and the brake.
		cur, nxt := st.Apply(base).Merge, trial.Apply(base).Merge
		var folders []mergerule.Change
		if _, looser, invalid = looserChanges(cur, nxt); invalid == nil {
			folders, invalid = pick.saved(&trial, base, f.hold, next == nil)
		}
		if invalid != nil {
			return // nothing saved
		}
		if looser = append(looser, looserTexts(folders)...); len(folders) > 0 && sameRules(cur, nxt) {
			next = st.Merge // only the folders changed: inherited rules stay so
		}
		if len(looser) > 0 && !(confirmed && confirm == looserKey(looser)) {
			return // never looser without "Looser:" first
		}
		looser = nil
		st.Merge, st.StandaloneFolders, st.LinkedFolders, st.UpdatedBy, st.UpdatedAt = next, trial.StandaloneFolders, trial.LinkedFolders, by, at
	})
	if err == nil && invalid != nil {
		err = invalid
	}
	if err == nil && stale {
		g := s.mergeFormFor(r, repo, true)
		g.AdvancedOpen = true
		w.WriteHeader(http.StatusConflict)
		s.renderMerge(w, r, repo, g, "Nothing was saved: these rules changed since you opened the page. Here they are as they are now; change them again if you still want to.")
		return
	}
	if err == nil && len(looser) > 0 {
		// The lines first, with "Use it" (the same form, confirmed).
		f.AdvancedOpen, f.Dirty = true, merge != nil
		if merge != nil {
			f.Policy = *merge
		}
		f.BrakeLooser, f.BrakeConfirm, f.BrakeAction = looser, looserKey(looser), "save"
		if merge == nil {
			f.BrakeAction = "reset"
		}
		w.WriteHeader(http.StatusConflict)
		s.renderMerge(w, r, repo, f, "")
		return
	}
	if err != nil {
		f.AdvancedOpen = true
		code, msg, _ := heldRefused(err, http.StatusUnprocessableEntity)
		w.WriteHeader(code)
		s.renderMerge(w, r, repo, f, msg)
		return
	}
	changes := mergerule.ReviewChanges(before.Apply(base).Merge, after.Apply(base).Merge)
	s.forgetMerge(repo)
	s.forgetRulesFacts(repo) // read under the rules before
	s.queueRepoChecks(repo)  // open pull requests may change verdict
	to := repoPath(repo) + "/rules?saved=" + savedRules
	folders := folderChanges(before.Apply(base), after.Apply(base))
	if reflect.DeepEqual(before.Merge, after.Merge) && len(folders) == 0 {
		to += "&unchanged=1"
	} else {
		// The Saved line at the top of the page says what changed, with
		// Undo (undoLineFor), as for a choice saved anywhere else on Rules.
		to += s.savedChangedQuery(r.Context(), repo, heldBefore, before, after, base)
	}
	for _, c := range changes {
		s.Log.Info("merge rules change", "repo", repo, "by", by, "change", c.Text)
		to += "&review=" + c.Kind
	}
	for _, c := range slices.Concat(mergerule.BrakeChanges(before.Apply(base).Merge, after.Apply(base).Merge), mergerule.SwitchChanges(before.Apply(base).Merge, after.Apply(base).Merge), folders) {
		s.Log.Info("merge rules change", "repo", repo, "by", by, "change", c.Text)
	}
	s.Log.Info("merge rules saved", "repo", repo, "by", by)
	if merge == nil {
		if sf, changed := s.handoutChanged(r, repo); changed {
			// "Use the defaults" with changes not saved yet under "How
			// work is handed out": the page comes back with them as
			// sent (still not saved), so this reset never drops them.
			g := s.newMergeForm(r, repo)
			g.Saved, g.Unchanged = true, reflect.DeepEqual(before.Merge, after.Merge)
			g.Changes = changes
			s.renderRules(w, r, repo, g, sf)
			return
		}
	}
	if strings.Contains(to, "&changed=") {
		to += "#saved-line"
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// savedQueue is merge.queue as saved, the repository's own saved rules
// (nil: none): "" (not set, the level above's) when they don't set it. It
// is on no form, so every save that rebuilds the rules keeps it from here,
// never from the rules in force: a saved queue is never dropped, and an
// inherited one stays inherited (#4719).
func savedQueue(saved *mergerule.Policy) string {
	if saved == nil {
		return ""
	}
	return saved.Queue
}

// linesSent says whether a post carries rule lines (n, r1_…, default_…).
// The Rules page sends none any more (ui design, "Layout (amendment,
// 2026-11-20)": rule lines are edited only in Customize): a post without
// them keeps the saved lines exactly (keepLines, keepSavedLines), so it
// can never drop or loosen a line.
func linesSent(r *http.Request) bool {
	return r.PostForm != nil && r.PostForm.Has("n")
}

// keepLines is p with the rule lines of saved: its lines, its default line
// (the last one, "everything else") and the preset they came from.
// Everything else (trusted reviewers, review.*, agent checks, the brake)
// stays as p has it.
func keepLines(p, saved mergerule.Policy) mergerule.Policy {
	p.Rules = slices.Clone(saved.Rules)
	p.Default = saved.Default
	p.Preset = saved.Preset
	return p
}

// keepSavedLines is p with the rule lines saved in st: the repository's
// own when it has them, else the ones it follows (st over base), as the
// page showed them. Called under the settings lock, so a line saved
// meanwhile (in Customize, another tab) is kept, not overwritten.
func keepSavedLines(p mergerule.Policy, st settings.Settings, base config.Config) mergerule.Policy {
	if st.Merge != nil {
		return keepLines(p, *st.Merge)
	}
	return keepLines(p, st.Apply(base).Merge)
}

// parsePolicy reads the rules form. Blank numbers mean no limit. A post
// without rule lines (linesSent false) reads as none here: callers put the
// saved ones back (keepLines, keepSavedLines) before anything is decided
// or saved.
func parsePolicy(r *http.Request) (mergerule.Policy, string) {
	var p mergerule.Policy
	problem := ""
	num := func(field string) int {
		v := strings.TrimSpace(r.PostFormValue(field))
		if v == "" {
			return 0
		}
		n, err := strconv.Atoi(v)
		if err != nil && problem == "" {
			problem = "Type whole numbers for lines, files, people and reviewer agents, or leave them empty."
		}
		return n
	}
	outcome := func(prefix string) mergerule.Outcome {
		o := mergerule.Outcome{Kind: r.PostFormValue(prefix + "then")}
		switch o.Kind {
		case mergerule.People:
			o.People = num(prefix + "people")
		case mergerule.ReviewerAgent:
			o.Reviewers = num(prefix + "reviewers")
			if o.Reviewers == 0 && strings.TrimSpace(r.PostFormValue(prefix+"reviewers")) != "" {
				o.Reviewers = -1 // a typed 0 is out of range (only a blank box means 1)
			}
		}
		return o
	}
	n, _ := strconv.Atoi(r.PostFormValue("n"))
	n = min(max(n, 0), mergerule.MaxRules)
	for i := 1; i <= n; i++ {
		pre := fmt.Sprintf("r%d_", i)
		p.Rules = append(p.Rules, mergerule.Rule{
			Name: strings.TrimSpace(r.PostFormValue(pre + "name")),
			When: mergerule.Cond{
				Touches:  words(r.PostFormValue(pre+"touches"), false),
				OnlyIn:   words(r.PostFormValue(pre+"only"), false),
				MaxLines: num(pre + "lines"),
				MaxFiles: num(pre + "files"),
				Labels:   words(r.PostFormValue(pre+"labels"), true),
				CI:       r.PostFormValue(pre + "ci"),
				Alerts:   r.PostFormValue(pre + "alerts"),
				OpenedBy: r.PostFormValue(pre + "by"),
				// Ticked or not: a rule saved with it keeps it, as the
				// page shows it ticked.
				OutsidePaths: r.PostFormValue(pre+"outside") != "",
			},
			Then: outcome(pre),
		})
	}
	p.Default = outcome("default_")
	p.Reviewers = words(r.PostFormValue("reviewers"), false)
	if r.PostFormValue("reviewer_pick") == "1" {
		// The page with tick boxes: the ticked accounts, then any typed.
		// An unticked saved account is removed.
		p.Reviewers = append(slices.Clone(r.PostForm["reviewer"]), p.Reviewers...)
	}
	p.Review.OtherPerson = r.PostFormValue("review_other_person") != ""
	p.AgentChecks = r.PostFormValue("agent_checks") != ""
	p.Preset = r.PostFormValue("preset")
	if r.PostFormValue("brake") == "1" {
		// "Slow merging down": picked, never typed; a value that isn't
		// one of the choices is refused by Validate.
		p.MaxPerHour = num("max_per_hour")
		p.StopAfterBreak = r.PostFormValue("stop_after_break")
		// "Wait for a fresh base before merging" (#3764): a tick box,
		// sent only when ticked.
		on := r.PostFormValue("fresh_base") != ""
		p.FreshBase = &on
		// "An approval counts after main is merged in" (#5062): a tick
		// box in the same form, sent only when ticked.
		carry := r.PostFormValue("approval_carries_over") != ""
		p.ApprovalCarriesOver = &carry
		// "Undo the merge by itself" (#5306), in "When a merge breaks
		// main": a tick box, sent only when ticked.
		revert := r.PostFormValue("auto_revert") != ""
		p.AutoRevert = &revert
	}
	// Trusted reviewer accounts aren't part of a preset: typed ones keep
	// the preset's name (Normalize).
	return p.Normalize(), problem
}

// perHourValues are the merges-per-hour choices (mergerule.DefaultMaxPerHour
// among them).
var perHourValues = []int{1, 5, 10, 20, mergerule.DefaultMaxPerHour, 60, 100, 200, 500, mergerule.MaxMaxPerHour}

// perHourChoices are the merges-per-hour choices, with cur (the value in
// force) among them even when it isn't one of perHourValues.
func perHourChoices(cur int) []int {
	out := slices.Clone(perHourValues)
	if !slices.Contains(out, cur) {
		out = append(out, cur)
		slices.Sort(out)
	}
	return out
}

// stopChoices are merge.stop_after_break's choices, stricter first.
var stopChoices = []choice{
	{mergerule.StopUntilPerson, "Stop until a person resumes it"},
	{mergerule.StopUntilGreen, "Stop until a person resumes it or main is green for 30 minutes"},
	{mergerule.StopOff, "Don't stop (red main still stops merging)"},
}

// words splits a list typed in a box: by commas and new lines, and by spaces
// too unless spaces belong in the items (labels).
func words(s string, keepSpaces bool) []string {
	sep := func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r' || (!keepSpaces && (r == ' ' || r == '\t'))
	}
	var out []string
	for _, w := range strings.FieldsFunc(s, sep) {
		if w = strings.TrimSpace(w); w != "" {
			out = append(out, w)
		}
	}
	return out
}

// requireTTL is how long this copy keeps an answer of requireState in
// memory, and how old a saved one may be until repo's owner sends the
// events that drop it (accessBackstop).
const requireTTL = 5 * time.Minute

// requireState says whether the merge check is required on repo's default
// branch: "yes" (tied to Mergepace's app), "unpinned" (any source counts),
// "no", "plan" (GitHub's plan doesn't offer it), or "" when GitHub couldn't
// say. An answer is kept in memory for requireTTL and saved (#4009), so a
// restart or another copy uses it while it is younger than its backstop;
// a branch protection or ruleset webhook drops it (dropAccessFacts). ""
// is never kept: it is read again next time.
func (s *Server) requireState(ctx context.Context, repo string) string {
	key := strings.ToLower(repo)
	now := s.Now()
	s.mu.Lock()
	var c requireEntry
	var ok bool
	if s.requires != nil {
		c, ok = s.requires.Get(key)
	}
	if ok && (now.Sub(c.at) < requireTTL || now.Before(c.until)) {
		s.mu.Unlock()
		return c.state
	}
	s.mu.Unlock()
	if st, at, until, ok := s.savedAccessFact(ctx, factRequire, repo, ""); ok && requireStates[st] {
		s.keepRequire(key, requireEntry{state: st, at: at, until: minTime(until, now.Add(requireTTL))})
		return st
	}
	if keptHost(ctx) {
		return "" // not saved yet: the page asks again
	}
	st := s.readRequireState(ctx, repo)
	if st != "" {
		s.keepRequire(key, requireEntry{state: st, at: now})
		s.saveAccessFact(ctx, factRequire, repo, "", st, now)
	}
	return st
}

// requireStates are the answers requireState keeps; a saved value that
// isn't one of them is no answer.
var requireStates = map[string]bool{github.Required: true, github.Unpinned: true, github.OtherApp: true, github.NotRequired: true, "plan": true}

// keepRequire keeps e for key (repo in lower case) in memory.
func (s *Server) keepRequire(key string, e requireEntry) {
	s.mu.Lock()
	if s.requires == nil {
		s.requires = listcache.NewLRU[string, requireEntry](requiresMax, requiresMax, ownerOf)
	}
	s.requires.Put(key, e)
	s.mu.Unlock()
}

type requireEntry struct {
	state string
	at    time.Time
	// until is set on an answer taken from the saved ones: kept until
	// then, though at is older than requireTTL.
	until time.Time
}

// forgetRequire drops the answer kept for repo, in memory and saved, so the
// next requireState asks GitHub (after a change Mergepace made itself).
func (s *Server) forgetRequire(repo string) {
	s.dropAccessFacts(context.Background(), []string{factRequire}, repo)
}

func (s *Server) readRequireState(ctx context.Context, repo string) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	owner, name, _ := strings.Cut(repo, "/")
	info, err := s.GitHub.GetRepo(ctx, owner, name)
	if err != nil || info.DefaultBranch == "" {
		return ""
	}
	st, err := s.GitHub.CheckRequired(ctx, owner, name, info.DefaultBranch, CheckName, s.App.ID)
	switch {
	case errors.Is(err, github.ErrPlan):
		return "plan"
	case err != nil:
		s.Log.Warn("merge check: reading branch rules", "repo", repo, "err", err)
		return ""
	}
	return st
}

// requireCheck makes the merge check required on the default branch (a
// GitHub ruleset). Repository admins only, signed in with GitHub.
func (s *Server) requireCheck(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	// Admin access is asked fresh from GitHub; without sign-in or the
	// check there's nothing to ask.
	ok, accessProblem := false, ""
	if s.Auth != nil && s.checksOn() {
		ok, accessProblem = s.mayEdit(r.Context(), r, repo)
	}
	f := s.mergeFormFor(r, repo, ok)
	switch {
	case s.Auth == nil || !f.CheckOn:
		w.WriteHeader(http.StatusForbidden)
		s.renderMerge(w, r, repo, f, "This needs GitHub sign-in and the GitHub App on this server, so Mergepace can check that you're an admin of the repository.")
		return
	case accessProblem != "":
		w.WriteHeader(http.StatusServiceUnavailable)
		s.renderMerge(w, r, repo, f, accessProblem)
		return
	case !f.CanEdit:
		w.WriteHeader(http.StatusForbidden)
		s.renderMerge(w, r, repo, f, "Only the repository's admins can do this.")
		return
	}
	if status, problem := s.requireMergeCheck(r, repo); status != 0 {
		f.Require = s.requireState(r.Context(), repo)
		w.WriteHeader(status)
		s.renderMerge(w, r, repo, f, problem)
		return
	}
	done := repoPath(repo) + "/rules?required=1"
	if bypass, _ := adminBypassAsked(r); bypass {
		done += "&bypass=1"
	}
	http.Redirect(w, r, done, http.StatusSeeOther)
}

// adminBypassAsked reads the Require screen's choice "Let admins merge by
// hand if Mergepace is down" (trust design, section 5). It is off unless
// ticked; ticked, it counts only with its "Looser:" line sent back as
// confirm (the form carries it next to the line), otherwise problem says
// nothing was changed and why.
func adminBypassAsked(r *http.Request) (bypass bool, problem string) {
	if r.PostFormValue("admin_bypass") == "" {
		return false, ""
	}
	return confirmBypass(r)
}

// confirmBypass says whether the admin bypass's "Looser:" line came back
// as confirm with the form; if not, problem says nothing was changed.
func confirmBypass(r *http.Request) (ok bool, problem string) {
	line := setupcheck.AdminBypassLooser()
	if postedConfirm(r) != looserKey([]string{line}) {
		return false, "Nothing was changed. This is looser: " + line + " Reload the page, read that line, and press the button again."
	}
	return true, ""
}

// addAdminBypass lets repo's admins merge pull requests by hand without the
// merge check (trust design, section 5), on the rule Mergepace made to
// require it, and logs it with who did it; the caller has checked that who
// is an admin and that the "Looser:" line was confirmed. A bypass that's
// new is also recorded as a looser change by who (What happened, Report);
// one admins already had, one narrowed to pull requests, or one GitHub
// refused or that was taken out again records nothing (#4617); a bypass
// GitHub kept wider that couldn't be taken out is recorded as looser too
// (#4723). status is 0 when
// done (or admins already could); otherwise problem says, in plain words,
// what happened and what to do next. Where it says nothing changed, it
// says so with unchanged ("Nothing was changed", or "The bypass wasn't
// added" right after the check was required, so it doesn't contradict
// that).
func (s *Server) addAdminBypass(ctx context.Context, repo, who, unchanged string) (status int, problem string) {
	owner, name, _ := strings.Cut(repo, "/")
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	added, err := s.GitHub.AllowAdminBypass(ctx, owner, name, CheckName)
	var refused *github.RulesetRefusedError
	var ge *github.Error
	switch {
	case err == nil:
		s.Log.Info("admin bypass added to the merge check", "repo", repo, "by", who)
		if added {
			s.addSettingChanged(repo, pagePauseBy(who), []settingMove{adminBypassMove}, true)
		}
		return 0, ""
	case errors.Is(err, github.ErrBypassStuck):
		s.Log.Error("admin bypass: not kept to pull requests, and couldn't be taken out", "repo", repo, "err", err)
		s.recordBypassStuck(repo, who)
		problem = "Mergepace couldn't make sure GitHub kept the bypass to merging pull requests, nor take it out again: admins may now push to the repository's default branch directly too. On GitHub, open Settings → Rules → Rulesets → \"" + CheckName + "\" and remove the Repository admin bypass."
	case errors.Is(err, github.ErrBypassMode) && errors.Is(err, github.ErrBypassWasWide):
		s.Log.Warn("admin bypass: not narrowed to pull requests", "repo", repo, "err", err)
		problem = "GitHub couldn't limit the admins' bypass to merging pull requests here, so Mergepace left the rule as it was: admins can still push to the repository's default branch directly, as before. " + unchanged + ". To stop that, on GitHub open Settings → Rules → Rulesets → \"" + CheckName + "\" and remove the Repository admin bypass."
	case errors.Is(err, github.ErrBypassMode):
		s.Log.Warn("admin bypass: not kept to pull requests", "repo", repo, "err", err)
		problem = "GitHub couldn't limit the bypass to merging pull requests here, so Mergepace didn't add it (it would have let admins push to the repository's default branch directly too). " + unchanged + "."
	case errors.Is(err, github.ErrNoOwnRuleset):
		problem = "The check is required by a rule Mergepace didn't make, so Mergepace won't change it. Add the bypass on GitHub: Settings → Rules → Rulesets, then the rule that requires \"" + CheckName + "\"."
	case errors.Is(err, github.ErrPlan):
		problem = "GitHub only lets Mergepace change rules on this repository with a paid plan. Add the bypass on GitHub: Settings → Rules → Rulesets → \"" + CheckName + "\"."
	case errors.As(err, &refused):
		problem = "GitHub refused: the Mergepace app needs Administration: Read and write to change the rule. Give it that permission, or add the bypass on GitHub: Settings → Rules → Rulesets → \"" + CheckName + "\"."
	case errors.As(err, &ge) && ge.Status == http.StatusUnprocessableEntity:
		problem = "GitHub didn't accept the bypass. " + unchanged + "."
		if m := ge.Message(); m != "" {
			problem = "GitHub didn't accept the bypass (it said: " + m + "). " + unchanged + "."
		}
	default:
		s.Log.Warn("admin bypass: adding it", "repo", repo, "err", err)
		problem = "Couldn't reach GitHub just now. " + unchanged + ", so it's safe to try again in a minute."
	}
	return http.StatusUnprocessableEntity, problem
}

// adminBypassMove is the change a new admin bypass records.
var adminBypassMove = settingMove{name: "Admins can merge without Mergepace's check",
	was: "no", now: "yes, on pull requests only", looser: true}

// What addAdminBypass says when it changed nothing: on its own, and
// right after the check was required (which did change something).
const (
	bypassUnchanged = "Nothing was changed"
	bypassNotAdded  = "The bypass wasn't added"
)

// requireMergeCheck makes the merge check required on repo's default branch,
// for the Rules and Setup pages' buttons; the caller has checked that the
// person is an admin. status is 0 when the check is required now (or already
// was); otherwise problem says, in plain words, what happened and what to do
// next, with the status to answer. Done, it goes in the log with who did it.
//
// With "Let admins merge by hand if Mergepace is down" ticked (and its
// "Looser:" line confirmed), admins get a bypass too, for merging pull
// requests only. If that step fails, the check stays required without a
// bypass (the stricter way) and problem says so.
func (s *Server) requireMergeCheck(r *http.Request, repo string) (status int, problem string) {
	bypass, problem := adminBypassAsked(r)
	if problem != "" {
		return http.StatusUnprocessableEntity, problem
	}
	// A refusal another server copy noted counts too (fail closed): only a
	// post GitHub takes clears it.
	if s.checkRefused(repo) {
		return http.StatusConflict, checkRefusedProblem
	}
	s.forgetRequire(repo)
	if st := s.requireState(r.Context(), repo); st == github.Required {
		if bypass {
			return s.addAdminBypass(r.Context(), repo, s.user(r), bypassUnchanged)
		}
		return 0, ""
	}
	owner, name, _ := strings.Cut(repo, "/")
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	err := s.GitHub.RequireCheck(ctx, owner, name, CheckName, s.App.ID)
	s.forgetRequire(repo)
	var ge *github.Error
	switch {
	case err == nil && func() bool { st := s.requireState(r.Context(), repo); return st != github.Required && st != "" }():
		// GitHub took the change, but the default branch still isn't held:
		// the existing ruleset leaves it out and holds other rules too, so
		// Mergepace didn't widen it.
		problem = "GitHub accepted the change, but the repository's default branch still doesn't require the check from Mergepace. Look at the repository's " +
			"and organization's rulesets on GitHub: one may leave out the default branch, or require a check of the same name from another app."
	case err == nil:
		s.Log.Info("merge check required", "repo", repo, "by", s.user(r))
		s.addAudit(repo, events.CheckRequired, pagePauseBy(s.user(r)), "")
		s.queueRepoChecks(repo) // pull requests that never had a check get one now
		if !bypass {
			return 0, ""
		}
		if status, problem := s.addAdminBypass(r.Context(), repo, s.user(r), bypassNotAdded); status != 0 {
			return status, "The check is required now, but admins can't merge by hand yet: " + problem
		}
		return 0, ""
	case errors.Is(err, github.ErrPlan):
		problem = "GitHub only offers required checks on this repository with a paid plan, or once it's public. The check still shows on each pull request."
	case errors.As(err, &ge) && (ge.Status == http.StatusForbidden || ge.Status == http.StatusNotFound):
		problem = "GitHub refused: the Mergepace app needs Administration: Read and write to add the rule. Give it that permission, or follow the steps below."
	case errors.As(err, &ge) && ge.Status == http.StatusUnprocessableEntity:
		problem = "GitHub didn't accept the rule. Follow the steps below, or look at the repository's rulesets on GitHub."
		if m := ge.Message(); m != "" {
			problem = "GitHub didn't accept the rule (it said: " + m + "). Follow the steps below, or look at the repository's rulesets on GitHub."
		}
	default:
		s.Log.Warn("merge check: requiring it", "repo", repo, "err", err)
		problem = "Couldn't reach GitHub just now. Try again in a minute, or follow the steps below."
	}
	return http.StatusUnprocessableEntity, problem
}
