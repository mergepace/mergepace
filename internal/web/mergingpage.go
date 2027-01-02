package web

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/github"
	landlabel "github.com/mergepace/mergepace/internal/landing"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/agentspage"
	"github.com/mergepace/mergepace/internal/web/merging"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Merging (docs/design/lean/README.md, "Pages"): how careful before a change
// joins main, and what when it goes wrong. This file reads the saved facts
// and draws the page and what its panels say beside their questions; what a
// row says is worked out in internal/web/merging. Its panels save as every
// panel does (panelsave.go); the rule lines have their own page
// (customize.go), opened from Folders with their own rule.

func mergingPath(repo string) string { return repoPath(repo) + merging.Page }

// mergingAt is Merging with panel id open.
func mergingAt(repo, id string) string {
	return mergingPath(repo) + "?open=" + url.QueryEscape(id)
}

// mergingView is the page.
type mergingView struct {
	Head ui.PageHead
	// Notes are said over the rows: rules kept in a file, settings that
	// can't be changed yet, a press that did nothing.
	Notes   []*uiNotice
	Differs *repoDiffers
	// Stop is what stopped merging, Undo the last save with its Undo, or
	// the question an undo asks first.
	Stop     *stopView
	Undo     *undoLine
	Sections []ui.Features
	// Refresh is asked for once by the page itself, while something it shows
	// waits for the code host's answer.
	Refresh string
	// Parts is where each #part of the old Rules page is now, for app.js.
	Parts string
}

func mergingRoutes(s *Server, mux *http.ServeMux) {
	mux.Handle("GET /r/{owner}/{name}/merging", s.ui(leanPage(s, drawMerging)))
	// The rule lines (customize.go), and the pages Rules had.
	mux.Handle("GET /r/{owner}/{name}/merging/rules", s.ui(s.customizePage))
	for _, old := range []string{"customize", "merge", "loaded"} {
		mux.Handle("GET /r/{owner}/{name}/rules/"+old, s.ui(rulesPartMoved(s, old)))
	}
}

// rulesMoved is where a link to Rules leads now.
func rulesMoved(r *http.Request, repo string) string {
	if to := knowledgeMoved(r, repo); to != "" { // house rules, documents, the checklist
		return to
	}
	q := r.URL.Query()
	if q.Get("away") == "1" {
		return awayOpenHref(repo)
	}
	switch q.Get("open") {
	case "recent":
		return changesAt(repo)
	case "digest":
		return settingsAt(repo, "told")
	}
	to := merging.Moved(q, func(id string) bool {
		f, ok := featurelist.ByID(id)
		return ok && f.Page == featurelist.Merging
	})
	if len(to.Query) == 0 {
		return repoPath(repo) + to.Path
	}
	return repoPath(repo) + to.Path + "?" + to.Query.Encode()
}

// rulesPartMoved leads the old address of a page under Rules to where it is.
func rulesPartMoved(s *Server, old string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		repo, ok := s.pathRepo(w, r)
		if !ok {
			return
		}
		to := mergingAt(repo, map[string]string{"customize": "folders", "merge": "level", "loaded": "eng"}[old])
		if q := r.URL.Query(); old == "customize" && (q.Has("saved") || q.Has("refreshed")) {
			to = repoPath(repo) + merging.Editor + "?" + q.Encode()
		} else if old == "merge" && len(q) > 0 {
			to = rulesMoved(r, repo) // what a pick there said
		}
		http.Redirect(w, r, to, http.StatusSeeOther)
	}
}

// drawMerging draws the page from what is saved. Only its one refresh
// (?refreshed=1) may wait a moment for the code host.
func drawMerging(s *Server, w http.ResponseWriter, r *http.Request, repo string, code int) {
	again := r.URL.Query().Get("refreshed") != ""
	look := r
	if !again {
		// At most a moment, while no role is kept: the panel isn't asked for
		// again, and an admin isn't told that only admins can resume merging.
		if stop := s.savedStop(repo); r.URL.Query().Get("open") != "" || stop != nil && stop.On() {
			rulesRoleReady(s, r, repo)
		}
		look = r.WithContext(withKeptHost(r.Context()))
	}
	ctx, cancel := context.WithTimeout(look.Context(), pageWait(heldSaveWait))
	defer cancel()
	look = look.WithContext(ctx)
	sp := panelSpot{repo: repo, base: repoPath(repo)}
	v := readPanelValues(ctx, s, look, sp)
	facts := mergingFacts(ctx, v)
	may := v.locked(ctx, look) == ""
	m := &mergingView{Parts: merging.PartLinks(repoPath(repo), map[string]string{"recent-changes": changesAt(repo), "digest": settingsAt(repo, "told")}), Head: ui.PageHead{Title: "Merging", Line: merging.Question}, Differs: s.repoDiffersOf(ctx, repo, rulesSettings()), Sections: mergingSections(v, facts)}
	if facts.Known {
		m.Stop = resumedView(r, repo, s.stopViewFor(repo, facts.Policy, may))
	}
	switch {
	case s.Settings == nil:
		m.Notes = append(m.Notes, &uiNotice{Text: merging.FileText, Action: &uiAction{Label: "Open the file", Href: mergingAt(repo, "eng")}})
	case v.problem != "":
		m.Notes = append(m.Notes, &uiNotice{Tone: toneWarn, Text: v.problem})
	case may && s.levelsGivenUp(ctx, repo):
		m.Notes = append(m.Notes, &uiNotice{Tone: toneWarn, Text: givenUpNote})
	}
	if facts.Known {
		saved, _ := withSavedTeam(s, look, repo)
		agents := agentsLook(s, saved, repo, "").AgentsPage
		if why := noReviewer(ctx, s, repo, agents); why != "" {
			act := &uiAction{Label: "Connect a reviewer", Href: addFor(repo, launcher.RoleReviewer)}
			if agents.Facts.Waits[launcher.RoleReviewer] {
				act = &uiAction{Label: "Open Connections", Href: agentsAt(repo, agentspage.Connections)}
			}
			m.Notes = append(m.Notes, &uiNotice{Tone: toneWarn, Text: why, Action: act})
		}
	}
	if res, ok := r.Context().Value(panelResultKey{}).(panels.Result); ok && r.URL.Query().Get("open") == "" && res.Problem != "" {
		m.Notes = append(m.Notes, &uiNotice{Tone: toneBad, Text: res.Problem})
	}
	if s.Settings != nil && r.Method == http.MethodGet {
		m.Undo = s.undoLineFor(ctx, look, repo, may)
	}
	if !again && (s.Auth != nil && !s.keptAccessKnown(r, repo) || s.checksOn() && facts.Enforce.Value == merging.EnforceOf("", true, "").Value || facts.AskWho || facts.Known && facts.Risky == 0 && s.pickerSource(repo) != nil) {
		q := r.URL.Query()
		q.Set("refreshed", "1")
		m.Refresh = mergingPath(repo) + "?" + q.Encode()
	}
	d := pageData{Title: "Merging in " + repo, Repo: repo, Tab: tabRules, Merging: m}
	w.Header().Set("Cache-Control", "no-store")
	if (again || r.Header.Get("HX-Target") == mergingBodyID) && s.renderHX(w, r, "merging", "merging-body", d) {
		return
	}
	if code != http.StatusOK {
		w.WriteHeader(code)
	}
	s.render(w, "merging", "layout.html", s.page(look, d))
}

