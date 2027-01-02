package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
)

// Answer a question with one press (#5269; docs/design/launch/README.md,
// "A ready-made team" › Decisions): a question in Today › Needs you whose
// line has options in the fixed form (route.ParseOptions) shows one button
// per option, the recommended one first. Only a person signed in with
// GitHub who has write access sees them; pressing one checks that again,
// re-reads the question, records the option as a decision (RecordDecision,
// in the audit log as the Decisions page's are), then posts "Answer
// (owner, <date>): <option>" on the issue and removes the question label as that person,
// with their own sign-in. When their sign-in may not do that, only the
// decision is recorded and the row says to answer on the issue. The options
// are outside text: shown and posted as text, never instructions.

// answerPath is where an option's button posts.
const answerPath = "/questions/answer"

// personAnswerer is the part of a code host's adapter that posts an answer
// on an issue and removes a label from it as a signed-in person, with their
// own token (github.Client.AnswerAsPerson).
type personAnswerer interface {
	AnswerAsPerson(ctx context.Context, owner, name string, number int, body, label, login, token string) error
}

// questionOptions fills the question and the options of lines' needs_answer
// items from the questions waiting in repo (the same cached list Stuck now read): an item
// whose options can't be read gets none.
func (s *Server) questionOptions(ctx context.Context, repo string, lines []stuckLine) {
	if s.Router == nil {
		return
	}
	asked, _ := questionsOf(s).Asked(ctx, repo)
	for i := range lines {
		if lines[i].Kind != stuck.NeedsAnswer {
			continue
		}
		for _, q := range asked {
			if q.Ref == lines[i].Ref && !q.Settled {
				a := askedOf(q)
				lines[i].Options, lines[i].Recommended = a.Options, a.Recommended
				lines[i].Question = route.QuestionText(q.FullLine)
				break
			}
		}
	}
}

// hasOptions says whether some needs_answer item has options.
func (d liveData) hasOptions() bool {
	for _, l := range d.Stuck {
		if l.Kind == stuck.NeedsAnswer && len(l.Options) > 0 {
			return true
		}
	}
	return false
}

// mayAnswer says whether the viewer on r sees the answer buttons: signed in
// with GitHub, with write access, on a server that keeps decisions.
func (s *Server) mayAnswer(ctx context.Context, r *http.Request, repo string) bool {
	if _, err := s.decisionStore(); err != nil {
		return false
	}
	who, ok := s.allowWho(r)
	if !ok {
		return false
	}
	may, _ := s.accessCheck().Shown(ctx, who, access.Work, access.Repo(repo))
	return may
}

// replyMax is the longest typed answer, in letters.
const replyMax = 4000

// answerShort is the longest an option is as its own button's words; when
// one is longer, every button is short and has its option beside it.
const answerShort = 24

// answerButtons are a question item's buttons: its options, the
// recommended one first, filled and marked so, each posting its number and
// text.
func (d liveData) answerButtons(l stuckLine) []*uiAction {
	var out []*uiAction
	long := slices.ContainsFunc(l.Options, func(o string) bool { return len([]rune(o)) > answerShort })
	add := func(i int) {
		o, beside := l.Options[i], ""
		label := upperFirst(o)
		if long {
			label, beside = "Choose "+strconv.Itoa(i+1), o
		}
		if i+1 == l.Recommended {
			label += " (recommended)"
		}
		a := d.needPost(label, answerPath, "ref", l.Ref, "option", strconv.Itoa(i+1), "text", o)
		a.Primary, a.Beside = i+1 == l.Recommended, beside
		a.Aria = "Answer " + l.Ref + ": option " + strconv.Itoa(i+1) + ", " + o
		out = append(out, a)
	}
	if l.Recommended > 0 && l.Recommended <= len(l.Options) {
		add(l.Recommended - 1)
	}
	for i := range l.Options {
		if i+1 != l.Recommended {
			add(i)
		}
	}
	return out
}

// answerThere is the line a recorded answer shows when Mergepace couldn't
// post it as the person (shown is the question label's name).
func answerThere(shown string) string {
	return "Decision recorded. Answer there and remove the label " + shown + " to hand the task out again."
}

