package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/match"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/web/panels"
)

// saveCustomize is POST /r/{owner}/{name}/rules/customize: every button
// posts the whole form. action is preview (a redraw), add:<kind>,
// cond:<line>:<kind> ("+ and …"), drop:<line>:<kind>, remove:<line>,
// up:<line>, down:<line>, move:<from>:<to> (a drag), pick:<line>:<kind>
// (open or close a picker panel), open:<line>:<kind>:<folder> ("Show
// folders in …"), risky:<line> ("Add them": an old copy of the risky-files
// list follows the list again; saved at once when nothing else is pending)
// or save.
func (s *Server) saveCustomize(w http.ResponseWriter, r *http.Request) {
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
	if verb, arg, _ := strings.Cut(r.PostFormValue("action"), ":"); verb == "count" {
		// What a typed pattern covers, while it is typed: from the kept
		// files alone, with the admin answer Mergepace holds, so no key
		// asks the code host anything (#1790).
		customizeCount(s, w, r, repo, arg)
		return
	}
	// Admin access is checked fresh for every post, not only Save.
	ok, problem := s.mayEdit(r.Context(), r, repo)
	f := s.mergeFormFor(r, repo, ok)
	lines, def, missing := customizeForm(r, f.Policy.RiskyPaths(), keptRepoFiles(s, repo))
	lines = keepFixedTests(lines, f.Policy, f.CanEdit)
	open := r.PostFormValue("open_pick")
	if sent := r.PostFormValue("v"); sent != "" {
		f.Version = sent // kept as first shown, so Save checks against it
	}
	fail := func(code int, problem string) {
		v := s.customizeShow(r, repo, f, lines, def, open)
		v.Problem = problem
		w.WriteHeader(code)
		s.renderCustomize(w, r, repo, v)
	}
	switch {
	case problem != "":
		fail(http.StatusServiceUnavailable, problem)
		return
	case !f.CanEdit:
		f.CanEdit = false
		fail(http.StatusForbidden, "Only the repository's admins can change its merge rules.")
		return
	case f.Loading:
		fail(http.StatusServiceUnavailable, "Couldn't read the saved settings. Nothing changed. Try again in 1 minute.")
		return
	}
	verb, arg, _ := strings.Cut(r.PostFormValue("action"), ":")
	k, kind, _ := strings.Cut(arg, ":")
	i, _ := strconv.Atoi(k)
	to, _ := strconv.Atoi(kind)
	i, to = i-1, to-1 // lines are numbered from 1 on the page
	enter := false
	var removed *removedLine
	fixed := testsFixed(lines)
	movable := func(j int) bool { return j >= 0 && j < len(lines) && !(fixed && j == 0) }
	editable := func(j int) bool { return j >= 0 && j < len(lines) && !(fixed && j == 0) }
	move := func(from, to int) {
		if !movable(from) || !movable(to) || from == to {
			return
		}
		l := lines[from]
		l.Dragged = true
		lines = slices.Delete(lines, from, from+1)
		lines = slices.Insert(lines, to, l)
	}
	switch verb {
	case "add":
		if slices.Contains(condKinds, arg) && len(lines) < mergerule.MaxRules {
			lines = append(lines, editLine{
				Rule: mergerule.Rule{When: withCond(mergerule.Cond{}, arg), Then: mergerule.Outcome{Kind: mergerule.People, People: 1}},
				Has:  []string{arg}})
			open = ""
			if isListKind(arg) {
				open = fmt.Sprintf("%d:%s", len(lines), arg)
			}
		}
	case "cond":
		if editable(i) && slices.Contains(condKinds, kind) && !slices.Contains(lines[i].Has, kind) {
			lines[i].Rule.When = withCond(lines[i].Rule.When, kind)
			lines[i].Has = append(lines[i].Has, kind)
			slices.SortFunc(lines[i].Has, func(a, b string) int { return slices.Index(condKinds, a) - slices.Index(condKinds, b) })
			if isListKind(kind) {
				open = arg
			}
		}
	case "pick":
		// Opens or closes a picker panel (app.js does it without a post).
		if open == arg {
			open = ""
		} else {
			open = arg
		}
	case "open":
		// "Show folders in …": open:<line>:<kind>:<folder>.
		kind, dir, _ := strings.Cut(kind, ":")
		if editable(i) && (kind == condTouches || kind == condOnly) {
			lines[i].open(kind, dir)
			open = fmt.Sprintf("%d:%s", i+1, kind)
		}
	case "drop":
		if editable(i) {
			lines[i].Rule.When = withoutCond(lines[i].Rule.When, kind)
			lines[i].Has = slices.DeleteFunc(lines[i].Has, func(h string) bool { return h == kind })
		}
	case "remove":
		if editable(i) {
			removed = removedOf(lines[i], i)
			lines = slices.Delete(lines, i, i+1)
			open = "" // the lines below are numbered again
		}
	case "restore":
		// "Put it back" after a Remove: the line comes back where it was.
		if l, at, ok := restoredOf(r.PostFormValue("removed")); ok && len(lines) < mergerule.MaxRules {
			at = min(max(at, 0), len(lines))
			if fixed && at == 0 {
				at = 1
			}
			lines = slices.Insert(lines, at, l)
			i, open = at, ""
		}
	case "up":
		move(i, i-1)
		open = ""
	case "down":
		move(i, i+1)
		open = ""
	case "move":
		move(i, to)
		open = ""
	case "risky":
		if editable(i) && slices.Contains(lines[i].Has, condTouches) {
			pending := !sameListSets(f.Policy, editedPolicy(lines, def, f.Policy)) || len(draggedOf(lines)) > 0
			lines[i].Rule.When.Touches = mergerule.FollowRisky(lines[i].Rule.When.Touches)
			if !pending {
				// The one change on the page: save it, through the same
				// checks as Save ("Looser:", version, admin).
				// Rules from a level above save as the repository's own
				// only once the page said so (own, #5860).
				s.customizeSave(w, r, repo, f, lines, def, missing, open, r.PostFormValue("own") == "1")
				return
			}
		}
	case "show":
		// Enter in a box, on a page without script (app.js leaves it to the
		// redraw of the change itself): shows what changed, or that nothing
		// did.
		enter, verb = true, "preview"
	case "save":
		// Rules from a level above save as the repository's own only
		// once a Save said so first (own_save, #5897).
		s.customizeSave(w, r, repo, f, lines, def, missing, open, r.PostFormValue("own_save") == "1")
		return
	}
	// What a line still misses is said on Save; until then its empty picker
	// is the hint.
	v := s.customizeShow(r, repo, f, lines, def, open)
	v.At = shownPart(verb, i, to, len(lines))
	if v.Removed = removed; removed != nil {
		// The focus and the pointer stay on the removed line's place,
		// never on the next line's Remove.
		v.At = "line-removed"
	}
	v.Unchanged = enter && v.Pending == 0 && missing == ""
	s.renderCustomize(w, r, repo, v)
}

