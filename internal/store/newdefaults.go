package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/newdefaults"
)

// NewDefaultsTold is what repo (any case) was told about the settings that
// became on by default (newdefaults.Told), in no order.
func (db *DB) NewDefaultsTold(ctx context.Context, repo string) ([]newdefaults.Told, error) {
	rows, err := db.pool.Query(ctx, `SELECT setting, told_at, answer, answered_at FROM new_defaults_told WHERE repo = $1`, strings.ToLower(repo))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []newdefaults.Told
	for rows.Next() {
		var t newdefaults.Told
		var answered *time.Time
		if err := rows.Scan(&t.Setting, &t.At, &t.Answer, &answered); err != nil {
			return nil, err
		}
		t.At = t.At.UTC()
		if answered != nil {
			t.AnsweredAt = answered.UTC()
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// TellNewDefault saves that repo was told about setting at at, unless it
// was told before: the first time stays, so two server copies telling at
// once count as one. It returns what is saved now.
func (db *DB) TellNewDefault(ctx context.Context, repo, setting string, at time.Time) (newdefaults.Told, error) {
	if repo == "" || setting == "" || at.IsZero() {
		return newdefaults.Told{}, errors.New("store: telling about a new default needs its repository, setting and time")
	}
	var t newdefaults.Told
	var answered *time.Time
	err := db.pool.QueryRow(ctx, `WITH ins AS (
			INSERT INTO new_defaults_told (repo, setting, told_at) VALUES ($1, $2, $3)
			ON CONFLICT (repo, setting) DO NOTHING
			RETURNING setting, told_at, answer, answered_at)
		SELECT setting, told_at, answer, answered_at FROM ins
		UNION ALL
		SELECT setting, told_at, answer, answered_at FROM new_defaults_told WHERE repo = $1 AND setting = $2
		LIMIT 1`, strings.ToLower(repo), setting, at.UTC()).Scan(&t.Setting, &t.At, &t.Answer, &answered)
	if err != nil {
		return newdefaults.Told{}, err
	}
	t.At = t.At.UTC()
	if answered != nil {
		t.AnsweredAt = answered.UTC()
	}
	return t, nil
}

// AnswerNewDefaults saves answer (newdefaults.AnswerKept or AnswerOff) for
// each of settings repo was told about and nobody answered yet, at at. It
// reports how many it answered: a setting never told, or answered already,
// is left as it is.
func (db *DB) AnswerNewDefaults(ctx context.Context, repo string, settings []string, answer string, at time.Time) (int, error) {
	if answer != newdefaults.AnswerKept && answer != newdefaults.AnswerOff {
		return 0, errors.New("store: an answer to a new default is kept or off")
	}
	tag, err := db.pool.Exec(ctx, `UPDATE new_defaults_told SET answer = $3, answered_at = $4
		WHERE repo = $1 AND setting = ANY($2) AND answer = ''`, strings.ToLower(repo), settings, answer, at.UTC())
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}
