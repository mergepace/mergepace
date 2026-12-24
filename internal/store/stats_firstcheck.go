package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/stats"
)

// firstChecksSQL counts, by the result saved on each task's first task_seen
// (its Detail), the tasks first listed in [from, to). One row per result,
// however many tasks there are.
const firstChecksSQL = `SELECT detail, count(*) FROM (
	SELECT (array_agg(detail ORDER BY at, id))[1] AS detail, min(at) AS first
	FROM events WHERE lower(repo) = lower($1) AND kind = $2 AND task <> ''
	GROUP BY task) f
WHERE first >= $3 AND first < $4 GROUP BY detail`

// FirstCheckCounts counts repo's new tasks of [from, to) (those whose first
// task_seen is in it) by what the task check said then. A task with no
// saved passed or failed is left out. It reads saved events only. Both ends
// must be set, to after from.
func (db *DB) FirstCheckCounts(ctx context.Context, repo string, from, to time.Time) (stats.FirstChecks, error) {
	var c stats.FirstChecks
	if from.IsZero() || to.IsZero() || !to.After(from) {
		return c, fmt.Errorf("the counts need a period with a start before its end: got %v to %v", from, to)
	}
	type row struct {
		detail string
		n      int
	}
	rows, err := readStats(ctx, db, firstChecksSQL, []any{strings.TrimSpace(repo), events.TaskSeen, from.UTC(), to.UTC()},
		func(r pgx.CollectableRow) (row, error) {
			var x row
			var n int64
			err := r.Scan(&x.detail, &n)
			x.n = int(n)
			return x, err
		})
	if err != nil {
		return c, err
	}
	for _, r := range rows {
		switch r.detail {
		case "passed":
			c.Passed += r.n
		case "failed":
			c.Failed += r.n
		}
	}
	return c, nil
}
