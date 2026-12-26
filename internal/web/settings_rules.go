package web

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// The Rules page's one Save (#1286; ui design, "Saving is the same
// everywhere": "A form with several fields uses one Save/Discard bar at the
// bottom, never two Saves on one page").
//
// The page's typed fields, the rule lines (merge.html's #rules-form) and
// "How work is handed out" (settings.html, whose fields belong to
// #rules-form through their form attribute), go out in one post to
// POST …/settings with action save_all. Both parts are saved in one step
// (settings.Store.Update), each checked against the version it was shown
// with, or neither is: a part that changed since the page was shown saves
// nothing and comes back as it is now, with the other part kept as typed.
// Whatever either part loosens is listed in one "Looser:" confirmation
// (answered 409, as the brake's own "Looser:" is: nothing was saved), and
// nothing is saved until it comes back confirmed with those same lines.
// Discard reloads the page, which undoes both parts.
//
// The two forms' own addresses (POST …/settings/merge, and …/settings with
// action save or reset) keep working for their own callers.

// saveAllAction is the action of the Rules page's Save (and of "Use it"
// under its "Looser:" lines).
const saveAllAction = "save_all"

// handoutPart is how messages name the hand-out part of the Rules page.
const handoutPart = "the settings under “How work is handed out”"

// handoutVersion is the version of the hand-out settings in force for st
// over base (the fields "How work is handed out" shows): it changes
// whenever they do, whether or not the repository has its own settings.
func handoutVersion(st settings.Settings, base config.Config) string {
	st = st.Clean()
	c := st.Apply(base)
	list := func(l []string) []string {
		if len(l) == 0 {
			return nil
		}
		return l
	}
	b, _ := json.Marshal(struct {
		Label, Urgent, Strong, Light, Question string
		Focus                                  []string
		MinAgents, ClaimMinutes                int
		Hours                                  float64
		DocsTasks                              string
		Conflicts, BranchUpdates               bool
		DocsPaths, DocsWatch                   []string
		Notes, NotesPath, Instructions         string
		Planner                                string
		PlannerDaily                           int
		PlanLabel                              string
		FollowUpTasks                          bool
		Improver                               string
		ImproverDaily                          int
		Ideas                                  string
		QA, QAURL                              string
		Train                                  bool
		TrainSize                              int
		TrainsAtOnce                           string
		FoldersFirst                           bool
		RerunFailedOnMain, SkillsOnly          bool
	}{c.Tasks.Label, c.Tasks.UrgentLabel, c.Tasks.StrongLabel, c.Tasks.LightLabel, c.Tasks.QuestionLabel,
		list(c.Tasks.Focus), c.Pace.MinAgents, c.Leases.TTLMinutes, c.Pace.TargetMergeHours,
		strings.ToLower(strings.TrimSpace(c.DocsTasks)), c.ConflictsOn(), c.BranchUpdatesOn(), list(c.Docs.Paths), list(c.Docs.Watch),
		strings.ToLower(strings.TrimSpace(c.ReleaseNotes)), strings.TrimSpace(c.ReleaseNotesPath), st.Instructions,
		c.PlannerLevel(), c.PlannerDailyStarts(), c.Tasks.PlanLabel, c.PlannerFollowUpTasks,
		c.ImproverLevel(), c.ImproverDailyStarts(), c.IdeasLevel(), c.QALevel(), c.QAAddress(), c.TrainOn(), c.TrainSize(), levels.TrainsAtOnceInForce(c), c.FoldersFirstOn(), c.CI.RerunFailedOnMain, c.SkillsOnly})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12])
}

// applyHandout puts the hand-out fields of st (as handoutFromForm reads
// them) on cur, leaving everything else as it is.
func applyHandout(cur *settings.Settings, st settings.Settings) {
	cur.Label, cur.UrgentLabel, cur.StrongLabel, cur.LightLabel = st.Label, st.UrgentLabel, st.StrongLabel, st.LightLabel
	cur.QuestionLabel, cur.Instructions = st.QuestionLabel, st.Instructions
	cur.DocsTasks, cur.DocsWatch, cur.DocsPaths = st.DocsTasks, st.DocsWatch, st.DocsPaths
	cur.Conflicts, cur.BranchUpdates = st.Conflicts, st.BranchUpdates
	cur.ReleaseNotes, cur.ReleaseNotesPath = st.ReleaseNotes, st.ReleaseNotesPath
	cur.Focus, cur.NoFocus = st.Clean().Focus, st.NoFocus
	cur.ClaimMinutes, cur.TargetMergeHours = st.ClaimMinutes, st.TargetMergeHours
}

