package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/apperrors"
)

// Errors from a team's own app (#569; docs/design/errors/README.md, "What
// is kept"): each kind of error a repository's error tool sent, with its
// counts per day. Migration 0206_app_errors.sql says what each column
// holds. The requests already counted share the task webhook's table and
// limit (FirstTaskHookRequest), keyed by the connection's ID instead of a
// repository, so each connection has its own limit.

// appErrorStages delete an organization's errors with its data, the days
// before their kinds. init functions run in file-name order, so these
// stages may come before those other files add; a deletion under way only
// runs a stage again, so nothing is lost.
var appErrorStages = []orgDeleteStage{
	{table: "app_error_days", key: "repo"},
	{table: "app_error_kinds", key: "repo"},
	{table: "app_error_watches", key: "repo"},
}

func init() { orgDeleteStages = append(orgDeleteStages, appErrorStages...) }

// AppErrorKind is one saved kind of error.
type AppErrorKind struct {
	Repo, Key                   string
	Type, File, Function, Group string
	// Text is outside text, empty once apperrors.TextFor passed since
	// LastSeen.
	Text      string
	Fatal     bool
	Versions  []string // the newest apperrors.MaxVersions, newest last
	URL       string
	Seen      int64 // every sighting
	People    int64 // the most one sighting reached
	FirstSeen time.Time
	LastSeen  time.Time
}

// FirstAppErrorRequest saves that a request to the error tool connection
// conn signed sig arrived at at, and says whether it is the first with
// that signature since expired: FirstTaskHookRequest, keyed by the
// connection. Past TaskHookSeenMax at once it is apperrors.ErrBusy.
func (db *DB) FirstAppErrorRequest(ctx context.Context, conn, sig string, at, expired time.Time) (bool, error) {
	if !strings.HasPrefix(conn, "c-") {
		return false, errors.New("store: an error request needs its connection")
	}
	first, err := db.FirstTaskHookRequest(ctx, conn, sig, at, expired)
	if errors.Is(err, ErrTaskHookBusy) {
		return false, apperrors.ErrBusy
	}
	return first, err
}

// ForgetAppErrorRequest undoes FirstAppErrorRequest.
func (db *DB) ForgetAppErrorRequest(ctx context.Context, conn, sig string) error {
	return db.ForgetTaskHookRequest(ctx, conn, sig)
}

// SaveAppErrors counts reports under repo's kinds, in one transaction
// under repo's lock, so two server copies saving the same new kind make
// one row and both counts. A report of a new kind is not counted when
// repo has apperrors.MaxKinds kinds already: full says how many. kept is
// how many were counted. Reports of one kind in the same call are summed.
func (db *DB) SaveAppErrors(ctx context.Context, repo string, reports []apperrors.Report, now time.Time) (kept, full int, err error) {
	repo = strings.ToLower(strings.TrimSpace(repo))
	if !strings.Contains(repo, "/") {
		return 0, 0, errors.New("store: errors need their repository")
	}
	byKey := map[string][]apperrors.Report{}
	for _, r := range reports {
		if r.Type == "" {
			return 0, 0, errors.New("store: an error needs its type")
		}
		byKey[r.Key()] = append(byKey[r.Key()], r)
	}
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		kept, full = 0, 0
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('app_errors ' || $1, 0))`, repo); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM app_error_kinds WHERE repo = $1`, repo).Scan(&n); err != nil {
			return err
		}
		for _, k := range keys {
			group := byKey[k]
			var known bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app_error_kinds WHERE repo = $1 AND kind = $2)`, repo, k).Scan(&known); err != nil {
				return err
			}
			if !known && n >= apperrors.MaxKinds {
				full += len(group)
				continue
			}
			if !known {
				n++
			}
			for _, r := range group {
				if err := saveAppError(ctx, tx, repo, k, r); err != nil {
					return err
				}
				kept++
			}
		}
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	return kept, full, nil
}

// saveAppError adds one report to its kind and its day.
func saveAppError(ctx context.Context, tx pgx.Tx, repo, key string, r apperrors.Report) error {
	at := r.At.UTC()
	if _, err := tx.Exec(ctx, `INSERT INTO app_error_kinds AS k (repo, kind, type, file, function, grp, text, fatal, versions, url, seen, people, first_seen, last_seen)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, CASE WHEN $9 = '' THEN '{}'::text[] ELSE ARRAY[$9] END, $10, $11, $12, $13, $13)
		ON CONFLICT (repo, kind) DO UPDATE SET
			text = CASE WHEN EXCLUDED.text <> '' AND EXCLUDED.last_seen >= k.last_seen THEN EXCLUDED.text ELSE k.text END,
			url = CASE WHEN EXCLUDED.url <> '' AND EXCLUDED.last_seen >= k.last_seen THEN EXCLUDED.url ELSE k.url END,
			fatal = k.fatal OR EXCLUDED.fatal,
			versions = CASE WHEN $9 = '' OR $9 = ANY(k.versions) THEN k.versions
				ELSE (array_append(k.versions, $9::text))[GREATEST(cardinality(k.versions) + 2 - $14, 1):] END,
			seen = k.seen + EXCLUDED.seen,
			people = GREATEST(k.people, EXCLUDED.people),
			first_seen = LEAST(k.first_seen, EXCLUDED.first_seen),
			last_seen = GREATEST(k.last_seen, EXCLUDED.last_seen)`,
		repo, key, r.Type, r.File, r.Function, r.Group, r.Text, r.Fatal, r.Version, r.URL, r.Count, r.People, at, apperrors.MaxVersions); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO app_error_days AS d (repo, kind, day, seen) VALUES ($1, $2, $3::date, $4)
		ON CONFLICT (repo, kind, day) DO UPDATE SET seen = d.seen + EXCLUDED.seen`, repo, key, at.Format(time.DateOnly), r.Count)
	return err
}

