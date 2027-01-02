package store

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/weakspot"
)

// Weak spots (docs/design/weakspots/README.md; migration
// 0229_weak_spots.sql): the counts of each repository and day, read from
// what is saved already, and which workspaces are counted. The rules are in
// internal/weakspot; this file only reads and saves.

const (
	// KeepWeakDays is how long counts and repositories' types are kept.
	KeepWeakDays = 90 * 24 * time.Hour
	// maxWeakRepos bounds the repositories one run looks at.
	maxWeakRepos = 5000
)

// weakStages delete an account's counts with its data. Added after the
// stages already listed.
var weakStages = []orgDeleteStage{
	{table: "weak_days", match: `split_part(repo, '/', 1) = $1`},
	{table: "weak_repos", match: `split_part(repo, '/', 1) = $1`},
}

func init() { orgDeleteStages = append(orgDeleteStages, weakStages...) }

// WeakWho is which workspaces are counted: the operator's own, by name,
// address or account, and with Everyone every other that didn't turn it
// off.
type WeakWho struct {
	Own      []string
	Everyone bool
}

// None says nobody is counted.
func (w WeakWho) None() bool { return !w.Everyone && len(w.names()) == 0 }

func (w WeakWho) names() []string {
	out := []string{}
	for _, n := range w.Own {
		if n = strings.ToLower(strings.TrimSpace(n)); n != "" {
			out = append(out, n)
		}
	}
	return out
}

// WeakRepo is one repository that is counted.
type WeakRepo struct {
	Repo string
	// Workspace tells workspaces apart; it is never shown or written.
	Workspace string
	Own, New  bool
	// Since is the first day counted and Through the last whole one, zero
	// for a repository not counted yet.
	Since, Through time.Time
	Types          []string
	Typed          time.Time
	// From is the first day that may be counted, for a workspace that
	// turned counting off and on again; zero for one that never did.
	From time.Time
}

// weakReposSQL lists the repositories counted among those named by the
// query put in place of %s: $1 the operator's own names, $2 everyone, $3
// when a workspace is no longer new. A repository in no workspace counts as
// new, and one whose workspace turned it off is left out, whoever's it is.
// One whose workspace turned it on again has from, the first day counted.
const weakReposSQL = `WITH named AS (%s), placed AS (
		SELECT n.repo, coalesce(o.org_id, org_id_of_login(split_part(n.repo, '/', 1))) AS org_id
		FROM named n LEFT JOIN org_repos o ON o.repo = n.repo)
	SELECT p.repo, coalesce(p.org_id::text, split_part(p.repo, '/', 1)) AS workspace,
		(split_part(p.repo, '/', 1) = ANY($1) OR coalesce(lower(w.name) = ANY($1) OR w.slug = ANY($1), false)) AS own,
		coalesce(w.made_at > $3, true) AS new,
		r.since, r.through, coalesce(r.types, '{}') AS types, r.typed, f.on_from
	FROM placed p LEFT JOIN workspaces w ON w.id = p.org_id LEFT JOIN weak_repos r ON r.repo = p.repo
		LEFT JOIN weak_off f ON f.org_id = p.org_id
	WHERE (f.org_id IS NULL OR f.on_from IS NOT NULL)
		AND ($2 OR split_part(p.repo, '/', 1) = ANY($1) OR lower(w.name) = ANY($1) OR w.slug = ANY($1))
	ORDER BY p.repo`

// WeakRepos lists the repositories of who with events since since.
func (db *DB) WeakRepos(ctx context.Context, who WeakWho, since, now time.Time) ([]WeakRepo, error) {
	if who.None() {
		return nil, nil
	}
	return db.weakRepos(ctx, `SELECT DISTINCT lower(repo) AS repo FROM events WHERE at >= $4 AND repo <> '' ORDER BY 1 LIMIT $5`,
		who, now, since.UTC(), maxWeakRepos)
}

