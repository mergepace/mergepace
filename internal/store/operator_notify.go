package store

import (
	"context"
	"strings"
	"time"
)

// operatorPeopleMax bounds the operators one notification goes to.
const operatorPeopleMax = 200

// OperatorPeople are the account IDs of the people with one of logins
// (the server's operators) who have signed in: those with a sign-in still
// running at now, or who opened a repository's pages. Nobody else is ever
// listed. A login that never signed in has no ID yet, and gets the
// notification once it has and a case opens again.
func (db *DB) OperatorPeople(ctx context.Context, logins []string, now time.Time) ([]int64, error) {
	var low []string
	for _, l := range logins {
		if l = strings.ToLower(strings.TrimSpace(l)); l != "" {
			low = append(low, l)
		}
	}
	if len(low) == 0 {
		return nil, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT id FROM (
			SELECT user_id AS id FROM sign_in_sessions WHERE lower(login) = ANY($1) AND expires > $2 AND user_id > 0
			UNION SELECT person FROM repo_viewers WHERE lower(login) = ANY($1) AND person > 0
		) t ORDER BY id LIMIT $3`, low, now, operatorPeopleMax)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
