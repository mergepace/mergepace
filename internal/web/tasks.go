package web

// GET /api/v1/tasks?repo=owner/name[&too_big=1] (usage design, "Per task ›
// Biggest task", build step U10): the repository's ready tasks in the order
// agents get them (waits_for says which ones still wait), each with its estimate. A planner reads it to find tasks
// too big to hand out. It is read-only and takes the same access key as the
// other reads.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/plannertask"
	"github.com/mergepace/mergepace/internal/route"
)

// apiTask is one ready task as GET /api/v1/tasks lists it.
type apiTask struct {
	route.Queued
	Estimate *route.Estimate `json:"estimate,omitempty"` // absent when no estimates are kept
}

// biggestTask is the repository's effective "Biggest task" setting in
// tokens (server, organization, project and repository levels together):
// 0 while it's off, or when the settings can't be read just now, so a page
// shows no size line rather than a wrong one and too_big=1 lists nothing.
func (s *Server) biggestTask(ctx context.Context, repo string) int64 {
	lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil || lv == nil {
		return 0
	}
	if b := lv.eff.Limits().BiggestTask; b != nil && b.Amount > 0 {
		return b.Amount
	}
	return 0
}

// apiTasks is GET /api/v1/tasks.
func (s *Server) apiTasks(w http.ResponseWriter, r *http.Request) {
	repo := strings.TrimSpace(r.URL.Query().Get("repo"))
	if sc := scope(r); sc != "" && repo == "" {
		repo = sc
	}
	if !validRepo(repo) {
		writeErr(w, http.StatusUnprocessableEntity, `Send "repo" as owner/name, for example ?repo=acme/app.`)
		return
	}
	if !inScope(w, r, repo) {
		return
	}
	tooBig := false
	switch r.URL.Query().Get("too_big") {
	case "", "0":
	case "1":
		tooBig = true
	default:
		writeErr(w, http.StatusUnprocessableEntity, `"too_big" is 1 to list only the tasks that are too big, or left out to list them all.`)
		return
	}
	q, err := s.Router.Queue(r.Context(), repo)
	if err != nil {
		routeErr(w, err)
		return
	}
	tasks := make([]route.Task, len(q.Tasks))
	for i, t := range q.Tasks {
		tasks[i] = t.Task
	}
	ests := s.Router.TaskEstimates(r.Context(), repo, tasks)
	limit := s.biggestTask(r.Context(), repo)
	out := make([]apiTask, 0, len(q.Tasks))
	for i, t := range q.Tasks {
		if tooBig && (limit <= 0 || ests[i] == nil || ests[i].Median <= limit) {
			continue
		}
		out = append(out, apiTask{Queued: t, Estimate: ests[i]})
	}
	writeJSON(w, http.StatusOK, out)
}

// Adding, changing and removing tasks of Mergepace's own list (#250; tasks
// design, "The built-in list"):
//
//	POST   /api/v1/tasks  add a task, or update the open task with its ref
//	PATCH  /api/v1/tasks  change some fields of one open task
//	DELETE /api/v1/tasks  remove one open task
//
// Each takes a JSON body with "repo" (left out: the access key's own
// repository). Only an access key made for the repository may write: the
// server-wide access key (MERGEPACE_API_TOKEN) is for every repository at
// once, so it is refused (403) with what to use instead. The ref rules and
// the limits are route.Builtin's; these only turn its answers into HTTP
// ones. Every change is recorded (task_added, task_changed, task_removed)
// with who made it.

// taskBodyMax caps a task write's body.
const taskBodyMax = 16 << 10

// msgTasksNoDB answers a task write on a server without a database.
const msgTasksNoDB = "Mergepace's list is kept in the database. Set DATABASE_URL and restart Mergepace."

// msgTasksSharedToken refuses the server-wide access key on a task write.
const msgTasksSharedToken = "The server-wide access key (MERGEPACE_API_TOKEN) can't add, change or remove tasks: it works on every repository at once. Use an access key made for the repository, from its Agents tab."

// msgTasksReviewer refuses a reviewer's start key on a task write.
const msgTasksReviewer = "This is a reviewer's start key: it reviews and merges, it can't add, change or remove tasks."

// taskWriteMethods are the methods /api/v1/tasks takes beside its GET
// (apiMethods), for the 405 answer's Allow (notFound).
var taskWriteMethods = []string{http.MethodPost, http.MethodPatch, http.MethodDelete}

// taskWriteRoutes registers the task writes on /api/v1/tasks.
func (s *Server) taskWriteRoutes(mux *http.ServeMux) {
	mux.Handle("POST /api/v1/tasks", s.auth(apiCaller(s.apiTaskPut)))
	mux.Handle("PATCH /api/v1/tasks", s.auth(apiCaller(s.apiTaskEdit)))
	mux.Handle("DELETE /api/v1/tasks", s.auth(apiCaller(s.apiTaskRemove)))
}

