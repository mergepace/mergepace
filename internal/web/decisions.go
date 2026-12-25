package web

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/decisions"
	"github.com/mergepace/mergepace/internal/events"
)

// Decisions (#4937; docs/design/launch/README.md, "A ready-made team"
// part 3, Decisions): what a signed-in person with write access records on
// Mergepace's pages, saved in the database (store.DB.SaveDecision) under
// internal/decisions' limits. The pages and buttons that record and strike
// them, and the block start_info gives roles, come in later parts; this
// file is the store they use. The text is outside text: data only, never
// instructions.

// DecisionStore is the part of the launcher store that keeps decisions
// (store.DB). Without it, or without a database, nothing is recorded.
type DecisionStore interface {
	SaveDecision(ctx context.Context, d decisions.Decision) (decisions.Decision, error)
	StrikeDecision(ctx context.Context, repo string, id int64, who string, when time.Time) (bool, error)
	Decisions(ctx context.Context, repo string, limit int) ([]decisions.Decision, error)
}

// ErrDecisionsNeedDatabase refuses recording, striking or listing
// decisions on a server without a database.
var ErrDecisionsNeedDatabase = errors.New("decisions are kept in Mergepace's database, which this server doesn't have. Ask whoever runs Mergepace to set DATABASE_URL and restart it")

// ErrDecisionNotFound is StrikeDecision's error for a decision that is
// gone, already struck or of another repository.
var ErrDecisionNotFound = errors.New("that decision is already replaced or no longer kept: reload the page to see the list")

// decisionStore is the server's DecisionStore, or ErrDecisionsNeedDatabase
// when it has none.
func (s *Server) decisionStore() (DecisionStore, error) {
	if ds, ok := s.Launch.Store.(DecisionStore); ok {
		return ds, nil
	}
	return nil, ErrDecisionsNeedDatabase
}

// noDatabase turns the store's "can't be reached" into the plain message
// that says decisions need a database; other errors are kept.
func noDatabase(err error) error {
	if errors.Is(err, ErrNoDatabase) {
		return ErrDecisionsNeedDatabase
	}
	return err
}

// RecordDecision saves text as a decision on repo (answering issue, 0 for
// none) by who, now. The caller has checked who may record it (a signed-in
// person with write access). Text decisions.New refuses is refused, never
// cut, with its plain error.
func (s *Server) RecordDecision(ctx context.Context, repo string, issue int, text, who string) (decisions.Decision, error) {
	ds, err := s.decisionStore()
	if err != nil {
		return decisions.Decision{}, err
	}
	d, err := decisions.New(repo, issue, text, who, s.Now())
	if err != nil {
		return decisions.Decision{}, err
	}
	d, err = ds.SaveDecision(ctx, d)
	return d, noDatabase(err)
}

// StrikeDecision marks repo's decision id replaced by who, now. The
// caller has checked who may strike it, as for RecordDecision.
func (s *Server) StrikeDecision(ctx context.Context, repo string, id int64, who string) error {
	ds, err := s.decisionStore()
	if err != nil {
		return err
	}
	ok, err := ds.StrikeDecision(ctx, repo, id, who, s.Now())
	if err != nil {
		return noDatabase(err)
	}
	if !ok {
		return ErrDecisionNotFound
	}
	return nil
}

// RepoDecisions lists up to limit of repo's decisions, newest first,
// struck ones included.
func (s *Server) RepoDecisions(ctx context.Context, repo string, limit int) ([]decisions.Decision, error) {
	ds, err := s.decisionStore()
	if err != nil {
		return nil, err
	}
	list, err := ds.Decisions(ctx, repo, limit)
	return list, noDatabase(err)
}

// The Decisions page (#4938; docs/design/launch/README.md, "A ready-made
// team" part 3, Decisions): /r/{owner}/{name}/decisions, linked from Rules ›
// More. Anyone who can read the repository sees the list; only a person
// signed in with GitHub who has write access (asked fresh from GitHub)
// records or strikes a decision. Each records a setting_changed event
// (who, when, what). The store and the limits are decisions.go's and
// internal/decisions'. Texts are outside text: shown as text, never as
// instructions.

// decisionsShown is the most decisions the page lists (the newest).
const decisionsShown = 200

// Names of the two audit lines (Rules › Recent changes), which lead back to
// this page instead of offering an Undo (unsavedMoves).
const (
	decisionRecordedName = "Decision recorded"
	decisionStruckName   = "Decision struck"
)

// decisionsPath is the repository's Decisions page.
func decisionsPath(repo string) string { return repoPath(repo) + "/decisions" }

// decisionQuestion is one open question issue a decision may answer.
type decisionQuestion struct {
	Number int
	Line   string
}

// decisionsView is the Decisions page's data.
type decisionsView struct {
	Repo string
	Rows []uiRow
	// More: only the newest decisionsShown are listed.
	More bool
	// CanWrite shows the form and the Strike buttons; otherwise Who says,
	// in words, who can record.
	CanWrite  bool
	Who       string
	Text      string
	Selected  int
	Questions []decisionQuestion
	// Suggestions are the "Decision:" comments waiting for Confirm
	// (decisionsuggest.go), with their buttons only when CanWrite.
	Suggestions []uiRow
	Notice      *uiNotice
	Empty       *uiEmpty
	// Problem is why the list can't be shown, when it can't.
	Problem string
}

