package web

import (
	"context"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/why"
)

// The pages of a pull request and a task: since #192 both are the task
// page (taskpage.go; docs/design/app, "Screens" › Task page), which shows
// what Mergepace decided in plain words (the why package; #1024, trust
// design §6), where it is now and the one action needed. Both are open to
// whoever may open the repository's Today page (pathRepo).
//
//   - GET /r/{owner}/{name}/pr/{n}
//   - GET /r/{owner}/{name}/task/{id}
//   - GET /r/{owner}/{name}/task/{id}/held: the held part, loaded behind
//     the page, since it reads the task's text from the code host
//   - POST /r/{owner}/{name}/task/{id}: Accept on a task held as edited
//     after it was labelled (whyAccept below; #5320, trust design §7)

// WhyStore reads the saved events a task page is made from (*store.DB is
// one). Nil without a database: the pages then say so.
type WhyStore interface {
	WhyEventsForPR(ctx context.Context, repo string, pr int, now time.Time) ([]events.Event, error)
	WhyEventsForTask(ctx context.Context, repo, task string, now time.Time) ([]events.Event, error)
}

// whyReadWait bounds one read of a page's events.
const whyReadWait = 10 * time.Second

// whyTaskMax is the longest task reference a page takes.
const whyTaskMax = 200

// whyView is the task page (taskpage.go).
type whyView struct {
	Repo string
	// Task and PR are what the page is about (either may be empty or 0
	// when no saved event links them); Self is the page's own address.
	Task string
	PR   int
	Self string
	// AgentChecks are the checks its agent reported; nil for none.
	AgentChecks *agentChecksView
	// MustRead are the lines of what its agent read (mustReadOn).
	MustRead []string
	// Title is the task's or pull request's title (the tab's name in the
	// repository head); Kicker the line above it ("Task #41 · Pull
	// request #7").
	Title, Kicker string
	Head          ui.PageHead
	Pill          *ui.Pill
	Follow        *ui.Action
	Back          *ui.Action
	// Updated is the cards' age; Loading: no cards are saved yet, so the
	// page says "Reading…" and asks again.
	Updated string
	Loading bool
	// Unknown: a finished read found nothing about this number, in the
	// history or on the board. The page still shows, with a 404.
	Unknown bool
	Steps   ui.StepTrack
	Action  *taskAction
	// UndoLater says Undo this merge comes once merged.
	UndoLater string
	// Status says why the history can't be shown (no database, a read
	// that failed, nothing saved).
	Status *uiStatus
	Story  ui.Timeline
	// Facts, HostLink and Log are the "For engineers" fold: the files,
	// folder held and checks, the code host's page, and the raw log with
	// exact times.
	Facts []taskFact
	// Work is the work itself: when it is done, its files and where it comes
	// from; nil when Mergepace keeps nothing of it.
	Work     *taskWork
	HostLink *ui.Action
	Log      []uiRow
	// Held is a task's hold for an edit after it was labelled, with its
	// Accept; nil when the task isn't held. HeldPart is where the page
	// loads it from; TaskHref is the task's page, where Accept posts.
	Held     *whyHeld
	HeldPart string
	TaskHref string
	// Errors is what an error task shows: first seen, how often, the
	// helper's notes and the result after the deploy (nil for others).
	Errors *stats.ErrorTask
	// StartNow is Start now on a task that waits for another's fix
	// (taskpage.go); nil when there is nothing to show.
	StartNow *whyStart
	// Stop is Stop this run, for a run Mergepace started that works on it now,
	// where the viewer may stop one; Stopped says the last press did.
	Stop    *taskStop
	Stopped string
	// Quiet says its run's computer went quiet and when its task is given
	// back (route.TaskQuietLine, #1861); "" when it isn't quiet.
	Quiet string
	// InPanel: it is drawn in the side panel.
	InPanel bool
	// Attached is the one line naming the files attached to the task
	// (attachedRow, taskpage.go); nil when none are saved.
	Attached *uiRow
}