// taskWriteBody is the body of a task write. The pointer fields tell a
// field left out (PATCH keeps it) from one sent empty (PATCH clears it).
type taskWriteBody struct {
	Repo  string `json:"repo"`
	Agent string `json:"agent"`
	Ref   string `json:"ref"`
	// CreatedAt is when the task was written, if the caller says (POST
	// only): tasks written earlier go first.
	CreatedAt *time.Time `json:"created_at"`
	Title     *string    `json:"title"`
	URL       *string    `json:"url"`
	Paths     *[]string  `json:"paths"`
	DoneWhen  *string    `json:"done_when"`
	Priority  *int       `json:"priority"`
	// The fields of the one task format (docs/design/tasks, "One task
	// format"), all optional.
	What       *string   `json:"what"`
	After      *[]string `json:"after"`
	HowToCheck *string   `json:"how_to_check"`
	NotInTask  *string   `json:"not_in_task"`
	Design     *string   `json:"design"`
	// A planner run's task, which Mergepace writes where an admin picked
	// (add only; plannerTasks.write): its start ID, the lines the agent
	// rules ask for and its size.
	StartID string    `json:"start_id"`
	Lines   *[]string `json:"lines"`
	Tier    *string   `json:"tier"`
}

// taskFieldNames lists a task's fields for a refusal of one Mergepace
// doesn't know.
const taskFieldNames = "ref, title, url, paths, done_when, priority, created_at, what, after, how_to_check, not_in_task, design, and for a planner run's task start_id, lines and tier"

// input is req's task as the list takes it: a field left out is empty.
func (req taskWriteBody) input() route.TaskInput {
	in := req.patch().Apply(route.TaskInput{Ref: req.Ref})
	if req.CreatedAt != nil {
		in.CreatedAt = *req.CreatedAt
	}
	return in
}

// patch is the fields req sends, for an edit: nil is left as it is.
func (req taskWriteBody) patch() route.TaskPatch {
	return route.TaskPatch{Title: req.Title, URL: req.URL, Paths: req.Paths, DoneWhen: req.DoneWhen, Priority: req.Priority,
		What: req.What, After: req.After, HowToCheck: req.HowToCheck, NotInTask: req.NotInTask, Design: req.Design}
}

// sendsTask says whether req sends any of a task's fields (beyond its ref).
func (req taskWriteBody) sendsTask() bool {
	return req.CreatedAt != nil || req.patch() != (route.TaskPatch{})
}

// apiOwnTask is a task of Mergepace's own list as a task write answers it.
type apiOwnTask struct {
	// Status is what the write did: added, updated, ignored (POST of a
	// done task's ref: a done task is never opened again) or removed.
	Status   string   `json:"status"`
	Ref      string   `json:"ref"`
	Title    string   `json:"title,omitempty"`
	URL      string   `json:"url,omitempty"`
	Paths    []string `json:"paths,omitempty"`
	DoneWhen string   `json:"done_when,omitempty"`
	Priority int      `json:"priority"`
	// The fields of the one task format, when the task has them.
	What       string   `json:"what,omitempty"`
	After      []string `json:"after,omitempty"`
	HowToCheck string   `json:"how_to_check,omitempty"`
	NotInTask  string   `json:"not_in_task,omitempty"`
	Design     string   `json:"design,omitempty"`
	Source     string   `json:"source"`
	// Note says why the task isn't handed out, or why nothing changed.
	Note string `json:"note,omitempty"`
}

// ownList is the server's own task list, or nil without a database.
func (s *Server) ownList() *route.Builtin {
	if s.Router == nil {
		return nil
	}
	for _, src := range s.Router.TaskSources {
		if b, ok := src.(*route.Builtin); ok && b.Store != nil {
			return b
		}
	}
	return nil
}

