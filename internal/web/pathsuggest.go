package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/pathsuggest"
	"github.com/mergepace/mergepace/internal/route"
)

// Suggested files (#4123; ui design, "Setup in the fewest steps, and the
// same everywhere", §4): an Up next task with no Paths line shows
// "Suggested files: …" from its text and the repository's tree in the tree
// cache, with one "Use these" button. A push makes that tree out of date:
// the background read of the cards, and the press, read it again at low
// priority, once per head (cachedRiskyTree); a page request never waits
// for it (#632). Pressing it, with write access
// asked fresh, keeps the files as the task's paths in the database
// (route.Router.KeepPaths); nothing is written to the repository. The
// suggestion is worked out again from Mergepace's own copy of the task and
// tree on the press, never taken from the form, and must still be what the
// person saw: the suggestion alone never sets anything.

// useFilesPath is the "Use these" button's address under /r/{owner}/{name}.
const useFilesPath = "/tasks/use-files"

// What "Use these" answers when it can't keep the files.
const (
	useFilesKeys     = "Only a person on Mergepace's pages can choose a task's files: access keys, the server-wide access key and the connector can't. Open the repository's Today page and press Use these."
	useFilesNoDB     = "This server keeps no database, so suggested files can't be kept. Whoever runs it sets DATABASE_URL; until then, add a Paths line to the task."
	useFilesGone     = "That task has files now, or isn't up next any more, so nothing changed."
	useFilesChanged  = "The suggested files changed since the page was shown, so nothing was kept. Look at them again and press Use these."
	useFilesNoTree   = "Mergepace can't see this repository's files just now, so nothing was kept. Try again in a minute."
	useFilesNotSaved = "Couldn't keep the files just now, so the task is as it was. Try again in a minute."
)

// historyWait bounds the read of a repository's saved merges for suggested
// files (#6233); past it the suggestion is the text-only one.
const historyWait = 3 * time.Second

// savedMerges is repo's saved merges (newest first) for the history part of
// suggested files, or nil when none are kept, the store is off or the read
// fails: the suggestion is then exactly the text-only one. It reads only
// Mergepace's own database, never the code host.
func (s *Server) savedMerges(ctx context.Context, repo string) []pathsuggest.Merge {
	if s.MergedFiles == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(historyWait))
	defer cancel()
	m, err := s.MergedFiles.MergedFiles(ctx, repo)
	if err != nil {
		s.Log.Warn("suggested files: saved merges", "repo", repo, "err", err)
		return nil
	}
	return m
}

// suggestedPicks is task's suggested files: the files its text names, then
// the files that usually change with them in merges (#6233), each with its
// source. Today and "Use these" both call it, so they agree.
func suggestedPicks(t route.Queued, tree *codehost.Tree, merges []pathsuggest.Merge) []pathsuggest.Pick {
	p := pathsuggest.Suggest(t.Title, t.SuggestText(), tree.Folders, tree.Files)
	if len(p) == 0 {
		return nil
	}
	return pathsuggest.WithHistory(p, merges, tree.Files)
}

// suggestFiles is each of queue's tasks' suggested files, in the same
// order (nil where there is none: a Paths line, kept paths, nothing found,
// or no tree kept for repo), or nil when none has any; and who suggested
// them ("" for Mergepace's own, from the task's text). A task whose text
// names nothing shows the helper's waiting suggestion, and with none the
// helper is asked in the background (taskfiles_today.go).
func (s *Server) suggestFiles(ctx context.Context, repo string, queue []route.Queued) (out [][]string, by []string) {
	var tree *codehost.Tree
	var merges []pathsuggest.Merge
	var none []int // tasks whose own text names nothing
	put := func(i int, files []string, who string) {
		if out == nil {
			out, by = make([][]string, len(queue)), make([]string, len(queue))
		}
		out[i], by[i] = files, who
	}
	for i, t := range queue {
		if !t.NoPathsLine() {
			continue
		}
		if tree == nil {
			c, ok := s.cachedRiskyTree(ctx, repo)
			if !ok {
				return nil, nil
			}
			tree = c.Tree
			merges = s.savedMerges(context.Background(), repo)
		}
		p := pathsuggest.PickPaths(suggestedPicks(t, tree, merges))
		if len(p) == 0 {
			none = append(none, i)
			continue
		}
		put(i, p, "")
	}
	if len(none) == 0 || !s.taskFilesOn(repo) {
		return out, by
	}
	waiting, ok := s.waitingTaskFiles(context.Background(), repo)
	if !ok {
		return out, by // not known what was suggested before: ask nothing
	}
	var ask []route.Queued
	for _, i := range none {
		t := queue[i]
		if files, who := helperFiles(waiting[t.Ref], tree); len(files) > 0 {
			put(i, files, who)
		} else if len(waiting[t.Ref]) == 0 {
			ask = append(ask, t)
		}
	}
	s.askTaskFilesSoon(repo, ask, tree, merges)
	return out, by
}

