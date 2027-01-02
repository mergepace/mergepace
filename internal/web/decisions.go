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
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/web/knowledge"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/wording"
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
var ErrDecisionNotFound = decisions.ErrGone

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

// Names of the audit lines (Rules › Recent changes), which lead back to
// this page instead of offering an Undo (unsavedMoves).
const (
	decisionRecordedName = "Decision recorded"
	decisionStruckName   = "Decision struck"
	decisionMovedName    = "Decision moved"
)

// decisionsPath is where decisions are recorded and struck; decisionsAt is
// where they are read: their panel on Knowledge.
func decisionsPath(repo string) string { return repoPath(repo) + "/decisions" }
func decisionsAt(repo string) string   { return knowledgeAt(repo, "dec") }

// decisionQuestion is one open question issue a decision may answer.
type decisionQuestion struct {
	Number int
	Line   string
}

// decisionsMoved is GET /r/{owner}/{name}/decisions, the page there was: its
// panel on Knowledge, with the rest of the address.
func decisionsMoved(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		repo, ok := s.pathRepo(w, r)
		if !ok {
			return
		}
		q := r.URL.Query()
		q.Set("open", "dec")
		http.Redirect(w, r, knowledgePath(repo)+"?"+q.Encode(), http.StatusSeeOther)
	}
}

// answerDecision answers a press on the decisions: with script the panel as it
// is now, else its address, or the page with what was wrong.
func answerDecision(s *Server, w http.ResponseWriter, r *http.Request, repo string, code int, done, saved, problem string) {
	if problem == "" && !isHX(r) {
		http.Redirect(w, r, decisionsAt(repo)+"&done="+done, http.StatusSeeOther)
		return
	}
	res := panels.Result{Saved: saved, Problem: sentenceOf(problem)}
	if problem != "" {
		res.Posted = r.PostForm
	}
	answerKnowledge(s, w, r, repo, "dec", code, res)
}

// recordDecisionPage is POST /r/{owner}/{name}/decisions: "Record it".
func (s *Server) recordDecisionPage(w http.ResponseWriter, r *http.Request) {
	repo, who, ok := s.decisionPerson(w, r, "Recording a decision", "record a decision")
	if !ok {
		return
	}
	text := r.PostFormValue("text")
	issue, _ := strconv.Atoi(strings.TrimSpace(r.PostFormValue("issue")))
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if who := r.PostFormValue(knowledge.ScopeField); who != "" && who != knowledge.ScopeHere {
		recordDecisionForAll(s, ctx, w, r, repo, who, issue)
		return
	}
	if issue < 0 || (issue > 0 && !s.decisionIssueOpen(ctx, repo, issue)) {
		answerDecision(s, w, r, repo, http.StatusUnprocessableEntity, "", "", "That issue isn't waiting for an answer any more. Pick another, or none.")
		return
	}
	d, err := s.RecordDecision(ctx, repo, issue, text, who.Login)
	if err != nil {
		answerDecision(s, w, r, repo, decisionCode(err), "", "", decisionProblem(err))
		return
	}
	s.decisionEvent(repo, who.Login, decisionRecordedName+": "+decisionWords(d))
	answerDecision(s, w, r, repo, http.StatusOK, "recorded", "the decision. Agents read it the next time they start", "")
}

// recordDecisionForAll is "Record it" on repo's page for everyone in its
// workspace ("Who gets it?", #1552): only by someone who may change what
// everyone gets, asked fresh (forAllTarget), and never one that answers
// one of this repository's questions, which stays with it.
func recordDecisionForAll(s *Server, ctx context.Context, w http.ResponseWriter, r *http.Request, repo, who string, issue int) {
	switch {
	case who != knowledge.ScopeAll:
		answerDecision(s, w, r, repo, http.StatusUnprocessableEntity, "", "", "Nothing was recorded. Reload the page and try again.")
		return
	case issue != 0:
		answerDecision(s, w, r, repo, http.StatusUnprocessableEntity, "", "", "Nothing was recorded. A decision that answers a question of "+repo+" is for "+repo+" only: pick no question, or only this repository.")
		return
	}
	c, sc, code, why := forAllTarget(ctx, s, r, repo, "Nothing was recorded")
	if c == nil {
		answerDecision(s, w, r, repo, code, "", "", why)
		return
	}
	ws, code, problem := workspaceDecisionPlace(ctx, s, r, levelSpot{owner: c.target.Owner}, false)
	if problem != "" {
		answerDecision(s, w, r, repo, code, "", "", problem)
		return
	}
	code, res := workspaceDecisionDo(ctx, s, r, ws, false)
	answerDecision(s, w, r, repo, code, "recorded", "the decision for everyone in "+sc.Workspace+". Their agents read it the next time they start", res.Problem)
}

