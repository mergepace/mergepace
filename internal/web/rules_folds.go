package web

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// ---- Rules › More: each setting is a fold that shows its value (#3354) ------
//
// docs/design/ui/README.md, "Patterns for every page" 5 and 6, and the Rules
// mockup's "More": one fold for each setting, whose summary line says what it
// is now ("Task label: agent-ready"), so nobody opens a fold to find out. The
// folds are the ones settings.html and rules.html draw; their ids are the
// deep links (#more-<item>) other pages can point to.

// MoreValue is the summary line of the fold item: the setting as it is now,
// in words. An unknown item says nothing.
func (f settingsForm) MoreValue(item string) string {
	switch item {
	case "more-labels":
		l := f.Label
		if l == "" {
			l = f.Base.Label
		}
		return "Task label: " + l
	case "more-pace":
		return "Aim to merge within " + plural(int(f.TargetMergeHours), "hour", "hours")
	case "more-claims":
		return "Taken back after " + plural(f.ClaimMinutes, "minute", "minutes") + " without news"
	case "more-instructions":
		if strings.TrimSpace(f.Instructions) == "" {
			return "Mergepace's default words"
		}
		return "Your own words"
	case "more-conflicts":
		return onOff(f.TeamConflicts)
	case "more-roles":
		imp := f.Improver
		if imp == "" || imp == "off" {
			imp = "off"
		}
		qa := f.QA
		if qa == "" {
			qa = "off"
		}
		return "Docs tasks " + strings.ToLower(onOff(f.TeamDocsOn)) + " · improver " + strings.ReplaceAll(imp, "_", " ") + " · QA tester " + strings.ReplaceAll(qa, "_", " ")
	case "more-train":
		if f.Train != config.TrainAuto {
			return "Off"
		}
		return "Automatic, up to " + plural(f.TrainSize, "pull request", "pull requests") + trainsAtOnceFold(f.TrainsAtOnce)
	case "more-planner":
		switch f.Planner {
		case config.PlannerQuestions:
			return "Answers questions"
		case config.PlannerQuestionsAndPlans:
			return "Questions and plans"
		case config.PlannerAll:
			return "Everything"
		}
		return "Off"
	case "more-digest":
		if f.Digest != nil && f.Digest.Connected {
			return "Sent once a day"
		}
		return "Off"
	case "more-stop":
		return "Removes what Mergepace left here, and lists what it can't"
	}
	return ""
}

// MoreOpen says a More fold is drawn open: something in the form needs a
// look (a problem, a "Looser:" question, changes not saved yet).
func (f settingsForm) MoreOpen() bool {
	return f.Problem != "" || f.BarProblem != "" || len(f.Looser) > 0 || f.Open || f.Moving
}

func onOff(on bool) string {
	if on {
		return "On"
	}
	return "Off"
}

// ---- Needs no tests (#3913) ------------------------------------------------
//
// docs/design/trust/README.md, section 8 "Changes no tests run on", and the
// layout amendment (ui design, "Layout (amendment, 2026-11-20)": its one
// home is Rules › More, "tests on pull requests"): the folders whose changes
// may merge when no tests ran on them (merge.needs_no_tests). Folders are
// picked from the repository's tree, the picker Customize uses for the files
// a line holds; a folder mergerule.NeedsNoTestsProblem refuses says why and
// can't be picked. Adding one is looser, so it shows "Looser:" first and
// saves only after "Use it"; removing one is stricter and saves at once,
// with Undo (the one saving model). Admins only, as for every rule.

// savedNoTests is ?saved= after a save of "Needs no tests".
const savedNoTests = "no_tests"

// noTestsJump is ?open= that opens More on "Needs no tests".
const noTestsJump = "no-tests"

// The actions of "Needs no tests" (saveMerge): add the folders picked, or
// remove one.
const (
	noTestsAdd    = "no_tests_add"
	noTestsRemove = "no_tests_remove"
)

// noTestsMaxOpened bounds the folders opened deeper in the picker
// (?nt_open=), so a link can't make the page walk the whole tree.
const noTestsMaxOpened = 20