// answerMerging answers a press in panel id of Merging, or with id "" one on
// the page itself, with what it left.
func answerMerging(s *Server, w http.ResponseWriter, r *http.Request, repo, id string, code int, res panels.Result) {
	at := mergingPath(repo)
	if id != "" {
		at = mergingAt(repo, id)
	}
	answerPage(s, w, r, repo, id, at, code, res, drawMerging)
}

// mergingFacts are what the rows say beside their features' own values, from
// what is kept, or read when ctx allows it.
func mergingFacts(ctx context.Context, v *panelValues) merging.Facts {
	s, repo := v.s, v.sp.repo
	f := merging.Facts{Enforce: merging.EnforceOf("", false, hostName)}
	if own := hostInfo(s.Router, repo); own != nil {
		f.Enforce = merging.EnforceAway(own.Title)
	} else if s.checksOn() {
		f.Enforce = merging.EnforceOf(s.requireState(ctx, repo), true, hostName)
		if s.checkRefused(repo) {
			f.Enforce = merging.CheckRefused(hostName)
		}
	}
	cfg, err := s.repoConfigSaved(ctx, repo)
	if settingsStop(err) || v.problem != "" && s.Settings != nil {
		return f
	}
	text := func(key string) string { return v.Codec().Text(key, v.Value(key).V) }
	f.Policy, f.Known, f.Merges = cfg.Merge, true, cfg.Merging.Enabled
	f.Updates = cfg.BranchUpdatesOn()
	if len(cfg.Merge.NeedsNoTests) > 0 {
		f.Unused = len(noTestsUnused(s.noTestsRisky(ctx, repo, cfg.Merge), cfg.Merge.NeedsNoTests))
	}
	ask, level := askOf(string(levels.Merge)), text(string(levels.Merge))
	if i := slices.IndexFunc(ask.Choices, func(c featurelist.Choice) bool { return c.Value == level }); i >= 0 {
		f.LevelLine = merging.LevelLine(ask.Choices[i].Line, f.Policy)
	}
	if text("merge.train") == config.TrainAuto {
		f.Train, _ = strconv.Atoi(text("merge.train_size"))
		f.TrainPause = s.trainPauseShown(ctx, repo)
	}
	f.Short, f.AskWho = shortLines(ctx, s, repo, f.Policy, f.LevelLine != "")
	// The panel's value is on by Mergepace's default too (#1918); only a
	// person's on can wait for a permission (no row asks for it because
	// of the default).
	f.OnMain = panels.On(text("ci.rerun_failed_on_main")) || panels.On(v.Value("ci.rerun_failed_on_main").Text)
	f.RerunWaits = s.rerunNotAllowed(repo, f.OnMain && !s.rerunDefaultShown(ctx, repo, config.RerunFailedOnMainKey))
	f.OnPulls = panels.On(v.kept("ci.rerun_stopped_on_pulls").Text) || panels.On(v.kept("ci.rerun_reported_flaky_on_pulls").Text)
	f.OnTasks = panels.On(v.kept("flaky.issues").Text)
	t, ok := (*pickerTree)(nil), false
	if keptHost(ctx) {
		if kept, has := s.trees().Cached(repo); has {
			t, ok = &pickerTree{kept.CutFolders(maxPickerFolders)}, true
		}
	} else {
		t, ok = s.cachedRiskyTree(ctx, repo)
	}
	if ok {
		f.Risky, f.AtLeast = s.riskyCount(repo, t, s.policyWithFound(ctx, repo, f.Policy))
	}
	return f
}

