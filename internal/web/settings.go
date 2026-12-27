package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/web/merging"
)

type settingsLimits struct {
	MaxLabel, MaxAgents, MinClaim, MaxClaim, MaxInstructions, MaxDailyStarts int
	MinHours, MaxHours                                                       float64
}

var limits = settingsLimits{MaxLabel: settings.MaxLabel, MaxAgents: settings.MaxAgents, MinClaim: settings.MinClaimMinutes,
	MaxClaim: settings.MaxClaimMinutes, MaxInstructions: settings.MaxInstructions, MaxDailyStarts: settings.MaxDailyStarts, MinHours: settings.MinMergeHours, MaxHours: settings.MaxMergeHours}

// canEdit reports whether the person may change repo's settings: its admins
// when people sign in with GitHub; whoever runs the server otherwise. It is
// for showing pages (the answer may be a few minutes old); changes use
// mayEdit.
func (s *Server) canEdit(ctx context.Context, r *http.Request, repo string) bool {
	// Every settings page asks this before it reads the settings, so the
	// page shown right after a save reads them fresh here.
	s.freshAfterSave(r, repo)
	ok, _ := s.editAccess(ctx, r, repo, false)
	return ok
}

// freshAfterSave reads repo's saved settings from the database again for
// the page shown right after a save (a GET whose address carries saved=):
// the save may have been made a moment ago on another server copy, whose
// change this copy would otherwise take in only at its next check, and
// the page would show the old values (#1520). A row that can't be read
// leaves memory as it is (settings.Store.ReadFresh), so the page is never
// looser than what was saved.
func (s *Server) freshAfterSave(r *http.Request, repo string) {
	if s.Settings == nil || r == nil || r.Method != http.MethodGet || r.URL.Query().Get("saved") == "" || !s.settingsReady() {
		return
	}
	s.Settings.ReadFresh(repo)
}

// mayEdit is canEdit for making a change: GitHub is asked again rather than
// trusting an older answer. When GitHub can't answer, problem says so and
// the change is refused.
func (s *Server) mayEdit(ctx context.Context, r *http.Request, repo string) (ok bool, problem string) {
	ok, err := s.editAccess(ctx, r, repo, true)
	if err != nil {
		return false, accessProblem(err)
	}
	return ok, ""
}

// accessProblem is what a person is told when the access check for a change
// failed: when they were refused too often lately, that and when to try
// again; otherwise accessCheckFailed. Either way the change is refused.
func accessProblem(err error) string {
	if msg, ok := refusedTooOftenMsg(err); ok {
		return msg
	}
	return accessCheckFailed
}

func (s *Server) editAccess(ctx context.Context, r *http.Request, repo string, fresh bool) (bool, error) {
	if s.Auth == nil {
		return true, nil
	}
	u := s.Auth.Current(r)
	if u == nil || s.App == nil {
		return false, nil
	}
	who := access.Who{Login: u.Login, AccountID: u.ID}
	check := s.accessCheck().Shown
	if fresh {
		check = s.accessCheck().Can
	}
	if keptHost(ctx) && !fresh {
		// A page drawn from kept state (#5658): only the answers kept.
		check = (access.Checker{Roles: keptRoles{s}}).Shown
	}
	ok, why := check(ctx, who, access.EditSettings, access.Repo(repo))
	if why.Reason == access.NotAnswered {
		if !errors.Is(why.Err, errNoKeptRole) { // not asked: nothing went wrong
			s.Log.Warn("settings: access check", "repo", repo, "err", why.Err)
		}
		return false, why.Err
	}
	return ok, nil
}

// The "saved" values that say which Rules form was just saved, so its
// notice shows on that form.
const (
	savedRules    = "rules"    // the merge rules
	savedSettings = "settings" // how work is handed out
	savedAll      = "all"      // both, with the Rules page's one Save
)

// settingsMoved leads the old Settings page to Rules.
func (s *Server) settingsMoved(w http.ResponseWriter, r *http.Request) {
	s.moveToRules(w, r, savedSettings)
}

// mergeMoved leads the old Merge rules page to Rules.
func (s *Server) mergeMoved(w http.ResponseWriter, r *http.Request) {
	s.moveToRules(w, r, savedRules)
}

// moveToRules redirects an old settings address to the Rules tab, keeping
// saved, cleared, required and pr. The old "saved=1" becomes savedAs, so
// the notice shows on the form that was saved.
func (s *Server) moveToRules(w http.ResponseWriter, r *http.Request, savedAs string) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	in, out := r.URL.Query(), url.Values{}
	for _, k := range []string{"saved", "cleared", "required", "pr"} {
		if v := in.Get(k); v != "" {
			out.Set(k, v)
		}
	}
	if out.Get("saved") == "1" {
		out.Set("saved", savedAs)
	}
	to := repoPath(repo) + "/rules"
	if len(out) > 0 {
		to += "?" + out.Encode()
	}
	http.Redirect(w, r, to, http.StatusFound)
}

