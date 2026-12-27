package web

// The Report's "Make one task" (#34; docs/design/stats/README.md, "Rule
// 26's \"Make one task\" confirm step"). Rule 26 (one_file_tasks) advises
// doing many mechanical tasks of one kind in one folder as one task. For a
// person with write access its suggestion gets a "Make one task" button,
// which opens a confirm page with the draft: a title, the old tasks' Paths
// joined, their Done when lines, and the old tasks ticked. Nothing is
// saved before "Make the task".
//
// The new task goes where the old ones are: a GitHub issue with the task
// label when every old one is an issue and this server writes issues,
// otherwise a task on Mergepace's own list. The old ones: own tasks close
// as "Joined into <new>"; issues get a comment and close when Mergepace
// may write them; any it can't close are set aside (never handed out,
// route/joined.go) and one Needs you item lists them. Undo, for 7 days,
// closes the new task and opens or releases the old ones.

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/taskform"
	"github.com/mergepace/mergepace/internal/web/weekrows"
)

// MadeTaskStore keeps the tasks made with "Make one task": *store.DB is one.
type MadeTaskStore interface {
	SaveMadeTask(ctx context.Context, m store.MadeTask) (int64, error)
	MadeTasksSince(ctx context.Context, repo string, since time.Time) ([]store.MadeTask, error)
	MadeTasksSetAside(ctx context.Context, repo string) ([]store.MadeTask, error)
	UndoMadeTask(ctx context.Context, repo string, id int64, now time.Time) (store.MadeTask, bool, error)
	CloseJoinedOwnTasks(ctx context.Context, repo string, refs []string, by string, now time.Time) ([]string, error)
	ReopenJoinedOwnTasks(ctx context.Context, repo string, refs []string, by string, now time.Time) ([]string, error)
}

var _ MadeTaskStore = (*store.DB)(nil)

// joinWriter is what "Make one task" writes issues with: github.IssueWriter
// is one. A server whose issue writer can't do all of it writes no issue:
// the new task is an own task, and issues are set aside.
type joinWriter interface {
	OpenIssue(ctx context.Context, owner, name, title, body string, labels []string) (int, error)
	AddComment(ctx context.Context, owner, name string, number int, body string) error
	CloseIssue(ctx context.Context, owner, name string, number int) error
	ReopenIssue(ctx context.Context, owner, name string, number int) error
}

// Where the button and the page post.
const (
	makeTaskPath     = "/report/make-task"
	makeTaskUndoPath = "/report/make-task/undo"
	makeTaskFormMax  = 16 << 10
	makeTaskDoneMax  = 9000 // bytes of Done when joined, under the own list's 10,000
	makeTaskWrite    = 30 * time.Second
)

// What the page and the posts say.
const (
	msgMakeTaskGone     = "There's nothing to join here any more: the tasks changed since the Report was read. Go back to the Report to see what it suggests now."
	msgMakeTaskTooFew   = "Tick at least two tasks to join, then press Make the task again. Nothing was changed."
	msgMakeTaskNoStore  = "Making one task needs the database, and this server has none, so nothing was changed. Whoever runs this server can add one (DATABASE_URL)."
	msgMakeTaskNoList   = "Mergepace's own task list isn't available on this server, so nothing was changed. Whoever runs this server can add the database (DATABASE_URL)."
	msgMakeTaskFailed   = "Couldn't make the task just now, so nothing was changed. Try again in a minute."
	msgMakeTaskIssue    = "GitHub didn't open the new issue, so nothing was changed. Check that the GitHub App may write issues, then try again."
	msgMakeTaskNotOK    = "The new task %s is opened, but Mergepace couldn't save that you approved it, so agents won't take it yet. The old tasks are left as they are. Take the task label off %s and add it again, then close the old ones by hand."
	msgMakeTaskNotSaved = "The new task %s is made, but Mergepace couldn't save it for Undo. Close it by hand if you want it gone."
	msgMakeTaskUndoGone = "Undo isn't offered for this task any more: it was undone already, or it is more than 7 days old."
	msgMakeTaskUndoFail = "Couldn't undo that just now, so nothing changed. Try again in a minute."
	msgMakeTaskUndoOpen = "The old tasks are back, but GitHub didn't close the new issue %s, so it can still be handed out. Close it on GitHub to finish the undo."
)

