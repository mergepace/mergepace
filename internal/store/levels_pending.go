package store

// Copying settings to levels and the pending level changes.

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mergepace/mergepace/internal/levels"
)

// newUUIDv7 makes a UUIDv7 (RFC 9562): 48 bits of Unix milliseconds, then
// random bits, so IDs sort by when they were made.
func newUUIDv7(now time.Time) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[6:]); err != nil {
		return "", err
	}
	var ms [8]byte
	binary.BigEndian.PutUint64(ms[:], uint64(now.UnixMilli()))
	copy(b[:6], ms[2:])
	b[6] = 0x70 | (b[6] & 0x0f) // version 7
	b[8] = 0x80 | (b[8] & 0x3f) // variant 10
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// The one-time copy of repo_settings into levels
// (docs/design/projects/README.md, "Moving today's settings across"). The
// copy runs at startup under an advisory lock (cmd/mergepace); these keep
// its progress in levels_copy_tries and its end in levels_migration, so it
// survives restarts and never copies one repository twice.

// ErrLevelCopiedFromAnother is CopyRepoLevel refusing a saved row for a
// repository another saved row (another name, such as one from before a
// rename) was copied to already: two rows never both land on one level.
var ErrLevelCopiedFromAnother = errors.New("Another saved row was moved to this repository already, so this one isn't moved. Check which name's settings are in force.")

// LevelsCopyTry is one repository's progress in the copy.
type LevelsCopyTry struct {
	Tries     int
	LastError string
	Copied    bool // its settings are at its repository level
	GivenUp   bool // it failed too often; its repo_settings row is kept as it is
}

// LevelsCopyProgress lists every repository the copy has tried, by
// lower-case name.
func (db *DB) LevelsCopyProgress(ctx context.Context) (map[string]LevelsCopyTry, error) {
	rows, err := db.pool.Query(ctx, `SELECT repo, tries, last_error, copied_at IS NOT NULL, given_up_at IS NOT NULL FROM levels_copy_tries`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]LevelsCopyTry{}
	for rows.Next() {
		var name string
		var t LevelsCopyTry
		if err := rows.Scan(&name, &t.Tries, &t.LastError, &t.Copied, &t.GivenUp); err != nil {
			return nil, err
		}
		out[name] = t
	}
	return out, rows.Err()
}

