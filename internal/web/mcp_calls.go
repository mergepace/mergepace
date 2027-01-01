package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/alreadydone"
	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// mcpGetReference is get_reference for a connector sign-in: the caller
// needs live write on the repository: pickRepo asks it fresh, so
// serveReference uses that answer.
func (s *Server) mcpGetReference(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		Repo, Agent, Doc, Version string
		ID                        int64
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	if a.ID <= 0 {
		return nil, &mcp.UserError{Msg: "Send id: the reference's id, as next_task, claim_task and can_merge answers list it (references[].id)."}
	}
	agent, err := optionalAgentName(ctx, a.Agent)
	if err != nil {
		return nil, err
	}
	repo, err := s.pickRepo(ctx, a.Repo, agent, true)
	if err != nil {
		return nil, err
	}
	if len(a.Version) > maxRefVersion || notPlain(a.Version) {
		return nil, &mcp.UserError{Msg: fmt.Sprintf("version is optional: leave it out, or send the version must_read lists, at most %d characters.", maxRefVersion)}
	}
	out, err := s.serveReferenceAt(ctx, repo, a.ID, a.Doc, a.Version, agent, false)
	if err != nil {
		return nil, &mcp.UserError{Msg: err.Error()}
	}
	return out, nil
}

// principlesKeptNote is approve_pr's note when this commit's approval was
// already recorded with other principle answers (#3723).
const principlesKeptNote = "You had already approved this commit, so its first approval stays, with the principle answers sent then; " +
	"the ones sent now aren't recorded. Answers are taken once per commit: approve a newer commit to answer again."

// approveConnector is approve (a connector session's approval, bound to
// its signed-in account) that also returns the rules for agents it recorded
// the approval's rules version from (approveBoundRules), so approve_pr's
// answer carries that same read (#2608). An account that claimed tasks in
// repo is refused, and the refusal noted for a reviewer start's run, as
// approve does.
func (s *Server) approveConnector(ctx context.Context, repo string, pr int, agent, head string, answers []approvals.Answer) (approvals.Approval, rulesPart, error) {
	b := connectorBinding(ctx)
	if !b.connector {
		return approvals.Approval{}, rulesPart{}, errNoAccount
	}
	a, rules, err := s.approveWith(ctx, repo, pr, agent, head, b, answers)
	if err == errAccountClaimed {
		s.approveRefusedByRun(ctx, repo, pr, agent, b.maker)
	}
	return a, rules, err
}

