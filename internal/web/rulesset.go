package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/match"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/wording"
)

// setRow is one line of "Set for you" on the Rules page (ui design, "Rules
// and settings without typing", build step 1): what Mergepace worked out
// or uses, read-only. From marks a value that comes from the server;
// Link and Href are the one way on, when there is one.
type setRow struct {
	Name, Text string
	From       string
	Link, Href string
	// Control is the row's control for admins, saved at once (build step
	// 5): setBudget (Picks, and Value under "Other"), setAgents (a
	// stepper: Value between Min and Max; setReviewers is one too) or setMerges (a switch: On,
	// Disabled when the server has merging off everywhere). "" for none.
	Control  string
	Picks    []budgetPick
	Value    int
	Min, Max int
	// Version is the version a control sends when it isn't the page's
	// (setReviewers: the usage settings', which cover it).
	Version  string
	Other    bool // the budget isn't one of the picks: "Other" shown open
	On       bool
	Disabled bool
	// Found is what was found in the repository's files, under the risky
	// files row; nil on any other row.
	Found *foundView
}

// limitsCard is the Rules page's one-line card "How much agents may do":
// the limits in force, and the link to where they are changed.
type limitsCard struct{ Text, Href string }

// limitsLine is the limits in one line, in the design's words.
func limitsLine(agents, reviewers, starts int) string {
	return strconv.Itoa(agents) + " at once · " + plural(reviewers, "reviewer", "reviewers") + " · " +
		plural(starts, "agent start", "agent starts") + " a day"
}

// budgetPick is one of the budget's choices.
type budgetPick struct {
	N  int
	On bool
}

// budgetPicks are the budget's choices (agent starts a day); "Other" takes
// any number from 1 to settings.MaxDailyStarts.
var budgetPicks = []int{12, 24, 48, 96}

// The actions of the "Set for you" controls (posted to the settings
// address, with the version the page showed).
const (
	setBudget = "budget"
	setAgents = "most_agents"
	// setFewest is "Fewest agents at once" (min_agents), the stepper beside
	// the most (#3037).
	setFewest = "fewest_agents"
	setMerges = "merges"
	// setFoundOff and setFoundOn are "Don't treat as risky" and "Treat as
	// risky again" on a found entry.
	setFoundOff = "found_off"
	setFoundOn  = "found_on"
	// setReviewers is "Reviewers at once" (review.parallel), from the
	// Overview's "Raise the limit" (#883). It is sent with the version
	// limitVersion gives, since setVersion doesn't cover it.
	setReviewers = "review_parallel"
)

// savedSet is ?saved= after a "Set for you" control saved.
const savedSet = "set"

// setState is what the "Set for you" controls show besides the rows.
type setState struct {
	// Version is the version of the values the controls show, sent with
	// every change (setVersion).
	Version string
	// Saved: the change just made was saved; Unchanged: it changed nothing.
	Saved, Unchanged bool
	// Stale: the values changed since the page was shown; nothing was saved.
	Stale   bool
	Problem string
	Confirm *setConfirm
	// Limits is the one-line card "How much agents may do" under the merge
	// choice (#3135); nil while the settings can't be read.
	Limits *limitsCard
}

// setConfirm is the "Looser:" confirmation of a control's change: "Use it"
// sends Field=Value back with Action and the version it confirmed.
type setConfirm struct {
	Action, Field, Value string
	Lines                []string
	// Version is the version Lines were worked out against: "Use it"
	// sends it, so it saves only if nothing changed in between.
	Version string
}

// setVersion is the version of what "Set for you" changes in cfg, the
// settings in force: it changes whenever one of them does.
func setVersion(cfg config.Config) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d|%d|%d|%t", cfg.Pace.DailyStarts, cfg.Pace.MinAgents, cfg.Pace.MaxAgents, cfg.Merging.Enabled)))
	return hex.EncodeToString(sum[:12])
}

// riskyGroups name what the risky-files list covers, in the design's words.
const riskyGroups = "sign-in, keys, merge rules, database changes, CI files…"