func (s *Server) whyRoutes(mux *http.ServeMux) {
	mux.Handle("GET /r/{owner}/{name}/pr/{n}", s.ui(s.whyPR))
	mux.Handle("GET /r/{owner}/{name}/task/{id}", s.ui(s.whyTask))
	mux.Handle("GET /r/{owner}/{name}/task/{id}/held", s.ui(s.whyHeldPart))
	mux.Handle("POST /r/{owner}/{name}/task/{id}", s.ui(s.whyAccept))
}

// whyPRPath and whyTaskPath are the pages' addresses, for links to them.
func whyPRPath(repo string, pr int) string { return "/r/" + repo + "/pr/" + strconv.Itoa(pr) }
func whyTaskPath(repo, task string) string { return "/r/" + repo + "/task/" + url.PathEscape(task) }

func (s *Server) whyPR(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n <= 0 {
		s.notFound(w, r)
		return
	}
	v := s.taskPageFor(r.Context(), r, repo, "", n)
	if inPanel(r) {
		showTaskPanel(s, w, r, v)
		return
	}
	code := http.StatusOK
	if v.Unknown {
		code = http.StatusNotFound
	}
	s.renderWhyCode(w, r, repo, v, code)
}

func (s *Server) whyTask(w http.ResponseWriter, r *http.Request) {
	repo, id, ok := s.whyTaskTarget(w, r)
	if !ok {
		return
	}
	v := s.taskPageFor(r.Context(), r, repo, id, 0)
	if inPanel(r) {
		showTaskPanel(s, w, r, v)
		return
	}
	code := http.StatusOK
	if v.Unknown {
		code = http.StatusNotFound
	}
	s.renderWhyCode(w, r, repo, v, code)
}

// The same view in a side panel (docs/design/lean, rule 3): on Today, Work,
// the Report and Needs you a link to a task or a pull request opens its panel
// (app.js asks the page's own address for it, as htmx, into #panel), and the
// page's address names it: ?open=owner/name/pr/7 or owner/name/task/#41.
// Without script, and from anywhere else, the link is the full page.

// tasksOpenOn says whether links to tasks open a panel on the page at path.
func tasksOpenOn(path string) bool {
	if path == needsPath {
		return true
	}
	rest, ok := strings.CutPrefix(path, "/r/")
	parts := strings.Split(rest, "/")
	return ok && len(parts) == 3 && (parts[2] == "today" || parts[2] == "tasks" || parts[2] == "report")
}

// taskAt reads the address of a task's or a pull request's page: only one
// this server makes itself (whyPRPath, whyTaskPath).
func taskAt(path string) (repo, task string, pr int, ok bool) {
	rest, ok := strings.CutPrefix(path, "/r/")
	parts := strings.SplitN(rest, "/", 4)
	if !ok || len(parts) != 4 || !validRepo(parts[0]+"/"+parts[1]) {
		return "", "", 0, false
	}
	repo = parts[0] + "/" + parts[1]
	switch parts[2] {
	case "pr":
		n, err := strconv.Atoi(parts[3])
		return repo, "", n, err == nil && n > 0 && strconv.Itoa(n) == parts[3]
	case "task":
		id, err := url.PathUnescape(parts[3])
		return repo, id, 0, err == nil && validTaskID(id)
	}
	return "", "", 0, false
}

// addressedTask is the panel of the task or pull request that ?open= names,
// on a page whose links open them; nil for anything else, or for a repository
// that isn't the page's, or isn't in the list the page read (Needs you).
func addressedTask(s *Server, r *http.Request, d pageData, open string) *ui.Panel {
	if r.Method != http.MethodGet || d.Error != "" || d.Checking != "" || !tasksOpenOn(r.URL.Path) || strings.Count(open, "/") < 3 {
		return nil
	}
	parts := strings.SplitN(open, "/", 4)
	self := "/r/" + strings.Join(parts[:3], "/") + "/" + url.PathEscape(parts[3])
	repo, task, pr, ok := taskAt(self)
	if !ok || (d.Repo != "" && !strings.EqualFold(repo, d.Repo)) || (d.Repo == "" && (d.Notes == nil || !containsFold(d.Notes.Mine, repo))) {
		return nil
	}
	at := r.Clone(r.Context())
	at.URL = &url.URL{Path: self} // the page's own query says nothing of the task
	v := s.taskPageFor(r.Context(), at, repo, task, pr)
	if v.Unknown {
		return nil
	}
	q := r.URL.Query()
	q.Del("open")
	closed := r.URL.Path
	if len(q) > 0 {
		closed += "?" + q.Encode()
	}
	return taskPanel(s, v, closed, taskPress{})
}

