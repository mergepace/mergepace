package web

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/match"
	"github.com/mergepace/mergepace/internal/route"
)

// Closing flaky test issues (#331). Mergepace closes the "Flaky test:"
// issue it opened for a quarantined test when saved facts say the test is
// fixed (route.FlakyFixed): a pull request merged into the default branch,
// or an issue closed as done by someone with write access, that names the
// test or the issue; or the test's job passing on main for
// route.FlakyQuietRuns runs and route.FlakyQuietDays days with no failure.
// It acts on webhook deliveries only, never on a timer, and writes only
// where the repository's own .mergepace.yml turns flaky.issues on (a file
// it can't read counts as off), as the other flaky issue writes. The next
// flake of the test opens the same issue again (writeFlakyIssue).

// flakyFixTextMax bounds the outside text one pull request or issue gives
// to the search for a test's name.
const flakyFixTextMax = 64 << 10

// flakyFixDelivery is the part of a delivery noteFlakyFixed reads. Titles
// and bodies are outside text: only searched for a name or a number.
type flakyFixDelivery struct {
	CheckRun *struct {
		ID         int64  `json:"id"`
		Name       string `json:"name"`
		Conclusion string `json:"conclusion"`
		HeadSHA    string `json:"head_sha"`
		App        *struct {
			ID int64 `json:"id"`
		} `json:"app"`
		CheckSuite *struct {
			HeadBranch     string `json:"head_branch"`
			HeadRepository *struct {
				FullName string `json:"full_name"`
			} `json:"head_repository"`
		} `json:"check_suite"`
		PullRequests []struct{} `json:"pull_requests"`
	} `json:"check_run"`
	PullRequest *struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
		Body   string `json:"body"`
		Merged bool   `json:"merged"`
		Base   struct {
			Ref string `json:"ref"`
		} `json:"base"`
	} `json:"pull_request"`
	Issue *struct {
		Number            int       `json:"number"`
		Title             string    `json:"title"`
		Body              string    `json:"body"`
		StateReason       string    `json:"state_reason"`
		AuthorAssociation string    `json:"author_association"`
		PullRequest       *struct{} `json:"pull_request"`
	} `json:"issue"`
}

// flakyQuietStore is the router's quarantine store as a
// route.FlakyQuietStore; ok is false when there is none.
func (s *Server) flakyQuietStore() (route.FlakyQuietStore, bool) {
	if s.Router == nil || s.Router.Quarantine == nil {
		return nil, false
	}
	q, ok := s.Router.Quarantine.(route.FlakyQuietStore)
	return q, ok
}

// noteFlakyFixed reads a delivery for the facts that may close a flaky
// test issue, and hands them to a worker, never doing the work on the
// delivery's path:
//   - a check run that finished on the default branch (not on a pull
//     request): its job's quarantined tests count it (a pass only on a
//     commit known to be on main; any failure starts their count again);
//   - a pull request merged into the default branch;
//   - an issue (not a pull request) closed as done whose author has write
//     access.
func (s *Server) noteFlakyFixed(event, action, repo, defaultBranch string, body []byte) {
	if repo == "" || defaultBranch == "" || action != "closed" && action != "completed" || !s.flakyIssuesOn() {
		return
	}
	if event != "check_run" && event != "pull_request" && event != "issues" {
		return
	}
	if s.Router == nil || s.Router.Quarantine == nil {
		return
	}
	var p flakyFixDelivery
	if json.Unmarshal(body, &p) != nil {
		return
	}
	switch {
	case event == "check_run" && action == "completed" && p.CheckRun != nil:
		cr := p.CheckRun
		cs := cr.CheckSuite
		if cs == nil || cs.HeadBranch != defaultBranch || cr.ID <= 0 || cr.Name == "" || cr.Name == CheckName || len(cr.PullRequests) > 0 ||
			(cs.HeadRepository != nil && !strings.EqualFold(cs.HeadRepository.FullName, repo)) ||
			(s.App != nil && cr.App != nil && cr.App.ID == s.App.ID) {
			return
		}
		var passed bool
		switch cr.Conclusion {
		case "success":
			// Only a commit known to be on main counts as a pass.
			if !s.mainHeads().has(repo, cr.HeadSHA) {
				return
			}
			passed = true
		case "failure", "timed_out":
		default:
			return // cancelled, skipped, neutral: says nothing
		}
		job, id, at := route.SafeFlakyName(cr.Name), cr.ID, s.Now()
		s.webhookWork().add(fmt.Sprintf("flakyquiet|%s|%d|%t", strings.ToLower(repo), id, passed), false, func() {
			ctx, cancel := hookCtx(context.Background())
			defer cancel()
			s.flakyJobRun(ctx, repo, job, id, passed, at)
		})
	case event == "pull_request" && p.PullRequest != nil && p.PullRequest.Merged && p.PullRequest.Base.Ref == defaultBranch:
		pr := p.PullRequest
		s.queueFlakyFix(repo, route.FlakyFixFact{Kind: "pull request", Number: pr.Number, Text: flakyFixText(pr.Title, pr.Body)})
	case event == "issues" && p.Issue != nil && p.Issue.PullRequest == nil && p.Issue.StateReason == "completed" &&
		match.StandingOf(p.Issue.AuthorAssociation) == match.Listed:
		is := p.Issue
		s.queueFlakyFix(repo, route.FlakyFixFact{Kind: "issue", Number: is.Number, Text: flakyFixText(is.Title, is.Body)})
	}
}