// plannerChoice is the planner setting, the most planner starts a day, the
// plan label and follow-up tasks, the ideas setting, and the improver
// setting and its starts a day, as a post from the Rules page sent them
// ("How work is handed out"; launch design, "The planner role",
// "Improver" and "Ideas without the owner"). A field
// not sent keeps what is saved. applyHandout leaves them alone, so the
// hand-out form's own address (action save), which doesn't send them,
// never changes them.
type plannerChoice struct {
	level              string
	daily              int
	hasLevel, hasDaily bool
	// planLabel is the plan label typed (empty: the server's).
	planLabel    string
	hasPlanLabel bool
	// followUps is "File follow-ups as tasks": the page sends a hidden
	// "no" before the box's "yes", so a box left empty still says no.
	followUps    bool
	hasFollowUps bool
	// improver and improverDaily are the improver's choice and starts a
	// day (#2407).
	improver                      string
	improverDaily                 int
	hasImprover, hasImproverDaily bool
	// qa and qaURL are the QA tester's choice and the app's address typed
	// (empty: the deploy fact's address).
	qa, qaURL     string
	hasQA, hasURL bool
	// ideas is who accepts idea issues: ask or decide (#2648).
	ideas    string
	hasIdeas bool
	// train and trainSize are merge.train (auto or off) and
	// merge.train_size as the page sent them (#5872).
	train             string
	trainSize         int
	hasTrain, hasSize bool
	// trainsAtOnce is merge.trains_at_once as the page sent it (#1170).
	trainsAtOnce    string
	hasTrainsAtOnce bool
	// foldersFirst is routing.folders_first: the page sends a hidden "no"
	// before the box's "yes", so a box left empty still says no (#6680).
	foldersFirst    bool
	hasFoldersFirst bool
	// skillsOnly is skills_only, sent as foldersFirst is (#965).
	skillsOnly    bool
	hasSkillsOnly bool
	// rerunFailedOnMain is ci.rerun_failed_on_main, sent as foldersFirst is
	// (#29).
	rerunFailedOnMain    bool
	hasRerunFailedOnMain bool
	// rerunShown is the value the page showed (the value in force across
	// the levels). Only a box that differs from it is saved, so an unchanged
	// save never pins a repository that follows a level above.
	rerunShown    bool
	hasRerunShown bool
}