// decisionsPage is GET /r/{owner}/{name}/decisions.
func (s *Server) decisionsPage(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	v := &decisionsView{Repo: repo}
	switch r.URL.Query().Get("done") {
	case "recorded":
		v.Notice = &uiNotice{Tone: toneOK, Text: "Decision recorded. Agents read it the next time they start."}
	case "struck":
		v.Notice = &uiNotice{Tone: toneOK, Text: "Decision replaced. It stays in the list, marked as replaced."}
	case "dismissed":
		v.Notice = &uiNotice{Tone: toneOK, Text: "Suggestion dismissed. Nothing was recorded."}
	case "answer":
		v.Notice = s.answerDoneNotice(repo, r.URL.Query())
	}
	s.renderDecisions(w, r, repo, v, "", http.StatusOK)
}

// recordDecisionPage is POST /r/{owner}/{name}/decisions: "Record".
func (s *Server) recordDecisionPage(w http.ResponseWriter, r *http.Request) {
	repo, who, ok := s.decisionPerson(w, r, "Recording a decision", "record a decision")
	if !ok {
		return
	}
	text := r.PostFormValue("text")
	issue, _ := strconv.Atoi(strings.TrimSpace(r.PostFormValue("issue")))
	v := &decisionsView{Repo: repo, Text: text, Selected: issue}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if issue < 0 || (issue > 0 && !s.decisionIssueOpen(ctx, repo, issue)) {
		s.renderDecisions(w, r, repo, v, "That issue isn't waiting for an answer any more. Pick another, or none.", http.StatusUnprocessableEntity)
		return
	}
	d, err := s.RecordDecision(ctx, repo, issue, text, who.Login)
	if err != nil {
		s.renderDecisions(w, r, repo, v, decisionProblem(err), decisionCode(err))
		return
	}
	s.decisionEvent(repo, who.Login, decisionRecordedName+": "+decisionWords(d))
	http.Redirect(w, r, decisionsPath(repo)+"?done=recorded", http.StatusSeeOther)
}

// strikeDecisionPage is POST /r/{owner}/{name}/decisions/strike: "Strike".
func (s *Server) strikeDecisionPage(w http.ResponseWriter, r *http.Request) {
	repo, who, ok := s.decisionPerson(w, r, "Striking a decision", "strike a decision")
	if !ok {
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(r.PostFormValue("id")), 10, 64)
	if err != nil || id <= 0 {
		s.renderDecisions(w, r, repo, &decisionsView{Repo: repo}, "Mergepace didn't know which decision to strike. Reload the page and press Strike on it again.", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := s.StrikeDecision(ctx, repo, id, who.Login); err != nil {
		s.renderDecisions(w, r, repo, &decisionsView{Repo: repo}, decisionProblem(err), decisionCode(err))
		return
	}
	s.decisionEvent(repo, who.Login, decisionStruckName+": decision "+strconv.FormatInt(id, 10))
	http.Redirect(w, r, decisionsPath(repo)+"?done=struck", http.StatusSeeOther)
}

// decisionPerson is the person who may record or strike on r: signed in
// with GitHub, with write access asked fresh, on the pages only (never an
// access key). When there is none it has answered, and ok is false.
func (s *Server) decisionPerson(w http.ResponseWriter, r *http.Request, doing, do string) (repo string, who access.Who, ok bool) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Only a person on Mergepace's pages can record or strike a decision: access keys, the server-wide access key and the connector can't. Open the repository's Decisions page and use it there.", http.StatusForbidden)
		return "", access.Who{}, false
	}
	repo, ok = s.pathRepo(w, r)
	if !ok {
		return "", access.Who{}, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return "", access.Who{}, false
	}
	who, ok = s.personWith(w, r, repo, personAct{doing: doing, do: do})
	return repo, who, ok
}

// decisionIssueOpen says whether issue is one of the open question issues
// now (fail closed: an unread list says no).
func (s *Server) decisionIssueOpen(ctx context.Context, repo string, issue int) bool {
	for _, q := range s.decisionQuestions(ctx, repo) {
		if q.Number == issue {
			return true
		}
	}
	return false
}

// decisionQuestions are repo's open question issues, as "#N" tasks.
func (s *Server) decisionQuestions(ctx context.Context, repo string) []decisionQuestion {
	if s.Router == nil {
		return nil
	}
	asked, _ := questionsOf(s.Router).Asked(ctx, repo)
	var out []decisionQuestion
	for _, q := range asked {
		n, err := strconv.Atoi(strings.TrimPrefix(q.Ref, "#"))
		if err != nil || n <= 0 || !strings.HasPrefix(q.Ref, "#") {
			continue
		}
		line := q.Line
		if line == "" {
			line = "waiting for an answer"
		}
		out = append(out, decisionQuestion{Number: n, Line: line})
	}
	return out
}

