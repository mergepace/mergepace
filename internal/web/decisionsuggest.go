package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/decisions"
	"github.com/mergepace/mergepace/internal/store"
)

// Suggested decisions (#6043; docs/design/launch/README.md, "A ready-made
// team" part 3, Decisions): a comment on an issue or pull request that
// starts "Decision:" is only suggested, never recorded on its own, because
// agents often post with the owner's account. Only a comment whose author
// has write access is suggested (#6069). The webhook saves it (no read
// on a timer, none when the page opens); the Decisions page lists it under
// "Confirm as a decision?" with Confirm and Dismiss, shown to and allowed
// for a person signed in with GitHub who has write access only. Confirm
// records it through RecordDecision, as that person. The comment text is
// outside text: shown as data, cut to decisions.MaxText characters, and
// never recorded or given to roles until a person confirms it.

// DecisionSuggestStore is the part of the launcher store that keeps
// suggested decisions (store.DB). Without it nothing is suggested.
type DecisionSuggestStore interface {
	SaveDecisionSuggestion(ctx context.Context, s store.DecisionSuggestion) error
	WithdrawDecisionSuggestion(ctx context.Context, repo string, commentID int64, updated time.Time, mark bool) error
	TakeDecisionSuggestion(ctx context.Context, repo string, commentID int64) (store.DecisionSuggestion, bool, error)
	ReopenDecisionSuggestion(ctx context.Context, s store.DecisionSuggestion) error
	DecisionSuggestions(ctx context.Context, repo string, limit int) ([]store.DecisionSuggestion, error)
}

// ErrSuggestionGone is Confirm's or Dismiss's error for a suggestion that
// is no longer listed.
var ErrSuggestionGone = errors.New("that suggestion is already confirmed, dismissed or gone: reload the page to see the list")

// decisionPrefix starts a comment that suggests a decision.
const decisionPrefix = "decision:"