// setForYou is "Set for you" for repo, under policy (the rules the page
// shows) and the merge rules form f (for "Require Mergepace's check").
// The settings are those the forms show (editChecked: the repository with
// its current ID; a replaced one has the server's). While the ID can't be
// checked there are no rows: the page says why (the forms' problem).
func (s *Server) setForYou(ctx context.Context, repo string, policy mergerule.Policy, f *mergeForm) []setRow {
	cfg := s.Config
	var st settings.Settings
	custom := false
	if s.Settings != nil {
		var err error
		st, custom, err = s.editChecked(ctx, repo)
		if editStop(err) {
			return nil
		}
		// The agents at once in force through the levels, as the save
		// compares them (setInForce): while they can't be read, no rows
		// (the forms say why: mergeFormFor reads the same levels).
		base, inForce, err := s.usageBase(ctx, repo)
		if err != nil {
			return nil
		}
		cfg = s.setInForce(ctx, st, custom, base, inForce)
	}
	if f != nil {
		f.Set.Version = setVersion(cfg)
	}
	var off []string
	if custom {
		off = st.RiskyFoundOff
	}
	risky := s.riskyRow(ctx, repo, policy)
	risky.Found = s.foundView(ctx, repo, policy, off, f != nil && f.CanEdit && !f.Loading && !f.Moving)
	if f != nil {
		risky.Found.EditNote = f.EditNote
	}
	rows := []setRow{risky, s.testsRow(repo)}

	rows = append(rows, s.labelsRow(ctx, repo, cfg.Tasks.Label, cfg.Tasks.QuestionLabel, f != nil && f.CanEdit && !f.Moving))

	// The limits have one home, Team › How much agents may do (#3135):
	// Rules shows what is in force in one line and links there.
	if f != nil {
		f.Set.Limits = &limitsCard{Text: limitsLine(cfg.Pace.MaxAgents, st.Reviewers(), cfg.Pace.DailyStarts),
			Href: repoPath(repo) + "/agents?open=atonce"}
	}

	merges := setRow{Name: "Mergepace merges", Text: "On: Mergepace merges the agents' pull requests these rules allow, once tests pass.",
		Control: setMerges, On: cfg.Merging.Enabled}
	if !cfg.Merging.Enabled {
		merges.Text = "Off: an agent merges the pull requests these rules allow."
	}
	if s.Settings != nil && !s.Settings.Base.Merging.Enabled {
		merges.Text, merges.Disabled = "Off: this server has it off for every repository.", true
	}
	if !custom || st.MergepaceMerges == nil {
		merges.From = "set by whoever runs Mergepace"
	}
	rows = append(rows, merges)

	instr := setRow{Name: "Instructions for agents", Text: "From your AGENTS.md (or CLAUDE.md), plus Mergepace's role instructions."}
	if custom && st.Instructions != "" && st.Instructions != settings.DefaultInstructions {
		instr.Text = "From your AGENTS.md (or CLAUDE.md), plus Mergepace's role instructions and your own task text."
	}
	rows = append(rows, instr)

	if row, ok := enforceRow(f); ok {
		rows = append(rows, row)
	}
	return rows
}

// riskyRow says how many files of the repository the risky-files list
// matches, from the pickers' cached tree ("at least N" when not every file
// is kept). When the tree can't be read, it counts the list's patterns.
func (s *Server) riskyRow(ctx context.Context, repo string, policy mergerule.Policy) setRow {
	if t, ok := s.cachedRiskyTree(ctx, repo); ok {
		n, atLeast := s.riskyCount(repo, t, policy)
		count := plural(n, "file", "files")
		if atLeast {
			count = "at least " + count
		}
		return setRow{Name: "Risky files", Text: "Found " + count + " in this repository that the risky-files list matches: " + riskyGroups}
	}
	seen := map[string]bool{}
	for _, p := range policy.RiskyPaths() {
		seen[p] = true
	}
	return setRow{Name: "Risky files", Text: plural(len(seen), "pattern", "patterns") + " in the risky-files list: " + riskyGroups}
}

// labelsRow is the Labels row: the task and question labels, which of
// them the repository is missing, and the one way on. Whether a label is
// there comes from what Mergepace already read: the repository's labels
// as the Rules page's pickers cache them (admins only, as the pickers
// read them), else the Setup checks' task label row, which knows both
// labels. Nothing new is read for it. A missing task label is created
// from Setup; a missing question label is added on the code host by an
// admin (others are told to ask one).
func (s *Server) labelsRow(ctx context.Context, repo, task, question string, canEdit bool) setRow {
	row := setRow{Name: "Labels", Text: fmt.Sprintf("%s for tasks, %s for questions.", quoted(task), quoted(question))}
	onHost := func() {
		row.Link, row.Href = "Open on "+hostName+" ↗", s.hostPage(codehost.PageLabels, repo, s.repoURL(repo))
	}
	taskMissing, questionMissing, known := s.labelsMissing(ctx, repo, task, question, canEdit)
	switch {
	case taskMissing && questionMissing:
		row.Text += fmt.Sprintf(" Both are missing on %s.", hostName)
	case taskMissing:
		row.Text += fmt.Sprintf(" The task label %s is missing on %s.", quoted(task), hostName)
	case questionMissing && !canEdit:
		row.Text += fmt.Sprintf(" The question label %s is missing on %s: ask an admin of the repository to add it there.", quoted(question), hostName)
		return row
	case questionMissing:
		row.Text += fmt.Sprintf(" The question label %s is missing on %s: add it there.", quoted(question), hostName)
		onHost()
		return row
	case known:
		return row
	default:
		row.Text += fmt.Sprintf(" Mergepace only reads labels here: add any that are missing on %s.", hostName)
		onHost()
		return row
	}
	// The task label first: Setup creates it (its card says how when
	// Mergepace can't); the question label's row comes back after.
	row.Link, row.Href = "Create the task label on Setup", "/r/"+repo+"/setup#setup-"+setupcheck.KeyTaskLabel
	return row
}