// AppErrorKinds returns repo's kinds of error, the last seen first, at
// most limit (apperrors.MaxKinds at most).
func (db *DB) AppErrorKinds(ctx context.Context, repo string, limit int) ([]AppErrorKind, error) {
	limit = min(max(limit, 1), apperrors.MaxKinds)
	rows, err := db.pool.Query(ctx, `SELECT repo, kind, type, file, function, grp, text, fatal, versions, url, seen, people, first_seen, last_seen
		FROM app_error_kinds WHERE repo = lower($1) ORDER BY last_seen DESC, kind LIMIT $2`, strings.TrimSpace(repo), limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (AppErrorKind, error) {
		var k AppErrorKind
		err := row.Scan(&k.Repo, &k.Key, &k.Type, &k.File, &k.Function, &k.Group, &k.Text, &k.Fatal, &k.Versions, &k.URL,
			&k.Seen, &k.People, &k.FirstSeen, &k.LastSeen)
		k.FirstSeen, k.LastSeen = k.FirstSeen.UTC(), k.LastSeen.UTC()
		return k, err
	})
}

// AppErrorDays returns how often repo's kind key was seen on each day
// since since (UTC), the oldest first.
func (db *DB) AppErrorDays(ctx context.Context, repo, key string, since time.Time) (map[string]int64, error) {
	rows, err := db.pool.Query(ctx, `SELECT to_char(day, 'YYYY-MM-DD'), seen FROM app_error_days
		WHERE repo = lower($1) AND kind = $2 AND day >= $3::date ORDER BY day`, strings.TrimSpace(repo), key, since.UTC().Format(time.DateOnly))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var day string
		var n int64
		if err := rows.Scan(&day, &n); err != nil {
			return nil, err
		}
		out[day] = n
	}
	return out, rows.Err()
}

// DeleteOldAppErrors empties the text of kinds last seen
// apperrors.TextFor before now, and deletes the kinds (with their days)
// and the days last seen apperrors.KeepFor before it. It returns the rows
// changed.
func (db *DB) DeleteOldAppErrors(ctx context.Context, now time.Time) (int64, error) {
	var n int64
	old := now.Add(-apperrors.KeepFor).UTC()
	for _, q := range []struct {
		sql string
		at  any
	}{
		{`UPDATE app_error_kinds SET text = '' WHERE text <> '' AND last_seen < $1`, now.Add(-apperrors.TextFor).UTC()},
		{`DELETE FROM app_error_kinds WHERE last_seen < $1`, old},
		{`DELETE FROM app_error_days WHERE day < $1::date`, old.Format(time.DateOnly)},
	} {
		tag, err := db.pool.Exec(ctx, q.sql, q.at)
		if err != nil {
			return n, err
		}
		n += tag.RowsAffected()
	}
	return n, nil
}

var _ apperrors.Watches = (*DB)(nil)

// StartErrorWatch saves w as the watch of repo's task w.Ref after its fix
// merged (#573), replacing the watch of an earlier fix; fixes is how many
// fixes of the task merged, w's counted. A waiting task's watch
// (w.WaitsFor set) watches another task's fix, so it counts as no fix of
// its own. The same fix saved again (the same commit) changes nothing, so
// a merge told twice, or to two server copies, counts once.
func (db *DB) StartErrorWatch(ctx context.Context, repo string, w apperrors.Watch) (int, error) {
	repo = strings.ToLower(strings.TrimSpace(repo))
	if !strings.Contains(repo, "/") || w.Ref == "" || w.Commit == "" {
		return 0, errors.New("store: a watch needs its repository, task and commit")
	}
	var fixes int
	err := db.pool.QueryRow(ctx, `INSERT INTO app_error_watches AS w (repo, ref, by_, kinds, commit_sha, merged_at, fixes, waits_for, old,
			deployed_at, state, since, version)
		VALUES ($1, $2, $3, $4, $5, $6, CASE WHEN $7 = '' THEN 1 ELSE 0 END, $7, $8, NULL, $9, $10, '')
		ON CONFLICT (repo, ref) DO UPDATE SET by_ = EXCLUDED.by_, kinds = EXCLUDED.kinds, commit_sha = EXCLUDED.commit_sha,
			merged_at = EXCLUDED.merged_at, fixes = w.fixes + CASE WHEN EXCLUDED.waits_for = '' THEN 1 ELSE 0 END, waits_for = EXCLUDED.waits_for, old = EXCLUDED.old,
			deployed_at = NULL, state = EXCLUDED.state, since = EXCLUDED.since, version = ''
		WHERE lower(w.commit_sha) <> lower(EXCLUDED.commit_sha)
		RETURNING fixes`,
		repo, w.Ref, w.By, nonNil(w.Kinds), w.Commit, w.MergedAt.UTC(), w.WaitsFor, nonNil(w.Old), w.State, w.Since.UTC()).Scan(&fixes)
	if errors.Is(err, pgx.ErrNoRows) {
		err = db.pool.QueryRow(ctx, `SELECT fixes FROM app_error_watches WHERE repo = $1 AND ref = $2`, repo, w.Ref).Scan(&fixes)
	}
	return fixes, err
}

