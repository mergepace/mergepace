package web

// Mergepace's own list on the Work page (#257, #191): /r/{owner}/{name}/tasks
// is the Work board (work.go), whose cards of the list's tasks let people
// with write access add, edit, move up and remove tasks. The writes are the API's and the connector's own
// (putOwnTask, editOwnTask, removeOwnTask in tasks.go): the same checks,
// limits and events, recorded under the person's login. Each form posts,
// then redirects back (POST, redirect, GET); a refusal shows the page
// again with what was typed and the sentence next to its field.

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/ui"
)

const (
	// taskPageOpenMax is the most open tasks the page lists; the others
	// stay in the list, in the order agents get them.
	taskPageOpenMax = 200
	// taskFormMax caps a form's body: a done-when of 10,000 characters,
	// each up to 4 bytes, sent URL-encoded, with room for the other fields.
	// The fields' own limits are the list's (route.Builtin).
	taskFormMax = 128 << 10
)

// tabTasks is the page's Tab: the repository header shows, with no tab
// current.
const tabTasks = "tasks"

// Words of the page.
const (
	msgTaskListOff      = "Mergepace's list is off for this repository; turn it on in Rules."
	msgTaskListReadOnly = "Only people with write access to this repository can add, edit or remove tasks."
	msgTaskListKeys     = "This address is for the pages. Access keys change tasks with the API (/api/v1/tasks) or the command line."
	msgTaskListGone     = "That task isn't open any more: it was done or removed. The list below is as it is now."
)

// taskListView is the page's data.
type taskListView struct {
	// Sources are the buttons over the board (workSources).
	Sources *ui.Features
	// Off: Mergepace's list is off for the repository: the page says where
	// to turn it on, and shows no forms.
	Off bool
	// CanWrite: the viewer may add, edit and remove (forms shown).
	CanWrite bool
	// Why says why there are no forms, when the viewer may not write.
	Why string
	// NoDB: the server has no database, so there is no list.
	NoDB bool
	// Unread: the list couldn't be read just now.
	Unread bool
	// Folders are the repository's top folders from the cached tree, for
	// the forms' picker; FoldersOK is false when none could be read.
	Folders   []pickerFolder
	FoldersOK bool
	// PlannerWorks: a planner can write Paths for this repository (the
	// router's no-Paths wait, #6245), so the forms say Paths are optional.
	PlannerWorks bool
	Open         []ownTaskRow
	// More: there are more open tasks than the page lists.
	More bool
	// Add is the "Add a task" form, with what was typed after a refusal;
	// Adding that it shows (?add=1, or a refused add).
	Add    taskForm
	Adding bool
	// Removing is the task whose Remove is asked about (?remove=ref).
	Removing *ownTaskRow
	// Board is the Work board (work.go).
	Board *workBoard
	// Editing is the ref of the task whose edit form was refused (open).
	Editing string
	// Edit is that form, with what was typed.
	Edit taskForm
	// Problem is a refusal that isn't about one field.
	Problem string
	// Notice says what the last change did.
	Notice string
}

// ownTaskRow is one task on the page.
type ownTaskRow struct {
	Ref, Title, URL, DoneWhen string
	Paths                     []string
	Priority                  int
	Added, Changed, DoneAt    time.Time
	By                        string
}

// PathsLine is the paths for the list, comma-separated.
func (t ownTaskRow) PathsLine() string { return strings.Join(t.Paths, ", ") }

// form is t as its edit form starts.
func (t ownTaskRow) form() taskForm {
	return taskForm{Ref: t.Ref, Title: t.Title, URL: t.URL, Paths: strings.Join(t.Paths, "\n"), DoneWhen: t.DoneWhen, Priority: t.Priority}
}

// taskFormData is what the "taskfields" template shows: the form of Kind
// (add or edit) for Repo, task Ref (edit), with ID in front of its
// fields' ids.
type taskFormData struct {
	Repo, Kind, Ref, ID string
	Form                taskForm
	// Picks are the repository's top folders, ticked when the form's paths
	// hold them, and Other the paths typed besides (the folder picker,
	// as on the Merging page). Without Picks the paths are only typed, and
	// Unread says the folders couldn't be read.
	Picks  []principleFolder
	Other  string
	Unread bool
	// PlannerWorks: say "Optional: we'll work it out" (see taskListView).
	PlannerWorks bool
}

