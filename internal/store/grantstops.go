package store

// Grant stops (#1017; docs/design/access/README.md, "Stopping someone at a
// level" and "Data"): an Owner's "Stop Ana's grants at fabrikam". From the
// stop on, Ana's group grants at that level count only for a sign-in
// after it (access.Checker reads them through access.Stops). Migration
// 0219_grant_stops.sql says what each column holds. Each stop adds its
// audit entry in the same transaction. Who may stop someone is the access
// check's to decide, before StopGrants is called.

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/levels"
)

// MaxLevelStops is the most stops one level keeps.
const MaxLevelStops = 1000

// ErrStopsFull is returned by StopGrants when the level already keeps
// MaxLevelStops and none of them is older than every live session (so
// none can go without letting a grant count again).
var ErrStopsFull = fmt.Errorf("This already has %d people stopped, and none can be forgotten yet. Try again tomorrow.", MaxLevelStops)

// grantStopsStage takes an organization's stops when its data is deleted
// ("Delete this organization's data"), keyed as its grants are.
var grantStopsStage = orgDeleteStage{table: "grant_stops", only: `level = 'org'`, key: "level_id", keys: orgPeopleKeys}

func init() { orgDeleteStages = append(orgDeleteStages, grantStopsStage) }

// GrantStop is one stop's row: account's group grants at the level count
// only for sign-ins after At.
type GrantStop struct {
	Level   levels.Kind // levels.Org
	LevelID string
	Account int64
	By      Who
	At      time.Time
}

// check refuses a stop that mustn't be saved.
func (s GrantStop) check() error {
	if err := checkGrantLevel(s.Level, s.LevelID); err != nil {
		return err
	}
	if s.Account <= 0 {
		return errors.New("A person is stopped by their account's ID.")
	}
	if err := s.By.check(); err != nil {
		return err
	}
	if s.By.ID == "" {
		return errors.New("A person is stopped by a signed-in person. Sign in again.")
	}
	if len(s.By.ID) > maxGrantField || len(s.By.Login) > maxGrantField {
		return fmt.Errorf("Who stopped them is at most %d characters.", maxGrantField)
	}
	if s.At.IsZero() {
		return errors.New("A stop needs when it was made.")
	}
	return nil
}

func grantStopsLockKey(level levels.Kind, levelID string) int64 {
	h := fnv.New64a()
	h.Write([]byte("mergepace grant stops " + string(level) + " " + levelID))
	return int64(h.Sum64())
}

// StopGrants saves s, with its audit entry, in one transaction: the
// person's group grants at the level count only for sign-ins after s.At.
// The latest stop wins: an older one than the one kept changes nothing
// (so a stop is never moved back). A level with MaxLevelStops forgets its
// oldest first, only those older than every live session; with none of
// those it is ErrStopsFull and nothing changes.
func (db *DB) StopGrants(ctx context.Context, s GrantStop) error {
	if err := s.check(); err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		asked := s
		var err error
		if s.LevelID, err = peopleKey(ctx, tx, s.Level, s.LevelID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", grantStopsLockKey(s.Level, s.LevelID)); err != nil {
			return err
		}
		var kept time.Time
		err = tx.QueryRow(ctx, `SELECT at FROM grant_stops WHERE level = $1 AND level_id = $2 AND account_id = $3`,
			string(s.Level), s.LevelID, s.Account).Scan(&kept)
		switch {
		case err == nil && !s.At.After(kept):
			return nil
		case err == nil:
			if _, err := tx.Exec(ctx, `UPDATE grant_stops SET by = $4, by_login = $5, at = $6
				WHERE level = $1 AND level_id = $2 AND account_id = $3`,
				string(s.Level), s.LevelID, s.Account, s.By.ID, s.By.Login, s.At); err != nil {
				return err
			}
		case errors.Is(err, pgx.ErrNoRows):
			if err := makeStopRoom(ctx, tx, s); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO grant_stops (level, level_id, account_id, by, by_login, at)
				VALUES ($1, $2, $3, $4, $5, $6)`,
				string(s.Level), s.LevelID, s.Account, s.By.ID, s.By.Login, s.At); err != nil {
				return err
			}
		default:
			return err
		}
		return auditGrantStop(ctx, tx, asked)
	})
}

// makeStopRoom leaves room for one more stop at s's level: when it keeps
// MaxLevelStops, its oldest go, only those older than every live session
// (a stop older than every sign-in stops nothing any more), else
// ErrStopsFull.
func makeStopRoom(ctx context.Context, tx pgx.Tx, s GrantStop) error {
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM grant_stops WHERE level = $1 AND level_id = $2`,
		string(s.Level), s.LevelID).Scan(&n); err != nil {
		return err
	}
	if n < MaxLevelStops {
		return nil
	}
	tag, err := tx.Exec(ctx, `DELETE FROM grant_stops WHERE (level, level_id, account_id) IN (
		SELECT level, level_id, account_id FROM grant_stops
		WHERE level = $1 AND level_id = $2
			AND at < coalesce((SELECT min(created) FROM sign_in_sessions WHERE expires > $3), 'infinity')
		ORDER BY at, account_id LIMIT $4)`,
		string(s.Level), s.LevelID, s.At, n-MaxLevelStops+1)
	if err != nil {
		return err
	}
	if n-int(tag.RowsAffected()) >= MaxLevelStops {
		return ErrStopsFull
	}
	return nil
}

