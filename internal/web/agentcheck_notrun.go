package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/store"
)

// "Mark as not run here" (#6308): a person who may change the repository's
// setup turns a check an agent reported on a pull request's latest commit
// into "not run here" (skipped), from the Rules page's open pull request
// rows, with a one-line reason. An agent that couldn't run a check where
// it works (no Docker in its session, say) and reported it failed by
// mistake then no longer holds the pull request: the check counts as an
// agent's own skipped does, once trusted CI passes on the same commit. It
// is for that commit only (a new push makes it stale, as any report), it
// keeps who, when, why and what the agent reported, and it never makes a
// check passed, so a real test failure can't be waved through from here.

// agentCheckNotRunStore is what marking needs of the agent checks store
// (Server.AgentChecks): the database's store has it, so AgentCheckStore
// doesn't change.
type agentCheckNotRunStore interface {
	MarkAgentCheckNotRun(ctx context.Context, repo string, pr int, head, name, by, reason string, at time.Time) error
}

func (s *Server) agentCheckNotRunRoutes(mux *http.ServeMux) {
	mux.Handle("POST /r/{owner}/{name}/rules/agent-checks/not-run", s.settingsUI(s.markCheckNotRun))
}

// rulesCheck is one agent check on an open pull request's row on the Rules
// page: its name, result in words, the audit line when a person marked it
// (notRunNote), and whether it can still be marked (CanMark: it isn't
// "not run here" already).
type rulesCheck struct {
	Name, Result, Note string
	CanMark            bool
}

// rulesRowChecks are the checks agents reported on head, pull request pr's
// latest commit, for its row, read from the database (no git host read).
// None when they can't be read: the row's own words still say whether
// they hold it.
func (s *Server) rulesRowChecks(ctx context.Context, repo string, pr int, head string) []rulesCheck {
	list, unread := s.readAgentChecks(ctx, repo, pr, head)
	if unread {
		return nil
	}
	out := make([]rulesCheck, 0, len(list))
	for _, c := range list {
		res := checkResult(c)
		words := res
		if res == checkSkipped {
			words = "not run here"
		}
		out = append(out, rulesCheck{Name: c.Name, Result: words, Note: notRunNote(c), CanMark: res != checkSkipped})
	}
	return out
}

// agentChecksView are the checks an agent reported on Head, the version of a
// pull request Mergepace last decided on. MayMark: the person may mark one as
// not run here (asked again when they do).
type agentChecksView struct {
	Head    string
	List    []rulesCheck
	MayMark bool
}

// agentChecksOn are pull request pr's, for its page, from what is kept; nil
// when there are none, or nothing decided it yet.
func agentChecksOn(ctx context.Context, s *Server, r *http.Request, repo string, pr int) *agentChecksView {
	s.mu.Lock()
	m := s.merges[rulesFactsKey(repo, pr)]
	s.mu.Unlock()
	if m == nil {
		return nil
	}
	select {
	case <-m.done:
	default:
		return nil
	}
	if m.err != nil || m.ans.Head == "" {
		return nil
	}
	v := &agentChecksView{Head: m.ans.Head, List: s.rulesRowChecks(ctx, repo, pr, m.ans.Head), MayMark: s.keptCanEdit(r, repo)}
	if len(v.List) == 0 {
		return nil
	}
	return v
}

// notRunNote is the audit line of a check a person marked "not run here":
// "failed → not run here by octo: no Docker in the builder's session".
// "" for a check nobody marked.
func notRunNote(c store.AgentCheck) string {
	m := c.NotRun
	if m == nil {
		return ""
	}
	was := checkFailed
	if m.WasPassed {
		was = checkPassed
	}
	by := m.By
	if by == "" {
		by = "someone" // sign-in off: whoever got past the web password
	}
	return was + " → not run here by " + by + ": " + m.Reason
}