// CopyRepoLevel writes one repository's copied settings (levels.Copy) at its
// repository level, as the server, and marks it copied, in one transaction:
// all of it or none. name is the repository's repo_settings key, repo its
// stable IDs and names as the code host gives them now, and ownerKind
// "organization" or "account" (its organization row is made or updated).
//
// Each setting is upserted: one already stored with the same value is left
// as it is, any other is written with its version bumped, a history row and
// an audit entry (levels.CopySummary), so a copy cut off halfway can run
// again. A repository copied before writes nothing (copied false): a
// later copy never writes over changes made at levels since. One given up
// before is copied now (a later start could read it, #2838): "given up" is
// cleared, with an audit entry, and only the settings its level has no row
// for are written, so a value set at the level since is kept. A
// repository another name was copied to already is refused
// (ErrLevelCopiedFromAnother), backed by a unique index, so two saved rows
// never both land on one level. The
// values aren't checked again as a person's save is (Validate): they were
// saved before, and levels.Copy only gives values a level can use.
func (db *DB) CopyRepoLevel(ctx context.Context, name string, repo Repository, ownerKind string, lvl levels.Level) (written int, copied bool, err error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return 0, false, errors.New("The copy needs the repository's name.")
	}
	if err := repo.check(); err != nil {
		return 0, false, err
	}
	if ownerKind != "organization" && ownerKind != "account" {
		return 0, false, fmt.Errorf("The owner of %s is neither an organization nor an account (%q). Read it from the code host again.", repo.Name, ownerKind)
	}
	ref := levels.Ref{Kind: levels.Repo, ID: RepoKey(repo.Host, repo.RepoID), Name: repo.Name}
	if lvl.Ref.Kind != levels.Repo || lvl.Ref.ID != ref.ID {
		return 0, false, fmt.Errorf("The copied settings are for %s %q, not repository %s.", lvl.Ref.Kind, lvl.Ref.ID, repo.Name)
	}
	names := make([]levels.Setting, 0, len(lvl.Settings))
	for s, e := range lvl.Settings {
		d, ok := levels.Lookup(s)
		switch {
		case !ok:
			return 0, false, fmt.Errorf("Unknown setting %q. It can't be copied.", s)
		case e.Value == nil || reflect.TypeOf(e.Value) != d.Type():
			return 0, false, fmt.Errorf("The copied value of %s isn't a %s.", s, d.Type())
		case e.Lock != "" && e.Lock != levels.Open:
			return 0, false, fmt.Errorf("%s can't be locked at a repository.", s)
		}
		names = append(names, s)
	}
	sort.Slice(names, func(i, j int) bool { return names[i] < names[j] })
	err = pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		written = 0
		if _, err := tx.Exec(ctx, `INSERT INTO levels_copy_tries (repo) VALUES ($1) ON CONFLICT DO NOTHING`, name); err != nil {
			return err
		}
		var done, gaveUp bool
		if err := tx.QueryRow(ctx, `SELECT copied_at IS NOT NULL, given_up_at IS NOT NULL FROM levels_copy_tries WHERE repo = $1 FOR UPDATE`, name).Scan(&done, &gaveUp); err != nil {
			return err
		}
		if done {
			copied = false
			return nil
		}
		var other bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM levels_copy_tries
			WHERE host = $1 AND repo_id = $2 AND copied_at IS NOT NULL AND repo <> $3)`, repo.Host, repo.RepoID, name).Scan(&other); err != nil {
			return err
		}
		if other {
			return ErrLevelCopiedFromAnother
		}
		if _, err := tx.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login, kind) VALUES ($1, $2, $3, $4)
			ON CONFLICT (host, owner_id) DO UPDATE SET owner_login = EXCLUDED.owner_login, kind = EXCLUDED.kind`,
			repo.Host, repo.OwnerID, repo.OwnerLogin, ownerKind); err != nil {
			return err
		}
		if err := ownerSeen(ctx, tx, repo.Host, repo.OwnerID, repo.OwnerLogin); err != nil {
			return err
		}
		for _, s := range names {
			did, err := copySetting(ctx, tx, ref, s, lvl.Settings[s].Value, gaveUp)
			if err != nil {
				return err
			}
			if did {
				written++
			}
		}
		if written > 0 || gaveUp {
			// A given-up row read with the chain (StoredChain.Kept) is no
			// longer in force: settings kept from it are read again.
			var v int64
			if err := bumpVersion(ctx, tx, &v); err != nil {
				return err
			}
		}
		copied = true
		if _, err := tx.Exec(ctx, `UPDATE levels_copy_tries SET copied_at = now(), given_up_at = NULL, host = $2, repo_id = $3, last_error = '', updated_at = now() WHERE repo = $1`,
			name, repo.Host, repo.RepoID); err != nil {
			return err
		}
		if gaveUp {
			return addAudit(ctx, tx, ServerWho, ref, "settings copy done", fmt.Sprintf("Mergepace moved %s's saved settings to levels at a later start, after giving them up before.", name))
		}
		return nil
	})
	if err != nil {
		return 0, false, err
	}
	return written, copied, nil
}

