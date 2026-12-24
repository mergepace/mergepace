package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

// What happens to a task made from an app's error after it is made
// (docs/design/errors): the helper's notes on it, its wait for another
// task's fix, and the watch on its own fix once that is deployed. The rules
// are internal/apperrors'; this file only gives them the database, the task
// list and the helper.

// errorNotesWait is how long a new error's task waits for the helper's
// notes: the error tool's request waits with it, so less than
// apperrors.NotesWait.
const errorNotesWait = 10 * time.Second

// jobErrorFixes looks at the fixes and the waits that time alone may end.
const jobErrorFixes = "app error fixes"

// errorFixesEvery is how often it does: they end after hours or days. It
// reads saved rows only.
const errorFixesEvery = errorLook

// errorWatchesDB keeps the watches and the waits in the database.
type errorWatchesDB struct{ conn func() *store.DB }

func (d errorWatchesDB) StartErrorWatch(ctx context.Context, repo string, w apperrors.Watch) (int, error) {
	return readOnDB(d.conn, func(db *store.DB) (int, error) { return db.StartErrorWatch(ctx, repo, w) })
}

func (d errorWatchesDB) ErrorWatches(ctx context.Context, repo string) ([]apperrors.Watch, error) {
	return readOnDB(d.conn, func(db *store.DB) ([]apperrors.Watch, error) { return db.ErrorWatches(ctx, repo) })
}

func (d errorWatchesDB) MoveErrorWatch(ctx context.Context, repo string, w apperrors.Watch, from string) (bool, error) {
	return readOnDB(d.conn, func(db *store.DB) (bool, error) { return db.MoveErrorWatch(ctx, repo, w, from) })
}

func (d errorWatchesDB) ErrorVersions(ctx context.Context, repo string, kinds []string) ([]string, error) {
	return readOnDB(d.conn, func(db *store.DB) ([]string, error) { return db.ErrorVersions(ctx, repo, kinds) })
}

// errorWaitsDB keeps the waits in the database, for tasks in Mergepace's own
// list only: an issue can't be handed out later by itself, so it never waits.
type errorWaitsDB struct {
	conn   func() *store.DB
	issues func(repo string) bool
}

var errIssuesDontWait = errors.New("tasks from errors are issues here, which don't wait for each other")

func (d errorWaitsDB) SaveErrorWait(ctx context.Context, repo string, w apperrors.Wait) error {
	if d.issues(repo) {
		return errIssuesDontWait
	}
	db, err := connectedDB(d.conn)
	if err != nil {
		return err
	}
	return db.SaveErrorWait(ctx, repo, w)
}

func (d errorWaitsDB) ErrorWaits(ctx context.Context, repo string) ([]apperrors.Wait, error) {
	return readOnDB(d.conn, func(db *store.DB) ([]apperrors.Wait, error) { return db.ErrorWaits(ctx, repo) })
}

func (d errorWaitsDB) EndErrorWait(ctx context.Context, repo, ref string) (bool, error) {
	return readOnDB(d.conn, func(db *store.DB) (bool, error) { return db.EndErrorWait(ctx, repo, ref) })
}

// AnyErrorIssue is what the merge rules ask of a pull request's issues
// (apperrors.IssueMarks).
func (d taskHooksDB) AnyErrorIssue(ctx context.Context, repo string, numbers []int) (bool, error) {
	return readOnDB(d.conn, func(db *store.DB) (bool, error) { return db.AnyErrorIssue(ctx, repo, numbers) })
}

// saveErrorIssue saves the number of an issue made from an error.
func (d taskHooksDB) saveErrorIssue(now func() time.Time) func(context.Context, string, int) error {
	return func(ctx context.Context, repo string, number int) error {
		db, err := connectedDB(d.conn)
		if err != nil {
			return err
		}
		return db.SaveErrorIssue(ctx, repo, number, now())
	}
}

// errorTasksAfter changes a task of Mergepace's own list after its fix.
type errorTasksAfter struct{ list *route.Builtin }

func (a errorTasksAfter) ReopenErrorTask(ctx context.Context, repo, ref, by, note string, _ bool) error {
	return a.list.Reopen(ctx, repo, ref, by, note)
}

func (a errorTasksAfter) NoteErrorTask(ctx context.Context, repo, ref, note string) error {
	return a.list.Note(ctx, repo, ref, note)
}

func (a errorTasksAfter) CloseErrorTask(ctx context.Context, repo, ref, note string) error {
	if err := a.list.Note(ctx, repo, ref, note); err != nil {
		return err
	}
	return a.list.Done(ctx, repo, ref)
}

