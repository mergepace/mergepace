package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/web/panels"
)

// missingStarterPacks are the packs of Security basics + Tests with code
// the repository doesn't have yet, in order: empty when the person can't
// change settings, settings aren't kept here, or both are on.
func (s *Server) missingStarterPacks(repo string, can setupCan) []packLine {
	if s.Settings == nil || !can.Edit {
		return nil
	}
	st, _ := s.Settings.Get(repo) // none saved yet: the packs aren't on
	var out []packLine
	for _, l := range packLines(st.AgentRules) {
		if slices.Contains(agentrules.SetupPacks, l.ID) && !l.Added {
			out = append(out, l)
		}
	}
	return out
}

// starterNames says the missing packs in words: "Security basics + Tests
// with code", or the one that is missing.
func starterNames(missing []packLine) string {
	names := make([]string, len(missing))
	for i, l := range missing {
		names[i] = l.Title
	}
	return strings.Join(names, " + ")
}

// starterHints says what the missing packs do, for the hint under the
// checkbox: only the ones that are missing.
func starterHints(missing []packLine) string {
	var out []string
	for _, l := range missing {
		switch l.ID {
		case agentrules.PackSecurity:
			out = append(out, "No secret-looking text added (blocks the merge), risky files need the strong reviewer")
		case agentrules.PackTests:
			out = append(out, "code without tests is sent back")
		}
	}
	if len(out) == 0 {
		return ""
	}
	return strings.ToUpper(out[0][:1]) + strings.Join(out, ", ")[1:] + ". You can change each on Knowledge."
}

// addStarter adds the starter packs still missing for the merge step's ticked choice:
// the same save as Add from a pack on Rules (the limits apply; the risky
// files rule turns on, a stricter change).
func (s *Server) addStarter(r *http.Request, repo string) (status int, problem string) {
	var addErr error
	var missing []packLine
	by, at := s.user(r), s.Now().UTC()
	_, _, err := s.updateHeld(r.Context(), s.heldByOf(r), repo, func(st *settings.Settings) {
		missing = nil
		for _, l := range packLines(st.AgentRules) {
			if slices.Contains(agentrules.SetupPacks, l.ID) && !l.Added {
				missing = append(missing, l)
			}
		}
		next, _, err := applyPacks(*st, agentrules.SetupPacks)
		if addErr = err; err != nil {
			return
		}
		if lines := settings.AgentRulesLooser(*st, next); len(lines) > 0 {
			addErr = errors.New("They would loosen a rule.")
			return
		}
		st.AgentRules, st.Merge = next.AgentRules, next.Merge
		st.UpdatedBy, st.UpdatedAt = by, at
	})
	if err == nil && addErr == nil {
		s.forgetMerge(repo)
		s.forgetRulesFacts(repo)
		s.queueRepoChecks(repo)
		s.afterSettings(repo)
		s.Log.Info("settings saved", "repo", repo, "by", by, "setting", "starter packs")
		return 0, ""
	}
	if addErr == nil {
		addErr = err
	}
	return http.StatusUnprocessableEntity, "Mergepace's check is required now, but " + starterRefused(missing) + ": " + addErr.Error() + " Add them on Knowledge, under Ready-made sets."
}

