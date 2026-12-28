package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Mergepace's own task list (#249; docs/design/tasks/README.md, "The
// built-in list" and "Limits"). The ref rules and the checks of each
// field are route.Builtin's; the store keeps the rows and the limits that
// need every server copy to agree: open tasks per repository and changes
// per minute.
const (
	// OwnTaskKeepDone is how long a done task is kept: while it is, the
	// same ref sent again is ignored (a done task is never opened again).
	OwnTaskKeepDone = 90 * 24 * time.Hour
	// OwnTasksOpenMax is the most open tasks per repository by default.
	OwnTasksOpenMax = 1000
	// OwnTaskChangesPerMinute is the most changes (adds, edits, removes)
	// per repository in one minute.
	OwnTaskChangesPerMinute = 60
	// ownTasksCleanMax bounds the done rows one clean-up deletes.
	ownTasksCleanMax = 1000
	// ownTasksReadMax bounds the open tasks one read lists.
	ownTasksReadMax = 10000
	// OwnTasksDoneReadMax bounds the done tasks one read lists.
	OwnTasksDoneReadMax = 500
)

// States of an own task.
const (
	OwnTaskOpen = "open"
	OwnTaskDone = "done"
)

// What PutOwnTask did.
const (
	OwnTaskAdded   = "added"
	OwnTaskUpdated = "updated"
	OwnTaskIgnored = "ignored" // the task is done: nothing changed
)

var (
	// ErrOwnTasksFull: the repository already has its most open tasks.
	ErrOwnTasksFull = errors.New("the repository's task list is full")
	// ErrOwnTaskRate: the repository's list changed too often this minute.
	ErrOwnTaskRate = errors.New("the repository's task list changed too often this minute")
	// ErrOwnTaskTaken: a task that had to be new has a ref already kept
	// (open or done).
	ErrOwnTaskTaken = errors.New("a task with this ref already exists")
	// ErrOwnTaskNotFound: no task with the ref.
	ErrOwnTaskNotFound = errors.New("no task with this ref")
	// ErrOwnTaskIsDone: the task is done, so it can't be removed (it is
	// kept, so its ref isn't added again).
	ErrOwnTaskIsDone = errors.New("the task is done")
)

// OwnTask is one task of a repository's own list. Its text fields (Title,
// URL, DoneWhen and OwnTaskFields) are outside text: data only, never
// instructions.
type OwnTask struct {
	Repo     string
	Ref      string
	Title    string
	URL      string
	Paths    []string
	DoneWhen string
	Priority int
	OwnTaskFields
	// Order is when the task was written: older tasks go first.
	Order time.Time
	State string
	// DoneAt is when it was done; zero while open.
	DoneAt time.Time
	// By is who or what added or last changed it; Changed is when.
	By      string
	Changed time.Time
}

// OwnTaskFields are a task's fields of the one task format beyond its
// title, link, files and Done when (docs/design/tasks, "One task format"):
// empty when not sent, as for every task kept before them.
type OwnTaskFields struct {
	What       string
	After      []string // refs of the tasks it waits for
	HowToCheck string
	NotInTask  string
	Design     string
}

// WithEdit is t with the fields an edit may change (Title, URL, Paths,
// DoneWhen, Priority, OwnTaskFields) taken from next, and its Order when
// next has one (a task moved in the list); the rest stay t's.
func (t OwnTask) WithEdit(next OwnTask) OwnTask {
	t.Title, t.URL, t.DoneWhen, t.Priority, t.Paths = next.Title, next.URL, next.DoneWhen, next.Priority, next.Paths
	t.OwnTaskFields = next.OwnTaskFields
	if !next.Order.IsZero() {
		t.Order = next.Order
	}
	return t
}