func (db *DB) weakRepos(ctx context.Context, named string, who WeakWho, now time.Time, args ...any) ([]WeakRepo, error) {
	rows, err := db.pool.Query(ctx, strings.Replace(weakReposSQL, "%s", named, 1),
		append([]any{who.names(), who.Everyone, now.Add(-weakspot.SettledAfter)}, args...)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (WeakRepo, error) {
		var r WeakRepo
		var since, through, typed, from *time.Time
		err := row.Scan(&r.Repo, &r.Workspace, &r.Own, &r.New, &since, &through, &r.Types, &typed, &from)
		r.Since, r.Through, r.Typed, r.From = timeOf(since), timeOf(through), timeOf(typed), timeOf(from)
		return r, err
	})
}

// WeakCounted is which of repos are counted for who.
func (db *DB) WeakCounted(ctx context.Context, who WeakWho, repos []string, now time.Time) (map[string]bool, error) {
	out := map[string]bool{}
	if who.None() || len(repos) == 0 {
		return out, nil
	}
	list, err := db.weakRepos(ctx, `SELECT DISTINCT lower(r) AS repo FROM unnest($4::text[]) r`, who, now, repos)
	for _, r := range list {
		out[r.Repo] = true
	}
	return out, err
}

// WeakDays are the saved counts of who from from up to (not including) to.
func (db *DB) WeakDays(ctx context.Context, who WeakWho, from, to, now time.Time) ([]weakspot.Day, error) {
	if who.None() {
		return nil, nil
	}
	repos, err := db.weakRepos(ctx, `SELECT DISTINCT repo FROM weak_days WHERE day >= $4 AND day < $5`, who, now, from, to)
	if err != nil {
		return nil, err
	}
	of := make(map[string]WeakRepo, len(repos))
	names := make([]string, 0, len(repos))
	for _, r := range repos {
		of[r.Repo], names = r, append(names, r.Repo)
	}
	rows, err := db.pool.Query(ctx, `SELECT repo, day, kind, what, version, count, chances, lost_seconds FROM weak_days
		WHERE day >= $1 AND day < $2 AND repo = ANY($3) ORDER BY day, repo, kind, what`, from, to, names)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (weakspot.Day, error) {
		var d weakspot.Day
		var lost int64
		err := row.Scan(&d.Repo, &d.Date, &d.Spot.Kind, &d.Spot.What, &d.Version, &d.Count, &d.Chances, &lost)
		r := of[d.Repo]
		d.Lost, d.Workspace, d.Own, d.New, d.Types = time.Duration(lost)*time.Second, r.Workspace, r.Own, r.New, r.Types
		return d, err
	})
}