// setupAction is one of the Setup page's buttons (POST
// /r/{owner}/{name}/setup/{action}). Only admins may press them, asked fresh
// from GitHub: anyone else gets 403 and nothing is done. After the action
// Mergepace checks the repository again, then goes back to the page (POST,
// redirect, GET); when GitHub refuses, the page shows what to do next.
func (s *Server) setupAction(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	action := r.PathValue("action")
	p := setupProblem{Key: setupcheck.KeyRequired}
	switch action {
	case setupRequire, setupCheck, setupPutOff, setupShowAgain:
	case setupCheckPost:
		p.Key = setupcheck.KeyPostCheck
	case setupUnrequire:
		if s.mergesBlocked(repo) {
			p.Key = setupcheck.KeyPostCheck // "Undo the requirement" is on that card
		}
	case setupLabel:
		p.Key = setupcheck.KeyTaskLabel
	case setupBypass:
		p.Key = setupcheck.KeyAdminBypass
	case setupAddLauncher, setupDropLauncher:
		p.Key = keyCILauncher
	case setupTakeTasks, setupWatchFirst:
		p.Key = keyAgentsTakeTasks
	case setupUsageReport:
		p.Key = setupcheck.KeyUsageReport
	case setupSaveWork:
		p.Key = keySaveWork
	case setupStarterTests, setupCIFirstStep:
		p.Key = setupcheck.KeyTests
	case setupRepoFilesTask:
		p.Key = setupcheck.KeyRepoFiles
	default:
		http.NotFound(w, r)
		return
	}
	takeTasks := action == setupTakeTasks || action == setupWatchFirst
	if (takeTasks || action == setupUsageReport || action == setupSaveWork || action == setupStarterTests || action == setupCIFirstStep || action == setupRepoFilesTask) && r.Header.Get("Authorization") != "" {
		// As on the Merging page (modePage): only a person changes the mode.
		http.Error(w, "Only a person can change this, not an access key. An admin picks it on the repository's Setup or Merging page.", http.StatusForbidden)
		return
	}
	refuse := func(status int, problem string) {
		p.Text = problem
		if action == setupRepoFilesTask && r.PostFormValue("back") != "today" { // pressed on Knowledge
			answerKnowledge(s, w, r, repo, "z_addfiles", status, panels.Result{Problem: problem})
			return
		}
		if action == setupUsageReport && s.teamUsageAnswer(w, r, repo, nil, problem) {
			return
		}
		if s.setupAnswer(w, r, repo, p) {
			return
		}
		w.WriteHeader(status)
		s.renderSetupPage(w, r, repo, p)
	}
	// done answers a button that worked: with script the changed card (read
	// fresh, as the page after a redirect is), else the redirect.
	done := func(to string) {
		if !s.setupAnswer(w, r, repo, p) {
			http.Redirect(w, r, to, http.StatusSeeOther)
		}
	}
	if s.Setup == nil {
		refuse(http.StatusServiceUnavailable, "This server reads GitHub with a token, so it can't change the setup. Ask whoever runs it to set up the GitHub App.")
		return
	}
	rulesets := action == setupRequire || action == setupUnrequire || action == setupBypass
	if rulesets && !s.setupRequireOn() {
		refuse(http.StatusForbidden, "This needs GitHub sign-in and the GitHub App on this server, so Mergepace can check that you're an admin of the repository.")
		return
	}
	ok, accessProblem := s.mayEdit(r.Context(), r, repo)
	switch {
	case accessProblem != "":
		refuse(http.StatusServiceUnavailable, accessProblem)
		return
	case !ok:
		refuse(http.StatusForbidden, "Only the repository's admins can do this.")
		return
	}
	who := s.user(r)
	if action == setupRepoFilesTask {
		// One press makes the one task; an agent writes the files.
		if problem := s.makeRepoFilesTask(r, repo, who); problem != "" {
			refuse(http.StatusUnprocessableEntity, problem)
			return
		}
		if r.PostFormValue("back") == "today" { // answered from Today › Needs you
			done("/r/" + repo + "/today")
			return
		}
		answerKnowledge(s, w, r, repo, "z_addfiles", http.StatusOK, panels.Result{Saved: "a task for the files. An agent adds them, and a person merges it"})
		return
	}
	if action == setupUsageReport {
		// One press opens the pull request; a person merges it. The page
		// after it shows the pull request, or why not and the copy steps.
		opened, err := s.addUsageReport(r, repo, who)
		if err != nil {
			var stop *changeStop
			if !errors.As(err, &stop) {
				s.Log.Warn("setup: adding the usage report", "repo", repo, "err", err)
				err = &changeStop{changeFailed}
			}
			refuse(http.StatusUnprocessableEntity, err.Error())
			return
		}
		p.Opened = &opened
		if s.teamUsageAnswer(w, r, repo, &opened, "") || s.setupAnswer(w, r, repo, p) {
			return
		}
		s.renderSetupPage(w, r, repo, p)
		return
	}
	if action == setupSaveWork {
		// One press turns saving on and opens the pull request; a person
		// merges it.
		opened, code, text := s.saveWorkPress(r, repo, who)
		if code != 0 {
			refuse(code, text)
			return
		}
		p.Opened = &opened
		if !s.setupAnswer(w, r, repo, p) {
			s.renderSetupPage(w, r, repo, p)
		}
		return
	}
	if action == setupCIFirstStep {
		// One press opens the pull request; a person merges it.
		opened, status, text := s.ciFirstStepPress(r, repo, who)
		if status != 0 {
			refuse(status, text)
			return
		}
		http.Redirect(w, r, ciFirstStepNext(repo, opened), http.StatusSeeOther)
		return
	}
	if action == setupStarterTests {
		// One press opens the pull request; a person merges it.
		_, sp, status := s.starterPress(r, repo, who)
		if status != 0 {
			p.Links = sp.Links
			refuse(status, sp.Text)
			return
		}
		if !s.setupAnswer(w, r, repo, sp) {
			s.renderSetupPage(w, r, repo, sp)
		}
		return
	}
	if takeTasks {
		// The mode is Mergepace's own setting: nothing on the code host to
		// check again. The page after it reads the mode fresh (saved=).
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := r.ParseForm(); err != nil {
			refuse(http.StatusRequestEntityTooLarge, formTooLarge)
			return
		}
		if status, problem := s.takeTasksPress(r, repo, action); status != 0 {
			refuse(status, problem)
			return
		}
		done(setupAt(repo) + "&saved=mode#" + agentsTakeTasksAnchor)
		return
	}
	if action == setupLabel || action == setupCheck || action == setupCheckPost {
		// The person may just have accepted a permission on the code host:
		// read what it allows fresh, not from the cache.
		codehost.Recheck(s.codeHost(), repo)
	}
	status, problem := 0, ""
	switch action {
	case setupRequire:
		// requireMergeCheck refuses while the check is refused (on any
		// copy), after a bad bypass request, and logs it with who did it.
		status, problem = s.requireMergeCheck(r, repo)
		if status == 0 && r.PostFormValue("starter") == "yes" {
			status, problem = s.addStarter(r, repo)
		}
	case setupUnrequire:
		status, problem = s.unrequireMergeCheck(r.Context(), repo, who)
	case setupBypass:
		// The same choice as on the Require screen: only with its
		// "Looser:" line confirmed.
		if _, problem = confirmBypass(r); problem != "" {
			status = http.StatusUnprocessableEntity
			break
		}
		status, problem = s.addAdminBypass(r.Context(), repo, who, bypassUnchanged)
	case setupLabel:
		status, problem = s.createTaskLabel(r.Context(), repo, who)
		if status == http.StatusForbidden {
			// The hint says to accept a permission: link to where, the
			// installation's own page when the host can ask for it.
			p.Links = []setupLink{s.allowLabelsLink(r.Context(), repo)}
			status = http.StatusUnprocessableEntity
		}
	case setupPutOff, setupShowAgain:
		if action == setupPutOff && !s.planProblem(repo) {
			status, problem = http.StatusUnprocessableEntity, "Nothing was put off: this step can be put off only while your GitHub plan doesn't allow it. Reload the page to see what to do now."
			break
		}
		status, problem = s.setupPutOffSave(repo, who, putOffRequired, action == setupPutOff)
	case setupAddLauncher, setupDropLauncher:
		// The launcher keeps the presser's account ID, not only the login:
		// logins can be renamed and taken by someone else (#1929).
		_, whoID := s.userID(r)
		status, problem = s.setupCILauncher(r.Context(), repo, who, whoID, action)
	case setupCheck:
		s.Log.Info("setup: check again", "repo", repo, "by", who)
	case setupCheckPost:
		s.Log.Info("setup: post the check again", "repo", repo, "by", who)
		status, problem = s.checkPostAgain(r.Context(), repo)
	}
	if err := s.refreshSetup(r.Context(), repo); err != nil && status == 0 && (action == setupCheck || action == setupCheckPost) {
		status, problem = http.StatusServiceUnavailable, err.Error()
	}
	if status != 0 {
		refuse(status, problem)
		return
	}
	if action == setupLabel {
		// Say what happened where the step was, as the other saves do.
		p.Text, p.Done = s.labelCreatedText(r.Context(), repo), true
		done(setupAt(repo) + "&saved=" + savedLabel)
		return
	}
	done(setupAt(repo))
}

