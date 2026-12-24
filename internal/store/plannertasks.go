package store

// Tasks Mergepace writes for a planner run (tasks design, "Mergepace writes
// the planner's tasks"; #625; migration 0204_planner_tasks.sql says what
// each column holds). The row is saved before the task is written, with the
// start, the title and the hash of the text; the ref is added once the task
// exists. The router counts a task Mergepace's own account opened only
// while its row says a planner's start asked for it and the text is still
// the one saved.

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/launcher"
)

// Limits of planner tasks.
const (
	// PlannerTasksPerStart is the most tasks one start may have written,
	// counted here rather than by the planner's instructions.
	PlannerTasksPerStart = 5
	// maxPlannerTasks bounds the rows kept per repository: past it the
	// oldest change goes first. A task whose row went counts for nothing
	// (fail closed): a person's label or approval still makes it a task.
	maxPlannerTasks = 5000
	// maxPlannerTasksRead bounds the refs one PlannerTasks call asks about.
	maxPlannerTasksRead = 1000
	// plannerTitleMax, plannerRefMax and plannerKeyMax bound what a row
	// keeps.
	plannerTitleMax, plannerRefMax, plannerKeyMax = 300, 50, 128
)

// plannerRole is the launcher role whose starts may have tasks written.
const plannerRole = string(launcher.RolePlanner)

var (
	// ErrNotPlannerStart refuses a row for a start that isn't one of the
	// repository's planner starts (or can't be found).
	ErrNotPlannerStart = errors.New("store: only a planner start of this repository can have tasks written for it")
	// ErrPlannerTaskLimit refuses a row past PlannerTasksPerStart.
	ErrPlannerTaskLimit = errors.New("store: this start already has the most tasks written for it")
	// ErrPlannerTitleTaken refuses a row whose start already has a task of
	// that title with another text; the row returned is the one that
	// exists.
	ErrPlannerTitleTaken = errors.New("store: this start already has a task with that title and other text")
	// ErrPlannerTaskNoRow refuses a ref for a row that isn't saved, or
	// that has another ref already.
	ErrPlannerTaskNoRow = errors.New("store: no saved planner task to give that ref")
)

// plannerTasksStage deletes the rows of an organization's repositories
// with its data ("Delete this organization's data"): they name its tasks.
// Added after the stages already listed, so a deletion under way keeps its
// place in them.
var plannerTasksStage = orgDeleteStage{table: "planner_tasks", key: "repo"}

func init() { orgDeleteStages = append(orgDeleteStages, plannerTasksStage) }

// PlannerTask is one saved row: a task Mergepace writes, or wrote, for a
// planner start.
type PlannerTask struct {
	Repo  string
	Start string
	// Role is the start's role when the row was saved: always "planner".
	Role  string
	Title string
	// Key is the hash of the text Mergepace writes (route.TextKey).
	Key string
	// Ref is the task's ref once it is written, "" until then.
	Ref       string
	SavedAt   time.Time
	ChangedAt time.Time
}

const plannerTaskColumns = `repo, start_id, role, title, text_key, ref, saved_at, changed_at`

func scanPlannerTask(row pgx.Row) (PlannerTask, error) {
	var p PlannerTask
	if err := row.Scan(&p.Repo, &p.Start, &p.Role, &p.Title, &p.Key, &p.Ref, &p.SavedAt, &p.ChangedAt); err != nil {
		return PlannerTask{}, err
	}
	p.SavedAt, p.ChangedAt = p.SavedAt.UTC(), p.ChangedAt.UTC()
	return p, nil
}

