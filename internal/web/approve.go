package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
)

// Reviewer approvals through Mergepace. When every agent runs under one
// GitHub account, only agent sessions (login/name) tell a builder from its
// reviewer. An approval counts when the approving session never took a claim
// on any task in the repository: reviewer sessions review, builders build.
// Agents choose their own session names, so names alone can't stop an agent
// that picks a new name on purpose. So an approval is also bound to who sent
// it: an access key (its nonce or setup group), the server-wide access key,
// or, through the connector, the signed-in GitHub account (#1633). One that
// ever claimed a task in the repository, under any name, can't approve
// there, and each of them counts as one reviewer.

// approveError is a refusal to tell the agent (not a server failure).
type approveError struct{ msg string }

func (e *approveError) Error() string { return e.msg }

// errNotRecorded: the approval couldn't be written to the database, so it
// isn't kept and the agent must try again.
var errNotRecorded = errors.New("Mergepace couldn't save this approval just now, so it doesn't count yet. Approve again in a minute.")

// errNoHistory: without the saved event log, Mergepace can't tell whether
// an agent ever claimed a task, so approvals through it don't count.
var errNoHistory = &approveError{"Approvals through Mergepace need the server's database (to know which agents built what), and it isn't available right now. Ask a trusted reviewer account or a person to approve on GitHub instead."}

// errNoDatabase: this server runs without a database, so it keeps no
// claims to read: approvals through Mergepace can't be told apart from a
// builder's (claimedIn, keyClaimedIn), and with review.other_person on, who
// built a pull request can't be read (#1991). Unlike errNoHistory, waiting
// can't help: it says what can, only what applies. With Only another
// person on (or rules that can't be read), nothing is decided, so only the
// database helps; with it off, an approval says errNoDatabaseOff instead
// (approveBound).
var errNoDatabase = &approveError{"This Mergepace server runs without a database, so it keeps no record of which agents claimed what: approvals through Mergepace don't count, and with Only another person on, nothing is decided. Ask whoever runs Mergepace to set up its database (DATABASE_URL)."}

// errNoDatabaseOff is errNoDatabase for an approval in a repository with
// Only another person off: a person's approval on GitHub counts then.
var errNoDatabaseOff = &approveError{"This Mergepace server runs without a database, so it keeps no record of which agents claimed what, and approvals through Mergepace don't count. Ask whoever runs Mergepace to set up its database (DATABASE_URL), or have a person approve on GitHub."}

// errTooManyClaims: with review.other_person on, there were too many
// claims while the pull request was open to read them all
// (events.ErrTooManyClaims), so who built it can't be told and nothing is
// decided (#1634). A newer pull request has a shorter history to read.
var errTooManyClaims = &approveError{"Mergepace can't tell who built this pull request: too many claims were taken in this repository while it was open to read them all, and Only another person needs that. Open a new pull request with this work, and ask for a review there."}

// errUnknownBuilders: with review.other_person on, who built the pull
// request can't be told (builders.unknown), so no approval through
// Mergepace counts (#1634).
var errUnknownBuilders = &approveError{"Mergepace can't tell who built this pull request, so with Only another person on, only a person's approval counts. Approve on GitHub from another person's account."}

// errNoAccount: a connector sign-in without an account ID can't approve,
// since its approval couldn't be tied to whoever made it (#1633).
var errNoAccount = &approveError{approveSignInAgain}

// approveSignInAgain is approve_pr's answer to a sign-in with no account ID.
const approveSignInAgain = "Sign in again: this connector sign-in has no GitHub account ID, so its approvals can't be tied to you and don't count. Remove the connector and add it again."

// approve records a connector session's approval (login/name) of pull
// request pr's head commit, which must still be head. It is bound to the
// signed-in account (connectorBinding). A refusal because the account
// claimed tasks in repo (errAccountClaimed) is recorded for a reviewer
// start's run (approveRefusedByRun), so ReviewersCantApprove stops starting
// reviewers through the run's launcher (#1901).
func (s *Server) approve(ctx context.Context, repo string, pr int, agent, head string) (approvals.Approval, error) {
	b := connectorBinding(ctx)
	if !b.connector {
		return approvals.Approval{}, errNoAccount
	}
	a, err := s.approveBound(ctx, repo, pr, agent, head, b)
	if err == errAccountClaimed {
		s.approveRefusedByRun(ctx, repo, pr, agent, b.maker)
	}
	return a, err
}