// strikeDecisionPage is POST /r/{owner}/{name}/decisions/strike: "Strike".
func (s *Server) strikeDecisionPage(w http.ResponseWriter, r *http.Request) {
	repo, who, ok := s.decisionPerson(w, r, "Marking a decision as no longer true", "mark a decision as no longer true")
	if !ok {
		return
	}
	id, err := decisions.ParseID(r.PostFormValue("id"))
	if err != nil {
		answerDecision(s, w, r, repo, decisionCode(err), "", "", decisionProblem(err))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := s.StrikeDecision(ctx, repo, id, who.Login); err != nil {
		answerDecision(s, w, r, repo, decisionCode(err), "", "", decisionProblem(err))
		return
	}
	s.decisionEvent(repo, who.Login, decisionStruckName+": decision "+strconv.FormatInt(id, 10))
	answerDecision(s, w, r, repo, http.StatusOK, "struck", "the decision is no longer true. Agents stop getting it. It stays in the list for the record", "")
}

// decisionPerson is the person who may record or strike on r: signed in
// with GitHub, with write access asked fresh, on the pages only (never an
// access key). When there is none it has answered, and ok is false.
func (s *Server) decisionPerson(w http.ResponseWriter, r *http.Request, doing, do string) (repo string, who access.Who, ok bool) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Only a person on Mergepace's pages can record or strike a decision: access keys, the server-wide access key and the connector can't. Open the repository's Knowledge page and use it there.", http.StatusForbidden)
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
	asked, _ := questionsOf(s).Asked(ctx, repo)
	return questionIssues(asked)
}

// decisionQuestionsKept is decisionQuestions from the last read; known is
// false when there was none.
func decisionQuestionsKept(s *Server, repo string) (out []decisionQuestion, known bool) {
	if s.Router == nil {
		return nil, true
	}
	asked, unread := questionsOf(s).AskedKept(repo)
	return questionIssues(asked), !unread
}

func questionIssues(asked []route.Question) []decisionQuestion {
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
	case errors.Is(err, decisions.ErrEmpty), errors.Is(err, decisions.ErrTooLong), errors.Is(err, decisions.ErrSecret), errors.Is(err, ErrDecisionsNeedDatabase), errors.Is(err, ErrDecisionNotFound), errors.Is(err, ErrSuggestionGone), errors.Is(err, decisions.ErrUnknownID):
		return err.Error()
	}
	return "Couldn't save the decision. Nothing changed. Try again in 1 minute."
}