// makeTaskOld is one old task on the confirm page.
type makeTaskOld struct {
	Ref, Title, Href string
	Ticked           bool
}

// makeTaskView is the confirm page.
type makeTaskView struct {
	Repo, Folder, Kind string
	Title              string
	Paths              []string
	DoneWhen           []string
	Olds               []makeTaskOld
	// AsIssue: the new task is a GitHub issue with the task label (Label).
	AsIssue bool
	Label   string
	// OwnOff: the new task goes on Mergepace's own list, which this
	// repository doesn't hand out from yet.
	OwnOff bool
	// May: the viewer may press Make the task; Why says why not.
	May  bool
	Why  string
	Gone string // the draft is gone (msgMakeTaskGone)
	Back string // the Report
	Post string // where Make the task posts
	// Error is why the last press changed nothing.
	Error string
}

// makeTaskKind is the kind of mechanical change rule 26's sentence names
// ("file splits" in "34 tasks are file splits in internal/web: …"), ""
// when it doesn't fit.
func makeTaskKind(sentence, folder string) string {
	_, rest, ok := strings.Cut(sentence, " tasks are ")
	if !ok {
		return ""
	}
	kind, _, ok := strings.Cut(rest, " in "+folder+":")
	if !ok {
		return ""
	}
	return kind
}

// makeTaskFolder is the folder in a suggestion's numbers ("Folder: x").
func makeTaskFolder(details []string) string {
	for _, d := range details {
		if f, ok := strings.CutPrefix(d, "Folder: "); ok {
			return f
		}
	}
	return ""
}

// makeTaskHref is the button's address for repo's rule 26 suggestion.
func makeTaskHref(repo, folder, kind string) string {
	return repoPath(repo) + makeTaskPath + "?" + url.Values{"folder": {folder}, "kind": {kind}}.Encode()
}

// makeTaskTasks is repo's open tasks as the confirm page reads them: the
// router's list as last read (never a new read), or, with none read since
// this server started, the Report's saved facts.
func (s *Server) makeTaskTasks(r *http.Request, repo string) []route.Task {
	if s.Router != nil {
		if c := s.Router.CachedTasks(repo); c != nil {
			return c
		}
	}
	f, _ := s.reportFactsFor(r, repo)
	out := make([]route.Task, 0, len(f.OpenTasks))
	for _, t := range f.OpenTasks {
		out = append(out, route.Task{Ref: t.Ref, Title: t.Title, Paths: t.Paths})
	}
	return out
}

// makeTaskDraft is the draft for folder and kind from tasks, with rule 26
// worked out again on them; nil when it no longer suggests that group.
func (s *Server) makeTaskDraft(repo, folder, kind string, tasks []route.Task) *makeTaskView {
	flow := make([]stats.FlowTask, 0, len(tasks))
	byRef := map[string]route.Task{}
	for _, t := range tasks {
		flow = append(flow, stats.FlowTask{Ref: t.Ref, Title: t.Title, Paths: t.Paths})
		byRef[t.Ref] = t
	}
	for _, sg := range stats.Suggest(stats.SuggestInput{OpenTasks: flow}) {
		if sg.ID != stats.SuggestOneFileTasks || sg.NewTask == nil {
			continue
		}
		f := ""
		for _, n := range sg.Numbers {
			if n.Label == "Folder" {
				f = n.Value
			}
		}
		if f != folder || makeTaskKind(sg.Sentence, f) != kind {
			return nil
		}
		v := &makeTaskView{Repo: repo, Folder: folder, Kind: kind, Title: sg.NewTask.Title, Paths: sg.NewTask.Paths,
			Back: weekrows.At(repoPath(repo), 0, "change"), Post: repoPath(repo) + makeTaskPath}
		for _, ref := range sg.NewTask.Close {
			t := byRef[ref]
			v.Olds = append(v.Olds, makeTaskOld{Ref: ref, Title: t.Title, Href: s.taskHref(repo, t), Ticked: true})
			if w := doneWhenOf(t); w != "" {
				v.DoneWhen = append(v.DoneWhen, ref+": "+w)
			}
		}
		if len(v.Olds) > store.MadeTaskOldsMax {
			v.Olds = v.Olds[:store.MadeTaskOldsMax]
		}
		return v
	}
	return nil
}

