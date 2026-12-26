package store

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/operator"
)

// The database's connections (#1208; migration 0224_conn_use.sql): how many
// are in use, from the database's own numbers, and when that went over the
// line (operator.WatchConns has the rules).

// ReadConnUse reads how many connections to the database are in use, by
// every server copy and anything else connected, out of the most it
// allows ordinary roles: max_connections less the slots it keeps for
// superusers and reserved roles. Most is 0 when the database doesn't say.
func (db *DB) ReadConnUse(ctx context.Context) (operator.ConnUse, error) {
	return readConnUse(ctx, db.pool)
}

// connUseSQL counts from pg_stat_database's numbackends, which every role
// sees in full: pg_stat_activity hides other roles' sessions from a role
// that isn't a superuser and lacks pg_read_all_stats, as a managed
// database's usually is, and the count would read too low (unsafe side).
const connUseSQL = `SELECT (SELECT COALESCE(sum(numbackends), 0)::bigint FROM pg_stat_database),
	current_setting('max_connections', true), current_setting('superuser_reserved_connections', true),
	current_setting('reserved_connections', true)`

func readConnUse(ctx context.Context, q querier) (operator.ConnUse, error) {
	var u operator.ConnUse
	var most, su, reserved *string
	if err := q.QueryRow(ctx, connUseSQL).Scan(&u.InUse, &most, &su, &reserved); err != nil {
		return operator.ConnUse{}, err
	}
	u.Most = connMost(most, su, reserved)
	return u, nil
}

// connMost is the most connections ordinary roles get from the settings:
// 0 (not known) when max_connections is missing or not a positive number,
// or nothing is left after the reserved ones. A reserve that is missing
// counts as none (older servers have no reserved_connections).
func connMost(most, su, reserved *string) int {
	n := connSetting(most)
	if n <= 0 {
		return 0
	}
	n -= max(connSetting(su), 0) + max(connSetting(reserved), 0)
	return max(n, 0)
}

func connSetting(s *string) int {
	if s == nil {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(*s))
	if err != nil {
		return -1
	}
	return n
}

// MarkConnOver saves now as when the use went over the line, unless a time
// is saved already, and answers the saved time: two copies marking at once
// keep the first.
func (db *DB) MarkConnOver(ctx context.Context, now time.Time) (since time.Time, err error) {
	err = db.pool.QueryRow(ctx, `INSERT INTO conn_use (one, over_since) VALUES (true, $1)
		ON CONFLICT (one) DO UPDATE SET over_since = COALESCE(conn_use.over_since, EXCLUDED.over_since)
		RETURNING over_since`, now).Scan(&since)
	return since, err
}

// ClearConnOver forgets when the use went over the line.
func (db *DB) ClearConnOver(ctx context.Context) error {
	_, err := db.pool.Exec(ctx, `UPDATE conn_use SET over_since = NULL WHERE over_since IS NOT NULL`)
	return err
}

// CloseConnCase closes the server's open case about connections for
// Mergepace itself, saying why; closed is false when none is open.
func (db *DB) CloseConnCase(ctx context.Context, why string, now time.Time) (closed bool, err error) {
	tag, err := db.pool.Exec(ctx, `UPDATE operator_cases SET closed = $1, closed_by = '', closed_why = $2
		WHERE owner = '' AND source = $3 AND cause = $4 AND closed IS NULL`,
		now, cutText(why, operatorWhyMax), string(operator.Error), operator.ConnCause)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}