// labelsMissing says which of task and question repo is missing, from the
// cached label list when canEdit (the Rules page reads it for admins
// anyway), else from the Setup checks' task label row. known is true when
// both are known to be there or missing; a label that couldn't be read is
// never taken as there.
func (s *Server) labelsMissing(ctx context.Context, repo, task, question string, canEdit bool) (taskMissing, questionMissing, known bool) {
	if canEdit && s.pickerSource(repo) != nil {
		// A slow code host doesn't hold the whole page: past the wait,
		// the row says it doesn't know.
		ctx, cancel := context.WithTimeout(ctx, s.labelsWaitFor())
		defer cancel()
		if labels, ok := s.pickerLabels(ctx, repo); ok {
			has := func(l string) bool {
				// Label names on a code host don't differ by case alone.
				return slices.ContainsFunc(labels, func(x string) bool { return strings.EqualFold(x, l) })
			}
			return !has(task), !has(question), true
		}
	}
	if s.Setup == nil {
		return false, false, false
	}
	rows, _, ok := s.Setup.Latest(repo)
	if !ok {
		return false, false, false
	}
	for _, r := range rows {
		if r.Key != setupcheck.KeyTaskLabel {
			continue
		}
		// The task label is there when its row is done, or only the
		// issues are missing; unknown otherwise. It counts only when the
		// check read this one: a renamed label waits for the next check.
		taskRead := strings.EqualFold(strings.TrimSpace(r.Label), strings.TrimSpace(task))
		taskMissing = taskRead && labelMissing(r)
		taskKnown := taskRead && (taskMissing || labelThere(r))
		// The question label counts only when the check read this one.
		questionKnown := r.QuestionExists != setupcheck.NotRead && strings.EqualFold(strings.TrimSpace(r.Question), strings.TrimSpace(question))
		questionMissing = questionKnown && r.QuestionExists == setupcheck.No
		return taskMissing, questionMissing, taskKnown && questionKnown
	}
	return false, false, false
}

// labelsWaitDefault is how long the Rules page waits for the label list
// before its Labels row says it doesn't know.
const labelsWaitDefault = 2 * time.Second

// labelsWaitFor is how long the Rules page waits for the label list.
func (s *Server) labelsWaitFor() time.Duration {
	if s.labelsWait != 0 {
		return s.labelsWait
	}
	return pageWait(labelsWaitDefault)
}

// testsRow is Setup's "Tests run on pull requests", in a line.
func (s *Server) testsRow(repo string) setRow {
	row := setRow{Name: "Tests", Text: "Not checked yet. Setup checks it within a few minutes.", Link: "Setup", Href: "/r/" + repo + "/setup"}
	if s.Setup == nil {
		return row
	}
	rows, _, ok := s.Setup.Latest(repo)
	if !ok {
		return row
	}
	for _, r := range rows {
		if r.Key != setupcheck.KeyTests {
			continue
		}
		switch {
		case r.State == setupcheck.Done:
			return setRow{Name: "Tests", Text: "Found: " + r.Detail}
		case r.State == setupcheck.Problem && r.Problem == "no_tests":
			row.Text = "No tests found yet: nothing merges until tests run."
		case r.State == setupcheck.Problem:
			row.Text = r.Title + "."
		}
		return row
	}
	return row
}

// enforceRow is "Require Mergepace's check" (ui design, "One name for each
// thing"): on or off, with a link of the same name taking people to the
// button below while it is off. ok is false when Mergepace
// posts no check here (no GitHub App).
func enforceRow(f *mergeForm) (setRow, bool) {
	if f == nil || !f.CheckOn {
		return setRow{}, false
	}
	row := setRow{Name: "Require Mergepace's check"}
	switch {
	case f.CheckRefused:
		row.Text = "Off: GitHub refused Mergepace's check here."
	case f.Require == "yes":
		row.Text = "On: GitHub refuses any merge these rules don't allow."
	case f.Require == "plan":
		row.Text = "Off: GitHub offers it here only with a paid plan, or once the repository is public."
	case f.Require == "":
		// GitHub couldn't say: never a confident "Off".
		row.Text = "Can't check right now. Reload the page in a minute."
	case f.Require == "other_app":
		row.Text = "Off: GitHub requires a check of this name from another app, so merges are blocked."
	case f.Require == "unpinned":
		row.Text = "Off: required, but not tied to the Mergepace app, so a job with the same name can pass it."
	default:
		row.Text = "Off: GitHub would still allow a merge these rules refuse."
	}
	if f.Require != "yes" && f.Require != "plan" && f.Require != "" && !f.CheckRefused && f.CanRequire {
		row.Link, row.Href = "Require Mergepace's check", "#enforce"
	}
	return row, true
}

// quoted is a label name as the page shows it.
func quoted(label string) string { return "“" + label + "”" }

// hours is "an hour", "2 hours" or "1.5 hours".
func hours(h float64) string {
	if h == 1 {
		return "an hour"
	}
	return strconv.FormatFloat(h, 'f', -1, 64) + " hours"
}

// plural is "1 pattern" or "21 patterns".
var plural = wording.Count

// setInForce is what "Set for you" shows and saves over for a repository
// with settings st (custom: its own are saved), from usageBase's base and
// inForce: st over base, and once levels are read, the most (and fewest)
// agents at once in force through them (project, organization, the
// repository's level), not the row's own copy, as usageNow reads them. So
// the Overview's "Raise the limit" and the Rules page's controls start
// from the number the person sees (#2859).
func (s *Server) setInForce(ctx context.Context, st settings.Settings, custom bool, base, inForce config.Config) config.Config {
	cfg := base
	if custom {
		cfg = st.Apply(base)
	}
	if s.levelsOn(ctx) {
		cfg.Pace.MinAgents, cfg.Pace.MaxAgents = inForce.Pace.MinAgents, inForce.Pace.MaxAgents
	}
	return cfg
}