// doneWhenMax bounds one old task's Done when in the draft.
const doneWhenMax = 500

// doneWhenOf is t's Done when on one line: its own field, or, for a task
// whose source keeps it in the body (an issue), the "Done when" line of
// the body and the lines under it up to a blank line. "" when it has none.
// It is outside text: shown and passed on as data only.
func doneWhenOf(t route.Task) string {
	w := strings.TrimSpace(t.DoneWhen)
	if w == "" {
		var lines []string
		in := false
		for _, l := range strings.Split(t.BodyText(), "\n") {
			l = strings.TrimSpace(l)
			if !in {
				if rest, ok := cutFold(l, "done when"); ok {
					in = true
					lines = append(lines, strings.TrimLeft(rest, ": "))
				}
				continue
			}
			if l == "" {
				break
			}
			lines = append(lines, l)
		}
		w = strings.Join(lines, " ")
	}
	w = strings.Join(strings.Fields(w), " ")
	if len(w) > doneWhenMax {
		w = strings.ToValidUTF8(w[:doneWhenMax], "") + "…"
	}
	return w
}

// cutFold is strings.CutPrefix, ignoring case.
func cutFold(s, prefix string) (string, bool) {
	if len(s) < len(prefix) || !strings.EqualFold(s[:len(prefix)], prefix) {
		return s, false
	}
	return s[len(prefix):], true
}

// taskHref is where a task is read: its issue, its link, or the own list.
func (s *Server) taskHref(repo string, t route.Task) string {
	if n := issueOf(t.Ref); n > 0 {
		return issueURL(linksOf(s), repo, n)
	}
	if strings.HasPrefix(t.URL, "https://") || strings.HasPrefix(t.URL, "http://") {
		return t.URL
	}
	return repoPath(repo) + "/tasks"
}

// joinIssues is the issue writer when this server writes issues, else nil.
func (s *Server) joinIssues() joinWriter {
	if s.StatusIssues == nil {
		return nil
	}
	w, _ := s.StatusIssues.(joinWriter)
	return w
}

// placeFor says where the new task goes for olds: an issue when every one
// is an issue and this server writes issues (with the task label), else
// an own task (OwnOff when the repository doesn't hand them out yet).
func (s *Server) placeFor(ctx context.Context, repo string, v *makeTaskView, olds []string) {
	v.AsIssue, v.Label, v.OwnOff = false, "", false
	label, _ := s.plannerLabels(repo)
	all := len(olds) > 0
	for _, ref := range olds {
		all = all && issueOf(ref) > 0
	}
	if all && s.joinIssues() != nil && strings.TrimSpace(label) != "" {
		v.AsIssue, v.Label = true, label
		return
	}
	if cfg, err := s.repoConfigSaved(ctx, repo); err == nil {
		v.OwnOff = !cfg.SourceOn(config.SourceBuiltin)
	}
}

// reportMakeTask is the confirm page (GET): the draft, and Make the task
// for those who may write tasks. It reads no outside service.
func (s *Server) reportMakeTask(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	v := s.makeTaskDraft(repo, q.Get("folder"), q.Get("kind"), s.makeTaskTasks(r, repo))
	s.renderMakeTask(w, r, repo, v, "", http.StatusOK)
}