// answerRecorded is the line of a question whose answer is recorded while
// its label is still on.
func answerRecorded(shown string) string {
	return "This answer is already recorded. Answer there and remove the label " + shown + " to hand the task out again."
}

// shownLabel is repo's question label as a sentence names it.
func (s *Server) shownLabel(repo string) (label, shown string) {
	if cfg, err := s.Router.ConfigOf(repo); err == nil {
		label = strings.TrimSpace(cfg.Tasks.QuestionLabel)
	}
	if label == "" {
		return "", "the question label" // no question can wait then
	}
	return label, label
}

// answerQuestion is POST /r/{owner}/{name}/questions/answer: one of a
// question's option buttons. Fields: ref (the question's task, "#N"),
// option (its number) and text (the option as the page showed it).
func (s *Server) answerQuestion(w http.ResponseWriter, r *http.Request) {
	repo, who, ok := s.decisionPerson(w, r, "Answering a question", "answer a question")
	if !ok {
		return
	}
	if s.Router == nil {
		s.liveFail(w, r, repo, "This server isn't handing out tasks, so it has no questions to answer.", http.StatusServiceUnavailable)
		return
	}
	ref := strings.TrimSpace(r.PostFormValue("ref"))
	issue, err := strconv.Atoi(strings.TrimPrefix(ref, "#"))
	if err != nil || issue <= 0 || !strings.HasPrefix(ref, "#") {
		s.liveFail(w, r, repo, "Mergepace didn't know which question to answer. Reload the page and press the answer again.", http.StatusBadRequest)
		return
	}
	option, _ := strconv.Atoi(r.PostFormValue("option"))
	text := r.PostFormValue("text")
	label, shown := s.shownLabel(repo)
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	// Read fresh, not from a page that may be old: only a question still
	// waiting, whose option is the one shown (fail closed).
	questionsOf(s).q.Forget(repo)
	asked, _ := questionsOf(s).Asked(ctx, repo)
	var opts []string
	found := false
	for _, q := range asked {
		if q.Ref == ref && !q.Settled {
			found, opts = true, askedOf(q).Options
			break
		}
	}
	if !found {
		s.liveFail(w, r, repo, ref+" no longer has the label "+shown+", so its question is answered already. Nothing new was recorded.", http.StatusConflict)
		return
	}
	if reply := strings.TrimSpace(r.PostFormValue("reply")); reply != "" {
		// A typed answer: any words, for a question still waiting; its
		// text is posted as the person's, never read as an instruction.
		if len([]rune(reply)) > replyMax {
			s.liveFail(w, r, repo, "That answer is longer than "+strconv.Itoa(replyMax)+" letters. Shorten it and send it again.", http.StatusBadRequest)
			return
		}
		text, option = reply, 0
	} else if option < 1 || option > len(opts) || opts[option-1] != text {
		s.liveFail(w, r, repo, "The question on "+ref+" changed since this page was drawn. Nothing was recorded: reload the page and pick again.", http.StatusConflict)
		return
	}

	// Pressing again while the label is still on records nothing new.
	again, err := s.answeredAlready(ctx, repo, issue, text)
	if err != nil {
		s.liveFail(w, r, repo, decisionProblem(err), decisionCode(err))
		return
	}
	if !again {
		d, err := s.RecordDecision(ctx, repo, issue, text, who.Login)
		if err != nil {
			s.liveFail(w, r, repo, decisionProblem(err), decisionCode(err))
			return
		}
		s.decisionEvent(repo, who.Login, decisionRecordedName+": "+decisionWords(d))
	}

	note := answerThere(shown)
	if again {
		note = answerRecorded(shown)
	}
	switch err := s.answerAsPerson(ctx, r, repo, issue, text, label); {
	case err == nil:
		questionsOf(s).q.Forget(repo)
		s.Router.Invalidate(repo)
		s.Log.Info("question answered", "repo", repo, "ref", ref)
		s.Launch.kick(repo)
		if s.liveApply(w, r, repo, answeredCards(ref)) {
			return
		}
		if p, ok := taskBackPath(r, repo); ok { // pressed on the task page (#192)
			http.Redirect(w, r, p+"?answered=1", http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/r/"+repo, http.StatusSeeOther)
		return
	case errors.Is(err, github.ErrLabelLeft):
		note = "Your answer is posted on " + ref + ". Remove the label " + shown + " there to hand the task out again."
		questionsOf(s).q.Forget(repo)
		s.Log.Warn("answer posted, label left", "repo", repo, "ref", ref, "err", err)
	case errors.Is(err, errNoPersonAnswer), errors.Is(err, github.ErrNoPersonWrite):
	default:
		s.Log.Info("answer not posted as the person", "repo", repo, "ref", ref, "err", err)
	}
	if s.liveHXWith(w, r, repo, "", false, answerNote(ref, note)) {
		return
	}
	back := decisionsAt(repo) + "&"
	if p, ok := taskBackPath(r, repo); ok { // pressed on the task page (#192)
		back = p + "?"
	}
	http.Redirect(w, r, back+"done=answer&issue="+strconv.Itoa(issue), http.StatusSeeOther)
}

// errNoPersonAnswer: the server can't post as the person at all (no
// sign-in token for repo, no question label, a code host that can't).
var errNoPersonAnswer = errors.New("can't answer as the person here")

// answerAsPerson posts "Answer (owner, <date>): <text>" on issue (the date
// from the server's clock; no name, the comment is public) and removes
// label, as the person signed in on r, with their own sign-in token (never the
// installation's: the answer must be theirs). The token is never logged.
func (s *Server) answerAsPerson(ctx context.Context, r *http.Request, repo string, issue int, text, label string) error {
	if s.Auth == nil || s.Router.SrcOf(repo) == nil || label == "" {
		return errNoPersonAnswer
	}
	pa, ok := s.Router.SrcOf(repo).(personAnswerer)
	if !ok {
		return errNoPersonAnswer
	}
	login, token, ok := s.Auth.ReadToken(r, repo)
	if !ok {
		return errNoPersonAnswer
	}
	owner, name, _ := strings.Cut(repo, "/")
	return pa.AnswerAsPerson(ctx, owner, name, issue, answerBody(s.now(), text), label, login, token)
}

// answeredAlready says whether repo already has text standing as a
// decision answering issue.
func (s *Server) answeredAlready(ctx context.Context, repo string, issue int, text string) (bool, error) {
	list, err := s.RepoDecisions(ctx, repo, decisionsShown)
	if err != nil {
		return false, err
	}
	for _, d := range list {
		if d.Struck == nil && d.Issue == issue && d.Text == text {
			return true, nil
		}
	}
	return false, nil
}

// answeredCards is the change an answer posted as the person makes to the
// cards: ref's question item is gone from Stuck now.
func answeredCards(ref string) func(*liveData) {
	return func(d *liveData) {
		d.afterChange(func(d *liveData) {
			d.Stuck = slices.DeleteFunc(slices.Clone(d.Stuck), func(l stuckLine) bool {
				return l.Kind == stuck.NeedsAnswer && l.Ref == ref
			})
		})
	}
}

// answerNote is ref's question item with note in place of its buttons,
// for the viewer who pressed one.
func answerNote(ref, note string) func(*liveData) {
	return func(d *liveData) {
		lines := slices.Clone(d.Stuck)
		for i := range lines {
			if lines[i].Kind == stuck.NeedsAnswer && lines[i].Ref == ref {
				lines[i].Note = note
			}
		}
		d.Stuck = lines
	}
}

// answerDoneNotice is the Decisions page's notice after an answer pressed
// without script that couldn't be posted as the person.
func (s *Server) answerDoneNotice(repo string, q url.Values) *uiNotice {
	text := "Decision recorded."
	if n, err := strconv.Atoi(q.Get("issue")); err == nil && n > 0 && s.Router != nil {
		_, shown := s.shownLabel(repo)
		text = "Decision recorded. Answer on #" + strconv.Itoa(n) + " and remove the label " + shown + " to hand the task out again."
	}
	return &uiNotice{Tone: toneOK, Text: text}
}

// answerBody is the comment an answer posts: "Answer (owner, YYYY-MM-DD):
// <text>". It names no person, as the comment is public; it still starts
// with "Answer", which settles the question.
func answerBody(at time.Time, text string) string {
	return "Answer (owner, " + at.UTC().Format("2006-01-02") + "): " + text
}