func (s *Server) formFor(r *http.Request, repo string) *settingsForm {
	// The repository's own saved settings: a replaced one shows the
	// defaults; while its ID isn't known, the defaults with why they
	// aren't in force either.
	st, custom, err := s.editChecked(r.Context(), repo)
	var problem string
	if errors.Is(err, settings.ErrNoRepoID) {
		problem = err.Error() // its saved settings, which a save keeps
	} else if settingsStop(err) {
		st, custom, problem = settings.From(repo, s.Settings.Base), false, err.Error()
	} else if err != nil {
		problem = replacedNote(err) + replacedFormNext
	}
	version := handoutVersion(st, s.Settings.Base)
	if !custom {
		// The question label shows only when the repository has its own:
		// filled with the server's, the first save would keep it on the
		// repository, and a later change on the server wouldn't reach it.
		st.QuestionLabel = ""
	}
	st.Repo = repo
	if st.UrgentLabel == "" { // saved before there was one: show the label in force
		st.UrgentLabel = s.Settings.Base.Tasks.UrgentLabel
	}
	if st.StrongLabel == "" { // saved before there were tier labels (#485)
		st.StrongLabel = s.Settings.Base.Tasks.StrongLabel
	}
	if st.LightLabel == "" {
		st.LightLabel = s.Settings.Base.Tasks.LightLabel
	}
	if len(st.Focus) == 0 && !st.NoFocus { // none saved: show the server's
		st.Focus = s.Settings.Base.Tasks.Focus
	}
	if st.DailyStarts == 0 { // saved before it could be set: show the budget in force
		st.DailyStarts = s.Settings.Base.Pace.DailyStarts
	}
	// The planner choice and its starts a day as in force, so one choice
	// always shows, the server's when the repository has none of its own.
	// Only for showing: a save keeps following the server's when the
	// choice equals it (plannerChoice.apply).
	s.showPlannerInForce(&st, st)
	// While it can't be told, a save waits and says so; the page stays as
	// it is.
	moving, _ := s.levelsMoving(r.Context(), repo)
	given := !moving && s.levelsGivenUp(r.Context(), repo)
	canEdit := s.canEdit(r.Context(), r, repo)
	src := s.rerunSourceFor(r.Context(), repo) // saved facts only: no read of the code host
	notAllowed := s.rerunNotAllowed(repo, src.On)
	st.RerunFailedOnMain = &src.On
	grant := ""
	if notAllowed {
		grant = setupAt(repo) // its row holds the link that grants it
	}
	return &settingsForm{RerunSource: src, RerunNotAllowed: notAllowed, RerunGrantURL: grant, Settings: st, Custom: custom, CanEdit: canEdit, Kept: s.SettingsKept, Loading: !s.settingsReady(),
		Moving: moving || given, GivenUp: given, Problem: strings.TrimSpace(problem), Version: version, OneAtATime: s.oneAtATimeViewFor(r.Context(), repo, canEdit), First: s.firstViewFor(repo, canEdit)}
}

// showPlannerInForce fills st's planner, ideas and improver choices and their
// starts a day with those in force for the repository's saved settings own
// (the server's when it has none), so one choice always shows and "Most
// planner starts a day" and "Most improver starts a day" (required fields,
// folded away) are never empty. A saved plan label Mergepace can't read
// shows as the label in force (#2407), so posting the page back never
// sends a label every save would refuse. Only for showing: a save keeps
// following the server's when the choice equals it (plannerChoice.apply).
func (s *Server) showPlannerInForce(st *settings.Settings, own settings.Settings) {
	c := own.Apply(s.Settings.Base)
	st.Planner, st.PlannerDaily = c.PlannerLevel(), c.PlannerDailyStarts()
	st.Improver, st.ImproverDaily = c.ImproverLevel(), c.ImproverDailyStarts()
	st.QA, st.QAURL = c.QALevel(), c.QAAddress()
	st.Ideas = c.IdeasLevel()
	st.Train, st.TrainSize = levels.TrainInForce(c)
	st.TrainsAtOnce = levels.TrainsAtOnceInForce(c)
	on := c.FoldersFirstOn()
	st.FoldersFirst = &on
	only := c.SkillsOnly
	st.SkillsOnly = &only
	rerun := c.CI.RerunFailedOnMain
	st.RerunFailedOnMain = &rerun
	if l := strings.TrimSpace(st.PlanLabel); l != "" && config.BadQuestionLabel(l) {
		st.PlanLabel = c.Tasks.PlanLabel
	}
}