func decisionCode(err error) int {
	switch {
	case errors.Is(err, decisions.ErrUnknownID):
		return http.StatusBadRequest
	case errors.Is(err, decisions.ErrEmpty), errors.Is(err, decisions.ErrTooLong), errors.Is(err, decisions.ErrSecret):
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
	return "Only people with write access to " + repo + " can record a decision or mark one as no longer true."
}

// decisionsPanel fills the decisions' panel: the form for someone with write
// access, the comments waiting to be confirmed, and what was recorded.
func decisionsPanel(ctx context.Context, s *Server, r *http.Request, repo string, d knowledge.Desk, p *ui.Panel) {
	who, signedIn := s.allowWho(r)
	d.May = false
	if signedIn {
		d.May, _ = s.accessCheck().Shown(ctx, who, access.Work, access.Repo(repo))
	}
	p.Locked = ""
	if !d.May {
		p.Locked = s.decisionsWho(r, repo, signedIn)
	}
	switch q := r.URL.Query(); q.Get("done") {
	case "recorded":
		p.Note = "Decision recorded. Agents read it the next time they start."
	case "struck":
		p.Note = "Marked as no longer true. Agents stop getting it. It stays in the list for the record."
	case "dismissed":
		p.Note = "Suggestion dismissed. Nothing was recorded."
	case "moved":
		p.Note = "Decision moved. Agents of each repository in the workspace read it the next time they start."
	case "movedback":
		p.Note = "Decision moved back. Only this repository's agents get it now."
	case "answer":
		p.Note = s.answerDoneNotice(repo, q).Text
	}
	var ask []knowledge.Question
	open := map[int]bool{}
	if d.May {
		asked, known := decisionQuestionsKept(s, repo)
		if panelWaits(r) {
			qctx, cancel := context.WithTimeout(ctx, pageWait(knowledgeAskWait))
			asked = s.decisionQuestions(qctx, repo)
			cancel()
		} else if !known {
			defer panelLive(s, r, repoPath(repo)+"/panel/dec", p)
		}
		for _, q := range asked {
			ask, open[q.Number] = append(ask, knowledge.Question{Number: q.Number, Text: q.Line}), true
		}
	}
	if d.May && d.Scope.Workspace == "" {
		// "Who gets it?" for someone with write access who isn't the
		// repository's admin: what they may do, or who to ask.
		d.Scope, _ = repoScope(ctx, s, r, repo)
	}
	var recorded []uiRow
	list, err := s.RepoDecisions(ctx, repo, decisionsShown)
	if err != nil && p.Problem == "" {
		p.Problem = sentenceOf(decisionProblem(err))
	}
	for _, x := range list {
		recorded = append(recorded, decisionRow(decisionsPath(repo)+"/strike", x, d.May, decisionMove(d.Scope, repo, x, false)))
	}
	d.Decisions(p, decisionSuggestionRows(ctx, s, repo, d.May, open), recorded, ask, len(list) >= decisionsShown)
	if err != nil {
		p.Cost = ""
	}
	if errors.Is(err, ErrDecisionsNeedDatabase) { // nothing can be recorded here
		p.Fields, p.Save = nil, nil
	}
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
// it answers, and Strike (posted to strike) while it stands, after also
// (Give it to everyone in a workspace, when not nil). A workspace's
// decision moved from a repository keeps that repository's issue for its
// Undo, but doesn't show it: the number means nothing in the others.
func decisionRow(strike string, d decisions.Decision, canWrite bool, also *uiAction) uiRow {
	line := cells(cellText(d.Who+" · "), when(d.When))
	if d.Issue > 0 && d.Workspace == "" {
		line += cellText(fmt.Sprintf(" · answers #%d", d.Issue))
	}
	row := uiRow{Title: shownDecision(d.Text), LineHTML: template.HTML(line), ID: "decision-" + strconv.FormatInt(d.ID, 10)}
	if d.Struck != nil {
		row.Pill = &uiPill{Text: d.Label()}
		return row
	}
	if canWrite {
		row.Action = &uiAction{Label: "No longer true", Post: strike, Danger: true, Target: "#panel",
			Fields: []uiField{{Name: "id", Value: strconv.FormatInt(d.ID, 10)}}, Aria: "Mark this decision as no longer true"}
		if also != nil {
			row.Also = []*uiAction{also}
		}
	}
	return row
}

// Decisions for a whole workspace (#1547; docs/design/knowledge/README.md,
// "Decisions for a workspace"): recorded once on the workspace's Knowledge
// page, kept by the workspace's ID (store.DB.SaveDecision with Workspace),
// and given to the agents of each of its repositories beside the
// repository's own, marked with where they come from. On a public
// repository only callers with write access get them, as for the
// workspace's rules (aboveShown).

// workspaceDecisionStore is the part of the launcher store that keeps a
// workspace's decisions (store.DB).
// It holds decisions.WorkspaceStore's methods, spelled out.
type workspaceDecisionStore interface {
	SaveDecision(ctx context.Context, d decisions.Decision) (decisions.Decision, error)
	StrikeWorkspaceDecision(ctx context.Context, ws string, id int64, who string, when time.Time) (bool, error)
	WorkspaceDecisions(ctx context.Context, ws string, limit int) ([]decisions.Decision, error)
	AccountWorkspaceDecisions(ctx context.Context, host, ownerID string, limit int) (name string, list []decisions.Decision, err error)
}

// workspaceDecisionStoreOf is s's workspaceDecisionStore, or
// ErrDecisionsNeedDatabase when it has none.
func workspaceDecisionStoreOf(s *Server) (workspaceDecisionStore, error) {
	if ds, ok := s.Launch.Store.(workspaceDecisionStore); ok {
		return ds, nil
	}
	return nil, ErrDecisionsNeedDatabase
}

// workspaceDecisionsFor is what the agents of repo get of its workspace's
// decisions: the workspace it is in now, through its code account as the
// settings at levels saved it, and the decisions that hold there (from
// says so). None without a database or levels, while repo is in no
// workspace, when the code host no longer names the saved owner (as for
// the workspace's rules, levelsOwnerStill), when they can't be read, and on
// a repository that isn't private for a caller without write access there
// (aboveShown). Everything in doubt gives none: the run goes on with the
// repository's own.
func workspaceDecisionsFor(ctx context.Context, s *Server, repo string) (from string, list []decisions.Decision) {
	ds, err := workspaceDecisionStoreOf(s)
	if err != nil || !s.levelsOn(ctx) {
		return "", nil
	}
	rid := s.readRepoID(ctx, repo)
	sr, err := s.levelsRepo(ctx, repo, rid)
	if err != nil || sr.Host == "" || sr.OwnerID == "" {
		return "", nil
	}
	var name string
	list, err = standingDecisions(func(limit int) ([]decisions.Decision, error) {
		var l []decisions.Decision
		var err error
		name, l, err = ds.AccountWorkspaceDecisions(ctx, sr.Host, sr.OwnerID, limit)
		return l, err
	})
	if err != nil {
		s.Log.Warn("an agent's answer: reading the workspace's decisions", "repo", repo, "err", err)
		return "", nil
	}
	if decisions.Standing(list) == 0 {
		return "", nil // nothing to give: no further check is needed
	}
	if _, still := s.levelsOwnerStill(ctx, repo, rid, s.repoOwnerOnce(ctx, repo)); !still {
		return "", nil
	}
	if !aboveShown(ctx, s, repo) {
		return "", nil
	}
	return decisions.From(name), list
}

// workspaceDecisionsPath is where a workspace's decisions are recorded and
// struck: /w/{slug}/decisions (its GET lists its repositories' decisions).
const workspaceDecisionsPath = "/w/{owner}/" + orgTabDecisions

// workspaceDecisionsRoutes adds Record it and Strike for a workspace's
// decisions to top, the server's own routes: each goes through the
// workspace's address first (workspaceAddress), as every /w/ page does,
// so /w/{slug}/decisions reaches the workspace's code account.
func workspaceDecisionsRoutes(s *Server, top *http.ServeMux) {
	at := http.NewServeMux()
	at.Handle("POST "+workspaceDecisionsPath, s.settingsUI(workspaceDecisionPost(s, false)))
	at.Handle("POST "+workspaceDecisionsPath+"/strike", s.settingsUI(workspaceDecisionPost(s, true)))
	top.Handle("POST "+workspaceDecisionsPath, s.workspaceAddress(at))
	top.Handle("POST "+workspaceDecisionsPath+"/strike", s.workspaceAddress(at))
}

// workspaceDecisionPost is POST /w/{owner}/decisions (Record it) and, with
// strike, POST /w/{owner}/decisions/strike (Strike): a decision for the
// whole workspace. Only a person on the pages who may change the
// workspace's rules may, as for its house rules (houseRulesRefusal, asked
// again here whatever the page showed: an Admin given in Mergepace, who may
// only make things stricter, may not); access keys and the connector
// never. The answer is the workspace's Knowledge page, saying what was
// done or why nothing was.
func workspaceDecisionPost(s *Server, strike bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "Only a person on Mergepace's pages can record or strike a decision: access keys, the server-wide access key and the connector can't. Open the workspace's Knowledge page and use it there.", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
			return
		}
		sp := levelSpot{owner: s.ownerSeen(r, r.PathValue("owner"))}
		if sp.owner == "" {
			s.notFound(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
		defer cancel()
		ws, code, problem := workspaceDecisionPlace(ctx, s, r, sp, strike)
		if code == http.StatusNotFound {
			s.notFound(w, r)
			return
		}
		res := levelResult{Problem: problem}
		if problem == "" {
			code, res = workspaceDecisionDo(ctx, s, r, ws, strike)
		}
		answerWorkspaceDecision(s, w, r, sp, code, res)
	}
}

// workspaceDecisionDo records or, with strike, strikes what r sent for the
// workspace ws, by the person signed in on r.
func workspaceDecisionDo(ctx context.Context, s *Server, r *http.Request, ws string, strike bool) (int, levelResult) {
	login, _ := s.userID(r)
	who := pagePauseBy(login)
	ds, err := workspaceDecisionStoreOf(s)
	saved := "Decision recorded for everyone in this workspace. Agents of each repository read it the next time they start."
	if strike {
		saved = "Marked as no longer true. Agents stop getting it. It stays in the list for the record."
	}
	switch {
	case err != nil:
	case strike:
		err = decisions.StrikeForWorkspace(ctx, ds, ws, r.PostFormValue("id"), who, s.Now())
	default:
		_, err = decisions.RecordForWorkspace(ctx, ds, ws, r.PostFormValue("text"), who, s.Now())
	}
	if err = noDatabase(err); err != nil {
		return decisionCode(err), levelResult{Problem: decisionProblem(err)}
	}
	return http.StatusOK, levelResult{Saved: saved}
}

// wsDecisionsID is the Decisions row and panel on a workspace's Knowledge
// page, under For everyone (internal/featurelist).
const wsDecisionsID = "wsdec"

// wsDecisionsShown is the most of a workspace's decisions its panel lists.
const wsDecisionsShown = decisionsShown

// answerWorkspaceDecision answers a press in the Decisions panel: pressed in
// the panel, the panel as it is now; without script, the page with the
// panel open. Either says what was done or why nothing was.
func answerWorkspaceDecision(s *Server, w http.ResponseWriter, r *http.Request, sp levelSpot, code int, res levelResult) {
	result := wsDecisionsResult(r, res)
	r = r.WithContext(context.WithValue(r.Context(), panelResultKey{}, result))
	if code == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "60")
	}
	if !isHX(r) {
		s.renderLevel(w, r, sp, orgTabKnowledge, code, nil, wsDecisionsID)
		return
	}
	f, ok := featurelist.ByID(wsDecisionsID)
	if !ok {
		http.Error(w, "Mergepace can't show the Decisions panel. Reload the page.", http.StatusInternalServerError)
		return
	}
	p := buildPanel(s, r, panelSpot{owner: sp.owner, base: sp.base()}, f, result)
	s.renderHX(w, r, "repo", "mp-panel", p)
}