func (s *Server) renderMakeTask(w http.ResponseWriter, r *http.Request, repo string, v *makeTaskView, problem string, code int) {
	if v == nil {
		v = &makeTaskView{Repo: repo, Gone: msgMakeTaskGone, Back: weekrows.At(repoPath(repo), 0, "change")}
	} else {
		var olds []string
		for _, o := range v.Olds {
			olds = append(olds, o.Ref)
		}
		s.placeFor(r.Context(), repo, v, olds)
		signedIn, may := s.writeShown(r.Context(), r, repo)
		switch {
		case !signedIn:
			v.Why = "Sign in with GitHub to make this task: only people with write access to " + repo + " can."
		case !may:
			v.Why = "Only people with write access to " + repo + " can make this task. Ask someone who has it."
		}
		v.May = v.Why == ""
	}
	v.Error = problem
	d := s.page(r, pageData{Title: "Make one task in " + repo, Repo: repo, Tab: tabReport, MakeTask: v})
	if s.renderHX(w, r, "report_maketask", "maketaskblock", d) {
		return
	}
	if code != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(code)
	}
	s.render(w, "report_maketask", "layout.html", d)
}

// makeTaskBody is the new issue's body, in the one task layout
// (taskform.Write): what it joins, the Done when lines, then the Paths line
// Mergepace reads. The old tasks' lines are outside text: each starts with
// its task's ref, so none can start a label.
func makeTaskBody(v *makeTaskView, olds []string, by string) string {
	t := taskform.Task{
		Title: v.Title,
		What:  "Joins " + strings.Join(olds, ", ") + ": " + v.Kind + " in " + v.Folder + ", made from the Report's suggestion by " + pagePauseBy(by) + ".",
	}
	t.DoneWhen = slices.Clone(v.DoneWhen)
	for _, p := range v.Paths {
		t.Paths = append(t.Paths, taskform.Path{Name: p})
	}
	t.DoneWhen = append(t.DoneWhen, "Every task it joins is done.")
	body, err := taskform.Write(t)
	if err != nil {
		// Only a title or a path the writer can't read back is left: the
		// issue is still made, plain, and a person adds the files.
		t.Paths = nil
		t.What = "Joins " + strings.Join(olds, ", ") + "."
		body, _ = taskform.Write(t)
	}
	return body
}

// makeTaskDoneWhen is the new own task's Done when.
func makeTaskDoneWhen(v *makeTaskView) string {
	lines := append(slices.Clone(v.DoneWhen), "Every task it joins is done.")
	out := ""
	for _, l := range lines {
		if len(out)+len(l)+3 > makeTaskDoneMax {
			break
		}
		out += "- " + l + "\n"
	}
	return strings.TrimSpace(out)
}

