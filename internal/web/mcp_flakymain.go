package web

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/route"
)

// report_flaky_main (#6445): a fix-main builder ran the failing test again
// and it passed every time, so there is nothing to fix. Mergepace then
//   - runs main's failed jobs again once, only when ci.rerun_failed_on_main
//     is on and the code host allows it (never otherwise: it writes to CI);
//   - files, or comments on, the one task for that test (flaky.issues, as
//     for any flaky test);
//   - ends the builder's fix-main claim.
//
// If the re-run fails again, main stays red and the fix-main task is
// offered again, marked "failed twice" (route's fixMainBody). The test is
// the builder's words: data written as a name, never as instructions.

// flakyMainKey is the saved claim (EventOnce) that makes the re-run once per
// failing commit of main, across restarts and server copies.
func flakyMainKey(head string) string {
	return "rerun-flaky-main:" + strings.ToLower(head)
}

// flakyMainAnswer is report_flaky_main's answer.
type flakyMainAnswer struct {
	Status  string `json:"status"`  // "released"
	Rerun   string `json:"rerun"`   // route.FlakyRerun's outcome
	Task    string `json:"task"`    // "filed" (asked for) or "off"
	Message string `json:"message"` // what happens next
}

func (s *Server) reportFlakyMainTool() mcp.Tool {
	return mcp.Tool{
		Name: "report_flaky_main", Title: "Report that main's failure is flaky",
		Description: "For a fix-main run only: you ran the failing test again with -count=20 (and -race where the repository uses it) and it passed every time, " +
			"so there is nothing to fix. Send your fix-main claim's lease_id and the test's name. Where the repository turned on ci.rerun_failed_on_main, " +
			"Mergepace runs main's failed jobs again once; it files (or comments on) the one task for that test where flaky.issues is on; and it ends your claim. " +
			"If the re-run fails again, the fix-main task is offered again, marked as failed twice. Then stop.",
		InputSchema: obj(map[string]any{"repo": repoProp, "agent": agentProp, "lease_id": leaseProp,
			"test": map[string]any{"type": "string", "maxLength": maxFlakyTest, "description": "The flaky test's name, e.g. TestRaceOnStart."},
		}, "agent", "lease_id", "test"),
		Annotations: map[string]any{"destructiveHint": false, "idempotentHint": true},
		Call: func(ctx context.Context, args json.RawMessage) (any, error) {
			var a struct {
				Repo, Agent, Test string
				LeaseID           string `json:"lease_id"`
			}
			if err := decode(args, &a); err != nil {
				return nil, err
			}
			f := &flakyReport{Test: a.Test}
			if msg := flakyRefusal(f); msg != "" {
				return nil, &mcp.UserError{Msg: msg}
			}
			agent, err := agentName(ctx, a.Agent)
			if err != nil {
				return nil, err
			}
			repo, err := s.pickRepo(ctx, a.Repo, agent, true)
			if err != nil {
				return nil, err
			}
			if err := s.mcpStopped(ctx, repo, agent); err != nil {
				return nil, err
			}
			return s.reportFlakyMain(ctx, repo, agent, a.LeaseID, f.Test)
		},
	}
}

// reportFlakyMain acts on agent's report that main's failure is the flaky
// test, under its fix-main claim leaseID in repo.
func (s *Server) reportFlakyMain(ctx context.Context, repo, agent, leaseID, test string) (any, error) {
	missing := &mcp.UserError{Msg: msgNoFixMainClaim}
	if s.Router == nil {
		return nil, missing
	}
	l, ok, err := s.Router.Leases.Lookup(leaseID, s.Now())
	if err != nil {
		return nil, &mcp.UserError{Msg: claimsUnreadMsg}
	}
	u := mcpUser(ctx)
	// Only the claim's own run, and only the fix-main claim: no other
	// claim ID can be probed or ended from here.
	if !ok || !strings.EqualFold(l.Repo, repo) || l.Task != route.FixMainRef || !l.HeldByPerson(u.ID, u.Login) {
		return nil, missing
	}
	s.mcpCalledIn(ctx, repo, agent)
	ans, err := s.flakyMainReported(ctx, repo, l, test)
	var refused *flakyMainRefusal
	if errors.As(err, &refused) {
		return nil, &mcp.UserError{Msg: refused.msg}
	}
	if err != nil {
		return nil, routeFail(err)
	}
	return ans, nil
}

// msgNoFixMainClaim refuses a flaky-main report without the caller's own
// fix-main claim in the repository: the same words whatever the reason, so
// no other claim ID can be probed.
const msgNoFixMainClaim = "No active fix-main claim with that ID in this repository. It may have expired; ask for your next task again."