// copySetting upserts one copied setting at level inside tx, keeping its
// lock. It reports whether it wrote anything. With keepSet, a setting the
// level has a row for already is left as it is: it was set at the level
// after the copy gave the saved row up, so it is newer than the row.
func copySetting(ctx context.Context, tx pgx.Tx, level levels.Ref, s levels.Setting, value any, keepSet bool) (bool, error) {
	after, err := json.Marshal(value)
	if err != nil {
		return false, fmt.Errorf("The value of %s can't be copied (%v).", s, err)
	}
	var (
		before  []byte
		lock    = string(levels.Open)
		version int64
	)
	err = tx.QueryRow(ctx, `SELECT value, lock, version FROM level_settings
		WHERE level_kind = $1 AND level_key = $2 AND setting = $3 FOR UPDATE`,
		string(level.Kind), level.ID, string(s)).Scan(&before, &lock, &version)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	if keepSet && version != 0 {
		return false, nil
	}
	if same, err := sameEntry(ctx, tx, before, after, lock, lock); err != nil || same {
		return false, err
	}
	next := version + 1
	var tag pgconn.CommandTag
	if version == 0 {
		tag, err = tx.Exec(ctx, `INSERT INTO level_settings (level_kind, level_key, setting, value, lock, version, updated_by_id, updated_by_login, updated_at)
			VALUES ($1, $2, $3, $4, $5, 1, $6, $7, now()) ON CONFLICT DO NOTHING`,
			string(level.Kind), level.ID, string(s), string(after), lock, ServerWho.ID, ServerWho.Login)
	} else {
		tag, err = tx.Exec(ctx, `UPDATE level_settings SET value = $4, version = $5, updated_by_id = $6, updated_by_login = $7, updated_at = now()
			WHERE level_kind = $1 AND level_key = $2 AND setting = $3 AND version = $8`,
			string(level.Kind), level.ID, string(s), string(after), next, ServerWho.ID, ServerWho.Login, version)
	}
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() != 1 {
		return false, &ConflictError{Setting: s, Level: level}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO level_settings_history (level_kind, level_key, setting, version, value_before, lock_before, by_id, by_login, at, summary)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now(), $9)`,
		string(level.Kind), level.ID, string(s), next, jsonArg(before), lock, ServerWho.ID, ServerWho.Login, levels.CopySummary); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM level_settings_history WHERE level_kind = $1 AND level_key = $2 AND setting = $3
		AND version <= $4`, string(level.Kind), level.ID, string(s), next-HistoryKeep); err != nil {
		return false, err
	}
	return true, addAudit(ctx, tx, ServerWho, level, string(s), levels.CopySummary)
}

// LevelsCopyFailed counts one failed try to copy the repository saved as
// name, with why in words (never a secret). At the most'th failed try it is
// given up: once, with an audit entry, and gaveUp is true. The entry is
// written for the repository level key (RepoKey) when the row knows its
// repository's ID, so AuditFor that repository lists it; with key "" it
// carries the name only. Its repo_settings
// row is left as it is, and the try is linked to the row's stable ID
// (linkGivenUp), so it follows the row through a rename. A repository already copied or given up isn't
// counted again.
func (db *DB) LevelsCopyFailed(ctx context.Context, name, key, why string, most int) (tries int, gaveUp bool, err error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || most < 1 {
		return 0, false, errors.New("A failed try needs the repository's name and the most tries.")
	}
	why = oneLine(why)
	err = pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		gaveUp = false
		var done bool
		err := tx.QueryRow(ctx, `INSERT INTO levels_copy_tries (repo, tries, last_error, updated_at) VALUES ($1, 1, $2, now())
			ON CONFLICT (repo) DO UPDATE SET
				tries = CASE WHEN levels_copy_tries.copied_at IS NULL AND levels_copy_tries.given_up_at IS NULL THEN levels_copy_tries.tries + 1 ELSE levels_copy_tries.tries END,
				last_error = CASE WHEN levels_copy_tries.copied_at IS NULL AND levels_copy_tries.given_up_at IS NULL THEN EXCLUDED.last_error ELSE levels_copy_tries.last_error END,
				updated_at = now()
			RETURNING tries, copied_at IS NOT NULL OR given_up_at IS NOT NULL`, name, why).Scan(&tries, &done)
		if err != nil || done || tries < most {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE levels_copy_tries SET given_up_at = now() WHERE repo = $1`, name); err != nil {
			return err
		}
		if err := linkGivenUp(ctx, tx, name); err != nil {
			return err
		}
		gaveUp = true
		summary := fmt.Sprintf("Mergepace couldn't move %s's saved settings to levels after %d tries (last: %s). They are kept as they were.", name, tries, why)
		return addAudit(ctx, tx, ServerWho, levels.Ref{Kind: levels.Repo, ID: strings.TrimSpace(key), Name: name}, "settings copy given up", summary)
	})
	if err != nil {
		return 0, false, err
	}
	return tries, gaveUp, nil
}

// RepoLevelSettled reports whether the copy is over for the repository
// saved as name: its settings were moved to its level, or it was given up.
// A name the copy hasn't reached yet (or never will: no saved row) is not.
func (db *DB) RepoLevelSettled(ctx context.Context, name string) (bool, error) {
	var done bool
	err := db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM levels_copy_tries
		WHERE repo = $1 AND (copied_at IS NOT NULL OR given_up_at IS NOT NULL))`,
		strings.ToLower(strings.TrimSpace(name))).Scan(&done)
	return done, err
}