// linesInForce are p's lines, the rules in force in repo, each saying when it
// can't be met or read now and what fixes it (merge_sentences.go). nobody:
// nobody but whoever opens a pull request can approve here. version goes with
// the action that asks for 2 reviewer agents.
func linesInForce(ctx context.Context, s *Server, repo string, p mergerule.Policy, nobody, canEdit bool, version string) []ruleSentence {
	lines := ruleSentences(p, nobody)
	if nobody {
		if solo, ok := s.soloLines(ctx, repo, p); ok {
			lines = solo
		}
	}
	markUnreadable(lines, p, canEdit && !mergerule.TestsLineFirst(p))
	s.markRiskyReviewers(ctx, repo, lines, p, canEdit, version)
	s.markReviewersShort(ctx, repo, lines)
	return lines
}

// nobodyElse: nobody but whoever opens a pull request can approve one here.
// known is false while that isn't kept, or can't be read.
func nobodyElse(ctx context.Context, s *Server, repo string, p mergerule.Policy) (nobody, known bool) {
	n, ok := s.approversForRules(ctx, repo, p.Reviewers)
	return ok && n == 0, ok
}

// aloneSave is what to say before rules are saved that need a person for every
// change, where nobody but whoever opens one can approve it.
type aloneSave struct {
	// Line is asked before the save, with Fix, the way out; "" asks nothing.
	Line string
	Fix  *ui.Action
	// Note is said after it: who can approve can't be read.
	Note string
}

// aloneIn is aloneSave for repo and the rules next. Rules there that already
// need a person for everything ask nothing, unless always.
func aloneIn(ctx context.Context, s *Server, repo string, next mergerule.Policy, always bool) aloneSave {
	if !merging.NeedsPeople(next) {
		return aloneSave{}
	}
	now, err := s.policyChecked(ctx, repo)
	if settingsStop(err) {
		return aloneSave{Note: merging.WhoUnread(hostName)}
	}
	if merging.NeedsPeople(now) && !always {
		return aloneSave{}
	}
	switch nobody, known := nobodyElse(ctx, s, repo, now); {
	case !known:
		return aloneSave{Note: merging.WhoUnread(hostName)}
	case nobody:
		return aloneSave{Line: merging.NobodyElse(next), Fix: addSomeone(s, repo)}
	}
	return aloneSave{}
}

// aloneLive is how many of a workspace's repositories aloneBelow asks the code
// host about; the others count with what is kept.
const aloneLive = 10

// aloneBelow is aloneSave for a workspace's rules next: the repositories that
// follow them, of those the person can see.
func aloneBelow(ctx context.Context, s *Server, r *http.Request, c *levelCall, next mergerule.Policy) aloneSave {
	if !merging.NeedsPeople(next) {
		return aloneSave{}
	}
	var alone, unread []string
	for i, repo := range s.orgPageRepos(ctx, r, c) {
		look := ctx
		if i >= aloneLive {
			look = withKeptHost(ctx)
		}
		lv, err := s.readLevels(look, repo, s.readRepoID(look, repo))
		if err != nil || lv == nil || lv.eff.Get(levels.Merge).From.Kind == levels.Repo {
			continue // not in use yet, or with rules of its own
		}
		switch a := aloneIn(look, s, repo, next, false); {
		case a.Line != "":
			alone = append(alone, repo)
		case a.Note != "":
			unread = append(unread, repo)
		}
	}
	var out aloneSave
	if len(alone) > 0 {
		out.Line, out.Fix = merging.NobodyElse(next, alone...), addSomeone(s, alone[0])
	}
	if len(unread) > 0 {
		out.Note = merging.WhoUnread(hostName, unread...)
	}
	return out
}

// aloneLevel is aloneSave for change, a change of the merge rules at c's level.
func aloneLevel(ctx context.Context, s *Server, r *http.Request, c *levelCall, change store.Change, always bool) aloneSave {
	d, _ := levels.Lookup(levels.Merge)
	after, ok := chainWith(c, d, change)
	server, _ := s.serverLevel()
	eff, err := levels.Resolve(after, server)
	if !ok || err != nil {
		return aloneSave{}
	}
	next, _ := eff.Get(levels.Merge).Value.(mergerule.Policy)
	if c.ref.Kind == levels.Repo {
		return aloneIn(ctx, s, c.repo, next, always)
	}
	return aloneBelow(ctx, s, r, c, next)
}

// addSomeone leads to where a person gets access to repo.
func addSomeone(s *Server, repo string) *ui.Action {
	return &ui.Action{Label: "Add someone", Aria: "Add someone to " + repo + " on " + hostName, Href: s.hostPage(codehost.PageAccess, repo, s.repoURL(repo)), Primary: true}
}

// shortLines are the rows whose rules can't be met or read now; ask is true
// when that waits for who can approve, which only the code host knows.
func shortLines(ctx context.Context, s *Server, repo string, p mergerule.Policy, ready bool) (short map[string]string, ask bool) {
	nobody, known := nobodyElse(ctx, s, repo, p)
	var lines []merging.Line
	for _, l := range linesInForce(ctx, s, repo, p, nobody, false, "") {
		lines = append(lines, merging.Line{Name: l.name, CantMeet: l.CantMeet, Unreadable: l.Unreadable != ""})
		ask = ask || !known && l.then.Kind == mergerule.People
	}
	return merging.ShortOf(lines, ready), ask && s.pickerSource(repo) != nil
}

