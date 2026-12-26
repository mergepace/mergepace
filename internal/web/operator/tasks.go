package operator

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/admin"
	"github.com/mergepace/mergepace/internal/web/pagewait"
)

// Make it a Mergepace task (docs/design/operator/README.md, "Report a
// problem"; #866): on a report's case, an operator writes a title and a
// text of their own, and Mergepace opens them as an issue in the server's
// own repository (MERGEPACE_PROBLEMS_REPO). Both start empty: the
// reporter's words are never filled in, and a text with any of them, their
// login, the workspace, the names they sent or the case's address
// (operator.Leaks) isn't sent. The issue holds exactly the operator's words,
// so nothing links it back to the case or the person; the case links to the
// issue, kept for the case in a row of its own (and named in the operator's
// log line), and a second press opens nothing.

// ProblemsRepoEnv names the server's own repository (owner/name), where
// issues for the server's own errors (docs/server-problems.md) and tasks
// made from reports go.
const ProblemsRepoEnv = "MERGEPACE_PROBLEMS_REPO"

// Tasks is the server's own repository for tasks made from reports; Deps
// answers nil without ProblemsRepoEnv, so the case has no button.
type Tasks struct {
	// Repo is the repository, as owner/name.
	Repo string
	// Open opens an issue with title and body in Repo and answers its
	// number.
	Open func(ctx context.Context, title, body string) (int, error)
	// Approve keeps body, the text of new issue n, as approved by by, the
	// operator who pressed, so agents may take it while it says exactly
	// that and by may write to Repo; nil: it waits for a person to add the
	// task label.
	Approve func(ctx context.Context, n int, body, by string) error
	// Public reads, fresh from the code host, whether Repo is public.
	Public func(ctx context.Context) (bool, error)
	// URL is issue n's address.
	URL func(n int) string
	// Go runs f in the background (safe.Go): a page that doesn't know
	// whether Repo is public yet reads it behind, never on its way.
	Go func(name string, f func())

	vis visibility
}

// visibility is whether Tasks.Repo is public, as last read by this server
// copy. It isn't saved: a saved answer could go stale and say private for a
// repository made public since, so each press reads it fresh too.
type visibility struct {
	mu      sync.Mutex
	public  bool
	at      time.Time // zero: never read
	reading bool
}

// Words and limits of Make it a Mergepace task.
const (
	// visibilityFresh is how long a read of whether the repository is
	// public is drawn before a page reads it again behind.
	visibilityFresh = time.Hour
	// visibilityWait bounds that read.
	visibilityWait = 10 * time.Second
	// taskWait bounds a press: a fresh read and the issue's opening.
	taskWait = 15 * time.Second
	// taskKey is the key that lets one press of all, on any server copy,
	// open the issue of a case.
	taskKey = "operator-task:case-"

	msgTaskSignIn  = "Making it a task needs you signed in on this page. Sign in, then press Open the issue again."
	msgTaskLeaks   = "Nothing was sent: the words below come from the report. Take them out, write it in your own words, then press Open the issue again."
	msgTaskOpened  = "Opened. It is a Mergepace task now, and nothing on it leads back to this case or the person."
	msgTaskAlready = "This report is a Mergepace task already. Its link is below."
	msgTaskOpening = "Mergepace is opening this task already. Reload in a minute to see its link."
	msgTaskFail    = "Mergepace couldn't open the issue just now. Nothing was opened: press Open the issue again in a minute."
	msgTaskPublic  = "Nothing was sent: the repository is public now, so anyone can read the issue. Check your words, then press Open the issue again."
)

// TaskView is a report's Make it a Mergepace task part.
type TaskView struct {
	CaseID int64
	// Repo and Public say where the issue goes and who reads it there:
	// Public is true when that can't be read.
	Repo   string
	Public bool
	// Issue is the issue made from the report, 0 for none yet; URL its
	// address.
	Issue int
	URL   string
	// Unread: whether it is a task yet couldn't be read, so no button.
	Unread bool
	// Title and Body are what the operator wrote, kept when it wasn't
	// sent; Leaks what of the report is in them (operator.Leaks).
	Title, Body string
	Leaks       []string
	// SignedOut: the operator isn't signed in on the page, so it can't
	// open one.
	SignedOut bool
}

// Where is the line before the button: where the issue goes and who reads
// it there.
func (t *TaskView) Where() string {
	if t.Public {
		return "The issue goes to " + t.Repo + ", which is public: anyone can read it."
	}
	return "The issue goes to " + t.Repo + ", which is private: only people with access to it can read it."
}