// customizeSave saves the lines (Save). The version sent must still be the
// rules' version, re-read under the settings lock; what gets looser
// (ChangesLines against the rules in force, plus review.* and the brake,
// which stay as they are) saves only once those exact "Looser:" lines come
// back confirmed (the yes button). Nothing loosens without them. ownOK: rules
// the repository follows from a level above may be saved as its own (see
// saveRulesEdit).
func (s *Server) customizeSave(w http.ResponseWriter, r *http.Request, repo string, f *mergeForm, lines []editLine, def mergerule.Outcome, missing, open string, ownOK bool) {
	show := func(code int, edit func(*customizeView)) {
		v := s.customizeShow(r, repo, f, lines, def, open)
		edit(v)
		w.WriteHeader(code)
		s.renderCustomize(w, r, repo, v)
	}
	if missing != "" {
		show(http.StatusUnprocessableEntity, func(v *customizeView) { v.Problem = "Nothing was saved. " + missing })
		return
	}
	if err := editedPolicy(lines, def, f.Policy).Validate(); err != nil {
		show(http.StatusUnprocessableEntity, func(v *customizeView) { v.Problem = "Nothing was saved. " + err.Error() })
		return
	}
	by := s.user(r)
	res, err := s.saveRulesEdit(r.Context(), s.heldByOf(r), repo, f.hold, by, r.PostFormValue("v"), false, ownOK, postedConfirm(r), draggedOf(lines),
		func(cur mergerule.Policy) mergerule.Policy { return editedPolicy(lines, def, cur) })
	switch {
	case err != nil:
		code, msg, held := heldRefused(err, http.StatusUnprocessableEntity)
		if !held {
			msg = "Nothing was saved. " + msg
		}
		show(code, func(v *customizeView) { v.Problem = msg })
		return
	case res.unread != nil:
		show(http.StatusServiceUnavailable, func(v *customizeView) { v.Problem = "Nothing was saved: " + res.unread.Error() })
		return
	case res.refusal != nil:
		show(res.refusal.code, func(v *customizeView) { v.Problem = res.refusal.detail })
		return
	case res.follows:
		show(http.StatusConflict, func(v *customizeView) {
			v.Problem, v.OwnSave = followsRefused(repo, f.hold, "Save"), true
		})
		return
	case res.stale:
		// Everything typed and picked stays, shown against the rules as
		// they are now, which are listed beside it (#1790): a Save then
		// saves it over them, through the same checks ("Looser:" first).
		g, _, _, _ := s.customizeStart(r, repo, true)
		lines = keepFixedTests(lines, g.Policy, g.CanEdit)
		v := s.customizeShow(r, repo, g, lines, def, open)
		v.Stale, v.SavedNow = true, savedNowRows(repo, g.Policy)
		w.WriteHeader(http.StatusConflict)
		s.renderCustomize(w, r, repo, v)
		return
	case len(res.looser) > 0:
		show(http.StatusConflict, func(v *customizeView) { v.Looser, v.Confirm = res.looser, looserKey(res.looser) })
		return
	}
	to := repoPath(repo) + "/merging/rules?saved=1"
	if res.unchanged {
		to += "&unchanged=1"
	} else {
		s.rulesSaved(repo, by, res.saved, "customize")
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// rulesSave is what saveRulesEdit did.
type rulesSave struct {
	// looser are the "Looser:" lines the save waits for a confirmation of
	// (nothing saved); stale: the rules changed since sent was read
	// (nothing saved); unchanged: the edit changed nothing in force;
	// follows: the repository follows rules from a level above and the
	// caller didn't say they may become its own (nothing saved, #5860).
	looser                    []string
	stale, unchanged, follows bool
	// saved are the changes saved.
	saved []mergerule.Change
	// refusal: a level above refused it (nothing saved).
	refusal *levelProblem
	// unread: the rules above the repository's own couldn't be read
	// (nothing saved; say "Nothing was saved: " and it, 503).
	unread error
}

// saveRulesEdit saves repo's own merge rules as edit makes them of the
// rules in force (cur), through Customize's checks: the version sent
// (rulesVersion; anyVersion skips it, for an edit made on cur as it is
// now and checked like any other), the levels above (hold), and never looser
// without confirm matching its "Looser:" lines. dragged are the lines moved
// by hand (looserChanges). The brake and the switches stay as saved. A
// repository with no rules of its own follows those of a level above;
// saving makes them its own, so it stops following that level's later
// changes: only with ownOK (the person was told so first), else follows
// and nothing saved (#5860). The error is the save's (heldRefused words
// it); edit's validation errors come back as it.
func (s *Server) saveRulesEdit(ctx context.Context, held heldBy, repo string, hold mergeHold, by, sent string, anyVersion, ownOK bool, confirm string, dragged []int, edit func(cur mergerule.Policy) mergerule.Policy) (rulesSave, error) {
	at := s.Now().UTC()
	// The rules a repository without its own follows: the server's, or
	// once levels are read, those in force from the levels above, as the
	// page showed them (mergeFormFor) and the answers' save compares.
	base, err := s.rulesBase(ctx, repo)
	if err != nil {
		return rulesSave{unread: err}, nil
	}
	var (
		res     rulesSave
		invalid error
	)
	_, _, err = s.updateHeld(ctx, held, repo, func(st *settings.Settings) {
		res, invalid = rulesSave{}, nil
		cur := st.Apply(base).Merge
		if !anyVersion && sent != rulesVersion(cur, st.Merge != nil) {
			res.stale = true
			return
		}
		save := edit(cur)
		if invalid = save.Validate(); invalid != nil {
			return // nothing saved
		}
		// The brake, merge.approval_carries_over and merge.queue as saved
		// (unset stays unset, inherited), never cur's.
		save = save.WithBrake(st.Merge).WithSwitches(st.Merge)
		save.Queue = savedQueue(st.Merge)
		trial := *st
		trial.Merge = &save
		next := trial.Apply(base).Merge
		// The marker is compared as it is: a copy switched to it is a
		// change, saved (#2919).
		if sameListSets(cur, next) {
			res.unchanged = true
			return
		}
		// The levels above (#5087): a lock refuses, and so do rules that
		// read back as the three questions with a looser answer than an
		// "only stricter" level's; other hand-written rules save, and the
		// page then says where that level's rules decide.
		if _, res.refusal = hold.check(s, save); res.refusal != nil {
			return // nothing saved
		}
		if st.Merge == nil && !ownOK {
			res.follows = true
			return // nothing saved: it would stop following silently
		}
		var changes []mergerule.Change
		if changes, res.looser, invalid = looserChanges(cur, next, dragged...); invalid != nil {
			return // nothing saved
		}
		if len(res.looser) > 0 && confirm != looserKey(res.looser) {
			return // never looser without "Looser:" first
		}
		res.looser, res.saved = nil, changes
		st.Merge, st.UpdatedBy, st.UpdatedAt = &save, by, at
	})
	if err == nil {
		err = invalid
	}
	return res, err
}

// rulesAbove is where the merge rules of a repository with none of its own
// come from (#5860): a save of them on its pages makes them its own, so it
// stops following that level's later changes.
type rulesAbove struct {
	// Place is "organization acme", "project Mobile app" or "this server".
	Place string
	// Link is that level's Rules tab, "" for the server (it has no page).
	Link string
}

// rulesAboveOf is where h says repo's rules come from; nil when the levels
// can't be read (a save is refused then anyway).
func rulesAboveOf(repo string, h mergeHold) *rulesAbove {
	if h.unread {
		return nil
	}
	switch h.from.Kind {
	case levels.Org, levels.Group:
		return &rulesAbove{Place: markerPlace(h.from), Link: markerLinkOn(repo, h.from, orgTabRules)}
	}
	return &rulesAbove{Place: "this server"}
}

// Text says, before Add them saves, what saving the rules here does.
func (a *rulesAbove) Text() string {
	t := "Your rules come from " + a.Place + ". Adding them here saves the rules as this repository's own, so later changes to " + a.Place + "'s rules no longer reach it."
	if a.Link != "" {
		t += " An admin of " + a.Place + " can add them there instead, for every repository that follows it."
	}
	return t
}

// followsRefused is the answer to an Add them that didn't say the rules
// become the repository's own while they come from a level above; button
// is what to press then to go ahead.
func followsRefused(repo string, h mergeHold, button string) string {
	again := "Nothing was saved. Press " + button + " if you still want this repository to have rules of its own."
	if a := rulesAboveOf(repo, h); a != nil {
		return a.Text() + " " + again
	}
	return again
}

// rulesSaved is what follows a save of repo's merge rules by by (from: the
// page that saved them): decisions made under the rules before are
// forgotten, the open pull requests are checked again, and the changes are
// logged.
func (s *Server) rulesSaved(repo, by string, saved []mergerule.Change, from string) {
	s.forgetMerge(repo)
	s.forgetRulesFacts(repo) // read under the rules before
	s.queueRepoChecks(repo)  // open pull requests may change verdict
	for _, c := range saved {
		s.Log.Info("merge rules change", "repo", repo, "by", by, "change", c.Text)
	}
	s.Log.Info("merge rules saved", "repo", repo, "by", by, "from", from)
}

// sameListSets is sameRules with each line's file and label lists compared
// as sets, ignoring case and order: the page may send a line's patterns
// back in another order.
func sameListSets(a, b mergerule.Policy) bool {
	return sameRules(listsSorted(a), listsSorted(b))
}

// listsSorted is p with each line's lists folded to lower case, sorted
// and without repeats. p is not changed.
func listsSorted(p mergerule.Policy) mergerule.Policy {
	set := func(list []string) []string {
		if len(list) == 0 {
			return nil
		}
		out := make([]string, len(list))
		for i, g := range list {
			out[i] = strings.ToLower(g)
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	p.Rules = slices.Clone(p.Rules)
	for i := range p.Rules {
		c := &p.Rules[i].When
		c.Touches, c.OnlyIn, c.Labels = set(c.Touches), set(c.OnlyIn), set(c.Labels)
	}
	return p
}

// customizeCount answers action count:<line>:<kind>: what the pattern typed
// in that line's picker box covers among the repository's kept files, as
// the box's line alone (the "typed-count" part). It reads nothing from the
// code host: not the files (keptRepoFiles), nor who may edit (canEdit's
// answer as held), so it can answer every pause in typing. It changes
// nothing.
func customizeCount(s *Server, w http.ResponseWriter, r *http.Request, repo, arg string) {
	n, kind, _ := strings.Cut(arg, ":")
	i, err := strconv.Atoi(n)
	if err != nil || i < 1 || i > mergerule.MaxRules || (kind != condTouches && kind != condOnly) {
		http.Error(w, "That box can't be counted. Reload the page.", http.StatusBadRequest)
		return
	}
	c := typedCount{ID: fmt.Sprintf("count-%d-%s", i, kind)}
	if s.canEdit(r.Context(), r, repo) {
		c.Text, c.Bad = typedCovers(keptRepoFiles(s, repo), r.PostFormValue(fmt.Sprintf("r%d_%s_typed", i, kind)))
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.pageTemplates("customize").ExecuteTemplate(w, "typed-count", c); err != nil {
		s.Log.Warn("customize: drawing a count", "err", err)
	}
}

// typedCount is the line under a picker's box: what the typed patterns
// cover now (Text), Bad when one covers no file.
type typedCount struct {
	ID, Text string
	Bad      bool
}

// typedCovers says what raw, typed in a files picker's box, covers among
// files: each pattern as it is saved (match.FolderPatterns), and the words a
// Save refuses it with when one covers no file.
func typedCovers(files panels.Files, raw string) (text string, bad bool) {
	pats := match.FolderPatterns(splitList(raw))
	if l := files.Uncovered(pats, nil); l != "" {
		return panels.NoFile(l), true
	}
	text, _ = files.Lines(pats)
	return text, false
}

// removedLine is the place of a line just removed (Remove): it keeps that
// place on the page, so the lines below don't slide under the pointer, and
// offers Put it back. Keep is the line, sent back with Put it back.
type removedLine struct {
	At         int // where it was, 1-based
	Text, Keep string
}

// removedKeep is a removed line as Put it back sends it.
type removedKeep struct {
	At   int            `json:"at"`
	Rule mergerule.Rule `json:"rule"`
	Has  []string       `json:"has"`
}

// removedOf is line l, the (i+1)th, as just removed.
func removedOf(l editLine, i int) *removedLine {
	b, err := json.Marshal(removedKeep{At: i, Rule: l.Rule, Has: l.Has})
	if err != nil {
		return nil
	}
	text := l.Rule.Name
	if text == "" {
		text = plainCond(l.Rule.When)
	}
	return &removedLine{At: i + 1, Text: text + ": " + ruleOutcomeText(l.Rule.Then), Keep: string(b)}
}

// restoredOf reads the line Put it back sends, and where it was (from 0).
// Only known kinds of conditions count; Save checks the rule as for any
// other line.
func restoredOf(sent string) (l editLine, at int, ok bool) {
	var k removedKeep
	if sent == "" || json.Unmarshal([]byte(sent), &k) != nil {
		return editLine{}, 0, false
	}
	for _, h := range k.Has {
		if slices.Contains(condKinds, h) && !slices.Contains(l.Has, h) {
			l.Has = append(l.Has, h)
		}
	}
	l.Rule = k.Rule
	return l, k.At, true
}

// savedNowRows are the rules p, as saved now, as rows: shown beside what a
// refused Save kept.
func savedNowRows(repo string, p mergerule.Policy) []uiRow {
	lines := ruleSentences(p, false)
	return append(ruleRows(repo, lines, true), ruleRows(repo, lines, false)...)
}