// taskPanel is v as a panel: closed is the page without it, press
// what a press did.
func taskPanel(s *Server, v *whyView, closed string, press taskPress) *ui.Panel {
	at := "/pr/" + strconv.Itoa(v.PR)
	if v.Task != "" {
		at = "/task/" + v.Task
	}
	v.toPanel()
	p := &ui.Panel{ID: "task", At: v.Repo + at, Self: v.Self, Title: v.Title, About: v.Head.Line, Note: press.note, Problem: press.problem,
		Close: &ui.Action{Label: "Close", Href: closed}}
	body, err := s.partial("task", "taskpanel", v)
	if err != nil {
		s.Log.Error("drawing a task's panel", "repo", v.Repo, "task", v.Task, "pr", v.PR, "err", err)
		p.Problem = "Mergepace can't show this just now. Try again in a minute."
	}
	p.Body = body
	return p
}

// toPanel makes what v's page answers with a whole page answer in the panel:
// every press posts with the way back that names the task (taskPanelAnswers),
// and a question the page asks at its own address is asked there.
func (v *whyView) toPanel() {
	in := func(a *ui.Action) {
		if a == nil {
			return
		}
		switch {
		case a.Post != "":
			a.Plain, a.Target, a.Swap = false, "#panel", "outerHTML"
			if !slices.ContainsFunc(a.Fields, func(f ui.Field) bool { return f.Name == taskBackField }) {
				a.Fields = append(slices.Clone(a.Fields), ui.Field{Name: taskBackField, Value: v.Self})
			}
		case a.Href == v.Self || strings.HasPrefix(a.Href, v.Self+"?"):
			a.Get, _, _ = strings.Cut(a.Href, "#")
			a.Target, a.Swap = "#panel", "outerHTML"
		}
	}
	in(v.Follow)
	if v.Action != nil {
		for _, a := range v.Action.Buttons {
			in(a)
		}
	}
	v.InPanel = true
}

func showTaskPanel(s *Server, w http.ResponseWriter, r *http.Request, v *whyView) {
	if v.Unknown {
		s.notFound(w, r) // the link's own page says it (app.js)
		return
	}
	press, _ := r.Context().Value(taskPressKey{}).(taskPress)
	s.renderHX(w, r, "task", "mp-panel", taskPanel(s, v, repoPath(v.Repo)+"/tasks", press))
}

// taskPress is what a press in a task's panel did, for the panel shown after
// it. While the press runs it is empty: a handler whose refusal is a page of
// its own (renderUndo) then answers in words.
type taskPress struct{ note, problem string }

type taskPressKey struct{}