// noTestsView is Rules › More › "Needs no tests".
type noTestsView struct {
	Repo string
	// Version is the rules' version the page was shown with (rulesVersion),
	// sent with each save: a save from a page that is out of date saves
	// nothing.
	Version string
	// List is the patterns in force.
	List []noTestsItem
	// CanEdit: an admin, with the saved settings read. Otherwise the list
	// is shown without controls; Note says why, when it isn't "not an
	// admin".
	CanEdit bool
	Note    string
	// Folders is the picker: the repository's folders, two levels open and
	// deeper ones on demand (Opened). FoldersProblem is why they can't be
	// shown now; FoldersNote says when not every folder is listed.
	Folders        []noTestsFolder
	Opened         []string
	FoldersProblem string
	FoldersNote    string
	// Looser are the "Looser:" lines of an addition not saved yet, Ask the
	// patterns it adds, and Confirm what "Use it" sends back.
	Looser  []string
	Ask     []string
	Confirm string
	// Problem is why the last change saved nothing; Unchanged says it
	// changed nothing.
	Problem   string
	Unchanged bool
	// Open: the fold is drawn open.
	Open bool
	// FloorNote says what this server's minimum allows, when it limits
	// the list (config.Lock.MergeFloor): with none listed there, as by
	// default, the list changes nothing.
	FloorNote string
}

// noTestsItem is one pattern in force. Unused says why it lets nothing
// through now (the risky-files list grew to cover it, or it can't be read):
// the merge decision leaves it out (fail closed).
type noTestsItem struct {
	Pattern, Title, Unused string
}

// noTestsFolder is one row of the picker: a folder to tick (Value), or
// "Show folders in …" (MoreHref). Added: it is in the list already. Refused
// is why it can't be picked.
type noTestsFolder struct {
	Value, Title string
	Depth        int
	More         string
	MoreHref     string
	Added        bool
	Refused      string
}

// Summary is the fold's summary line: the folders, or that every change
// needs tests.
func (v *noTestsView) Summary() string {
	if len(v.List) == 0 {
		return "None: every change needs tests"
	}
	var titles []string
	for _, it := range v.List {
		titles = append(titles, it.Title)
	}
	return noTestsWords(titles)
}

// noTestsWords is a list of patterns in words: the first three, then "and N
// more".
func noTestsWords(list []string) string {
	if len(list) == 0 {
		return "none"
	}
	if len(list) <= 3 {
		return strings.Join(list, ", ")
	}
	return strings.Join(list[:3], ", ") + " and " + strconv.Itoa(len(list)-3) + " more"
}

// noTestsRisky is the risky-files list a "Needs no tests" pattern is checked
// against for repo under p: p's own and the risky files found in the
// repository, as the merge decision checks it (a pattern the found ones
// refuse would let nothing through).
func (s *Server) noTestsRisky(ctx context.Context, repo string, p mergerule.Policy) []string {
	return s.policyWithFound(ctx, repo, p).RiskyPaths()
}