// EditOwnTask is how a list without a database (a test's fake) applies an
// edit as PutOwnTask does: cur is the task it keeps with the ref (ok says
// whether it has one). No task is ErrOwnTaskNotFound and a done one is
// OwnTaskIgnored, with cur unchanged; otherwise it is cur with the edit's
// fields, by and now as By and Changed, and OwnTaskUpdated.
func EditOwnTask(cur OwnTask, ok bool, edit func(OwnTask) (OwnTask, error), by string, now time.Time) (OwnTask, string, error) {
	switch {
	case !ok:
		return cur, "", ErrOwnTaskNotFound
	case cur.State == OwnTaskDone:
		return cur, OwnTaskIgnored, nil
	}
	next, err := edit(cur)
	if err != nil {
		return cur, "", err
	}
	cur = cur.WithEdit(next)
	cur.By, cur.Changed = by, now
	return cur, OwnTaskUpdated, nil
}

// OwnTaskPut is how PutOwnTask is to add a task.
type OwnTaskPut struct {
	// New: the task must be new (a ref Mergepace made); a ref already kept
	// is ErrOwnTaskTaken and nothing changes.
	New bool
	// KeepOrder: an open task updated keeps its Order (the caller sent
	// none).
	KeepOrder bool
	// MaxOpen is the most open tasks the repository may have; 0 is
	// OwnTasksOpenMax.
	MaxOpen int
	// Edit, when set, makes the call an edit of an open task: it never
	// adds one. Edit gets the task as the list keeps it, read under the
	// list's lock, and returns the task to keep (Title, URL, Paths,
	// DoneWhen, Priority, OwnTaskFields, and Order unless it is zero; the rest is ignored), or an error that changes
	// nothing. So two edits of one task at once each start from what the
	// other saved, and each keeps its own change. No open task is
	// ErrOwnTaskNotFound; a done one is OwnTaskIgnored. The task's t
	// (Repo, Ref, By) names it; its other fields aren't read.
	Edit func(cur OwnTask) (OwnTask, error)
	// KeepBy, when set, is a "by" an update of an open task keeps: a task
	// that waits for a person under it stays so whoever edits or sends it
	// again (only PassOwnTask changes it).
	KeepBy string
}