// plannerFromForm reads the planner fields of a post, or says, in words,
// what to fix: a choice that isn't one of the planner's, or a number of
// starts outside the limits, is refused, never saved as something else.
// The field that can be read is kept in p either way, so a redraw shows it.
func plannerFromForm(r *http.Request) (p plannerChoice, problem string) {
	r.PostFormValue("planner") // parses the form, if not yet
	if r.PostForm.Has("planner_daily") {
		n, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("planner_daily")))
		if err != nil || n < config.MinPlannerDaily || n > config.MaxPlannerDaily {
			problem = fmt.Sprintf("Planner starts a day must be a whole number from %d to %d.", config.MinPlannerDaily, config.MaxPlannerDaily)
		} else {
			p.daily, p.hasDaily = n, true
		}
	}
	if r.PostForm.Has("planner") {
		v := strings.ToLower(strings.TrimSpace(r.PostFormValue("planner")))
		if !config.KnownPlanner(v) {
			problem = "Pick one of the planner choices."
		} else {
			p.level, p.hasLevel = v, true
		}
	}
	if r.PostForm.Has("plan_label") {
		// Its shape here: a label that can't be used would otherwise count
		// as the default and save as "Nothing changed". Clashes with the
		// other labels and hidden characters are checked before anything
		// is asked (settings.Settings.PlanLabelProblem) and when saved.
		v := strings.TrimSpace(labelFormValue(r, "plan_label"))
		if v != "" && config.BadQuestionLabel(v) {
			problem = fmt.Sprintf("The plan label must be 1 to %d characters, without commas.", config.MaxQuestionLabel)
		} else {
			p.planLabel, p.hasPlanLabel = v, true
		}
	}
	if r.PostForm.Has("train") {
		v := strings.ToLower(strings.TrimSpace(r.PostFormValue("train")))
		if v != config.TrainAuto && v != config.TrainOff {
			problem = "Pick on or off for the merge train."
		} else {
			p.train, p.hasTrain = v, true
		}
	}
	if r.PostForm.Has("train_size") {
		n, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("train_size")))
		if err != nil || n == 0 || config.TrainSizeError(n) != nil {
			problem = fmt.Sprintf("The most pull requests in a train must be a whole number from %d to %d.", config.MinTrainSize, config.MaxTrainSize)
		} else {
			p.trainSize, p.hasSize = n, true
		}
	}
	if r.PostForm.Has("trains_at_once") {
		v := strings.ToLower(strings.TrimSpace(r.PostFormValue("trains_at_once")))
		if v == "" || config.TrainsAtOnceError(v) != nil {
			problem = fmt.Sprintf("Pick Automatic or 1 to %d for the trains at once.", config.MaxTrainsAtOnce)
		} else {
			p.trainsAtOnce, p.hasTrainsAtOnce = v, true
		}
	}
	if r.PostForm.Has("improver_daily") {
		n, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("improver_daily")))
		if err != nil || n < config.MinImproverDaily || n > config.MaxImproverDaily {
			problem = fmt.Sprintf("Improver starts a day must be a whole number from %d to %d.", config.MinImproverDaily, config.MaxImproverDaily)
		} else {
			p.improverDaily, p.hasImproverDaily = n, true
		}
	}
	if r.PostForm.Has("improver") {
		v := strings.ToLower(strings.TrimSpace(r.PostFormValue("improver")))
		if !config.KnownImprover(v) {
			problem = "Pick one of the improver choices."
		} else {
			p.improver, p.hasImprover = v, true
		}
	}
	if r.PostForm.Has("qa") {
		v := strings.ToLower(strings.TrimSpace(r.PostFormValue("qa")))
		if !config.KnownQA(v) {
			problem = "Pick one of the QA tester choices."
		} else {
			p.qa, p.hasQA = v, true
		}
	}
	if r.PostForm.Has("qa_url") {
		v := strings.TrimSpace(r.PostFormValue("qa_url"))
		if config.QAURLError(v) != nil {
			problem = "The app's address must be a full https:// address with no user name or password, such as https://staging.example.com/. Fix it, or clear it to use your deploys' address."
		} else {
			p.qaURL, p.hasURL = v, true
		}
	}
	if r.PostForm.Has("ideas") {
		v := strings.ToLower(strings.TrimSpace(r.PostFormValue("ideas")))
		if !config.KnownIdeas(v) {
			problem = "Pick one of the choices for improvement ideas."
		} else {
			p.ideas, p.hasIdeas = v, true
		}
	}
	if vs, ok := r.PostForm["planner_follow_up_tasks"]; ok {
		on, readable := yesNo(vs)
		if readable {
			p.followUps, p.hasFollowUps = on, true
		} else {
			problem = "Tick or clear “File follow-ups as tasks”, then save."
		}
	}
	if r.PostForm.Has("rerun_failed_on_main_shown") {
		if on, readable := yesNo(r.PostForm["rerun_failed_on_main_shown"]); readable {
			p.rerunShown, p.hasRerunShown = on, true
		}
	}
	if r.PostForm.Has("rerun_failed_on_main") {
		on, readable := yesNo(r.PostForm["rerun_failed_on_main"])
		if readable {
			p.rerunFailedOnMain, p.hasRerunFailedOnMain = on, true
		} else {
			problem = "Tick or clear “Run main's failed jobs again once”, then save."
		}
	}
	if r.PostForm.Has("folders_first") {
		on, readable := yesNo(r.PostForm["folders_first"])
		if readable {
			p.foldersFirst, p.hasFoldersFirst = on, true
		} else {
			problem = "Tick or clear “Hand out tasks in folders with nothing open first”, then save."
		}
	}
	if r.PostForm.Has("skills_only") {
		on, readable := yesNo(r.PostForm["skills_only"])
		if readable {
			p.skillsOnly, p.hasSkillsOnly = on, true
		} else {
			problem = "Tick or clear “Only these skills”, then save."
		}
	}
	return p, problem
}