// reportMakeTaskPost is Make the task: a person with write access (asked
// fresh), the ticked old tasks of the draft as it is now, then the new
// task, the old ones closed or set aside, and the row kept for Undo.
func (s *Server) reportMakeTaskPost(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, makeTaskFormMax)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	who, ok := s.personWith(w, r, repo, personAct{doing: "Making one task", do: "make this task"})
	if !ok {
		return
	}
	v := s.makeTaskDraft(repo, r.PostFormValue("folder"), r.PostFormValue("kind"), s.makeTaskTasks(r, repo))
	if v == nil {
		s.renderMakeTask(w, r, repo, nil, "", http.StatusConflict)
		return
	}
	ticked := map[string]bool{}
	for _, ref := range r.PostForm["task"] {
		ticked[ref] = true
	}
	var olds []string
	for i := range v.Olds {
		v.Olds[i].Ticked = ticked[v.Olds[i].Ref]
		if v.Olds[i].Ticked {
			olds = append(olds, v.Olds[i].Ref)
		}
	}
	if len(olds) < 2 {
		s.renderMakeTask(w, r, repo, v, msgMakeTaskTooFew, http.StatusBadRequest)
		return
	}
	// Only the ticked ones' Done when lines go in.
	v.DoneWhen = slices.DeleteFunc(v.DoneWhen, func(l string) bool {
		ref, _, _ := strings.Cut(l, ": ")
		return !ticked[ref]
	})
	if s.MadeTasks == nil {
		s.renderMakeTask(w, r, repo, v, msgMakeTaskNoStore, http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), makeTaskWrite)
	defer cancel()
	s.placeFor(ctx, repo, v, olds)
	owner, name, _ := strings.Cut(repo, "/")
	iw := s.joinIssues()
	// The new task first: nothing else changes when it can't be made.
	var ref string
	if v.AsIssue {
		body := makeTaskBody(v, olds, who.Login)
		n, err := iw.OpenIssue(ctx, owner, name, v.Title, body, []string{v.Label})
		if err != nil {
			s.Log.Warn("make one task: opening the issue", "repo", repo, "err", err)
			s.renderMakeTask(w, r, repo, v, msgMakeTaskIssue, http.StatusServiceUnavailable)
			return
		}
		ref = "#" + strconv.Itoa(n)
		if err := s.approveOpened(ctx, repo, n, body, who.Login); err != nil {
			s.Log.Warn("make one task: saving the new issue as approved", "repo", repo, "ref", ref, "err", err)
			s.renderMakeTask(w, r, repo, v, fmt.Sprintf(msgMakeTaskNotOK, ref, ref), http.StatusServiceUnavailable)
			return
		}
	} else {
		b := s.ownList()
		if b == nil {
			s.renderMakeTask(w, r, repo, v, msgMakeTaskNoList, http.StatusServiceUnavailable)
			return
		}
		res, err := b.Put(ctx, repo, who.Login, route.TaskInput{Title: v.Title, Paths: v.Paths, DoneWhen: makeTaskDoneWhen(v)})
		if err != nil {
			s.Log.Warn("make one task: adding the own task", "repo", repo, "err", err)
			s.renderMakeTask(w, r, repo, v, msgMakeTaskFailed, http.StatusServiceUnavailable)
			return
		}
		ref = res.Ref
	}
	m := store.MadeTask{Repo: repo, Ref: ref, Title: v.Title, By: who.Login, MadeAt: s.Now()}
	m.Olds = s.joinOlds(ctx, repo, m, v, olds, iw)
	if _, err := s.MadeTasks.SaveMadeTask(ctx, m); err != nil {
		s.Log.Warn("make one task: saving it for Undo", "repo", repo, "ref", ref, "err", err)
		s.renderMakeTask(w, r, repo, v, fmt.Sprintf(msgMakeTaskNotSaved, ref), http.StatusServiceUnavailable)
		return
	}
	s.Log.Info("make one task", "repo", repo, "by", who.Login, "ref", ref, "olds", len(olds))
	if s.Router != nil {
		s.Router.Invalidate(repo)
	}
	goTo(w, r, repoPath(repo)+"/report?made=1&open="+weekrows.Suggestion+"#made")
}