// PutOwnTask adds t (Repo, Ref, Title, URL, Paths, DoneWhen, Priority,
// OwnTaskFields, Order, By) to its repository's list at now, or updates the open task
// with its ref, and says which (OwnTaskAdded, OwnTaskUpdated). A task
// with its ref that is done is left as it is (OwnTaskIgnored). Each call
// counts as a change: past OwnTaskChangesPerMinute in the repository's
// minute it is ErrOwnTaskRate. Adding past opts.MaxOpen open tasks is
// ErrOwnTasksFull. Refused calls change nothing and aren't counted.
func (db *DB) PutOwnTask(ctx context.Context, t OwnTask, opts OwnTaskPut, now time.Time) (string, error) {
	repo := strings.ToLower(t.Repo)
	now = now.UTC()
	maxOpen := opts.MaxOpen
	if maxOpen <= 0 {
		maxOpen = OwnTasksOpenMax
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockOwnTasks(ctx, tx, repo); err != nil {
		return "", err
	}
	var state string
	err = tx.QueryRow(ctx, `SELECT state FROM own_tasks WHERE lower(repo) = $1 AND ref = $2`, repo, t.Ref).Scan(&state)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		state = ""
	case err != nil:
		return "", err
	}
	if state != "" && opts.New {
		return "", ErrOwnTaskTaken
	}
	if opts.Edit != nil {
		switch state {
		case "":
			return "", ErrOwnTaskNotFound
		case OwnTaskDone:
			return OwnTaskIgnored, nil
		}
		cur, err := scanOwnTask(tx.QueryRow(ctx, `SELECT `+ownTaskColumns+` FROM own_tasks WHERE lower(repo) = $1 AND ref = $2`, repo, t.Ref))
		if err != nil {
			return "", err
		}
		next, err := opts.Edit(cur)
		if err != nil {
			return "", err
		}
		t.Order, opts.KeepOrder = cur.Order, false
		t = t.WithEdit(next)
	}
	paths, after := orEmpty(t.Paths), orEmpty(t.After)
	if err := countOwnTaskChange(ctx, tx, repo, now); err != nil {
		return "", err
	}
	did := OwnTaskIgnored
	switch state {
	case "":
		var open int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM own_tasks WHERE repo = $1 AND state = 'open'`, repo).Scan(&open); err != nil {
			return "", err
		}
		if open >= maxOpen {
			return "", ErrOwnTasksFull
		}
		if _, err := tx.Exec(ctx, `INSERT INTO own_tasks (repo, ref, title, url, paths, done_when, priority, order_at, state, changed_by, changed_at,
			what, after_refs, how_to_check, not_in_task, design)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'open', $9, $10, $11, $12, $13, $14, $15)`,
			repo, t.Ref, t.Title, t.URL, paths, t.DoneWhen, t.Priority, t.Order.UTC(), t.By, now,
			t.What, after, t.HowToCheck, t.NotInTask, t.Design); err != nil {
			return "", err
		}
		did = OwnTaskAdded
	case OwnTaskOpen:
		if _, err := tx.Exec(ctx, `UPDATE own_tasks SET title = $3, url = $4, paths = $5, done_when = $6, priority = $7,
			order_at = CASE WHEN $8::boolean THEN order_at ELSE $9::timestamptz END,
			changed_by = CASE WHEN $17 <> '' AND changed_by = $17 THEN changed_by ELSE $10 END, changed_at = $11,
			what = $12, after_refs = $13, how_to_check = $14, not_in_task = $15, design = $16
			WHERE lower(repo) = $1 AND ref = $2`,
			repo, t.Ref, t.Title, t.URL, paths, t.DoneWhen, t.Priority, opts.KeepOrder, t.Order.UTC(), t.By, now,
			t.What, after, t.HowToCheck, t.NotInTask, t.Design, opts.KeepBy); err != nil {
			return "", err
		}
		did = OwnTaskUpdated
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	db.cleanOwnTasks(ctx, now)
	return did, nil
}

// RemoveOwnTask removes repo's open task ref at now, for by, and returns
// it. No such task is ErrOwnTaskNotFound; a done one is ErrOwnTaskIsDone
// (it stays, so its ref is never added again). It counts as a change, as
// PutOwnTask's do.
func (db *DB) RemoveOwnTask(ctx context.Context, repo, ref string, now time.Time) (OwnTask, error) {
	repo = strings.ToLower(repo)
	now = now.UTC()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return OwnTask{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockOwnTasks(ctx, tx, repo); err != nil {
		return OwnTask{}, err
	}
	t, err := scanOwnTask(tx.QueryRow(ctx, `SELECT `+ownTaskColumns+` FROM own_tasks WHERE lower(repo) = $1 AND ref = $2`, repo, ref))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return OwnTask{}, ErrOwnTaskNotFound
	case err != nil:
		return OwnTask{}, err
	case t.State == OwnTaskDone:
		return OwnTask{}, ErrOwnTaskIsDone
	}
	if err := countOwnTaskChange(ctx, tx, repo, now); err != nil {
		return OwnTask{}, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM own_tasks WHERE lower(repo) = $1 AND ref = $2`, repo, ref); err != nil {
		return OwnTask{}, err
	}
	// A task made from an error may wait for another one's fix: its saved
	// wait holds the whole task and would put it back on the list.
	if _, err := tx.Exec(ctx, `DELETE FROM app_error_waits WHERE repo = $1 AND ref = $2`, repo, ref); err != nil {
		return OwnTask{}, err
	}
	return t, tx.Commit(ctx)
}

