package store

import "context"

// queryInt runs a query that answers one number (a count, a saved total)
// and returns it.
func (db *DB) queryInt(ctx context.Context, sql string, args ...any) (int, error) {
	var n int
	err := db.pool.QueryRow(ctx, sql, args...).Scan(&n)
	return n, err
}
