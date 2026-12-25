package store

// The Check lines of improvers' issues and their answers (#915;
// docs/design/learning/README.md, "The product being built"; migration
// 0217_check_lines.sql says what each column holds). Only the number and
// its direction are kept, never the issue's text. The answer is worked out
// from saved facts alone (the issue's merge, deploys and the daily
// numbers), each time an improver starts: it is cheap and comes from saved
// inputs, and saving it could only go stale.

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/stats"
)

// Limits of the Check lines kept.
const (
	// checkLinesKeep is the most lines kept per repository: a new one drops
	// the oldest seen past it.
	checkLinesKeep = 500
	// checkMergedBack is how far back a line's merge is looked for: the
	// event log's own length.
	checkMergedBack = KeepEvents
)

// checkLinesStage deletes the lines of an organization's repositories with
// its data ("Delete this organization's data").
var checkLinesStage = orgDeleteStage{table: "check_lines", key: "repo"}

func init() { orgDeleteStages = append(orgDeleteStages, checkLinesStage) }

// SaveCheckLine keeps issue's Check line c in repo, seen at at, in place of
// any it had.
func (db *DB) SaveCheckLine(ctx context.Context, repo string, issue int, c learn.Check, at time.Time) error {
	repo = strings.ToLower(strings.TrimSpace(repo))
	if repo == "" || issue <= 0 {
		return errors.New("store: a Check line needs a repository and an issue number")
	}
	if !learn.IsCheckNumber(c.Number) {
		return errors.New("store: a Check line names one of the Report's numbers")
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO check_lines (repo, issue, number, down, saved) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (repo, issue) DO UPDATE SET number = EXCLUDED.number, down = EXCLUDED.down, saved = EXCLUDED.saved`,
		repo, issue, c.Number, c.Down, at.UTC()); err != nil {
		return err
	}
	// Best effort: the oldest seen past the limit.
	_, _ = db.pool.Exec(ctx, `DELETE FROM check_lines WHERE repo = $1 AND issue IN (SELECT issue FROM check_lines
		WHERE repo = $1 ORDER BY saved DESC, issue DESC OFFSET $2)`, repo, checkLinesKeep)
	return nil
}

// ForgetCheckLine drops issue's Check line in repo, if it had one: the
// issue lost its line or its agent-found label, or went.
func (db *DB) ForgetCheckLine(ctx context.Context, repo string, issue int) error {
	_, err := db.pool.Exec(ctx, `DELETE FROM check_lines WHERE repo = lower($1) AND issue = $2`, strings.TrimSpace(repo), issue)
	return err
}

// checkLine is one saved line with when its change went live.
type checkLine struct {
	issue int
	check learn.Check
	live  time.Time
}

// CheckAnswers answers repo's Check lines due in (since, now]
// (learn.CheckDueIn), each with learn.EvaluateCheck: the change is live
// when it was first deployed after the issue's first merge, where
// Mergepace saw a deploy, else at that merge (learn.CheckLive), and an
// issue with no merge gives no answer. The days are the Report's saved
// daily numbers. It reads nothing but the database, and any read that
// fails is an error, never an answer.
func (db *DB) CheckAnswers(ctx context.Context, repo string, since, now time.Time) ([]learn.CheckResult, error) {
	repo = strings.TrimSpace(repo)
	lines, err := db.checkLines(ctx, repo, now)
	if err != nil || len(lines) == 0 {
		return nil, err
	}
	var out []learn.CheckResult
	for _, l := range lines {
		if !learn.CheckDueIn(l.live, since, now) {
			continue
		}
		from, to := learn.CheckWindow(l.live)
		facts, err := db.checkFacts(ctx, repo, from, to)
		if err != nil {
			return nil, err
		}
		r := learn.EvaluateCheck(l.check, l.live, learn.CheckValues(l.check.Number, facts))
		r.Ref = "#" + strconv.Itoa(l.issue)
		out = append(out, r)
	}
	return out, nil
}

// checkLines reads repo's saved lines with their first merge (a pr_merged
// event naming the issue as its task) and when that change went live.
// Lines with no merge are left out.
func (db *DB) checkLines(ctx context.Context, repo string, now time.Time) ([]checkLine, error) {
	rows, err := db.pool.Query(ctx, `SELECT c.issue, c.number, c.down, m.at FROM check_lines c
		CROSS JOIN LATERAL (SELECT min(e.at) AS at FROM events e WHERE lower(e.repo) = c.repo AND e.kind = $2
			AND e.task = '#' || c.issue AND e.at >= $3 AND e.at <= $4) m
		WHERE c.repo = lower($1) AND m.at IS NOT NULL ORDER BY c.issue LIMIT $5`,
		repo, events.PRMerged, now.Add(-checkMergedBack), now, checkLinesKeep)
	if err != nil {
		return nil, err
	}
	lines, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (checkLine, error) {
		var l checkLine
		err := row.Scan(&l.issue, &l.check.Number, &l.check.Down, &l.live)
		return l, err
	})
	if err != nil {
		return nil, err
	}
	for i := range lines {
		merged := lines[i].live.UTC()
		var deploys []time.Time
		var first *time.Time
		if err := db.pool.QueryRow(ctx, `SELECT min(at) FROM events WHERE lower(repo) = lower($1) AND kind = $2 AND at >= $3 AND at <= $4`,
			repo, events.Deployed, merged, merged.Add(learn.CheckDays*24*time.Hour)).Scan(&first); err != nil {
			return nil, err
		}
		if first != nil {
			deploys = append(deploys, first.UTC())
		}
		lines[i].live = learn.CheckLive(merged, deploys)
	}
	return lines, nil
}

// checkFacts reads repo's daily numbers from from to to (UTC days, both
// included): the whole repository's rows, the merges of the agents' rows
// (accounts left out, as the Report counts them) and the refused merges
// of the event log.
func (db *DB) checkFacts(ctx context.Context, repo string, from, to time.Time) ([]learn.CheckFacts, error) {
	repos := []string{repo}
	whole, err := db.StatsDays(ctx, repos, from, to)
	if err != nil {
		return nil, err
	}
	agents, err := db.StatsAgentDays(ctx, repos, from, to)
	if err != nil {
		return nil, err
	}
	refused, err := db.refusedByDay(ctx, repo, from, to)
	if err != nil {
		return nil, err
	}
	byDay := map[time.Time]*learn.CheckFacts{}
	var out []*learn.CheckFacts
	for _, r := range whole {
		f := &learn.CheckFacts{Day: r.Day, Counted: true, Refused: refused[r.Day]}
		p := r.Parts[stats.PartReviewAgent]
		f.Waits, f.WaitSeconds = p.Starts, p.Seconds
		for _, part := range r.Parts {
			f.FlowSeconds += part.Seconds
		}
		byDay[r.Day] = f
		out = append(out, f)
	}
	for _, r := range agents {
		if f := byDay[r.Day]; f != nil && !r.Account {
			f.Merged += r.Merged
		}
	}
	list := make([]learn.CheckFacts, 0, len(out))
	for _, f := range out {
		list = append(list, *f)
	}
	return list, nil
}

// refusedByDay counts repo's refused merges (merge_failed events) per UTC
// day from from to to (both included), as the Report counts them.
func (db *DB) refusedByDay(ctx context.Context, repo string, from, to time.Time) (map[time.Time]int, error) {
	f, t := period(from, to)
	rows, err := db.pool.Query(ctx, `SELECT date_trunc('day', at AT TIME ZONE 'UTC'), count(*) FROM events
		WHERE lower(repo) = lower($1) AND kind = $2 AND at >= $3 AND at < $4 GROUP BY 1`,
		repo, events.MergeFailed, f, t.Add(24*time.Hour))
	if err != nil {
		return nil, err
	}
	out := map[time.Time]int{}
	_, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct{}, error) {
		var day time.Time
		var n int
		if err := row.Scan(&day, &n); err != nil {
			return struct{}{}, err
		}
		out[dateOf(time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC))] = n
		return struct{}{}, nil
	})
	return out, err
}