// FormFor is the add form (kind "add") or an edit form of ref.
func (v *taskListView) FormFor(repo, kind, ref string, f taskForm) taskFormData {
	id := kind
	if ref != "" {
		id += "-" + ref
	}
	d := taskFormData{Repo: repo, Kind: kind, Ref: ref, ID: id, Form: f, Unread: !v.FoldersOK, PlannerWorks: v.PlannerWorks}
	if v.FoldersOK {
		pf := principleForm{AppliesTo: f.Paths}
		pf.withFolders(v.Folders)
		d.Picks, d.Other = pf.AppliesPicks, pf.AppliesOther
		if len(d.Picks) == 0 { // no folders in the repository: typing only
			d.Other = f.Paths
		}
	}
	return d
}

// EditFor is t's edit form: as the task is, or as typed when its Save was
// just refused.
func (v *taskListView) EditFor(repo string, t ownTaskRow) taskFormData {
	f := t.form()
	if v.Editing == t.Ref {
		f = v.Edit
	}
	return v.FormFor(repo, "edit", t.Ref, f)
}

// Lines is s's lines, for text shown as typed.
func (v *taskListView) Lines(s string) []string {
	return strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
}

// taskForm is an add or edit form as typed, with the refusal of one of
// its fields (a refusal of the whole form is taskListView.Problem).
type taskForm struct {
	Ref, Title, URL, Paths, DoneWhen string
	Priority                         int
	// Field is the field refused (a route.TaskField… name) and FieldErr
	// what to fix there.
	Field, FieldErr string
	// MoreOpen: the "More" fold (ref, URL) is open, because one of its
	// fields has a value or was refused.
	MoreOpen bool
}

// ErrFor is the refusal of field, or "".
func (f taskForm) ErrFor(field string) string {
	if f.Field == field {
		return f.FieldErr
	}
	return ""
}

// taskPageBy is who may write on the task page, and the name their
// changes are recorded under: write access to the repository, asked fresh
// for a change (pageAccess, as for Pause everything). Without sign-in,
// whoever may open the pages may, as for the repository's other page
// changes. problem says why when the check failed (fail closed).
func (s *Server) taskPageBy(ctx context.Context, r *http.Request, repo string, fresh bool) (ok bool, by, problem string) {
	ok, login, problem := s.pageAccess(ctx, r, repo, fresh)
	return ok && problem == "", pagePauseBy(login), problem
}

// taskListOn says whether Mergepace's list is on for repo. A setting that
// can't be read counts as on: the list takes changes either way (as the
// API does), and the page then shows the forms rather than hide them.
func (s *Server) taskListOn(repo string) bool {
	if s.Router == nil {
		return false
	}
	cfg, err := s.Router.ConfigOf(repo)
	return err != nil || cfg.SourceOn(config.SourceBuiltin)
}

// taskListPage is GET /r/{owner}/{name}/tasks.
func (s *Server) taskListPage(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	v := &taskListView{}
	switch r.URL.Query().Get("did") {
	case route.TaskWasAdded:
		v.Notice = "Task added."
	case route.TaskWasUpdated:
		v.Notice = "Task saved."
	case "removed":
		v.Notice = "Task removed."
	}
	s.renderTaskList(w, r, repo, v, http.StatusOK)
}

// renderTaskList fills v with the list and the viewer's access, and shows
// the Work page (work.go) with code.
func (s *Server) renderTaskList(w http.ResponseWriter, r *http.Request, repo string, v *taskListView, code int) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	s.fillTaskList(ctx, r, repo, v)
	workForms(r, v)
	if v.CanWrite && (v.Adding || v.Editing != "") {
		// The cached tree: no new reads of the code host (topFolders).
		v.Folders = s.topFolders(ctx, repo)
		v.FoldersOK = len(v.Folders) > 0
		v.PlannerWorks = s.plannerCanStart(ctx, repo)
	}
	b := s.workBoardFor(r, repo, v)
	v.Board = &b
	v.Sources = workSources(ctx, s, r, repo)
	if code != http.StatusOK {
		w.WriteHeader(code)
	}
	d := s.page(r, pageData{Title: "Work on " + repo, Repo: repo, Tab: tabTasks, TaskList: v})
	s.render(w, "work", "layout.html", d)
}