// taskWrite checks a task write before anything is changed: the key (a
// repository's own, not the server-wide one; not a reviewer's start key),
// the body, the repository and the agent name, and the list. It answers
// the refusal itself; ok false then.
func (s *Server) taskWrite(w http.ResponseWriter, r *http.Request) (b *route.Builtin, req taskWriteBody, by string, ok bool) {
	if scope(r) == "" {
		writeErr(w, http.StatusForbidden, msgTasksSharedToken)
		return nil, req, "", false
	}
	if c, has := keyClaims(r); has && c.Kind == agenttoken.KindStart && c.Role == agenttoken.RoleReviewer {
		writeErr(w, http.StatusForbidden, msgTasksReviewer)
		return nil, req, "", false
	}
	if err := decodeTaskBody(http.MaxBytesReader(w, r.Body, taskBodyMax), &req); err != nil {
		writeErr(w, err.code, err.msg)
		return nil, req, "", false
	}
	req.Repo = strings.TrimSpace(req.Repo)
	if req.Repo == "" {
		req.Repo = scope(r)
	}
	if !validRepo(req.Repo) {
		writeErr(w, http.StatusBadRequest, `"repo" must be owner/name, for example acme/app.`)
		return nil, req, "", false
	}
	if !inScope(w, r, req.Repo) {
		return nil, req, "", false
	}
	req.Agent = strings.TrimSpace(req.Agent)
	if req.Agent != "" {
		if len(req.Agent) > maxAgentName || notPlain(req.Agent) {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf(`"agent" must be a name of 1 to %d characters, for example builder-1, or left out.`, maxAgentName))
			return nil, req, "", false
		}
		if !apiAgentOwner(w, r, req.Agent) {
			return nil, req, "", false
		}
	}
	// A planner run's task isn't kept on the list (plannerTaskByKey).
	if b = s.ownList(); b == nil && strings.TrimSpace(req.StartID) == "" {
		writeErr(w, http.StatusServiceUnavailable, msgTasksNoDB)
		return nil, req, "", false
	}
	return b, req, taskBy(r, req.Agent), true
}

// taskRefusal is a task write refused before the list is asked: code is
// the API's answer, msg says what to fix.
type taskRefusal struct {
	code int
	msg  string
}

func (e *taskRefusal) Error() string { return e.msg }

// decodeTaskBody reads a task write's body, from the API or the
// connector's add_task, edit_task and remove_task, into req: one JSON
// object with only a task's fields, of at most taskBodyMax bytes (the API
// caps the reader; the connector its arguments).
func decodeTaskBody(body io.Reader, req *taskWriteBody) *taskRefusal {
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	err := dec.Decode(req)
	if err == nil {
		return nil
	}
	var big *http.MaxBytesError
	switch {
	case errors.As(err, &big):
		return &taskRefusal{http.StatusRequestEntityTooLarge, msgTaskTooBig}
	case strings.HasPrefix(err.Error(), "json: unknown field "):
		field := strings.Trim(strings.TrimPrefix(err.Error(), "json: unknown field "), `"`)
		return &taskRefusal{http.StatusBadRequest, fmt.Sprintf("Mergepace doesn't know the field %q. A task's fields are repo, %s.", plainField(field), taskFieldNames)}
	}
	return &taskRefusal{http.StatusBadRequest, `The request body must be one JSON object, for example {"repo":"acme/app","title":"Fix the login page"}.`}
}

// msgTaskTooBig refuses a task write larger than taskBodyMax. It names
// every long field: each may be within its own limit while together they
// pass taskBodyMax (#890).
const msgTaskTooBig = "The request body is larger than 16 KB, the most for one task. Shorten its long fields (done_when, what, how_to_check, not_in_task, design) or list fewer paths, then send it again."

// plainField is an unknown field's name for a message: at most 40
// characters, without control or invisible characters.
func plainField(s string) string {
	if notPlain(s) {
		return "?"
	}
	if r := []rune(s); len(r) > 40 {
		return string(r[:40]) + "…"
	}
	return s
}

// taskBy is who a task change is recorded under: the agent name sent, with
// the access key's maker in front as for approvals (approverName); without
// one, the key's maker, or "access key" for a key made without sign-in.
func taskBy(r *http.Request, agent string) string {
	if agent != "" {
		return approverName(r.Context(), agent)
	}
	if by := keyOwner(r); by != "" {
		return by
	}
	return "access key"
}

// apiTaskPut is POST /api/v1/tasks: add a task, or update the open task
// with its ref. 201 when added, 200 when updated or ignored (the ref is a
// done task's). With a start_id it is a planner run's task, which
// Mergepace writes where an admin picked (plannerTaskByKey).
func (s *Server) apiTaskPut(w http.ResponseWriter, r *http.Request) {
	b, req, by, ok := s.taskWrite(w, r)
	if !ok {
		return
	}
	if strings.TrimSpace(req.StartID) != "" {
		out, err := plannerTaskByKey(r, req, s.lookupStart, plannerTasksOf(s))
		if err != nil {
			s.taskWriteErr(w, req.Repo, err)
			return
		}
		writeJSON(w, http.StatusCreated, out)
		return
	}
	out, err := s.putOwnTask(r.Context(), b, req.Repo, by, req)
	if err != nil {
		s.taskWriteErr(w, req.Repo, err)
		return
	}
	code := http.StatusOK
	if out.Status == route.TaskWasAdded {
		code = http.StatusCreated
	}
	writeJSON(w, code, out)
}