// LevelsCopied reports whether the copy is done (levels_migration has its
// row).
func (db *DB) LevelsCopied(ctx context.Context) (bool, error) {
	var done bool
	err := db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM levels_migration)`).Scan(&done)
	return done, err
}

// MarkLevelsCopied writes levels_migration's row: the copy is done, with
// how many settings it wrote and the binary's version. A row written before
// is kept as it is (first false).
func (db *DB) MarkLevelsCopied(ctx context.Context, rows int, binaryVersion string) (first bool, err error) {
	// Workspaces are there already (migration 0158).
	tag, err := db.pool.Exec(ctx, `INSERT INTO levels_migration (one, done_at, rows_copied, binary_version, orgs_moved_at) VALUES (true, now(), $1, $2, now()) ON CONFLICT DO NOTHING`,
		rows, oneLine(binaryVersion))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// Stricter settings waiting for a repository's level (#2837): saved in its
// repo_settings row while its level couldn't take them, and kept in
// level_pending until it does, so neither a restart nor another server
// copy reads the level without them.

// MaxLevelPending is the most repositories with settings waiting for their
// level at once.
const MaxLevelPending = 10000

// ErrTooManyPending is AddLevelPending refusing a new repository past
// MaxLevelPending.
var ErrTooManyPending = errors.New("Too many repositories' stricter settings are waiting for their level just now. Try again in a few minutes.")

// LevelPending is the stricter settings waiting for one repository's level:
// the values to bring there (only ever made stricter at the level, never
// looser) and who saved them.
type LevelPending struct {
	Repo string // lower-case owner/name, as repo_settings keys it
	// Mode is the stricter mode, or "" when the mode isn't waiting.
	Mode string
	// Agents is set when agents at the same time is waiting, with Fewest
	// and Most.
	Agents       bool
	Fewest, Most int
	// Starts and Reviewers are the Agent starts a day and Reviewers at
	// once waiting with agents at the same time (a new repository's
	// preset), each 0 when not waiting.
	Starts, Reviewers int
	By                Who
	// Seq is new with every AddLevelPending: DropLevelPending removes only
	// the row it was read at.
	Seq int64
}

func (p LevelPending) check() error {
	switch {
	case p.Repo == "" || len(p.Repo) > 300:
		return errors.New("Waiting settings need the repository's name.")
	case p.Mode == "" && !p.Agents:
		return errors.New("Nothing to wait for: neither the mode nor agents at the same time.")
	case len(p.Mode) > 40:
		return errors.New("The waiting mode is too long.")
	case p.Agents && (p.Fewest < 0 || p.Most < p.Fewest):
		return fmt.Errorf("Agents at the same time %d to %d can't be kept.", p.Fewest, p.Most)
	case p.Starts < 0 || p.Reviewers < 0:
		return fmt.Errorf("Agent starts a day %d and Reviewers at once %d can't be kept.", p.Starts, p.Reviewers)
	case !p.Agents && (p.Starts != 0 || p.Reviewers != 0):
		return errors.New("Agent starts a day and Reviewers at once wait only with agents at the same time.")
	case p.By.ID == "" && p.By.Login == "":
		return errors.New("Waiting settings need who saved them.")
	}
	return nil
}

// AddLevelPending keeps p for its repository's level, in one transaction.
// When the repository has settings waiting already, merge(was, p) is what
// is kept: the caller keeps the stricter of both. A repository new to the
// list past MaxLevelPending is refused (ErrTooManyPending). The settings
// version counter is bumped, so every server copy reads the list again.
// It returns what is kept now, with its new Seq, and added true when
// nothing was waiting for the repository before.
func (db *DB) AddLevelPending(ctx context.Context, p LevelPending, merge func(was, add LevelPending) LevelPending) (kept LevelPending, added bool, err error) {
	p.Repo = strings.ToLower(strings.TrimSpace(p.Repo))
	if err := p.check(); err != nil {
		return LevelPending{}, false, err
	}
	err = pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		// A placeholder first, so two adds for one repository take turns on
		// its row (FOR UPDATE) and merge rather than one replacing the other.
		tag, err := tx.Exec(ctx, `INSERT INTO level_pending (repo) VALUES ($1) ON CONFLICT DO NOTHING`, p.Repo)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			// New to the list: count under a lock on the table, so adds at
			// once (even from another server copy) can't pass the cap
			// together. Each one counts the rows the ones before it saved.
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "level_pending"); err != nil {
				return err
			}
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM level_pending`).Scan(&n); err != nil {
				return err
			}
			if n > MaxLevelPending {
				return ErrTooManyPending
			}
		}
		was, err := scanPending(tx.QueryRow(ctx, `SELECT `+pendingCols+` FROM level_pending WHERE repo = $1 FOR UPDATE`, p.Repo))
		if err != nil {
			return err
		}
		kept, added = p, was.Seq == 0
		if !added && merge != nil {
			kept = merge(was, p)
			kept.Repo = p.Repo
			if err := kept.check(); err != nil {
				return err
			}
		}
		if err := tx.QueryRow(ctx, `UPDATE level_pending SET mode = $2, agents = $3, agents_fewest = $4, agents_most = $5,
			by_id = $6, by_login = $7, starts = $8, reviewers = $9, seq = nextval('level_pending_seq'), updated_at = now() WHERE repo = $1 RETURNING seq`,
			kept.Repo, kept.Mode, kept.Agents, kept.Fewest, kept.Most, kept.By.ID, kept.By.Login, kept.Starts, kept.Reviewers).Scan(&kept.Seq); err != nil {
			return err
		}
		var v int64
		return bumpVersion(ctx, tx, &v)
	})
	if err != nil {
		return LevelPending{}, false, err
	}
	return kept, added, nil
}

