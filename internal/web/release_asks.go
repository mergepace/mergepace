package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
)

// What a builder run with push-only access hands to Mergepace when it gives
// its claim back (#6510, owner 2026-12-13: "Mergepace does them"). Its
// GitHub access from Mergepace can push but not comment, label, edit an
// issue or open a pull request, so release_claim carries what it would
// have done and Mergepace does it, as its App, before the claim ends:
//
//   - question: comments "Question: …" on the task's issue and adds the
//     repository's question label, so the task isn't handed out again
//     until someone answers;
//   - after (#N): adds an "After: #N" line to the task's issue, so the task
//     waits for #N (route.ParseAfter);
//   - pushed_branch on the fix-main claim: opens the fix's pull request
//     from the branch Mergepace named for that claim (route.FixBranch),
//     the only one that may merge while main is red.
//
// Each writes to the repository, so each needs handoff.open_pull_request
// on, as the hand-off's pull request does. A write that fails keeps the
// claim (fail closed) and says so. The run's text is one line of plain
// text and goes into the comment only after Mergepace's own words.

// runAskHost is what releaseAsks writes with (*github.Client is one).
type runAskHost interface {
	CommentIssue(ctx context.Context, owner, name string, number int, body string) error
	AddIssueLabel(ctx context.Context, owner, name string, number int, label string) error
	IssueText(ctx context.Context, owner, name string, number int) (string, time.Time, error)
	SetIssueBody(ctx context.Context, owner, name string, number int, body string) error
}

// afterRef is a release's after: one issue number.
var afterRef = regexp.MustCompile(`^#[1-9][0-9]{0,9}$`)

// releaseAskProblem is what is wrong with a release's question and after
// beside its reason and pushed_branch, in words that say what to send, or "".
func releaseAskProblem(reason, branch, question, after string) string {
	question, after = strings.TrimSpace(question), strings.TrimSpace(after)
	switch {
	case question == "" && after == "":
		return ""
	case question != "" && after != "":
		return "Send question or after, not both."
	case reason != "" || branch != "":
		return "Send question or after alone, without a reason or pushed_branch."
	case question != "" && (len(question) > route.MaxCloseWhy || !route.PlainText(question) || strings.ContainsAny(question, "\r\n")):
		return fmt.Sprintf("Send question as one line of plain text, at most %d characters.", route.MaxCloseWhy)
	case after != "" && !afterRef.MatchString(after):
		return `Send after as the one task this one waits for, as "#N".`
	}
	return ""
}

// runAskHostOf is the host releaseAsks writes with; nil without one.
func (s *Server) runAskHostOf() runAskHost {
	if s.RunAskHost != nil {
		return s.RunAskHost
	}
	if s.GitHub == nil {
		return nil
	}
	return s.GitHub
}

// releaseAsks does, before l is given back, what its run asked Mergepace
// to write for it: the question or the After: line (see above). code and
// msg say why not; msg "" when done or nothing was asked.
func (s *Server) releaseAsks(ctx context.Context, l lease.Lease, question, after string) (code int, msg string) {
	question, after = strings.TrimSpace(question), strings.TrimSpace(after)
	if question == "" && after == "" {
		return http.StatusOK, ""
	}
	if !handoffIssue.MatchString(l.Task) {
		return http.StatusUnprocessableEntity, "question and after are for a task that is an issue (#N). Your claim is kept: give it back without them, and say it in your last message for a person."
	}
	if !s.handoffOpenOn(l.Repo) {
		return http.StatusUnprocessableEntity, "Mergepace writes for a run only with handoff.open_pull_request on, and it's off here. Your claim is kept: give it back without question or after, and say it in your last message for a person."
	}
	host := s.runAskHostOf()
	owner, name, ok := strings.Cut(l.Repo, "/")
	n, _ := strconv.Atoi(strings.TrimPrefix(l.Task, "#"))
	if host == nil || !ok {
		return http.StatusServiceUnavailable, "Mergepace can't write to the repository just now. Your claim is kept: try again in a minute."
	}
	ctx, cancel := context.WithTimeout(ctx, changeTimeout)
	defer cancel()
	var err error
	if question != "" {
		label := ""
		if cfg, cerr := s.Router.ConfigOf(l.Repo); cerr == nil {
			label = strings.TrimSpace(cfg.Tasks.QuestionLabel)
		}
		if label == "" {
			return http.StatusServiceUnavailable, "Mergepace can't read this repository's question label just now. Your claim is kept: try again in a minute."
		}
		// The label first: a retry after a failed comment adds it again
		// harmlessly, never a second comment after a failed label.
		err = host.AddIssueLabel(ctx, owner, name, n, label)
		if err == nil {
			err = host.CommentIssue(ctx, owner, name, n, runQuestion(question, label))
		}
	} else {
		if after == l.Task {
			return http.StatusUnprocessableEntity, "A task can't wait for itself. Your claim is kept."
		}
		err = s.addAfterLine(ctx, host, l.Repo, owner, name, n, after)
	}
	if err != nil {
		s.Log.Warn("release: couldn't write for the run", "repo", l.Repo, "task", l.Task, "err", err)
		var ge *github.Error
		if errors.As(err, &ge) && (ge.Status == http.StatusForbidden || ge.Status == http.StatusNotFound) {
			return http.StatusUnprocessableEntity, "The GitHub App may not write to " + l.Task + " (Issues: read and write). Your claim is kept: give it back without question or after, and say it in your last message for a person."
		}
		return http.StatusServiceUnavailable, "Couldn't write to " + l.Task + " just now. Your claim is kept: try again in a minute."
	}
	return http.StatusOK, ""
}