// renderSettings shows the Rules page with problem on the settings form.
func (s *Server) renderSettings(w http.ResponseWriter, r *http.Request, repo string, f *settingsForm, problem string) {
	if problem != "" { // else the form's own (formFor's note)
		f.Problem = problem
	}
	s.renderRules(w, r, repo, nil, f)
}

// renderRules shows the Rules tab: the merge rules form, then (when
// settings can be kept) how work is handed out. A nil form is shown as
// saved.
func (s *Server) renderRules(w http.ResponseWriter, r *http.Request, repo string, mf *mergeForm, sf *settingsForm) {
	if mf == nil {
		// Shown as saved, or, after a post from the Rules page (which sends
		// both parts), with the rule lines as they were sent.
		mf = s.postedMergeForm(r, repo)
	}
	// Given up moving: the merge part draws read-only too, as the
	// hand-out part does (formFor).
	s.givenUpReadOnly(r.Context(), repo, mf)
	if mf.CheckOn && mf.Require == "" {
		// An unsaved preview or a refused save builds its form from what
		// was sent, without the check's state: read it (cached), so
		// "Require Mergepace's check" never says "Off" by mistake.
		mf.Require = s.requireState(r.Context(), repo)
	}
	// all: "Show all" was asked, by the link (GET ?all=1) or, with
	// unsaved changes, by the rules form's own field, so a preview keeps
	// both the changes and the whole list.
	all := r.URL.Query().Get("all") == "1"
	if r.Method == http.MethodPost {
		all = r.PostFormValue("all") == "1"
	}
	// The list decides as the rules would in force: the rules shown (saved,
	// or an unsaved preview) with the found entries joined in, as can_merge
	// and the check run decide. mf.Policy itself stays as shown and saved.
	// Its reads (the open pull requests and their facts) are made with the
	// signed-in person's own token when they have one (#4243).
	if rulesPartBlock(r) != "" {
		// A closed fold's body shows none of this list (rulesparts.go).
	} else if keptHost(r.Context()) {
		// The saved list, when it was decided under the rules shown
		// (rulessnap.go); else listing them needs the code host (#5658).
		if mf.PRs, mf.PRsUpdated = s.rulesSavedPRs(r.Context(), repo, s.policyWithFound(r.Context(), repo, mf.Policy)); mf.PRs == nil {
			mf.PRsWaiting = true
		}
	} else if rulesPressAnswer(r, mf) {
		// The answer to a save shows the list kept for these rules; a new
		// one is read behind it (rulessnap.go).
		mf.PRs, mf.PRsUpdated, mf.RefreshHref = rulesAfterPress(s, r, repo, s.policyWithFound(r.Context(), repo, mf.Policy))
		mf.PRsWaiting = mf.PRs == nil
	} else {
		mf.PRs = s.rulesPRs(s.asPerson(r.Context(), r, repo), repo, s.policyWithFound(r.Context(), repo, mf.Policy), all, mf.Dirty)
	}
	if mf.PRs != nil && !keptHost(r.Context()) && plainRulesLoad(r) && !mf.Dirty && !mf.PRs.Reading && !mf.PRs.Err && mf.Problem == "" {
		// The page's own build is the snapshot's read (rulessnap.go).
		s.rulesSnapPut(repo, s.policyWithFound(r.Context(), repo, mf.Policy), mf.PRs)
	}
	if mf.PRs != nil {
		if followed := s.followedIn(r, repo); followed != nil {
			mf.PRs.CanFollow, mf.PRs.Followed = true, followed
		}
	}
	if mf.PRs != nil && mf.Dirty && mf.Problem != "" {
		// Unsaved rules with a problem may be only partly read: they
		// decide no pull request.
		mf.PRs.uncheck()
	}
	if r.Method == http.MethodGet {
		mf.Jump = rulesJump(r)
		if mf.Tasks != nil {
			mf.Tasks.Jumped = mf.Jump == tasksJump
		}
	}
	if mf.Jump == "" && !(r.Method == http.MethodGet && onlyRefresh(r)) && !levelAnswered(r) {
		mf.Jump = moreLoaded // more than the plain load: More's contents are in the page
	}
	mf.Swapped = isHX(r)
	mf.SetForYou = s.setForYou(r.Context(), repo, mf.Policy, mf)
	// The versions of the repository's level the page is shown with, read
	// fresh each time, so a part a save swaps in sends the new ones.
	mf.Held = s.heldShown(r.Context(), repo)
	for _, row := range mf.SetForYou {
		if row.Found != nil {
			row.Found.Held = mf.Held
		}
	}
	if sf == nil && s.Settings != nil {
		sf = s.postedHandout(r, repo)
	}
	if sf != nil && sf.Train == config.TrainAuto {
		sf.TrainPause = s.trainPauseShown(r.Context(), repo)
	}
	if sf != nil && r.Method == http.MethodGet && r.URL.Query().Get("saved") == savedAll {
		sf.BarSaved, sf.BarUnchanged = true, r.URL.Query().Get("unchanged") == "1"
		mf.Changes = reviewChangesShown(r.URL.Query().Get("review"))
	}
	if sf != nil && r.Method == http.MethodGet {
		sf.Undo = s.undoLineFor(r.Context(), r, repo, sf.CanEdit)
	}
	if sf != nil && sf.Agents == nil {
		sf.Agents = s.agentsViewFor(r, repo, sf)
	}
	if sf != nil && sf.CIStatuses == nil {
		sf.CIStatuses = s.ciStatusesViewFor(r, repo, nil)
	}
	if sf != nil {
		sf.Default, sf.Limits = settings.DefaultInstructions, limits
		sf.Base = settings.From(repo, s.Config)
		s.loadFocus(r.Context(), repo, sf)
		s.fillTeam(sf)
		if sf.CanEdit {
			sf.APIUse = s.apiUseLine(repo)
		}
	}
	if rulesPartBlock(r) == "" && !isRulesMorePart(r) {
		mf.Top = s.rulesTopFor(r.Context(), repo, mf)
	}
	d := s.page(r, pageData{Title: "Merging for " + repo, Repo: repo, Repos: s.myRepos(r), Tab: tabRules,
		Merge: mf, Form: sf})
	if block := rulesPartBlock(r); block != "" && s.renderHX(w, r, "rules", block, d) {
		return // a closed fold's body, asked for when it was opened (rulesparts.go)
	}
	if isRulesMorePart(r) {
		// The More fold, asked for when it was opened (#6056): the part
		// alone, with Jump set so the part draws as the page would with
		// More open.
		d.Merge.Jump = moreJump
		s.renderHX(w, r, "rules", "rules-more-body", d)
		return
	}
	if r.Header.Get("HX-Target") == rulesBodyID && s.renderHX(w, r, "rules", "rules-body", d) {
		return
	}
	s.render(w, "rules", "layout.html", d)
}