const pendingCols = `repo, mode, agents, agents_fewest, agents_most, starts, reviewers, by_id, by_login, seq`

func scanPending(row pgx.Row) (LevelPending, error) {
	var p LevelPending
	err := row.Scan(&p.Repo, &p.Mode, &p.Agents, &p.Fewest, &p.Most, &p.Starts, &p.Reviewers, &p.By.ID, &p.By.Login, &p.Seq)
	return p, err
}

// LevelPendingFor is the settings waiting for the level of the repository
// saved as name; ok is false when none are.
func (db *DB) LevelPendingFor(ctx context.Context, name string) (p LevelPending, ok bool, err error) {
	p, err = scanPending(db.pool.QueryRow(ctx, `SELECT `+pendingCols+` FROM level_pending WHERE repo = $1 AND seq <> 0`,
		strings.ToLower(strings.TrimSpace(name))))
	if errors.Is(err, pgx.ErrNoRows) {
		return LevelPending{}, false, nil
	}
	return p, err == nil, err
}

// LevelsPending lists the repositories with settings waiting for their
// level, by name: at most MaxLevelPending. more is true when there are
// more than that (which AddLevelPending keeps from happening, but a list
// saved by an older version may be longer), so the caller knows the list is
// cut short and reads a repository it doesn't list with LevelPendingFor.
func (db *DB) LevelsPending(ctx context.Context) (list []LevelPending, more bool, err error) {
	list, err = db.levelsPending(ctx, "", MaxLevelPending+1)
	if len(list) > MaxLevelPending {
		list, more = list[:MaxLevelPending], true
	}
	return list, more, err
}

