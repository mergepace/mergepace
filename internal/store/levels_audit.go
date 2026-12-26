package store

// The audit trail and history of settings at levels.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/levels"
)

// addAudit writes one audit entry.
func addAudit(ctx context.Context, tx pgx.Tx, who Who, level levels.Ref, what, summary string) error {
	_, err := tx.Exec(ctx, `INSERT INTO audit (at, by_id, by_login, level_kind, level_key, level_name, what, summary)
		VALUES (now(), $1, $2, $3, $4, $5, $6, $7)`, who.ID, who.Login, string(level.Kind), level.ID, level.Name, what, oneLine(summary))
	return err
}

// oneLine makes s one line of at most maxSummary characters.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= maxSummary {
		return s
	}
	r := []rune(s)
	return string(r[:maxSummary-1]) + "…"
}

// MaxBelow is the most lower levels LevelsBelow lists; Below.More counts
// the rest.
const MaxBelow = 500

// BelowValue is one lower level's own value of a setting, kept below a
// lock: its level, its value as saved and the setting's version there.
type BelowValue struct {
	Level   levels.Ref
	Value   any
	Version int64
	// Unreadable: the saved value can't be read; Value is nil. Listed all
	// the same (it is a value the lock stops), never dropped.
	Unreadable bool
}

// Below is what LevelsBelow found: the lower levels that set their own
// value of a setting, at most MaxBelow, and how many more there are.
type Below struct {
	Values []BelowValue
	More   int
}

// LevelsBelow lists the levels below level (an organization) that set their
// own value of setting s, or one the workspace set on it (its own where it
// has one), with each one's version: its repositories (those
// its projects hold
// and those whose rows note it as their owner), and for usage budgets the
// shared budgets of its workspace (an organization's lock stops them
// counting, store.AddShared, so its confirmation names them, as it named a
// project's budget before #805). Shared budgets first, then repositories,
// each by name.
func (db *DB) LevelsBelow(ctx context.Context, level levels.Ref, s levels.Setting) (Below, error) {
	d, ok := levels.Lookup(s)
	if !ok {
		return Below{}, fmt.Errorf("Unknown setting %q.", s)
	}
	level = storedRef(level)
	var q string
	var args []any
	switch level.Kind {
	case levels.Org:
		i := strings.LastIndex(level.ID, ":")
		if i <= 0 || i == len(level.ID)-1 {
			return Below{}, errors.New("An organization needs its code host and owner ID. Read them from the code host again.")
		}
		host, owner := level.ID[:i], level.ID[i+1:]
		q = `WITH b AS (
			SELECT 1 AS o, 'repo' AS kind, l.level_key AS key, coalesce(nullif(l.repo_name, ''), r.repo_name, '') AS name, coalesce(l.value, l.workspace_value) AS value, l.version
				FROM level_settings l LEFT JOIN project_repos r ON l.level_key = r.host || ':' || r.repo_id
				WHERE l.level_kind = 'repo' AND l.setting = $3 AND (l.value IS NOT NULL OR l.workspace_value IS NOT NULL) AND l.level_key LIKE $1 || ':%'
					AND (l.owner_id = $2 OR r.project_id IN (SELECT id FROM projects WHERE host = $1 AND owner_id = $2))
			UNION
			SELECT 0, 'shared', w.id::text, w.name, w.budgets, w.version
				FROM workspace_budgets w JOIN workspace_sources s ON s.org_id = w.workspace_id AND s.host = $1 AND s.owner_id = $2
				WHERE $3 = 'usage_budgets')
			SELECT kind, key, name, value, version, count(*) OVER () FROM b ORDER BY o, lower(name), key LIMIT $4`
		args = []any{host, owner, string(s), MaxBelow}
	default:
		return Below{}, nil // a repository has no levels below
	}
	rows, err := db.pool.Query(ctx, q, args...)
	if err != nil {
		return Below{}, err
	}
	defer rows.Close()
	var out Below
	for rows.Next() {
		var kind, key, name string
		var raw []byte
		var b BelowValue
		var total int
		if err := rows.Scan(&kind, &key, &name, &raw, &b.Version, &total); err != nil {
			return Below{}, err
		}
		b.Level = levels.Ref{Kind: levels.Kind(kind), ID: key, Name: name}
		if v, err := decodeValue(d, raw); err == nil {
			b.Value = v
		} else {
			b.Unreadable = true
		}
		out.Values = append(out.Values, b)
		out.More = total - MaxBelow
	}
	if out.More < 0 {
		out.More = 0
	}
	return out, rows.Err()
}