// taskPanelAnswers answers a press in a task's panel (its back field names
// the task). The handler runs as for a browser without script, with every
// check it makes; what it refused, or the task as it is now, then shows in
// the panel. A whole page it answers with takes the page's place.
func taskPanelAnswers(s *Server, mux http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !inPanel(r) {
			mux.ServeHTTP(w, r)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, levelPageForm)
		if err := r.ParseForm(); err != nil {
			http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
			return
		}
		self := r.PostFormValue(taskBackField)
		repo, _, _, ok := taskAt(self)
		if !ok || !strings.HasPrefix(r.URL.Path, repoPath(repo)+"/") {
			mux.ServeHTTP(w, r)
			return
		}
		plain := r.Clone(context.WithValue(r.Context(), taskPressKey{}, taskPress{}))
		plain.Header.Del("HX-Request")
		rec := &panelRecorder{page: w, header: http.Header{}}
		mux.ServeHTTP(rec, plain)
		if rec.through {
			return // a page of its own took the page's place
		}
		for _, name := range []string{"Set-Cookie", "Retry-After"} {
			for _, x := range rec.header.Values(name) {
				w.Header().Add(name, x)
			}
		}
		note, problem, query := "", "", ""
		switch to, err := url.Parse(rec.header.Get("Location")); {
		case rec.code < 300 || rec.code >= 400 || err != nil:
			problem = rec.refusal("Open the task's own page and try again.")
		case to.Host != "" || !strings.HasPrefix(to.Path+"/", repoPath(repo)+"/"): // a way on, such as signing in
			w.Header().Set("HX-Redirect", to.String())
			w.WriteHeader(http.StatusOK)
			return
		default:
			query = to.RawQuery
			note = s.taskPressed(repo, strings.TrimPrefix(r.URL.Path, repoPath(repo)), r.PostForm, to.Query())
		}
		// Asked again as the page's GET, so the person's access is too.
		again := r.Clone(context.WithValue(r.Context(), taskPressKey{}, taskPress{note, problem}))
		again.Method, again.Body, again.ContentLength = http.MethodGet, http.NoBody, 0
		again.Form, again.PostForm = nil, nil
		again.URL, _ = url.Parse(self) // taskAt read it
		again.URL.RawQuery, again.RequestURI = query, self
		mux.ServeHTTP(w, again)
	})
}

// taskPressed is what the press at path (after the repository's address) did,
// in words. The kept cards show it at once, as after a press on Today, and
// are read again behind it.
func (s *Server) taskPressed(repo, path string, form, answer url.Values) string {
	ref := strings.TrimSpace(form.Get("task"))
	change, note := noCardChange, ""
	switch path {
	case "/tasks/allow":
		change, note = allowedCards(ref), "Allowed. An agent gets it in its turn."
	case "/tasks/hand-out-again":
		change, note = handedOutCards(ref), "Handed out again. An agent gets it in its turn."
	case answerPath:
		if answer.Get("answered") != "1" {
			return "" // the question's own note says what is left to do
		}
		change, note = answeredCards(form.Get("ref")), taskSent
	case "/agents/stop-run":
		note = stoppedNotice
	case "/follow":
		return "You follow it: you are told on each change."
	case "/unfollow":
		return "You no longer follow it."
	default:
		return ""
	}
	s.liveEdit(repo, change)
	if !s.liveStale(repo) {
		s.changes.notify(repo)
	}
	return note
}

// whyHeldPart is GET /r/{owner}/{name}/task/{id}/held: the held part
// alone, empty when the task isn't held.
func (s *Server) whyHeldPart(w http.ResponseWriter, r *http.Request) {
	repo, id, ok := s.whyTaskTarget(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	v := &whyView{Repo: repo, Task: id, TaskHref: whyTaskPath(repo, id), Held: s.taskHold(r.Context(), r, repo, id)}
	s.render(w, "task", "taskheld", s.page(r, pageData{Repo: repo, Tab: tabTasks, Why: v}))
}

// whyTaskTarget reads the repository and the task from the address; false
// when it has answered (not found, or not yours to open).
func (s *Server) whyTaskTarget(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return "", "", false
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if !validTaskID(id) {
		s.notFound(w, r)
		return "", "", false
	}
	return repo, id, true
}

// whyLine is a line's reason and its time (or its first and last times
// when the same thing was seen again and again), every piece escaped.
func whyLine(l why.Line) template.HTML {
	out := template.HTML(template.HTMLEscapeString(l.Reason))
	if out != "" {
		out += " "
	}
	out += when(l.At)
	if !l.Until.IsZero() && !l.Until.Equal(l.At) {
		out += " to " + when(l.Until)
	}
	return out
}

func (s *Server) renderWhy(w http.ResponseWriter, r *http.Request, repo string, v *whyView) {
	s.renderWhyCode(w, r, repo, v, http.StatusOK)
}

// renderWhyCode is renderWhy answering with code; over htmx (Accept) only
// the held part, swapped in place.
func (s *Server) renderWhyCode(w http.ResponseWriter, r *http.Request, repo string, v *whyView, code int) {
	s.rememberRepo(w, r, repo)
	w.Header().Set("Cache-Control", "no-store")
	if isHX(r) && r.Header.Get("HX-Target") == "task-error" { // Start now
		s.renderHX(w, r, "task", "taskerror", v)
		return
	}
	d := s.page(r, pageData{Title: v.Title + " in " + repo, Repo: repo, Tab: tabTasks, Why: v})
	if s.renderHX(w, r, "task", "taskheld", d) {
		return
	}
	if code != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(code)
	}
	s.render(w, "task", "layout.html", d)
}