// apply puts p on st. A value equal to the one in force (st over base)
// keeps what is saved, so a repository that follows the server's planner
// setting keeps following it when only another field changed.
func (p plannerChoice) apply(st *settings.Settings, base config.Config) {
	c := st.Apply(base)
	if p.hasLevel && p.level != c.PlannerLevel() {
		st.Planner = p.level
	}
	if p.hasDaily && p.daily != c.PlannerDailyStarts() {
		st.PlannerDaily = p.daily
	}
	if p.hasPlanLabel {
		st.PlanLabel = p.planLabel // as the question label: empty is the server's
	}
	if p.hasFollowUps {
		st.PlannerFollowUpTasks = settings.OnlyTrue(p.followUps)
	}
	if p.hasImprover && p.improver != c.ImproverLevel() {
		st.Improver = p.improver
	}
	if p.hasImproverDaily && p.improverDaily != c.ImproverDailyStarts() {
		st.ImproverDaily = p.improverDaily
	}
	if p.hasQA && p.qa != c.QALevel() {
		st.QA = p.qa
	}
	// Emptied, it goes back to the deploy fact's address.
	if p.hasURL && p.qaURL != c.QAAddress() {
		st.QAURL = p.qaURL
	}
	if p.hasIdeas && p.ideas != c.IdeasLevel() {
		st.Ideas = p.ideas
	}
	// A value equal to the one in force keeps what is saved, so a
	// repository that follows the levels above keeps following them.
	mode, size := levels.TrainInForce(c)
	if p.hasTrain && p.train != mode {
		st.Train = p.train
	}
	if p.hasSize && p.trainSize != size {
		st.TrainSize = p.trainSize
	}
	if p.hasTrainsAtOnce && p.trainsAtOnce != levels.TrainsAtOnceInForce(c) {
		st.TrainsAtOnce = p.trainsAtOnce
	}
	// Likewise: a box equal to what is in force keeps what is saved.
	if p.hasFoldersFirst && p.foldersFirst != c.FoldersFirstOn() {
		st.FoldersFirst = &p.foldersFirst
	}
	// On is stricter: a box equal to what is in force keeps what is saved.
	if p.hasSkillsOnly && p.skillsOnly != c.SkillsOnly {
		st.SkillsOnly = &p.skillsOnly
	}
	// In force on the page: what it showed, else the repository's own value.
	rerunNow := c.CI.RerunFailedOnMain
	if p.hasRerunShown {
		rerunNow = p.rerunShown
	}
	if p.hasRerunFailedOnMain && p.rerunFailedOnMain != rerunNow {
		st.RerunFailedOnMain = &p.rerunFailedOnMain
	}
}

// rulesToSave is p, the rule lines sent, as saved over cur, the
// repository's settings: the brake ("Slow merging down") as the rule
// lines' own Save keeps it (saveMergePolicy). A choice equal to the value
// in force keeps what is saved, so an unset value stays inherited; a page
// without the brake (brakeSent false) keeps the saved values.
func rulesToSave(cur settings.Settings, p mergerule.Policy, brakeSent bool, base config.Config) mergerule.Policy {
	// merge.queue is on no form: as saved (#4719).
	p.Queue = savedQueue(cur.Merge)
	if !brakeSent {
		return p.WithBrake(cur.Merge).WithSwitches(cur.Merge)
	}
	inForce := cur.Apply(base).Merge
	return p.KeepBrakeInForce(cur.Merge, inForce).KeepSwitchesInForce(cur.Merge, inForce)
}