// flakyFixText is a title and body as one bounded text.
func flakyFixText(title, body string) string {
	t := title + "\n" + body
	if len(t) > flakyFixTextMax {
		t = t[:flakyFixTextMax]
	}
	return t
}

// queueFlakyFix hands fix to a worker (flakyFixedBy), once per fact.
func (s *Server) queueFlakyFix(repo string, fix route.FlakyFixFact) {
	if fix.Number <= 0 {
		return
	}
	s.webhookWork().add(fmt.Sprintf("flakyfix|%s|%s|%d", strings.ToLower(repo), fix.Kind, fix.Number), false, func() {
		ctx, cancel := hookCtx(context.Background())
		defer cancel()
		s.flakyFixedBy(ctx, repo, fix)
	})
}

// flakyJobRun saves one finished run of job on repo's default branch for
// its quarantined tests and, after a pass, closes the issue of each test
// that is now quiet long enough.
func (s *Server) flakyJobRun(ctx context.Context, repo, job string, run int64, passed bool, at time.Time) {
	st, ok := s.flakyQuietStore()
	if !ok {
		return
	}
	c, cancel := context.WithTimeout(ctx, eventOnceWait)
	list, err := st.NoteJobRun(c, repo, job, run, passed, at)
	cancel()
	if err != nil {
		s.Log.Warn("flaky tests: couldn't save a run on main; its tests' issues stay open", "repo", repo, "err", err)
		return
	}
	if !passed || len(list) == 0 {
		return
	}
	s.closeFlakyIfFixed(ctx, repo, list, nil)
}

// flakyFixedBy closes the issue of each of repo's quarantined tests that
// fix names.
func (s *Server) flakyFixedBy(ctx context.Context, repo string, fix route.FlakyFixFact) {
	c, cancel := context.WithTimeout(ctx, eventOnceWait)
	list, err := s.Router.Quarantine.Quarantined(c, repo, route.QuarantineMax)
	cancel()
	if err != nil {
		s.Log.Warn("flaky tests: couldn't read the quarantine list; its tests' issues stay open", "repo", repo, "err", err)
		return
	}
	quiet := make([]route.FlakyQuiet, 0, len(list))
	for _, q := range list {
		quiet = append(quiet, route.FlakyQuiet{Test: q.Test, Job: q.Job, Issue: q.Issue, Since: q.Added})
	}
	s.closeFlakyIfFixed(ctx, repo, quiet, &fix)
}

// closeFlakyIfFixed closes the issue of each test in list that
// route.FlakyFixed says is fixed, with its comment first, and takes the
// test off the quarantine list. It writes only where flaky.issues is on
// and GitHub issues are a task source (as writeFlakyIssues), and the code
// host can close issues. A refusal stops it for flakyRefusedWait.
func (s *Server) closeFlakyIfFixed(ctx context.Context, repo string, list []route.FlakyQuiet, fix *route.FlakyFixFact) {
	now := s.Now()
	type fixed struct {
		q   route.FlakyQuiet
		why string
	}
	var todo []fixed
	for _, q := range list {
		if ok, why := route.FlakyFixed(q, fix, now); ok {
			todo = append(todo, fixed{q, why})
		}
	}
	if len(todo) == 0 || !s.flakyIssuesOn() {
		return
	}
	w, ok := s.StatusIssues.(route.FlakyIssues)
	closer, canClose := s.StatusIssues.(route.FlakyCloser)
	if !ok || !canClose || !s.repoAlertsFor(ctx, repo, statusIssueFresh).FlakyIssues {
		return
	}
	if cfg, err := s.repoConfigSaved(ctx, repo); err != nil || !cfg.SourceOn(config.SourceGitHub) {
		return
	}
	defer s.statusIssue.lock(repo)()
	for _, f := range todo {
		if !s.statusIssue.flakyAllow(repo, s.Now(), false) {
			return
		}
		if err := s.closeFlakyIssue(ctx, repo, w, closer, f.q, f.why); err != nil {
			if r := route.WriteRefusal(err); r != nil {
				s.statusIssue.flakyRefused(repo, s.Now())
				s.Log.Info("flaky tests: the code host refused to close the issue (Mergepace needs Issues: write)", "repo", repo, "issue", f.q.Issue, "why", r)
			} else {
				s.Log.Warn("flaky tests: couldn't close the issue; the next fact tries again", "repo", repo, "issue", f.q.Issue, "err", err)
			}
			return
		}
	}
}

// closeFlakyIssue writes why on q's issue, closes it, and takes the test
// off the quarantine list: the one step both Mergepace's own close and the
// "Looks fixed: close?" button take (#332). The caller has checked that
// writing is allowed; a failure is returned as it came.
func (s *Server) closeFlakyIssue(ctx context.Context, repo string, w route.FlakyIssues, closer route.FlakyCloser, q route.FlakyQuiet, why string) error {
	owner, name, _ := strings.Cut(repo, "/")
	err := w.AddComment(ctx, owner, name, q.Issue, why)
	if err == nil {
		err = closer.CloseIssue(ctx, owner, name, q.Issue)
	}
	if err != nil {
		return err
	}
	s.Log.Info("flaky tests: closed the issue, the test is fixed", "repo", repo, "issue", q.Issue)
	// Closed: the test leaves the list (it counts only while its issue
	// is open); the next flake lists it again and opens the issue again.
	c, cancel := context.WithTimeout(ctx, eventOnceWait)
	defer cancel()
	if err := s.Router.Quarantine.Unquarantine(c, repo, q.Test); err != nil {
		s.Log.Warn("flaky tests: couldn't take the test off the quarantine list; it leaves once its closed issue is read", "repo", repo, "err", err)
	}
	return nil
}