// isSetAction reports whether action is one of the "Set for you" controls.
func isSetAction(action string) bool {
	return action == setBudget || action == setAgents || action == setFewest || action == setMerges || action == setReviewers || action == setFoundOff || action == setFoundOn
}

// limitVersion is the version an Overview "Raise the limit" sends (#883):
// setVersion for the start budget and the most agents, and for "Reviewers
// at once" the version of the usage settings, which covers it.
func limitVersion(action string, cfg config.Config, reviewers int) string {
	if action == setReviewers {
		return usageVersion(cfg, reviewers)
	}
	return setVersion(cfg)
}

// saveSetting handles a "Set for you" control (ui design, "Rules and
// settings without typing": "Steppers, budget choices and switches save at
// once under the same version and fresh-admin check"). Admin access is
// checked fresh; the change is made only when the version sent is still
// the one in force, re-read under the settings lock. A change that loosens
// anything (more starts, more agents, merging on) shows the "Looser:"
// lines first and saves only once "Use it" sends the same version back
// with confirm. A change to what is already in force saves nothing, so a
// double click saves once.
func (s *Server) saveSetting(w http.ResponseWriter, r *http.Request, repo, action string) {
	fail := func(code int, problem string) {
		s.renderSet(w, r, repo, code, setState{Problem: problem})
	}
	if ok, problem := s.mayEdit(r.Context(), r, repo); !ok {
		if problem != "" {
			fail(http.StatusServiceUnavailable, problem)
			return
		}
		fail(http.StatusForbidden, "Only the repository's admins can change its settings.")
		return
	}
	if !s.settingsReady() {
		fail(http.StatusServiceUnavailable, "Saved settings are still loading. Try again in a minute.")
		return
	}
	if _, _, err := s.editChecked(r.Context(), repo); editStop(err) {
		w.Header().Set("Retry-After", "60")
		fail(http.StatusServiceUnavailable, err.Error())
		return
	}

	if action == setFoundOff || action == setFoundOn {
		s.saveFoundOff(w, r, repo, action)
		return
	}

	// What the control asks for.
	var field, value string
	var n int
	switch action {
	case setBudget, setAgents:
		field = "daily_starts"
		lo, hi := 1, settings.MaxDailyStarts
		if action == setAgents {
			field, hi = "max_agents", settings.MaxAgents
		}
		value = strings.TrimSpace(r.PostFormValue(field))
		var err error
		if n, err = strconv.Atoi(value); err != nil || n < lo || n > hi {
			what := "Agent starts a day"
			if action == setAgents {
				what = "Most agents at once"
			}
			fail(http.StatusUnprocessableEntity, fmt.Sprintf("Nothing was saved: %s must be from %s to %s.", what, wording.Thousands(lo), wording.Thousands(hi)))
			return
		}
	case setFewest:
		field = "min_agents"
		value = strings.TrimSpace(r.PostFormValue(field))
		var err error
		if n, err = strconv.Atoi(value); err != nil || n < 1 || n > settings.MaxAgents {
			fail(http.StatusUnprocessableEntity, fmt.Sprintf("Nothing was saved: Fewest agents at once must be from 1 to %d.", settings.MaxAgents))
			return
		}
	case setReviewers:
		field = "review_parallel"
		value = strings.TrimSpace(r.PostFormValue(field))
		var err error
		if n, err = strconv.Atoi(value); err != nil || n < settings.MinReviewParallel || n > settings.MaxReviewParallel {
			fail(http.StatusUnprocessableEntity, fmt.Sprintf("Nothing was saved: Reviewers at once must be from %d to %d.", settings.MinReviewParallel, settings.MaxReviewParallel))
			return
		}
	case setMerges:
		field, value = "mergepace_merges", r.PostFormValue("mergepace_merges")
		if value != "on" && value != "off" {
			fail(http.StatusUnprocessableEntity, "Nothing was saved. Reload the page and try again.")
			return
		}
		if value == "on" && !s.Settings.Base.Merging.Enabled {
			fail(http.StatusUnprocessableEntity, "Nothing was saved: this server has Mergepace merging off for every repository (merging.enabled in its .mergepace.yml).")
			return
		}
	}

	sent, confirmed := r.PostFormValue("v"), r.PostFormValue("confirm") == "1"
	by, at := s.user(r), s.Now().UTC()
	// The agents at once in force through the levels (#2859): the page
	// and the Overview showed them, so the save compares with them too.
	// While they can't be read, nothing is saved (fail closed).
	base, inForce, err := s.usageBase(r.Context(), repo)
	if err != nil {
		w.Header().Set("Retry-After", "60")
		fail(http.StatusServiceUnavailable, "Nothing was saved: the settings in force can't be read just now. Try again in a minute.")
		return
	}
	type result int
	const (
		saved result = iota
		unchanged
		stale
		confirm
		refused
	)
	var (
		out     result
		lines   []string
		problem string
	)
	_, _, err = s.updateHeld(r.Context(), s.heldByOf(r), repo, func(st *settings.Settings) {
		lines, problem = nil, ""
		was, wasRev := s.setInForce(r.Context(), *st, true, base, inForce), st.Reviewers()
		next := *st
		switch action {
		case setBudget:
			next.DailyStarts = n
		case setAgents:
			next.MaxAgents = n
		case setFewest:
			next.MinAgents = n
		case setReviewers:
			next.ReviewParallel = n
		case setMerges:
			if value == "on" {
				next.MergepaceMerges = nil // the server's: on
			} else {
				off := false
				next.MergepaceMerges = &off
			}
		}
		now, nowRev := s.setInForce(r.Context(), next, true, base, inForce), next.Reviewers()
		if action == setAgents {
			now.Pace.MaxAgents = n // saved at the repository's level too (updateHeld)
		}
		if action == setFewest {
			now.Pace.MinAgents = n
		}
		switch {
		case limitVersion(action, now, nowRev) == limitVersion(action, was, wasRev):
			// Already so: a second click, or someone else made the same
			// change. Nothing to save.
			out = unchanged
			return
		case sent != limitVersion(action, was, wasRev):
			out = stale
			return
		case action == setAgents && n < was.Pace.MinAgents:
			out, problem = refused, fmt.Sprintf("Nothing was saved: Most agents at once can't be below the fewest (%d). Lower “Fewest agents at once” on Team › How much agents may do first.", was.Pace.MinAgents)
			return
		case action == setFewest && n > was.Pace.MaxAgents:
			out, problem = refused, fmt.Sprintf("Nothing was saved: Fewest agents at once can't be above the most (%d). Pick %d or less, or raise “Most agents at once” first.", was.Pace.MaxAgents, was.Pace.MaxAgents)
			return
		}
		lines = settings.UsageLooser(was, wasRev, now, nowRev)
		if len(lines) > 0 && !confirmed {
			out = confirm
			return
		}
		out = saved
		next.UpdatedBy, next.UpdatedAt = by, at
		*st = next
	})
	switch {
	case err != nil:
		code, msg, _ := heldRefused(err, saveErrCode(w, err))
		fail(code, msg)
		return
	case out == refused:
		fail(http.StatusUnprocessableEntity, problem)
		return
	case out == stale:
		s.renderSet(w, r, repo, http.StatusConflict, setState{Stale: true})
		return
	case out == confirm:
		s.renderSet(w, r, repo, http.StatusOK, setState{Confirm: &setConfirm{Action: action, Field: field, Value: value, Lines: lines, Version: sent}})
		return
	}
	to := repoPath(repo) + "/rules?saved=" + savedSet
	if out == unchanged {
		to += "&unchanged=1"
	} else {
		for _, l := range lines {
			s.Log.Info("settings change", "repo", repo, "by", by, "change", l)
		}
		s.Log.Info("settings saved", "repo", repo, "by", by, "setting", action)
		s.afterSettings(repo)
	}
	if r.Header.Get("HX-Request") == "true" {
		// With script, the answer is "Set for you" read after the save, so
		// every row says the new value at once (#2927), not a redirect the
		// browser may answer from what it kept.
		w.Header().Set("Cache-Control", "no-store")
		s.renderSet(w, r, repo, http.StatusOK, setState{Saved: out != unchanged, Unchanged: out == unchanged})
		return
	}
	http.Redirect(w, r, to+"#set-for-you", http.StatusSeeOther)
}