// No reloads (#2971): the Rules page's saves (Save, Use it, Use the
// defaults, Resume merging) swap the page's body (rulesBodyID), not the
// whole page: a save changes the versions its forms send (rule lines,
// hand-out, levels), so the forms come back with it. The handlers still
// answer as without script (a redirect when saved, a status and the page
// when refused); rulesBodyWriter turns that answer into the body alone.
const rulesBodyID = "rules-body"

// rulesBodyWriter answers an htmx save that targets the Rules body: a
// refusal (4xx, 5xx) keeps its page but gets 200, as htmx drops any other
// answer and the problem is said inside the body; a redirect to the Rules
// page becomes that page's body, read now (so it says "Saved." and the
// new values); the page stays where the person is, and app.js shows what was
// saved on screen. A plain-text error (a form too large) keeps its status.
type rulesBodyWriter struct {
	http.ResponseWriter
	s     *Server
	r     *http.Request
	moved bool
}

func (w *rulesBodyWriter) WriteHeader(code int) {
	if w.moved {
		return
	}
	switch {
	case code >= 300 && code < 400 && w.Header().Get("Location") != "":
		loc, err := url.Parse(w.Header().Get("Location"))
		onMerging := w.r.Header.Get("HX-Target") == mergingBodyID
		if err == nil && (!onMerging && strings.HasSuffix(loc.Path, merging.Page) || strings.Contains(loc.Path, "/pr/")) {
			// Said on another page now: it opens whole, never inside this one.
			w.Header().Del("Location")
			w.Header().Set("HX-Redirect", loc.String())
			w.moved = true
			w.ResponseWriter.WriteHeader(http.StatusOK)
			return
		}
		if err == nil && (strings.HasSuffix(loc.Path, "/rules") || onMerging && strings.HasSuffix(loc.Path, merging.Page)) {
			w.Header().Del("Location")
			w.moved = true
			next := w.r.Clone(w.r.Context())
			next.Method, next.Body, next.ContentLength = http.MethodGet, http.NoBody, 0
			next.Form, next.PostForm = nil, nil
			next.URL = &url.URL{Path: loc.Path, RawQuery: loc.RawQuery}
			next.RequestURI = next.URL.RequestURI()
			if repo := w.r.PathValue("owner") + "/" + w.r.PathValue("name"); onMerging {
				drawMerging(w.s, w.ResponseWriter, next, repo, http.StatusOK)
				return
			}
			w.s.rulesPage(w.ResponseWriter, asSaveAnswer(next))
			return
		}
	case code == http.StatusOK && w.Header().Get("Content-Type") == "",
		code >= 400 && !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain"):
		// Not sent: the body that follows (renderHX) sets its headers
		// first (no-store among them) and answers 200.
		return
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *rulesBodyWriter) Write(b []byte) (int, error) {
	if w.moved {
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}

// mergingBodyID is Merging's body, which its own buttons swap likewise.
const mergingBodyID = "merging"

// hxRulesBody wraps w when r is an htmx save targeting the Rules body, or
// Merging's.
func (s *Server) hxRulesBody(w http.ResponseWriter, r *http.Request) http.ResponseWriter {
	if at := r.Header.Get("HX-Target"); isHX(r) && (at == rulesBodyID || at == mergingBodyID) {
		return &rulesBodyWriter{ResponseWriter: w, s: s, r: r}
	}
	return w
}

// saveSettings saves or clears one repository's settings.
func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	w = s.hxRulesBody(w, r)
	if s.Settings == nil {
		http.NotFound(w, r)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	// The Rules page posts the rule lines with these fields (one Save for
	// both), so the limit is the rule lines' (saveMerge).
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	if action := r.PostFormValue("action"); action == firstAdd || action == firstRemove {
		s.saveFirst(w, r, repo, action)
		return
	}
	if action := r.PostFormValue("action"); action == oneAtATimeAdd || action == oneAtATimeRemove {
		s.saveOneAtATime(w, r, repo, action)
		return
	}
	if action := r.PostFormValue("action"); isSetAction(action) {
		// A "Set for you" control: saved at once (rulesset.go).
		s.saveSetting(w, r, repo, action)
		return
	}
	if ok, problem := s.mayEdit(r.Context(), r, repo); !ok {
		code, msg := http.StatusForbidden, "Only the repository's admins can change its settings."
		if problem != "" {
			code, msg = http.StatusServiceUnavailable, problem
		}
		w.WriteHeader(code)
		s.renderSettings(w, r, repo, s.formFor(r, repo), msg)
		return
	}
	if !s.settingsReady() {
		w.WriteHeader(http.StatusServiceUnavailable)
		s.renderSettings(w, r, repo, s.formFor(r, repo), "Saved settings are still loading. Try again in a minute.")
		return
	}
	// What "Looser:" compares with: the settings in force for the
	// repository with this ID (a replaced one has the defaults), or the
	// ones a save replaces when they were saved before IDs were kept.
	// While the ID isn't known nothing is compared or saved (fail closed).
	inForce, own, err := s.editChecked(r.Context(), repo)
	if editStop(err) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusServiceUnavailable)
		s.renderSettings(w, r, repo, s.formFor(r, repo), err.Error())
		return
	}
	who := s.user(r)
	if r.PostFormValue("action") == "reset" {
		// Back to the server's question label: looser when the repository
		// had its own.
		was := inForce.Apply(s.Settings.Base).Tasks.QuestionLabel
		looser := questionLooserLines(was, s.Settings.Base.Tasks.QuestionLabel)
		then, err := afterReset(r.Context(), s, repo)
		if err != nil {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusServiceUnavailable)
			s.renderSettings(w, r, repo, s.formFor(r, repo), err.Error())
			return
		}
		now := inForce.Apply(s.Settings.Base)
		looser = append(looser, settings.TeamLooser(now, then)...)
		looser = append(looser, settings.PaceLooser(now, then)...)
		looser = append(looser, settings.PlannerLooser(now, then)...)
		looser = append(looser, settings.ImproverLooser(now, then)...)
		looser = append(looser, settings.QALooser(now, then)...)
		looser = append(looser, settings.IdeasLooser(now, then)...)
		if len(looser) > 0 && postedConfirm(r) != looserKey(looser) {
			f := s.formFor(r, repo)
			f.Looser, f.Confirm, f.ConfirmAction = looser, looserKey(looser), "reset"
			s.renderSettings(w, r, repo, f, "")
			return
		}
		// Clear the page's settings, keeping the merge rules page's, a
		// pause of all starts (the launcher API's) or of everything:
		// clearing never
		// quietly unpauses, the added agent branch prefixes and
		// accounts (this page doesn't show them, and dropping them would
		// count fewer pull requests as agents'), and the repository's
		// references (their pins go with them), principles and stricter
		// overrides (they have their own Remove
		// and Undo; dropping them here would loosen the merge rules
		// check with no "Looser:" line, #4513). Read and written in one
		// step, so a change made meanwhile isn't lost.
		//
		// The settings levels hold that the page clears go back to the
		// level above at the repository's level first (resetHeld), so
		// the repository follows the server again there too; once this
		// copy reads levels, the saved row keeps its copies of them as
		// they were at the copy.
		on := s.levelsOn(r.Context())
		if s.levelsStore() != nil {
			by := s.heldByOf(r)
			by.reset = true
			if _, _, err := s.updateHeld(r.Context(), by, repo, resetHeld(repo, s.Settings.Base)); err != nil {
				code, msg, _ := heldRefused(err, saveErrCode(w, err))
				w.WriteHeader(code)
				s.renderSettings(w, r, repo, s.formFor(r, repo), msg)
				return
			}
		}
		err = s.Settings.ResetKeeping(repo, s.Now(), func(old settings.Settings) (settings.Settings, bool) {
			if !on && old.Merge == nil && !old.StartsPaused && old.Paused == nil && len(old.AgentBranchPrefixes) == 0 && len(old.AgentAuthors) == 0 && len(old.AgentRules) == 0 && len(old.AgentReferences) == 0 && len(old.PrincipleOverrides) == 0 {
				return settings.Settings{}, false
			}
			st := settings.From(repo, s.Settings.Base)
			st.QuestionLabel = "" // the server's, and its later changes
			st.Merge, st.StartsPaused, st.Paused, st.UpdatedBy, st.UpdatedAt = old.Merge, old.StartsPaused, old.Paused, who, s.Now().UTC()
			st.AgentBranchPrefixes, st.AgentAuthors = old.AgentBranchPrefixes, old.AgentAuthors
			st.AgentRules, st.AgentReferences, st.PrincipleOverrides = old.AgentRules, old.AgentReferences, old.PrincipleOverrides
			if on {
				st = levels.KeepHeld(st, old)
			}
			return st, true
		})
		if err != nil {
			w.WriteHeader(saveErrCode(w, err))
			s.renderSettings(w, r, repo, s.formFor(r, repo), err.Error())
			return
		}
		for _, l := range looser {
			s.Log.Info("settings change", "repo", repo, "by", who, "change", l)
		}
		s.Log.Info("settings cleared", "repo", repo, "by", who)
		s.afterSettings(repo)
		if mf := s.newMergeForm(r, repo); rulesChanged(r, mf.Policy) {
			// The rule lines were changed on the page and not saved
			// yet: the page comes back with them as sent (still not
			// saved), so this reset never drops them.
			s.postedRules(r, mf)
			f := s.formFor(r, repo)
			f.Cleared = true
			s.renderRules(w, r, repo, mf, f)
			return
		}
		http.Redirect(w, r, repoPath(repo)+"/rules?cleared=1#handout", http.StatusSeeOther)
		return
	}
	if r.PostFormValue("action") == saveAllAction {
		// The Rules page's one Save: both parts together (settings_rules.go).
		s.saveAll(w, r, repo, inForce, own)
		return
	}
	st, problem := s.handoutFromForm(r, repo, inForce, who, s.Now().UTC())
	var looser []string
	code := http.StatusUnprocessableEntity
	if problem == "" {
		// The question label checked in the row that will be saved: this
		// form leaves the plan label (and the rest) as in force.
		next := inForce
		applyHandout(&next, st)
		if looser = append(s.questionLooser(inForce, next), s.teamLooser(inForce, st)...); len(looser) > 0 && postedConfirm(r) != looserKey(looser) {
			// Looser: nothing is saved until the person confirms these
			// lines ("Use it"). A form checked with other lines (the saved
			// label changed meanwhile) asks again.
			st.Merge, st.StartsPaused, st.Paused = inForce.Merge, inForce.StartsPaused, inForce.Paused
			s.showPlannerInForce(&st, inForce)
			s.renderSettings(w, r, repo, &settingsForm{Settings: st.Clean(), Custom: own, CanEdit: true, Kept: s.SettingsKept,
				Looser: looser, Confirm: looserKey(looser), ConfirmAction: "save", Version: r.PostFormValue("hv"), Open: true}, "")
			return
		}
		// Saved in one step, changing only this form's fields: what the
		// page doesn't show (the merge rules page's rules, a pause of all
		// starts, the added agent branch prefixes and accounts, Setup
		// rows put off, reviewers at once) stays as saved, so a change
		// made meanwhile isn't undone.
		_, _, err := s.updateHeld(r.Context(), s.heldByOf(r), repo, func(cur *settings.Settings) {
			applyHandout(cur, st)
			cur.UpdatedBy, cur.UpdatedAt = st.UpdatedBy, st.UpdatedAt
		})
		if err != nil {
			code, problem, _ = heldRefused(err, saveErrCode(w, err))
		}
	}
	if problem != "" {
		st.Merge, st.StartsPaused, st.Paused = inForce.Merge, inForce.StartsPaused, inForce.Paused
		s.showPlannerInForce(&st, inForce)
		w.WriteHeader(code)
		s.renderSettings(w, r, repo, &settingsForm{Settings: st.Clean(), Custom: own, CanEdit: true, Kept: s.SettingsKept, Version: r.PostFormValue("hv"), Open: true}, problem)
		return
	}
	for _, l := range looser {
		s.Log.Info("settings change", "repo", repo, "by", who, "change", l)
	}
	s.Log.Info("settings saved", "repo", repo, "by", who)
	s.afterSettings(repo)
	http.Redirect(w, r, repoPath(repo)+"/rules?saved="+savedSettings+"#handout", http.StatusSeeOther)
}

