package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/store"
)

// ---- Agent checks (#154) ------------------------------------------------

// agentCheckOut is one check an agent reported, as can_merge shows it.
type agentCheckOut struct {
	Name    string  `json:"name"`
	Result  string  `json:"result"` // passed, failed or skipped (not run here)
	Seconds float64 `json:"seconds,omitempty"`
	Summary string  `json:"summary,omitempty"`
	Agent   string  `json:"reported_by,omitempty"`
	// Note is the audit line of a check a person marked "not run here"
	// (#6308): "failed → not run here by octo: no Docker in the builder's
	// session".
	Note string `json:"note,omitempty"`
}

func agentChecksOut(list []store.AgentCheck) []agentCheckOut {
	out := make([]agentCheckOut, 0, len(list))
	for _, c := range list {
		res := checkResult(c)
		out = append(out, agentCheckOut{Name: c.Name, Result: res, Seconds: c.Duration.Seconds(), Summary: c.Summary, Agent: c.Agent, Note: notRunNote(c)})
	}
	return out
}

// The results a check can be reported with. skipped is a check the agent
// couldn't run where it works, "not run here" (#6096): no Docker or
// database in its container, say. It isn't failed: with merge.agent_checks
// it counts once CI passes on the same commit.
const (
	checkPassed  = "passed"
	checkFailed  = "failed"
	checkSkipped = "skipped"
)

// checkResult is c's result as reported: passed, failed or skipped.
func checkResult(c store.AgentCheck) string {
	switch {
	case c.Skipped:
		return checkSkipped
	case c.Passed:
		return checkPassed
	}
	return checkFailed
}

// ruleAgentChecks are the saved checks as the merge rules read them.
func ruleAgentChecks(list []store.AgentCheck) []mergerule.AgentCheck {
	out := make([]mergerule.AgentCheck, 0, len(list))
	for _, c := range list {
		out = append(out, mergerule.AgentCheck{Name: c.Name, Passed: c.Passed && !c.Skipped, Skipped: c.Skipped, Agent: c.Agent})
	}
	return out
}

// agentChecksText is the line can_merge and the merge check add about the
// checks agents reported on head: "Agent checks on 0123456789ab: `gofmt`,
// `vet` passed; `tests` not run here, reported by `octo/builder-a`." A
// check reported as skipped reads "not run here", never failed. Names only:
// summaries are agents' own text, kept out of the check's words. Check
// and agent names are code spans, so the code host, which renders the
// merge check's summary as markdown, never makes one a link (a name like
// www.example.com or https://…) or other markup.
func agentChecksText(head string, list []store.AgentCheck) string {
	var passed, failed, skipped, by []string
	for _, c := range list {
		switch checkResult(c) {
		case checkPassed:
			passed = append(passed, mergerule.CodeSpan(c.Name))
		case checkSkipped:
			name := mergerule.CodeSpan(c.Name)
			if c.NotRun != nil {
				// A person marked it (#6308): who, never their reason.
				name += " (marked by " + cmp.Or(shownAgent(c.NotRun.By), "someone") + ")"
			}
			skipped = append(skipped, name)
		default:
			failed = append(failed, mergerule.CodeSpan(c.Name))
		}
		if a := shownAgent(c.Agent); a != "" && !slices.Contains(by, a) {
			by = append(by, a)
		}
	}
	var parts []string
	if len(passed) > 0 {
		parts = append(parts, strings.Join(passed, ", ")+" passed")
	}
	if len(failed) > 0 {
		parts = append(parts, strings.Join(failed, ", ")+" failed")
	}
	if len(skipped) > 0 {
		parts = append(parts, strings.Join(skipped, ", ")+" not run here")
	}
	s := "Agent checks on " + head12(head) + ": " + strings.Join(parts, "; ")
	if len(by) > 0 {
		s += ", reported by " + strings.Join(by, ", ")
	}
	return s + "."
}

// shownAgent is agent as the merge check's words may show it: the name as
// a code span when it is plain (a login, a slash and an agent name:
// letters, digits, spaces and . _ : / + @ -), else "an agent", so a name
// sent through the API never becomes a link or other markup in the
// check's summary, which the code host renders as markdown.
func shownAgent(agent string) string {
	switch {
	case agent == "":
		return ""
	case len(agent) <= maxAgentName+40 && agentShownOK.MatchString(agent):
		return mergerule.CodeSpan(agent)
	}
	return "an agent"
}