// noTestsViewFor is "Needs no tests" for f, the rules form being shown.
func (s *Server) noTestsViewFor(r *http.Request, repo string, f *mergeForm) *noTestsView {
	ctx := r.Context()
	v := &noTestsView{Repo: repo, Version: f.Version, CanEdit: f.CanEdit && !f.Loading, Note: f.EditNote}
	v.Open = rulesJump(r) == noTestsJump
	if r.Method == http.MethodGet && r.URL.Query().Get("saved") == savedNoTests && r.URL.Query().Get("unchanged") == "1" {
		v.Unchanged, v.Open = true, true
	}
	if floor, _, ok := s.Config.Lock.MergeFloor(s.Config.Merge); ok {
		if len(floor.NeedsNoTests) == 0 {
			v.FloorNote = "This server's minimum lets no folder merge without tests, so this list changes nothing until whoever runs the server adds folders there."
		} else {
			v.FloorNote = "This server's minimum allows only these folders: " + noTestsTitles(floor.NeedsNoTests) + ". Changes elsewhere still need tests."
		}
	}
	risky := s.noTestsRisky(ctx, repo, f.Policy)
	for _, g := range f.Policy.NeedsNoTests {
		it := noTestsItem{Pattern: g, Title: patternTitle(g)}
		switch {
		case mergerule.UnreadablePattern(g):
			it.Unused = "Not used: Mergepace can't read this pattern. Remove it."
		case mergerule.NeedsNoTestsProblem(g, risky) != "":
			it.Unused = "Not used: it now also matches files that need a review. Remove it, or pick a narrower folder."
		}
		v.List = append(v.List, it)
	}
	if !v.CanEdit {
		return v
	}
	tree, ok := s.cachedRiskyTree(ctx, repo)
	if !ok {
		v.FoldersProblem = pickerFoldersErr
		return v
	}
	var opened []string
	for _, o := range r.URL.Query()["nt_open"] {
		if o = strings.Trim(o, "/"); o != "" && !slices.Contains(opened, o) && len(opened) < noTestsMaxOpened {
			opened = append(opened, o)
		}
	}
	boxes, used := fileBoxes(nil, tree, nil, false, opened)
	v.Opened = used
	for _, b := range boxes {
		if b.Value == anyMarkdown {
			continue // refused: it reaches files anywhere
		}
		row := noTestsFolder{Value: b.Value, Title: b.Title, Depth: b.Depth, More: b.More}
		if b.More != "" {
			q := url.Values{"open": {noTestsJump}, "nt_open": append(slices.Clone(used), b.More)}
			row.MoreHref = repoPath(repo) + "/rules?" + q.Encode() + "#more-no-tests"
		} else {
			row.Added = slices.Contains(f.Policy.NeedsNoTests, b.Value)
			row.Refused = noTestsRowWhy(mergerule.NeedsNoTestsProblem(b.Value, risky))
		}
		v.Folders = append(v.Folders, row)
	}
	switch more := tree.MoreFolders(); {
	case more > 0 && !tree.Complete:
		v.FoldersNote = "and at least " + strconv.Itoa(more) + " more folders: type one below if it isn't listed."
	case more > 0:
		v.FoldersNote = "and " + strconv.Itoa(more) + " more folders: type one below if it isn't listed."
	case !tree.Complete:
		v.FoldersNote = "This repository is too big to list whole: some folders may be missing. Type one below if it isn't listed."
	}
	return v
}

// noTestsRowWhy is why, mergerule.NeedsNoTestsProblem's reason, as a
// picker row says it: without the setting's name, which the fold shows, or
// the advice that follows, which a refused save shows.
func noTestsRowWhy(why string) string {
	why = strings.TrimPrefix(why, "Needs no tests: ")
	if i := strings.Index(why, " Pick a narrower folder"); i > 0 {
		why = why[:i]
	}
	return why
}