// public is whether Repo is public as last read, true when it wasn't read
// (fail closed). A read older than visibilityFresh, or none, starts one
// behind.
func (t *Tasks) public(now time.Time) bool {
	v := &t.vis
	v.mu.Lock()
	defer v.mu.Unlock()
	known := !v.at.IsZero()
	if (!known || now.Sub(v.at) >= visibilityFresh) && !v.reading && t.Go != nil && t.Public != nil {
		v.reading = true
		t.Go("operator: is the problems repository public", func() { t.readPublic(now) })
	}
	return !known || v.public
}

// readPublic reads whether Repo is public and keeps it; a failed read
// keeps nothing, so the page still says public.
func (t *Tasks) readPublic(now time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), visibilityWait)
	defer cancel()
	public, err := t.Public(ctx)
	t.vis.mu.Lock()
	defer t.vis.mu.Unlock()
	t.vis.reading = false
	if err == nil {
		t.vis.public, t.vis.at = public, now
	}
}

// keep keeps a fresh read of whether Repo is public.
func (t *Tasks) keep(public bool, now time.Time) {
	t.vis.mu.Lock()
	defer t.vis.mu.Unlock()
	t.vis.public, t.vis.at = public, now
}

// tasks is where tasks made from reports go, nil for nowhere.
func (h *handler) tasks() *Tasks {
	if h.Tasks == nil {
		return nil
	}
	return h.Tasks()
}

// taskOf is the issue made from case id, 0 for none: the one kept for the
// case, else the one its log line names (a task whose row couldn't be
// saved).
func taskOf(ctx context.Context, db Store, id int64) (int, error) {
	if n, err := db.OperatorCaseTask(ctx, id); err != nil || n > 0 {
		return n, err
	}
	act, found, err := db.OperatorCaseAct(ctx, id, operator.TaskAct)
	if err != nil || !found {
		return 0, err
	}
	n, _ := operator.TaskOf(act.Why)
	return n, nil
}

// withTask adds the Make it a Mergepace task part to v, a report's case,
// when this server has a repository for them.
func (h *handler) withTask(ctx context.Context, db Store, v *View, r *http.Request) {
	t := h.tasks()
	if t == nil || v.Report == nil || v.Case == nil {
		return
	}
	tv := &TaskView{CaseID: v.Case.ID, Repo: t.Repo, Public: t.public(h.Now()), SignedOut: h.Login(r) == ""}
	n, err := taskOf(ctx, db, v.Case.ID)
	switch {
	case err != nil:
		h.Log.Warn("operator page: couldn't read whether a report is a task", "err", err)
		tv.Unread = true
	case n > 0:
		tv.Issue, tv.URL = n, t.URL(n)
	}
	v.Task = tv
}

// taskReport is what of rep must not reach a task.
func taskReport(rep store.SavedReport) operator.ReportText {
	rt := operator.ReportText{ReportFacts: rep.ReportFacts, Case: rep.Case, Words: []string{rep.Happened, rep.Expected}}
	for _, m := range rep.Messages {
		if !m.FromTeam {
			rt.Words = append(rt.Words, m.Text)
		}
	}
	return rt
}

// makeTask is POST /admin/case/{id}/task: Make it a Mergepace task.
func (h *handler) makeTask(w http.ResponseWriter, r *http.Request) {
	if h.notFound(w, r) {
		return
	}
	id, ok := caseID(r)
	db, t := h.Store(), h.tasks()
	if !ok || db == nil || t == nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	tv := &TaskView{Title: strings.TrimSpace(r.PostFormValue("title")), Body: strings.TrimSpace(r.PostFormValue("body"))}
	ctx, cancel := context.WithTimeout(r.Context(), pagewait.For(taskWait))
	defer cancel()
	rep, found, err := db.ReportOfCase(ctx, id)
	switch {
	case err != nil:
		h.Log.Warn("operator page: couldn't read a report to make it a task", "err", err)
		h.taskAnswer(w, r, ctx, db, id, http.StatusServiceUnavailable, msgTaskFail, tv)
		return
	case !found:
		http.NotFound(w, r)
		return
	}
	by := h.Login(r)
	if by == "" {
		h.taskAnswer(w, r, ctx, db, id, http.StatusForbidden, msgTaskSignIn, tv)
		return
	}
	if n, err := taskOf(ctx, db, id); err != nil || n > 0 {
		if err != nil {
			h.Log.Warn("operator page: couldn't read whether a report is a task", "err", err)
			h.taskAnswer(w, r, ctx, db, id, http.StatusServiceUnavailable, msgTaskFail, tv)
			return
		}
		h.taskAnswer(w, r, ctx, db, id, http.StatusOK, msgTaskAlready, nil)
		return
	}
	if err := operator.CheckTask(tv.Title, tv.Body); err != nil {
		h.taskAnswer(w, r, ctx, db, id, http.StatusBadRequest, asSentence(err), tv)
		return
	}
	if tv.Leaks = operator.Leaks(tv.Title, tv.Body, taskReport(rep)); len(tv.Leaks) > 0 {
		h.taskAnswer(w, r, ctx, db, id, http.StatusBadRequest, msgTaskLeaks, tv)
		return
	}
	if !h.stillAsShown(ctx, r, t) {
		h.taskAnswer(w, r, ctx, db, id, http.StatusConflict, msgTaskPublic, tv)
		return
	}
	h.openTask(w, r, ctx, db, t, rep, by, tv)
}

