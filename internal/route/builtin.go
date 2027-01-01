package route

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/taskform"
)

// Limits of Mergepace's own task list (tasks design, "The built-in list",
// "Limits").
const (
	BuiltinRefMax      = 50
	BuiltinTitleMax    = 200
	BuiltinDoneWhenMax = store.OwnTaskDoneWhenMax
	// BuiltinURLMax bounds a task's URL, so a row stays small.
	BuiltinURLMax = 2000
	// BuiltinFieldMax bounds each of what, how to check, not in this task
	// and design, so a row stays small.
	BuiltinFieldMax = 2000
	// builtinRefTries is how many refs Mergepace makes before giving up
	// when each one it made is taken.
	builtinRefTries = 5
	// builtinBy is who ends a task on a merge, in the task_done event.
	builtinBy = "mergepace"
)

// builtinRef is the form of a ref the caller sends (tasks design, "Refs:
// one form per source").
var builtinRef = regexp.MustCompile(`^(?:` + BuiltinRefPattern + `)$`)

// BuiltinRefPattern is the form of ref the built-in list owns, as a regular
// expression for the whole ref (task sources register it).
const BuiltinRefPattern = `[A-Za-z][A-Za-z0-9_-]{0,39}(?:-[0-9]{1,9})?`

// RepoFilesRef is the ref of the task that adds a repository's missing
// files (docs/design/projects, "Files a repository should have"). One task
// per repository is open at a time: the first has this ref, a later one
// (after a pull request closed without merging, or one that left files
// missing) the ref with "-2", "-3" and so on.
const RepoFilesRef = "repo-files"

// repoFilesGenerationMax bounds how many of those refs are looked at.
const repoFilesGenerationMax = 50

// builtinClosedBy is who ends a task whose pull request was closed without
// merging, in the task's "by"; the task isn't handed out again.
const builtinClosedBy = "pr-closed"

// RepoFilesRefN is the ref of the n-th (from 1) task that adds missing
// files.
func RepoFilesRefN(n int) string {
	if n <= 1 {
		return RepoFilesRef
	}
	return fmt.Sprintf("%s-%d", RepoFilesRef, n)
}

var repoFilesRefForm = regexp.MustCompile(`^` + RepoFilesRef + `(?:-[0-9]{1,9})?$`)

// IsRepoFilesRef says whether ref is the ref of a task that adds missing
// files.
func IsRepoFilesRef(ref string) bool { return repoFilesRefForm.MatchString(ref) }

// askWaits is why a task made from an error under "ask" isn't handed out
// ("Waits for a person to start it").
const askWaits = "a person to start it"

// ErrorAgainBy is the "by" of a task made from an error that was seen again
// after its second fix (docs/design/errors, "Seen again after the second
// fix"): it opens again but no agent starts on it, and it is a Needs-you
// item until a person starts it (Start) or closes it. It is saved as the
// task's "by", so a restart or another server copy reads the same.
const ErrorAgainBy = "app-errors-again"

// ErrorAgainWaits is why such a task isn't handed out (Queued.WaitsFor).
const ErrorAgainWaits = "a person: its error came back after a second fix"

// OwnTaskStore keeps the tasks of Builtin: *store.DB is one.
type OwnTaskStore interface {
	PutOwnTask(ctx context.Context, t store.OwnTask, opts store.OwnTaskPut, now time.Time) (string, error)
	RemoveOwnTask(ctx context.Context, repo, ref string, now time.Time) (store.OwnTask, error)
	DoneOwnTask(ctx context.Context, repo, ref, by string, now time.Time) (store.OwnTask, bool, error)
	OpenOwnTasks(ctx context.Context, repo string, limit int) ([]store.OwnTask, error)
}

// Builtin is the task source for Mergepace's own task list, one per
// repository (tasks design, "The built-in list"), for teams that don't
// track work in GitHub issues. Its refs are the caller's own IDs in the
// built-in form, or "mp-" and 6 hex characters Mergepace makes. It is
// read only when the repository turns it on (Sources has "builtin").
type Builtin struct {
	// Store keeps the tasks; nil fails every call.
	Store OwnTaskStore
	// Invalidate drops the router's cached tasks of a repository
	// (Router.Invalidate), so the next next_task sees a change at once.
	Invalidate func(repo string)
	// Events gets task_added, task_changed, task_removed and task_done.
	Events *events.Log
	// Others are the server's other task sources. A ref any of them owns
	// is refused (TaskConflict), whether or not it is on for the
	// repository, so a ref never changes owner when a source is turned on
	// later. GitHub's "#12" refs are always refused.
	Others []TaskSource
	// MaxOpen gives a repository's most open tasks; nil or 0 is
	// store.OwnTasksOpenMax (1,000).
	MaxOpen func(repo string) int
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Rand makes refs; nil is crypto/rand.
	Rand io.Reader
}

// Codes of a TaskError.
const (
	TaskInvalid  = "invalid"
	TaskConflict = "conflict"
	TaskFull     = "too_many_tasks"
	TaskRate     = "too_many_changes"
	TaskNotFound = "not_found"
	// TaskChanged: the task was changed since the version sent (EditIf).
	TaskChanged = "changed"
)

