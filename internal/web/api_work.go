package web

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/message"
)

// A builder started to fix a pull request (a review's requested changes,
// or failing CI) that got its claim and then ended with no push and no
// comment leaves the pull request stuck: nothing says why, and a reviewer
// looking at the same commit again finds nothing new (#6617; Northwind
// #2104 waited 4 hours). When its worker ends the start
// (/api/v1/work/end), it sends the end of the agent's final message
// (last_words: at most launcher.MaxLastWords characters, secrets hidden).
// Mergepace then reads the pull request once: a commit made after the
// start, or a comment or review written after it, is an answer, and
// nothing more happens. Otherwise the end is saved on the start, once
// (launcher.Start.SilentEnd), Mergepace posts the agent's words on the
// pull request as quoted data, and the dispatcher runs: the next start for
// that review is a strong builder, or a person (dispatch, decide_silent.go).
//
// It fails closed: a start Mergepace doesn't know, of another kind, or
// without a granted claim, or a pull request it can't read, saves nothing
// and posts nothing. The words are the agent's own, outside text: cleaned
// again here (launcher.LastWords), never acted on, and posted in a code
// block, so they can't mention anyone, link or format.

// silentEndStore is a LauncherStore that reads one start and saves a
// silent end (*store.DB is one). Without it, nothing is checked.
type silentEndStore interface {
	Start(ctx context.Context, repo, startID string) (launcher.Start, bool, error)
	NoteStartSilentEnd(ctx context.Context, repo, startID string, at time.Time, words string) (bool, error)
}

// silentEndHost is what the check reads and posts on the code host with
// (*github.Client is one).
type silentEndHost interface {
	GetPull(ctx context.Context, owner, name string, number int) (github.PullDetail, error)
	CommitTime(ctx context.Context, owner, name, sha string) (time.Time, error)
	ChangeNotes(ctx context.Context, owner, name string, number int) ([]codehost.Note, error)
	ChangeReviews(ctx context.Context, owner, name string, number int) ([]codehost.Review, error)
	CommentIssue(ctx context.Context, owner, name string, number int, body string) error
}

// workEndWords is what a worker sends on /api/v1/work/end for a builder
// start fixing a pull request: check says to look whether the run ended
// silent, words is the end of its agent's final message ("" when it said
// nothing).
type workEndWords struct {
	Check bool   `json:"check_silent"`
	Words string `json:"last_words"`
}

// silentEndRule reports whether a start of rule is checked for a silent
// end: a builder fixing a pull request.
func silentEndRule(rule string) bool { return rule == "changes" || rule == "ci_failing" }

// noteSilentEnd checks how repo's start startID ended (see above) and, when
// it ended silent, saves that, posts the words on its pull request and
// asks the dispatcher to run. It waits at most changeTimeout, whatever the
// worker does meanwhile.
func (s *Server) noteSilentEnd(ctx context.Context, repo, startID, words string) {
	st, ok := s.Launch.Store.(silentEndStore)
	host, _ := s.changeHostOf().(silentEndHost)
	owner, name, okRepo := strings.Cut(repo, "/")
	if !ok || host == nil || !okRepo || startID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
	defer cancel()
	start, found, err := st.Start(ctx, repo, startID)
	if err != nil || !found {
		if err != nil {
			s.Log.Warn("run ended: couldn't read its start to check for a silent end", "repo", repo, "start", startID, "err", err)
		}
		return
	}
	if start.Role != launcher.RoleBuilder || !silentEndRule(start.Rule) || start.PR <= 0 || !start.ClaimGranted || !start.SilentEnd.IsZero() {
		return
	}
	answered, err := s.answeredSince(ctx, host, owner, name, start.PR, start.At)
	if err != nil {
		s.Log.Warn("run ended: couldn't read its pull request, so no silent end is counted", "repo", repo, "start", startID, "pr", start.PR, "err", err)
		return
	}
	if answered {
		return
	}
	words = launcher.LastWords(words)
	saved, err := st.NoteStartSilentEnd(ctx, repo, startID, s.Now(), words)
	if err != nil || !saved {
		if err != nil {
			s.Log.Warn("run ended: couldn't save its silent end", "repo", repo, "start", startID, "err", err)
		}
		return
	}
	// Writing to a user's repository is opt-in (AGENTS.md, "Read-only by
	// default"): the comment goes out only with handoff.open_pull_request on,
	// the setting under which Mergepace already comments for its agents. A
	// setting that can't be read counts as off. The silent end is saved
	// either way, so the next start and the held line still use it.
	if s.handoffOpenOn(repo) {
		if err := host.CommentIssue(ctx, owner, name, start.PR, silentEndComment(words, start.Rule == "changes", start.Tier == "strong")); err != nil {
			s.Log.Warn("run ended: couldn't post why a builder ended without a fix or an answer", "repo", repo, "start", startID, "pr", start.PR, "err", err)
		}
	}
	s.Launch.running.reset(repo)
	s.Launch.kickIfLaunchers(repo)
}

// answeredSince reports whether pull request number has, since at, a new
// head commit or a comment or review: the run answered. An open pull
// request is read whole; one closed or merged counts as answered (there is
// nothing left to post on). Any read that fails is an error: nothing is
// counted on a guess.
func (s *Server) answeredSince(ctx context.Context, host silentEndHost, owner, name string, number int, at time.Time) (bool, error) {
	pr, err := host.GetPull(ctx, owner, name, number)
	if err != nil {
		return false, err
	}
	if pr.State != "open" || pr.Merged {
		return true, nil
	}
	if pr.Head.SHA == "" {
		return false, errors.New("the pull request's head isn't known")
	}
	made, err := host.CommitTime(ctx, owner, name, pr.Head.SHA)
	if err != nil {
		return false, err
	}
	if made.After(at) {
		return true, nil
	}
	comments, err := host.ChangeNotes(ctx, owner, name, number)
	if err != nil {
		return false, err
	}
	for _, c := range comments {
		if c.At.After(at) {
			return true, nil
		}
	}
	reviews, err := host.ChangeReviews(ctx, owner, name, number)
	if err != nil {
		return false, err
	}
	for _, r := range reviews {
		if r.At.After(at) {
			return true, nil
		}
	}
	return false, nil
}

// silentEndComment is what Mergepace posts on the pull request: the
// agent's last words (cleaned, launcher.LastWords) in a code block, so
// they are shown as they are and can't mention, link or format anything.
// review: the builder was fixing a review's requested changes, so the
// comment says what comes next (the dispatcher's silentFix). strong: that
// builder was on the strong tier, so the next step is either another strong
// builder or, after two of them, a hold for a person.
func silentEndComment(words string, review, strong bool) string {
	m := message.Message{What: "An agent stopped without fixing this.", Why: "It gave no reason."}
	if words != "" {
		fence := "```"
		for strings.Contains(words, fence) {
			fence += "`"
		}
		m.Why = "The agent's last words:\n\n" + fence + "text\n" + words + "\n" + fence
	}
	switch {
	case review && strong:
		m.Next = "Mergepace starts another strong agent. If two stop this way, a person has to look."
	case review:
		m.Next = "Mergepace starts a stronger agent. If that one stops too, a person has to look."
	}
	return message.Comment(m).Body
}