// stillAsShown reads whether the repository is public, fresh, and says
// whether the page said so too. A page that said public always holds; one
// that said private holds only while that is still read as true.
func (h *handler) stillAsShown(ctx context.Context, r *http.Request, t *Tasks) bool {
	public, err := t.Public(ctx)
	if err != nil {
		h.Log.Warn("operator page: couldn't read whether the problems repository is public", "err", err)
		public = true
	} else {
		t.keep(public, h.Now())
	}
	return r.PostFormValue("shown") == "public" || !public
}

// openTask opens the issue of rep's case, once for all presses and server
// copies, and writes the operator's log line that links the case to it.
func (h *handler) openTask(w http.ResponseWriter, r *http.Request, ctx context.Context, db Store, t *Tasks, rep store.SavedReport, by string, tv *TaskView) {
	id, now := rep.Case, h.Now()
	key := taskKey + strconv.FormatInt(id, 10)
	first, err := db.ClaimEventOnce(ctx, t.Repo, key, now)
	switch {
	case err != nil:
		h.Log.Warn("operator page: couldn't make a report a task", "err", err)
		h.taskAnswer(w, r, ctx, db, id, http.StatusServiceUnavailable, msgTaskFail, tv)
		return
	case !first:
		if n, err := taskOf(ctx, db, id); err == nil && n > 0 {
			h.taskAnswer(w, r, ctx, db, id, http.StatusOK, msgTaskAlready, nil)
			return
		}
		h.taskAnswer(w, r, ctx, db, id, http.StatusOK, msgTaskOpening, nil)
		return
	}
	n, err := t.Open(ctx, tv.Title, tv.Body)
	if err != nil {
		h.Log.Warn("operator page: couldn't open the issue of a report's task", "err", err)
		if err := db.ForgetEventOnce(context.WithoutCancel(ctx), t.Repo, key); err != nil {
			h.Log.Warn("operator page: a task that wasn't opened stays held a week", "err", err)
		}
		h.taskAnswer(w, r, ctx, db, id, http.StatusServiceUnavailable, msgTaskFail, tv)
		return
	}
	if t.Approve != nil {
		if err := t.Approve(ctx, n, tv.Body, by); err != nil {
			h.Log.Warn("operator page: the task was opened, but its text wasn't kept as approved; add its task label again to approve it", "err", err)
		}
	}
	h.keepTask(context.WithoutCancel(ctx), db, store.OperatorAct{At: now, By: by, Owner: rep.Owner, What: operator.TaskAct, Why: operator.TaskWhy(n), Case: id}, n)
	if h.IsHX(r) {
		h.taskAnswer(w, r, ctx, db, id, http.StatusOK, msgTaskOpened, nil)
		return
	}
	admin.GoTo(w, r, false, "/admin/case/"+strconv.FormatInt(id, 10)+"?done=task")
}

// keepTask keeps issue n as the task of act's case, then writes act, the
// operator's log line about it. Either one links the case to the issue
// (taskOf), so a failed log line loses no link; the key openTask claimed
// stays held either way, so nothing opens twice.
func (h *handler) keepTask(ctx context.Context, db Store, act store.OperatorAct, n int) {
	kept := db.SaveOperatorCaseTask(ctx, act.Case, n, act.At)
	if kept != nil {
		h.Log.Warn("operator page: the task was opened but wasn't kept for its case; its log line links it", "issue", n, "err", kept)
	}
	if _, err := db.LogOperatorAct(ctx, act); err != nil {
		if kept != nil {
			h.Log.Warn("operator page: the task was opened but neither its case nor its log line was saved, so the case doesn't link to it", "issue", n, "err", err)
			return
		}
		h.Log.Warn("operator page: the task was opened and kept for its case, but its log line wasn't saved", "issue", n, "err", err)
	}
}

// taskAnswer draws the case again with msg over it (a notice for status
// 200), and what the operator wrote kept from kept, when given.
func (h *handler) taskAnswer(w http.ResponseWriter, r *http.Request, ctx context.Context, db Store, id int64, status int, msg string, kept *TaskView) {
	h.redraw(w, r, ctx, db, id, status, msg, func(v *View) {
		if v.Task != nil && kept != nil {
			v.Task.Title, v.Task.Body, v.Task.Leaks = kept.Title, kept.Body, kept.Leaks
		}
	})
}