// SuggestedFiles is Up next task i's suggested files; nil for none.
func (d liveData) SuggestedFiles(i int) []string {
	if i < 0 || i >= len(d.Suggested) {
		return nil
	}
	return d.Suggested[i]
}

// SuggestedFilesBy is who suggested task i's files ("the hosted model"); ""
// when Mergepace found them in the task's own text.
func (d liveData) SuggestedFilesBy(i int) string {
	if i < 0 || i >= len(d.SuggestedBy) {
		return ""
	}
	return d.SuggestedBy[i]
}

// suggestedLine is task i's "Suggested files" line.
func (d liveData) suggestedLine(i int) string {
	line := "Suggested files: " + strings.Join(d.SuggestedFiles(i), ", ")
	if by := d.SuggestedFilesBy(i); by != "" {
		line = "Files suggested by " + by + ": " + strings.Join(d.SuggestedFiles(i), ", ")
	}
	return line
}

// skipFilesAction is Skip beside "Use these" for the helper's files, on the
// same address and row; none for Mergepace's own.
func (d liveData) skipFilesAction(i int) []*uiAction {
	if d.SuggestedFilesBy(i) == "" {
		return nil
	}
	return []*uiAction{{Label: "Skip", Post: d.UseFilesAction(), Fields: []uiField{{Name: "task", Value: d.Queue[i].Ref}, {Name: "skip", Value: "1"}}, Target: "#live", Swap: "innerHTML"}}
}

// UseFilesShown says whether Up next task i shows the "Use these" button:
// the viewer may use suggested files, and for a task held for a person,
// may also allow it (CanAllow), since kept files release it as Allow does.
func (d liveData) UseFilesShown(i int) bool {
	if !d.CanUseFiles || i < 0 || i >= len(d.Queue) {
		return false
	}
	return !heldForPerson(d.Queue[i]) || d.CanAllow
}

// UseFilesAction is the address the "Use these" button posts to.
func (d liveData) UseFilesAction() string { return "/r/" + d.Repo + useFilesPath }

// mayUseFiles says whether the viewer on r may press "Use these" in repo,
// for showing the button (useFiles asks again, fresh).
func (s *Server) mayUseFiles(ctx context.Context, r *http.Request, repo string) bool {
	if s.Router == nil || s.Router.KeptPaths == nil {
		return false
	}
	ok, _, _ := s.taskPageBy(ctx, r, repo, false)
	return ok
}