// TaskError is a change to the own task list that was refused: Code says
// which way (TaskInvalid, TaskConflict, TaskFull, TaskRate, TaskNotFound),
// Message says in plain words what to fix. Neither carries the task's
// text. Field is the task field refused (one of the TaskField
// constants), when the refusal is about one field; "" else.
type TaskError struct {
	Code    string
	Message string
	Field   string
}

// The fields a TaskError can name.
const (
	TaskFieldRef      = "ref"
	TaskFieldTitle    = "title"
	TaskFieldURL      = "url"
	TaskFieldPaths    = "paths"
	TaskFieldDoneWhen = "done_when"
	TaskFieldPriority = "priority"
	// The fields of the one task format (docs/design/tasks, "One task
	// format").
	TaskFieldWhat       = "what"
	TaskFieldAfter      = "after"
	TaskFieldHowToCheck = "how_to_check"
	TaskFieldNotInTask  = "not_in_task"
	TaskFieldDesign     = "design"
)

func (e *TaskError) Error() string { return e.Message }

func taskErr(code, format string, args ...any) error {
	return &TaskError{Code: code, Message: fmt.Sprintf(format, args...)}
}

// fieldErr is a TaskInvalid refusal of the task field field.
func fieldErr(field, format string, args ...any) error {
	return &TaskError{Code: TaskInvalid, Message: fmt.Sprintf(format, args...), Field: field}
}

// TaskInput is a task sent to the own list. Ref is the caller's ID, or ""
// for Mergepace to make one. CreatedAt is when the task was written, if
// the caller says; zero is when it is added (and, for a task already
// open, keeps its place). The fields of the one task format (what, after,
// how to check, not in this task, design) are optional: left out, the
// task is as before them.
type TaskInput struct {
	Ref       string
	Title     string
	URL       string
	Paths     []string
	DoneWhen  string
	Priority  int
	CreatedAt time.Time
	store.OwnTaskFields
}

// What Put did.
const (
	TaskWasAdded   = store.OwnTaskAdded
	TaskWasUpdated = store.OwnTaskUpdated
	// TaskWasIgnored: a done task with the ref is kept, so nothing
	// changed (a done task is never opened again).
	TaskWasIgnored = store.OwnTaskIgnored
)

// PutResult is what Put did, with the task's ref.
type PutResult struct {
	Ref string
	Did string
}

// Name is "builtin".
func (*Builtin) Name() string { return config.SourceBuiltin }

// Owns says whether ref is in the built-in form.
func (*Builtin) Owns(ref string) bool { return builtinRef.MatchString(ref) }

func (b *Builtin) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

func (b *Builtin) maxOpen(repo string) int {
	if b.MaxOpen != nil {
		if n := b.MaxOpen(repo); n > 0 {
			return n
		}
	}
	return store.OwnTasksOpenMax
}

var errNoOwnTasks = errors.New("Mergepace's task list isn't available: it needs the database (DATABASE_URL)")

// Tasks lists repo's open tasks, oldest first, then by ref.
func (b *Builtin) Tasks(ctx context.Context, repo string) ([]Task, error) {
	tasks, _, err := b.tasksBy(ctx, repo)
	return tasks, err
}

// tasksBy is Tasks with, for each task, who or what added or last changed
// it (the task's "by").
func (b *Builtin) tasksBy(ctx context.Context, repo string) ([]Task, []string, error) {
	if b.Store == nil {
		return nil, nil, errNoOwnTasks
	}
	list, err := b.Store.OpenOwnTasks(ctx, repo, b.maxOpen(repo))
	if err != nil {
		return nil, nil, err
	}
	bys := make([]string, 0, len(list))
	tasks := make([]Task, 0, len(list))
	for _, t := range list {
		paths := t.Paths
		if paths == nil {
			paths = []string{}
		}
		task := Task{
			Ref:        t.Ref,
			Title:      t.Title,
			URL:        t.URL,
			DoneWhen:   t.DoneWhen,
			Paths:      paths,
			Order:      t.Order,
			Priority:   t.Priority,
			SourceName: config.SourceBuiltin,
			// The task's fields as the one task format's text, so an agent
			// gets every field (Form) and the task check reads them; ""
			// for a task without them, which reads as before.
			CheckText: formText(t),
			// It waits for the refs in its after, as a task of any source
			// waits for those of its After line (markAfterRefs).
			after: slices.Clone(t.After),
		}
		switch t.By {
		case apperrors.AskBy:
			// A task made from an error under "Make tasks, I start them"
			// waits for a person: it is never handed out by itself.
			task.afterWait = askWaits
		case ErrorAgainBy:
			// Its error came back after a second fix: a person decides.
			task.afterWait = ErrorAgainWaits
		}
		if IsRepoFilesRef(t.Ref) {
			// The task that adds missing repository files is standard
			// and goes after other new work, whatever its paths say (docs/
			// design/projects, "An agent writes them").
			task.Tier, task.late = TierStandard, true
		}
		tasks = append(tasks, task)
		bys = append(bys, t.By)
	}
	return tasks, bys, nil
}