// joinOlds closes or sets aside each of olds for m, and says what was done
// with each: own tasks close as joined; issues get a comment and close
// when iw writes them; anything else, or a close that fails, is set aside.
func (s *Server) joinOlds(ctx context.Context, repo string, m store.MadeTask, v *makeTaskView, olds []string, iw joinWriter) []store.MadeOld {
	titles := map[string]string{}
	for _, o := range v.Olds {
		titles[o.Ref] = o.Title
	}
	out := make([]store.MadeOld, 0, len(olds))
	how := map[string]string{}
	var own []string
	if b := s.ownList(); b != nil {
		for _, ref := range olds {
			if b.Owns(ref) {
				own = append(own, ref)
			}
		}
	}
	if len(own) > 0 {
		closed, err := s.MadeTasks.CloseJoinedOwnTasks(ctx, repo, own, m.JoinedBy(), m.MadeAt)
		if err != nil {
			s.Log.Warn("make one task: closing own tasks", "repo", repo, "err", err)
		}
		for _, ref := range closed {
			how[ref] = store.MadeClosedOwn
		}
	}
	owner, name, _ := strings.Cut(repo, "/")
	for _, ref := range olds {
		if how[ref] == "" && iw != nil {
			if n := issueOf(ref); n > 0 {
				line := "Joined into " + m.Ref + " in Mergepace by " + pagePauseBy(m.By) + " (" + v.Kind + " in " + v.Folder + " done as one task)."
				if err := iw.AddComment(ctx, owner, name, n, line); err == nil {
					if err := iw.CloseIssue(ctx, owner, name, n); err == nil {
						how[ref] = store.MadeClosedIssue
						if s.Router != nil {
							s.Router.DropTask(repo, n)
						}
					} else {
						s.Log.Warn("make one task: closing an issue", "repo", repo, "issue", n, "err", err)
					}
				} else {
					s.Log.Warn("make one task: commenting on an issue", "repo", repo, "issue", n, "err", err)
				}
			}
		}
		if how[ref] == "" {
			how[ref] = store.MadeSetAside
		}
		out = append(out, store.MadeOld{Ref: ref, Title: titles[ref], How: how[ref]})
	}
	return out
}

// reportMade is one "Made #N from 5 tasks · Undo" line on the Report.
type reportMade struct {
	ID      int64
	Text    string
	Href    string
	CanUndo bool
	Undo    string
}

// UndoAction is the line's Undo: a plain post.
func (m reportMade) UndoAction() *uiAction {
	u := uiPostAction("Undo", m.Undo, "id", strconv.FormatInt(m.ID, 10))
	u.Plain = true
	return u
}

// withMakeTask adds "Make one task" to v's rule 26 suggestion and the
// "Made #N from 5 tasks · Undo" lines of the last 7 days, for the person
// on r: the button and Undo only for people with write access (the press
// asks again). It reads only the database.
func (s *Server) withMakeTask(r *http.Request, repo string, v *reportStatsView) {
	if v == nil {
		return
	}
	may := func() bool { _, ok := s.writeShown(r.Context(), r, repo); return ok }
	asked, can := false, false
	writer := func() bool {
		if !asked {
			asked, can = true, may()
		}
		return can
	}
	for _, list := range [][]reportSuggestion{v.Suggestions, v.More} {
		for i := range list {
			sg := &list[i]
			if sg.id != stats.SuggestOneFileTasks || sg.Done {
				continue
			}
			folder := makeTaskFolder(sg.Details)
			kind := makeTaskKind(sg.Sentence, folder)
			if folder != "" && kind != "" && writer() {
				sg.MakeTask = makeTaskHref(repo, folder, kind)
			}
		}
	}
	if s.MadeTasks == nil {
		return
	}
	now := s.Now()
	list, err := s.MadeTasks.MadeTasksSince(r.Context(), repo, now.Add(-store.MadeTaskUndoFor))
	if err != nil {
		s.Log.Warn("make one task: reading the tasks made", "repo", repo, "err", err)
		return
	}
	for _, m := range list {
		if !m.UndoneAt.IsZero() {
			continue
		}
		v.Made = append(v.Made, reportMade{ID: m.ID, Text: "Made " + m.Ref + " from " + plural(len(m.Olds), "task", "tasks"),
			Href: s.taskHref(repo, route.Task{Ref: m.Ref}), CanUndo: writer(), Undo: repoPath(repo) + makeTaskUndoPath})
	}
}