// agentShownOK: the characters of an agent name shown as it is.
var agentShownOK = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._:/+@-]*$`)

// readAgentChecks reads the checks agents reported on head, pull request
// pr's head in repo. unread is true when they can't be read (no database,
// or the read failed): merge.agent_checks then lets nothing merge.
func (s *Server) readAgentChecks(ctx context.Context, repo string, pr int, head string) (list []store.AgentCheck, unread bool) {
	if s.AgentChecks == nil {
		return nil, true
	}
	list, err := s.AgentChecks.AgentChecks(ctx, repo, pr, head)
	if err != nil {
		s.Log.Warn("agent checks: read", "repo", repo, "pr", pr, "err", err)
		return nil, true
	}
	return list, false
}

// reportRoleRefusal says why agent may not report checks in repo, or ""
// when it may: only builder and reviewer runs report them, so a planner
// or improver run (or a start whose role isn't known) can't meet
// merge.agent_checks (#154). startID is the start the request's key was
// made for ("" for other keys and the connector); otherwise the start ID
// at the end of agent counts. login is the connector session's login (""
// through the API). As for taking tasks (roleRefusal), a connector that
// runs a launcher with several roles must send its start's ID, and the
// start must be that launcher's and still open. A start or launchers
// that can't be read refuse (errStartUnread: fail closed).
func (s *Server) reportRoleRefusal(ctx context.Context, repo, agent, startID, login string) (string, error) {
	if s.Launch.Store == nil {
		return "", nil
	}
	var accountID int64
	if u := mcpUser(ctx); u != nil && login != "" && strings.EqualFold(u.Login, login) {
		accountID = u.ID
	}
	id := startID
	if id == "" {
		_, id, _ = launcher.StartIDFromAgent(strings.TrimSpace(agent))
	}
	if id != "" {
		st, err := s.startOf(ctx, repo, id)
		if err != nil {
			s.Log.Warn("reading a start's role", "repo", repo, "start", id, "err", err)
			return "", errStartUnread
		}
		if st.found {
			switch st.role {
			case launcher.RoleBuilder, launcher.RoleReviewer:
				return s.multiRoleStartRefusal(ctx, repo, id, login, accountID, st, useTake)
			case "":
				return fmt.Sprintf("Mergepace doesn't know which role start %s was made for, so this run can't report checks: only builder and reviewer runs do. Stop.", id), nil
			}
			return fmt.Sprintf("This run was started as %s (start %s), so it can't report checks: only builder and reviewer runs do. Stop.", aRole(st.role), id), nil
		}
	}
	lids, err := s.multiRoleLaunchers(ctx, repo, login, accountID)
	if err != nil {
		s.Log.Warn("reading launchers for a role check", "repo", repo, "err", err)
		return "", errStartUnread
	}
	if len(lids) == 0 {
		return "", nil
	}
	which := "which starts"
	if len(lids) > 1 {
		which = "which start"
	}
	msg := fmt.Sprintf("%s's connector runs %s, %s several roles, so a call from it can report checks only with its start's ID at the end of the agent name (e.g. builder-1-s-7f3c01a9b2). Use the start ID from the message that started the run; with none, stop.", login, multiRoleNames(lids), which)
	return s.handGuidedRefusal(ctx, repo, agent, login, accountID, msg), nil
}

// checkReport is one check in a report (report_checks, POST
// /api/v1/checks): its name, result (passed, failed or skipped), how long it took
// in seconds, and an optional short summary (no logs). result skipped is
// a check the agent couldn't run in its environment ("not run here").
type checkReport struct {
	Name    string  `json:"name"`
	Result  string  `json:"result"`
	Seconds float64 `json:"seconds"`
	Summary string  `json:"summary"`
}

// Limits on a report of agent checks.
const (
	maxCheckName    = 60
	maxCheckSummary = 200
	maxCheckSeconds = 24 * 60 * 60
)

// checkNameOK: a check's name is shown in the merge check's words, so it
// is a short plain name (letters, digits, spaces and . _ : / + ( ) -), with
// no backtick, and is shown as a code span (mergerule.CodeSpan), never as
// markup or a link.
var checkNameOK = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._:/+()-]*$`)

// reportError refuses a report of agent checks: msg says what to do, code
// is the API's status.
type reportError struct {
	msg  string
	code int
}

func (e *reportError) Error() string { return e.msg }

// checksReported is the answer to a report of agent checks.
type checksReported struct {
	Status  string `json:"status"` // reported
	Repo    string `json:"repo"`
	PR      int    `json:"pr"`
	Head    string `json:"head"`
	Checks  int    `json:"checks"`
	Message string `json:"message"`
}