// wsDecisionsResult is what a press on r did, for the Decisions panel: what
// was typed stays in the form when it was refused.
func wsDecisionsResult(r *http.Request, res levelResult) panels.Result {
	out := panels.Result{Saved: res.Saved, Problem: res.Problem}
	if res.Problem != "" {
		out.Posted = r.PostForm
	}
	return out
}

// workspaceDecisions is the workspace of v's decisions, newest first, struck
// ones included; an error when they can't be read, none while the account
// is in no workspace.
func workspaceDecisions(ctx context.Context, s *Server, v *levelPage) ([]decisions.Decision, error) {
	if v.at.mo == nil {
		return nil, nil
	}
	ds, err := workspaceDecisionStoreOf(s)
	if err != nil {
		return nil, err
	}
	list, err := ds.WorkspaceDecisions(ctx, v.at.mo.org.ID, wsDecisionsShown)
	return list, noDatabase(err)
}

// workspaceDecisionCounter is a workspaceDecisionStore that counts the
// decisions that stand in the database (store.DB), so struck ones never hide
// standing ones behind the page's list limit.
type workspaceDecisionCounter interface {
	CountWorkspaceDecisions(ctx context.Context, ws string) (int, error)
}

// workspaceDecisionsCount is the Decisions row's value: how many stand,
// counted in the store, not in the listed newest ones, where many struck
// decisions would push standing ones out of the list.
func workspaceDecisionsCount(ctx context.Context, s *Server, v *levelPage) string {
	var n int
	if ds, err := workspaceDecisionStoreOf(s); v.at.mo != nil && err == nil {
		if c, ok := ds.(workspaceDecisionCounter); ok {
			if n, err = c.CountWorkspaceDecisions(ctx, v.at.mo.org.ID); err != nil {
				return ""
			}
			return decisionsCountWords(n)
		}
	}
	list, err := workspaceDecisions(ctx, s, v)
	if err != nil {
		return ""
	}
	return decisionsCountWords(decisions.Standing(list))
}