// Done marks repo's open task ref done, when a pull request that names it
// merges. A task done already, or none, changes nothing.
func (b *Builtin) Done(ctx context.Context, repo, ref string) error {
	if b.Store == nil {
		return errNoOwnTasks
	}
	if !b.Owns(ref) {
		return nil
	}
	now := b.now()
	t, changed, err := b.Store.DoneOwnTask(ctx, repo, ref, builtinBy, now)
	if err != nil || !changed {
		return err
	}
	b.changed(repo, events.TaskDone, builtinBy, t.Ref, t.Title, now)
	return nil
}

// Put adds in to repo's list for by (who or what sent it), or updates the
// open task with its ref. Without a ref Mergepace makes one ("mp-" and 6
// hex characters). Refused, as *TaskErrors: a ref that isn't in the
// built-in form or that another source owns; a field past its limit or
// not valid; a full list; too many changes this minute. A done task with
// the ref is left as it is (TaskWasIgnored).
func (b *Builtin) Put(ctx context.Context, repo, by string, in TaskInput) (PutResult, error) {
	if b.Store == nil {
		return PutResult{}, errNoOwnTasks
	}
	ref := strings.TrimSpace(in.Ref)
	made := ref == ""
	t, err := b.check(in)
	if b.Owns(ref) {
		err = errors.Join(b.ownedElsewhere(ref), err)
	}
	if err != nil {
		return PutResult{}, err
	}
	now := b.now()
	t.Repo, t.By = repo, by
	opts := store.OwnTaskPut{MaxOpen: b.maxOpen(repo), KeepBy: ErrorAgainBy}
	switch {
	case in.CreatedAt.IsZero():
		t.Order, opts.KeepOrder = now, true
	case in.CreatedAt.After(now):
		t.Order = now // never ahead of the tasks written before it
	default:
		t.Order = in.CreatedAt
	}
	for try := 0; try < builtinRefTries; try++ {
		if made {
			if ref, err = b.makeRef(); err != nil {
				return PutResult{}, err
			}
			if b.ownedElsewhere(ref) != nil {
				continue // another source's form: make another
			}
		}
		t.Ref = ref
		opts.New = made
		did, err := b.Store.PutOwnTask(ctx, t, opts, now)
		switch {
		case errors.Is(err, store.ErrOwnTaskTaken) && made:
			continue // made a ref already kept: make another
		case err != nil:
			return PutResult{}, b.storeErr(err, repo, ref)
		}
		switch did {
		case TaskWasAdded:
			b.changed(repo, events.TaskAdded, by, ref, t.Title, now)
		case TaskWasUpdated:
			b.changed(repo, events.TaskChanged, by, ref, t.Title, now)
		}
		return PutResult{Ref: ref, Did: did}, nil
	}
	return PutResult{}, errNoFreeRef
}

// PriorityWord is a task's priority in a word, 0 to UrgentPriority.
func PriorityWord(priority int) string {
	words := []string{"Normal", "Above normal", "High", "Urgent"}
	return words[max(0, min(priority, len(words)-1))]
}

// Turn is the order agents get a repository's tasks in (mergeTasks), for
// saying which of two tasks goes first.
type Turn struct{ focus, first []string }

// TurnOf is the order under cfg at now.
func TurnOf(cfg config.Config, now time.Time) Turn {
	return Turn{focus: cfg.Tasks.Focus, first: firstRefs(cfg.Routing.First, now)}
}

// Place is what sets a task's place in the list besides its priority and
// when it was added: the first focus label it carries, that it is the flaky
// issue of a quarantined test, or that it goes after all other work.
type Place struct {
	Label             string
	Quarantined, Late bool
}

func placeOf(t Task, focus []string) Place {
	p := Place{Quarantined: t.quarantined, Late: t.late}
	if i := focusRank(t, focus); i < len(focus) {
		p.Label = focus[i]
	}
	return p
}

// task is q's task with the marks its Place kept.
func (q Queued) task() Task {
	t := q.Task
	if t.labels == nil && q.Place.Label != "" {
		t.labels = []string{q.Place.Label}
	}
	t.quarantined, t.late = t.quarantined || q.Place.Quarantined, t.late || q.Place.Late
	return t
}

// Before says whether an agent gets a before b.
func (o Turn) Before(a, b Queued) bool { return o.before(a.task(), b.task()) }

func (o Turn) before(a, b Task) bool {
	two := mergeTasks([]Task{b, a}, o.focus, o.first)
	quarantinedFirst(two)
	return two[0].Ref == a.Ref
}

// above is t with the priority and place that put it right above over.
func above(t, over Task) Task {
	t.Priority = max(t.Priority, over.Priority)
	if over.Order.IsZero() { // its place isn't known: only a priority goes above it
		t.Priority = min(max(t.Priority, over.Priority+1), UrgentPriority)
		return t
	}
	t.Order = over.Order.Add(-time.Microsecond) // the database keeps microseconds
	return t
}

// CanGoAbove says whether t, a task of Mergepace's own list, can be moved
// right above over (MoveAbove), and else why over goes first, as a clause
// for its card.
func (o Turn) CanGoAbove(moved, first Queued) (ok bool, why string) {
	t, over := moved.task(), first.task()
	if o.before(above(t, over), over) {
		return true, ""
	}
	label := focusRank(over, o.focus)
	switch {
	case t.late:
		return false, "it goes after all other work"
	case over.SourceName == "mergepace":
		return false, "Mergepace's own fix goes first"
	case over.quarantined && !t.quarantined:
		return false, over.Ref + " goes first: it is about a flaky test"
	case label < focusRank(t, o.focus):
		return false, over.Ref + " goes first: it has the label " + o.focus[label]
	case firstRank(over, o.first) < firstRank(t, o.first):
		return false, over.Ref + " goes first: someone set it to be next"
	}
	return false, over.Ref + " goes first"
}