// saveAll handles the Rules page's Save (action save_all): the rule lines
// and the hand-out settings together, or neither. saveSettings has checked
// admin access fresh, that saved settings are loaded and that the
// repository's ID is known; inForce and own are what editChecked read.
func (s *Server) saveAll(w http.ResponseWriter, r *http.Request, repo string, inForce settings.Settings, own bool) {
	who, at := s.user(r), s.Now().UTC()
	base := s.Settings.Base
	p, rulesProblem := parsePolicy(r)
	// The Rules page sends no rule lines (Customize is the one editor for
	// them): the lines saved are kept exactly, read under the lock below
	// (keepSavedLines), never read as "no lines". Only lines sent are
	// checked here; the rest is checked with them there (looserChanges).
	lines := linesSent(r)
	if rulesProblem == "" && lines {
		if err := p.Validate(); err != nil {
			rulesProblem = err.Error()
		}
	}
	st, handoutProblem := s.handoutFromForm(r, repo, inForce, who, at)
	planner, plannerProblem := plannerFromForm(r)
	if handoutProblem == "" {
		handoutProblem = plannerProblem
	}
	if rulesProblem != "" || handoutProblem != "" {
		var parts []string
		if rulesProblem != "" {
			parts = append(parts, "In the rule lines: "+rulesProblem)
		}
		if handoutProblem != "" {
			parts = append(parts, "In “How work is handed out”: "+handoutProblem)
		}
		s.renderAll(w, r, repo, http.StatusUnprocessableEntity, false, false, "Nothing was saved. "+strings.Join(parts, " "), nil)
		return
	}
	// The rules a repository without its own follows: the server's, or
	// once levels are read, those in force from the levels above, as the
	// page showed them (mergeFormFor). The rule lines are compared with,
	// and saved over, these; the hand-out part keeps the server's base.
	rbase, err := s.rulesBase(r.Context(), repo)
	if err != nil {
		w.Header().Set("Retry-After", "60")
		s.renderAll(w, r, repo, http.StatusServiceUnavailable, false, false, "Nothing was saved: "+err.Error(), nil)
		return
	}
	sentRules, sentHandout := r.PostFormValue("v"), r.PostFormValue("hv")
	brakeSent := r.PostFormValue("brake") == "1"
	confirm := postedConfirm(r)
	var (
		staleRules, staleHandout     bool
		rulesChanged, handoutChanged bool
		renamed                      bool
		looser                       []string
		ask                          bool
		invalid, planInvalid         error
	)
	pick, hold := foldersSent(r), s.mergeHoldOf(r.Context(), repo)
	heldBefore := s.heldVersionsOf(r.Context(), repo)
	before, after, err := s.updateHeld(r.Context(), s.heldByOf(r), repo, func(cur *settings.Settings) {
		staleRules, staleHandout, rulesChanged, handoutChanged, renamed = false, false, false, false, false
		looser, ask, invalid, planInvalid = nil, false, nil, nil
		// Each part against the version it was shown with, re-read under
		// the lock. A version not sent counts as out of date (fail
		// closed): the part comes back as it is now.
		staleRules = sentRules == "" || sentRules != rulesVersion(cur.Apply(rbase).Merge, cur.Merge != nil)
		staleHandout = sentHandout == "" || sentHandout != handoutVersion(*cur, base)
		if staleRules || staleHandout {
			return
		}
		next := *cur
		// The rule lines: saved only when they change the rules in force,
		// so a repository that follows the server's rules keeps following
		// them when only the hand-out part changed.
		sent := p
		if !lines {
			sent = keepSavedLines(sent, *cur, rbase)
		}
		save := rulesToSave(*cur, sent, brakeSent, rbase)
		trial := *cur
		trial.Merge = &save
		curRules, nextRules := cur.Apply(rbase).Merge, trial.Apply(rbase).Merge
		if rulesChanged = !sameRules(curRules, nextRules); rulesChanged {
			var lines []string
			if _, lines, invalid = looserChanges(curRules, nextRules); invalid != nil {
				return
			}
			looser = append(looser, lines...)
			next.Merge = &save
		} else if cur.Merge != nil && save.Preset != cur.Merge.Preset && knownPreset(save.Preset) {
			// The same rules under the name of the preset picked ("Start
			// from" shows it): only the name is saved, nothing changes in
			// force. A repository following the server's rules keeps
			// following them.
			named := *cur.Merge
			named.Preset = save.Preset
			next.Merge, renamed = &named, true
		}
		// The folder lists beside the fresh-base rule (#498, #920).
		var folders []mergerule.Change
		if folders, invalid = pick.apply(&next, rbase, hold); invalid != nil {
			return
		}
		looser = append(looser, looserTexts(folders)...)
		rulesChanged = rulesChanged || len(folders) > 0
		// The hand-out settings: likewise only when they change what is
		// in force.
		withHandout := next
		applyHandout(&withHandout, st)
		planner.apply(&withHandout, base)
		// A box changed from what the page showed is a change of its own,
		// even when the repository's flattened value stays the same (an
		// organization's on, turned off here).
		rerunPicked := withHandout.RerunFailedOnMain != nil && (cur.RerunFailedOnMain == nil || *cur.RerunFailedOnMain != *withHandout.RerunFailedOnMain)
		if handoutChanged = rerunPicked || handoutVersion(withHandout, base) != handoutVersion(*cur, base); handoutChanged {
			// Checked with what this form doesn't show as it is now.
			st.MaxAgents, st.DailyStarts, st.MergepaceMerges = cur.MaxAgents, cur.DailyStarts, cur.MergepaceMerges
			looser = append(looser, s.questionLooser(*cur, withHandout)...)
			looser = append(looser, s.teamLooser(*cur, st)...)
			// The planner's lines always (the rest of the row is checked
			// when saved, more leniently for a saved row): only a plan
			// label that won't save is refused first, never asked about.
			if planInvalid = withHandout.PlanLabelProblem(*cur, base); planInvalid != nil {
				return
			}
			looser = append(looser, settings.PlannerLooser(cur.Apply(base), withHandout.Apply(base))...)
			looser = append(looser, settings.ImproverLooser(cur.Apply(base), withHandout.Apply(base))...)
			looser = append(looser, settings.QALooser(cur.Apply(base), withHandout.Apply(base))...)
			looser = append(looser, settings.IdeasLooser(cur.Apply(base), withHandout.Apply(base))...)
			looser = append(looser, settings.TrainLooser(cur.Apply(base), withHandout.Apply(base))...)
			looser = append(looser, settings.TrainsAtOnceLooser(cur.Apply(base), withHandout.Apply(base))...)
			looser = append(looser, settings.FoldersFirstLooser(cur.Apply(base), withHandout.Apply(base))...)
			looser = append(looser, settings.SkillsOnlyLooser(cur.Apply(base), withHandout.Apply(base))...)
			looser = append(looser, settings.RerunFailedOnMainLooser(cur.Apply(base), withHandout.Apply(base))...)
			next = withHandout
		}
		if !rulesChanged && !handoutChanged && !renamed {
			return
		}
		if len(looser) > 0 && confirm != looserKey(looser) {
			ask = true // never looser without "Looser:" first
			return
		}
		next.UpdatedBy, next.UpdatedAt = who, at
		*cur = next
	})
	switch {
	case err != nil:
		// Name the part the error is about when only one part changed (a
		// claim length out of range is the hand-out part's).
		msg := "Nothing was saved: " + err.Error()
		var held *heldSaveError
		if !errors.Is(err, settings.ErrRepoIDUnknown) && !errors.As(err, &held) {
			switch {
			case handoutChanged && !rulesChanged:
				msg = "Nothing was saved. In “How work is handed out”: " + err.Error()
			case rulesChanged && !handoutChanged:
				msg = "Nothing was saved. In the rule lines: " + err.Error()
			}
		}
		s.renderAll(w, r, repo, saveErrCode(w, err), false, false, msg, nil)
		return
	case invalid != nil:
		s.renderAll(w, r, repo, http.StatusUnprocessableEntity, false, false, "Nothing was saved. In the rule lines: "+invalid.Error(), nil)
		return
	case planInvalid != nil:
		s.renderAll(w, r, repo, http.StatusUnprocessableEntity, false, false, "Nothing was saved. In “How work is handed out”: "+planInvalid.Error(), nil)
		return
	case staleRules || staleHandout:
		what, they := "the merge rules", "They now show"
		switch {
		case staleRules && staleHandout:
			what, they = "the merge rules and "+handoutPart, "Both now show"
		case staleHandout:
			what = handoutPart
		}
		s.renderAll(w, r, repo, http.StatusConflict, staleRules, staleHandout,
			"Nothing was saved: "+what+" changed since you opened the page. "+they+" as they are now; change them again if you still want to, then press Save.", nil)
		return
	case ask:
		// Nothing was saved yet: 409, as the brake's "Looser:" answers
		// (saveMergePolicy).
		s.renderAll(w, r, repo, http.StatusConflict, false, false, "", looser)
		return
	}
	to := repoPath(repo) + "/rules?saved=" + savedAll
	if !rulesChanged && !handoutChanged {
		// Only a preset's name saved at most: the rules in force are the
		// same, so "Nothing changed." still holds.
		http.Redirect(w, r, to+"&unchanged=1#save-bar", http.StatusSeeOther)
		return
	}
	for _, l := range looser {
		s.Log.Info("settings change", "repo", repo, "by", who, "change", l)
	}
	if rulesChanged {
		was, now := before.Apply(rbase).Merge, after.Apply(rbase).Merge
		for _, c := range mergerule.ReviewChanges(was, now) {
			s.Log.Info("merge rules change", "repo", repo, "by", who, "change", c.Text)
			to += "&review=" + c.Kind
		}
		for _, c := range append(mergerule.BrakeChanges(was, now), mergerule.SwitchChanges(was, now)...) {
			s.Log.Info("merge rules change", "repo", repo, "by", who, "change", c.Text)
		}
		s.forgetMerge(repo)
		s.forgetRulesFacts(repo) // read under the rules before
		s.queueRepoChecks(repo)  // open pull requests may change verdict
		s.Log.Info("merge rules saved", "repo", repo, "by", who)
	}
	if handoutChanged {
		// The planner setting, either way (raising it was confirmed with
		// its "Looser:" lines, logged above).
		was, now := before.Apply(base), after.Apply(base)
		if was.PlannerLevel() != now.PlannerLevel() || was.PlannerDailyStarts() != now.PlannerDailyStarts() {
			s.Log.Info("planner change", "repo", repo, "by", who, "from", was.PlannerLevel(), "to", now.PlannerLevel(),
				"daily_from", was.PlannerDailyStarts(), "daily_to", now.PlannerDailyStarts())
		}
		// The improver setting likewise (turning it on was confirmed).
		if was.ImproverLevel() != now.ImproverLevel() || was.ImproverDailyStarts() != now.ImproverDailyStarts() {
			s.Log.Info("improver change", "repo", repo, "by", who, "from", was.ImproverLevel(), "to", now.ImproverLevel(),
				"daily_from", was.ImproverDailyStarts(), "daily_to", now.ImproverDailyStarts())
		}
		// The QA tester likewise (turning it on was confirmed).
		if was.QALevel() != now.QALevel() || was.QAAddress() != now.QAAddress() {
			s.Log.Info("qa tester change", "repo", repo, "by", who, "from", was.QALevel(), "to", now.QALevel(),
				"address_changed", was.QAAddress() != now.QAAddress())
		}
		// The ideas setting likewise (turning it to decide was confirmed).
		if was.IdeasLevel() != now.IdeasLevel() {
			s.Log.Info("ideas change", "repo", repo, "by", who, "from", was.IdeasLevel(), "to", now.IdeasLevel())
		}
		s.Log.Info("settings saved", "repo", repo, "by", who)
	}
	s.afterSettings(repo)
	to += s.savedChangedQuery(r.Context(), repo, heldBefore, before, after, rbase)
	http.Redirect(w, r, to+"#save-bar", http.StatusSeeOther)
}