// Accept on a task's "why" page (#5320; trust design §7): a task whose
// text was edited after it was labelled, by someone without write access
// or who can't be identified, isn't handed out (route's
// editedafterlabel.go). Its page says who edited it, shows its text as it
// is now, marked as outside text, and gives a person with write access,
// signed in with GitHub and asked fresh, one Accept button. Accept saves
// that text as approved, under their login (the same save as a maintainer
// labelling it), records task_accepted for the timeline and the audit log,
// and answers on the same page with the task released. The button posts
// the hash of the text shown, and the text is read again on the press: a
// text that changed in between is shown again, never accepted unseen.
// Without sign-in, or without write access, there is no button, and the
// line says who can accept it.

// whyHeld is a held task's part of its page.
type whyHeld struct {
	// Line is the hold in the design's words: who edited it, and what
	// releases it.
	Line string
	// Text is the task's text now, outside text: shown escaped, as is.
	// Key is its route.TextKey, posted with Accept.
	Text, Key string
	// updated is when that text last changed, the git host's clock (its
	// updated_at), zero when the answer had none: Accept saves it with
	// the approval, so the router compares the git host's times (#5503).
	updated time.Time
	// Unread: its text can't be read now, so it can't be accepted.
	Unread bool
	// CanAccept shows Accept; Who, for everyone else, says who can.
	CanAccept bool
	Who       string
	// Error is why a press changed nothing, in plain words.
	Error string
	// Accepted is the answer to a press that released the task (or found
	// it free already): no text, no button.
	Accepted string
}

// editedHeldLine is the hold's line on the task's own page.
func editedHeldLine(by string) string {
	return strings.Replace(route.EditedAfterLabelWaits(by), "on the task's page", "on this page", 1) + "."
}

// readHold reads whether task id in repo is held as edited after it was
// labelled, with its text as it is now (read from the git host, asked with
// its ETag so an unchanged one costs nothing): nil when it isn't, or when
// it isn't a git host issue Mergepace saved a text for. An error means it
// can't be told now. A held task whose text can't be read comes back
// Unread.
func (s *Server) readHold(ctx context.Context, repo, id string) (*whyHeld, error) {
	if s.Router == nil || s.Router.TaskTexts == nil || s.GitHub == nil {
		return nil, nil
	}
	num, ok := strings.CutPrefix(id, "#")
	n, err := strconv.Atoi(num)
	if !ok || err != nil || n <= 0 || "#"+strconv.Itoa(n) != id {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, whyReadWait)
	defer cancel()
	saved, err := s.Router.TaskTexts.TaskTexts(ctx, repo, []string{id})
	if err != nil {
		return nil, err
	}
	row, ok := saved[id]
	if !ok {
		return nil, nil
	}
	owner, name, _ := strings.Cut(repo, "/")
	text, updated, err := s.GitHub.IssueText(ctx, owner, name, n)
	if err != nil {
		if !row.Held {
			return nil, err
		}
		s.Log.Warn("why page: reading a held task's text", "repo", repo, "task", id, "err", err)
		return &whyHeld{Line: editedHeldLine(row.EditedBy), Unread: true}, nil
	}
	key := route.TextKey(text)
	if !row.Held && row.Approved == key {
		return nil, nil
	}
	by := ""
	if row.Held {
		by = row.EditedBy
	}
	return &whyHeld{Line: editedHeldLine(by), Text: text, Key: key, updated: updated}, nil
}