// mergingSections are the page's sections, each a card of rows that open a
// panel.
func mergingSections(v *panelValues, facts merging.Facts) (out []ui.Features) {
	for _, sec := range featurelist.Sections(featurelist.Merging) {
		sec.Features = slices.DeleteFunc(slices.Clone(sec.Features), func(f featurelist.Feature) bool { return !panelOffered(v.ctx, v.s, v.sp, f) })
		card := panels.Rows(sec, v, v.sp.at(sec.Features[0]))
		for i, f := range sec.Features {
			facts.Show(f.ID, &card.Rows[i])
		}
		out = append(out, card)
	}
	return out
}

// noTestsOffered: "Needs no tests" does something only where the server's own
// minimum, when it has one, allows folders. A list that is there always shows. Pages, Find and the check
// ask, so it reads what is kept and never waits for the code host: while that
// can't tell, it is offered.
func noTestsOffered(ctx context.Context, s *Server, sp panelSpot) bool {
	floor, _, ok := s.Config.Lock.MergeFloor(s.Config.Merge)
	if !ok || len(floor.NeedsNoTests) > 0 {
		return true
	}
	if sp.repo == "" {
		return false
	}
	cfg, err := s.repoConfigSaved(keptIDsOnly(ctx), sp.repo)
	return settingsStop(err) || len(cfg.Merge.NeedsNoTests) > 0
}

// mergingPanel adds to p, f's panel, what isn't one of its questions.
func mergingPanel(ctx context.Context, s *Server, r *http.Request, f featurelist.Feature, v *panelValues, p *ui.Panel) {
	repo := v.sp.repo
	kept := withKeptHost(ctx)
	look, live := kept, r.URL.Query().Has(liveField)
	if live { // the panel's own second look (panelLive)
		look = ctx
	}
	facts := mergingFacts(look, v)
	facts.Show(f.ID, p.Row)
	switch mergingSays(kept, s, r, f.ID, v, facts, p); f.ID {
	case "who":
		if p.Row.Value == "Agents" {
			p.Cost = "Mergepace doesn't press the button here. Agents merge what the rules allow."
		}
	case "folders":
		p.Locked = v.locked(ctx, r)
		nobody, _ := nobodyElse(kept, s, repo, facts.Policy)
		p.Rows = inForceRows(repo, linesInForce(kept, s, repo, facts.Policy, nobody, p.Locked == "", ""), testsGuard(facts.Policy))
		if floor, _, ok := s.Config.Lock.MergeFloor(s.Config.Merge); ok && testsGuard(floor) {
			if !testsGuard(facts.Policy) {
				p.Rows = slices.Insert(p.Rows, 0, inForceRows(repo, nil, true)...)
			}
			p.Rows[0].Line = "Fixed on this server."
		}
		p.Cost = "The first rule that fits a change decides."
		p.Save = &ui.Action{Label: "Change the rules", Href: repoPath(repo) + merging.Editor}
		if p.Locked != "" {
			p.Save = nil
		}
	case "risky", "z_found":
		p.RowsLast = true
		now, has := s.trees().KeptFound(repo)
		if live {
			now, has = s.foundNow(ctx, repo), true
		}
		files := v.Codec().Files
		if f.ID == "risky" {
			saved, _ := v.Value(string(levels.RiskyFiles)).V.([]string)
			says, rows := merging.RiskyList(saved, files)
			p.Rows = append(p.Rows, rows...)
			if n := facts.RiskyCount(); n != "" {
				addCost(p, n+" here now.")
			}
			addCost(p, says)
		}
		p.Rows = append(p.Rows, merging.FoundRows(now.Lists.Risky, files, foundShown, f.ID == "risky")...)
		if has {
			addCost(p, foundUnread(now))
		}
		if !live && s.pickerSource(repo) != nil && (!has || s.Now().Sub(now.ReadAt) > foundOld || f.ID == "risky" && facts.Known && facts.Risky == 0) {
			panelLive(s, r, v.sp.at(f).Panel(f.ID), p)
		}
	case "notests":
		p.Cost = "Changes only in these folders may merge when no tests ran on them within 15 minutes of the last push. Every other rule still applies, and a change to a risky file always needs tests."
		if floor, _, ok := s.Config.Lock.MergeFloor(s.Config.Merge); ok && len(floor.NeedsNoTests) > 0 {
			p.Cost += " This server's minimum allows only these folders: " + noTestsTitles(floor.NeedsNoTests) + "."
		} else if ok {
			p.Cost = "This server's minimum lets no folder merge without tests, so this list changes nothing until whoever runs the server adds folders there."
		}
		for _, x := range noTestsUnused(s.noTestsRisky(look, repo, facts.Policy), facts.Policy.NeedsNoTests) {
			p.Rows = append(p.Rows, ui.Row{Title: x.Title, Line: x.Unused})
		}
	case "z_land":
		landPanel(kept, s, v, facts, p)
	case "enforce":
		enforcePanel(s, r, repo, facts.Enforce, v.locked(ctx, r), p)
		if s.checksOn() && facts.Enforce.Value == merging.EnforceOf("", true, "").Value && !live {
			panelLive(s, r, v.sp.at(f).Panel(f.ID), p)
		}
	case "flaky":
		if !flakyTasksOffered(kept, s, repo) {
			addCost(p, "A task for each one works only while "+hostName+" issues are a place tasks come from.")
		}
	case "z_ts":
		if len(p.Fields) > 0 && p.Locked == "" {
			p.Fields[0].Value = merging.WithStatus(p.Fields[0].Value, r.URL.Query())
		}
	case "eng":
		filePanel(ctx, s, repo, p)
		if _, has := s.trees().KeptFound(repo); !has && !panelWaits(r) {
			panelLive(s, r, v.sp.at(f).Panel(f.ID), p)
		} else {
			rulesInUse(firstLook(ctx, r), s, repo, p)
		}
		if s.Settings != nil && !s.SettingsKept {
			addCost(p, "This server has no database, so what is saved lasts until it restarts.")
		}
	}
}