// reportMakeTaskUndo is Undo: within 7 days, by a person with write
// access (asked fresh). The new task closes (an issue gets a comment);
// own tasks closed as joined open again, issues closed reopen with a
// comment, and those set aside are released.
func (s *Server) reportMakeTaskUndo(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	who, ok := s.personWith(w, r, repo, personAct{doing: "Undoing a task you made", do: "undo it"})
	if !ok {
		return
	}
	if s.MadeTasks == nil {
		http.Error(w, msgMakeTaskNoStore, http.StatusServiceUnavailable)
		return
	}
	id, err := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, msgMakeTaskUndoGone, http.StatusConflict)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), makeTaskWrite)
	defer cancel()
	now := s.Now()
	m, ok, err := s.MadeTasks.UndoMadeTask(ctx, repo, id, now)
	switch {
	case err != nil:
		s.Log.Warn("make one task: undo", "repo", repo, "err", err)
		http.Error(w, msgMakeTaskUndoFail, http.StatusServiceUnavailable)
		return
	case !ok:
		http.Error(w, msgMakeTaskUndoGone, http.StatusConflict)
		return
	}
	owner, name, _ := strings.Cut(repo, "/")
	iw := s.joinIssues()
	// The new task closes. If its issue can't be closed, it stays handed
	// out and the person is told which one it is.
	stillOpen := false
	if n := issueOf(m.Ref); n > 0 {
		if iw == nil {
			stillOpen = true
		} else {
			if err := iw.AddComment(ctx, owner, name, n, "Undone in Mergepace by "+pagePauseBy(who.Login)+": the tasks it joined are back."); err != nil {
				s.Log.Warn("make one task: undo comment", "repo", repo, "issue", n, "err", err)
			}
			if err := iw.CloseIssue(ctx, owner, name, n); err != nil {
				s.Log.Warn("make one task: undo closing the new issue", "repo", repo, "issue", n, "err", err)
				stillOpen = true
			}
		}
		if s.Router != nil && !stillOpen {
			s.Router.DropTask(repo, n)
		}
	} else if b := s.ownList(); b != nil {
		if err := b.Remove(ctx, repo, who.Login, m.Ref); err != nil {
			s.Log.Warn("make one task: undo removing the new task", "repo", repo, "ref", m.Ref, "err", err)
		}
	}
	// The old ones open again, or are released (undone_at already did that).
	var own []string
	for _, o := range m.Olds {
		switch o.How {
		case store.MadeClosedOwn:
			own = append(own, o.Ref)
		case store.MadeClosedIssue:
			n := issueOf(o.Ref)
			if iw == nil || n <= 0 {
				continue
			}
			if err := iw.ReopenIssue(ctx, owner, name, n); err != nil {
				s.Log.Warn("make one task: undo reopening an issue", "repo", repo, "issue", n, "err", err)
				continue
			}
			if err := iw.AddComment(ctx, owner, name, n, "No longer joined into "+m.Ref+": undone in Mergepace by "+pagePauseBy(who.Login)+"."); err != nil {
				s.Log.Warn("make one task: undo comment", "repo", repo, "issue", n, "err", err)
			}
			if s.Router != nil {
				s.Router.RestoreTask(repo, n)
			}
		}
	}
	if len(own) > 0 {
		if _, err := s.MadeTasks.ReopenJoinedOwnTasks(ctx, repo, own, m.JoinedBy(), now); err != nil {
			s.Log.Warn("make one task: undo reopening own tasks", "repo", repo, "err", err)
		}
	}
	if s.Router != nil {
		s.Router.Invalidate(repo)
	}
	if stillOpen {
		s.Log.Warn("make one task undone, new issue still open", "repo", repo, "by", who.Login, "ref", m.Ref)
		http.Error(w, fmt.Sprintf(msgMakeTaskUndoOpen, m.Ref), http.StatusBadGateway)
		return
	}
	s.Log.Info("make one task undone", "repo", repo, "by", who.Login, "ref", m.Ref)
	http.Redirect(w, r, repoPath(repo)+"/report?undone=1&open="+weekrows.Suggestion+"#change", http.StatusSeeOther)
}