// apiTaskEdit is PATCH /api/v1/tasks: change the fields sent of the open
// task ref, keeping the others and its place in the list. 404 when the
// list has no open task with the ref.
func (s *Server) apiTaskEdit(w http.ResponseWriter, r *http.Request) {
	b, req, by, ok := s.taskWrite(w, r)
	if !ok {
		return
	}
	out, err := s.editOwnTask(r.Context(), b, req.Repo, by, req)
	if err != nil {
		s.taskWriteErr(w, req.Repo, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// apiTaskRemove is DELETE /api/v1/tasks: remove the open task ref.
func (s *Server) apiTaskRemove(w http.ResponseWriter, r *http.Request) {
	b, req, by, ok := s.taskWrite(w, r)
	if !ok {
		return
	}
	out, err := s.removeOwnTask(r.Context(), b, req.Repo, by, req)
	if err != nil {
		s.taskWriteErr(w, req.Repo, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// putOwnTask, editOwnTask and removeOwnTask are the task writes the API
// and the connector share, once the caller may write to repo's list b:
// by is who the change is recorded under. A refusal is a *taskRefusal
// (the request) or a *route.TaskError (the list's rules and limits); any
// other error is the database's.

// putOwnTask adds req's task to repo's list, or updates the open task
// with its ref.
func (s *Server) putOwnTask(ctx context.Context, b *route.Builtin, repo, by string, req taskWriteBody) (apiOwnTask, error) {
	if err := req.plannerFieldsOnly(true); err != nil {
		return apiOwnTask{}, err
	}
	in := req.input()
	res, err := b.Put(ctx, repo, by, in)
	if err != nil {
		return apiOwnTask{}, err
	}
	return s.ownTaskAnswer(ctx, b, repo, res.Ref, res.Did, in), nil
}

// editOwnTask changes the fields req sends of repo's open task req.Ref.
func (s *Server) editOwnTask(ctx context.Context, b *route.Builtin, repo, by string, req taskWriteBody) (apiOwnTask, error) {
	if req.CreatedAt != nil {
		return apiOwnTask{}, &taskRefusal{http.StatusBadRequest, `"created_at" can't be changed: a task keeps its place in the list. Leave it out.`}
	}
	if err := req.plannerFieldsOnly(false); err != nil {
		return apiOwnTask{}, err
	}
	ref := strings.TrimSpace(req.Ref)
	if ref == "" {
		return apiOwnTask{}, &taskRefusal{http.StatusBadRequest, `Send "ref": the task to change, as you sent it or as Mergepace gave it back when the task was added.`}
	}
	// Only the fields sent are changed, with the others read when the
	// change is made: two edits of one task at once both keep theirs.
	if err := b.Edit(ctx, repo, by, ref, req.patch()); err != nil {
		return apiOwnTask{}, err
	}
	return s.ownTaskAnswer(ctx, b, repo, ref, route.TaskWasUpdated, route.TaskInput{}), nil
}

// removeOwnTask removes repo's open task req.Ref. Its callers say which
// repository: the API's repo (or the key's), the page's address, and the
// connector's repo, required there (mcpTaskRemove).
func (s *Server) removeOwnTask(ctx context.Context, b *route.Builtin, repo, by string, req taskWriteBody) (apiOwnTask, error) {
	if req.sendsTask() || req.plannerFieldsOnly(false) != nil {
		return apiOwnTask{}, &taskRefusal{http.StatusBadRequest, `Removing a task takes only "repo" and "ref". Leave the other fields out.`}
	}
	ref := strings.TrimSpace(req.Ref)
	if ref == "" {
		return apiOwnTask{}, &taskRefusal{http.StatusBadRequest, `Send "ref": the task to remove, as you sent it or as Mergepace gave it back when the task was added.`}
	}
	if err := b.Remove(ctx, repo, by, ref); err != nil {
		return apiOwnTask{}, err
	}
	return apiOwnTask{Status: "removed", Ref: ref, Source: config.SourceBuiltin}, nil
}

// ---- Through the connector (#251) -------------------------------------
//
// add_task, edit_task and remove_task are POST, PATCH and DELETE
// /api/v1/tasks for a person signed in through the connector: the same
// fields and answers (with the repository added, as the connector's other
// answers have it), from the same code. Each needs the person's write
// access on the repository, asked fresh from GitHub (need), and records
// the change under their GitHub login (with the agent name sent after
// it, as login/agent). With an access key, the tools call the API itself
// (mcpKeyTools).

// ownTaskOut is a connector task write's answer.
type ownTaskOut struct {
	Repo string `json:"repo"`
	apiOwnTask
}

// msgRemoveNeedsRepo refuses a remove that doesn't say which repository.
const msgRemoveNeedsRepo = `Say which repository to remove the task from: "repo" as owner/name, e.g. acme/app (my_repos lists yours). Removing never uses the repository you used last.`

// ownTaskWrite is one of putOwnTask, editOwnTask and removeOwnTask.
type ownTaskWrite func(s *Server, ctx context.Context, b *route.Builtin, repo, by string, req taskWriteBody) (apiOwnTask, error)

// mcpTaskRemove is the connector's remove_task: mcpTaskWrite with repo
// required before anything is read, so a remove never lands in the
// repository the person used last.
func (s *Server) mcpTaskRemove() func(context.Context, json.RawMessage) (any, error) {
	return s.mcpTaskWriteRepo((*Server).removeOwnTask, true)
}

// mcpTaskWrite is the connector tool that makes write as the signed-in
// person. Nothing is changed before their write access is known.
func (s *Server) mcpTaskWrite(write ownTaskWrite) func(context.Context, json.RawMessage) (any, error) {
	return s.mcpTaskWriteRepo(write, false)
}

// mcpTaskWriteRepo is mcpTaskWrite; with needRepo, a call without repo is
// refused before anything else.
func (s *Server) mcpTaskWriteRepo(write ownTaskWrite, needRepo bool) func(context.Context, json.RawMessage) (any, error) {
	return func(ctx context.Context, args json.RawMessage) (any, error) {
		if len(args) > taskBodyMax {
			return nil, &mcp.UserError{Msg: msgTaskTooBig}
		}
		var req taskWriteBody
		if len(bytes.TrimSpace(args)) > 0 {
			if err := decodeTaskBody(bytes.NewReader(args), &req); err != nil {
				return nil, &mcp.UserError{Msg: err.msg}
			}
		}
		if needRepo && strings.TrimSpace(req.Repo) == "" {
			return nil, &mcp.UserError{Msg: msgRemoveNeedsRepo}
		}
		u := mcpUser(ctx)
		by, agent := u.Login, ""
		if strings.TrimSpace(req.Agent) != "" {
			name, err := agentName(ctx, req.Agent)
			if err != nil {
				return nil, &mcp.UserError{Msg: fmt.Sprintf(`"agent" is optional here: leave it out, or give a name for this session, 1 to %d characters without "/", e.g. planner-1.`, maxAgentName)}
			}
			by, agent = name, name
		}
		repo, err := s.pickRepo(ctx, strings.TrimSpace(req.Repo), agent, true)
		if err != nil {
			return nil, err
		}
		b := s.ownList()
		if b == nil {
			return nil, &mcp.UserError{Msg: msgTasksNoDB}
		}
		out, err := write(s, ctx, b, repo, by, req)
		if err != nil {
			return nil, s.mcpTaskErr(repo, err)
		}
		return ownTaskOut{Repo: repo, apiOwnTask: out}, nil
	}
}

// mcpTaskErr is taskWriteErr for the connector: a refusal in its own
// words, else that the database didn't answer. The task's text is never
// logged.
func (s *Server) mcpTaskErr(repo string, err error) error {
	var tr *taskRefusal
	if errors.As(err, &tr) {
		return &mcp.UserError{Msg: tr.msg}
	}
	var te *route.TaskError
	if errors.As(err, &te) {
		return &mcp.UserError{Msg: te.Message}
	}
	s.Log.Warn("task list", "repo", repo, "err", err)
	return &mcp.UserError{Msg: msgTasksDBDown}
}

// msgTasksDBDown answers a task write the database didn't take.
const msgTasksDBDown = "Mergepace couldn't reach its database just now, so nothing changed. Try again in a minute."

// openOwnTask is repo's open task ref of the list b.
func openOwnTask(ctx context.Context, b *route.Builtin, repo, ref string) (route.Task, bool, error) {
	if !b.Owns(ref) {
		return route.Task{}, false, nil
	}
	tasks, err := b.Tasks(ctx, repo)
	if err != nil {
		return route.Task{}, false, err
	}
	for _, t := range tasks {
		if t.Ref == ref {
			return t, true, nil
		}
	}
	return route.Task{}, false, nil
}

// ownTaskAnswer is the answer to a write that did did to ref: the task as
// the list keeps it now (in, as sent, when it can't be read back), and a
// note when the list is off for repo, so its tasks aren't handed out.
func (s *Server) ownTaskAnswer(ctx context.Context, b *route.Builtin, repo, ref, did string, in route.TaskInput) apiOwnTask {
	out := apiOwnTask{Status: did, Ref: ref, Source: config.SourceBuiltin}
	if did == route.TaskWasIgnored {
		out.Note = "A task with this ref is done, so nothing changed: a done task is never opened again. Send another ref, or none and Mergepace makes one."
		return out
	}
	t, found, err := openOwnTask(ctx, b, repo, ref)
	if err != nil || !found {
		t = route.Task{Title: strings.TrimSpace(in.Title), URL: strings.TrimSpace(in.URL), Paths: in.Paths, DoneWhen: strings.TrimSpace(in.DoneWhen), Priority: in.Priority}
		out.What, out.After, out.HowToCheck = strings.TrimSpace(in.What), in.After, strings.TrimSpace(in.HowToCheck)
		out.NotInTask, out.Design = strings.TrimSpace(in.NotInTask), strings.TrimSpace(in.Design)
	} else {
		// The fields as the list keeps them, read back as an agent gets
		// them (route.Task.Form).
		f := t.Form()
		out.What, out.After, out.HowToCheck, out.NotInTask, out.Design = f.What, t.AfterRefs(), f.HowToCheck, f.NotInTask, f.Design
	}
	out.Title, out.URL, out.Paths, out.DoneWhen, out.Priority = t.Title, t.URL, t.Paths, t.DoneWhen, t.Priority
	if cfg, err := s.Router.ConfigOf(repo); err == nil && !cfg.SourceOn(config.SourceBuiltin) {
		out.Note = "Mergepace's list is off for this repository, so agents aren't given its tasks yet. Turn it on in Rules, under Where tasks come from."
	}
	return out
}

// taskWriteErr answers a refused or failed task write: the list's refusal
// with its own words, else 503 (the database didn't answer). The task's
// text is never logged.
func (s *Server) taskWriteErr(w http.ResponseWriter, repo string, err error) {
	var tr *taskRefusal
	if errors.As(err, &tr) {
		writeErr(w, tr.code, tr.msg)
		return
	}
	var te *route.TaskError
	if errors.As(err, &te) {
		switch te.Code {
		case route.TaskConflict:
			writeErr(w, http.StatusConflict, te.Message)
		case route.TaskNotFound:
			writeErr(w, http.StatusNotFound, te.Message)
		case route.TaskRate:
			w.Header().Set("Retry-After", "60")
			writeErr(w, http.StatusTooManyRequests, te.Message)
		default: // TaskInvalid, TaskFull: a limit the task or the list broke
			writeErr(w, http.StatusBadRequest, te.Message)
		}
		return
	}
	s.Log.Warn("task list", "repo", repo, "err", err)
	w.Header().Set("Retry-After", "60")
	writeErr(w, http.StatusServiceUnavailable, msgTasksDBDown)
}

// ---- A planner run's task (#627) --------------------------------------
//
// add_task with a planner run's start ID (tasks design, "Mergepace writes
// the planner's tasks"; #627): where an admin picked "Mergepace, in GitHub
// issues" under Rules › More › Where tasks come from, the planner sends a
// task's fields and Mergepace writes the task (internal/plannertask).
// Without a start ID, add_task adds to Mergepace's own list as before.
//
// The start ID is part of the agent's name, so it is no secret: it counts
// only with that start's own key (POST /api/v1/tasks with the planner's
// start key), or through the connector from the account that took the
// start with start_info, while the run is open. When Mergepace can't
// write, the planner gets the reason and nothing goes to another place.

const (
	// msgPlannerTaskWho refuses a start ID sent by anyone but its run.
	msgPlannerTaskWho = `"start_id" works only for the planner run Mergepace started: with that run's own start key, or through the connector from the account that took the start with start_info, while the run is open. Leave it out to add the task to Mergepace's list.`
	// msgPlannerTaskOnlyFields refuses a list field on a planner's task.
	msgPlannerTaskOnlyFields = `A planner run's task takes title, what, done_when, paths, after, how_to_check, not_in_task, design, lines and tier. Leave ref, url, priority and created_at out: the place it is written in gives the task its ref.`
	// msgPlannerTaskOff answers a start ID where no admin picked a place.
	msgPlannerTaskOff = "Nothing was written: in this repository the planner writes its own tasks (Rules › More › Where tasks come from). Open the task yourself, as your instructions say."
	// msgPlannerTaskUnread answers a start ID while the choice can't be read.
	msgPlannerTaskUnread = "Nothing was written: Mergepace couldn't read who writes this repository's planner tasks just now. Send the same task again in a minute."
	// msgPlannerTaskNoPaths is the note on a task written without Paths.
	msgPlannerTaskNoPaths = "It has no Paths, so it waits for a person before builders get it. Add its Paths with the planner's Paths step, or a person adds them."
)

// plannerFieldsOnly refuses start_id, lines and tier on a write of
// Mergepace's own list: they belong to a planner run's task, which add_task
// takes with start_id (add says the write is an add).
func (req taskWriteBody) plannerFieldsOnly(add bool) error {
	if strings.TrimSpace(req.StartID) == "" && req.Lines == nil && req.Tier == nil {
		return nil
	}
	if add {
		return &taskRefusal{http.StatusBadRequest, `"start_id", "lines" and "tier" are for a planner run's task, which Mergepace writes where an admin picked. Leave "lines" and "tier" out to add the task to Mergepace's list.`}
	}
	return &taskRefusal{http.StatusBadRequest, `"start_id", "lines" and "tier" are only for adding a planner run's task. Leave them out.`}
}

// fields is req as a planner's task.
func (req taskWriteBody) plannerFields() plannertask.Fields {
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	list := func(p *[]string) []string {
		if p == nil {
			return nil
		}
		return *p
	}
	return plannertask.Fields{Title: str(req.Title), What: str(req.What), DoneWhen: str(req.DoneWhen), HowToCheck: str(req.HowToCheck),
		NotInTask: str(req.NotInTask), Paths: list(req.Paths), After: list(req.After), Design: str(req.Design), Lines: list(req.Lines), Tier: str(req.Tier)}
}

// plannerTasks is what writing a planner run's task needs from the
// server (plannerTasksOf): its router, its writer of the git host's issues,
// the settings at levels, its clock and log.
type plannerTasks struct {
	router *route.Router
	issues route.StatusIssueWriter
	levels func(ctx context.Context, repo string) (*levelsRead, error)
	now    func() time.Time
	log    *slog.Logger
}

// plannerTasksOf is s's plannerTasks.
func plannerTasksOf(s *Server) plannerTasks {
	return plannerTasks{router: s.Router, issues: s.StatusIssues, now: s.Now, log: s.Log,
		levels: func(ctx context.Context, repo string) (*levelsRead, error) {
			return s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
		}}
}

// startLookup finds a start of repo (Server.lookupStart).
type startLookup func(ctx context.Context, repo, id string, may func(launcher.Start) (bool, error)) (launcher.Start, error)

// plannerTaskByKey is POST /api/v1/tasks with a start_id: only from that
// planner start's own key, while its run is open.
func plannerTaskByKey(r *http.Request, req taskWriteBody, lookup startLookup, p plannerTasks) (apiOwnTask, error) {
	id := strings.TrimSpace(req.StartID)
	c, ok := keyClaims(r)
	if !ok || c.Kind != agenttoken.KindStart || c.Role != agenttoken.RolePlanner || c.Start != id || !strings.EqualFold(c.Repo, req.Repo) {
		return apiOwnTask{}, &taskRefusal{http.StatusForbidden, msgPlannerTaskWho}
	}
	st, err := lookup(r.Context(), c.Repo, id, func(launcher.Start) (bool, error) { return true, nil })
	if err != nil || st.Role != launcher.RolePlanner || !st.Open(p.now()) {
		return apiOwnTask{}, &taskRefusal{http.StatusForbidden, msgPlannerTaskWho}
	}
	return p.write(r.Context(), st.Repo, st.ID, req)
}

// mcpTaskAdd is the connector's add_task: with a start_id, only from the
// account that took that planner start with start_info, while it is open
// (takenStart); without one, Mergepace's own list (mcpTaskWrite).
func mcpTaskAdd(s *Server) func(context.Context, json.RawMessage) (any, error) {
	list := s.mcpTaskWrite((*Server).putOwnTask)
	return func(ctx context.Context, args json.RawMessage) (any, error) {
		if len(args) > taskBodyMax {
			return nil, &mcp.UserError{Msg: msgTaskTooBig}
		}
		var req taskWriteBody
		if len(bytes.TrimSpace(args)) > 0 {
			if err := decodeTaskBody(bytes.NewReader(args), &req); err != nil {
				return nil, &mcp.UserError{Msg: err.msg}
			}
		}
		id := strings.TrimSpace(req.StartID)
		if id == "" {
			return list(ctx, args)
		}
		u := mcpUser(ctx)
		if u == nil || u.ID == 0 {
			return nil, &mcp.UserError{Msg: signInAgain}
		}
		repo := strings.TrimSpace(req.Repo)
		if !validStartID(id) || (repo != "" && !validRepo(repo)) {
			return nil, &mcp.UserError{Msg: msgPlannerTaskWho}
		}
		st, err := s.takenStart(ctx, u, repo, id, "have Mergepace write its tasks", ". "+msgPlannerTaskWho, launcher.RolePlanner)
		if err != nil {
			return nil, err
		}
		out, err := plannerTasksOf(s).write(ctx, st.Repo, st.ID, req)
		if err != nil {
			return nil, s.mcpTaskErr(st.Repo, err)
		}
		return ownTaskOut{Repo: st.Repo, apiOwnTask: out}, nil
	}
}

// write writes req, a task of the planner start start of repo (already
// checked to be that run's own), in the place an admin picked. Every
// refusal is a *taskRefusal.
func (p plannerTasks) write(ctx context.Context, repo, start string, req taskWriteBody) (apiOwnTask, error) {
	if strings.TrimSpace(req.Ref) != "" || req.URL != nil || req.Priority != nil || req.CreatedAt != nil {
		return apiOwnTask{}, &taskRefusal{http.StatusBadRequest, msgPlannerTaskOnlyFields}
	}
	place, err := p.place(ctx, repo)
	if err != nil {
		p.log.Warn("planner tasks: reading where they are written", "repo", repo, "err", err)
		return apiOwnTask{}, &taskRefusal{http.StatusServiceUnavailable, msgPlannerTaskUnread}
	}
	if place == "" {
		return apiOwnTask{}, &taskRefusal{http.StatusConflict, msgPlannerTaskOff}
	}
	cfg, err := p.router.ConfigOf(repo)
	if err != nil {
		return apiOwnTask{}, &taskRefusal{http.StatusServiceUnavailable, msgPlannerTaskUnread}
	}
	host, _ := p.issues.(plannertask.Host)
	wr := plannertask.Writer{Store: p.router.PlannerTasks, Host: host, Place: config.PlannerTasksPlaceTitle(place),
		Labels: plannertask.Labels{Task: cfg.Tasks.Label, Strong: cfg.Tasks.StrongLabel, Light: cfg.Tasks.LightLabel},
		Known:  p.known, Now: p.now}
	f := req.plannerFields()
	ref, err := wr.Write(ctx, repo, start, f)
	if err != nil {
		return apiOwnTask{}, plannerRefusal(err)
	}
	t, _, _ := f.Form()
	out := apiOwnTask{Status: route.TaskWasAdded, Ref: ref, Title: t.Title, Paths: t.PathNames(), DoneWhen: t.DoneWhenText(route.BuiltinDoneWhenMax),
		What: strings.TrimSpace(f.What), After: t.After, HowToCheck: strings.TrimSpace(f.HowToCheck), NotInTask: strings.TrimSpace(f.NotInTask),
		Design: strings.TrimSpace(f.Design), Source: place}
	if len(t.Paths) == 0 {
		out.Note = msgPlannerTaskNoPaths
	}
	return out, nil
}

// plannerRefusal is a plannertask refusal as a task write's answer.
func plannerRefusal(err error) error {
	var rf *plannertask.Refusal
	if !errors.As(err, &rf) {
		return &taskRefusal{http.StatusServiceUnavailable, "Mergepace couldn't write the task just now. Send the same task again in a minute: nothing is opened twice."}
	}
	code := http.StatusServiceUnavailable
	switch rf.Code {
	case plannertask.CodeInvalid:
		code = http.StatusBadRequest
	case plannertask.CodeNotPlanner:
		code = http.StatusForbidden
	case plannertask.CodeLimit, plannertask.CodeTaken, plannertask.CodeCantWrite:
		code = http.StatusConflict
	}
	return &taskRefusal{code, rf.Msg}
}

// place is where Mergepace writes repo's planner tasks: the place an
// admin picked while its source is on, "" when the planner writes them.
// An error when the settings can't be read: nothing is written then.
func (p plannerTasks) place(ctx context.Context, repo string) (string, error) {
	if p.router == nil {
		return "", errors.New("no router")
	}
	cfg, err := p.router.ConfigOf(repo)
	if err != nil {
		return "", err
	}
	lv, err := p.levels(ctx, repo)
	if err != nil {
		return "", err
	}
	if lv == nil {
		return cfg.PlannerTasksPlace(), nil
	}
	return levels.PlannerTasksPlace(lv.eff, cfg), nil
}

// writes says whether the planner's role text tells it to send its tasks
// with add_task: an admin picked a place, and this server can write
// there. Anything it can't read says no, so the planner writes its own
// tasks as before.
func (p plannerTasks) writes(ctx context.Context, repo string) bool {
	if _, ok := p.issues.(plannertask.Host); !ok || p.router == nil || p.router.PlannerTasks == nil {
		return false
	}
	place, err := p.place(ctx, repo)
	return err == nil && place != ""
}

// known keeps, of refs, the ones a task source of repo has
// (route.Router.KnownRefs), for an After line.
func (p plannerTasks) known(ctx context.Context, repo string, refs []string) ([]string, error) {
	known, err := p.router.KnownRefs(ctx, repo, refs)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(known))
	for _, k := range known {
		out = append(out, k.Ref)
	}
	return out, nil
}
