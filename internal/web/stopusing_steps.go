package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/launcher/actions"
)

// stopPause pauses everything until someone resumes.
func (s *Server) stopPause(_ context.Context, repo, who string, _ int64) leaveStep {
	st := leaveStep{Title: "Pause everything"}
	if _, err := s.setPause(repo, who, time.Time{}, mayResume); err != nil {
		st.Text = err.Error()
		return st
	}
	st.OK, st.Text = true, "Paused until someone resumes: nothing merges, starts or is handed out."
	return st
}

// stopCheck stops the code host requiring Mergepace's check.
func (s *Server) stopCheck(ctx context.Context, repo, who string, _ int64) leaveStep {
	st := leaveStep{Title: "Mergepace's required check"}
	if s.GitHub == nil || s.App == nil {
		st.OK, st.Text = true, "This server can't change rules on "+hostName+": if you required \""+CheckName+"\", remove it there (below)."
		return st
	}
	if status, problem := s.unrequireMergeCheck(ctx, repo, who); status != 0 {
		st.Text = problem
		return st
	}
	// Only a known "not required" answer counts as done (fail closed): an
	// answer Mergepace couldn't read stops here, before the keys go.
	s.forgetRequire(repo)
	switch s.requireState(ctx, repo) {
	case "no", "plan":
		st.OK, st.Text = true, "Pull requests no longer wait for \""+CheckName+"\"."
	case "yes", "unpinned", "other_app":
		// Required by a rule Mergepace didn't make: it never changes those.
		st.Text = "\"" + CheckName + "\" is still required by a rule Mergepace didn't make. Remove it from that rule on " + hostName + " (" + s.rulesLink(repo) + "), then press the button again."
	default:
		st.Text = "Couldn't check that " + hostName + " no longer requires \"" + CheckName + "\". Try again in a minute."
	}
	return st
}

// stopIssue closes the status issue.
func (s *Server) stopIssue(ctx context.Context, repo, _ string, _ int64) leaveStep {
	st := leaveStep{Title: "The status issue"}
	closed, err := s.closeStatusIssue(ctx, repo, stopIssueBody)
	switch {
	case err != nil:
		s.Log.Warn("stop using: closing the status issue", "repo", repo, "err", err)
		st.Text = "Couldn't close the status issue \"" + StatusIssueTitle + "\". Try again in a minute, or close it on " + hostName + "."
		return st
	case closed:
		st.Text = "Closed \"" + StatusIssueTitle + "\"."
	default:
		st.Text = "No open status issue."
	}
	st.OK = true
	return st
}

// stopLabel removes the task label, only when Mergepace made it and no open
// issue or pull request carries it. A label it keeps is listed below the
// steps, so keeping one is not a failure; only an answer it couldn't read
// is.
func (s *Server) stopLabel(ctx context.Context, repo, who string, _ int64) leaveStep {
	st := leaveStep{Title: "The task label"}
	if s.GitHub == nil {
		st.OK, st.Text = true, "This server can't change labels on "+hostName+": remove the task label there if you don't need it (below)."
		return st
	}
	label, err := s.taskLabel(ctx, repo)
	if err != nil {
		st.Text = err.Error()
		return st
	}
	owner, name, _ := strings.Cut(repo, "/")
	kept := func(why string) leaveStep {
		st.OK, st.Text = true, "Kept \""+label+"\": "+why+" Remove it on "+hostName+" if you don't need it (below)."
		return st
	}
	desc, found, err := s.GitHub.GetLabel(ctx, owner, name, label)
	switch {
	case err != nil:
		s.Log.Warn("stop using: reading the task label", "repo", repo, "err", err)
		st.Text = "Couldn't read the task label \"" + label + "\". Try again in a minute."
		return st
	case !found:
		st.OK, st.Text, st.labelGone = true, "No task label \""+label+"\".", true
		return st
	case desc != taskLabelDescription:
		// A person made it, or changed it since: it's theirs now.
		return kept("Mergepace didn't make it, or someone changed it since.")
	}
	inUse, err := s.GitHub.LabelInUse(ctx, owner, name, label)
	switch {
	case err != nil:
		s.Log.Warn("stop using: reading who carries the task label", "repo", repo, "err", err)
		st.Text = "Couldn't check which issues carry the task label \"" + label + "\". Try again in a minute."
		return st
	case inUse:
		return kept("open issues or pull requests still carry it.")
	}
	err = s.GitHub.DeleteLabel(ctx, owner, name, label)
	var ge *github.Error
	switch {
	case errors.As(err, &ge) && ge.Status == http.StatusForbidden:
		return kept("Mergepace may not manage labels here.")
	case err != nil:
		s.Log.Warn("stop using: removing the task label", "repo", repo, "err", err)
		st.Text = "Couldn't remove the task label \"" + label + "\". Try again in a minute."
		return st
	}
	s.Log.Info("stop using: task label removed", "repo", repo, "label", label, "by", who)
	st.OK, st.Text, st.labelGone = true, "Removed \""+label+"\".", true
	return st
}

