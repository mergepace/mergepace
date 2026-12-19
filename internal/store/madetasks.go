package store

// Tasks made from several with the Report's "Make one task" (#34;
// migration 0188_made_tasks.sql says what each column holds): what was
// made, what was done with each old task, and Undo for 7 days. The old
// tasks Mergepace couldn't close stay set aside (MadeTaskSetAside) for
// every hand-out, on every server copy and after a restart.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// What was done with an old task (MadeOld.How).
const (
	// MadeClosedOwn: an own task closed as "Joined into <ref>".
	MadeClosedOwn = "closed_own"
	// MadeClosedIssue: an issue commented on and closed.
	MadeClosedIssue = "closed_issue"
	// MadeSetAside: never handed out while the row stands; a person
	// closes it where it is kept.
	MadeSetAside = "set_aside"
)

// Limits of made tasks.
const (
	// MadeTaskUndoFor is how long Undo is offered.
	MadeTaskUndoFor = 7 * 24 * time.Hour
	// MadeTaskOldsMax is the most old tasks one made task joins.
	MadeTaskOldsMax = 50
	// madeTaskKeep is how long a row is kept once it sets nothing aside.
	madeTaskKeep = 90 * 24 * time.Hour
	// madeTasksReadMax bounds the rows read for one repository.
	madeTasksReadMax = 200
	// madeTextMax bounds a ref, title or login kept.
	madeRefMax, madeTitleMax, madeByMax = 50, 300, 100
)

// madeTasksStage deletes the rows of an organization's repositories with
// its data ("Delete this organization's data"): they name people and
// tasks. Added after the stages already listed, so a deletion under way
// keeps its place in them.
var madeTasksStage = orgDeleteStage{table: "made_tasks", key: "repo"}

func init() { orgDeleteStages = append(orgDeleteStages, madeTasksStage) }

// MadeOld is one old task joined into a made task. Title is outside text.
type MadeOld struct {
	Ref   string `json:"ref"`
	Title string `json:"title"`
	How   string `json:"how"`
}

// MadeTask is one press of "Make the task".
type MadeTask struct {
	ID     int64
	Repo   string
	Ref    string
	Title  string
	By     string
	MadeAt time.Time
	// UndoneAt is when Undo was pressed; zero while it stands.
	UndoneAt time.Time
	Olds     []MadeOld
}

// JoinedBy is how an own task closed for m says so ("joined into mp-1a2b3c"),
// in the task's changed_by: Undo reopens only the tasks closed that way.
func (m MadeTask) JoinedBy() string { return "joined into " + m.Ref }