// flakyMainRefusal is why a flaky-main report changed nothing, in words
// for the run; unread when main's runs couldn't be read (try again).
type flakyMainRefusal struct {
	msg    string
	unread bool
}

func (e *flakyMainRefusal) Error() string { return e.msg }

// flakyMainReported does what a report that main's failure is the flaky
// test asks, for the caller's own fix-main claim l in repo: both the
// connector (reportFlakyMain) and the API (apiFlakyMain) check whose claim
// it is first, each in its own way, then come here. The error is a
// *flakyMainRefusal, or the claims' store's when the claim can't be ended.
func (s *Server) flakyMainReported(ctx context.Context, repo string, l lease.Lease, test string) (flakyMainAnswer, error) {
	head, err := s.Router.MainFailingHead(ctx, repo)
	if err != nil {
		return flakyMainAnswer{}, &flakyMainRefusal{unread: true, msg: "Mergepace couldn't read main's failing runs just now, so nothing was changed. Try again in a minute, or give your claim back (release_claim) with why."}
	}
	if head == "" {
		return flakyMainAnswer{}, &flakyMainRefusal{msg: "Main isn't failing on one commit right now (it may be green again, or fail on more than one commit), so nothing was changed. Look at the newest runs on main; if it is green, give your claim back (release_claim) and stop."}
	}
	res, rerr := s.Router.RerunMainReportedFlaky(ctx, repo, head, func() bool { return s.firstEventOnce(repo, flakyMainKey(head)) })
	if rerr != nil {
		s.Log.Warn("flaky main: the failed jobs weren't re-run", "repo", repo, "outcome", string(res), "err", rerr)
	}
	if res == route.FlakyRerunStarted {
		s.Router.Invalidate(repo)
	}
	// The one task for the test, as for any flaky test (flaky.issues on, a
	// GitHub task source); otherwise Stuck now still shows it.
	filed := s.writeFlakyMainTask(ctx, repo, head, test)
	s.Router.NoteGiveBackWhy(repo, l.Task, "flaky on main: "+test)
	if err := s.Router.Leases.Release(l.ID); err != nil && !errors.Is(err, lease.ErrNotFound) {
		return flakyMainAnswer{}, err
	}
	s.afterRelease(repo)
	return flakyMainAnswer{Status: "released", Rerun: flakyAnswerOf(res).Rerun, Task: filed, Message: flakyMainMessage(res, filed)}, nil
}

// writeFlakyMainTask files or updates the flaky test's task: "filed" when
// the repository's settings allow it, "off" when they don't.
func (s *Server) writeFlakyMainTask(ctx context.Context, repo, head, test string) string {
	if !s.flakyIssuesOn() || !s.repoAlertsFor(ctx, repo, statusIssueFresh).FlakyIssues {
		return "off"
	}
	e := events.Event{At: s.Now(), Repo: repo, Kind: events.Flaky, Detail: events.FlakyDetail(head, "main", []string{test})}
	s.writeOwnFlakyIssues(ctx, repo, e, "")
	return "filed"
}

// flakyMainMessage says what happens next, in plain words.
func flakyMainMessage(res route.FlakyRerun, task string) string {
	var b strings.Builder
	switch res {
	case route.FlakyRerunStarted:
		b.WriteString("Mergepace runs main's failed jobs again once. No fixer starts until they finish: if they pass, main is green; if they fail again, the fix-main task is offered again, marked as failed twice.")
	case route.FlakyRerunDone:
		b.WriteString("Main's failed jobs were already run again once, so they aren't run again. The fix-main task stays open, marked as failed twice.")
	case route.FlakyRerunNothing:
		b.WriteString("Main has no finished run that failed to run again (CI may still be running).")
	case route.FlakyRerunNotAllowed:
		b.WriteString("GitHub refused to run the failed jobs again (the GitHub App needs Actions: read and write), so nothing was run again. Main stays red until a person runs them again.")
	case route.FlakyRerunUnread:
		b.WriteString("Mergepace couldn't reach GitHub to run the failed jobs again, so they may not have started.")
	default:
		b.WriteString("Running main's failed jobs again is off in this repository (ci.rerun_failed_on_main in .mergepace.yml), so nothing was run again. Main stays red until a person runs them again.")
	}
	if task == "filed" {
		b.WriteString(" Mergepace files or updates the flaky test's task where GitHub issues are a task source.")
	} else {
		b.WriteString(" No task was filed (flaky.issues is off here); Stuck now shows the test.")
	}
	b.WriteString(" Your claim is given back: stop.")
	return b.String()
}