// knownPreset reports whether name is one of the presets "Start from"
// offers, or empty (Custom): a name sent by hand is never saved.
func knownPreset(name string) bool {
	if name == "" {
		return true
	}
	_, ok := mergerule.Preset(name)
	return ok
}

// renderAll shows the Rules page after its Save saved nothing, with code:
// problem (or, with looser, the "Looser:" lines to confirm) in the
// Save/Discard bar. A part that is out of date (staleRules, staleHandout)
// shows as it is now; the other keeps what was sent.
func (s *Server) renderAll(w http.ResponseWriter, r *http.Request, repo string, code int, staleRules, staleHandout bool, problem string, looser []string) {
	mf := s.mergeFormFor(r, repo, true)
	if staleRules {
		mf.AdvancedOpen = true
	} else {
		s.postedRules(r, mf)
	}
	var sf *settingsForm
	if staleHandout {
		sf = s.formFor(r, repo)
		sf.Open = true
	} else {
		sf = s.postedHandout(r, repo)
	}
	sf.BarProblem = problem
	if len(looser) > 0 {
		sf.Looser, sf.Confirm, sf.ConfirmAction = looser, looserKey(looser), saveAllAction
	}
	if code != http.StatusOK {
		w.WriteHeader(code)
	}
	s.renderRules(w, r, repo, mf, sf)
}