// taskHold is the held part of task id's page for the viewer on r, nil
// when the task isn't held or that can't be told now (the timeline still
// shows).
func (s *Server) taskHold(ctx context.Context, r *http.Request, repo, id string) *whyHeld {
	h, err := s.readHold(ctx, repo, id)
	if err != nil {
		s.Log.Warn("why page: reading whether a task is held", "repo", repo, "task", id, "err", err)
		return nil
	}
	if h != nil && !h.Unread {
		h.CanAccept, h.Who = s.mayAccept(ctx, r, repo)
	}
	return h
}

// mayAccept says whether the viewer on r may press Accept (signed in with
// GitHub, with write access asked fresh) and, when not, who may.
func (s *Server) mayAccept(ctx context.Context, r *http.Request, repo string) (bool, string) {
	if s.Auth == nil {
		return false, acceptNeedsSignIn
	}
	may, _, _ := s.pageAccess(ctx, r, repo, true)
	return may, acceptNeedsWriter(repo)
}

// acceptNeedsSignIn is who may accept on a server without sign-in.
const acceptNeedsSignIn = "Accept needs sign-in with GitHub, which this server doesn't use. A maintainer re-adds the task label instead."

// acceptNeedsWriter is who may accept a task in repo.
func acceptNeedsWriter(repo string) string {
	return "Only people with write access to " + repo + " can accept it. Ask someone who has it."
}