// PathsNotThere are the entries of paths that match no file or folder in
// files, a repository's (sorted).
func PathsNotThere(paths, files []string) []string { return unmatched(paths, files) }

// TaskPatch is the fields of a task an edit changes: nil is left as it
// is.
type TaskPatch struct {
	Title      *string
	URL        *string
	Paths      *[]string
	DoneWhen   *string
	Priority   *int
	What       *string
	After      *[]string
	HowToCheck *string
	NotInTask  *string
	Design     *string
}

// Apply is in with the fields p names changed.
func (p TaskPatch) Apply(in TaskInput) TaskInput {
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = *v
		}
	}
	set(&in.Title, p.Title)
	set(&in.URL, p.URL)
	set(&in.DoneWhen, p.DoneWhen)
	set(&in.What, p.What)
	set(&in.HowToCheck, p.HowToCheck)
	set(&in.NotInTask, p.NotInTask)
	set(&in.Design, p.Design)
	if p.Paths != nil {
		in.Paths = *p.Paths
	}
	if p.After != nil {
		in.After = *p.After
	}
	if p.Priority != nil {
		in.Priority = *p.Priority
	}
	return in
}

// Edit changes the fields p names of repo's open task ref for by, and
// keeps the others and the task's place in the list. The others are read
// when the change is made, under the list's lock, so two edits at once
// both keep their change. The fields are checked as Put checks them.
// Refused, as a *TaskError: no open task with the ref (TaskNotFound, a
// done task too), a field past its limit or not valid, too many changes
// this minute. Edit never adds a task.
func (b *Builtin) Edit(ctx context.Context, repo, by, ref string, p TaskPatch) error {
	return b.edit(ctx, repo, by, ref, func(cur store.OwnTask) (store.OwnTask, error) {
		return b.check(p.Apply(TaskInput{Ref: strings.TrimSpace(ref), Title: cur.Title, URL: cur.URL, Paths: cur.Paths, DoneWhen: cur.DoneWhen, Priority: cur.Priority,
			OwnTaskFields: cur.OwnTaskFields}))
	})
}