// renderSet shows the Rules page with st on "Set for you", with code. With
// script, htmx swaps in only "Set for you" and drops 4xx and 5xx answers,
// so there the answer is 200: a click always says what happened.
func (s *Server) renderSet(w http.ResponseWriter, r *http.Request, repo string, code int, st setState) {
	f := s.newMergeForm(r, repo)
	f.Set = st
	if r.Header.Get("HX-Request") != "true" && code != http.StatusOK {
		w.WriteHeader(code)
	}
	s.renderRules(w, asSaveAnswer(r), repo, f, nil)
}

// foundView is what "Set for you › Risky files" says about the entries
// found in the repository's own files (ui design, "Lists found in each
// repository", "On screen"). The states are: found (Kinds and Entries),
// none_found (neither), cut_short (CutShort: "at least"), cant_read
// (CantRead: the last saved entries are in force), turned_off (Off), locked
// (Locked: no control) and read_only (CanEdit false: no control).
type foundView struct {
	// Held is the page's versions for its forms (mergeForm.Held).
	Held string
	// Kinds fold the entries to one line: "dependency files (`go.mod`)".
	Kinds []foundKind
	// Entries are the full list, each with where it came from; More is how
	// many more were found than kept.
	Entries []foundEntry
	More    int
	// Off are the found entries this repository turned off (a pattern in
	// the list of Entries too, or one no longer found).
	Off []string
	// CutShort: there may be more ("at least"). CantRead: the tree can't
	// be read just now, so the last saved entries are used (from ReadAt,
	// when any are saved: Saved). CantLoad: the saved ones couldn't be read
	// yet, so more files may count as risky.
	CutShort, CantRead, CantLoad, Saved bool
	ReadAt                              string
	// Locked: a level above locks the setting (Marker names it, LockNote
	// says who can unlock it and Place is the level in words); CanEdit:
	// the repository's admins see the controls (they save under Version).
	Locked, CanEdit bool
	Marker          *uiPill
	LockNote, Place string
	// Unread: the levels above couldn't be read, so nothing can be turned
	// off or on just now (fail closed).
	Unread bool
	// Stricter is the sentence of a level above that lets this repository
	// only treat more found files as risky; NoOff are the entries it
	// doesn't let this repository turn off (no button).
	Stricter string
	NoOff    map[string]bool
	// EditNote is why settings can't be changed when it isn't "not an
	// admin" (mergeForm.EditNote).
	EditNote      string
	Version, Repo string
}