// whyAccept is POST /r/{owner}/{name}/task/{id}: Accept. Only a person on
// the pages (not an access key), signed in, with write access asked fresh
// from the git host, and only for the text the page showed.
func (s *Server) whyAccept(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Only a person on Mergepace's pages can accept a task: access keys and the connector can't. Open the task's page and press Accept there.", http.StatusForbidden)
		return
	}
	repo, id, ok := s.whyTaskTarget(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	w.Header().Set("Cache-Control", "no-store")
	if taskStartNow(s, w, r, repo, id) {
		return
	}
	ctx := r.Context()
	answer := func(h *whyHeld, code int) {
		v := s.taskPageFor(ctx, r, repo, id, 0)
		v.Held, v.HeldPart = h, ""
		s.renderWhyCode(w, r, repo, v, code)
	}
	refuse := func(msg string, code int) {
		h := s.taskHold(ctx, r, repo, id)
		if h == nil {
			h = &whyHeld{}
		}
		h.Error = msg
		if h.Who == msg {
			h.Who = ""
		}
		answer(h, code)
	}
	if err := r.ParseForm(); err != nil {
		refuse(formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	if s.Auth == nil {
		refuse(acceptNeedsSignIn, http.StatusForbidden)
		return
	}
	may, who, problem := s.pageAccess(ctx, r, repo, true)
	switch {
	case problem != "":
		refuse(problem, http.StatusServiceUnavailable)
		return
	case !may || who == "":
		refuse(acceptNeedsWriter(repo), http.StatusForbidden)
		return
	}
	cantRead := "Mergepace couldn't read " + id + " just now, so nothing changed. Try again in a minute."
	h, err := s.readHold(ctx, repo, id)
	switch {
	case err != nil:
		s.Log.Warn("accept: reading whether a task is held", "repo", repo, "task", id, "err", err)
		refuse(cantRead, http.StatusServiceUnavailable)
		return
	case h == nil:
		answer(&whyHeld{Accepted: id + " isn't held: Mergepace hands it out as it reads now."}, http.StatusOK)
		return
	case h.Unread || h.updated.IsZero():
		// Without the git host's time of the text, an edit right after
		// this press couldn't be told from the cached list's older read:
		// nothing is approved (fail closed, #5503).
		h.Error = cantRead
		answer(h, http.StatusServiceUnavailable)
		return
	case r.PostFormValue("text") != h.Key:
		h.CanAccept, h.Who = true, acceptNeedsWriter(repo)
		h.Error = "Its text changed since you opened this page. Read it again below, then press Accept."
		answer(h, http.StatusConflict)
		return
	}
	// at is the press (the server's clock), for the timeline; h.updated is
	// the git host's time of the text accepted, which the router compares
	// with the listed task's (#5503).
	at := s.Now()
	if err := s.Router.TaskTexts.ApproveTaskText(ctx, repo, id, h.Key, who, at, h.updated); err != nil {
		s.Log.Warn("accept: saving a task's text as approved", "repo", repo, "task", id, "err", err)
		refuse("Mergepace couldn't save that just now, so "+id+" is still held. Try again in a minute.", http.StatusServiceUnavailable)
		return
	}
	// Read back: an edit saved after this press, or one whose time is
	// later than it, keeps the task held.
	if again, err := s.readHold(ctx, repo, id); err != nil || again != nil {
		if err != nil {
			s.Log.Warn("accept: reading the task back", "repo", repo, "task", id, "err", err)
		}
		refuse("A newer edit to "+id+" came in, so it is still held. Read it again below, then press Accept.", http.StatusConflict)
		return
	}
	s.Events.Add(events.Event{At: at, Repo: repo, Kind: events.TaskAccepted, Task: id, Agent: who})
	s.Log.Info("accept: a task edited after it was labelled", "repo", repo, "task", id, "by", who)
	// The task list is read again, and an agent may be started for it.
	if wait, follow := s.Router.Changed(repo, route.Change{Tasks: true, Follow: true}); follow {
		s.kickAfter(ctx, repo, wait)
	}
	answer(&whyHeld{Accepted: "Accepted: Mergepace hands " + id + " out again, as its text reads now."}, http.StatusOK)
}

// appErrorReader is what the task's page and the Report read of the saved
// errors (the task webhook's store, cmd/mergepace/persist_apperrors.go).
type appErrorReader interface {
	AppErrorKinds(ctx context.Context, repo string, limit int) ([]store.AppErrorKind, error)
	AppErrorWatchesAll(ctx context.Context, repo string) ([]apperrors.Watch, error)
}

// appErrorsRead is repo's saved kinds of error and watches, in the shape
// the numbers use; ok false without a store or when it can't be read (the
// page then shows nothing about errors, and says nothing false).
func appErrorsRead(ctx context.Context, hooks any, log *slog.Logger, repo string) (kinds []stats.ErrorKind, watches []apperrors.Watch, ok bool) {
	rd, _ := hooks.(appErrorReader)
	if rd == nil {
		return nil, nil, false
	}
	ks, err := rd.AppErrorKinds(ctx, repo, apperrors.MaxKinds)
	if err == nil {
		watches, err = rd.AppErrorWatchesAll(ctx, repo)
	}
	if err != nil {
		log.Warn("reading the errors from the app", "repo", repo, "err", err)
		return nil, nil, false
	}
	for _, k := range ks {
		kinds = append(kinds, errorKindOf(k))
	}
	return kinds, watches, true
}

// taskErrorsFor is what the task's page shows about an error task: first
// seen, how often, the version, the helper's notes, why it waits and how the
// fix turned out. nil for any other task. It reads saved data only.
func taskErrorsFor(ctx context.Context, hooks any, log *slog.Logger, own *route.Builtin, repo, task string, now time.Time) *stats.ErrorTask {
	if !strings.HasPrefix(task, apperrors.RefPrefix) {
		return nil
	}
	kinds, watches, ok := appErrorsRead(ctx, hooks, log, repo)
	if !ok {
		return nil
	}
	var w *apperrors.Watch
	for i := range watches {
		if watches[i].Ref == task {
			w = &watches[i]
		}
	}
	var shown apperrors.Shown
	if own != nil {
		if list, err := own.Tasks(ctx, repo); err == nil {
			for _, t := range list {
				if t.Ref == task {
					shown = apperrors.ParseShown(t.DoneWhen)
				}
			}
		}
	}
	return stats.ErrorTaskFor(task, kinds, w, shown, now)
}

// errorKindOf is a saved error kind as the statistics read it.
func errorKindOf(k store.AppErrorKind) stats.ErrorKind {
	e := stats.ErrorKind{Key: k.Key, Type: k.Type, File: k.File, Function: k.Function, Group: k.Group}
	e.Text, e.Fatal, e.Versions, e.Seen = k.Text, k.Fatal, k.Versions, k.Seen
	e.FirstSeen, e.LastSeen = k.FirstSeen, k.LastSeen
	return e
}