// TaskVersion is the version of a saved task: a hash of every field an
// edit may change, so a form opened on it can tell, when it is saved,
// whether the task changed meanwhile (EditIf). It is no secret and
// carries no text.
func TaskVersion(t store.OwnTask) string {
	b, _ := json.Marshal(struct {
		Title, URL, DoneWhen string
		Paths                []string
		Priority             int
		store.OwnTaskFields
	}{t.Title, t.URL, t.DoneWhen, t.Paths, t.Priority, t.OwnTaskFields})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// MsgTaskChanged is what a refused stale save says.
const MsgTaskChanged = "Nothing was saved: this task changed since you opened it. Your text is below, next to what it says now."

// IsTaskChanged says whether err is a save refused because the task
// changed since the form was opened (TaskChanged).
func IsTaskChanged(err error) bool {
	for _, te := range TaskErrors(err) {
		if te.Code == TaskChanged {
			return true
		}
	}
	return false
}

// EditIf is Edit for a form opened on the task as it was at version (from
// TaskVersion): when the task has a different version when the change is
// made, under the list's lock, nothing is saved and the error is
// TaskChanged. An empty version is refused the same way (fail closed).
func (b *Builtin) EditIf(ctx context.Context, repo, by, ref string, p TaskPatch, version string) error {
	return b.edit(ctx, repo, by, ref, func(cur store.OwnTask) (store.OwnTask, error) {
		if version == "" || TaskVersion(cur) != version {
			return cur, taskErr(TaskChanged, "%s", MsgTaskChanged)
		}
		return b.check(p.Apply(TaskInput{Ref: strings.TrimSpace(ref), Title: cur.Title, URL: cur.URL, Paths: cur.Paths, DoneWhen: cur.DoneWhen, Priority: cur.Priority,
			OwnTaskFields: cur.OwnTaskFields}))
	})
}

// MoveAbove puts repo's open task ref right above over, the task agents get
// before it now, whatever source that is from (Turn.Above). Its text and
// files stay as they are. Refused as Edit is.
func (b *Builtin) MoveAbove(ctx context.Context, repo, by, ref string, over Task) error {
	return b.edit(ctx, repo, by, ref, func(cur store.OwnTask) (store.OwnTask, error) {
		to := above(Task{Priority: cur.Priority, Order: cur.Order}, over)
		cur.Priority, cur.Order = to.Priority, to.Order
		return cur, nil
	})
}

// edit changes repo's open task ref for by to what change makes of it, read
// under the list's lock.
func (b *Builtin) edit(ctx context.Context, repo, by, ref string, change func(cur store.OwnTask) (store.OwnTask, error)) error {
	if b.Store == nil {
		return errNoOwnTasks
	}
	ref = strings.TrimSpace(ref)
	noTask := taskErr(TaskNotFound, "There's no open task with that ref in this repository's list (a done task can't be changed). Check the ref: it is the one you sent, or the one Mergepace gave back when the task was added.")
	if !b.Owns(ref) {
		return noTask
	}
	now := b.now()
	var title string
	opts := store.OwnTaskPut{MaxOpen: b.maxOpen(repo), KeepBy: ErrorAgainBy, Edit: func(cur store.OwnTask) (store.OwnTask, error) {
		next, err := change(cur)
		title = next.Title
		return next, err
	}}
	did, err := b.Store.PutOwnTask(ctx, store.OwnTask{Repo: repo, Ref: ref, By: by}, opts, now)
	switch {
	case err != nil:
		if errors.Is(err, store.ErrOwnTaskNotFound) {
			return noTask
		}
		return b.storeErr(err, repo, ref)
	case did == TaskWasIgnored:
		return noTask
	}
	b.changed(repo, events.TaskChanged, by, ref, title, now)
	return nil
}

var errNoFreeRef = errors.New("Mergepace couldn't make a free ref for the task. Send it again")

// Remove removes repo's open task ref for by. No such task is
// TaskNotFound; a done task can't be removed (TaskInvalid): it is kept so
// its ref isn't added again.
func (b *Builtin) Remove(ctx context.Context, repo, by, ref string) error {
	if b.Store == nil {
		return errNoOwnTasks
	}
	ref = strings.TrimSpace(ref)
	if !b.Owns(ref) {
		return taskErr(TaskNotFound, "There's no task with that ref in this repository's list. Check the ref: it is the one you sent, or the one Mergepace gave back when the task was added.")
	}
	now := b.now()
	t, err := b.Store.RemoveOwnTask(ctx, repo, ref, now)
	if err != nil {
		return b.storeErr(err, repo, ref)
	}
	b.changed(repo, events.TaskRemoved, by, t.Ref, t.Title, now)
	return nil
}

// check is in as the store keeps it (no ref, repo, order or who yet), or
// every limit it breaks: a *TaskError for each, joined (TaskErrors), so a
// form can say all of them at once.
func (b *Builtin) check(in TaskInput) (store.OwnTask, error) {
	var errs []error
	refuse := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	refuse(b.checkRef(strings.TrimSpace(in.Ref)))
	title := strings.TrimSpace(in.Title)
	if title == "" {
		refuse(fieldErr(TaskFieldTitle, "Add a title: a few words saying what the task is."))
	}
	refuse(checkText(TaskFieldTitle, "title", title, BuiltinTitleMax))
	doneWhen := strings.TrimSpace(in.DoneWhen)
	refuse(checkText(TaskFieldDoneWhen, "done-when", doneWhen, BuiltinDoneWhenMax))
	link := strings.TrimSpace(in.URL)
	refuse(checkLink(link))
	if in.Priority < 0 || in.Priority > UrgentPriority {
		refuse(fieldErr(TaskFieldPriority, "Priority must be 0 to %d (%d is urgent). Leave it out for 0.", UrgentPriority, UrgentPriority))
	}
	paths, err := checkPaths(in.Paths)
	refuse(err)
	fields, err := checkFields(in.OwnTaskFields)
	refuse(err)
	if len(errs) > 0 {
		return store.OwnTask{}, errors.Join(errs...)
	}
	return store.OwnTask{Title: title, URL: link, Paths: paths, DoneWhen: doneWhen, Priority: in.Priority, OwnTaskFields: fields}, nil
}

// TaskErrors are the refusals in err, in the order of the form's fields; none
// when err isn't about the task sent.
func TaskErrors(err error) []*TaskError {
	if many, ok := err.(interface{ Unwrap() []error }); ok {
		var out []*TaskError
		for _, e := range many.Unwrap() {
			out = append(out, TaskErrors(e)...)
		}
		return out
	}
	var te *TaskError
	if errors.As(err, &te) {
		return []*TaskError{te}
	}
	return nil
}

// checkRef refuses a ref the list can't keep. "" is none: Mergepace makes one.
func (b *Builtin) checkRef(ref string) error {
	switch {
	case strings.HasPrefix(ref, "#"):
		return fieldErr(TaskFieldRef, "Refs that start with # are GitHub issues, which Mergepace reads from GitHub. Send another ref, or none and Mergepace makes one.")
	case utf8.RuneCountInString(ref) > BuiltinRefMax:
		return fieldErr(TaskFieldRef, "The ref is longer than %d characters. Send a shorter one, or none and Mergepace makes one.", BuiltinRefMax)
	case ref != "" && !b.Owns(ref):
		return fieldErr(TaskFieldRef, "This ID can't be used. An ID is a letter, then up to 39 letters, digits, - or _, such as LIN-482. Fix it, or leave it out and Mergepace makes one.")
	}
	return nil
}

func checkLink(link string) error {
	if link == "" {
		return nil
	}
	if err := checkText(TaskFieldURL, "URL", link, BuiltinURLMax); err != nil {
		return err
	}
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.ContainsAny(link, " \t\r\n") {
		return fieldErr(TaskFieldURL, "The URL must be a web address starting with http:// or https://. Fix it, or leave it out.")
	}
	return nil
}

func checkPaths(in []string) ([]string, error) {
	paths := make([]string, 0, len(in))
	seen := map[string]bool{}
	for i, p := range in {
		p = strings.TrimSpace(p)
		if !ValidPath(p) {
			return nil, fieldErr(TaskFieldPaths, "Path %d isn't valid. %s", i+1, PathRule)
		}
		if !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	if len(paths) > MaxPaths {
		return nil, fieldErr(TaskFieldPaths, "A task can list at most %d paths. Use folders or globs (web/**) to list fewer.", MaxPaths)
	}
	return paths, nil
}

// formFields are the task format's fields Builtin keeps, as taskform's
// writer names them, with the TaskField of each.
var formFields = []struct{ form, field string }{
	{"What", TaskFieldWhat},
	{"How to check", TaskFieldHowToCheck},
	{"Not in this task", TaskFieldNotInTask},
	{"Design", TaskFieldDesign},
	{"After", TaskFieldAfter},
}

// checkFields is f as the store keeps it (trimmed; after without blanks or
// a ref twice), or the first refusal. Each field is refused as taskform's
// writer refuses it, with the writer's own words (docs/design/tasks, "One
// writer, one reader"): a line Mergepace would read as a label, files or
// refs, a ref it can't read, a blank line in how to check or not in this
// task. Every field may be left out.
func checkFields(f store.OwnTaskFields) (store.OwnTaskFields, error) {
	out := store.OwnTaskFields{What: strings.TrimSpace(f.What), HowToCheck: strings.TrimSpace(f.HowToCheck),
		NotInTask: strings.TrimSpace(f.NotInTask), Design: strings.TrimSpace(f.Design)}
	for _, c := range []struct{ field, name, text string }{
		{TaskFieldWhat, "what", out.What}, {TaskFieldHowToCheck, "how-to-check", out.HowToCheck},
		{TaskFieldNotInTask, "not-in-this-task", out.NotInTask}, {TaskFieldDesign, "design", out.Design},
	} {
		if err := checkText(c.field, c.name, c.text, BuiltinFieldMax); err != nil {
			return store.OwnTaskFields{}, err
		}
	}
	seen := map[string]bool{}
	for _, r := range f.After {
		r = strings.TrimSpace(r)
		if err := checkText(TaskFieldAfter, "after", r, BuiltinRefMax); err != nil {
			return store.OwnTaskFields{}, err
		}
		if r == "" || seen[strings.ToLower(r)] {
			continue
		}
		seen[strings.ToLower(r)] = true
		out.After = append(out.After, r)
	}
	// The writer needs a title, what and Done when; the ones not sent are
	// stood in for, and only the refusals of these fields count.
	probe := taskform.Task{Title: "Task", What: out.What, DoneWhen: []string{"Done."}, HowToCheck: out.HowToCheck,
		NotInTask: out.NotInTask, After: out.After, Design: out.Design}
	if probe.What == "" {
		probe.What = "Task."
	}
	if _, err := taskform.Write(probe); err != nil {
		if e := fieldRefusal(err); e != nil {
			return store.OwnTaskFields{}, e
		}
	}
	return out, nil
}

// fieldRefusal is the first of the writer's refusals in err about a field
// of formFields, as a TaskInvalid *TaskError naming it, or nil.
func fieldRefusal(err error) error {
	errs := []error{err}
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		errs = j.Unwrap()
	}
	for _, e := range errs {
		var fe *taskform.Error
		if !errors.As(e, &fe) {
			continue
		}
		for _, f := range formFields {
			if fe.Field == f.form || strings.HasPrefix(fe.Field, f.form+",") {
				return &TaskError{Code: TaskInvalid, Field: f.field, Message: fe.Error()}
			}
		}
	}
	return nil
}

// formText is t's text in the one task format, for an agent and the task
// check: what, Done when as a list, how to check, not in this task and
// design. "" for a task that has none of the format's own fields, so a task
// kept before them reads as it did. Its files and refs stay t's own (Paths,
// After), never read from this text.
func formText(t store.OwnTask) string {
	f := t.OwnTaskFields
	if f.What == "" && f.HowToCheck == "" && f.NotInTask == "" && f.Design == "" && len(f.After) == 0 {
		return ""
	}
	var b strings.Builder
	if f.What != "" {
		b.WriteString(f.What + "\n\n")
	}
	if items := doneItems(t.DoneWhen); len(items) > 0 {
		b.WriteString("Done when:\n")
		for _, d := range items {
			b.WriteString("- [ ] " + d + "\n")
		}
		b.WriteString("\n")
	}
	if f.HowToCheck != "" {
		b.WriteString("How to check: " + f.HowToCheck + "\n")
	}
	if f.NotInTask != "" {
		b.WriteString("Not in this task: " + f.NotInTask + "\n")
	}
	if f.Design != "" {
		b.WriteString("\nDesign: " + f.Design + "\n")
	}
	return CutCheckText(b.String())
}

// listMark is a list item's mark and task box, at the start of a line.
var listMark = regexp.MustCompile(`^(?:[-*+]\s+)?(?:\[[ xX]\]\s*)?`)

// doneItems is a task's Done when as list items: one per line when every
// line is an item, else the whole text as one item, as the task check read
// it before (one "Done when" line).
func doneItems(doneWhen string) []string {
	var items []string
	list := true
	for _, line := range strings.Split(doneWhen, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "- ") && !strings.HasPrefix(line, "* ") && !strings.HasPrefix(line, "+ ") {
			list = false
		}
		if item := strings.TrimSpace(listMark.ReplaceAllString(line, "")); item != "" {
			items = append(items, item)
		}
	}
	if !list {
		if all := strings.Join(strings.Fields(doneWhen), " "); all != "" {
			return []string{all}
		}
	}
	return items
}