// stopWaitForCICheck is how long Stop using waits for a running check of
// the CI launcher offer, which may be adding its launchers, to end.
var stopWaitForCICheck = 20 * time.Second

// stopLaunchers removes the repository's launchers and their secrets.
func (s *Server) stopLaunchers(ctx context.Context, repo, who string, _ int64) leaveStep {
	st := leaveStep{Title: "Connections and their secrets"}
	if s.Launch.Store == nil {
		st.OK, st.Text = true, "This server keeps no connections."
		return st
	}
	// The CI launchers asked for on Agents, one per file, aren't added
	// once they land.
	offers := s.ciOfferStore()
	offered := map[string]bool{}
	if offers != nil {
		list, err := offers.CIOffersOf(ctx, repo)
		for _, o := range list {
			if err != nil {
				break
			}
			offered[o.Workflow] = true
			_, err = offers.TakeCIOffer(ctx, repo, o.Workflow, o.Created)
		}
		if err != nil {
			s.Log.Warn("stop using: dropping the CI launchers asked for", "repo", repo, "err", err)
			st.Text = "Couldn't read the connections. Try again in a minute."
			return st
		}
		s.ciChecks.setFailed(repo, false)
	}
	n, total, err := s.removeLaunchers(ctx, repo, who, func(launcher.Launcher) bool { return true })
	if err == nil && offers != nil {
		// A background check that took an offer just before can add its
		// launchers after the list above: wait for it to end, then look
		// once more and remove any an offer added (the start event's, with
		// any file Mergepace names or an offer named).
		if !s.ciChecks.wait(ctx, repo, stopWaitForCICheck) {
			s.Log.Warn("stop using: a CI launcher was still being added", "repo", repo)
			st.Text = "A connection for your tests' system was being added just then, so it may still be there. Try again in a minute."
			return st
		}
		var m, more int
		m, more, err = s.removeLaunchers(ctx, repo, who, func(l launcher.Launcher) bool {
			_, named := actions.FileNumber(l.URL)
			return l.Kind == launcher.KindStartEvent && (named || offered[l.URL])
		})
		n, total = n+m, total+more
	}
	if err != nil {
		if total == 0 {
			st.Text = "Couldn't read the connections. Try again in a minute."
		} else {
			st.Text = fmt.Sprintf("Removed %d of %d connections; couldn't remove the rest. Try again in a minute.", n, total)
		}
		return st
	}
	st.OK = true
	switch n {
	case 0:
		st.Text = "No connections."
	case 1:
		st.Text = "Removed 1 connection and its secret."
	default:
		st.Text = fmt.Sprintf("Removed %d connections and their secrets.", n)
	}
	return st
}

// removeLaunchers removes repo's launchers that match, cancelling their CI
// start keys: n were removed of total matching; err when they couldn't
// all be read or removed (logged). A removal that makes reviewer approvals
// count as another reviewer's among the launchers left says so in its
// event (removedDetail, judged by removalsCounting), so Today › Needs you
// shows it, as the Agents page's Remove does (#4944).
func (s *Server) removeLaunchers(ctx context.Context, repo, who string, match func(launcher.Launcher) bool) (n, total int, err error) {
	before, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		s.Log.Warn("stop using: reading launchers", "repo", repo, "err", err)
		return 0, 0, err
	}
	all := slices.DeleteFunc(slices.Clone(before), func(l launcher.Launcher) bool { return !match(l) })
	var gone []launcher.Launcher
	// Recorded once the removals end, judged by what they left, whether
	// or not they all worked.
	defer func() {
		_, counts := removalsCounting(before, gone, true)
		for _, l := range gone {
			s.Events.Add(events.Event{Repo: l.Repo, Kind: events.LauncherRemoved, Agent: who, Launcher: l.ID, Detail: removedDetail(l, counts[l.ID])})
		}
		if len(gone) > 0 {
			s.forgetSameAccount(repo) // a removed launcher holds nothing
		}
	}()
	for _, l := range all {
		found, err := s.Launch.Store.DeleteLauncher(ctx, repo, l.ID)
		if err != nil {
			s.Log.Warn("stop using: removing a launcher", "repo", repo, "launcher", l.ID, "err", err)
			return n, len(all), err
		}
		if !found {
			continue
		}
		n++
		gone = append(gone, l)
		if s.Issued != nil {
			if _, err := s.Issued.CancelCIStarts(l.ID, "launcher "+l.ID+" removed", s.Now()); err != nil {
				s.Log.Warn("stop using: its CI start keys are cancelled at the next read of the keys", "repo", repo, "launcher", l.ID, "err", err)
			}
		}
	}
	return n, len(all), nil
}