// ChangedBelow is the repositories below the organization level that set
// their own value, by setting, each list by name: "Changed in 3 repositories"
// on the workspace's Rules and Team (docs/design/workspace, "Screens"), in one
// read for the whole page, of every account connected to the workspace. A value the workspace set on a repository isn't a
// change the repository made, so it isn't counted.
func (db *DB) ChangedBelow(ctx context.Context, level levels.Ref) (map[levels.Setting][]string, error) {
	level = storedRef(level)
	i := strings.LastIndex(level.ID, ":")
	if level.Kind != levels.Org || i <= 0 || i == len(level.ID)-1 {
		return nil, nil // nothing is below it
	}
	rows, err := db.pool.Query(ctx, `WITH accounts AS (
			SELECT $1::text AS host, $2::text AS owner_id
			UNION SELECT o.host, o.owner_id FROM workspace_sources s JOIN workspace_sources o ON o.org_id = s.org_id
				WHERE s.host = $1 AND s.owner_id = $2)
		SELECT DISTINCT l.setting, coalesce(nullif(l.repo_name, ''), r.repo_name, '') AS name
		FROM accounts a
		JOIN level_settings l ON l.level_kind = 'repo' AND l.value IS NOT NULL AND l.level_key LIKE a.host || ':%'
		LEFT JOIN project_repos r ON l.level_key = r.host || ':' || r.repo_id
		WHERE l.owner_id = a.owner_id OR r.project_id IN (SELECT p.id FROM projects p WHERE p.host = a.host AND p.owner_id = a.owner_id)
		ORDER BY 1, 2`, level.ID[:i], level.ID[i+1:])
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[levels.Setting][]string{}
	for rows.Next() {
		var set, name string
		if err := rows.Scan(&set, &name); err != nil {
			return nil, err
		}
		if name != "" {
			out[levels.Setting(set)] = append(out[levels.Setting(set)], name)
		}
	}
	return out, rows.Err()
}

// HistoryEntry is what a setting at a level was before one change.
type HistoryEntry struct {
	Version     int64 // the version the change made
	ValueBefore any   // nil: not set before
	LockBefore  levels.Lock
	By          Who
	At          time.Time
	Summary     string
}