// savedLabel is ?saved= on Setup after "Create the label".
const savedLabel = "label"

// labelCreatedText is the line shown after "Create the label": the label's
// name, or "" when it can't be read (no line is shown then).
func (s *Server) labelCreatedText(ctx context.Context, repo string) string {
	label, err := s.taskLabel(ctx, repo)
	if err != nil || label == "" {
		return ""
	}
	return "Created the label " + label + "."
}

// checkPostAgain is "I accepted it, check again" on the refused check's
// card: it posts Mergepace's check on an open pull request now, without
// waiting out the refusal, and lets GitHub's answer decide. Only a post
// GitHub takes turns the refusal off (and notes Yes on every copy); a
// refusal, an error or no open pull request to post on keeps it, so
// "Require it" stays refused while the check may still be refused (fail
// closed). status is 0 when nothing stands in the way.
func (s *Server) checkPostAgain(ctx context.Context, repo string) (status int, problem string) {
	if !s.checkRefused(repo) {
		return 0, "" // nothing refused: the Setup check below reads it fresh
	}
	if !s.checksOn() {
		return 0, ""
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	prs, err := s.openPulls(ctx, repo)
	if err != nil {
		s.Log.Warn("setup: listing open pull requests to post the check", "repo", repo, "err", err)
		return http.StatusServiceUnavailable, "Couldn't reach GitHub just now. Try again in a minute."
	}
	for i, p := range prs {
		if i == checkAgainTries {
			break
		}
		switch how := s.postCheckNow(ctx, repo, p.Number); how {
		case checkPostOK:
			s.queueRepoChecks(repo) // the other open pull requests too
			return 0, ""
		case checkPostRefused:
			return http.StatusUnprocessableEntity, "GitHub still refuses Mergepace's check. Accept the Checks permission on the app's page on GitHub, then try again."
		}
	}
	if len(prs) == 0 {
		return http.StatusUnprocessableEntity, "There's no open pull request to try the check on yet, so it still counts as refused. Try again once one is open; Mergepace also tries by itself on the next pull request."
	}
	return http.StatusServiceUnavailable, "Couldn't try the check just now: Mergepace may be checking that pull request already. Try again in a minute."
}

// checkRefused reports whether GitHub refused Mergepace's check on repo
// lately: on this copy (checkOff), or as noted on any copy (No until a
// post GitHub takes).
func (s *Server) checkRefused(repo string) bool {
	return s.checkOff(repo) || s.noted(repo).Posted() == setupcheck.No
}

// checkRefusedProblem is why "Require it" is refused while the check is.
const checkRefusedProblem = "GitHub refuses Mergepace's check on this repository, so requiring it would block every merge. Give the app Checks: Read and write first."

// postCheckNow posts the check on repo#pr now, as the queue worker would:
// one check per pull request at a time on this copy (q.running), and on one
// server copy at a time (checkLocked), so an older decision is never posted
// last. It only posts: it never merges (postCheck's merge false). A pull
// request being checked elsewhere is skipped (checkNotTried): the refusal
// stands until a post goes through.
func (s *Server) postCheckNow(ctx context.Context, repo string, pr int) checkPosted {
	q := s.queue()
	k := checkKey(repo, pr)
	q.mu.Lock()
	if q.running[k] {
		q.mu.Unlock()
		return checkNotTried
	}
	q.running[k] = true
	q.mu.Unlock()
	defer func() {
		q.mu.Lock()
		delete(q.running, k)
		q.mu.Unlock()
		select {
		case q.wake <- struct{}{}: // a queued job may be waiting for this one
		default:
		}
	}()
	unlock, mine := s.checkLocked(ctx, checkJob{repo: repo, pr: pr})
	if !mine {
		return checkNotTried
	}
	defer unlock()
	s.forgetPosted(repo, pr) // post it even if unchanged
	// Post only: a merge would run inside the person's request (up to 30
	// s); queueRepoChecks, after a post that worked, merges from the queue.
	_, how := s.postCheck(ctx, repo, pr, 0, false)
	return how
}

// checkAgainTries is how many open pull requests "check again" tries to
// post the check on before it gives up for now.
const checkAgainTries = 3

// mergesBlocked says whether repo's latest check has "Every merge into main
// is blocked" (the check is required but can't be posted).
func (s *Server) mergesBlocked(repo string) bool {
	rows, _, _ := s.Setup.Latest(repo)
	for _, r := range rows {
		if r.Key == setupcheck.KeyPostCheck && r.State == setupcheck.Problem && r.Problem == "checks_permission_removed" {
			return true
		}
	}
	return false
}

// refreshSetup checks repo again now, when the Setup source can. The error
// says in plain words why it couldn't.
func (s *Server) refreshSetup(ctx context.Context, repo string) error {
	rf, ok := s.Setup.(SetupRefresher)
	if !ok {
		return nil
	}
	_, before, _ := s.Setup.Latest(repo)
	_, err := rf.Refresh(ctx, repo)
	if err == nil {
		return nil
	}
	s.Log.Warn("setup: checking again", "repo", repo, "err", err)
	if errors.Is(err, setupcheck.ErrNotListed) {
		return errors.New("GitHub doesn't list this repository among the ones Mergepace is installed on. Check the app's settings on GitHub (App settings ↗), then try again.")
	}
	// Facts that couldn't be read show as "couldn't check" on their own
	// rows; it's an error here only when no new check was kept.
	if _, after, ok := s.Setup.Latest(repo); ok && !after.Equal(before) {
		return nil
	}
	return errors.New("Couldn't reach GitHub just now. Try again in a minute.")
}

// unrequireMergeCheck stops GitHub requiring the merge check on repo
// ("Undo"), and logs it with who did it. status is 0 when done.
func (s *Server) unrequireMergeCheck(ctx context.Context, repo, who string) (status int, problem string) {
	owner, name, _ := strings.Cut(repo, "/")
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	err := s.GitHub.UnrequireCheck(ctx, owner, name, CheckName, s.App.ID)
	s.forgetRequire(repo)
	var refused *github.RulesetRefusedError
	switch {
	case err == nil:
		s.Log.Info("merge check no longer required", "repo", repo, "by", who)
		return 0, ""
	case errors.As(err, &refused):
		return http.StatusUnprocessableEntity, "GitHub refused. " + refused.Error()
	case errors.Is(err, github.ErrPlan):
		return http.StatusUnprocessableEntity, "GitHub only lets Mergepace change rules on this repository with a paid plan. Remove the \"" + CheckName + "\" check on GitHub: Settings, then Rules."
	}
	s.Log.Warn("merge check: undoing the requirement", "repo", repo, "err", err)
	return http.StatusUnprocessableEntity, "Couldn't reach GitHub just now. Try again in a minute."
}

// uninstallWarning is on Setup's "Mergepace is installed" row: what to do
// first, and that the data goes 30 days after the last uninstall
// (DeleteOrgsDue).
const uninstallWarning = "Before uninstalling, press Stop using Mergepace in Settings. Once it's uninstalled from every repository of this account or organization, Mergepace deletes what it keeps 30 days later, unless you install it again."

// Task label look, when Mergepace creates it.
const (
	taskLabelColor       = "1F6F5C"
	taskLabelDescription = "Agents may work on this issue (Mergepace)"
)

// allowLabelsLink is where a person accepts the labels permission for
// repo: the installation's own page when the code host can ask for it, and
// GitHub's list of installations otherwise.
func (s *Server) allowLabelsLink(ctx context.Context, repo string) setupLink {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if t := codehost.Plan(ctx, s.codeHost(), repo, codehost.Labels); !t.Unread && len(t.Ask) > 0 {
		return setupLink{Text: t.Ask[0].Button + " ↗", Href: t.Link}
	}
	l := s.installPage(ctx, repo)
	return setupLink{Text: l.Text + " ↗", Href: l.URL}
}

// taskLabel is the label that marks repo's tasks, from the settings of the
// repository with its current ID (repoConfigSaved: no found entries, which
// it doesn't read): a replaced repository has the server's. While the ID
// can't be checked there is none, and err says why (fail closed).
func (s *Server) taskLabel(ctx context.Context, repo string) (string, error) {
	cfg, err := s.repoConfigSaved(ctx, repo)
	if settingsStop(err) {
		return "", err
	}
	label := cfg.Tasks.Label
	if strings.TrimSpace(label) == "" {
		label = "agent-ready"
	}
	return label, nil
}

// createTaskLabel creates repo's task label on GitHub ("Create the label"),
// and logs it with who did it. It writes to the repository only when an
// admin presses the button. status is 0 when done, and 403 when GitHub
// refused because Mergepace may not manage labels there.
func (s *Server) createTaskLabel(ctx context.Context, repo, who string) (status int, problem string) {
	label, err := s.taskLabel(ctx, repo)
	if err != nil {
		return http.StatusServiceUnavailable, err.Error()
	}
	owner, name, _ := strings.Cut(repo, "/")
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	err = s.GitHub.CreateLabel(ctx, owner, name, label, taskLabelColor, taskLabelDescription)
	var ge *github.Error
	switch {
	case err == nil:
		s.Log.Info("setup: task label created", "repo", repo, "label", label, "by", who)
		return 0, ""
	case errors.As(err, &ge) && ge.Status == http.StatusUnprocessableEntity && strings.Contains(ge.Body, "already_exists"):
		return 0, "" // made meanwhile (by a person, or another server copy)
	case errors.As(err, &ge) && (ge.Status == http.StatusForbidden || ge.Status == http.StatusNotFound):
		// 403: the caller adds the link to accept the permission.
		// The mockup's words, without "below" until the "Let Mergepace
		// manage labels" row is built (decided on #185).
		return http.StatusForbidden, "Creating it needs \"Let Mergepace manage labels\". " +
			"Without it: on GitHub, open Issues, then Labels, then New label, and name it " + label + "."
	}
	s.Log.Warn("setup: creating the task label", "repo", repo, "err", err)
	return http.StatusUnprocessableEntity, "Couldn't reach GitHub just now. Try again in a minute."
}

// setupPutOffSave puts off the Setup step key ("Not now" on "Require
// Mergepace's check", "Just watch first" on "Agents take tasks"), or shows
// it again, and logs it with who did it. status is 0 when done.
func (s *Server) setupPutOffSave(repo, who, key string, off bool) (status int, problem string) {
	if s.Settings == nil {
		return http.StatusServiceUnavailable, "This server keeps no repository settings, so it can't remember this. Whoever runs it sets up the database."
	}
	if !s.settingsReady() {
		return http.StatusServiceUnavailable, "Saved settings are still loading. Try again in a minute."
	}
	var editErr error
	now := s.Now().UTC()
	_, _, err := s.Settings.Update(repo, func(st *settings.Settings) {
		was := slices.Clone(st.PutOff)
		if off {
			st.PutOff, editErr = settings.PutOff(st.PutOff, key)
		} else {
			st.PutOff, editErr = settings.ShowAgain(st.PutOff, key)
		}
		if !slices.Equal(was, st.PutOff) {
			st.UpdatedBy, st.UpdatedAt = who, now
		}
	})
	if err == nil {
		err = editErr
	}
	if err != nil {
		return http.StatusUnprocessableEntity, "Nothing was saved: " + err.Error()
	}
	change := "put off"
	if !off {
		change = "shown again"
	}
	s.Log.Info("setup: step "+change, "repo", repo, "step", key, "by", who)
	return 0, ""
}

// jobFailureLine is the sentence for background jobs that failed in the last
// hour, naming them (at most three), or "" when none did.
func jobFailureLine() string {
	jobs := safe.Jobs()
	if len(jobs) == 0 {
		return ""
	}
	total := 0
	names := make([]string, 0, 3)
	for i, j := range jobs {
		total += j.Count
		if i < 3 {
			names = append(names, j.Name)
		}
	}
	more := ""
	if len(jobs) > 3 {
		more = fmt.Sprintf(" and %d more", len(jobs)-3)
	}
	times := fmt.Sprintf("%d times", total)
	if total == 1 {
		times = "1 time"
	}
	return fmt.Sprintf("A background job failed %s in the last hour (%s%s). Mergepace kept going. If it keeps happening, ask whoever runs this server to look at its log.",
		times, strings.Join(names, ", "), more)
}

// JobNotice is the failed-background-job line for the shared header: shown
// on the Overview only (page() clears Tab for a repository it can't read),
// with a link to Setup, which shows the same line.
func (d pageData) JobNotice() string {
	if d.Tab != tabToday {
		return ""
	}
	return jobFailureLine()
}

// conflictsOn reports whether conflict fixes are on for repo (its settings
// over the server's); false when they can't be read.
func (s *Server) conflictsOn(repo string) bool {
	if s.Router == nil {
		return false
	}
	cfg, err := s.Router.ConfigOf(repo)
	return err == nil && cfg.ConflictsOn()
}

// keyAgentsTakeTasks is Setup's last step while a repository is in Watch
// only (trust design, section 1: the one "Turn on" step kept on purpose,
// offered on demand): one question, "Let agents take tasks now"
// (recommended) or "Just watch first". The first sets Hand out work
// through the Rules page's mode change (setMode: admins, "Looser:" lines
// first); the second keeps Watch only and puts the step off (settings'
// PutOff), so it shows as done. A mode Mergepace can't read counts as
// Watch only (fail closed).
const keyAgentsTakeTasks = "agents_take_tasks"

// agentsTakeTasksAnchor is the card's anchor, for links to it (#3274).
const agentsTakeTasksAnchor = "agents-take-tasks"

// The card's buttons, under /r/{owner}/{name}/setup/.
const (
	setupTakeTasks  = "agents-take-tasks"
	setupWatchFirst = "watch-first"
)

// The agents-take-tasks row's Problem codes: what its card may offer.
const (
	takeTasksWatching = "watching"    // Watch only: both answers
	takeTasksPutOff   = "watch_first" // "Just watch first" picked: done, with the turn-on button
	takeTasksLocked   = "locked"      // this server keeps it in Watch only: no buttons
	takeTasksUnknown  = "unknown"     // the mode can't be read: no buttons
)

// takeTasksMode is the mode "Let agents take tasks now" sets: Hand out
// work ("Agents take tasks, people merge"), the stricter of the two that
// hand out tasks, as the Report's "Turn on: hand out work" (wouldhave.go).
const takeTasksMode = settings.ModeHandOut

// takeTasksLooser are the "Looser:" lines "Let agents take tasks now"
// shows, and confirms, from Watch only.
func takeTasksLooser() []string { return settings.ModeLooser(settings.ModeWatch, takeTasksMode) }

// agentsTakeTasksRow is the step for repo, read as pages read the mode
// (modeShown: never waiting on the code host), with putOff the steps put
// off; ok is false when this server keeps no settings (no mode to pick).
func (s *Server) agentsTakeTasksRow(ctx context.Context, repo string, putOff []string) (r setupcheck.Row, ok bool) {
	if s.Settings == nil {
		return r, false
	}
	r = setupcheck.Row{Key: keyAgentsTakeTasks, Title: "Agents take tasks"}
	mode, known := s.modeShown(ctx, repo)
	switch {
	case !known:
		r.State, r.Problem = setupcheck.Problem, takeTasksUnknown
		r.Detail = "Mergepace can't read what it may do here just now, so it hands out no tasks and starts no agents, as in Watch only. Reload the page in a minute."
	case mode == settings.ModeFull:
		r.State = setupcheck.Done
		r.Detail = "Agents take tasks and merge what the merge rules allow. You can change it on the Merging page."
	case mode == settings.ModeHandOut:
		r.State = setupcheck.Done
		r.Detail = "Agents take tasks; people merge. You can change it on the Merging page."
	case fileModeRefuses(s.Config, takeTasksMode) != "":
		// Nothing a person can do here: an info line under Done, as the
		// plan's (planBlocked).
		r.State, r.Problem = setupcheck.Done, takeTasksLocked
		r.Detail = "Mergepace is only watching: your tasks wait and no agent starts. " + fileModeRefuses(s.Config, takeTasksMode)
	case slices.Contains(putOff, keyAgentsTakeTasks):
		r.State, r.Problem = setupcheck.Done, takeTasksPutOff
		r.Detail = "You chose to watch first: Mergepace shows what it would have done and does nothing. Let agents take tasks when you're ready."
	default:
		r.State, r.Problem = setupcheck.Problem, takeTasksWatching
		r.Detail = "Mergepace is only watching: your tasks wait, no agent starts and nothing merges. Let agents take tasks now, or watch first and see what Mergepace would have done."
	}
	return r, true
}

// takeTasksCard fills sr, the agents-take-tasks row, for the page: its
// anchor, the Rules link once done, and for an admin the buttons, with
// the "Looser:" lines "Let agents take tasks now" confirms; anyone else
// is told who can.
func takeTasksCard(repo string, sr *setupRow, can setupCan) {
	sr.Anchor = agentsTakeTasksAnchor
	offer := sr.Problem == takeTasksWatching || sr.Problem == takeTasksPutOff
	if sr.State == setupcheck.Done && !offer {
		sr.Link, sr.Href = "Merging", mergingAt(repo, "who")
		return
	}
	if !offer {
		return
	}
	if !can.Edit {
		sr.Detail += " Only the repository's admins can turn it on."
		return
	}
	lines := takeTasksLooser()
	sr.Looser = lines
	sr.Links = []setupLink{{Text: "Let agents take tasks now", Action: "/r/" + repo + "/setup/" + setupTakeTasks, Confirm: looserKey(lines)}}
	if sr.Problem == takeTasksWatching {
		sr.Links = append(sr.Links, setupLink{Text: "Just watch first", Action: "/r/" + repo + "/setup/" + setupWatchFirst})
	}
}

// takeTasksPress is one of the card's buttons: "Let agents take tasks now"
// sets takeTasksMode as the Rules page does (setMode, with the "Looser:"
// lines posted back), "Just watch first" keeps Watch only and puts the
// step off. The caller checked that the person is an admin, asked fresh.
// status is 0 when done.
func (s *Server) takeTasksPress(r *http.Request, repo, action string) (status int, problem string) {
	if s.Settings == nil {
		return http.StatusServiceUnavailable, "This server keeps no repository settings, so what Mergepace does can't change. Whoever runs it sets up the database."
	}
	if action == setupWatchFirst {
		mode, known := s.modeOf(repo)
		if known && mode != settings.ModeWatch {
			return http.StatusConflict, "Nothing was changed: agents already take tasks here. Reload the page to see it."
		}
		return s.setupPutOffSave(repo, s.user(r), keyAgentsTakeTasks, true)
	}
	_, err := s.setMode(r.Context(), repo, s.heldByOf(r), takeTasksMode, postedConfirm(r))
	var need *errModeNeedsConfirm
	var me *modeErr
	switch {
	case err == nil:
		return 0, ""
	case errors.As(err, &need):
		// What was shown no longer matches the mode saved now.
		return http.StatusConflict, "Nothing was changed: what Mergepace does changed meanwhile. Look at the card again, then pick."
	case errors.As(err, &me):
		return me.code, me.msg
	}
	return http.StatusInternalServerError, "Nothing was changed: " + err.Error()
}

// starterRefused says which packs weren't added, naming only the ones that
// were missing ("Security basics and Tests with code weren't added").
func starterRefused(missing []packLine) string {
	if len(missing) == 0 {
		missing = []packLine{{Title: "Security basics"}, {Title: "Tests with code"}}
	}
	names := make([]string, len(missing))
	for i, l := range missing {
		names[i] = l.Title
	}
	verb := " weren't added"
	if len(names) == 1 {
		verb = " wasn't added"
	}
	return strings.Join(names, " and ") + verb
}