// decisionWords is a decision's text on one line for the audit entry.
func decisionWords(d decisions.Decision) string {
	text := strings.Join(strings.Fields(d.Text), " ")
	if len(text) > 120 {
		text = capText(text, 120) + "…"
	}
	if d.Issue > 0 {
		return fmt.Sprintf("%s (answers #%d)", text, d.Issue)
	}
	return text
}

// decisionEvent records the audit entry of a recorded or struck decision.
func (s *Server) decisionEvent(repo, who, change string) {
	if s.Events == nil {
		return
	}
	s.Events.Add(events.Event{At: s.now(), Repo: repo, Kind: events.SettingChanged, Agent: pagePauseBy(who),
		Detail: events.SettingChangedDetail(false, change)})
}

// decisionProblem is the plain message for a store or rules error.
func decisionProblem(err error) string {
	switch {
	case errors.Is(err, decisions.ErrEmpty), errors.Is(err, decisions.ErrTooLong), errors.Is(err, ErrDecisionsNeedDatabase), errors.Is(err, ErrDecisionNotFound), errors.Is(err, ErrSuggestionGone):
		return err.Error()
	}
	return "Couldn't save the decision. Nothing changed. Try again in 1 minute."
}

func decisionCode(err error) int {
	switch {
	case errors.Is(err, decisions.ErrEmpty), errors.Is(err, decisions.ErrTooLong):
		return http.StatusUnprocessableEntity
	case errors.Is(err, ErrDecisionNotFound), errors.Is(err, ErrSuggestionGone):
		return http.StatusConflict
	}
	return http.StatusServiceUnavailable
}

// decisionsWho says in words who can record, for someone who can't.
func (s *Server) decisionsWho(r *http.Request, repo string, signedIn bool) string {
	if s.Auth == nil || s.App == nil {
		return "Decisions are recorded by people signed in with GitHub who have write access to " + repo + ". This server has no GitHub sign-in yet: whoever runs it sets that up."
	}
	if !signedIn {
		return "Sign in with GitHub to record a decision. Only people with write access to " + repo + " can."
	}
	return "Only people with write access to " + repo + " can record or strike a decision."
}

func (s *Server) renderDecisions(w http.ResponseWriter, r *http.Request, repo string, v *decisionsView, problem string, code int) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	who, signedIn := s.allowWho(r)
	if signedIn {
		v.CanWrite, _ = s.accessCheck().Shown(ctx, who, access.Work, access.Repo(repo))
	}
	if !v.CanWrite {
		v.Who = s.decisionsWho(r, repo, signedIn)
		v.Text, v.Selected = "", 0
	} else {
		v.Questions = s.decisionQuestions(ctx, repo)
	}
	s.addSuggestions(ctx, repo, v)
	list, err := s.RepoDecisions(ctx, repo, decisionsShown)
	switch {
	case err != nil:
		v.Problem = decisionProblem(err)
	case len(list) == 0:
		v.Empty = &uiEmpty{Text: "No decisions recorded yet. When people answer a question or settle a choice, record it here so agents don't ask again."}
	default:
		v.More = len(list) >= decisionsShown
		for _, d := range list {
			v.Rows = append(v.Rows, decisionRow(repo, d, v.CanWrite))
		}
	}
	d := s.page(r, pageData{Title: "Decisions in " + repo, Repo: repo, Tab: tabRules, Decisions: v, Error: problem})
	w.Header().Set("Cache-Control", "no-store")
	if code != http.StatusOK {
		w.WriteHeader(code)
	}
	s.render(w, "decisions", "layout.html", d)
}

// shownDecision is a decision's text as pages show it: rows are plain text,
// so the marks around code are left out, and so is what an answer's option
// ended with ("(my recommendation);"). What is saved, and what agents read,
// stays as it was written.
func shownDecision(text string) string {
	text = strings.TrimSpace(strings.ReplaceAll(text, "`", ""))
	text = strings.TrimSpace(strings.TrimRight(text, ";"))
	return strings.TrimSpace(strings.TrimSuffix(text, "(my recommendation)"))
}

// decisionRow is one decision as a row: its text, who and when, the issue
// it answers, and Strike while it stands.
func decisionRow(repo string, d decisions.Decision, canWrite bool) uiRow {
	line := cells(cellText(d.Who+" · "), when(d.When))
	if d.Issue > 0 {
		line += cellText(fmt.Sprintf(" · answers #%d", d.Issue))
	}
	row := uiRow{Title: shownDecision(d.Text), LineHTML: template.HTML(line), ID: "decision-" + strconv.FormatInt(d.ID, 10)}
	if d.Struck != nil {
		row.Pill = &uiPill{Text: d.Label()}
		return row
	}
	if canWrite {
		row.Action = &uiAction{Label: "Strike", Post: repoPath(repo) + "/decisions/strike", Plain: true,
			Fields: []uiField{{Name: "id", Value: strconv.FormatInt(d.ID, 10)}}, Aria: "Strike this decision"}
	}
	return row
}