// mcpLeaseOp renews or releases a claim the caller may change: one of their
// own sessions' (made by this person's account on the connector, see
// mcpHolder and lease.Lease.HeldByPerson: a renamed login keeps its claims,
// and whoever takes over an old login doesn't get them; a claim saved
// before holders were kept compares the login in front of its agent name),
// or any claim in a repository they administer.
// Other claims, including those made through an access key of the same
// login, and claims in repositories the caller can't write to, look
// missing, so IDs can't be probed.
func (s *Server) mcpLeaseOp(ctx context.Context, args json.RawMessage, release bool) (any, error) {
	var a struct {
		LeaseID      string   `json:"lease_id"`
		Reason       string   `json:"reason"`
		Why          string   `json:"why"`
		Proof        []string `json:"proof"`
		PushedBranch string   `json:"pushed_branch"`
		Question     string   `json:"question"`
		After        string   `json:"after"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	branch := strings.TrimSpace(a.PushedBranch)
	if !release && (a.Reason != "" || a.Why != "" || len(a.Proof) > 0 || branch != "" || a.Question != "" || a.After != "") {
		return nil, &mcp.UserError{Msg: "Send only lease_id to renew a claim."}
	}
	if msg := releaseProblem(a.Reason, a.Why, branch); msg != "" {
		return nil, &mcp.UserError{Msg: msg}
	}
	if msg := releaseAskProblem(a.Reason, branch, a.Question, a.After); msg != "" {
		return nil, &mcp.UserError{Msg: msg}
	}
	missing := &mcp.UserError{Msg: "No active claim with that ID. It may have expired; ask for your next task again."}
	l, ok, err := s.Router.Leases.Lookup(a.LeaseID, s.Now())
	if err != nil {
		return nil, &mcp.UserError{Msg: claimsUnreadMsg}
	}
	if !ok {
		return s.mcpEnded(ctx, a.LeaseID, release && a.Reason == "" && branch == "" && a.Question == "" && a.After == "", missing)
	}
	// One permission lookup, asked fresh from GitHub, answers both
	// questions: write access to act at all, and admin to act on another
	// login's claim. Either refusal looks like a missing claim, so claim IDs
	// can't be probed.
	//
	// A claim that isn't the caller's own looks missing without the lookup,
	// so during a GitHub outage a claim ID that exists and one that doesn't
	// get the same answer (only an admin may act on another's claim, which
	// the lookup can tell).
	u := mcpUser(ctx)
	own := l.HeldByPerson(u.ID, u.Login)
	perm, err := s.permission(ctx, u.Login, u.ID, l.Repo, true)
	if err != nil {
		s.Log.Warn("connector: access check", "repo", l.Repo, "err", err)
		if !own {
			return nil, missing
		}
		if msg, ok := refusedTooOftenMsg(err); ok {
			return nil, &mcp.UserError{Msg: msg}
		}
		return nil, &mcp.UserError{Msg: accessCheckFailed}
	}
	if perm != "admin" && perm != "write" {
		return nil, missing
	}
	if perm != "admin" && !own {
		return nil, missing
	}
	if own { // an admin acting on another's claim isn't its run
		// A run a person stopped (#1020) renews or gives back nothing more.
		if err := s.mcpStopped(ctx, l.Repo, l.Agent); err != nil {
			return nil, err
		}
		s.mcpCalledIn(ctx, l.Repo, l.Agent)
	}
	if release {
		if a.Reason == route.NoDocsNeeded {
			// Closed before the claim ends, so no one is handed the task
			// in between; a refusal keeps the claim.
			if err := s.Router.CloseDocsTask(l.Repo, l.Task, l.Agent, a.Why); err != nil {
				return nil, &mcp.UserError{Msg: err.Error()}
			}
		}
		if a.Reason == alreadydone.Reason {
			// Saved before the claim ends, so no one is handed the task
			// while a reviewer checks it; a refusal keeps the claim (#64).
			if err := s.Router.SaveDoneClaim(ctx, l, a.Why, a.Proof); err != nil {
				_, msg := doneRefusal(err)
				return nil, &mcp.UserError{Msg: msg}
			}
		}
		if branch != "" {
			// Saved before the claim ends, so no other task is handed its
			// files in between; a refusal keeps the claim.
			if _, msg := s.saveHandoff(ctx, l, branch, strings.TrimSpace(a.Why)); msg != "" {
				return nil, &mcp.UserError{Msg: msg}
			}
		}
		if _, msg := s.releaseAsks(ctx, l, a.Question, a.After); msg != "" {
			return nil, &mcp.UserError{Msg: msg}
		}
		// Saved with the give-back, as the agent's own words (#6491).
		s.Router.NoteGiveBackWhy(l.Repo, l.Task, a.Why)
		if err := s.Router.Leases.Release(l.ID); err != nil && !errors.Is(err, lease.ErrNotFound) {
			return nil, routeFail(err)
		}
		s.afterRelease(l.Repo)
		if a.Reason == alreadydone.Reason {
			return doneReleased(l.Task), nil
		}
		return releasedAnswer(l.Task, a.Reason == route.NoDocsNeeded, branch, a.Question != "" || a.After != ""), nil
	}
	// A run started for another role than builder can't keep a claim.
	// The same check as next_task's (mcpRoleCheck, #4558).
	if own {
		if err := s.mcpRoleCheck(ctx, l.Repo, l.Agent, useTake); err != nil {
			return nil, err
		}
	}
	// The run that holds it past its limit (#315) isn't renewed: the
	// claim ends at its time. An admin renewing another's claim isn't
	// that run.
	if own {
		// Its work stopped being useful though the claim stays
		// (lease.Store.MarkEnded, #2752): not renewed, the run stops. One
		// canceled or deleted in its task tool ends here.
		s.Router.EndToolTask(ctx, l.Repo, l.Task)
		if e, ok, err := s.Router.Leases.Ended(l.ID, s.Now()); err != nil {
			return nil, &mcp.UserError{Msg: claimsUnreadMsg}
		} else if ok {
			return stopOf(e), nil
		}
		if out, held := s.renewHeld(ctx, l); held {
			return out, nil
		}
	}
	// The caller's own claim with no holder takes the caller's account
	// (RenewBy, #419); an admin renewing another's claim leaves it as it is.
	holder := ""
	if own {
		holder = route.HolderFrom(ctx)
	}
	nl, err := s.Router.Leases.RenewBy(l.ID, holder, s.Router.RenewTTL(l.Repo, l), s.Now())
	if errors.Is(err, lease.ErrNotFound) {
		return s.mcpEnded(ctx, l.ID, false, missing) // it may have ended just now
	}
	if err != nil {
		return nil, routeFail(err)
	}
	return nl, nil
}

// mcpEnded answers renew_claim (or, with release, release_claim) for a
// claim id that isn't active: when it ended a moment ago while its run may
// still be working (lease.End, #2752) and the caller made it in their own
// name, stop with the reason (for a release, that there is nothing to give
// back); else missing, as before. Only the claim's own maker is told, with
// no GitHub call, so claim IDs can't be probed.
func (s *Server) mcpEnded(ctx context.Context, id string, release bool, missing error) (any, error) {
	e, ok, err := s.Router.Leases.Ended(id, s.Now())
	if err != nil {
		return nil, &mcp.UserError{Msg: claimsUnreadMsg}
	}
	u := mcpUser(ctx)
	if !ok || !(lease.Lease{Agent: e.Agent, Holder: e.Holder}).HeldByPerson(u.ID, u.Login) {
		return nil, missing
	}
	if release {
		return endedRelease(e), nil
	}
	return stopOf(e), nil
}

// addFilesOutage is how long a kept answer of write or admin may stand for
// add_files while GitHub can't answer. It is short: the claim's holder
// confirmed write access when they took it.
const addFilesOutage = 15 * time.Minute

// mcpAddFiles is add_files (#2749): the caller's own claim (as
// mcpLeaseOp finds it, but never another's, not even for an admin) gets the
// files that are free and not risky (route.Router.AddFiles). A claim that
// isn't the caller's, or that they can no longer write to, looks missing.
// The files added are recorded as a claim_paths_added event, so the
// Activity page and the stats (pr_outside_paths) see them.
func (s *Server) mcpAddFiles(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		LeaseID string `json:"lease_id"`
		Paths   []string
		Why     string `json:"why"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	if len(a.Paths) == 0 || len(a.Paths) > 200 {
		return nil, &mcp.UserError{Msg: `Send 1 to 200 "paths".`}
	}
	paths, ok := route.ClaimPaths(a.Paths)
	if !ok {
		return nil, &mcp.UserError{Msg: route.PathRule}
	}
	why := strings.TrimSpace(a.Why)
	if len(why) > route.MaxCloseWhy || !route.PlainText(why) || strings.ContainsAny(why, "\r\n") {
		return nil, &mcp.UserError{Msg: fmt.Sprintf("Send why as one line of plain text, at most %d characters, or leave it out.", route.MaxCloseWhy)}
	}
	missing := &mcp.UserError{Msg: "No active claim of yours with that ID. It may have expired; ask for your next task again."}
	l, ok, err := s.Router.Leases.Lookup(a.LeaseID, s.Now())
	if err != nil {
		return nil, &mcp.UserError{Msg: claimsUnreadMsg}
	}
	u := mcpUser(ctx)
	if u == nil || ok && !l.HeldByPerson(u.ID, u.Login) {
		return nil, missing
	}
	if !ok {
		return s.mcpEnded(ctx, a.LeaseID, false, missing) // stop, when its task went on
	}
	perm, err := s.permission(ctx, u.Login, u.ID, l.Repo, true)
	if err != nil {
		s.Log.Warn("connector: access check", "repo", l.Repo, "err", err)
		if msg, ok := refusedTooOftenMsg(err); ok {
			return nil, &mcp.UserError{Msg: msg}
		}
		// The person holds this claim, so write access was confirmed when
		// it was handed out. While GitHub can't answer (a used-up limit
		// included), an answer of write or admin up to addFilesOutage old
		// stands. Never anything else: access that was never confirmed, or
		// was confirmed as missing, is still refused.
		kept, found := s.keptPerm(permKey(u.Login, u.ID, l.Repo, false), addFilesOutage)
		if !found || (kept != "write" && kept != "admin") {
			if msg, _, ok := limitText(err, s.Now()); ok {
				return nil, &mcp.UserError{Msg: msg}
			}
			return nil, &mcp.UserError{Msg: accessCheckFailed}
		}
		perm = kept
	}
	if perm != "admin" && perm != "write" {
		return nil, missing
	}
	if err := s.mcpStopped(ctx, l.Repo, l.Agent); err != nil {
		return nil, err
	}
	s.mcpCalledIn(ctx, l.Repo, l.Agent)
	// The same check as next_task's (mcpRoleCheck, #4558).
	if err := s.mcpRoleCheck(ctx, l.Repo, l.Agent, useTake); err != nil {
		return nil, err
	}
	res, err := s.Router.AddFiles(ctx, l.ID, paths)
	switch {
	case errors.Is(err, lease.ErrNotFound):
		return nil, missing
	case errors.Is(err, route.ErrTooManyFiles):
		return nil, &mcp.UserError{Msg: fmt.Sprintf("A claim lists at most %d paths, and these would make more. Add only the files you'll change, or ask on the task.", route.MaxClaimFiles)}
	case err != nil:
		return nil, routeFail(err)
	}
	s.seen(ctx, l.Repo, l.Agent)
	if len(res.Added) > 0 {
		s.Events.Add(events.Event{Repo: l.Repo, Kind: events.ClaimPathsAdded, Agent: l.Agent, Task: l.Task,
			Detail: why, Paths: events.ClaimPaths(res.Added)})
	}
	return addedView{Repo: l.Repo, AddResult: res, kindsPart: addedKinds(ctx, s, l, res.Added)}, nil
}

// addedView is add_files' answer: route.AddResult with its repository.
type addedView struct {
	Repo string `json:"repo"`
	route.AddResult
	// The kinds of work the added files bring that the claim wasn't given
	// yet (claimKinds.added).
	kindsPart
}

// mcpStartWriter is lookupStart's check for connector user u: only write
// access to a start's repository finds it; a start elsewhere looks missing.
func (s *Server) mcpStartWriter(ctx context.Context, u *oauth.User) func(st launcher.Start) (bool, error) {
	return func(st launcher.Start) (bool, error) {
		perm, err := s.permission(ctx, u.Login, u.ID, st.Repo, true)
		if err != nil {
			if msg, ok := refusedTooOftenMsg(err); ok {
				return false, &mcp.UserError{Msg: msg}
			}
			if msg, _, ok := limitText(err, s.Now()); ok {
				return false, &mcp.UserError{Msg: msg}
			}
			s.Log.Warn("connector: access check", "repo", st.Repo, "err", err)
			return false, &mcp.UserError{Msg: accessCheckFailed}
		}
		return perm == "admin" || perm == "maintain" || perm == "write", nil
	}
}

// mcpMarkFollowUps is mark_follow_ups (#2404): only from a planner start
// the caller took with start_info (its first asker's account), while it is
// open, for its own repository's follow-ups. Anything it can't check
// refuses.
func (s *Server) mcpMarkFollowUps(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		StartID string `json:"start_id"`
		Repo    string
		IDs     []int64 `json:"ids"`
		State   string
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	u := mcpUser(ctx)
	if u == nil || u.ID == 0 {
		return nil, &mcp.UserError{Msg: signInAgain}
	}
	id, repo := strings.TrimSpace(a.StartID), strings.TrimSpace(a.Repo)
	if !validStartID(id) {
		return nil, &mcp.UserError{Msg: "mark_follow_ups is for a planner run Mergepace started: send its start ID (s-…, from the end of the message that started it). With none, stop."}
	}
	if repo != "" && !validRepo(repo) {
		return nil, &mcp.UserError{Msg: `"repo" must be owner/name, for example acme/app.`}
	}
	if a.State != store.FollowUpFiled && a.State != store.FollowUpSkipped {
		return nil, &mcp.UserError{Msg: `"state" must be filed or skipped.`}
	}
	if len(a.IDs) == 0 || len(a.IDs) > followUpsMarkMax {
		return nil, &mcp.UserError{Msg: fmt.Sprintf(`Send 1 to %d follow-up ids in "ids", from start_info's data.`, followUpsMarkMax)}
	}
	for _, n := range a.IDs {
		if n <= 0 {
			return nil, &mcp.UserError{Msg: `Each of "ids" is a follow-up's id from start_info's data: a whole number from 1.`}
		}
	}
	st, err := s.takenStart(ctx, u, repo, id, "mark its follow-ups", ": only planner runs mark follow-ups. Stop here.", launcher.RolePlanner)
	if err != nil {
		return nil, err
	}
	return s.markFollowUps(ctx, st, a.IDs, a.State)
}

// takenStart is start id (in repo when it is named) for a connector tool
// only a run of roles may use: found only when connector user u has write
// access to its repository, of one of roles, taken by u's account with
// start_info, and still open. Anything else, or anything it can't check,
// refuses in words: a start of another role is told "This run was started
// as <role> (start <id>)" then wrongRole; a start someone else took, that
// only the run that took it can do (what it does).
func (s *Server) takenStart(ctx context.Context, u *oauth.User, repo, id, does, wrongRole string, roles ...launcher.Role) (launcher.Start, error) {
	st, err := s.lookupStart(ctx, repo, id, s.mcpStartWriter(ctx, u))
	var se *startInfoErr
	if errors.As(err, &se) {
		return launcher.Start{}, &mcp.UserError{Msg: se.msg}
	}
	if err != nil {
		return launcher.Start{}, err
	}
	if !slices.Contains(roles, st.Role) {
		return launcher.Start{}, &mcp.UserError{Msg: fmt.Sprintf("This run was started as %s (start %s)%s", aRole(st.Role), st.ID, wrongRole)}
	}
	if st.BoundTo == "" || st.BoundTo != lease.AccountHolder(u.ID) {
		return launcher.Start{}, &mcp.UserError{Msg: "Only the run that took this start with start_info can " + does + ". Call start_info with your start ID first; if it says the start is taken, stop."}
	}
	if !st.Open(s.Now()) {
		return launcher.Start{}, &mcp.UserError{Msg: errStartClosed.msg}
	}
	return st, nil
}

// approveNoKeySent ends approve_pr's refusal of an approval sent without a
// key from an account that claimed tasks (#3167): a reviewer run that got
// no approval key names start_info's reason on the pull request.
const approveNoKeySent = "No key was sent: if start_info gave your run no approval_key, say so on the pull request with its approval_key_missing reason."

// mcpCalledIn notes an agent's call through the connector: the repository is
// active for the merge check sweep's pace (#3533), and the start it names is
// marked called in (noteMCPCallIn).
func (s *Server) mcpCalledIn(ctx context.Context, repo, agent string) {
	s.noteRepoActive(repo)
	s.noteMCPCallIn(ctx, repo, agent)
}