func decisionsCountWords(n int) string {
	if n == 0 {
		return "None yet"
	}
	return plural(n, "decision", "decisions")
}

// workspaceDecisionsPanel is the Decisions panel on a workspace's Knowledge
// page: "What was decided?" and Record it for the people who may change the
// workspace's rules (asked again when they press it), then the decisions
// recorded for the workspace, each with Strike while it stands. A sentence
// typed in "What should agents know?" and said to be a decision
// (workspaceKnowledgeAdd) comes filled in; nothing is saved until Record it.
func workspaceDecisionsPanel(ctx context.Context, s *Server, r *http.Request, v *levelPage, p *ui.Panel) {
	c, base := v.at.c, v.at.sp.base()
	d := knowledge.Desk{Base: base, May: v.CanEdit && c != nil && !c.grant}
	if res, ok := r.Context().Value(panelResultKey{}).(panels.Result); ok {
		d.Posted = res.Posted
	}
	if d.Posted == nil {
		d.Posted = knowledgeTyped(r.URL.Query(), "dec")
	}
	switch {
	case v.at.mo == nil:
		d.May = false
		p.Locked = "This account is in no workspace yet, so there is nowhere to record one. Record it on a repository's Knowledge page instead."
	case !d.May && c != nil && c.grant:
		p.Locked = "Only " + codeHostRoleWho(c) + " can record or strike these."
	case !d.May:
		p.Locked = "Only the admins of " + v.Place + " can record or strike these."
	}
	list, err := workspaceDecisions(ctx, s, v)
	if err != nil && p.Problem == "" {
		p.Problem = sentenceOf(decisionProblem(err))
	}
	var recorded []uiRow
	for _, x := range list {
		recorded = append(recorded, decisionRow(base+"/"+orgTabDecisions+"/strike", x, d.May, nil))
	}
	d.Decisions(p, nil, recorded, nil, len(list) >= wsDecisionsShown)
	if err != nil {
		p.Cost = ""
	}
	if errors.Is(err, ErrDecisionsNeedDatabase) { // nothing can be recorded here
		p.Fields, p.Save = nil, nil
	}
}