// SaveWeakCounts saves counts as repo's counts of kinds on day: what was
// saved for those kinds that day goes, so counting a day again, here or on
// another server copy, leaves the same numbers. A count weakspot doesn't
// know, or of another kind, is left out.
func (db *DB) SaveWeakCounts(ctx context.Context, repo string, day time.Time, version string, kinds []weakspot.Kind, counts []weakspot.Count) error {
	repo, day = weakRepoName(repo), weakspot.Today(day)
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if on, err := weakSeen(ctx, tx, repo, day); err != nil || !on {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM weak_days WHERE repo = $1 AND day = $2 AND kind = ANY($3)`, repo, day, kinds); err != nil {
			return err
		}
		return addWeak(ctx, tx, repo, day, version, only(kinds, counts))
	})
}

// AddWeakCounts adds counts to what is saved for repo on day: for what is
// counted in memory and saved now and then.
func (db *DB) AddWeakCounts(ctx context.Context, repo string, day time.Time, version string, counts []weakspot.Count) error {
	repo, day = weakRepoName(repo), weakspot.Today(day)
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if on, err := weakSeen(ctx, tx, repo, day); err != nil || !on {
			return err
		}
		return addWeak(ctx, tx, repo, day, version, counts)
	})
}

func weakRepoName(repo string) string { return strings.ToLower(strings.TrimSpace(repo)) }

func only(kinds []weakspot.Kind, counts []weakspot.Count) []weakspot.Count {
	in := map[weakspot.Kind]bool{}
	for _, k := range kinds {
		in[k] = true
	}
	var out []weakspot.Count
	for _, c := range counts {
		if in[c.Spot.Kind] {
			out = append(out, c)
		}
	}
	return out
}

// weakSeen notes that repo is counted, from day on, and holds its row until
// the transaction ends, so two copies never add to one day at once. on is
// false when its workspace turned counting off, or day is before the first
// whole day after it was turned on again: nothing is saved then, whatever
// was read before.
func weakSeen(ctx context.Context, tx pgx.Tx, repo string, day time.Time) (on bool, err error) {
	tag, err := tx.Exec(ctx, `INSERT INTO weak_repos (repo, since, through) SELECT $1, $2, $2::date - 1
		WHERE NOT EXISTS (SELECT 1 FROM weak_off f WHERE (f.on_from IS NULL OR $2::date < f.on_from) AND f.org_id = coalesce(
			(SELECT org_id FROM org_repos WHERE repo = $1 AND org_id IS NOT NULL), org_id_of_login(split_part($1, '/', 1))))
		ON CONFLICT (repo) DO UPDATE SET since = LEAST(weak_repos.since, excluded.since)`, repo, day)
	return tag.RowsAffected() > 0, err
}

func addWeak(ctx context.Context, tx pgx.Tx, repo string, day time.Time, version string, counts []weakspot.Count) error {
	b := &pgx.Batch{}
	for _, c := range counts {
		if !weakspot.Known(c.Spot) || c.Tally.Chances <= 0 {
			continue
		}
		b.Queue(`INSERT INTO weak_days (repo, day, kind, what, version, count, chances, lost_seconds) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (repo, day, kind, what) DO UPDATE SET version = excluded.version, count = weak_days.count + excluded.count,
				chances = weak_days.chances + excluded.chances, lost_seconds = weak_days.lost_seconds + excluded.lost_seconds`,
			repo, day, c.Spot.Kind, c.Spot.What, cutText(version, 40), c.Tally.Count, c.Tally.Chances, int64(c.Lost/time.Second))
	}
	if b.Len() == 0 {
		return nil
	}
	return tx.SendBatch(ctx, b).Close()
}

// WeakCountedThrough saves that repo is counted up to the whole day day.
func (db *DB) WeakCountedThrough(ctx context.Context, repo string, day time.Time) error {
	_, err := db.pool.Exec(ctx, `INSERT INTO weak_repos (repo, since, through) VALUES ($1, $2, $2)
		ON CONFLICT (repo) DO UPDATE SET through = GREATEST(weak_repos.through, excluded.through)`, weakRepoName(repo), weakspot.Today(day))
	return err
}

// SaveWeakTypes saves repo's rough type.
func (db *DB) SaveWeakTypes(ctx context.Context, repo string, types []string, now time.Time) error {
	if types == nil {
		types = []string{}
	}
	_, err := db.pool.Exec(ctx, `UPDATE weak_repos SET types = $2, typed = $3 WHERE repo = $1`, weakRepoName(repo), types, now)
	return err
}

// SetWeakOff turns counting off, or on again, for workspace id. Off deletes
// its counts at once. On again keeps its row with the first whole UTC day
// after now, so no day with any time off in it is counted.
func (db *DB) SetWeakOff(ctx context.Context, id string, off bool, now time.Time) error {
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if !off {
			_, err := tx.Exec(ctx, `UPDATE weak_off SET on_from = $2 WHERE org_id = $1 AND on_from IS NULL`,
				id, WeakOnFrom(now))
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO weak_off (org_id, at) VALUES ($1, $2)
			ON CONFLICT (org_id) DO UPDATE SET at = excluded.at, on_from = NULL WHERE weak_off.on_from IS NOT NULL`, id, now); err != nil {
			return err
		}
		for _, t := range []string{"weak_days", "weak_repos"} {
			if _, err := tx.Exec(ctx, `DELETE FROM `+t+` t WHERE org_id_of_login(split_part(t.repo, '/', 1)) = $1
				OR EXISTS (SELECT 1 FROM org_repos o WHERE o.repo = t.repo AND o.org_id = $1)`, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// WeakOnFrom is the first day counted for a workspace that turns counting
// on again at now: the first whole UTC day after it.
func WeakOnFrom(now time.Time) time.Time { return weakspot.Today(now).AddDate(0, 0, 1) }

// WeakOff says whether workspace id has counting off now; one that turned it
// on again isn't.
func (db *DB) WeakOff(ctx context.Context, id string) (off bool, err error) {
	err = db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM weak_off WHERE org_id = $1 AND on_from IS NULL)`, id).Scan(&off)
	return off, err
}

// CleanWeakDays drops the counts older than KeepWeakDays, what is kept of a
// repository not counted since, and when a workspace turned counting on
// again once that is longer ago than any run counts back.
func (db *DB) CleanWeakDays(ctx context.Context, now time.Time) (int64, error) {
	old := now.Add(-KeepWeakDays)
	n, err := db.deleteBatched(ctx, "weak_days", "day < $1", old)
	if err != nil {
		return n, err
	}
	m, err := db.deleteBatched(ctx, "weak_repos", "through < $1", old)
	if err != nil {
		return n + m, err
	}
	o, err := db.deleteBatched(ctx, "weak_off", "on_from < $1", old)
	return n + m + o, err
}

// weakEventsSQL counts a day's events by kind and code: $1 the repository,
// $2 to $3 the day, $4 the kinds.
const weakEventsSQL = `SELECT kind, CASE kind
			WHEN 'start_empty' THEN coalesce(substring(lower(detail) FROM ' why=([a-z0-9_]+)'), '')
			WHEN 'watchdog_healed' THEN lower(btrim(detail)) ELSE '' END AS code,
		count(*)
	FROM events WHERE lower(repo) = $1 AND at >= $2 AND at < $3 AND kind = ANY($4) GROUP BY 1, 2`

// weakMergesSQL counts a day's merges, and those a person made where
// Mergepace merges by itself and could have for $4 or more, with how long
// that was in all.
const weakMergesSQL = `WITH merged AS (
		SELECT pr, min(at) AS at, bool_or(split_part(detail, ' ', 2) = 'person') AS person
		FROM events WHERE lower(repo) = $1 AND at >= $2 AND at < $3 AND kind = 'merge_recorded' AND pr <> 0 GROUP BY pr),
	waited AS (
		SELECT m.at - s.at AS took FROM merged m
		CROSS JOIN LATERAL (SELECT at, detail FROM events WHERE lower(repo) = $1 AND pr = m.pr AND kind = 'stuck_seen' AND at <= m.at
			AND detail LIKE '% allowed %' ORDER BY at DESC, id DESC LIMIT 1) s
		WHERE m.person AND s.detail LIKE '% allowed on' AND m.at - s.at >= $4::interval
			AND (SELECT split_part(detail, ' ', 2) FROM events WHERE lower(repo) = $1 AND kind = 'mode_changed' AND at <= m.at
				ORDER BY at DESC, id DESC LIMIT 1) = $5)
	SELECT (SELECT count(*) FROM merged), count(*), coalesce(extract(epoch FROM sum(took)), 0)::bigint FROM waited`

// weakPullsSQL counts agents' pull requests: opened that day, those of them
// for a task another agent's pull request was already open for, reviewed
// that day, and sent back for the 3rd time that day.
const weakPullsSQL = `WITH asked AS (
		SELECT pr, count(*) FILTER (WHERE detail LIKE 'changes_asked%') AS n,
			count(*) FILTER (WHERE detail LIKE 'changes_asked%' AND at < $2) AS before
		FROM events e WHERE lower(repo) = $1 AND kind = 'review' AND at < $3 AND at >= $2::timestamptz - interval '30 days' AND pr <> 0
			AND EXISTS (SELECT 1 FROM stats_pulls p WHERE lower(p.repo) = $1 AND p.pr = e.pr)
		GROUP BY pr HAVING max(at) >= $2)
	SELECT (SELECT count(*) FROM stats_pulls WHERE lower(repo) = $1 AND opened >= $2 AND opened < $3),
		(SELECT count(*) FROM stats_pulls p WHERE lower(p.repo) = $1 AND p.opened >= $2 AND p.opened < $3 AND p.task <> ''
			AND EXISTS (SELECT 1 FROM stats_pulls o WHERE lower(o.repo) = $1 AND o.task = p.task AND o.pr <> p.pr
				AND (o.opened, o.pr) < (p.opened, p.pr) AND (o.ended IS NULL OR o.ended > p.opened))),
		(SELECT count(*) FROM asked), (SELECT count(*) FROM asked WHERE n >= 3 AND before < 3)`

// weakStopsSQL counts the stops after a bad merge a person ended on the day
// $4 before this one, and those after which main stayed green since.
const weakStopsSQL = `SELECT count(*), count(*) FILTER (WHERE NOT EXISTS (
			SELECT 1 FROM events r WHERE lower(r.repo) = $1 AND r.kind = 'main_red' AND r.at > e.at AND r.at < e.at + $4::interval))
	FROM events e WHERE lower(repo) = $1 AND kind = 'merge_resumed' AND at >= $2::timestamptz - $4::interval AND at < $3::timestamptz - $4::interval`

// weakStepsSQL is when each setup step was first seen.
const weakStepsSQL = `SELECT detail, min(at) FROM events WHERE lower(repo) = $1 AND kind = 'onboarding_step' AND at < $2 GROUP BY detail`

// weakFeaturesSQL is what each feature had to do and did in the days up to
// $3 from $2: the days with work, and how often it acted.
const weakFeaturesSQL = `SELECT
		(SELECT count(*) FROM flow_facts_daily WHERE repo = $1 AND day >= $2::date AND day < $3::date AND (trains_formed > 0
			OR EXISTS (SELECT 1 FROM jsonb_object_keys(train_skipped) k WHERE k = ANY($4)))),
		(SELECT coalesce(sum(trains_formed), 0) FROM flow_facts_daily WHERE repo = $1 AND day >= $2::date AND day < $3::date),
		(SELECT count(DISTINCT at::date) FROM launcher_starts WHERE lower(repo) = $1 AND at >= $2 AND at < $3 AND role = 'reviewer' AND called_in IS NOT NULL),
		(SELECT count(*) FROM events WHERE lower(repo) = $1 AND at >= $2 AND at < $3 AND kind IN ('review', 'approved')),
		(SELECT count(DISTINCT at::date) FROM launcher_starts WHERE lower(repo) = $1 AND at >= $2 AND at < $3 AND role = 'planner' AND called_in IS NOT NULL),
		(SELECT count(*) FROM planner_tasks WHERE repo = $1 AND saved_at >= $2 AND saved_at < $3)
			+ (SELECT count(*) FROM events WHERE lower(repo) = $1 AND at >= $2 AND at < $3 AND kind = 'issue_changed'),
		(SELECT count(DISTINCT opened::date) FROM recovery_checks WHERE repo = $1 AND opened >= $2 AND opened < $3 AND helper <> 'rules'),
		(SELECT count(*) FROM recovery_checks WHERE repo = $1 AND opened >= $2 AND opened < $3 AND helper <> 'rules' AND answer <> '')`

// weakPairsSQL is the day's merges and trains, each from the history and
// from where else they are kept.
const weakPairsSQL = `SELECT
		(SELECT count(DISTINCT pr) FROM events WHERE lower(repo) = $1 AND at >= $2 AND at < $3 AND kind = 'pr_merged' AND detail LIKE 'agent %'),
		(SELECT count(*) FROM stats_pulls WHERE lower(repo) = $1 AND ended >= $2 AND ended < $3 AND outcome = 'merged'),
		(SELECT count(DISTINCT pr) FROM events WHERE lower(repo) = $1 AND at >= $2 AND at < $3 AND kind = 'pr_merged'),
		(SELECT count(DISTINCT pr) FROM events WHERE lower(repo) = $1 AND at >= $2 AND at < $3 AND kind = 'merge_recorded'),
		(SELECT count(DISTINCT split_part(detail, ' ', 1)) FROM events WHERE lower(repo) = $1 AND at >= $2 AND at < $3 AND kind = 'train_formed'),
		(SELECT coalesce(sum(trains_formed), 0) FROM flow_facts_daily WHERE repo = $1 AND day = $2::date)`

// weakTrainFaults are the reasons a merge train didn't form that are
// Mergepace's to fix, not a choice or a limit of the code host.
var weakTrainFaults = []string{events.TrainSkipUnread, events.TrainSkipNotBuilt, events.TrainSkipUnsaved, events.TrainSkipUnknown}

// WeakFacts reads what is saved about repo's day (UTC): numbers and codes
// only, added up in the database.
func (db *DB) WeakFacts(ctx context.Context, repo string, day time.Time) (weakspot.Facts, error) {
	repo = weakRepoName(repo)
	from := weakspot.Today(day)
	to := from.AddDate(0, 0, 1)
	f := weakspot.Facts{Healed: map[string]int{}, Empty: map[string]int{}, StoppedAt: map[string]weakspot.Tally{}}
	rows, err := db.pool.Query(ctx, weakEventsSQL, repo, from, to, []string{events.StartEmpty, events.WatchdogHealed,
		events.MergeResumed, events.BuilderAsked, events.MergeUndone})
	if err != nil {
		return f, err
	}
	var kind, code string
	var n int
	if _, err := pgx.ForEachRow(rows, []any{&kind, &code, &n}, func() error {
		switch kind {
		case events.StartEmpty:
			f.Empty[code] += n
		case events.WatchdogHealed:
			f.Healed[code] += n
		case events.MergeResumed:
			f.Resumed += n
		case events.BuilderAsked:
			f.Asked += n
		case events.MergeUndone:
			f.Undone += n
		}
		return nil
	}); err != nil {
		return f, err
	}
	if err := db.pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE called_in IS NULL AND result = 'sent')
		FROM launcher_starts WHERE lower(repo) = $1 AND at >= $2 AND at < $3`, repo, from, to).Scan(&f.Starts, &f.Silent); err != nil {
		return f, err
	}
	var waited int64
	if err := db.pool.QueryRow(ctx, weakMergesSQL, repo, from, to, weakspot.ByHandAfter, settings.ModeFull).Scan(&f.Merges, &f.ByHand, &waited); err != nil {
		return f, err
	}
	f.ByHandWaited = time.Duration(waited) * time.Second
	if err := db.pool.QueryRow(ctx, weakPullsSQL, repo, from, to).Scan(&f.Opened, &f.Twice, &f.Reviewed, &f.ManyRounds); err != nil {
		return f, err
	}
	if err := db.pool.QueryRow(ctx, weakStopsSQL, repo, from, to, weakspot.NeedlessAfter).Scan(&f.Stops, &f.Needless); err != nil {
		return f, err
	}
	if err := db.weakSteps(ctx, repo, from, to, &f); err != nil {
		return f, err
	}
	var x [8]int
	if err := db.pool.QueryRow(ctx, weakFeaturesSQL, repo, to.AddDate(0, 0, -weakspot.FeatureDays), to, weakTrainFaults).
		Scan(&x[0], &x[1], &x[2], &x[3], &x[4], &x[5], &x[6], &x[7]); err != nil {
		return f, err
	}
	f.Features = map[string]weakspot.Feature{weakspot.FeatureTrains: {WorkDays: x[0], Did: x[1]}, weakspot.FeatureReviewers: {WorkDays: x[2], Did: x[3]},
		weakspot.FeaturePlanner: {WorkDays: x[4], Did: x[5]}, weakspot.FeatureRecovery: {WorkDays: x[6], Did: x[7]}}
	if err := db.pool.QueryRow(ctx, weakPairsSQL, repo, from, to).Scan(&x[0], &x[1], &x[2], &x[3], &x[4], &x[5]); err != nil {
		return f, err
	}
	f.Pairs = map[string]weakspot.Pair{weakspot.PairMergesReport: {A: x[0], B: x[1]}, weakspot.PairMergesLog: {A: x[2], B: x[3]}, weakspot.PairTrains: {A: x[4], B: x[5]}}
	return f, nil
}

func (db *DB) weakSteps(ctx context.Context, repo string, from, to time.Time, f *weakspot.Facts) error {
	rows, err := db.pool.Query(ctx, weakStepsSQL, repo, to)
	if err != nil {
		return err
	}
	at := map[string]time.Time{}
	var step string
	var first time.Time
	if _, err := pgx.ForEachRow(rows, []any{&step, &first}, func() error { at[step] = first; return nil }); err != nil {
		return err
	}
	f.StoppedAt = weakspot.StepsStopped(at, from, to)
	return nil
}
