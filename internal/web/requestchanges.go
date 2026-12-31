package web

// A kind of reviewer asks for changes with a tool of its own,
// request_changes (#1514; docs/design/kinds/README.md, "Approving"). Every
// agent may write as one account, so a comment can't say which kind asked:
// the tool takes the kind from the run's own start, as an approval does
// (approvalKind), never from what the agent sends. The request is saved
// (approvals.Store.AskChanges) before the answer, so every server copy
// holds the pull request at once; the merge decision reads it
// (kindLinesOn), the check shows it (kindAsksCheck) and the dispatcher
// starts a fixer for it (kindChangeRequest).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/mcp"
)

// Refusals of request_changes, with what to do next.
const (
	// askNoKindSent: the call named a kind. The kind is the start's.
	askNoKindSent = `Don't send "kind": Mergepace takes it from the start that began your run. Send pr, head and findings only.`
	// askNotKind: the run wasn't started to review for one kind.
	askNotKind = "Only a reviewer run started for one kind of reviewer (its start_info answer names the kind) can call request_changes. " +
		"A builder never asks for changes. The general reviewer asks with the line `Review on <SHA>: Request changes` in its comment, as its instructions say."
	// errAskNotSaved: the request couldn't be saved.
	askNotSaved = "Mergepace couldn't save this request for changes just now, so nothing holds the pull request yet. Send it again in a minute."
)

// errAskNotSaved: the request couldn't be saved, so it holds nothing.
var errAskNotSaved = errors.New(askNotSaved)