// History lists a setting's kept history at a level, newest first.
func (db *DB) History(ctx context.Context, level levels.Ref, s levels.Setting) ([]HistoryEntry, error) {
	d, ok := levels.Lookup(s)
	if !ok {
		return nil, fmt.Errorf("Unknown setting %q.", s)
	}
	key, err := orgSettingsKey(ctx, db.pool, level)
	if err != nil {
		return nil, err
	}
	rows, err := db.pool.Query(ctx, `SELECT version, value_before, lock_before, by_id, by_login, at, summary FROM level_settings_history
		WHERE level_kind = $1 AND level_key = $2 AND setting = $3 ORDER BY version DESC`, string(level.Kind), key, string(s))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HistoryEntry
	for rows.Next() {
		var h HistoryEntry
		var raw []byte
		var lock string
		if err := rows.Scan(&h.Version, &raw, &lock, &h.By.ID, &h.By.Login, &h.At, &h.Summary); err != nil {
			return nil, err
		}
		h.LockBefore = levels.Lock(lock)
		if raw != nil {
			if h.ValueBefore, err = decodeValue(d, raw); err != nil {
				return nil, fmt.Errorf("An earlier value of %s can't be read (%v).", s, err)
			}
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// AuditEntry is one line of the audit log.
type AuditEntry struct {
	ID      int64
	At      time.Time
	By      Who
	Level   levels.Ref
	What    string // the setting, or the action ("project made")
	Summary string
}

// AuditFor lists a level's audit entries, newest first, at most limit.
func (db *DB) AuditFor(ctx context.Context, level levels.Ref, limit int) ([]AuditEntry, error) {
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	level = storedRef(level)
	rows, err := db.pool.Query(ctx, `SELECT id, at, by_id, by_login, level_kind, level_key, level_name, what, summary FROM audit
		WHERE level_kind = $1 AND level_key = $2 ORDER BY at DESC, id DESC LIMIT $3`, string(level.Kind), level.ID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var a AuditEntry
		var kind string
		if err := rows.Scan(&a.ID, &a.At, &a.By.ID, &a.By.Login, &kind, &a.Level.ID, &a.Level.Name, &a.What, &a.Summary); err != nil {
			return nil, err
		}
		a.Level.Kind = levels.Kind(kind)
		out = append(out, a)
	}
	return out, rows.Err()
}

// AuditPageMost caps one page of AuditPage.
const AuditPageMost = 50

// auditAlsoMost caps the other levels AuditPage reads for one page's
// entries (a move of many repositories writes one entry each).
const auditAlsoMost = 2000

// AuditLine is one entry of AuditPage: the entry, and the other levels the
// same change wrote the same entry at (the same time, who, what and
// summary, in one transaction): the repositories a move, an add or a
// remove was about, or the project of a project's entry at its
// organization. AlsoCut is true when they couldn't all be read (more than
// auditAlsoMost for the page): Also may then miss some.
type AuditLine struct {
	AuditEntry
	Also    []levels.Ref
	AlsoCut bool
}

// AuditPage lists a level's audit entries of the last AuditKeep, newest
// first, at most limit (capped at AuditPageMost), after the cursor before
// ("" for the newest): keyset paging on (at, id), so pages join up with no
// entry twice or missing, however many are written meanwhile. next is the
// cursor of the page after this one, "" at the end (the AuditCursor
// AuditEvents uses too). A cursor that can't be read starts from the newest.
func (db *DB) AuditPage(ctx context.Context, level levels.Ref, before AuditCursor, limit int) (list []AuditLine, next AuditCursor, err error) {
	if limit <= 0 || limit > AuditPageMost {
		limit = AuditPageMost
	}
	level = storedRef(level)
	at, id, ok := before.read()
	if !ok {
		at, id = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), 0
	}
	rows, err := db.pool.Query(ctx, `SELECT id, at, by_id, by_login, level_kind, level_key, level_name, what, summary FROM audit
		WHERE level_kind = $1 AND level_key = $2 AND at >= now() - make_interval(secs => $3)
		AND (at, id) < ($4, $5) ORDER BY at DESC, id DESC LIMIT $6`,
		string(level.Kind), level.ID, AuditKeep.Seconds(), at, id, limit+1)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	for rows.Next() {
		var a AuditLine
		var kind string
		if err := rows.Scan(&a.ID, &a.At, &a.By.ID, &a.By.Login, &kind, &a.Level.ID, &a.Level.Name, &a.What, &a.Summary); err != nil {
			return nil, "", err
		}
		a.Level.Kind = levels.Kind(kind)
		list = append(list, a)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	if len(list) > limit {
		list = list[:limit]
		last := list[limit-1]
		next = auditCursor(last.At, last.ID)
	}
	if err := db.auditAlso(ctx, level, list); err != nil {
		return nil, "", err
	}
	return list, next, nil
}

// AuditCursorBefore is a cursor for AuditPage that starts at the newest
// entry before t (t itself left out), for a download that ends at t.
func AuditCursorBefore(t time.Time) AuditCursor {
	// The database keeps microseconds: an entry at t-1µs or earlier is
	// before the cursor whatever its ID, one at t isn't.
	return auditCursor(t.Add(-time.Nanosecond), 1<<63-1)
}

// auditAlso fills each entry's Also: the entries written with it at other
// levels.
func (db *DB) auditAlso(ctx context.Context, level levels.Ref, list []AuditLine) error {
	if len(list) == 0 {
		return nil
	}
	ats := make([]time.Time, 0, len(list))
	for _, a := range list {
		ats = append(ats, a.At)
	}
	rows, err := db.pool.Query(ctx, `SELECT at, by_id, by_login, level_kind, level_key, level_name, what, summary FROM audit
		WHERE at = ANY($1::timestamptz[]) AND NOT (level_kind = $2 AND level_key = $3)
		ORDER BY at DESC, id LIMIT $4`, ats, string(level.Kind), level.ID, auditAlsoMost+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		if n++; n > auditAlsoMost {
			for i := range list {
				list[i].AlsoCut = true
			}
			break
		}
		var o AuditEntry
		var kind string
		if err := rows.Scan(&o.At, &o.By.ID, &o.By.Login, &kind, &o.Level.ID, &o.Level.Name, &o.What, &o.Summary); err != nil {
			return err
		}
		o.Level.Kind = levels.Kind(kind)
		for i := range list {
			a := &list[i]
			if a.At.Equal(o.At) && a.By == o.By && a.What == o.What && a.Summary == o.Summary {
				a.Also = append(a.Also, o.Level)
			}
		}
	}
	return rows.Err()
}

// DeleteOldAudit deletes audit entries older than AuditKeep before now.
func (db *DB) DeleteOldAudit(ctx context.Context, now time.Time) (int64, error) {
	tag, err := db.pool.Exec(ctx, `DELETE FROM audit WHERE at < $1`, now.Add(-AuditKeep))
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