// postedMergeForm is the merge rules form for showing the Rules page, with
// the rule lines as a post from the page sent them (postedRules).
func (s *Server) postedMergeForm(r *http.Request, repo string) *mergeForm {
	f := s.newMergeForm(r, repo)
	s.postedRules(r, f)
	return f
}

// postedRules puts the rule lines a post from the Rules page sent on f,
// when they differ from f's (shown as changes not saved yet), and keeps
// the version the page was shown with, so its Save still checks against
// it. A post without the rule lines (a caller of the hand-out form's own
// address) leaves f as it is.
//
// The Rules page itself sends no rule lines (Customize is the one editor
// for them), only the rest of the form (brake=1 marks it): the lines stay
// as f has them, never read as "no lines".
func (s *Server) postedRules(r *http.Request, f *mergeForm) {
	if r.Method != http.MethodPost || r.PostForm == nil {
		return
	}
	lines := linesSent(r)
	if !lines && r.PostFormValue("brake") != "1" {
		return
	}
	if v := r.PostFormValue("v"); v != "" {
		f.Version = v
	}
	p, problem := parsePolicy(r)
	if !lines {
		p = keepLines(p, f.Policy)
	}
	if problem != "" || !sameRules(p, f.Policy) {
		f.Policy, f.Dirty, f.AdvancedOpen = p, true, true
		f.brakeChoices()
		f.ReviewerPicks = s.reviewerPicksFor(f.Repo, p.Reviewers)
	}
}