// requestChangesTool is the connector's request_changes tool.
func (s *Server) requestChangesTool() mcp.Tool {
	return mcp.Tool{
		Name: "request_changes", Title: "Ask for changes as one kind of reviewer",
		Description: "For a reviewer run started for one kind of reviewer (start_info names the kind): ask for changes on a pull request's " +
			"latest commit, with your findings. Mergepace takes the kind from your run's start, so don't send one. Use this, never a comment, " +
			"for your verdict: it holds the pull request until your kind approves a later commit or a person approves, and starts a builder " +
			"to fix the findings. An advice only kind may call it too: its findings show on the merge check, and nothing waits. " +
			"Send key (the approval_key start_info gave your run) when you have one.",
		InputSchema: obj(map[string]any{"repo": repoProp, "agent": agentProp, "key": approvalKeyProp,
			"pr":   map[string]any{"type": "integer", "minimum": 1, "description": "The pull request number."},
			"head": map[string]any{"type": "string", "maxLength": 64, "description": "The full SHA of the commit you reviewed (the pull request's latest)."},
			"findings": map[string]any{"type": "string", "maxLength": approvals.MaxFindings,
				"description": "What has to change, and where (file and line), in plain words: the blocking findings only."},
		}, "agent", "pr", "head", "findings"),
		Call: func(ctx context.Context, args json.RawMessage) (any, error) {
			if sentKind(args) {
				return nil, &mcp.UserError{Msg: askNoKindSent}
			}
			var a struct {
				Repo, Agent, Head, Key, Findings string
				PR                               int
			}
			if err := decode(args, &a); err != nil {
				return nil, err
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
			s.mcpCalledIn(ctx, repo, agent)
			if a.PR <= 0 || !validHead(a.Head) {
				return nil, &mcp.UserError{Msg: `Send "pr" (the pull request number) and "head" (the full SHA of the commit you reviewed, in hex).`}
			}
			findings, err := approvals.CleanFindings(a.Findings)
			if err != nil {
				return nil, &mcp.UserError{Msg: err.Error()}
			}
			b, name := connectorBinding(ctx), agent
			if key := strings.TrimSpace(a.Key); key != "" {
				if b, name, err = s.mcpApprovalKey(ctx, repo, agent, key); err != nil {
					msg, _ := approveFail(repo, err)
					return nil, &mcp.UserError{Msg: msg}
				}
			} else if !b.connector {
				return nil, &mcp.UserError{Msg: errNoAccount.Error()}
			}
			s.seen(mcpHolder(ctx), repo, agent)
			r, err := s.askChanges(ctx, repo, a.PR, name, a.Head, findings, b)
			if err != nil {
				msg, _ := askFail(repo, err)
				return nil, &mcp.UserError{Msg: msg}
			}
			return askAnswer(r), nil
		},
	}
}

// sentKind reports whether args name a kind: the kind is the start's,
// never the caller's, so such a call is refused with what to send.
func sentKind(args json.RawMessage) bool {
	var m map[string]json.RawMessage
	if json.Unmarshal(args, &m) != nil {
		return false
	}
	_, ok := m["kind"]
	return ok
}

// apiRequestChanges is POST /api/v1/request-changes {repo, pr, agent,
// head, findings}: request_changes through an access key. The request is
// bound to the key, and its kind is the key's start's.
func (s *Server) apiRequestChanges(w http.ResponseWriter, r *http.Request) {
	if !roleAllows(w, r, agenttoken.RoleReviewer) {
		return
	}
	req, ok := readReq(w, r)
	if !ok || !validRepoAgent(w, req) {
		return
	}
	if req.Kind != "" {
		writeErr(w, http.StatusUnprocessableEntity, askNoKindSent)
		return
	}
	if req.PR <= 0 || !validHead(req.Head) {
		writeErr(w, http.StatusUnprocessableEntity, `Send "pr" (the pull request number) and "head" (the full SHA of the commit you reviewed, in hex).`)
		return
	}
	if !inScope(w, r, req.Repo) {
		return
	}
	s.noteRepoActive(req.Repo)
	findings, err := approvals.CleanFindings(req.Findings)
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if !apiAgentOwner(w, r, req.Agent) {
		return
	}
	b, ok := s.tokenBinding(w, r, req.Repo)
	if !ok {
		return
	}
	s.seen(r.Context(), req.Repo, req.Agent)
	c, err := s.askChanges(r.Context(), req.Repo, req.PR, approverName(r.Context(), req.Agent), req.Head, findings, b)
	if err != nil {
		msg, code := askFail(req.Repo, err)
		writeErr(w, code, msg)
		return
	}
	writeJSON(w, http.StatusOK, askAnswer(c))
}

// askAnswer is request_changes' answer for the saved request r.
func askAnswer(r approvals.ChangeRequest) map[string]any {
	msg := fmt.Sprintf("Saved: the %s reviewer asked for changes on %s. Mergepace holds #%d and starts a builder to fix them; "+
		"your kind is asked again on its next commit. Stop now.", r.Kind, short(r.SHA), r.PR)
	if r.Advice {
		msg = fmt.Sprintf("Saved: the %s reviewer's findings on %s show on the merge check. This kind is advice only here, so nothing waits for it. Stop now.", r.Kind, short(r.SHA))
	}
	return map[string]any{"status": "asked", "repo": r.Repo, "pr": r.PR, "head": r.SHA, "kind": r.Kind, "advice": r.Advice, "message": msg}
}

// askFail turns an error asking for changes in repo into words for the
// agent, and the HTTP status for the API.
func askFail(repo string, err error) (string, int) {
	if errors.Is(err, errAskNotSaved) {
		return askNotSaved, http.StatusServiceUnavailable
	}
	return approveFail(repo, err)
}

// askChanges saves a request for changes on pull request pr's head by
// agent, through binding b, with findings (already CleanFindings'). It is
// refused when head isn't the pull request's latest commit, when agent's
// name carries another account's start (startNameRefusal), and when the
// run wasn't started to review for a kind still in force: the kind is the
// start's own (approvalKind). A start or kinds that can't be read refuse
// (fail closed). An advice only kind's request is saved as advice.
func (s *Server) askChanges(ctx context.Context, repo string, pr int, agent, head, findings string, b binding) (approvals.ChangeRequest, error) {
	agent = strings.TrimSpace(agent)
	head = strings.ToLower(strings.TrimSpace(head))
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	owner, name, _ := strings.Cut(repo, "/")
	p, err := pullReads(s, repo).GetPull(ctx, owner, name, pr)
	if err != nil {
		return approvals.ChangeRequest{}, err
	}
	if p.State != "open" || p.Merged {
		return approvals.ChangeRequest{}, errClosed
	}
	if head != p.Head.SHA {
		return approvals.ChangeRequest{}, &approveError{fmt.Sprintf("The pull request changed: its latest commit is %s, not %s. Review the new commit, then send your verdict on it.", p.Head.SHA, head)}
	}
	ns := newNamedStart(agent)
	if err := s.startNameRefusal(ctx, repo, agent, b, ns); err != nil {
		return approvals.ChangeRequest{}, err
	}
	kind, err := s.approvalKind(ctx, repo, b, ns)
	if err != nil {
		return approvals.ChangeRequest{}, err
	}
	if kind == "" {
		return approvals.ChangeRequest{}, &approveError{askNotKind}
	}
	kinds, err := kindReadsOf(ctx, s, repo).kinds(repo)
	if err != nil {
		s.Log.Warn("reading the kinds of reviewers for a request for changes", "repo", repo, "pr", pr, "err", err)
		return approvals.ChangeRequest{}, errStartUnread
	}
	k, ok := kindNamed(kinds, kind)
	if !ok {
		return approvals.ChangeRequest{}, &approveError{fmt.Sprintf("This run was started for the %s reviewer, which is no longer on for %s, so its request would hold nothing. Stop: there is nothing to review.", kind, repo)}
	}
	r := approvals.ChangeRequest{ID: approvals.NewRequestID(), Repo: repo, PR: pr, SHA: p.Head.SHA, Kind: strings.TrimSpace(k.Name),
		Agent: agent, Findings: findings, Advice: !k.Needed(), At: s.Now().UTC()}
	if err := s.Approvals.AskChanges(ctx, r); err != nil {
		s.Log.Warn("couldn't save a request for changes", "repo", repo, "pr", pr, "err", err)
		return approvals.ChangeRequest{}, errAskNotSaved
	}
	s.forgetPR(repo, pr)
	s.queueCheck(repo, pr)
	s.Log.Info("changes asked through Mergepace", "repo", repo, "pr", pr, "agent", agent, "kind", r.Kind, "advice", r.Advice)
	return r, nil
}

// kindChangeRequest is the fixer's request for pull request number at
// head (#1514): the newest needed kind's request saved on that head that
// still holds it, as ans (the merge decision of that head) shows it, or
// nil. A request on an older head starts no fixer: that commit's builder
// pushed already, and the kind is asked again on the new one. task is the
// pull request's task.
func kindChangeRequest(ans mergeAnswer, number int, head, task string) *dispatch.ChangeRequest {
	if ans.Head != head {
		return nil
	}
	var newest *approvals.ChangeRequest
	for i, r := range ans.kindAsks {
		if !r.Advice && r.SHA == head && (newest == nil || r.At.After(newest.At)) {
			newest = &ans.kindAsks[i]
		}
	}
	if newest == nil {
		return nil
	}
	return &dispatch.ChangeRequest{PR: number, ReviewID: newest.ReviewID(), ReviewAt: newest.At, Task: task, Writer: true}
}

// kindFixFindings is review_findings for a builder started to fix a
// kind's request (reviewID names it, approvals.RequestOf): its findings
// as saved, marked as outside text, or none when it can't be read.
func (s *Server) kindFixFindings(ctx context.Context, repo, reviewID string) *fixFindings {
	id, _ := approvals.RequestOf(reviewID)
	r, ok, err := s.Approvals.RequestByID(ctx, repo, id)
	if err != nil || !ok {
		if err != nil {
			s.Log.Warn("start_info: reading a kind's request for changes", "repo", repo, "err", err)
		}
		return &fixFindings{Note: noFixFindingsNote}
	}
	return &fixFindings{Note: fixFindingsNote, Reviewer: "the " + r.Kind + " reviewer", Body: cutRunes(r.Findings, reviewBodyMax)}
}