// ErrorFixMerged starts watching the error tasks among refs, which the
// merge of commit ends. It is called before they are marked done, so how
// each was made (ask or fix) is still on it. A task for many kinds at once
// isn't watched: its ref doesn't say which.
func (d errorTasksDB) ErrorFixMerged(ctx context.Context, repo string, refs []string, commit string, at time.Time) error {
	if commit == "" {
		return nil
	}
	var errs []error
	for _, ref := range refs {
		if !strings.HasPrefix(ref, apperrors.RefPrefix) || strings.HasPrefix(ref, apperrors.RefPrefix+"many-") {
			continue
		}
		t, ok, err := d.own.Task(ctx, repo, ref)
		if err != nil || !ok {
			errs = append(errs, err)
			continue
		}
		by := t.By
		if by != apperrors.FixBy {
			by = apperrors.AskBy // done already, or changed by hand: a person starts the next one
		}
		errs = append(errs, d.after.Merged(ctx, repo, ref, by, commit, nil, at))
	}
	return errors.Join(errs...)
}

// lookAtErrorFixes ends what time alone ends, in every repository with a fix
// watched or a task waiting, and says when to look again.
func (d errorTasksDB) lookAtErrorFixes(ctx context.Context, now time.Time) (time.Time, error) {
	next := now.Add(errorFixesEvery)
	repos, err := readOnDB(d.conn, func(db *store.DB) ([]string, error) { return db.ErrorWatchRepos(ctx) })
	errs := []error{err}
	for _, repo := range repos {
		errs = append(errs, d.after.Tick(ctx, repo), d.maker.Release(ctx, repo, nil))
	}
	return next, errors.Join(errs...)
}

// errorNotes gives the helper's notes what they need from app.
func errorNotes(app *web.Server, own *route.Builtin, conn func() *store.DB, inForce func(repo string) (config.Config, config.AppErrorsValues, bool)) *apperrors.Noter {
	kept, _ := app.SetupTrees()
	return &apperrors.Noter{
		On: func(_ context.Context, repo string) bool {
			cfg, _, ok := inForce(repo)
			return ok && web.HelperOn(app, cfg, helperuse.Errors)
		},
		Ask: web.ErrorNotesAsker(app, func(repo string) (config.Config, bool) {
			cfg, _, ok := inForce(repo)
			return cfg, ok
		}),
		Open: func(ctx context.Context, repo string) ([]recovery.OpenError, error) {
			return openErrors(ctx, own, conn, repo)
		},
		Exists: func(_ context.Context, repo, path string) bool { return inKeptTree(kept, repo, path) },
		SeesText: func(_ context.Context, repo string) bool {
			_, v, ok := inForce(repo)
			return ok && v.HelperSees == config.AppErrorsText
		},
		Waits: errorWaitsDB{conn: conn, issues: func(repo string) bool {
			_, v, ok := inForce(repo)
			return ok && v.TasksIn == config.AppErrorsIssues
		}},
		Wait: errorNotesWait,
	}
}

// inKeptTree reports whether path is a file of repo, by the file list the
// server keeps; not when none is kept (a note then names no file).
func inKeptTree(kept func(string) (*codehost.Tree, bool), repo, path string) bool {
	tree, ok := kept(repo)
	return ok && tree != nil && slices.Contains(tree.Files, path)
}

// openErrors are repo's open tasks made from one kind of error, by the
// kind's names: never its text.
func openErrors(ctx context.Context, own *route.Builtin, conn func() *store.DB, repo string) ([]recovery.OpenError, error) {
	tasks, err := own.Tasks(ctx, repo)
	if err != nil {
		return nil, err
	}
	kinds, err := readOnDB(conn, func(db *store.DB) ([]store.AppErrorKind, error) {
		return db.AppErrorKinds(ctx, repo, apperrors.MaxKinds)
	})
	if err != nil {
		return nil, err
	}
	open := map[string]bool{}
	for _, t := range tasks {
		open[t.Ref] = true
	}
	var out []recovery.OpenError
	for _, k := range kinds {
		ref := apperrors.RefPrefix + k.Key[:min(len(k.Key), apperrors.KindRefLen)]
		if !open[ref] {
			continue
		}
		f := recovery.ErrorFacts{Type: k.Type, File: k.File, Function: k.Function, Fatal: k.Fatal, Count: k.Seen, People: k.People}
		if n := len(k.Versions); n > 0 {
			f.Version = k.Versions[n-1]
		}
		out = append(out, recovery.OpenError{Ref: ref, ErrorFacts: f})
	}
	return out, nil
}