// addCost says one thing more in the panel's hint.
func addCost(p *ui.Panel, text string) { p.Cost = strings.TrimSpace(p.Cost + " " + text) }

// mergingSays puts in panel id of Merging what stands in the way of its
// value, or what it depends on, from what is saved: a rule nobody can meet, a
// permission that is missing, changes that aren't tested together just now.
func mergingSays(ctx context.Context, s *Server, r *http.Request, id string, v *panelValues, facts merging.Facts, p *ui.Panel) {
	repo := v.sp.repo
	addReviewer := &ui.Action{Label: "Add a reviewer account", Href: reviewersFixHref(repo)}
	switch id {
	case "level", "risky":
		if !facts.Known {
			return
		}
		nobody, _ := nobodyElse(ctx, s, repo, facts.Policy)
		if id == "level" && nobody {
			p.Cost, p.Second = noApproversText(""), addReviewer
		}
		for _, l := range linesInForce(ctx, s, repo, facts.Policy, nobody, v.locked(ctx, r) == "", "") {
			risky := l.name == mergerule.LineRisky
			if risky != (id == "risky") || l.name == mergerule.LineAlerts {
				continue
			}
			if risky && l.Note != "" {
				addCost(p, l.Note)
				if l.Action != nil && l.Action.Href != "" {
					p.Second = addReviewer
				}
			}
			if l.CantMeet {
				addCost(p, cantMeetWhy(l))
				p.Second = addReviewer
			}
		}
	case "speed", "z_train":
		if facts.TrainPause != "" {
			addCost(p, "Testing changes together is paused. "+facts.TrainPause)
		}
	case "flaky":
		if facts.RerunWaits {
			addCost(p, "Running main's tests again waits for a permission: "+hostName+" said no the last time. The app needs Actions: Read and write.")
			p.Second = &ui.Action{Label: "See how to grant it", Href: setupAt(repo)}
		}
	case "conflict":
		addCost(p, "Each fix by a builder is one more start. Mergepace updates a change itself only when nothing conflicts, once for each push, and the tests run again. That needs the app's write access to contents on "+hostName+". Without it, a builder does it.")
	case "z_trusted":
		var seen []string
		trusted := strings.Fields(v.Codec().Text(string(levels.Reviewers), v.Value(string(levels.Reviewers)).V)) // as the panel shows them
		for _, x := range s.reviewerPicksFor(repo, trusted) {
			if !x.Saved {
				seen = append(seen, x.Login)
			}
		}
		if len(seen) > 0 {
			addCost(p, "Reviewed here in the last 30 days: "+strings.Join(seen, ", ")+".")
		}
	case "z_det":
		addCost(p, serverAgentsText(v.base))
	case "z_bn", "z_bt":
		text := func(key levels.Setting) string { return v.Codec().Text(string(key), v.Value(string(key)).V) }
		b := &branchView{Pattern: text(levels.BranchName), Types: text(levels.BranchTypes), ServerPattern: config.BranchNameOrDefault(v.base.Agents.BranchName)}
		if s.branchExample(asSaveAnswer(r), repo, b, v.base); b.Example != "" {
			addCost(p, "An example: "+strings.TrimSpace(b.Example+" "+b.ExampleFor)+".")
		}
	}
}

// cantMeetWhy says why nobody can give what l asks.
func cantMeetWhy(l ruleSentence) string {
	if n := l.then.ReviewersNeeded(); n > 1 {
		return "It can't be met now: your agents can give 1 review that counts here. With " + strconv.Itoa(n) + ", these changes wait for a person."
	}
	return "It can't be met now: it needs a person, and nobody else can approve here."
}

// foundUnread says when the found files may not be all of them.
func foundUnread(now codehost.FoundNow) string {
	switch {
	case now.CantLoad:
		return "The list Mergepace saved can't be read just now, so more files than shown may count as risky."
	case now.CantRead && now.Saved && !now.ReadAt.IsZero():
		return "Your repository can't be read just now, so this is what was found on " + now.ReadAt.UTC().Format("2 Jan 2006") + "."
	case now.CantRead:
		return "Your repository can't be read just now, so only the list above is used."
	}
	return ""
}

// liveField in a panel's address asks the code host for what isn't kept.
const liveField = "live"

// secondLook reports whether r is a panel's own second look (panelLive), or a
// press, which asks the code host anyway: those may wait for it.
func secondLook(r *http.Request) bool {
	return r.Method != http.MethodGet && r.Method != http.MethodHead || r.URL.Query().Has(liveField)
}

// firstLook is ctx for what a panel reads: kept answers only, but on its
// second look.
func firstLook(ctx context.Context, r *http.Request) context.Context {
	if secondLook(r) {
		return ctx
	}
	return withKeptHost(ctx)
}

// panelWaits reports whether a panel may wait a moment for the code host: a
// page does so behind its frame (soon), a panel asked for alone only on its
// second look.
func panelWaits(r *http.Request) bool { return !isHX(r) || secondLook(r) }