// readTaskList reads repo's open tasks into v. A list that can't be read
// is said, never shown empty.
func (s *Server) readTaskList(ctx context.Context, b *route.Builtin, repo string, v *taskListView) {
	open, err := b.Store.OpenOwnTasks(ctx, repo, taskPageOpenMax+1)
	if err != nil {
		s.Log.Warn("task list page", "repo", repo, "err", err)
		v.Unread = true
		return
	}
	v.More = len(open) > taskPageOpenMax
	for _, t := range open[:min(len(open), taskPageOpenMax)] {
		v.Open = append(v.Open, ownTaskRowOf(t))
	}
}

func ownTaskRowOf(t store.OwnTask) ownTaskRow {
	return ownTaskRow{Ref: t.Ref, Title: t.Title, URL: t.URL, DoneWhen: t.DoneWhen, Paths: t.Paths, Priority: t.Priority,
		Added: t.Order, Changed: t.Changed, DoneAt: t.DoneAt, By: t.By}
}

// taskFormOf reads an add or edit form. Paths are the ticked folders
// (paths_pick) then the typed ones, one per line (commas split them too);
// blank lines are left out.
func taskFormOf(r *http.Request) taskForm {
	f := taskForm{
		Ref:      strings.TrimSpace(r.PostFormValue("ref")),
		Title:    r.PostFormValue("title"),
		URL:      r.PostFormValue("url"),
		Paths:    pickedList(r, "paths"),
		DoneWhen: r.PostFormValue("done_when"),
	}
	if p := strings.TrimSpace(r.PostFormValue("priority")); p != "" {
		if n, err := strconv.Atoi(p); err == nil {
			f.Priority = n
		} else {
			f.Priority = -1 // refused by the list's own check
		}
	}
	return f
}

// paths is f's paths as a list.
func (f taskForm) paths() []string {
	out := []string{}
	for _, line := range strings.FieldsFunc(f.Paths, func(r rune) bool { return r == '\n' || r == '\r' || r == ',' }) {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// taskListWrite is the start of every change on the page: no keys, the
// repository, the form, write access asked fresh and the list. It answers
// a refusal itself; ok false then.
func (s *Server) taskListWrite(w http.ResponseWriter, r *http.Request) (repo, by string, b *route.Builtin, ok bool) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, msgTaskListKeys, http.StatusForbidden)
		return "", "", nil, false
	}
	repo, ok = s.pathRepo(w, r)
	if !ok {
		return "", "", nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, taskFormMax)
	if err := r.ParseForm(); err != nil {
		s.renderTaskList(w, r, repo, &taskListView{Problem: formTooLarge}, http.StatusRequestEntityTooLarge)
		return "", "", nil, false
	}
	may, by, problem := s.taskPageBy(r.Context(), r, repo, true)
	switch {
	case problem != "":
		w.Header().Set("Retry-After", "60")
		s.renderTaskList(w, r, repo, &taskListView{Problem: problem}, http.StatusServiceUnavailable)
		return "", "", nil, false
	case !may:
		s.renderTaskList(w, r, repo, &taskListView{Problem: msgTaskListReadOnly}, http.StatusForbidden)
		return "", "", nil, false
	}
	if b = s.ownList(); b == nil {
		s.renderTaskList(w, r, repo, &taskListView{}, http.StatusServiceUnavailable)
		return "", "", nil, false
	}
	return repo, by, b, true
}

// taskListAdd is POST /r/{owner}/{name}/tasks/add: "Add a task".
func (s *Server) taskListAdd(w http.ResponseWriter, r *http.Request) {
	repo, by, b, ok := s.taskListWrite(w, r)
	if !ok {
		return
	}
	f := taskFormOf(r)
	req := taskWriteBody{Ref: f.Ref, Title: &f.Title, URL: &f.URL, DoneWhen: &f.DoneWhen, Priority: &f.Priority}
	paths := f.paths()
	req.Paths = &paths
	out, err := s.putOwnTask(r.Context(), b, repo, by, req)
	if err == nil && out.Status == route.TaskWasIgnored {
		err = &route.TaskError{Code: route.TaskInvalid, Field: route.TaskFieldRef,
			Message: "A task with this ref is done, so nothing changed: a done task is never opened again. Use another ref, or leave it empty and Mergepace makes one."}
	}
	if err != nil {
		v := &taskListView{Add: f, Adding: true}
		code := s.taskListRefused(repo, err, &v.Add, &v.Problem)
		v.Add.MoreOpen = v.Add.MoreOpen || f.Ref != "" || strings.TrimSpace(f.URL) != ""
		s.renderTaskList(w, r, repo, v, code)
		return
	}
	s.taskListDone(w, r, repo, out.Status)
}