// handoutFromForm reads the hand-out fields ("How work is handed out") of a
// post into settings for repo, with what that form doesn't show (fewest and most
// agents at once, the budget, "Mergepace merges") as in inForce. problem
// says, in words, what to fix when the numbers can't be read or don't fit.
func (s *Server) handoutFromForm(r *http.Request, repo string, inForce settings.Settings, who string, at time.Time) (settings.Settings, string) {
	st := settings.Settings{Repo: repo, Label: labelFormValue(r, "label"), UrgentLabel: labelFormValue(r, "urgent_label"),
		StrongLabel: labelFormValue(r, "strong_label"), LightLabel: labelFormValue(r, "light_label"), QuestionLabel: labelFormValue(r, "question_label"),
		Instructions: r.PostFormValue("instructions"), UpdatedBy: who, UpdatedAt: at}
	st.Focus, st.NoFocus = focusFromForm(r.PostForm["focus"])
	s.teamFromForm(r, &st)
	// Fewest and most agents at once, the budget and "Mergepace merges" are
	// changed under "Set for you" (saveSetting), never by this form: they
	// stay as in force (and as saved, in the Update that saves them).
	st.MinAgents, st.MaxAgents, st.DailyStarts, st.MergepaceMerges = inForce.MinAgents, inForce.MaxAgents, inForce.DailyStarts, inForce.MergepaceMerges
	var bad bool
	num := func(name string) int {
		n, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue(name)))
		bad = bad || err != nil
		return n
	}
	st.ClaimMinutes = num("claim_minutes")
	h, err := strconv.ParseFloat(strings.TrimSpace(r.PostFormValue("target_merge_hours")), 64)
	st.TargetMergeHours = h
	bad = bad || err != nil
	switch {
	case bad:
		return st, "Type a whole number of claim minutes and a number of hours to merge."
	}
	// Text that won't save (a new label holding an invisible character)
	// is refused now, before any "Looser:" confirmation is shown for it.
	if err := st.NewHidden(inForce); err != nil {
		return st, err.Error()
	}
	return st, ""
}