// panelLive has the panel at address panel ask once more, for what only the
// code host knows: the panel itself never waits for it. A panel that answers
// a press keeps what it says.
func panelLive(s *Server, r *http.Request, panel string, p *ui.Panel) {
	if p.Problem != "" || p.Saved != nil || p.Looser != nil || r.URL.Query().Has(liveField) {
		return
	}
	q := r.URL.Query()
	q.Del("open")
	q.Set(liveField, "1")
	ask, _ := s.partial("merging", "panel-live", map[string]string{"Get": panel + "?" + q.Encode(), "Form": p.ID + "-panel-form"})
	p.Body = ask + p.Body
}

// foundOld is how old the found files may be before their panel asks the code
// host again, so it can say when they can't be read any more.
const foundOld = 24 * time.Hour

// foundShown bounds the found files a panel lists.
const foundShown = 50

// inForceRows are the rules in force, in order, each with what it asks.
func inForceRows(repo string, lines []ruleSentence, guard bool) (out []ui.Row) {
	if guard {
		out = append(out, ui.Row{Title: "Tests fail or haven't run", Value: "Nothing merges"})
	}
	for _, l := range lines {
		row := ui.Row{Title: lineName(l.Title), Value: l.Pill, Line: l.Note}
		if l.Unreadable != "" {
			row.Note = &uiNotice{Tone: toneWarn, Text: "This can't be read: " + l.Unreadable + ". Until it is fixed, nothing it decides merges."}
		} else if l.CantMeet {
			row.Note = &uiNotice{Tone: toneWarn, Text: cantMeetWhy(l)}
		}
		// What saves on its own is in the panel of that value.
		if fix := l.row(repo).Action; fix != nil && fix.Href != "" {
			row.Action = fix
		}
		out = append(out, row)
	}
	return out
}

// lineName is a rule line's name in plain words.
func lineName(name string) string {
	if name == mergerule.LineOutside {
		return "Files its task doesn't name"
	}
	return name
}

// enforcePanel says whether the code host refuses a merge the rules don't
// allow, and asks it to. locked says why the person can't.
func enforcePanel(s *Server, r *http.Request, repo string, now merging.Enforce, locked string, p *ui.Panel) {
	p.Now, p.Locked = now.Value, locked
	if p.Cost = now.Line; now.Value == "On" {
		p.Cost = "Direct pushes to main are refused too. If Mergepace is down, merges wait, unless admins may merge by hand. To undo it, delete the ruleset \"" + CheckName + "\" there: Settings → Rules → Rulesets."
	}
	if r.URL.Query().Get("required") == "1" && now.Value == "On" {
		p.Note = "Done. " + hostName + " now refuses any merge these rules don't allow."
		if r.URL.Query().Get("bypass") == "1" {
			p.Note += " Admins can still merge by hand if Mergepace is down."
		}
	}
	if mode, known := s.modeShown(r.Context(), repo); known && mode == settings.ModeWatch {
		p.Cost = strings.TrimSpace(p.Cost + " Mergepace is only watching: this check holds no merge until you let it work.")
	}
	if now.Refused { // requiring it now would hold every merge
		p.Second = &ui.Action{Label: "Check it again in Setup", Href: setupAt(repo) + "#setup-" + setupcheck.KeyPostCheck}
		return
	}
	if own := hostInfo(s.Router, repo); own != nil { // Mergepace can't ask this host for it: a person does
		if own.RequireCheck != "" {
			p.Texts = []ui.PanelText{{Title: "How to turn it on", Text: own.RequireCheck}}
		}
		if h, ok := s.hostFor(repo).(codehost.Pages); ok {
			if l, ok := h.PageLink(codehost.PageRepo, repo); ok {
				p.Second = &ui.Action{Label: l.Text + " ↗", Href: l.URL}
			}
		}
		return
	}
	link := &ui.Action{Label: "Open the rules on " + hostName + " ↗", Href: s.hostPage(codehost.PageRules, repo, s.repoURL(repo))}
	if !s.checksOn() {
		return
	}
	if now.Value != "On" && now.Value != "Not offered" {
		p.Texts = []ui.PanelText{{Title: "Or do it on " + hostName + " yourself", Folded: true, Text: merging.EnforceSteps(hostName, CheckName)}}
	}
	if p.Second = link; now.Value == "On" || now.Value == "Not offered" || s.Auth == nil || locked != "" {
		return
	}
	line := setupcheck.AdminBypassLooser()
	p.Fields = []ui.PanelField{{Name: "admin_bypass", Label: "If Mergepace is down", Multi: true, Hint: line + " " + merging.BypassNarrows, Options: []ui.PanelOption{{Value: "1", Text: "Let admins merge by hand"}}}}
	p.Save = &ui.Action{Label: "Require Mergepace's check", Post: repoPath(repo) + "/settings/merge/require", Fields: []ui.Field{{Name: "confirm", Value: looserKey([]string{line})}}}
}

// flakyTasksOffered: a task for a test that fails at random is an issue, so
// it needs the code host's issues as a place tasks come from.
func flakyTasksOffered(ctx context.Context, s *Server, repo string) bool {
	cfg, err := s.repoConfigSaved(ctx, repo)
	return err == nil && s.flakyIssuesOn() && cfg.SourceOn(config.SourceGitHub)
}

// flakyTasksOn: the repository's own settings file, or its saved choice, has
// Mergepace open an issue for each test that fails at random. Anything that
// can't be read counts as off (fail closed: it writes).
func flakyTasksOn(ctx context.Context, s *Server, repo string, fresh time.Duration) bool {
	if s.repoAlertsFor(ctx, repo, fresh).FlakyIssues {
		return true
	}
	cfg, err := s.repoConfigSaved(ctx, repo)
	return err == nil && cfg.Flaky.Saved
}