// webhookComment is the comment of an issue_comment delivery: read only
// for a "Decision:" suggestion.
type webhookComment struct {
	ID      int64  `json:"id"`
	Body    string `json:"body"`
	HTMLURL string `json:"html_url"`
	User    struct {
		Login string `json:"login"`
	} `json:"user"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// decisionSuggested is what follows "Decision:" (after leading spaces, any
// letter case) in body, cut to decisions.MaxText characters, and whether it
// was cut; ok is false when body doesn't suggest one.
func decisionSuggested(body string) (text string, cut, ok bool) {
	body = strings.TrimLeft(body, " \t\r\n")
	if len(body) < len(decisionPrefix) || !strings.EqualFold(body[:len(decisionPrefix)], decisionPrefix) {
		return "", false, false
	}
	text = strings.TrimSpace(strings.ReplaceAll(body[len(decisionPrefix):], "\x00", ""))
	text = strings.ToValidUTF8(text, "")
	if text == "" {
		return "", false, false
	}
	if utf8.RuneCountInString(text) > decisions.MaxText {
		text, cut = strings.TrimSpace(string([]rune(text)[:decisions.MaxText])), true
	}
	return text, cut, true
}

// noteDecisionComment saves, replaces or withdraws the suggestion of an
// issue_comment delivery. A failure is logged: nothing is recorded either
// way.
func (s *Server) noteDecisionComment(ctx context.Context, event, action, repo string, p *webhookPayload) {
	if event != "issue_comment" || repo == "" || p.Issue == nil || p.Issue.Number <= 0 || !p.fits(event) {
		return
	}
	ds, ok := s.Launch.Store.(DecisionSuggestStore)
	if !ok {
		return
	}
	var c webhookComment
	if err := json.Unmarshal(p.Comment, &c); err != nil || c.ID <= 0 || c.UpdatedAt.IsZero() {
		return
	}
	text, cut, suggests := decisionSuggested(c.Body)
	var err error
	switch {
	case action == "deleted":
		// Withdrawn whatever the last body says: an edit that took
		// "Decision:" out may never have been delivered. The mark that
		// keeps a later create out is always set: a deleted comment is gone.
		err = ds.WithdrawDecisionSuggestion(ctx, repo, c.ID, c.UpdatedAt, true)
	case action != "created" && action != "edited":
		return
	case !suggests:
		if action == "edited" {
			err = ds.WithdrawDecisionSuggestion(ctx, repo, c.ID, c.UpdatedAt, false)
		}
	case s.Now().Sub(c.UpdatedAt) > hookRecentFor || !strings.HasPrefix(c.HTMLURL, "https://"):
		// An old body sent again, or a link that isn't one: never listed.
		return
	case !s.suggestsAsWriter(ctx, repo, c.User.Login):
		// Only people with write access suggest (#6069), as only theirs
		// count among verdict lines: anyone else, or someone whose access
		// can't be read now, adds nothing (fail closed). A suggestion
		// already listed stays as it is.
		return
	default:
		created := c.CreatedAt
		if created.IsZero() {
			created = c.UpdatedAt
		}
		err = ds.SaveDecisionSuggestion(ctx, store.DecisionSuggestion{Repo: repo, CommentID: c.ID, Issue: p.Issue.Number,
			Text: text, Cut: cut, Author: strings.ReplaceAll(c.User.Login, "\x00", ""), URL: c.HTMLURL, Created: created, Updated: c.UpdatedAt})
	}
	if err != nil {
		s.Log.Warn("webhook: couldn't save a suggested decision", "repo", repo, "err", err)
	}
}

// suggestsAsWriter says whether login, a "Decision:" comment's author, has
// write access to repo, through the same cached lookup as verdict lines
// (writeAccess): asked only for a comment that would be listed, so other
// comments cost no read. Not known counts as no.
func (s *Server) suggestsAsWriter(ctx context.Context, repo, login string) bool {
	login = strings.TrimSpace(login)
	if login == "" || strings.ContainsRune(login, 0) {
		return false
	}
	writer, _, ok := s.writeAccess(ctx, repo, login)
	return ok && writer
}

// suggestStore is the server's DecisionSuggestStore, or
// ErrDecisionsNeedDatabase when it has none.
func (s *Server) suggestStore() (DecisionSuggestStore, error) {
	if ds, ok := s.Launch.Store.(DecisionSuggestStore); ok {
		return ds, nil
	}
	return nil, ErrDecisionsNeedDatabase
}

// ConfirmSuggestion records repo's suggestion of commentID as a decision
// by who (through RecordDecision: same limits) and takes it off the list.
// The caller has checked who may (a signed-in person with write access).
// If recording fails, the suggestion is listed again.
func (s *Server) ConfirmSuggestion(ctx context.Context, repo string, commentID int64, who string) (decisions.Decision, error) {
	ds, err := s.suggestStore()
	if err != nil {
		return decisions.Decision{}, err
	}
	sg, ok, err := ds.TakeDecisionSuggestion(ctx, repo, commentID)
	if err != nil {
		return decisions.Decision{}, noDatabase(err)
	}
	if !ok {
		return decisions.Decision{}, ErrSuggestionGone
	}
	issue := 0
	if s.decisionIssueOpen(ctx, repo, sg.Issue) {
		issue = sg.Issue
	}
	d, err := s.RecordDecision(ctx, repo, issue, sg.Text, who)
	if err != nil {
		if rerr := ds.ReopenDecisionSuggestion(context.WithoutCancel(ctx), sg); rerr != nil {
			s.Log.Warn("decisions: couldn't list a suggestion again after recording it failed", "repo", repo, "err", rerr)
		}
		return decisions.Decision{}, err
	}
	return d, nil
}

// DismissSuggestion takes repo's suggestion of commentID off the list
// without recording it.
func (s *Server) DismissSuggestion(ctx context.Context, repo string, commentID int64) error {
	ds, err := s.suggestStore()
	if err != nil {
		return err
	}
	_, ok, err := ds.TakeDecisionSuggestion(ctx, repo, commentID)
	if err != nil {
		return noDatabase(err)
	}
	if !ok {
		return ErrSuggestionGone
	}
	return nil
}

// confirmSuggestionPage is POST /r/{owner}/{name}/decisions/confirm.
func (s *Server) confirmSuggestionPage(w http.ResponseWriter, r *http.Request) {
	repo, who, ok := s.decisionPerson(w, r, "Confirming a decision", "confirm a decision")
	if !ok {
		return
	}
	id, ok := s.suggestionID(w, r, repo)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	d, err := s.ConfirmSuggestion(ctx, repo, id, who.Login)
	if err != nil {
		answerDecision(s, w, r, repo, decisionCode(err), "", "", decisionProblem(err))
		return
	}
	s.decisionEvent(repo, who.Login, decisionRecordedName+": "+decisionWords(d))
	answerDecision(s, w, r, repo, http.StatusOK, "recorded", "the decision. Agents read it the next time they start", "")
}

// dismissSuggestionPage is POST /r/{owner}/{name}/decisions/dismiss. It
// changes no decision, so Rules › Recent changes gets no line.
func (s *Server) dismissSuggestionPage(w http.ResponseWriter, r *http.Request) {
	repo, _, ok := s.decisionPerson(w, r, "Dismissing a suggested decision", "dismiss a suggested decision")
	if !ok {
		return
	}
	id, ok := s.suggestionID(w, r, repo)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := s.DismissSuggestion(ctx, repo, id); err != nil {
		answerDecision(s, w, r, repo, decisionCode(err), "", "", decisionProblem(err))
		return
	}
	answerDecision(s, w, r, repo, http.StatusOK, "dismissed", "the suggestion is dismissed. Nothing was recorded", "")
}

// suggestionID is the posted suggestion's comment ID; when it can't be
// read, the page has answered and ok is false.
func (s *Server) suggestionID(w http.ResponseWriter, r *http.Request, repo string) (int64, bool) {
	id, err := strconv.ParseInt(strings.TrimSpace(r.PostFormValue("comment")), 10, 64)
	if err != nil || id <= 0 {
		answerDecision(s, w, r, repo, http.StatusBadRequest, "", "", "Mergepace didn't know which suggestion you meant. Reload the page and press the button on it again.")
		return 0, false
	}
	return id, true
}

// decisionSuggestionRows are repo's open suggestions, with their buttons when
// canWrite; answers are the issues a Confirm answers, as ConfirmSuggestion
// decides. Without a store, or when they can't be read, there are none: the
// recorded list says what is wrong.
func decisionSuggestionRows(ctx context.Context, s *Server, repo string, canWrite bool, answers map[int]bool) (out []uiRow) {
	ds, ok := s.Launch.Store.(DecisionSuggestStore)
	if !ok {
		return nil
	}
	list, err := ds.DecisionSuggestions(ctx, repo, store.MaxOpenSuggestions)
	if err != nil {
		return nil
	}
	for _, sg := range list {
		out = append(out, suggestionRow(repo, sg, canWrite, answers[sg.Issue]))
	}
	return out
}

// suggestionPreviewLen is how many characters of a suggestion its row
// shows as the title; the full text is behind the comment link.
const suggestionPreviewLen = 200

// suggestionPreview is the first line of text, cut at a word to at most
// suggestionPreviewLen characters, with "…" when anything was left out.
func suggestionPreview(text string) string {
	line, rest, more := strings.Cut(strings.TrimSpace(text), "\n")
	line = strings.TrimSpace(line)
	more = more && strings.TrimSpace(rest) != ""
	if r := []rune(line); len(r) > suggestionPreviewLen {
		r = r[:suggestionPreviewLen]
		if i := strings.LastIndexAny(string(r), " \t"); i > 0 {
			line = string(r)[:i]
		} else {
			line = string(r)
		}
		more = true
	}
	line = strings.TrimSpace(line)
	if more {
		line += "…"
	}
	return line
}

// suggestionRow is one suggestion as a row: a short preview of its text
// linking to the comment, who wrote it where and when (and, when Confirm
// will answer the issue, that it does), a note when it was cut, and Dismiss
// and Confirm for a person who may.
func suggestionRow(repo string, sg store.DecisionSuggestion, canWrite, answers bool) uiRow {
	where := fmt.Sprintf("%s on #%d", sg.Author, sg.Issue)
	if canWrite && answers {
		where += fmt.Sprintf(" · Confirm answers #%d", sg.Issue)
	}
	row := uiRow{Title: suggestionPreview(sg.Text), Href: sg.URL, ID: "suggestion-" + strconv.FormatInt(sg.CommentID, 10),
		LineHTML: cells(cellText(where+" · "), when(sg.Created))}
	if sg.Cut {
		row.Note = &uiNotice{Tone: toneWarn, Text: "The comment is longer: Confirm records only its first 1,000 characters."}
	}
	if canWrite {
		field := []uiField{{Name: "comment", Value: strconv.FormatInt(sg.CommentID, 10)}}
		row.Also = []*uiAction{{Label: "Dismiss", Post: decisionsPath(repo) + "/dismiss", Target: "#panel", Fields: field, Aria: "Dismiss this suggested decision"}}
		row.Action = &uiAction{Label: "Confirm", Post: decisionsPath(repo) + "/confirm", Target: "#panel", Fields: field, Aria: "Confirm as a decision"}
	}
	return row
}