// rulesChanged says whether the rule lines a post from the Rules page sent
// differ from saved: changes not saved yet that a redraw must keep. A
// brake choice that shows the value in force counts as unchanged, as a
// save keeps it (saveMergePolicy). Rule lines that can't be read count as
// changed. A post without the rule lines has none.
func rulesChanged(r *http.Request, saved mergerule.Policy) bool {
	if r.Method != http.MethodPost || r.PostForm == nil {
		return false
	}
	lines := linesSent(r)
	if !lines && r.PostFormValue("brake") != "1" {
		return false
	}
	p, problem := parsePolicy(r)
	if !lines {
		// The Rules page sends no rule lines: they stay as saved.
		p = keepLines(p, saved)
	}
	if problem != "" {
		return true
	}
	p = p.KeepBrakeInForce(&saved, saved).KeepSwitchesInForce(&saved, saved)
	return !sameRules(p, saved)
}

// handoutChanged is the hand-out form as a post from the Rules page sent
// it (postedHandout), and whether it differs from the saved one: changes
// not saved yet that a redraw must keep. A post without the hand-out
// fields has none.
func (s *Server) handoutChanged(r *http.Request, repo string) (*settingsForm, bool) {
	if s.Settings == nil || r.Method != http.MethodPost || r.PostFormValue("handout") != "1" {
		return nil, false
	}
	saved := s.formFor(r, repo)
	f := s.postedHandout(r, repo)
	return f, handoutVersion(f.Settings, s.Settings.Base) != handoutVersion(saved.Settings, s.Settings.Base)
}