// postedHandout is the hand-out form for showing the Rules page, with the
// fields as a post from the page sent them (it sends handout=1), so a
// change made in one part survives a redraw caused by the other. A number
// that can't be read stays as saved; the post itself says what to fix.
func (s *Server) postedHandout(r *http.Request, repo string) *settingsForm {
	f := s.formFor(r, repo)
	if r.Method != http.MethodPost || r.PostFormValue("handout") != "1" {
		return f
	}
	was := handoutVersion(f.Settings, s.Settings.Base)
	st, _ := s.handoutFromForm(r, repo, f.Settings, "", time.Time{})
	if _, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("claim_minutes"))); err != nil {
		st.ClaimMinutes = f.ClaimMinutes
	}
	if _, err := strconv.ParseFloat(strings.TrimSpace(r.PostFormValue("target_merge_hours")), 64); err != nil {
		st.TargetMergeHours = f.TargetMergeHours
	}
	applyHandout(&f.Settings, st)
	p, _ := plannerFromForm(r) // the post itself says what to fix
	p.apply(&f.Settings, s.Settings.Base)
	if v := r.PostFormValue("hv"); v != "" {
		f.Version = v
	}
	f.Open = f.Open || handoutVersion(f.Settings, s.Settings.Base) != was
	return f
}

// reviewChangesShown are the review.other_person lines a Save names after
// "Saved." (?review=looser or stricter), as the rules page shows them.
func reviewChangesShown(kind string) []mergerule.Change {
	on := mergerule.Policy{Review: mergerule.Review{OtherPerson: true}}
	switch kind {
	case mergerule.ChangeLooser:
		return mergerule.ReviewChanges(on, mergerule.Policy{})
	case mergerule.ChangeStricter:
		return mergerule.ReviewChanges(mergerule.Policy{}, on)
	}
	return nil
}

// yesNo reads a tick-box's posted values: "yes" ticks it, "no" clears it,
// and anything else is unreadable.
func yesNo(vs []string) (on, readable bool) {
	readable = true
	for _, v := range vs {
		switch v {
		case "no":
		case "yes":
			on = true
		default:
			readable = false
		}
	}
	return on, readable
}