// foundKind is one fold of the found entries: a kind and up to two example
// patterns.
type foundKind struct {
	Name     string
	Examples []string
}

// foundEntry is one found pattern and the file it came from (none for
// code under docs folders, which is added whether or not one exists).
type foundEntry struct{ Pattern, From string }

// foundKindsOrder is the order the kinds are said in.
var foundKindsOrder = []string{"dependency files", "database changes", "files with an owner in CODEOWNERS", "CODEOWNERS and .gitattributes", "code under docs folders"}

// foundKindOf is the kind of found entry e.
func foundKindOf(e foundEntry) string {
	low := strings.ToLower(e.Pattern)
	switch {
	case match.IsDocsCode(e.Pattern):
		return foundKindsOrder[4]
	case e.From == "CODEOWNERS":
		return foundKindsOrder[2]
	case e.Pattern == e.From && (path.Base(e.From) == "CODEOWNERS" || e.From == ".gitattributes"):
		return foundKindsOrder[3]
	case strings.Contains(low, "migrat") || strings.Contains(low, "alembic") || strings.Contains(low, "schema") || strings.Contains(low, "structure.sql"):
		return foundKindsOrder[1]
	}
	return foundKindsOrder[0]
}

// foldFound folds entries (nearest the root first, as found) by kind, with
// two examples each (none for the owner kind: its patterns are the
// owners').
func foldFound(entries []foundEntry) []foundKind {
	var out []foundKind
	for _, name := range foundKindsOrder {
		k := foundKind{Name: name}
		n := 0
		for _, e := range entries {
			if foundKindOf(e) != name {
				continue
			}
			n++
			if len(k.Examples) < 2 && name != foundKindsOrder[2] {
				k.Examples = append(k.Examples, patternTitle(e.Pattern))
			}
		}
		if n > 0 {
			out = append(out, k)
		}
	}
	return out
}

// foundVersion is the version of the turned-off list: it changes whenever
// the list does, so a click made on a page that is out of date saves
// nothing.
func foundVersion(off []string) string {
	l := make([]string, len(off))
	for i, o := range off {
		l[i] = strings.ToLower(strings.TrimSpace(o))
	}
	slices.Sort(l)
	sum := sha256.Sum256([]byte("found_off|" + strings.Join(l, "\n")))
	return hex.EncodeToString(sum[:12])
}

// foundNow is repo's found entries, as withFound and the pages read them:
// once per head through the pages' code host, else the last saved ones.
func (s *Server) foundNow(ctx context.Context, repo string) codehost.FoundNow {
	if keptHost(ctx) {
		// A page drawn from kept state: the entries in force, and the read
		// behind the page brings them up to date. With none kept they are
		// read as always.
		if now, ok := s.trees().KeptFound(repo); ok {
			return now
		}
	}
	var rd codehost.TreeReader
	if host := s.pickerSource(repo); host != nil {
		rd = pickerTrees{host}
	}
	return s.trees().Found(ctx, rd, repo, "", time.Time{})
}

// foundView builds the found entries' part of the risky files row, under
// policy (the rules the page shows). off is the repository's own
// risky_found_off. Only the entries found adds to the risky-files list in
// force are shown (mergerule.Policy.WithFound, which ignores case): with
// the default list, code under docs folders is already there.
func (s *Server) foundView(ctx context.Context, repo string, policy mergerule.Policy, off []string, canEdit bool) *foundView {
	now := s.foundNow(ctx, repo)
	v := &foundView{CutShort: now.CutShort || (now.Saved && !now.Complete), CantRead: now.CantRead, CantLoad: now.CantLoad, Saved: now.Saved,
		More: now.Lists.MoreRisky, Off: slices.Clone(off), Version: foundVersion(off), Repo: repo}
	if now.Saved && !now.ReadAt.IsZero() {
		v.ReadAt = now.ReadAt.UTC().Format("2 Jan 2006")
	}
	added := foundAdded(policy, now.Lists.Risky)
	for _, e := range now.Lists.Risky {
		if added[e.Pattern] && !slices.ContainsFunc(off, func(o string) bool { return strings.EqualFold(strings.TrimSpace(o), e.Pattern) }) {
			fe := foundEntry{e.Pattern, e.From}
			if match.IsDocsCode(e.Pattern) {
				fe.From = "" // added whether or not there is a docs folder: no "from"
			}
			v.Entries = append(v.Entries, fe)
		}
	}
	v.Kinds = foldFound(v.Entries)
	v.CanEdit = canEdit && s.Settings != nil
	if v.CanEdit || len(v.Off) > 0 {
		pats := make([]string, len(v.Entries))
		for i, e := range v.Entries {
			pats[i] = e.Pattern
		}
		h := s.foundLocked(ctx, repo, pats)
		v.Unread, v.Locked = h.unread, h.lock != nil
		if h.lock != nil {
			m := repoMarker(repo, levels.Ref{}, h.lock)
			v.Marker, v.LockNote, v.Place = m.UIPill(), m.Note, markerPlace(*h.lock)
		}
		if h.floor != nil {
			v.Stricter = foundStricterText(*h.floor)
			for _, e := range v.Entries {
				if !h.mayTurnOff(e.Pattern) {
					if v.NoOff == nil {
						v.NoOff = map[string]bool{}
					}
					v.NoOff[e.Pattern] = true
				}
			}
		}
	}
	return v
}