// saveErrCode is the status of a refused save: 503 with Retry-After when
// the repository's ID couldn't be read just then (nothing to fix: try
// again, as the start budget's API answers), else 422 (a setting to fix).
func saveErrCode(w http.ResponseWriter, err error) int {
	var held *heldSaveError
	if errors.As(err, &held) {
		if held.code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		return held.code
	}
	if errors.Is(err, settings.ErrRepoIDUnknown) {
		w.Header().Set("Retry-After", "60")
		return http.StatusServiceUnavailable
	}
	return http.StatusUnprocessableEntity
}

// questionLooser is the "Looser:" line for saving next over cur, when it
// changes the question label in force (renaming it, or clearing it back
// to the server's): issues with the old label would be handed out (launch
// design, "The question label"). next is the whole row that will be saved
// (with the plan label and other labels as they will be), so the label is
// checked against those. It is empty when next doesn't change the label
// in force, or when the question label itself won't save
// (settings.Settings.QuestionLabelProblem says why then); the rest of the
// row never hides it.
func (s *Server) questionLooser(cur, next settings.Settings) []string {
	if next.QuestionLabelProblem(cur, s.Settings.Base) != nil {
		return nil
	}
	was := cur.Apply(s.Settings.Base).Tasks.QuestionLabel
	return questionLooserLines(was, next.Clean().Apply(s.Settings.Base).Tasks.QuestionLabel)
}