// switchValue is one of the choices that write to the repository
// (merging.Switches): the repository's own saved one, or the settings file
// that turns it on, where it is then changed. ok is false for another key.
func (v *panelValues) switchValue(key string) (panels.Value, bool) {
	a, kept := v.s.statusIssue.getAlerts(v.sp.repo)
	saved, server, file, byDefault := false, false, false, false
	switch key {
	case "merging.land":
		return v.landValue(), true
	case config.RerunStoppedOnPullsKey:
		saved, server, file = bool(v.st.RerunStopped), v.base.CI.RerunStoppedOnPulls, a.RerunStoppedOnPulls
		byDefault = !saved && !server && !file && v.s.rerunDefaultShown(v.ctx, v.sp.repo, key)
	case config.RerunReportedFlakyOnPullsKey:
		saved, server, file = bool(v.st.RerunFlaky), v.base.CI.RerunReportedFlakyOnPulls, a.RerunReportedFlakyOnPulls
		byDefault = !saved && !server && !file && v.s.rerunDefaultShown(v.ctx, v.sp.repo, key)
	case "flaky.issues":
		saved, file = bool(v.st.FlakyIssues), a.FlakyIssues
	case "handoff.open_pull_request":
		saved, server, file = bool(v.st.OpenPulls), v.base.Handoff.OpenPullRequest, a.Router.HandoffOpen
		byDefault = v.handoffDefaultShown(a, kept)
	default:
		return panels.Value{}, false
	}
	out := panels.Value{Text: onOffValue(saved || byDefault), Version: shortHash(onOffValue(saved || byDefault)), Changed: saved}
	switch {
	case server:
		out.Text, out.Locked = "on", "This server's settings file turns it on. Whoever runs the server changes it there."
	case file:
		out.Text, out.Locked = "on", "The repository's settings file turns it on. Change it there."
	case key == "flaky.issues" && !saved && !flakyTasksOffered(v.ctx, v.s, v.sp.repo):
		out.Locked = "It needs " + hostName + " issues as a place tasks come from. Turn that on in Work first."
	}
	return out, true
}

// handoffDefaultShown reports whether handoff.open_pull_request is on here
// only by Mergepace's default (#1917), from what is saved: the repository's
// settings, its own file as last read (a, when kept), the mode as the pages
// read it and the notice. Nothing the page can't read counts as on.
func (v *panelValues) handoffDefaultShown(a repoAlerts, kept bool) bool {
	f := handoffFacts{cfg: a.Router.Apply(v.st.Apply(v.base)), offHere: bool(v.st.OpenPullsOff), fileRead: kept || v.s.RepoFiles == nil}
	f.mode, f.modeKnown = v.s.modeShown(v.ctx, v.sp.repo)
	on, byDefault, err := handoffComing(v.ctx, v.s, v.sp.repo, f)
	return err == nil && on && byDefault
}

// landValue is whether pull requests with no task may land here by their label
// (merging.land_label, #1564): the repository's own choice over the server's,
// or why it can't change here.
func (v *panelValues) landValue() panels.Value {
	cfg := v.st.Apply(v.base)
	h := v.s.mergeHoldOf(v.ctx, v.sp.repo)
	_, elsewhere, _ := actsElsewhere(v.s, v.sp.repo)
	out := panels.Value{Changed: v.st.LandLabel != nil, Text: onOffValue(!elsewhere && h.landLabel(cfg.Merging.LandLabel, v.base.Merging.LandLabel) != "")}
	switch {
	case elsewhere:
		out.Locked = "It works for repositories on " + hostName + " only, for now."
	case h.unread || h.lock != nil || h.stricter:
		out.Locked = "The merge rules are locked above this repository, or can't be read just now, so this can't change here."
	}
	out.Version = shortHash(out.Text)
	return out
}

// landPanel adds to the switch that lands pull requests with no task the line
// for agents, and why nothing would merge now, with where that changes.
func landPanel(ctx context.Context, s *Server, v *panelValues, facts merging.Facts, p *ui.Panel) {
	repo := v.sp.repo
	label := cmp.Or(v.st.Apply(v.base).Merging.LandLabel, v.base.Merging.LandLabel, landlabel.Label)
	p.Cost = "The label counts when someone with write access, or an agent you listed, puts it on. Tests, reviews and pauses hold these pull requests like any other."
	line, _ := s.partial("merging", "land-line", landlabel.AgentLine(label))
	p.Body += line
	change := func(id, name, value, why string) {
		at := v.sp.at(featurelist.Feature{Page: featurelist.Merging})
		p.Rows = append(p.Rows, ui.Row{Title: name, Value: value, Note: &uiNotice{Tone: toneWarn, Text: why},
			Action: &ui.Action{Label: "Change it", Aria: "Change " + name, Href: at.Open(id), Get: at.Panel(id), Target: "#panel"}})
	}
	switch mode, known := s.modeShown(ctx, repo); {
	case !known:
	case mode == settings.ModeWatch:
		change("who", "Who merges", "Nobody, only watch", "Mergepace only watches here, so nothing lands until you pick Mergepace.")
	case mode != settings.ModeFull:
		change("who", "Who merges", "People", "People merge here, so nothing lands until you pick Mergepace.")
	case facts.Known && !facts.Merges:
		change("z_merges", "Mergepace presses the button", "No", "Agents press the button here, so nothing lands until Mergepace does.")
	}
}