// taskListEdit is POST /r/{owner}/{name}/tasks/edit: a task's Save. Every
// field is sent, so the task becomes what the form shows.
func (s *Server) taskListEdit(w http.ResponseWriter, r *http.Request) {
	repo, by, b, ok := s.taskListWrite(w, r)
	if !ok {
		return
	}
	f := taskFormOf(r)
	paths := f.paths()
	req := taskWriteBody{Ref: f.Ref, Title: &f.Title, URL: &f.URL, Paths: &paths, DoneWhen: &f.DoneWhen, Priority: &f.Priority}
	if _, err := s.editOwnTask(r.Context(), b, repo, by, req); err != nil {
		v := &taskListView{Editing: f.Ref, Edit: f}
		code := s.taskListRefused(repo, err, &v.Edit, &v.Problem)
		if code == http.StatusNotFound {
			v.Editing, v.Problem = "", msgTaskListGone
		}
		s.renderTaskList(w, r, repo, v, code)
		return
	}
	s.taskListDone(w, r, repo, route.TaskWasUpdated)
}

// taskListRemove is POST /r/{owner}/{name}/tasks/remove: a task's Remove,
// once confirmed.
func (s *Server) taskListRemove(w http.ResponseWriter, r *http.Request) {
	repo, by, b, ok := s.taskListWrite(w, r)
	if !ok {
		return
	}
	req := taskWriteBody{Ref: strings.TrimSpace(r.PostFormValue("ref"))}
	if _, err := s.removeOwnTask(r.Context(), b, repo, by, req); err != nil {
		v := &taskListView{}
		code := s.taskListRefused(repo, err, &taskForm{}, &v.Problem)
		if code == http.StatusNotFound || code == http.StatusBadRequest {
			v.Problem = msgTaskListGone
		}
		s.renderTaskList(w, r, repo, v, code)
		return
	}
	s.taskListDone(w, r, repo, "removed")
}

// taskListDone sends the browser back to the list after a change (POST,
// redirect, GET), saying what it did.
func (s *Server) taskListDone(w http.ResponseWriter, r *http.Request, repo, did string) {
	http.Redirect(w, r, "/r/"+repo+"/tasks?did="+did, http.StatusSeeOther)
}

// taskListRefused puts a refused change's sentence next to its field in
// f, or in problem when it isn't about one field, and is the page's code:
// as the API answers it (taskWriteErr). The task's text is never logged.
func (s *Server) taskListRefused(repo string, err error, f *taskForm, problem *string) int {
	var tr *taskRefusal
	if errors.As(err, &tr) {
		*problem = tr.msg
		return tr.code
	}
	var te *route.TaskError
	if errors.As(err, &te) {
		if te.Field != "" {
			f.Field, f.FieldErr = te.Field, te.Message
			f.MoreOpen = te.Field == route.TaskFieldRef || te.Field == route.TaskFieldURL
		} else {
			*problem = te.Message
		}
		switch te.Code {
		case route.TaskConflict:
			return http.StatusConflict
		case route.TaskNotFound:
			return http.StatusNotFound
		case route.TaskRate:
			return http.StatusTooManyRequests
		}
		return http.StatusUnprocessableEntity
	}
	s.Log.Warn("task list page", "repo", repo, "err", err)
	*problem = msgTasksDBDown
	return http.StatusServiceUnavailable
}

// ownQueueNow is queue with the tasks of Mergepace's own list as the list
// has them now (#838), though the cards were read before the last press:
// a removed or finished one is gone, a saved one has its new title, and
// the moved ones are in their new places. It works from the saved list
// alone: nothing is read from the git host. Tasks from other sources stay
// as they were. When own isn't the whole list (ownAll false) nothing is
// left out. The queue is not changed.
func ownQueueNow(queue []route.Queued, own []ownTaskRow, ownAll bool) []route.Queued {
	now := make(map[string]ownTaskRow, len(own))
	for _, t := range own {
		now[t.Ref] = t
	}
	out := make([]route.Queued, 0, len(queue))
	moved := false
	for _, q := range queue {
		if q.SourceName == config.SourceBuiltin {
			t, ok := now[q.Ref]
			switch {
			case !ok && ownAll:
				continue
			case ok:
				moved = moved || q.Priority != t.Priority
				q.Title, q.Priority = t.Title, t.Priority
			}
		}
		out = append(out, q)
	}
	if moved {
		slices.SortStableFunc(out, func(a, b route.Queued) int { return b.Priority - a.Priority })
	}
	return out
}