// runQuestion is the comment Mergepace posts for a run's question (design,
// "Question asked for an agent"): "Question: " first, which Mergepace reads,
// then why and who answers. The run's text is a code span, so no mention,
// link, image or reference in it renders or notifies anyone under the
// App's name. label is the question label an answer removes.
func runQuestion(question, label string) string {
	return "Question: " + mergerule.CodeSpan(question) + "\n\nAn agent working on this task needs the answer to go on.\n\n**Next:** answer here, then remove the " + mergerule.CodeSpan(label) + " label."
}

// addAfterLine adds "After: <after>" to issue n's description, unless a
// line says so already. When the text before it was the approved one
// (editedafterlabel.go), the new text is approved too: Mergepace's own
// edit adds only that line, so the task isn't held as edited after its
// label (noteTaskText skips the App's edit of an approved text). An edit
// someone makes between the read and the write is lost: the write
// replaces the whole description.
func (s *Server) addAfterLine(ctx context.Context, host runAskHost, repo, owner, name string, n int, after string) error {
	body, _, err := host.IssueText(ctx, owner, name, n)
	if err != nil {
		return err
	}
	line := "After: " + after
	for _, l := range strings.Split(body, "\n") {
		if strings.EqualFold(strings.TrimSpace(l), line) {
			return nil
		}
	}
	task := "#" + strconv.Itoa(n)
	var was route.TaskText
	approved := false
	if texts := s.taskTexts(); texts != nil {
		saved, err := texts.TaskTexts(ctx, repo, []string{task})
		if err != nil {
			return err
		}
		was = saved[task]
		approved = was.Approved == route.TextKey(body) && !was.Held
	}
	next := strings.TrimRight(body, "\n") + "\n\n" + line + "\n"
	if err := host.SetIssueBody(ctx, owner, name, n, next); err != nil {
		return err
	}
	// The git host's time of the new text, read back: only when the issue
	// holds exactly what Mergepace wrote (zero otherwise).
	var hostAt time.Time
	if text, at, err := host.IssueText(ctx, owner, name, n); err == nil && text == next {
		hostAt = at
	}
	if approved {
		// Approved by whoever approved the text before (a person, or ""
		// for a text Mergepace saved as first read), so the approval stays
		// one a person with write access stands behind; at the git host's
		// time of the new text, so the App's edit webhook, whenever it
		// comes, compares with that time and not the server's clock.
		return s.taskTexts().ApproveTaskText(ctx, repo, task, route.TextKey(next), was.ApprovedBy, s.Now(), hostAt)
	}
	return nil
}

// taskTexts is the store of tasks' approved texts, nil without one.
func (s *Server) taskTexts() route.TaskTextStore {
	if s.Router == nil {
		return nil
	}
	return s.Router.TaskTexts
}

// fixMainPullTitle is the title of the fix-main pull request Mergepace
// opens for a push-only run.
const fixMainPullTitle = "Fix the failing tests on main"

// saveFixMainHandoff opens the fix-main pull request for claim l from
// branch, which must be the branch Mergepace named for l (route.FixBranch),
// before l is given back. msg says why not; "" when it is open.
func (s *Server) saveFixMainHandoff(ctx context.Context, l lease.Lease, branch string) (code int, msg string) {
	want := s.Router.FixBranch(l.Repo, l.ID)
	if want == "" || branch != want {
		return http.StatusUnprocessableEntity, "pushed_branch must be the branch Mergepace named for this fix-main claim (" + want + "). Your claim is kept: push the fix there, then give the claim back with it."
	}
	if !s.handoffOpenOn(l.Repo) {
		return http.StatusUnprocessableEntity, "Mergepace opens a fix's pull request only with handoff.open_pull_request on, and it's off here. Your claim is kept until it ends: say the branch in your last message for a person."
	}
	host := s.changeHostOf()
	if host == nil || !strings.Contains(l.Repo, "/") {
		return http.StatusServiceUnavailable, "Mergepace can't open the pull request just now. Your claim is kept: try again in a minute."
	}
	ctx, cancel := context.WithTimeout(ctx, changeTimeout)
	defer cancel()
	h := route.Handoff{Task: l.Task, Branch: branch, Agent: l.Agent}
	if why := s.openHandoffPull(ctx, host, l.Repo, h, fixMainPullTitle); why != "" {
		return http.StatusServiceUnavailable, "Couldn't open the fix's pull request (" + why + "). Your claim is kept: try again in a minute."
	}
	return http.StatusOK, ""
}