// DoneOwnTask marks repo's open task ref done at now, by by, and returns
// it with true. A task that is done already, or none, is no change
// (false, no error). It isn't counted against the changes per minute: a
// merge must always end its task.
func (db *DB) DoneOwnTask(ctx context.Context, repo, ref, by string, now time.Time) (OwnTask, bool, error) {
	repo = strings.ToLower(repo)
	now = now.UTC()
	t, err := scanOwnTask(db.pool.QueryRow(ctx, `UPDATE own_tasks SET state = 'done', done_at = $3, changed_by = $4, changed_at = $3
		WHERE lower(repo) = $1 AND ref = $2 AND state = 'open' RETURNING `+ownTaskColumns, repo, ref, now, by))
	if errors.Is(err, pgx.ErrNoRows) {
		return OwnTask{}, false, nil
	}
	if err != nil {
		return OwnTask{}, false, err
	}
	db.cleanOwnTasks(ctx, now)
	return t, true, nil
}

// OwnTaskDoneWhenMax is the most characters a task's Done when keeps.
const OwnTaskDoneWhenMax = 10000

// NoteOwnTask puts note, a line of Mergepace's own, on top of what repo's
// task ref says, open or done, cut to OwnTaskDoneWhenMax. With reopen a done
// task opens again, in its old place, for by; without, by is not read. No
// such task is no change (false). It isn't counted against the changes per
// minute, as DoneOwnTask isn't.
func (db *DB) NoteOwnTask(ctx context.Context, repo, ref, by, note string, reopen bool, now time.Time) (OwnTask, bool, error) {
	t, err := scanOwnTask(db.pool.QueryRow(ctx, `UPDATE own_tasks SET done_when = left($3 || E'\n\n' || done_when, $7),
		state = CASE WHEN $4 THEN 'open' ELSE state END, done_at = CASE WHEN $4 THEN NULL ELSE done_at END,
		changed_by = CASE WHEN $4 THEN $5 ELSE changed_by END, changed_at = $6
		WHERE lower(repo) = $1 AND ref = $2 RETURNING `+ownTaskColumns,
		strings.ToLower(repo), ref, note, reopen, by, now.UTC(), OwnTaskDoneWhenMax))
	if errors.Is(err, pgx.ErrNoRows) {
		return OwnTask{}, false, nil
	}
	return t, err == nil, err
}

// PassOwnTask makes repo's open task ref by's, at now, only while it is
// from's: one that is done, gone or already someone else's changes nothing
// (false). So two presses at once, or two server copies, pass it once. It
// isn't counted against the changes per minute, as DoneOwnTask isn't.
func (db *DB) PassOwnTask(ctx context.Context, repo, ref, from, by string, now time.Time) (OwnTask, bool, error) {
	t, err := scanOwnTask(db.pool.QueryRow(ctx, `UPDATE own_tasks SET changed_by = $4, changed_at = $5
		WHERE lower(repo) = $1 AND ref = $2 AND state = 'open' AND changed_by = $3 RETURNING `+ownTaskColumns,
		strings.ToLower(repo), ref, from, by, now.UTC()))
	if errors.Is(err, pgx.ErrNoRows) {
		return OwnTask{}, false, nil
	}
	return t, err == nil, err
}