// checkText refuses s, the task field field called name, when it is
// longer than n characters or has characters the database can't keep.
func checkText(field, name, s string, n int) error {
	if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return fieldErr(field, "The %s has characters Mergepace can't keep (not UTF-8, or a NUL). Remove them and send it again.", name)
	}
	if utf8.RuneCountInString(s) > n {
		return fieldErr(field, "The %s is longer than %s characters. Shorten it and send it again.", name, thousands(n))
	}
	return nil
}

// thousands is n with a comma between thousands (10,000).
func thousands(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// ownedElsewhere refuses ref when another source owns it.
func (b *Builtin) ownedElsewhere(ref string) error {
	for _, s := range b.Others {
		if s == nil || s.Name() == config.SourceBuiltin {
			continue
		}
		if s.Owns(ref) {
			return &TaskError{Code: TaskConflict, Field: TaskFieldRef, Message: fmt.Sprintf("That ref is in the form of the %s task source, which owns it. Send another ref, or none and Mergepace makes one.", s.Name())}
		}
	}
	return nil
}

// makeRef is a new ref: "mp-" and 6 hex characters.
func (b *Builtin) makeRef() (string, error) {
	r := b.Rand
	if r == nil {
		r = rand.Reader
	}
	var buf [3]byte
	if _, err := io.ReadFull(r, buf[:]); err != nil {
		return "", err
	}
	return "mp-" + hex.EncodeToString(buf[:]), nil
}

// storeErr is the store's refusal as a *TaskError, or err as it is.
func (b *Builtin) storeErr(err error, repo, ref string) error {
	switch {
	case errors.Is(err, store.ErrOwnTasksFull):
		return taskErr(TaskFull, "This repository's task list already has %s open tasks, its most. Finish or remove some, then send it again.", thousands(b.maxOpen(repo)))
	case errors.Is(err, store.ErrOwnTaskRate):
		return taskErr(TaskRate, "This repository's task list changed %d times in the last minute, its most. Wait a minute, then send it again.", store.OwnTaskChangesPerMinute)
	case errors.Is(err, store.ErrOwnTaskNotFound):
		return taskErr(TaskNotFound, "There's no task with that ref in this repository's list. Check the ref: it is the one you sent, or the one Mergepace gave back when the task was added.")
	case errors.Is(err, store.ErrOwnTaskIsDone):
		return taskErr(TaskInvalid, "That task is done, so it stays in the list (done tasks are deleted after 90 days). Nothing to remove.")
	case errors.Is(err, store.ErrOwnTaskTaken):
		return errNoFreeRef
	}
	return err
}

// changed records a change of repo's list and drops the router's cached
// tasks of repo.
func (b *Builtin) changed(repo, kind, by, ref, title string, at time.Time) {
	if b.Invalidate != nil {
		b.Invalidate(repo)
	}
	b.Events.Add(events.TaskChange(repo, kind, by, ref, title, at))
}

// Closed ends repo's open task ref, when its pull request was closed
// without merging: it is no longer handed out and stays in the list as
// done (by "pr-closed"), so it isn't made again until a person asks. A task
// done already, or none, changes nothing.
func (b *Builtin) Closed(ctx context.Context, repo, ref string) error {
	if b.Store == nil {
		return errNoOwnTasks
	}
	if !b.Owns(ref) {
		return nil
	}
	now := b.now()
	t, changed, err := b.Store.DoneOwnTask(ctx, repo, ref, builtinClosedBy, now)
	if err != nil || !changed {
		return err
	}
	b.changed(repo, events.TaskChanged, builtinClosedBy, t.Ref, t.Title, now)
	return nil
}

// ownTaskNoter is a store that can write on a task, open or done.
type ownTaskNoter interface {
	NoteOwnTask(ctx context.Context, repo, ref, by, note string, reopen bool, now time.Time) (store.OwnTask, bool, error)
}

// Note puts note, a line of Mergepace's own, on top of what repo's task ref
// says, open or done. A task the list doesn't have changes nothing.
func (b *Builtin) Note(ctx context.Context, repo, ref, note string) error {
	return b.note(ctx, repo, ref, builtinBy, note, false)
}

// Reopen opens repo's done task ref again for by, with note on top.
func (b *Builtin) Reopen(ctx context.Context, repo, ref, by, note string) error {
	return b.note(ctx, repo, ref, by, note, true)
}

func (b *Builtin) note(ctx context.Context, repo, ref, by, note string, reopen bool) error {
	db, ok := b.Store.(ownTaskNoter)
	if !ok {
		return errNoOwnTasks
	}
	now := b.now()
	t, changed, err := db.NoteOwnTask(ctx, repo, ref, by, note, reopen, now)
	if err != nil || !changed {
		return err
	}
	b.changed(repo, events.TaskChanged, by, t.Ref, t.Title, now)
	return nil
}

// ownTaskPasser is a store that can pass an open task from one "by" to
// another.
type ownTaskPasser interface {
	PassOwnTask(ctx context.Context, repo, ref, from, by string, now time.Time) (store.OwnTask, bool, error)
}

// ReopenForPerson opens repo's done task ref again with note on top, as a
// Needs-you item no agent starts on (ErrorAgainBy).
func (b *Builtin) ReopenForPerson(ctx context.Context, repo, ref, note string) error {
	return b.note(ctx, repo, ref, ErrorAgainBy, note, true)
}

// Start hands repo's task ref out for login, a person who may hand out a
// set-aside task (the caller checked it), when it waits for a person after
// its error came back (ErrorAgainBy): it is an agent's error task from then
// on (apperrors.FixBy, so it is read where the list is off for people's
// tasks too) and the next next_task hands it out; the change is recorded
// as login's. Started reports whether it was such a task; one that isn't,
// or that another press started first, changes nothing.
func (b *Builtin) Start(ctx context.Context, repo, ref, login string) (started bool, err error) {
	db, ok := b.Store.(ownTaskPasser)
	if !ok || !b.Owns(ref) || strings.TrimSpace(login) == "" {
		return false, nil // no task here waits for this
	}
	now := b.now()
	t, changed, err := db.PassOwnTask(ctx, repo, ref, ErrorAgainBy, apperrors.FixBy, now)
	if err != nil || !changed {
		return false, err
	}
	b.changed(repo, events.TaskChanged, login, t.Ref, t.Title, now)
	return true, nil
}

// Task is repo's task ref, open or done, and whether the list has it.
func (b *Builtin) Task(ctx context.Context, repo, ref string) (store.OwnTask, bool, error) {
	db, ok := b.Store.(ownTaskReader)
	if !ok {
		return store.OwnTask{}, false, errNoOwnTasks
	}
	return db.OwnTaskFor(ctx, repo, ref)
}

// RepoFilesState is where repo's task that adds missing files stands.
type RepoFilesState struct {
	// Ref is the latest such task's ref; "" when there has been none.
	Ref string
	// Open: the task is open (an agent is adding the files).
	Open bool
	// Closed: its pull request was closed without merging; nothing is made
	// again until a person asks.
	Closed bool
	// Next is the ref of the task to make next.
	Next string
}

// ownTaskReader is a store that can read one task, open or done.
type ownTaskReader interface {
	OwnTaskFor(ctx context.Context, repo, ref string) (store.OwnTask, bool, error)
}

// RepoFilesState reads where repo's task that adds missing files stands,
// from the list itself, so a restart or another server copy reads the same.
// A store that can't read done tasks sees only an open one.
func (b *Builtin) RepoFilesState(ctx context.Context, repo string) (RepoFilesState, error) {
	if b.Store == nil {
		return RepoFilesState{}, errNoOwnTasks
	}
	open, err := b.Store.OpenOwnTasks(ctx, repo, b.maxOpen(repo))
	if err != nil {
		return RepoFilesState{}, err
	}
	var st RepoFilesState
	for _, t := range open {
		if IsRepoFilesRef(t.Ref) {
			st.Ref, st.Open = t.Ref, true
			st.Next = t.Ref
			return st, nil
		}
	}
	st.Next = RepoFilesRefN(1)
	rd, ok := b.Store.(ownTaskReader)
	if !ok {
		return st, nil
	}
	for n := 1; n <= repoFilesGenerationMax; n++ {
		t, found, err := rd.OwnTaskFor(ctx, repo, RepoFilesRefN(n))
		if err != nil {
			return RepoFilesState{}, err
		}
		if !found {
			break
		}
		st.Ref = t.Ref
		st.Closed = t.State == store.OwnTaskDone && t.By == builtinClosedBy
		st.Next = RepoFilesRefN(n + 1)
	}
	return st, nil
}

// repoFilesOnly is the built-in list as read for a repository that has it
// off for people's tasks: only the tasks that add missing files, which
// Mergepace makes itself and hands out whatever the sources are (tasks
// design, "Sources").
type repoFilesOnly struct{ *Builtin }

func (repoFilesOnly) Owns(ref string) bool {
	return IsRepoFilesRef(ref) || strings.HasPrefix(ref, apperrors.RefPrefix)
}

// Tasks are the ones Mergepace made itself: those that add missing files,
// and those made from an error of the team's app (by the errors maker, not
// a person's task that only has such a ref).
func (r repoFilesOnly) Tasks(ctx context.Context, repo string) ([]Task, error) {
	all, bys, err := r.Builtin.tasksBy(ctx, repo)
	if err != nil {
		return nil, err
	}
	out := all[:0:0]
	for i, t := range all {
		fromError := strings.HasPrefix(t.Ref, apperrors.RefPrefix) && (bys[i] == apperrors.AskBy || bys[i] == apperrors.FixBy || bys[i] == ErrorAgainBy)
		if IsRepoFilesRef(t.Ref) || fromError {
			out = append(out, t)
		}
	}
	return out, nil
}