// LevelsPendingAfter lists at most n repositories with settings waiting
// for their level whose names sort after after, by name: a batch of the
// list, for a sweep that goes through it a little at a time.
func (db *DB) LevelsPendingAfter(ctx context.Context, after string, n int) ([]LevelPending, error) {
	if n <= 0 {
		return nil, nil
	}
	return db.levelsPending(ctx, strings.ToLower(strings.TrimSpace(after)), min(n, MaxLevelPending+1))
}

func (db *DB) levelsPending(ctx context.Context, after string, n int) ([]LevelPending, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+pendingCols+` FROM level_pending WHERE seq <> 0 AND repo > $1 ORDER BY repo LIMIT $2`, after, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LevelPending
	for rows.Next() {
		p, err := scanPending(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// RestoreLevelPending puts back was, what was waiting for the level of
// its repository before an add whose save then failed, only while the row
// is still that add's (seq): a newer add is kept as it is. The settings
// version counter is bumped, so every server copy reads the list again.
// It returns the row now, with its new Seq, and whether it was put back.
func (db *DB) RestoreLevelPending(ctx context.Context, was LevelPending, seq int64) (LevelPending, bool, error) {
	was.Repo = strings.ToLower(strings.TrimSpace(was.Repo))
	if err := was.check(); err != nil {
		return LevelPending{}, false, err
	}
	if seq == 0 {
		return LevelPending{}, false, nil
	}
	put := false
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `UPDATE level_pending SET mode = $3, agents = $4, agents_fewest = $5, agents_most = $6,
			by_id = $7, by_login = $8, starts = $9, reviewers = $10, seq = nextval('level_pending_seq'), updated_at = now() WHERE repo = $1 AND seq = $2 RETURNING seq`,
			was.Repo, seq, was.Mode, was.Agents, was.Fewest, was.Most, was.By.ID, was.By.Login, was.Starts, was.Reviewers).Scan(&was.Seq)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		put = true
		var v int64
		return bumpVersion(ctx, tx, &v)
	})
	if err != nil || !put {
		return LevelPending{}, false, err
	}
	return was, true, nil
}

// DropLevelPendingGone removes the settings waiting for the level of the
// repository saved as name when that repository is gone: no saved row
// (repo_settings) has its name any more, and the waiting row, still the
// one read at seq, was last changed before before (so a save whose row is
// still being written isn't taken for one that's gone). It reports
// whether it removed them.
func (db *DB) DropLevelPendingGone(ctx context.Context, name string, seq int64, before time.Time) (bool, error) {
	if seq == 0 {
		return false, nil
	}
	tag, err := db.pool.Exec(ctx, `DELETE FROM level_pending p WHERE p.repo = $1 AND p.seq = $2 AND p.updated_at < $3
		AND NOT EXISTS (SELECT 1 FROM repo_settings r WHERE r.repo = p.repo)`, strings.ToLower(strings.TrimSpace(name)), seq, before)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// DropLevelPending removes the settings waiting for the level of the
// repository saved as name, once its level has them (or a lock above
// refused them for good), only when they are still those read at seq: a
// newer add is kept. It reports whether it removed them.
func (db *DB) DropLevelPending(ctx context.Context, name string, seq int64) (bool, error) {
	if seq == 0 {
		return false, nil
	}
	tag, err := db.pool.Exec(ctx, `DELETE FROM level_pending WHERE repo = $1 AND seq = $2`, strings.ToLower(strings.TrimSpace(name)), seq)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