// removalsCounting judges removing gone, together, from before: the
// launchers set at one or more repositories, each repository's judged
// among its own as connRemoveLooser judges one removal (a builder on a
// reviewer's account goes, #4924). Stop using's and Delete my account's
// removals use it (#4944). lines are each repository's "Looser:" lines
// (connCountingLines), by its name; empty when nothing gets looser.
// counts holds the IDs of gone whose event says approvals now count
// (removedDetail): the builders among a repository's removals when its
// approvals now count, or all its removals should none be a builder.
// Launchers set at an organization or a project are judged by no
// repository's, as the Agents page's Remove judges them. Fail closed:
// without before (read false), or for one of gone missing from it, each
// builder of gone counts.
func removalsCounting(before, gone []launcher.Launcher, read bool) (lines map[string][]string, counts map[string]bool) {
	lines, counts = map[string][]string{}, map[string]bool{}
	removed := map[string]bool{}
	for _, l := range gone {
		removed[l.ID] = true
	}
	known := map[string]bool{}
	byRepo := map[string][]launcher.Launcher{}
	var order []string
	for _, l := range before {
		if !read || l.Shared() {
			continue
		}
		known[l.ID] = true
		k := strings.ToLower(l.Repo)
		if _, ok := byRepo[k]; !ok {
			order = append(order, k)
		}
		byRepo[k] = append(byRepo[k], l)
	}
	for _, k := range order {
		all := byRepo[k]
		after := slices.DeleteFunc(slices.Clone(all), func(l launcher.Launcher) bool { return removed[l.ID] })
		ls := connCountingLines(all, after, launcher.Launcher{})
		if len(ls) == 0 {
			continue
		}
		lines[all[0].Repo] = ls
		var builders, ids []string
		for _, l := range all {
			if !removed[l.ID] {
				continue
			}
			ids = append(ids, l.ID)
			if l.ServesRole(launcher.RoleBuilder) {
				builders = append(builders, l.ID)
			}
		}
		if len(builders) == 0 {
			builders = ids
		}
		for _, id := range builders {
			counts[id] = true
		}
	}
	for _, l := range gone {
		if !known[l.ID] && !l.Shared() && l.ServesRole(launcher.RoleBuilder) {
			counts[l.ID] = true
		}
	}
	return lines, counts
}

// stopKeys cancels the repository's access keys.
func (s *Server) stopKeys(_ context.Context, repo, who string, id int64) leaveStep {
	st := leaveStep{Title: "Access keys"}
	if s.Issued == nil || s.Tokens == nil {
		st.OK, st.Text = true, "This server makes no access keys."
		return st
	}
	n, err := s.Issued.CancelRepoBy(repo, who, id, s.Now())
	if n > 0 {
		s.Events.Add(events.Event{Repo: repo, Kind: events.TokenCancelledAll, Agent: who, Detail: keysText(n)})
	}
	switch {
	case errors.Is(err, agenttoken.ErrUnavailable):
		st.Text = "Mergepace can't reach its database right now, so some keys may still work. Try again in a minute."
	case errors.Is(err, agenttoken.ErrNotRead):
		st.Text = "Mergepace is still reading its saved access keys. Try again in a minute."
	case err != nil:
		s.Log.Error("stop using: cancelling access keys", "repo", repo, "err", err)
		st.Text = "Couldn't cancel the access keys. Try again."
	case n == 0:
		st.OK, st.Text = true, "No working access keys."
	default:
		st.OK, st.Text = true, keysText(n)+" cancelled. Agents still using them are refused from now on."
	}
	// Claims held by the cancelled keys (any key of repo, so also those
	// cancelled before) are given back at once (#3065).
	if st.OK {
		text, ok := s.giveBackClaimsOK(repo, 0, "stop using")
		st.OK = ok
		st.Text += text
	}
	return st
}

// stopLeft is what Mergepace can't remove from repo, one link each.
func (s *Server) stopLeft(repo string) []leaveLeft {
	guide := "/docs/how-to/uninstall"
	// stopUsing drops the label's entry (by its key) once it's gone.
	label := leaveLeft{key: leftTaskLabel, What: "Its task label, if Mergepace kept it: someone made or changed it, or an open issue or pull request still carries it", Link: "How to remove it", Href: guide}
	if l, ok := hostWeb(s.webBase()).PageLink(codehost.PageIssues, repo); ok {
		label.Link, label.Href = l.Text+" ↗", l.URL
	}
	left := []leaveLeft{
		label,
		{What: "Workflow files you added for Mergepace (one that starts agents, the step that runs mergepace ci)", Link: "How to remove them", Href: guide},
		{What: "Secrets you saved for its agents in your CI", Link: "How to remove them", Href: guide},
		{What: "Scheduled tasks or triggers you made on an agent's own platform", Link: "How to remove them", Href: guide},
		{What: "Computers running mergepace work: stop it and run mergepace logout", Link: "How to stop using Mergepace", Href: "/docs/how-to/stop-using"},
	}
	if s.reorderStopLeft != nil {
		left = s.reorderStopLeft(left)
	}
	return left
}

// rulesLink is the code host's rules page for repo, in words for a
// sentence.
func (s *Server) rulesLink(repo string) string {
	if l, ok := hostWeb(s.webBase()).PageLink(codehost.PageRules, repo); ok {
		return l.URL
	}
	return "the repository's rules"
}