// approveWith is approveBoundRules with the reviewer's principle answers
// (#3723), already checked (approvals.CleanAnswers), stored with the
// approval. When the same approval of this commit is already recorded (the
// same name through the same binding), that first one is kept with its
// answers, and the approval returned carries them: the caller can tell the
// reviewer the answers it sent now weren't recorded.
func (s *Server) approveWith(ctx context.Context, repo string, pr int, agent, head string, b binding, answers []approvals.Answer) (_ approvals.Approval, rules rulesPart, err error) {
	// Without a database, say only what helps (errNoDatabase): read with
	// the caller's ctx, not the one below, which has ended by then.
	outer := ctx
	defer func() {
		if errors.Is(err, errNoDatabase) {
			if policy, perr := s.policyChecked(outer, repo); !settingsStop(perr) && !policy.Review.OtherPerson {
				err = errNoDatabaseOff
			}
		}
	}()
	agent = strings.TrimSpace(agent)
	head = strings.ToLower(strings.TrimSpace(head)) // GitHub writes SHAs in lower case
	if !validHead(head) {
		return approvals.Approval{}, rulesPart{}, &approveError{`Send "head", the full SHA of the commit you reviewed.`}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	owner, name, _ := strings.Cut(repo, "/")
	p, err := pullReads(s, repo).GetPull(ctx, owner, name, pr)
	if err != nil {
		return approvals.Approval{}, rulesPart{}, err
	}
	if p.State != "open" || p.Merged {
		return approvals.Approval{}, rulesPart{}, errClosed
	}
	if head != p.Head.SHA {
		if strings.HasPrefix(p.Head.SHA, head) {
			// A short SHA isn't enough: another commit could start the same
			// way, so only the full SHA says which commit was reviewed.
			return approvals.Approval{}, rulesPart{}, &approveError{fmt.Sprintf("Send the full SHA (%d characters) of the commit you reviewed, not a short one: %s is the start of the latest commit. If that's the one you reviewed, send it in full (git rev-parse HEAD).", len(p.Head.SHA), head)}
		}
		return approvals.Approval{}, rulesPart{}, &approveError{fmt.Sprintf("The pull request changed: its latest commit is %s, not %s. Review the new commit, then approve it.", p.Head.SHA, head)}
	}
	if err := s.approverRefusal(ctx, repo, agent, b); err != nil {
		return approvals.Approval{}, rulesPart{}, err
	}
	// The base it is approved on (#1631): the approval counts only while
	// the pull request still merges into that branch.
	if p.Base.Ref == "" {
		return approvals.Approval{}, rulesPart{}, &approveError{fmt.Sprintf("Mergepace can't tell which branch pull request #%d merges into just now, so it can't take the approval. Try again in a minute.", pr)}
	}
	// A name ending with another account's start ID is refused before the
	// base is checked (#2146): it costs no timeline read and records no
	// base-change refusal under the other run's name. The start is read
	// once for both (namedStart).
	ns := newNamedStart(agent)
	if err := s.startNameRefusal(ctx, repo, agent, b, ns); err != nil {
		return approvals.Approval{}, rulesPart{}, err
	}
	// The base must also be the one the reviewer read the diff against
	// (#1836): a retarget after it was handed the review, and before this
	// call, would otherwise record the new base for a diff it never read.
	if err := s.baseChangedRefusal(ctx, repo, p, agent, b, ns); err != nil {
		return approvals.Approval{}, rulesPart{}, err
	}
	// The kind of reviewer it is given as: its run's own start's, never
	// what the agent sent (#1234).
	kind, err := s.approvalKind(ctx, repo, b, ns)
	if err != nil {
		return approvals.Approval{}, rulesPart{}, err
	}
	a := approvals.Approval{Repo: repo, PR: pr, SHA: p.Head.SHA, Agent: agent, TokenNonce: b.nonce, MakerID: b.maker, Base: p.Base.Ref, Principles: answers, Kind: kind}
	if !b.connector && b.self() != b.nonce {
		a.Group = b.self()
	}
	// The rules of the repository with its current ID: while they can't be
	// read, no approval is taken (fail closed: review.other_person may be on).
	cfg, err := s.repoConfigChecked(ctx, repo)
	if settingsStop(err) {
		return approvals.Approval{}, rulesPart{}, &approveError{err.Error()}
	}
	if cfg.Merge.Review.OtherPerson {
		from, err := s.builtFromPull(ctx, repo, p, cfg)
		if err != nil {
			return approvals.Approval{}, rulesPart{}, err
		}
		built, err := s.prBuildersOf(ctx, repo, from)
		if err != nil {
			return approvals.Approval{}, rulesPart{}, err
		}
		if built.unknown {
			return approvals.Approval{}, rulesPart{}, errUnknownBuilders
		}
		if who, same := built.approval(a); same && a.Bound() && a.MakerID == 0 {
			return approvals.Approval{}, rulesPart{}, &approveError{fmt.Sprintf("This repository counts only another person's approval (review.other_person), and an approval through %s can't say whose it is. Approve through an access key made by a signed-in person, or through the connector.", who)}
		} else if same {
			return approvals.Approval{}, rulesPart{}, &approveError{fmt.Sprintf("This approval comes from %s, who built pull request #%d, and this repository counts only another person's approval (review.other_person). A reviewer of another person must approve it.", who, pr)}
		}
	}
	// Written to the database before answering, so every server copy
	// counts it at once (#919); if it can't be, the agent is told to try
	// again rather than answered "approved". Its time is taken now, after
	// the reads above, which can take seconds: a decision on another copy
	// that started before this write must find it newer (approvedSince).
	a.At = s.Now().UTC()
	rules = s.rulesFor(ctx, repo)
	a.RulesVersion = rules.RulesVersion
	earlier, clash, err := s.Approvals.Record(ctx, a)
	if err != nil {
		s.Log.Warn("couldn't record an approval", "repo", repo, "pr", pr, "err", err)
		return approvals.Approval{}, rulesPart{}, errNotRecorded
	}
	if clash {
		return approvals.Approval{}, rulesPart{}, sameNameError(earlier)
	}
	if earlier.Agent != "" {
		// Already approved: the first approval stays, with its answers.
		a.Principles = earlier.Principles
	}
	// Holder: the key or account it came through, so only the start's own
	// account clears a reviewer hold with it (ReviewersCantApprove, #2015).
	if a.Kind != "" {
		if earlier.Agent == "" {
			s.noteKindVersion(ctx, a)
		}
		// A kind's approval has its own event (#1234): nothing that reads
		// Approved takes it for the general reviewer's.
		s.Events.Add(events.Event{Repo: repo, Kind: events.KindApproved, PR: pr, Agent: agent, Detail: p.Head.SHA + " " + a.Kind, Holder: b.self()})
	} else {
		s.Events.Add(events.Event{Repo: repo, Kind: events.Approved, PR: pr, Agent: agent, Detail: p.Head.SHA, Holder: b.self()})
	}
	s.forgetPR(repo, pr)
	s.queueCheck(repo, pr)
	s.Log.Info("approved through Mergepace", "repo", repo, "pr", pr, "agent", agent, "bound", b.nonce != "", "kind", a.Kind)
	return a, rules, nil
}

// approveFail turns an error approving in repo into words for the agent, and the
// HTTP status for the API.
func approveFail(repo string, err error) (string, int) {
	var ae *approveError
	var ge *github.Error
	switch {
	case errors.As(err, &ae):
		return ae.msg, http.StatusConflict
	case errors.Is(err, errNotRecorded):
		return errNotRecorded.Error(), http.StatusServiceUnavailable
	case errors.Is(err, errClosed):
		return mergeFailIn(repo, err), http.StatusConflict
	case errors.As(err, &ge) && ge.Status == http.StatusNotFound:
		return mergeFailIn(repo, err), http.StatusNotFound
	}
	return hostWords(repo, "Couldn't read the pull request from GitHub just now. Try again in a minute."), http.StatusBadGateway
}

// apiApprove is POST /api/v1/approve {repo, pr, agent, head, principles}.
// The principle answers are checked and kept as approve_pr's (#4555). The
// approval is stored under the access key's maker (see keyOwner) and bound
// to the key (tokenBinding): all approvals through one key count as one
// reviewer.
func (s *Server) apiApprove(w http.ResponseWriter, r *http.Request) {
	if !roleAllows(w, r, agenttoken.RoleReviewer) {
		return
	}
	req, ok := readReq(w, r)
	if !ok || !validRepoAgent(w, req) {
		return
	}
	if req.PR <= 0 || !validHead(req.Head) {
		writeErr(w, http.StatusUnprocessableEntity, `Send "pr" (the pull request number) and "head" (the full SHA of the commit you reviewed, in hex).`)
		return
	}
	if !inScope(w, r, req.Repo) {
		return
	}
	// The merge check sweep's pace (#3628): a refused call counts too.
	s.noteRepoActive(req.Repo)
	// The principle answers (#3723) are checked before anything is
	// recorded, as approve_pr's: a list that can't be kept whole is refused.
	answers, err := approvals.CleanAnswers(req.Principles)
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if !apiAgentOwner(w, r, req.Agent) || !s.roleOK(w, r, req.Repo, req.Agent, useApprove) {
		return
	}
	b, ok := s.tokenBinding(w, r, req.Repo)
	if !ok {
		return
	}
	s.seen(r.Context(), req.Repo, req.Agent) // news, once the checks passed
	// Stored as <key owner>/<name> (approverName), so the name says whose
	// key it came through. It counts by its binding, never by the name: a
	// bare name never joins the GitHub account with that login. The
	// server-wide access key, and a key made without sign-in, have no
	// owner: the name stays as given.
	// A run past its most reviews per run (#315) is refused, nothing
	// recorded; one past its minutes or usage finishes this review.
	run, err := s.approveRunCheck(r.Context(), req.Repo, req.Agent, req.PR)
	var over *runLimitError
	if errors.As(err, &over) {
		writeJSON(w, http.StatusOK, notApproved(req.Repo, req.PR, approverName(r.Context(), req.Agent), req.Head, over))
		return
	}
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	a, rules, err := s.approveWith(r.Context(), req.Repo, req.PR, approverName(r.Context(), req.Agent), req.Head, b, answers)
	if err != nil {
		msg, code := approveFail(req.Repo, err)
		if code == http.StatusBadGateway {
			s.Log.Warn("approve", "repo", req.Repo, "pr", req.PR, "err", err)
		}
		writeErr(w, code, msg)
		return
	}
	writeJSON(w, http.StatusOK, withRunLimit(withPrinciplesNote(s.approveAnswerRules(r.Context(), a, rules, req.RulesVersion), a, answers), run))
}

// withPrinciplesNote adds principles_note to out, the answer for approval a
// sent with the principle answers sent, when this commit's approval was
// recorded before with other answers, which stay (#3723): approve_pr's and
// POST /api/v1/approve's answer alike.
func withPrinciplesNote(out map[string]any, a approvals.Approval, sent []approvals.Answer) map[string]any {
	if len(sent) > 0 && !reflect.DeepEqual(a.Principles, sent) {
		out["principles_note"] = principlesKeptNote
	}
	return out
}

// approverName is the name an approval through the API is stored under:
// <key owner>/agent when the request's access key has a maker (keyOwner)
// and agent has no owner, else agent as given. reviewerRun checks the same
// name, so a run is handed only a head it could approve.
func approverName(ctx context.Context, agent string) string {
	if by, _ := ctx.Value(ownerKey{}).(string); by != "" && !strings.Contains(agent, "/") {
		return by + "/" + agent
	}
	return agent
}

// Each start is held to its role (launch design, "Mergepace runs the
// team", part 1, #662). Every call whose agent name ends in a start ID is
// checked against that start's role: a builder start can't approve, and a
// reviewer start can't take tasks (next_task, claim_task, renew_claim). A
// launcher with several roles (launcher.Launcher.MultiRole) is stricter:
// a connector call from the login its runs use (RunsAs) without one of
// the repository's start IDs can't approve or take tasks either, so its
// approvals count only under the ID of a reviewer start of that launcher
// that is still open (launcher.Start.Open) and whose run never took a
// claim, under any name. On top, the self-review
// rules above (claimedUnder, keyClaimedIn, review.other_person) still
// apply.

// *Server → *roleMemo