// questionLooserLines is the "Looser:" line for the question label going
// from was to now, or nil when it stays (ignoring case, as labels do).
func questionLooserLines(was, now string) []string {
	if strings.EqualFold(was, now) {
		return nil
	}
	return []string{fmt.Sprintf("Looser: the question label was %q, now %q; issues with the %q label would be handed out to agents.", was, now, was)}
}

// looserKey is what "Use it" sends back to confirm exactly lines.
func looserKey(lines []string) string { return strings.Join(lines, "\n") }

// postedConfirm is the form's confirm value as looserKey writes it: a
// browser may send the hidden field's line breaks as "\r\n".
func postedConfirm(r *http.Request) string {
	return strings.ReplaceAll(r.PostFormValue("confirm"), "\r\n", "\n")
}

// formTooLarge answers a form post over its size limit.
const formTooLarge = "The form is too large. Reload the page and try again."

func (s *Server) settingsReady() bool { return s.SettingsReady == nil || s.SettingsReady() }

// afterSettings makes the router use new settings at once.
func (s *Server) afterSettings(repo string) {
	s.dropRules(repo)    // the Rules page shows them: no kept build may outlive a save (#4200)
	s.setupChanged(repo) // the Setup rows may show it (the label, who merges)
	if s.Router != nil {
		s.Router.Invalidate(repo)
	}
}

// settingsChecked is the settings in force for repo, for the repository
// with its current ID (Settings.Checked): own is true when they are its
// own saved ones. With settings.ErrReplaced they are the defaults (what is
// saved under the name was another repository's); with any other error
// they must not be used, nor the defaults: stop, and say err (fail closed).
// Without RepoIDs (no code host to read IDs from), the saved ones by name.
//
// Once this copy reads levels, the mode, Agent starts a day and Reviewers at
// once are the ones in force at levels: the saved row's copies stay as they
// were at the copy. Starting agents is paused when the row pauses it or the
// levels do (paused wins: pausing is never blocked). While levels can't be
// read, that is the error (nothing may be decided on the row's). Until this
// copy reads levels, it is the saved mode under the server file's mode: and
// its lock (fileMode).
func (s *Server) settingsChecked(ctx context.Context, repo string) (st settings.Settings, own bool, err error) {
	rid := s.readRepoID(ctx, repo)
	st, own, err = s.settingsAt(repo, rid)
	if settingsStop(err) {
		return st, own, err
	}
	if !s.levelsOn(ctx) {
		if m := fileMode(s.Config, st.Mode); m != st.ModeNow() {
			st.Mode = m
		}
		return st, own, err
	}
	lv, lerr := s.readLevels(ctx, repo, rid)
	if lerr != nil {
		return settings.Settings{}, false, lerr
	}
	if lv != nil {
		if m, ok := lv.eff.Get(levels.Mode).Value.(string); ok && m != st.ModeNow() {
			st.Mode = m
		}
		st = startsInForce(st, lv.eff)
	}
	return st, own, err
}

// startsInForce is st, a repository's saved settings, with Agent starts a
// day, Reviewers at once and Starting agents paused as in force at levels
// (eff): the levels' start budget and reviewers where they set them (else
// the server's: 0, as Settings reads it), and paused when the row or the
// levels pause starts.
func startsInForce(st settings.Settings, eff levels.Effective) settings.Settings {
	st.DailyStarts, st.ReviewParallel = 0, 0
	if r := eff.Get(levels.StartBudget); r.Set {
		st.DailyStarts, _ = r.Value.(int)
	}
	if r := eff.Get(levels.ReviewParallel); r.Set {
		st.ReviewParallel, _ = r.Value.(int)
	}
	if on, _ := eff.Get(levels.StartsPaused).Value.(bool); on {
		st.StartsPaused = true
	}
	return st
}