// workspaceDecisionPlace is the ID of the workspace at sp when the person
// on r may record or strike its decisions; else the code and the problem
// to show (http.StatusNotFound: there is no such page for them).
func workspaceDecisionPlace(ctx context.Context, s *Server, r *http.Request, sp levelSpot, strike bool) (ws string, code int, problem string) {
	doing := "Nothing was recorded"
	if strike {
		doing = "Nothing was struck"
	}
	c, _, state, missing := s.readLevelPageCall(ctx, r, sp)
	switch {
	case missing:
		return "", http.StatusNotFound, "no such workspace"
	case state != nil:
		return "", http.StatusServiceUnavailable, doing + ": " + state.Text
	}
	if code, why := houseRulesRefusal(ctx, s, r, c, "recording decisions for"); code != 0 {
		return "", code, doing + why
	}
	mo := s.levelWorkspaceOf(ctx, c)
	if mo == nil {
		return "", http.StatusServiceUnavailable, doing + ". Mergepace can't tell just now which workspace this account is in. Try again in a minute."
	}
	return mo.org.ID, 0, ""
}

// Moving one of a repository's decisions to everyone in its workspace
// (#1752; docs/design/knowledge/README.md, "Who gets it?"): one save
// (store.DB.MoveDecision), with one Undo that moves it back. It keeps its
// words, its issue, who recorded it and when; who moved it is in the
// history (Decision moved). Only a person with write access to the
// repository who may change the workspace's rules may, both asked again,
// fresh, at the save: in doubt, nothing moves.

// decisionMovePath is where a move, and its Undo, posts.
func decisionMovePath(repo string) string { return decisionsPath(repo) + "/move" }

// decisionMove is the press that moves d from repo to everyone in sc's
// workspace, or back when back; nil when the person may not or d is
// struck or already a workspace's.
func decisionMove(sc knowledge.Scope, repo string, d decisions.Decision, back bool) *uiAction {
	if d.Struck != nil || (d.Workspace != "") != back {
		return nil
	}
	fields := []uiField{{Name: "id", Value: strconv.FormatInt(d.ID, 10)}}
	if back {
		fields = append(fields, uiField{Name: knowledge.MoveBack, Value: "1"})
	}
	return sc.Move("this decision", decisionMovePath(repo), fields...)
}