// OpenOwnTasks lists up to limit (at most 10,000) of repo's open tasks,
// oldest first (Order), then by ref.
func (db *DB) OpenOwnTasks(ctx context.Context, repo string, limit int) ([]OwnTask, error) {
	if limit <= 0 {
		return nil, nil
	}
	limit = min(limit, ownTasksReadMax)
	rows, err := db.pool.Query(ctx, `SELECT `+ownTaskColumns+` FROM own_tasks
		WHERE repo = $1 AND state = 'open' ORDER BY order_at, ref LIMIT $2`, strings.ToLower(repo), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OwnTask
	for rows.Next() {
		t, err := scanOwnTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// doneOwnTasksSQL reads one repository's done tasks through the
// own_tasks_done_repo index (repo, done_at), not every repository's.
const doneOwnTasksSQL = `SELECT ` + ownTaskColumns + ` FROM own_tasks
		WHERE repo = $1 AND state = 'done' AND done_at >= $2 ORDER BY done_at DESC, ref LIMIT $3`

// DoneOwnTasks lists up to limit (at most OwnTasksDoneReadMax) of repo's
// tasks done since, newest done first, then by ref: the done tasks a page
// shows (they are kept OwnTaskKeepDone).
func (db *DB) DoneOwnTasks(ctx context.Context, repo string, since time.Time, limit int) ([]OwnTask, error) {
	if limit <= 0 {
		return nil, nil
	}
	limit = min(limit, OwnTasksDoneReadMax)
	rows, err := db.pool.Query(ctx, doneOwnTasksSQL, strings.ToLower(repo), since, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OwnTask
	for rows.Next() {
		t, err := scanOwnTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// OwnTaskFor is repo's task ref, open or done, and whether there is one.
func (db *DB) OwnTaskFor(ctx context.Context, repo, ref string) (OwnTask, bool, error) {
	t, err := scanOwnTask(db.pool.QueryRow(ctx, `SELECT `+ownTaskColumns+` FROM own_tasks WHERE lower(repo) = $1 AND ref = $2`,
		strings.ToLower(repo), ref))
	if errors.Is(err, pgx.ErrNoRows) {
		return OwnTask{}, false, nil
	}
	if err != nil {
		return OwnTask{}, false, err
	}
	return t, true, nil
}

const ownTaskColumns = `repo, ref, title, url, paths, done_when, priority, order_at, state, done_at, changed_by, changed_at,
	what, after_refs, how_to_check, not_in_task, design`

func scanOwnTask(row pgx.Row) (OwnTask, error) {
	var t OwnTask
	var prio int16
	var done *time.Time
	if err := row.Scan(&t.Repo, &t.Ref, &t.Title, &t.URL, &t.Paths, &t.DoneWhen, &prio, &t.Order, &t.State, &done, &t.By, &t.Changed,
		&t.What, &t.After, &t.HowToCheck, &t.NotInTask, &t.Design); err != nil {
		return OwnTask{}, err
	}
	t.Priority = int(prio)
	if len(t.After) == 0 {
		t.After = nil // none, as for a task kept before the column
	}
	t.Order = t.Order.UTC()
	t.Changed = t.Changed.UTC()
	if done != nil {
		t.DoneAt = done.UTC()
	}
	return t, nil
}

// orEmpty is list, or an empty one for nil: the columns are NOT NULL.
func orEmpty(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

// lockOwnTasks takes repo's list lock for the transaction, so two changes
// at once can't both count under the limits.
func lockOwnTasks(ctx context.Context, tx pgx.Tx, repo string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "own_tasks:"+repo)
	return err
}

// countOwnTaskChange counts one change of repo's list at now, or is
// ErrOwnTaskRate when its minute already has OwnTaskChangesPerMinute. A
// minute starts with the first change after the last one ended. The
// caller holds the list's lock (lockOwnTasks).
func countOwnTaskChange(ctx context.Context, tx pgx.Tx, repo string, now time.Time) error {
	var changes int
	err := tx.QueryRow(ctx, `INSERT INTO own_task_rate (repo, started, changes) VALUES ($1, $2, 1)
		ON CONFLICT (repo) DO UPDATE SET
			started = CASE WHEN own_task_rate.started <= $2 - interval '1 minute' THEN $2 ELSE own_task_rate.started END,
			changes = CASE WHEN own_task_rate.started <= $2 - interval '1 minute' THEN 1 ELSE own_task_rate.changes + 1 END
		RETURNING changes`, repo, now).Scan(&changes)
	if err != nil {
		return err
	}
	if changes > OwnTaskChangesPerMinute {
		return ErrOwnTaskRate
	}
	return nil
}

// cleanOwnTasks deletes up to ownTasksCleanMax tasks done more than
// OwnTaskKeepDone before now, of any repository. Best effort: a failure
// leaves them for the next clean-up.
func (db *DB) cleanOwnTasks(ctx context.Context, now time.Time) {
	_, _ = db.pool.Exec(ctx, `DELETE FROM own_tasks WHERE ctid IN
		(SELECT ctid FROM own_tasks WHERE state = 'done' AND done_at < $1 LIMIT $2)`, now.Add(-OwnTaskKeepDone), ownTasksCleanMax)
}