// SavePlannerTask saves, before the task is written, that start (one of
// repo's planner starts) asks for a task titled title whose text has the
// hash key. A retry of the same title and key returns the row saved first
// (its Ref says whether the task was written). Refused: a start that isn't
// a planner start of repo (ErrNotPlannerStart), the same title with
// another key (ErrPlannerTitleTaken, with the row that exists) and a start
// that has PlannerTasksPerStart rows (ErrPlannerTaskLimit). The start's row
// is locked while it counts, so two server copies can't pass the limit
// together.
func (db *DB) SavePlannerTask(ctx context.Context, repo, start, title, key string, at time.Time) (PlannerTask, error) {
	repo, start, title, key = strings.ToLower(strings.TrimSpace(repo)), strings.TrimSpace(start), strings.TrimSpace(title), strings.TrimSpace(key)
	switch {
	case repo == "" || start == "":
		return PlannerTask{}, ErrNotPlannerStart
	case title == "" || len(title) > plannerTitleMax:
		return PlannerTask{}, errors.New("store: a planner task needs a title of at most 300 bytes")
	case key == "" || len(key) > plannerKeyMax:
		return PlannerTask{}, errors.New("store: a planner task needs the hash of its text")
	case at.IsZero():
		return PlannerTask{}, errors.New("store: a planner task needs the time it was saved")
	}
	at = at.UTC()
	var out PlannerTask
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		var role string
		err := tx.QueryRow(ctx, `SELECT role FROM launcher_starts WHERE lower(repo) = $1 AND id = $2 FOR UPDATE`, repo, start).Scan(&role)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && role != plannerRole) {
			return ErrNotPlannerStart
		}
		if err != nil {
			return err
		}
		got, err := scanPlannerTask(tx.QueryRow(ctx, `SELECT `+plannerTaskColumns+` FROM planner_tasks
			WHERE repo = $1 AND start_id = $2 AND title = $3`, repo, start, title))
		switch {
		case err == nil && got.Key == key:
			out = got
			return nil
		case err == nil:
			out = got
			return ErrPlannerTitleTaken
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM planner_tasks WHERE repo = $1 AND start_id = $2`, repo, start).Scan(&n); err != nil {
			return err
		}
		if n >= PlannerTasksPerStart {
			return ErrPlannerTaskLimit
		}
		out, err = scanPlannerTask(tx.QueryRow(ctx, `INSERT INTO planner_tasks (repo, start_id, role, title, text_key, saved_at, changed_at)
			VALUES ($1, $2, $3, $4, $5, $6, $6) RETURNING `+plannerTaskColumns, repo, start, role, title, key, at))
		return err
	})
	if err != nil {
		if errors.Is(err, ErrPlannerTitleTaken) {
			return out, err
		}
		return PlannerTask{}, err
	}
	db.prunePlannerTasks(ctx, repo)
	return out, nil
}

// prunePlannerTasks keeps repo's rows to maxPlannerTasks, the oldest
// change going first. Best effort: a failed prune is tried on the next
// save.
func (db *DB) prunePlannerTasks(ctx context.Context, repo string) {
	_, _ = db.pool.Exec(ctx, `DELETE FROM planner_tasks WHERE repo = $1 AND (start_id, title) IN (
		SELECT start_id, title FROM planner_tasks WHERE repo = $1
		ORDER BY changed_at DESC, start_id DESC, title DESC OFFSET $2)`, repo, maxPlannerTasks)
}

// SetPlannerTaskRef saves that the task start asked for under title was
// written as ref. Refused (ErrPlannerTaskNoRow) when no such row is saved
// or it has another ref; setting the same ref again changes nothing. A ref
// another row has is refused by the database.
func (db *DB) SetPlannerTaskRef(ctx context.Context, repo, start, title, ref string, at time.Time) error {
	ref = strings.TrimSpace(ref)
	if ref == "" || len(ref) > plannerRefMax {
		return errors.New("store: a planner task's ref is 1 to 50 bytes")
	}
	tag, err := db.pool.Exec(ctx, `UPDATE planner_tasks SET ref = $4, changed_at = $5
		WHERE repo = $1 AND start_id = $2 AND title = $3 AND (ref = '' OR ref = $4)`,
		strings.ToLower(strings.TrimSpace(repo)), strings.TrimSpace(start), strings.TrimSpace(title), ref, at.UTC())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrPlannerTaskNoRow
	}
	return nil
}

// EditPlannerTaskText saves, before Mergepace edits the written task ref,
// the hash of its new text (newKey) in place of oldKey: only while the row
// still holds oldKey, so an edit Mergepace didn't make is never taken for
// its own. ok false when no row of ref holds oldKey (it no longer counts,
// and the edit makes it count for nothing).
func (db *DB) EditPlannerTaskText(ctx context.Context, repo, ref, oldKey, newKey string, at time.Time) (ok bool, err error) {
	ref, oldKey, newKey = strings.TrimSpace(ref), strings.TrimSpace(oldKey), strings.TrimSpace(newKey)
	if ref == "" || oldKey == "" || newKey == "" || len(newKey) > plannerKeyMax {
		return false, errors.New("store: an edit of a planner task needs its ref and both hashes")
	}
	tag, err := db.pool.Exec(ctx, `UPDATE planner_tasks SET text_key = $4, changed_at = $5
		WHERE repo = $1 AND ref = $2 AND text_key = $3`,
		strings.ToLower(strings.TrimSpace(repo)), ref, oldKey, newKey, at.UTC())
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// PlannerTasks reads the rows of those of refs that have been written in
// repo (ref → row). A ref missing from the answer has no row. At most
// maxPlannerTasksRead refs: more is an error, so no ref is taken for one
// with no row.
func (db *DB) PlannerTasks(ctx context.Context, repo string, refs []string) (map[string]PlannerTask, error) {
	if len(refs) > maxPlannerTasksRead {
		return nil, errors.New("store: more planner tasks asked about than one read answers")
	}
	out := map[string]PlannerTask{}
	if len(refs) == 0 {
		return out, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT `+plannerTaskColumns+` FROM planner_tasks
		WHERE repo = $1 AND ref = ANY($2)`, strings.ToLower(strings.TrimSpace(repo)), refs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		p, err := scanPlannerTask(rows)
		if err != nil {
			return nil, err
		}
		out[p.Ref] = p
	}
	return out, rows.Err()
}