// auditGrantStop adds the audit entry of stop s, in tx.
func auditGrantStop(ctx context.Context, tx pgx.Tx, s GrantStop) error {
	ref, err := grantLevelRef(ctx, tx, s.Level, s.LevelID)
	if err != nil {
		return err
	}
	name, err := granteeName(ctx, tx, GranteeAccount, strconv.FormatInt(s.Account, 10))
	if err != nil {
		return err
	}
	return addAudit(ctx, tx, s.By, ref, "grants stopped",
		fmt.Sprintf("Stopped %s's group roles here until they sign in with the company again.", name))
}

// AccountGrantStops returns account's stops on any of refs (workspaces, at
// most MaxGrantLevels), in one query: at most one per ref, the newest kept
// under any of its keys (an organization asked by one code account's key
// or by its ID finds those kept under each, grantLevelKeys), returned under the
// key asked. A ref of a kind grants can't be at is refused, as
// AccountGrants refuses it, so a caller never gets fewer stops than there
// are.
func (db *DB) AccountGrantStops(ctx context.Context, account int64, refs []levels.Ref) ([]GrantStop, error) {
	if account <= 0 {
		return nil, errors.New("Stops are read for an account by its ID.")
	}
	if len(refs) > MaxGrantLevels {
		return nil, fmt.Errorf("Stops are read on at most %d levels at once.", MaxGrantLevels)
	}
	if len(refs) == 0 {
		return nil, nil
	}
	kinds := make([]string, len(refs))
	ids := make([]string, len(refs))
	for i, r := range refs {
		if err := checkGrantLevel(r.Kind, r.ID); err != nil {
			return nil, err
		}
		kinds[i], ids[i] = string(r.Kind), r.ID
	}
	rows, err := db.pool.Query(ctx, `WITH `+grantLevelKeys+`
		SELECT DISTINCT ON (k.kind, k.asked) k.kind, k.asked, s.account_id, s.by, s.by_login, s.at
		FROM grant_stops s JOIN keys k ON s.level = k.kind AND s.level_id = k.key
		WHERE s.account_id = $1
		ORDER BY k.kind, k.asked, s.at DESC`, account, kinds, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []GrantStop
	for rows.Next() {
		var s GrantStop
		var level string
		if err := rows.Scan(&level, &s.LevelID, &s.Account, &s.By.ID, &s.By.Login, &s.At); err != nil {
			return nil, err
		}
		s.Level = levels.Kind(level)
		out = append(out, s)
	}
	return out, rows.Err()
}