// SaveMadeTask keeps m (Repo, Ref, Title, By, MadeAt and Olds) and returns
// its ID. Rows undone, or older than 90 days, that set nothing aside go.
func (db *DB) SaveMadeTask(ctx context.Context, m MadeTask) (int64, error) {
	switch {
	case m.Repo == "" || m.Ref == "" || len(m.Ref) > madeRefMax:
		return 0, errors.New("store: a made task needs a repository and a ref of at most 50 bytes")
	case m.Title == "" || len(m.Title) > madeTitleMax || len(m.By) > madeByMax:
		return 0, errors.New("store: a made task needs a title of at most 300 bytes")
	case len(m.Olds) == 0 || len(m.Olds) > MadeTaskOldsMax:
		return 0, errors.New("store: a made task joins 1 to 50 old tasks")
	case m.MadeAt.IsZero():
		return 0, errors.New("store: a made task needs the time it was made")
	}
	for i, o := range m.Olds {
		switch o.How {
		case MadeClosedOwn, MadeClosedIssue, MadeSetAside:
		default:
			return 0, errors.New("store: an old task needs what was done with it")
		}
		if o.Ref == "" || len(o.Ref) > madeRefMax {
			return 0, errors.New("store: an old task needs a ref of at most 50 bytes")
		}
		m.Olds[i].Title = cut(o.Title, madeTitleMax)
	}
	olds, err := json.Marshal(m.Olds)
	if err != nil {
		return 0, err
	}
	at := m.MadeAt.UTC()
	var id int64
	if err := db.pool.QueryRow(ctx, `INSERT INTO made_tasks (repo, ref, title, made_by, made_at, olds)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
		strings.ToLower(m.Repo), m.Ref, m.Title, m.By, at, olds).Scan(&id); err != nil {
		return 0, err
	}
	// Best effort: a row that no longer sets anything aside, undone or old.
	_, _ = db.pool.Exec(ctx, `DELETE FROM made_tasks WHERE made_at < $1
		AND (undone_at IS NOT NULL OR NOT olds @> '[{"how": "set_aside"}]')`, at.Add(-madeTaskKeep))
	return id, nil
}

const madeTaskColumns = `id, repo, ref, title, made_by, made_at, undone_at, olds`

func scanMadeTask(row pgx.Row) (MadeTask, error) {
	var m MadeTask
	var undone *time.Time
	var olds []byte
	if err := row.Scan(&m.ID, &m.Repo, &m.Ref, &m.Title, &m.By, &m.MadeAt, &undone, &olds); err != nil {
		return MadeTask{}, err
	}
	if undone != nil {
		m.UndoneAt = undone.UTC()
	}
	m.MadeAt = m.MadeAt.UTC()
	if err := json.Unmarshal(olds, &m.Olds); err != nil {
		return MadeTask{}, err
	}
	return m, nil
}

// MadeTasksSince lists repo's made tasks made at or after since, undone
// ones included, newest first (at most 200).
func (db *DB) MadeTasksSince(ctx context.Context, repo string, since time.Time) ([]MadeTask, error) {
	return db.madeTasks(ctx, `SELECT `+madeTaskColumns+` FROM made_tasks
		WHERE repo = $1 AND made_at >= $2 ORDER BY made_at DESC, id DESC LIMIT $3`,
		strings.ToLower(repo), since.UTC(), madeTasksReadMax)
}

// MadeTasksSetAside lists repo's made tasks that still set an old task
// aside (not undone), newest first (at most 200), for showing them; what
// the router hands out reads MadeTaskSetAside, which has no such cap.
func (db *DB) MadeTasksSetAside(ctx context.Context, repo string) ([]MadeTask, error) {
	return db.madeTasks(ctx, `SELECT `+madeTaskColumns+` FROM made_tasks
		WHERE repo = $1 AND undone_at IS NULL AND olds @> '[{"how": "set_aside"}]'
		ORDER BY made_at DESC, id DESC LIMIT $2`, strings.ToLower(repo), madeTasksReadMax)
}

func (db *DB) madeTasks(ctx context.Context, sql string, args ...any) ([]MadeTask, error) {
	rows, err := db.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MadeTask
	for rows.Next() {
		m, err := scanMadeTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MadeTaskSetAside is, for each old task repo's made tasks still set
// aside, the ref of the task it was joined into (route.Joined); when one
// was set aside by several, the newest made task wins. The router hands
// none of them out.
//
// It reads every row that still sets a task aside, with no cap on rows
// (#95): a cap would drop the oldest rows, and their tasks would be handed
// out again with no notice, a rule loosened silently. Rows that set
// nothing aside are pruned (SaveMadeTask), and the read keeps one line
// per old task, so its size is the repository's tasks set aside: at most
// MadeTaskOldsMax for each press of "Make the task".
func (db *DB) MadeTaskSetAside(ctx context.Context, repo string) (map[string]string, error) {
	rows, err := db.pool.Query(ctx, `SELECT DISTINCT ON (o->>'ref') o->>'ref', m.ref
		FROM made_tasks m, jsonb_array_elements(m.olds) o
		WHERE m.repo = $1 AND m.undone_at IS NULL AND m.olds @> '[{"how": "set_aside"}]'
			AND o->>'how' = 'set_aside'
		ORDER BY o->>'ref', m.made_at DESC, m.id DESC`, strings.ToLower(repo))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var old, into string
		if err := rows.Scan(&old, &into); err != nil {
			return nil, err
		}
		out[old] = into
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// UndoMadeTask marks repo's made task id undone at now, once, within
// MadeTaskUndoFor of when it was made. ok is false (and nothing changes)
// when there is no such task, it is undone already, or its Undo ended.
func (db *DB) UndoMadeTask(ctx context.Context, repo string, id int64, now time.Time) (MadeTask, bool, error) {
	now = now.UTC()
	m, err := scanMadeTask(db.pool.QueryRow(ctx, `UPDATE made_tasks SET undone_at = $3
		WHERE repo = $1 AND id = $2 AND undone_at IS NULL AND made_at > $4
		RETURNING `+madeTaskColumns, strings.ToLower(repo), id, now, now.Add(-MadeTaskUndoFor)))
	if errors.Is(err, pgx.ErrNoRows) {
		return MadeTask{}, false, nil
	}
	if err != nil {
		return MadeTask{}, false, err
	}
	return m, true, nil
}

// CloseJoinedOwnTasks closes repo's open own tasks refs as joined (by, the
// made task's JoinedBy) and returns the refs it closed.
func (db *DB) CloseJoinedOwnTasks(ctx context.Context, repo string, refs []string, by string, now time.Time) ([]string, error) {
	return db.joinOwn(ctx, `UPDATE own_tasks SET state = 'done', done_at = $3, changed_by = $4, changed_at = $3
		WHERE lower(repo) = $1 AND ref = ANY($2) AND state = 'open' RETURNING ref`, repo, refs, now, by)
}

// ReopenJoinedOwnTasks opens again those of repo's own tasks refs that
// were closed as joined by (Undo), and returns the refs it opened. A task
// done any other way since stays done.
func (db *DB) ReopenJoinedOwnTasks(ctx context.Context, repo string, refs []string, by string, now time.Time) ([]string, error) {
	return db.joinOwn(ctx, `UPDATE own_tasks SET state = 'open', done_at = NULL, changed_by = 'undo: ' || $4, changed_at = $3
		WHERE lower(repo) = $1 AND ref = ANY($2) AND state = 'done' AND changed_by = $4 RETURNING ref`, repo, refs, now, by)
}

func (db *DB) joinOwn(ctx context.Context, sql, repo string, refs []string, now time.Time, by string) ([]string, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	if by == "" || len(refs) > MadeTaskOldsMax {
		return nil, errors.New("store: joining own tasks needs who and at most 50 refs")
	}
	rows, err := db.pool.Query(ctx, sql, strings.ToLower(repo), refs, now.UTC(), by)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, err
		}
		out = append(out, ref)
	}
	return out, rows.Err()
}