// foundAdded is the found patterns that policy's risky-files list in force
// lacks: those WithFound adds, to the Risky files line or apart.
func foundAdded(policy mergerule.Policy, found []match.Entry) map[string]bool {
	pats := make([]string, len(found))
	for i, e := range found {
		pats[i] = e.Pattern
	}
	with := policy.WithFound(pats)
	added := map[string]bool{}
	for _, p := range with.Found[len(policy.Found):] {
		added[p] = true
	}
	if len(with.Rules) > 1 && len(policy.Rules) > 1 {
		for _, p := range with.Rules[1].When.Touches[len(policy.Rules[1].When.Touches):] {
			added[p] = true
		}
	}
	return added
}

// foundHold is how the levels above a repository bind the found entries
// it turns off (risky_found_off, docs/design/projects/README.md "Locks"):
// not at all, locked (lock), or only stricter (floor, with the entries it
// still lets the repository turn off in allowed). unread: the levels
// couldn't be read, which counts as locked (fail closed).
type foundHold struct {
	unread  bool
	lock    *levels.Ref
	floor   *levels.Ref
	allowed []string
}

// mayTurnOff reports whether the levels above let the repository turn
// pattern off (case folded, as the levels compare the lists).
func (h foundHold) mayTurnOff(pattern string) bool {
	switch {
	case h.unread || h.lock != nil:
		return false
	case h.floor != nil:
		return slices.ContainsFunc(h.allowed, func(a string) bool { return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(pattern)) })
	}
	return true
}

// foundLocked is how the levels above repo bind its found entries turned
// off, read fresh as a save reads them (saveHeld): the repository's
// level with try as its own list, resolved under the levels above, so a
// "stricter" level's floor says exactly which of try stay off. A server
// that keeps no levels binds nothing; levels that can't be read or used
// count as locked (unread).
func (s *Server) foundLocked(ctx context.Context, repo string, try []string) foundHold {
	db := s.levelsStore()
	if db == nil {
		return foundHold{}
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(heldSaveWait))
	defer cancel()
	c := &levelCall{db: db}
	if err := s.loadRepoLevel(ctx, c, repo); err != nil {
		s.Log.Warn("levels: couldn't read the settings above the repository, so its found files can't be turned off or on", "repo", repo, "err", err)
		return foundHold{unread: true}
	}
	trial := c.chain.Chain()
	own := levels.Level{Ref: trial.Repo.Ref, Settings: maps.Clone(trial.Repo.Settings)}
	if own.Settings == nil {
		own.Settings = map[levels.Setting]levels.Entry{}
	}
	e := own.Settings[levels.RiskyFoundOff]
	e.Value = append([]string{}, try...)
	own.Settings[levels.RiskyFoundOff] = e
	trial.Repo = &own
	server, _ := s.serverLevel()
	eff, err := levels.Resolve(trial, server)
	if err != nil {
		s.Log.Warn("levels: can't use the settings above the repository, so its found files can't be turned off or on", "repo", repo, "err", err)
		return foundHold{unread: true}
	}
	res := eff.Get(levels.RiskyFoundOff)
	if l := res.LockedBy; l != nil && l.Kind != levels.Repo {
		lock := *l
		return foundHold{lock: &lock}
	}
	if n := len(res.Floors); n > 0 {
		floor := res.Floors[n-1].Level
		allowed, _ := res.Value.([]string) // Resolve fixes a list it can't use to none
		return foundHold{floor: &floor, allowed: slices.Clone(allowed)}
	}
	return foundHold{}
}

// foundUnreadText is why nothing about the found files can be changed
// while the levels above can't be read.
const foundUnreadText = "Mergepace can't read the settings above this repository just now, so found files can't be turned off or on. Try again in a minute."

// UnreadText is foundUnreadText, for the template.
func (v *foundView) UnreadText() string { return foundUnreadText }

// foundStricterText is the sentence of a level that lets the repositories
// below only treat more found files as risky.
func foundStricterText(floor levels.Ref) string {
	return "Only stricter from " + markerPlace(floor) + ": this repository can treat more found files as risky, but can't turn off one that " + markerPlace(floor) + " treats as risky."
}

// foundOffLooser is the "Looser:" line of turning pattern off. It shows
// the pattern as written (db/migrate/**), as the found entries' list does
// (ui design, "Lists found in each repository").
func foundOffLooser(pattern string) string {
	return "Looser: " + pattern + " is no longer risky."
}