// decisionMoveStore is the part of the launcher store that moves
// decisions (store.DB): decisions.Mover's method, spelled out.
type decisionMoveStore interface {
	MoveDecision(ctx context.Context, m decisions.Move) (decisions.Decision, error)
}

// decisionMover is the store that moves decisions (store.DB), or
// ErrDecisionsNeedDatabase.
func decisionMover(s *Server) (decisions.Mover, error) {
	if m, ok := s.Launch.Store.(decisionMoveStore); ok {
		return m, nil
	}
	return nil, ErrDecisionsNeedDatabase
}

// moveDecisionPage is POST /r/{owner}/{name}/decisions/move: "Give it to
// everyone in <workspace>" on one of the repository's decisions and, with
// back, its Undo.
func (s *Server) moveDecisionPage(w http.ResponseWriter, r *http.Request) {
	repo, who, ok := s.decisionPerson(w, r, "Moving a decision", "move a decision")
	if !ok {
		return
	}
	back := r.PostFormValue(knowledge.MoveBack) != ""
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	problem := func(code int, msg string) {
		if code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		answerDecision(s, w, r, repo, code, "", "", msg)
	}
	c, sc, code, why := forAllTarget(ctx, s, r, repo, "Nothing was moved")
	if c == nil {
		problem(code, why)
		return
	}
	mo := s.levelWorkspaceOf(ctx, c)
	if mo == nil || mo.org.ID == "" {
		problem(http.StatusServiceUnavailable, "Nothing was moved: Mergepace can't tell just now which workspace "+repo+" is in. Try again in a minute.")
		return
	}
	mv, err := decisionMover(s)
	var d decisions.Decision
	if err == nil {
		d, err = decisions.MoveForWorkspace(ctx, mv, repo, mo.org.ID, r.PostFormValue("id"), back, s.Now())
	}
	if err != nil {
		problem(moveDecisionFailed(s, repo, sc, back, err))
		return
	}
	where := "everyone in " + sc.Workspace
	summary := "Moved the decision to " + where + "."
	if back {
		summary = "Moved the decision back here from " + where + "."
	}
	to := " (to " + where + ")"
	if back {
		to = " (back to " + repo + " from " + where + ")"
	}
	s.decisionEvent(repo, who.Login, decisionMovedName+": "+decisionWords(d)+to)
	if !isHX(r) {
		done := "moved"
		if back {
			done = "movedback"
		}
		http.Redirect(w, r, decisionsAt(repo)+"&done="+done, http.StatusSeeOther)
		return
	}
	res := panels.Result{Saved: "moved", Did: summary + " Agents read it the next time they start."}
	if undo := decisionMove(sc, repo, d, !back); undo != nil {
		res.UndoBy = &ui.Action{Post: undo.Post, Fields: undo.Fields}
	}
	answerKnowledge(s, w, r, repo, "dec", http.StatusOK, res)
}

// moveDecisionFailed is the code and the words of a move that failed with
// err, each saying what to do next.
func moveDecisionFailed(s *Server, repo string, sc knowledge.Scope, back bool, err error) (int, string) {
	to := "Everyone in " + sc.Workspace
	if back {
		to = repo
	}
	switch {
	case errors.Is(err, decisions.ErrUnknownID), errors.Is(err, decisions.ErrNoPlace):
		return http.StatusBadRequest, "Nothing was moved: Mergepace didn't know which decision. Reload the page and try again."
	case errors.Is(err, decisions.ErrGone):
		return http.StatusConflict, "Nothing was moved: that decision was marked no longer true or moved since you opened this. Close this to see the list as it is now."
	case errors.Is(err, decisions.ErrFull):
		return http.StatusConflict, "Nothing was moved: " + to + " already has " + wording.Thousands(decisions.MaxPerRepo) + " decisions, the most that is kept. Mark one there as no longer true, then try again."
	case errors.Is(noDatabase(err), ErrDecisionsNeedDatabase):
		return http.StatusServiceUnavailable, ErrDecisionsNeedDatabase.Error()
	}
	s.Log.Warn("decisions: couldn't move", "repo", repo, "err", err)
	return http.StatusServiceUnavailable, "Nothing was moved. Mergepace couldn't save it just now: try again in a minute."
}