// ErrorWatches are repo's watches still watching, the oldest merge first,
// at most apperrors.MaxWatches.
func (db *DB) ErrorWatches(ctx context.Context, repo string) ([]apperrors.Watch, error) {
	return db.queryErrorWatches(ctx, `SELECT `+errorWatchCols+`
		FROM app_error_watches WHERE repo = lower($1) AND state = $2 ORDER BY merged_at, ref LIMIT $3`,
		strings.TrimSpace(repo), apperrors.Watching, apperrors.MaxWatches)
}

// MoveErrorWatch saves w's state, old versions and deploy time when the
// watch of w.Ref for the same fix is still in state from; moved is false
// when it isn't (another server copy moved it first, or a newer fix
// replaced it).
func (db *DB) MoveErrorWatch(ctx context.Context, repo string, w apperrors.Watch, from string) (bool, error) {
	tag, err := db.pool.Exec(ctx, `UPDATE app_error_watches SET old = $4, deployed_at = $5, state = $6, since = $7, version = $8
		WHERE repo = lower($1) AND ref = $2 AND lower(commit_sha) = lower($3) AND state = $9`,
		strings.TrimSpace(repo), w.Ref, w.Commit, nonNil(w.Old), nullTime(w.DeployedAt), w.State, w.Since.UTC(), w.Version, from)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// ErrorVersions are the versions repo's kinds were seen in, by their
// tasks' kind refs, each kind's newest last, without repeats.
func (db *DB) ErrorVersions(ctx context.Context, repo string, kinds []string) ([]string, error) {
	rows, err := db.pool.Query(ctx, `SELECT versions FROM app_error_kinds
		WHERE repo = lower($1) AND ($2::text || left(kind, $3::int)) = ANY($4::text[]) ORDER BY last_seen, kind`,
		strings.TrimSpace(repo), apperrors.RefPrefix, apperrors.KindRefLen, nonNil(kinds))
	if err != nil {
		return nil, err
	}
	lists, err := pgx.CollectRows(rows, pgx.RowTo[[]string])
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, vs := range lists {
		for _, v := range vs {
			if !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
	}
	return out, nil
}

// appErrorDaysMax bounds the rows AppErrorKindDays reads.
const appErrorDaysMax = 100000

// AppErrorKindDays returns the kinds of error seen since since (UTC) in
// the repositories repos, or, when repos is nil, in every repository of
// the organization owner, with how often each was seen on each day: what
// apperrors.WouldMake counts. A kind is one entry for each repository.
// ok is false when more rows exist than were read, so the answer is not
// the whole.
func (db *DB) AppErrorKindDays(ctx context.Context, owner string, repos []string, since time.Time) (kinds []apperrors.KindDays, ok bool, err error) {
	names := make([]string, 0, len(repos))
	for _, r := range repos {
		names = append(names, strings.ToLower(strings.TrimSpace(r)))
	}
	where, arg := `d.repo = ANY($2)`, any(names)
	if repos == nil {
		esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.ToLower(strings.TrimSpace(owner)))
		where, arg = `d.repo LIKE $2`, any(esc+"/%")
	}
	rows, err := db.pool.Query(ctx, `SELECT d.repo, d.kind, k.fatal, to_char(d.day, 'YYYY-MM-DD'), d.seen
		FROM app_error_days d JOIN app_error_kinds k ON k.repo = d.repo AND k.kind = d.kind
		WHERE d.day >= $1::date AND `+where+` ORDER BY d.repo, d.kind, d.day LIMIT $3`,
		since.UTC().Format(time.DateOnly), arg, appErrorDaysMax+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var cur string
	n := 0
	for rows.Next() {
		var repo, kind, day string
		var fatal bool
		var seen int64
		if err := rows.Scan(&repo, &kind, &fatal, &day, &seen); err != nil {
			return nil, false, err
		}
		if n++; n > appErrorDaysMax {
			return kinds, false, rows.Err()
		}
		if id := repo + "\x00" + kind; id != cur {
			cur = id
			kinds = append(kinds, apperrors.KindDays{Fatal: fatal, Days: map[string]int64{}})
		}
		kinds[len(kinds)-1].Days[day] = seen
	}
	return kinds, true, rows.Err()
}