// makeLandLabel makes the landing label on the code host when kept, about to
// be saved, turns landing on and the label isn't there yet. code is 0 when it
// is there, or nothing asks for it.
func (p *panelSave) makeLandLabel(kept []panels.Change) (problem string, code int) {
	if !slices.ContainsFunc(kept, func(ch panels.Change) bool { return ch.Key == "merging.land" && panels.On(ch.Text) }) {
		return "", 0
	}
	next, problem := p.edited(p.st, kept)
	label := next.Apply(p.base).Merging.LandLabel
	if problem != "" || label == "" {
		return cmp.Or(problem, "the label "+landlabel.Label+" is the one for tasks that wait for an answer here. Name another one for those first."), http.StatusUnprocessableEntity
	}
	owner, name, _ := strings.Cut(p.sp.repo, "/")
	_, found, err := p.s.GitHub.GetLabel(p.ctx, owner, name, label)
	if err == nil && !found {
		err = p.s.GitHub.CreateLabel(p.ctx, owner, name, label, taskLabelColor, landlabel.Description)
	}
	var refused *github.Error
	switch {
	case err == nil:
		return "", 0
	case errors.As(err, &refused) && (refused.Status == http.StatusForbidden || refused.Status == http.StatusNotFound):
		return "Mergepace may not make the label " + label + " on " + hostName + ". Make it there yourself (Issues, then Labels, then New label), then turn this on again.", http.StatusUnprocessableEntity
	}
	p.s.Log.Warn("landing: making its label", "repo", p.sp.repo, "err", err)
	return "Couldn't reach " + hostName + " just now. Try again in a minute.", http.StatusUnprocessableEntity
}

// switchesOf are the choices of st that write to the repository, over base.
func switchesOf(st settings.Settings, base config.Config) merging.Switches {
	c := st.Apply(base)
	return merging.Switches{RerunStopped: c.CI.RerunStoppedOnPulls, RerunFlaky: c.CI.RerunReportedFlakyOnPulls, FlakyTasks: c.Flaky.Saved, OpenPulls: c.Handoff.OpenPullRequest}
}

// noTestsRefused says why a folder next adds to "Needs no tests" can't be in
// it, "" when all can: it would let a risky file through.
func noTestsRefused(ctx context.Context, s *Server, repo string, was, next mergerule.Policy) string {
	var risky []string
	for _, g := range next.NeedsNoTests {
		if slices.Contains(was.NeedsNoTests, g) {
			continue
		}
		if risky == nil {
			if risky = next.RiskyPaths(); repo != "" { // a workspace has no files of its own
				risky = s.noTestsRisky(ctx, repo, next)
			}
		}
		if why := mergerule.NeedsNoTestsProblem(g, risky); why != "" {
			return why
		}
	}
	return ""
}

// SettingsFile says which settings file the server read at start (panel For
// engineers). The zero value means "not told": the panel says no file was
// read.
type SettingsFile struct {
	Path   string    // the path looked at
	Found  bool      // whether a file was there and read
	ReadAt time.Time // when it was read
	Hash   string    // SHA-256 of its contents, hex (only the first 12 characters are shown)
}

// filePanel says which settings file the server read, shows the merge rules
// in use as text, and links to the repository's own file and the guide.
func filePanel(ctx context.Context, s *Server, repo string, p *ui.Panel) {
	p.Cost = "The server read no settings file: the built-in defaults are used."
	if f := s.SettingsFile; f.Found {
		p.Cost = "The server's settings file is " + f.Path
		if !f.ReadAt.IsZero() {
			p.Cost += ", read at " + f.ReadAt.UTC().Format("2006-01-02 15:04 UTC")
		}
		p.Cost += ". Its SHA-256 starts " + f.Hash[:min(12, len(f.Hash))] + "."
	}
	guide := &ui.Action{Label: "Read its guide", Href: "/docs/reference/settings-file"}
	p.Save = guide
	if a, known := s.statusIssue.getAlerts(repo); known && a.Exists {
		p.Save, p.Second = &ui.Action{Label: "Open the settings file ↗", Href: editLink(s.webBase(), repo, a.Branch, config.FileName)}, guide
	}
}

// rulesInUse adds the merge rules in force, as a settings file holds them.
func rulesInUse(ctx context.Context, s *Server, repo string, p *ui.Panel) {
	text := ui.PanelText{Title: "The merge rules in use. From: " + s.mergeRulesFrom(repo), Folded: true, Text: "Mergepace can't read this repository's rules right now. Reload in a minute."}
	if cfg, err := s.repoConfigChecked(ctx, repo); err == nil {
		if b, err := yaml.Marshal(map[string]any{"merge": s.policyWithFound(ctx, repo, cfg.Merge)}); err == nil {
			text.Text = string(b)
		}
	}
	p.Texts = []ui.PanelText{text}
}

// mergeRulesFrom says where the repository's merge rules come from: its
// saved settings when they set rules, else the server's file (or the
// built-in defaults when no file was read).
func (s *Server) mergeRulesFrom(repo string) string {
	if s.Settings != nil {
		if st, ok := s.Settings.Get(repo); ok && st.Merge != nil {
			return "This repository's saved settings (the Merging page)."
		}
	}
	if s.SettingsFile.Found {
		return "The server's settings file."
	}
	return "The built-in defaults."
}

// droppedStatusHref is where Setup's row about a test status that doesn't
// count leads: the statuses you trust, with the pair filled in.
func droppedStatusHref(repo string, r setupcheck.Row) string {
	q := url.Values{"open": {"z_ts"}, merging.StatusName: {r.StatusName}, merging.StatusBy: {r.StatusAccount}}
	return mergingPath(repo) + "?" + strings.ReplaceAll(q.Encode(), "+", "%20")
}