// saveFoundOff handles "Don't treat as risky" (found_off) and "Treat as
// risky again" (found_on) on a found entry, under the same checks as every
// other "Set for you" save: admin access checked fresh, and the change made
// only when the list the page showed is still the one saved. Turning an
// entry off is looser, so it shows the "Looser:" line first and saves only
// once "Use it" sends the same version back with confirm; turning one on
// again is stricter and saves at once. Only an entry that is found can be
// turned off.
func (s *Server) saveFoundOff(w http.ResponseWriter, r *http.Request, repo, action string) {
	fail := func(code int, problem string) {
		s.renderSet(w, r, repo, code, setState{Problem: problem})
	}
	if ok, problem := s.mayEdit(r.Context(), r, repo); !ok {
		if problem != "" {
			fail(http.StatusServiceUnavailable, problem)
			return
		}
		fail(http.StatusForbidden, "Only the repository's admins can change its settings.")
		return
	}
	if !s.settingsReady() {
		fail(http.StatusServiceUnavailable, "Saved settings are still loading. Try again in a minute.")
		return
	}
	if _, _, err := s.editChecked(r.Context(), repo); editStop(err) {
		w.Header().Set("Retry-After", "60")
		fail(http.StatusServiceUnavailable, err.Error())
		return
	}
	pattern := strings.TrimSpace(r.PostFormValue("pattern"))
	if msg := settings.BadFoundOff(pattern); msg != "" {
		fail(http.StatusUnprocessableEntity, "Nothing was saved. "+msg)
		return
	}
	// A lock from above allows no change here, "only stricter" allows
	// turning back on only; levels that can't be read allow neither.
	switch h := s.foundLocked(r.Context(), repo, []string{pattern}); {
	case h.unread:
		w.Header().Set("Retry-After", "60")
		fail(http.StatusServiceUnavailable, "Nothing was saved: "+foundUnreadText)
		return
	case h.lock != nil:
		d, _ := levels.Lookup(levels.RiskyFoundOff)
		fail(http.StatusForbidden, "Nothing was saved: "+heldLockedText(d, *h.lock))
		return
	case action == setFoundOff && !h.mayTurnOff(pattern):
		fail(http.StatusForbidden, "Nothing was saved: "+foundStricterText(*h.floor))
		return
	}
	if action == setFoundOff {
		found := false
		for _, e := range s.foundNow(r.Context(), repo).Lists.Risky {
			found = found || strings.EqualFold(e.Pattern, pattern)
		}
		if !found {
			fail(http.StatusUnprocessableEntity, "Nothing was saved: "+patternTitle(pattern)+" isn't in the found list any more. Reload the page.")
			return
		}
	}

	sent, confirmed := r.PostFormValue("v"), r.PostFormValue("confirm") == "1"
	by, at := s.user(r), s.Now().UTC()
	type result int
	const (
		saved result = iota
		unchanged
		stale
		confirm
		refused
	)
	var (
		out     result
		lines   []string
		problem string
	)
	same := func(o string) bool { return strings.EqualFold(strings.TrimSpace(o), pattern) }
	_, _, err := s.updateHeld(r.Context(), s.heldByOf(r), repo, func(st *settings.Settings) {
		lines, problem = nil, ""
		has := slices.ContainsFunc(st.RiskyFoundOff, same)
		next := *st
		next.RiskyFoundOff = slices.Clone(st.RiskyFoundOff)
		switch {
		case action == setFoundOff && has, action == setFoundOn && !has:
			out = unchanged
			return
		case sent != foundVersion(st.RiskyFoundOff):
			out = stale
			return
		case action == setFoundOff:
			if len(next.RiskyFoundOff) >= settings.MaxRiskyFoundOff {
				out, problem = refused, fmt.Sprintf("Nothing was saved: at most %d found files can be turned off. Treat some as risky again first.", settings.MaxRiskyFoundOff)
				return
			}
			lines = []string{foundOffLooser(pattern)}
			if !confirmed {
				out = confirm
				return
			}
			next.RiskyFoundOff = append(next.RiskyFoundOff, pattern)
		default:
			next.RiskyFoundOff = slices.DeleteFunc(next.RiskyFoundOff, same)
		}
		out = saved
		next.UpdatedBy, next.UpdatedAt = by, at
		*st = next
	})
	switch {
	case err != nil:
		code, msg, _ := heldRefused(err, saveErrCode(w, err))
		fail(code, msg)
		return
	case out == refused:
		fail(http.StatusUnprocessableEntity, problem)
		return
	case out == stale:
		s.renderSet(w, r, repo, http.StatusConflict, setState{Stale: true})
		return
	case out == confirm:
		s.renderSet(w, r, repo, http.StatusOK, setState{Confirm: &setConfirm{Action: action, Field: "pattern", Value: pattern, Lines: lines, Version: sent}})
		return
	}
	to := repoPath(repo) + "/rules?saved=" + savedSet
	if out == unchanged {
		to += "&unchanged=1"
	} else {
		for _, l := range lines {
			s.Log.Info("settings change", "repo", repo, "by", by, "change", l)
		}
		s.Log.Info("settings saved", "repo", repo, "by", by, "setting", action, "pattern", pattern)
		s.afterSettings(repo)
	}
	http.Redirect(w, r, to+"#set-for-you", http.StatusSeeOther)
}