// markCheckNotRun is POST /r/{owner}/{name}/rules/agent-checks/not-run:
// fields pr, head (the commit the page showed), check (its name) and
// reason (one line). It refuses, and changes nothing, unless the person may
// change the repository's setup (asked fresh), head is the pull request's
// latest commit, the check was reported on it and isn't "not run here"
// already, and the reason is one short line. Then it marks the check and
// works the pull request's merge check out again.
func (s *Server) markCheckNotRun(w http.ResponseWriter, r *http.Request) {
	r = freshListAnswer(r)  // it changes the list of pull requests: read it again
	w = s.hxRulesBody(w, r) // from the page: the Rules body comes back, not a reload
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	if ok, problem := s.mayEdit(ctx, r, repo); !ok {
		if problem != "" {
			http.Error(w, problem, http.StatusServiceUnavailable)
			return
		}
		http.Error(w, "Only the repository's admins can mark a check as not run here.", http.StatusForbidden)
		return
	}
	pr, err := strconv.Atoi(r.PostFormValue("pr"))
	head := strings.TrimSpace(r.PostFormValue("head"))
	name := strings.TrimSpace(r.PostFormValue("check"))
	if err != nil || pr <= 0 || !validHead(head) || name == "" || len(name) > maxCheckName || !checkNameOK.MatchString(name) {
		http.Error(w, "Mark the check on its pull request's page: reload it and try again.", http.StatusUnprocessableEntity)
		return
	}
	reason := strings.TrimSpace(r.PostFormValue("reason"))
	if reason == "" || len(reason) > maxCheckSummary || notPlain(reason) {
		http.Error(w, fmt.Sprintf("Say in one line (up to %d characters) why the check wasn't run, for example \"no Docker in the agent's session\". Nothing was changed.", maxCheckSummary), http.StatusUnprocessableEntity)
		return
	}
	m, ok := s.AgentChecks.(agentCheckNotRunStore)
	if !ok {
		http.Error(w, "This Mergepace server has no database, so it keeps no agent checks to mark. Whoever runs the server can add one (DATABASE_URL).", http.StatusServiceUnavailable)
		return
	}
	// The latest commit, asked fresh: a mark is for the commit the
	// checks count on, never an older one.
	owner, rname, _ := strings.Cut(repo, "/")
	p, err := s.GitHub.GetPull(integration.WithCaller(ctx, "agent checks"), owner, rname, pr)
	if err != nil {
		var ge *github.Error
		code := http.StatusBadGateway
		if errors.As(err, &ge) && ge.Status == http.StatusNotFound {
			code = http.StatusNotFound
		}
		s.Log.Warn("agent checks: read pull request to mark", "repo", repo, "pr", pr, "err", err)
		http.Error(w, mergeFail(err)+" Nothing was changed.", code)
		return
	}
	switch {
	case p.State != "open" || p.Merged:
		http.Error(w, "That pull request is already merged or closed, so its checks aren't needed. Nothing was changed.", http.StatusConflict)
		return
	case !strings.EqualFold(head, p.Head.SHA):
		http.Error(w, fmt.Sprintf("Pull request #%d has a newer commit, so these checks no longer count. Nothing was changed. Reload its page to see its latest checks.", pr), http.StatusConflict)
		return
	}
	by := s.user(r)
	switch err := m.MarkAgentCheckNotRun(ctx, repo, pr, p.Head.SHA, name, by, reason, s.Now()); {
	case errors.Is(err, store.ErrNoAgentCheck):
		http.Error(w, fmt.Sprintf("No agent reported a check named %q on pull request #%d's latest commit. Nothing was changed. Reload its page.", name, pr), http.StatusConflict)
		return
	case errors.Is(err, store.ErrAgentCheckSkipped):
		http.Error(w, fmt.Sprintf("The check %q is already not run here. Nothing was changed.", name), http.StatusConflict)
		return
	case err != nil:
		s.Log.Warn("agent checks: mark not run here", "repo", repo, "pr", pr, "err", err)
		http.Error(w, "Couldn't save that just now. Nothing was changed. Try again in a minute.", http.StatusServiceUnavailable)
		return
	}
	s.Log.Info("agent check marked not run here", "repo", repo, "pr", pr, "head", p.Head.SHA, "check", name, "by", by)
	s.forgetPR(repo, pr)
	s.dropRulesFacts(repo, pr)
	rulesSnap.stale(s, repo)
	s.queueCheck(repo, pr)
	switch r.Header.Get("HX-Target") {
	case "agent-checks": // on its page or panel: the checks as saved now
		checks := &agentChecksView{Head: p.Head.SHA, List: s.rulesRowChecks(ctx, repo, pr, p.Head.SHA), MayMark: true}
		if s.renderHX(w, r, "task", "agent-checks", &whyView{Repo: repo, PR: pr, AgentChecks: checks}) {
			return
		}
	case rulesBodyID: // a page of the old Rules still open
		http.Redirect(w, r, repoPath(repo)+"/rules#open-prs", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("%s/pr/%d", repoPath(repo), pr), http.StatusSeeOther)
}