// parseChecks checks a report's checks and turns them into what is saved.
func parseChecks(list []checkReport, agent string, at time.Time) ([]store.AgentCheck, error) {
	if len(list) == 0 || len(list) > store.MaxAgentChecks {
		return nil, &reportError{fmt.Sprintf(`Send "checks": 1 to %d checks you ran, each with "name" and "result" (passed, failed, or skipped for a check you couldn't run here).`, store.MaxAgentChecks), http.StatusUnprocessableEntity}
	}
	seen := map[string]bool{}
	out := make([]store.AgentCheck, 0, len(list))
	for _, c := range list {
		name := strings.TrimSpace(c.Name)
		if name == "" || len(name) > maxCheckName || !checkNameOK.MatchString(name) {
			return nil, &reportError{fmt.Sprintf(`Each check needs a "name" of 1 to %d characters: letters, digits, spaces and . _ : / + ( ) -, for example "go vet".`, maxCheckName), http.StatusUnprocessableEntity}
		}
		if seen[strings.ToLower(name)] {
			return nil, &reportError{fmt.Sprintf("The check %q is in the report twice: send each check once.", name), http.StatusUnprocessableEntity}
		}
		seen[strings.ToLower(name)] = true
		if c.Result != checkPassed && c.Result != checkFailed && c.Result != checkSkipped {
			return nil, &reportError{fmt.Sprintf(`The check %q needs "result": passed, failed (it ran and failed) or skipped (you couldn't run it here).`, name), http.StatusUnprocessableEntity}
		}
		if c.Seconds < 0 || c.Seconds > maxCheckSeconds {
			return nil, &reportError{fmt.Sprintf(`The check %q has "seconds" out of range: send how long it took, 0 to %d, or leave it out.`, name, maxCheckSeconds), http.StatusUnprocessableEntity}
		}
		sum := strings.TrimSpace(c.Summary)
		if len(sum) > maxCheckSummary || notPlain(sum) {
			return nil, &reportError{fmt.Sprintf(`The check %q has a "summary" that is too long or has line breaks: send one short line (up to %d characters), not a log, or leave it out.`, name, maxCheckSummary), http.StatusUnprocessableEntity}
		}
		out = append(out, store.AgentCheck{Name: name, Passed: c.Result == checkPassed, Skipped: c.Result == checkSkipped, Duration: time.Duration(c.Seconds * float64(time.Second)),
			Summary: sum, Agent: agent, At: at})
	}
	return out, nil
}

// reportChecks saves the checks agent ran on head, the head commit of
// open pull request pr in repo (#154). A report on any other commit, or on
// a pull request that is closed or missing, is refused. The caller has
// checked who may report in repo and named the agent. Reporting again on
// the same commit replaces each check sent; reports on the pull request's
// other commits are kept but never read for its head, until the
// per-repository cap clears them. The pull request's merge check is worked
// out again.
func (s *Server) reportChecks(ctx context.Context, repo string, pr int, head, agent string, list []checkReport) (checksReported, error) {
	if pr <= 0 || !validHead(head) {
		return checksReported{}, &reportError{`Send "pr" (the pull request number) and "head" (the full SHA of the commit you ran the checks on).`, http.StatusUnprocessableEntity}
	}
	checks, err := parseChecks(list, agent, s.Now())
	if err != nil {
		return checksReported{}, err
	}
	if s.AgentChecks == nil {
		return checksReported{}, &reportError{"This Mergepace server has no database, so it can't keep agent checks. Nothing was saved. Whoever runs the server can add one (DATABASE_URL).", http.StatusServiceUnavailable}
	}
	owner, name, _ := strings.Cut(repo, "/")
	p, err := s.GitHub.GetPull(integration.WithCaller(ctx, "agent checks"), owner, name, pr)
	if err != nil {
		var ge *github.Error
		switch {
		case errors.As(err, &ge) && ge.Status == http.StatusNotFound:
			return checksReported{}, &reportError{mergeFail(err), http.StatusNotFound}
		case errors.Is(err, context.Canceled):
			return checksReported{}, err
		}
		if _, _, ok := limitText(err, time.Now()); ok {
			return checksReported{}, err // the API limit: answered with its reset time
		}
		s.Log.Warn("agent checks: read pull request", "repo", repo, "pr", pr, "err", err)
		return checksReported{}, &reportError{mergeFail(err), http.StatusBadGateway}
	}
	if p.State != "open" || p.Merged {
		return checksReported{}, &reportError{"That pull request is already merged or closed, so its checks aren't needed.", http.StatusConflict}
	}
	if !strings.EqualFold(strings.TrimSpace(head), p.Head.SHA) {
		return checksReported{}, &reportError{fmt.Sprintf("That isn't pull request #%d's latest commit: its latest is %s. Nothing was saved. Run the checks on that commit and report them with its full SHA.", pr, p.Head.SHA), http.StatusConflict}
	}
	if err := s.AgentChecks.ReportAgentChecks(ctx, repo, pr, p.Head.SHA, agent, checks, s.Now()); err != nil {
		s.Log.Warn("agent checks: save", "repo", repo, "pr", pr, "err", err)
		return checksReported{}, &reportError{"Couldn't save the checks just now. Nothing was saved. Try again in a minute.", http.StatusServiceUnavailable}
	}
	s.forgetPR(repo, pr)
	s.queueCheck(repo, pr)
	return checksReported{Status: "reported", Repo: repo, PR: pr, Head: p.Head.SHA, Checks: len(checks),
		Message: agentChecksText(p.Head.SHA, checks) + " They count until a new commit is pushed; can_merge shows them."}, nil
}