// noTestsPicked are the patterns a "Needs no tests" post names: the folders
// ticked, then one typed ("docs" or "docs/" means the folder, docs/**),
// once each, at most mergerule.MaxPatterns.
func noTestsPicked(r *http.Request) []string {
	var out []string
	add := func(g string) {
		g = strings.TrimSpace(g)
		if g == "" || slices.Contains(out, g) || len(out) >= mergerule.MaxPatterns {
			return
		}
		out = append(out, g)
	}
	for _, g := range r.PostForm["pattern"] {
		add(g)
	}
	if typed := strings.TrimSpace(r.PostFormValue("pattern_typed")); typed != "" {
		// A folder's name, with no wildcard and no file extension: the
		// folder and everything in it.
		dir := strings.Trim(typed, "/")
		if last := dir[strings.LastIndex(dir, "/")+1:]; dir != "" && !strings.ContainsAny(dir, `*?[\`) && (strings.HasSuffix(typed, "/") || !strings.Contains(last, ".")) {
			typed = dir + "/**"
		}
		add(typed)
	}
	return out
}

// saveNoTests saves a change to "Needs no tests" (action noTestsAdd or
// noTestsRemove), for an admin (saveMerge checked it, fresh): adding
// patterns shows "Looser:" first and saves only once those exact lines come
// back confirmed; removing saves at once. Every pattern added is checked
// against the risky files in force first (refused with its reason), and the
// rules again under the lock (Validate, through looserChanges). The rest of
// the rules stay exactly as they are.
func (s *Server) saveNoTests(w http.ResponseWriter, r *http.Request, repo string, f *mergeForm, action string) {
	f.Jump = noTestsJump
	show := func(code int, edit func(*noTestsView)) {
		g := s.mergeFormFor(r, repo, f.CanEdit)
		g.Jump = noTestsJump
		if g.NoTests == nil {
			g.NoTests = &noTestsView{Repo: repo}
		}
		g.NoTests.Open = true
		edit(g.NoTests)
		w.WriteHeader(code)
		s.renderMerge(w, r, repo, g, "")
	}
	picked := noTestsPicked(r)
	if len(picked) == 0 {
		show(http.StatusUnprocessableEntity, func(v *noTestsView) { v.Problem = "Nothing was saved: pick a folder first." })
		return
	}
	add := action == noTestsAdd
	if add {
		risky := s.noTestsRisky(r.Context(), repo, f.Policy)
		for _, g := range picked {
			if why := mergerule.NeedsNoTestsProblem(g, risky); why != "" {
				show(http.StatusUnprocessableEntity, func(v *noTestsView) { v.Problem = "Nothing was saved. " + why })
				return
			}
		}
	}
	base, err := s.rulesBase(r.Context(), repo)
	if err != nil {
		show(http.StatusServiceUnavailable, func(v *noTestsView) { v.Problem = "Nothing was saved: " + err.Error() })
		return
	}
	sent, confirm := r.PostFormValue("v"), postedConfirm(r)
	by, at := s.user(r), s.Now().UTC()
	before := s.heldVersionsOf(r.Context(), repo)
	var (
		looser           []string
		stale, unchanged bool
		invalid          error
		refusal          *levelProblem
	)
	stBefore, stAfter, err := s.updateHeld(r.Context(), s.heldByOf(r), repo, func(st *settings.Settings) {
		looser, stale, unchanged, invalid, refusal = nil, false, false, nil, nil
		cur := st.Apply(base).Merge
		if sent != rulesVersion(cur, st.Merge != nil) {
			stale = true
			return
		}
		// The rules as they are, with only the list changed. The brake and
		// merge.queue as saved (unset stays unset, inherited), as
		// Customize saves them.
		save := cur
		save.Rules = slices.Clone(cur.Rules)
		save.Reviewers = slices.Clone(cur.Reviewers)
		save = save.WithBrake(st.Merge).WithSwitches(st.Merge)
		save.Queue = savedQueue(st.Merge)
		list := slices.Clone(cur.NeedsNoTests)
		if add {
			for _, g := range picked {
				if !slices.Contains(list, g) {
					list = append(list, g)
				}
			}
		} else {
			list = slices.DeleteFunc(list, func(g string) bool { return slices.Contains(picked, g) })
		}
		if len(list) == len(cur.NeedsNoTests) {
			unchanged = true
			return
		}
		save.NeedsNoTests = list
		// The levels above (#5087, #5235): a lock refuses, and so does a
		// looser list under "only stricter", in Change who may merge's words.
		if _, refusal = f.hold.check(s, save); refusal != nil {
			return // nothing saved
		}
		trial := *st
		trial.Merge = &save
		next := trial.Apply(base).Merge
		if _, looser, invalid = looserChanges(cur, next); invalid != nil {
			return // nothing saved
		}
		if len(looser) > 0 && confirm != looserKey(looser) {
			return // never looser without "Looser:" first
		}
		looser = nil
		st.Merge, st.UpdatedBy, st.UpdatedAt = &save, by, at
	})
	if err == nil {
		err = invalid
	}
	switch {
	case err != nil:
		code, msg, held := heldRefused(err, http.StatusUnprocessableEntity)
		if !held {
			msg = "Nothing was saved. " + msg
		}
		show(code, func(v *noTestsView) { v.Problem = msg })
		return
	case refusal != nil:
		show(refusal.code, func(v *noTestsView) { v.Problem = refusal.detail })
		return
	case stale:
		show(http.StatusConflict, func(v *noTestsView) {
			v.Problem = "Nothing was saved: these rules changed since you opened the page. They now show as they are; pick again if you still want to."
		})
		return
	case len(looser) > 0:
		show(http.StatusConflict, func(v *noTestsView) {
			v.Looser, v.Ask, v.Confirm = looser, picked, looserKey(looser)
			if v.Version == "" {
				v.Version = sent
			}
		})
		return
	}
	to := repoPath(repo) + "/rules?saved=" + savedNoTests + "&open=" + noTestsJump
	if unchanged {
		http.Redirect(w, r, to+"&unchanged=1#more-no-tests", http.StatusSeeOther)
		return
	}
	s.forgetMerge(repo)
	s.forgetRulesFacts(repo)
	s.queueRepoChecks(repo)
	for _, c := range mergerule.NeedsNoTestsChanges(stBefore.Apply(base).Merge, stAfter.Apply(base).Merge) {
		s.Log.Info("merge rules change", "repo", repo, "by", by, "change", c.Text)
	}
	s.Log.Info("merge rules saved", "repo", repo, "by", by)
	http.Redirect(w, r, to+changedQuery(before, s.heldVersionsOf(r.Context(), repo), wroteOf(stBefore, stAfter, base))+"#saved-line", http.StatusSeeOther)
}

// savedNoTestsText is "Saved: Needs no tests: X → Y" for the merge rules'
// change at the call's level just saved: X the list before (from its
// history), Y the list now.
func (s *Server) savedNoTestsText(ctx context.Context, c *levelCall) (string, bool) {
	d, ok := levels.Lookup(levels.Merge)
	ldb, have := locksStoreOf(c.db)
	if !ok || !have {
		return "", false
	}
	list, err := ldb.History(ctx, c.ref, levels.Merge)
	if err != nil {
		return "", false
	}
	version := c.own.Version(levels.Merge)
	i := slices.IndexFunc(list, func(h store.HistoryEntry) bool { return h.Version == version })
	if i < 0 {
		return "", false
	}
	was, errWas := s.valueWith(c, d, list[i].ValueBefore)
	now, errNow := s.valueWith(c, d, c.own.Level.Settings[levels.Merge].Value)
	x, okWas := was.(mergerule.Policy)
	y, okNow := now.(mergerule.Policy)
	if errWas != nil || errNow != nil || !okWas || !okNow {
		return "", false
	}
	return "Saved: Needs no tests: " + noTestsTitles(x.NeedsNoTests) + " → " + noTestsTitles(y.NeedsNoTests), true
}

// savedNoTestsNow is "Saved: Needs no tests: Y", Y the list in force now,
// for a Saved line without settings history.
func (s *Server) savedNoTestsNow(ctx context.Context, repo string) (string, bool) {
	if s.Settings == nil {
		return "", false
	}
	base, err := s.rulesBase(ctx, repo)
	if err != nil {
		return "", false
	}
	st, _ := s.Settings.Get(repo)
	return "Saved: Needs no tests: " + noTestsTitles(st.Apply(base).Merge.NeedsNoTests), true
}

// noTestsTitles is a list of patterns in words, as the page names them.
func noTestsTitles(list []string) string {
	var titles []string
	for _, g := range list {
		titles = append(titles, patternTitle(g))
	}
	return noTestsWords(titles)
}

// trainsAtOnceFold is merge.trains_at_once for the train fold's summary:
// nothing for the default (auto), else how many trains test at once.
func trainsAtOnceFold(v string) string {
	if v == "" || v == config.TrainsAtOnceAuto {
		return ""
	}
	return " · " + plural(config.TrainsAtOnceOf(v), "train", "trains") + " at once"
}