// useFiles is POST /r/{owner}/{name}/tasks/use-files, "Use these" on an Up
// next task's suggested files (form fields task, its reference such as
// "#12", and file, each file shown, in order). Write access is asked
// fresh (taskPageBy: without sign-in, whoever may open the pages, as for
// the repository's other page changes; for a task held for a person, what
// Allow asks, allowedBy, as the kept files release it); the task is found again in
// Mergepace's own queue, still with no Paths line, and its suggestion
// worked out again from the cached tree must be the files shown. Anything
// that can't be checked or saved refuses (fail closed). With the field skip
// it is Skip instead: the helper's suggestion for the task isn't shown again
// and the task is as it was.
func (s *Server) useFiles(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, useFilesKeys, http.StatusForbidden)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		s.liveFail(w, r, repo, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	may, by, problem := s.taskPageBy(r.Context(), r, repo, true)
	switch {
	case problem != "":
		w.Header().Set("Retry-After", "60")
		s.liveFail(w, r, repo, problem, http.StatusServiceUnavailable)
		return
	case !may:
		s.liveFail(w, r, repo, "Only people with write access to "+repo+" can choose a task's files. Ask someone who has it, or add a Paths line to the task.", http.StatusForbidden)
		return
	}
	if s.Router == nil || s.Router.KeptPaths == nil {
		s.liveFail(w, r, repo, useFilesNoDB, http.StatusServiceUnavailable)
		return
	}
	ref := strings.TrimSpace(r.PostFormValue("task"))
	if r.PostFormValue("skip") != "" {
		s.skipFiles(w, r, repo, ref, by)
		return
	}
	q, err := s.Router.Queue(r.Context(), repo)
	if err != nil {
		s.Log.Warn("use suggested files: the queue", "repo", repo, "err", err)
		s.liveFail(w, r, repo, "Couldn't read the tasks just now, so nothing was kept. Try again in a minute.", http.StatusServiceUnavailable)
		return
	}
	i := slices.IndexFunc(q.Tasks, func(t route.Queued) bool { return ref != "" && t.Ref == ref })
	if i < 0 || !q.Tasks[i].NoPathsLine() {
		s.liveFail(w, r, repo, useFilesGone, http.StatusConflict)
		return
	}
	task := q.Tasks[i]
	if heldForPerson(task) {
		// Kept files would take the task out of the hold, as Allow does
		// (launch design, "Ideas without the owner"): only who may press
		// Allow may, asked fresh, and never without sign-in.
		if _, ok := s.allowedBy(w, r, repo); !ok {
			return
		}
	}
	kept, ok := s.cachedRiskyTree(r.Context(), repo)
	if !ok {
		s.liveFail(w, r, repo, useFilesNoTree, http.StatusServiceUnavailable)
		return
	}
	tree := kept.Tree
	paths, helper := pathsuggest.PickPaths(suggestedPicks(task, tree, s.savedMerges(r.Context(), repo))), false
	if len(paths) == 0 && s.taskFilesOn(repo) {
		// Its text names nothing: what the person saw is the helper's, read
		// again from the database (another server copy may have made it).
		if waiting, ok := s.waitingTaskFiles(r.Context(), repo); ok {
			paths, _ = helperFiles(waiting[task.Ref], tree)
			helper = len(paths) > 0
		}
	}
	if len(paths) == 0 || !slices.Equal(paths, r.PostForm["file"]) {
		s.liveFail(w, r, repo, useFilesChanged, http.StatusConflict)
		return
	}
	if err := s.Router.KeepPaths(r.Context(), repo, task.Ref, paths, by); err != nil {
		s.Log.Warn("use suggested files: save", "repo", repo, "task", task.Ref, "err", err)
		s.liveFail(w, r, repo, useFilesNotSaved, http.StatusServiceUnavailable)
		return
	}
	s.Log.Info("suggested files kept", "repo", repo, "task", task.Ref, "by", by)
	if helper {
		// The files are kept either way: a suggestion left waiting only
		// isn't shown any more, as the task has files now.
		if err := s.decideTaskFiles(r.Context(), repo, task.Ref, by, true); err != nil {
			s.Log.Warn("use suggested files: marking the suggestion", "repo", repo, "task", task.Ref, "err", err)
		}
	}
	s.Launch.kick(repo)
	if s.liveApply(w, r, repo, usedFilesCards(task.Ref)) {
		return
	}
	http.Redirect(w, r, "/r/"+repo, http.StatusSeeOther)
}

// skipFiles is useFiles' Skip, after its access checks.
func (s *Server) skipFiles(w http.ResponseWriter, r *http.Request, repo, ref, by string) {
	switch err := s.decideTaskFiles(r.Context(), repo, ref, by, false); {
	case errors.Is(err, helperuse.ErrDecided):
		s.liveFail(w, r, repo, skipFilesGone, http.StatusConflict)
		return
	case err != nil:
		s.Log.Warn("skip suggested files", "repo", repo, "task", ref, "err", err)
		s.liveFail(w, r, repo, skipFilesFailed, http.StatusServiceUnavailable)
		return
	}
	s.Log.Info("suggested files skipped", "repo", repo, "task", ref, "by", by)
	if s.liveApply(w, r, repo, func(d *liveData) { d.afterChange(func(d *liveData) { d.dropSuggested(ref) }) }) {
		return
	}
	http.Redirect(w, r, "/r/"+repo, http.StatusSeeOther)
}

// dropSuggested takes task ref's suggested files off the cards.
func (d *liveData) dropSuggested(ref string) {
	if i := slices.IndexFunc(d.Queue, func(t route.Queued) bool { return t.Ref == ref }); i >= 0 && i < len(d.Suggested) {
		d.Suggested = slices.Clone(d.Suggested)
		d.Suggested[i] = nil
	}
}

// usedFilesCards is the change "Use these" makes to the cards: task ref
// has its files, so it shows no suggestion and, if a missing Paths line
// held it for a person, no longer waits in Needs you.
func usedFilesCards(ref string) func(*liveData) {
	return func(d *liveData) {
		d.afterChange(func(d *liveData) {
			d.dropSuggested(ref)
			d.Held = slices.DeleteFunc(slices.Clone(d.Held), func(h heldRow) bool { return h.Ref == ref })
		})
	}
}
