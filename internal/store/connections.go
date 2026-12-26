package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
)

// Connections (#346; docs/design/access/README.md, "Connections"): the
// options, scope and sealed secrets of each integration a level connected
// to. Migration 0075_connections.sql says what each column holds.

// MaxLevelConnections is the most connections one level has.
const MaxLevelConnections = 50

// MaxMayServe is the most repositories one connection serves.
const MaxMayServe = 500

// ConnectionAudienceAdmins is the default audience: admins of the
// connection's own level.
const ConnectionAudienceAdmins = "admins"

// ErrConnectionsFull is returned by AddConnection when the level already
// has MaxLevelConnections.
var ErrConnectionsFull = fmt.Errorf("this already has %d integrations, the most it can have; remove one first", MaxLevelConnections)

// ErrConnectionTaken is returned by AddConnection when the level already
// has a connection to that integration, or the ID is used.
var ErrConnectionTaken = errors.New("this integration was added meanwhile; reload and try again")

// ErrConnectionInUse is returned by DeleteConnection asked to remove only
// a connection not in use, when the connection is there but in use (or
// changed under the delete): nothing was removed.
var ErrConnectionInUse = errors.New("this integration is in use, so removing it needs admin access")

// Connection is one connection's row. SealedSecret is never the plain
// secret: secret.Sealer sealed it, bound to ID.
type Connection struct {
	ID          string
	Level       string // server, org, project or repo
	LevelID     string
	Integration string
	// Repo is the repository's name when it was saved, for the event log;
	// "" at other levels.
	Repo         string
	Options      map[string]string
	Scope        map[string]string
	Audience     string
	MayServe     []string
	SealedSecret []byte
	// SecretsSet says which secrets are set, when and by whom.
	SecretsSet map[string]SecretSet
	AddedBy    string
	// AddedByID is the code host account ID of the person who added it:
	// deleting their account removes the connection (DeleteAccountLaunchers).
	AddedByID int64
	At        time.Time
	ChangedBy string
	Changed   time.Time
	// FirstUsed is when a call made for it first worked (nil: never), so
	// it is in use from then on; LastUsed and LastUsedBy (the caller) are
	// the latest such call. Set by MarkConnectionUsed only.
	FirstUsed  *time.Time
	LastUsed   *time.Time
	LastUsedBy string
	// RevokedAt and RevokedBy are when and by whom "Revoke the secret"
	// last removed its secrets (nil: never); RevokedInUse is set when it
	// was in use then. Set by RevokeConnectionSecret only.
	RevokedAt    *time.Time
	RevokedBy    string
	RevokedInUse bool
	// RefusedAt is when its source first refused its sign-in since the
	// last call that worked (nil: it didn't). Set by MarkConnectionRefused;
	// a call that works after it (MarkConnectionUsed) or a new secret ends
	// it.
	RefusedAt *time.Time
	// SignerLeftAt is when the person who signed in for it (made by
	// signing in, #1366) was found to have no role left in its workspace:
	// their sign-in was deleted then (nil: they didn't leave). SignerLeft
	// is their login then. Set by MarkSignerLeft; a new secret or a revoke
	// ends it.
	SignerLeftAt *time.Time
	SignerLeft   string
}

// Left is whether c stopped because the person who signed in for it left
// its workspace (MarkSignerLeft), and wasn't connected again since.
func (c Connection) Left() bool { return c.SignerLeftAt != nil && c.SealedSecret == nil }

// Refused is whether c's source refuses its sign-in now: refused since
// RefusedAt, and c still has its secret (one an admin revoked isn't
// refused, it is revoked).
func (c Connection) Refused() bool { return c.RefusedAt != nil && c.SealedSecret != nil }

// InUse is whether c is in use: a call made for it worked, or it was in
// use when its secret was revoked (docs/design/access: changing it then
// needs a code host role).
func (c Connection) InUse() bool { return c.FirstUsed != nil || c.RevokedInUse }

// Serves is whether c may serve repo (owner/name, any case).
func (c Connection) Serves(repo string) bool {
	for _, r := range c.MayServe {
		if strings.EqualFold(r, repo) {
			return true
		}
	}
	return false
}

// SecretSet is when and by whom one secret was set; never its value.
// ByID is the code host account ID of By's person, saved for a sign-in
// (#1366): it says whose account the sign-in reads with; 0 when it wasn't
// saved (a key, or a sign-in saved before).
type SecretSet struct {
	At   time.Time `json:"at"`
	By   string    `json:"by"`
	ByID int64     `json:"by_id,omitempty"`
}

// check refuses a row that mustn't be saved.
func (c Connection) check() error {
	switch {
	case !strings.HasPrefix(c.ID, "c-") || len(c.ID) > 40:
		return errors.New("a connection's ID starts with c-")
	case c.Level == "" || c.LevelID == "" || len(c.LevelID) > 200:
		return errors.New("a connection needs its level")
	case !integration.ValidName(c.Integration):
		return errors.New("a connection names its integration")
	case c.Audience != ConnectionAudienceAdmins:
		return errors.New("a connection's audience is admins of its own level")
	case len(c.MayServe) > MaxMayServe:
		return fmt.Errorf("a connection serves at most %d repositories", MaxMayServe)
	}
	seen := make(map[string]bool, len(c.MayServe))
	for _, r := range c.MayServe {
		owner, name, ok := strings.Cut(r, "/")
		if !ok || owner == "" || name == "" || strings.Contains(name, "/") || len(r) > 200 ||
			strings.ContainsFunc(r, func(c rune) bool { return c <= ' ' || c == 0x7f }) {
			return fmt.Errorf("a connection serves repositories named owner/name, not %q", r)
		}
		if seen[strings.ToLower(r)] {
			return fmt.Errorf("a connection serves %s twice", r)
		}
		seen[strings.ToLower(r)] = true
	}
	if c.SealedSecret != nil {
		if err := secret.CheckSealed(c.SealedSecret); err != nil {
			return err
		}
	}
	return nil
}

func connectionsLockKey(level, levelID string) int64 {
	h := fnv.New64a()
	h.Write([]byte("mergepace connections " + level + " " + levelID))
	return int64(h.Sum64())
}

const connectionCols = `id, level, level_id, integration, repo, options, scope, audience, may_serve, sealed_secret, secrets_set, added_by, added_by_id, at, changed_by, changed`

// connectionReadCols are connectionCols and the columns only this file's
// own updates set (in use, revoked).
const connectionReadCols = connectionCols + `, first_used, last_used, last_used_by, revoked_at, revoked_by, revoked_in_use, refused_at, signer_left_at, signer_left`

func scanConnection(row pgx.Row) (Connection, error) {
	var c Connection
	var options, scope, set []byte
	err := row.Scan(&c.ID, &c.Level, &c.LevelID, &c.Integration, &c.Repo, &options, &scope, &c.Audience, &c.MayServe,
		&c.SealedSecret, &set, &c.AddedBy, &c.AddedByID, &c.At, &c.ChangedBy, &c.Changed,
		&c.FirstUsed, &c.LastUsed, &c.LastUsedBy, &c.RevokedAt, &c.RevokedBy, &c.RevokedInUse, &c.RefusedAt, &c.SignerLeftAt, &c.SignerLeft)
	if err != nil {
		return Connection{}, err
	}
	if err := json.Unmarshal(options, &c.Options); err != nil {
		return Connection{}, fmt.Errorf("connection %s: options: %w", c.ID, err)
	}
	if err := json.Unmarshal(scope, &c.Scope); err != nil {
		return Connection{}, fmt.Errorf("connection %s: scope: %w", c.ID, err)
	}
	if err := json.Unmarshal(set, &c.SecretsSet); err != nil {
		return Connection{}, fmt.Errorf("connection %s: secrets set: %w", c.ID, err)
	}
	return c, nil
}

// jsonMap is m as a JSON object; {} for nil.
func jsonMap[V any](m map[string]V) []byte {
	if m == nil {
		return []byte("{}")
	}
	b, _ := json.Marshal(m)
	return b
}

// LevelConnection returns the level's connection to integration; ok is
// false when there is none.
func (db *DB) LevelConnection(ctx context.Context, level, levelID, integ string) (Connection, bool, error) {
	c, err := scanConnection(db.pool.QueryRow(ctx, `SELECT `+connectionReadCols+` FROM connections
		WHERE level_id = $1 AND level = $2 AND integration = $3`, levelID, level, integ))
	if errors.Is(err, pgx.ErrNoRows) {
		return Connection{}, false, nil
	}
	return c, err == nil, err
}

// LevelConnections returns the level's connections, by integration name.
func (db *DB) LevelConnections(ctx context.Context, level, levelID string) ([]Connection, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+connectionReadCols+` FROM connections
		WHERE level_id = $1 AND level = $2 ORDER BY integration LIMIT $3`, levelID, level, MaxLevelConnections)
	if err != nil {
		return nil, err
	}
	return collectConnections(rows)
}

// collectConnections reads rows of connectionReadCols.
func collectConnections(rows pgx.Rows) ([]Connection, error) {
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Connection, error) { return scanConnection(r) })
	if len(out) == 0 {
		out = nil
	}
	return out, err
}

// maxServing caps ServingConnections' answer.
const maxServing = 20

// ServingConnections returns the connections at level to integration whose
// "may serve" names repo (owner/name, any case), by level ID: at most a
// few, as each repository is in one workspace. It reads only the
// database, so a page can ask it on its way.
func (db *DB) ServingConnections(ctx context.Context, level, integ, repo string) ([]Connection, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+connectionReadCols+` FROM connections
		WHERE level = $1 AND integration = $2 AND EXISTS (SELECT 1 FROM unnest(may_serve) m WHERE lower(m) = lower($3))
		ORDER BY level_id LIMIT $4`, level, integ, strings.TrimSpace(repo), maxServing)
	if err != nil {
		return nil, err
	}
	return collectConnections(rows)
}

// AddConnection adds c and never replaces a connection: the level already
// connected to c.Integration (or c.ID used) gives ErrConnectionTaken, and
// a level at MaxLevelConnections gives ErrConnectionsFull, counted under
// the level's lock so two adds at once can't pass the cap.
func (db *DB) AddConnection(ctx context.Context, c Connection) error {
	if err := c.check(); err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", connectionsLockKey(c.Level, c.LevelID)); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM connections WHERE level_id = $1 AND level = $2`, c.LevelID, c.Level).Scan(&n); err != nil {
			return err
		}
		if n >= MaxLevelConnections {
			return ErrConnectionsFull
		}
		tag, err := tx.Exec(ctx, `INSERT INTO connections (`+connectionCols+`)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16) ON CONFLICT DO NOTHING`,
			c.ID, c.Level, c.LevelID, c.Integration, c.Repo, jsonMap(c.Options), jsonMap(c.Scope), c.Audience, nonNil(c.MayServe),
			c.SealedSecret, jsonMap(c.SecretsSet), c.AddedBy, c.AddedByID, c.At, c.ChangedBy, c.Changed)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrConnectionTaken
		}
		return err
	})
}

// UpdateConnection saves c's options, scope, audience and "may serve" on
// the row with c.ID, and who changed them when; its secrets don't change.
// It saves only while the row is still as in use as c (InUse), so a
// change decided for a connection not in use isn't saved over one that
// came into use meanwhile. ok is false when the row is gone (removed
// meanwhile) or came into use.
func (db *DB) UpdateConnection(ctx context.Context, c Connection) (bool, error) {
	if err := c.check(); err != nil {
		return false, err
	}
	tag, err := db.pool.Exec(ctx, `UPDATE connections SET options = $2, scope = $3, audience = $4, repo = $5, changed_by = $6, changed = $7, may_serve = $8
		WHERE id = $1 AND (first_used IS NOT NULL OR revoked_in_use) = $9`,
		c.ID, jsonMap(c.Options), jsonMap(c.Scope), c.Audience, c.Repo, c.ChangedBy, c.Changed, nonNil(c.MayServe), c.InUse())
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// SetConnectionSecret replaces the sealed secrets of connection id with
// sealed (nil removes them) and set, but only while they are still
// before, the ones read before sealing: a change made meanwhile (another
// secret set, or the row removed) gives ok false, so nothing set at the
// same time is lost. SetConnectionSecretWhile also checks the connection
// didn't come into use or get revoked meanwhile.
func (db *DB) SetConnectionSecret(ctx context.Context, id string, before, sealed []byte, set map[string]SecretSet, by string, at time.Time) (bool, error) {
	return db.setConnectionSecret(ctx, id, before, sealed, set, by, at, nil, nil)
}

// SetConnectionSecretWhile is SetConnectionSecret, also only while the
// connection is still as in use as inUse says (Connection.InUse) and was
// last revoked at revokedAt (nil: never): a decision made for a
// connection not in use isn't applied to one that came into use or was
// revoked meanwhile (ok false).
func (db *DB) SetConnectionSecretWhile(ctx context.Context, id string, before, sealed []byte, set map[string]SecretSet, by string, at time.Time, inUse bool, revokedAt *time.Time) (bool, error) {
	return db.setConnectionSecret(ctx, id, before, sealed, set, by, at, &inUse, revokedAt)
}

func (db *DB) setConnectionSecret(ctx context.Context, id string, before, sealed []byte, set map[string]SecretSet, by string, at time.Time, inUse *bool, revokedAt *time.Time) (bool, error) {
	if sealed != nil {
		if err := secret.CheckSealed(sealed); err != nil {
			return false, err
		}
	}
	// $7 NULL: SetConnectionSecret, which checks neither.
	// A new secret ends a refusal (it was the old one's) and a sign-in
	// stopped because its person left (connected again).
	tag, err := db.pool.Exec(ctx, `UPDATE connections SET sealed_secret = $3, secrets_set = $4, changed_by = $5, changed = $6, refused_at = NULL,
		signer_left_at = NULL, signer_left = ''
		WHERE id = $1 AND sealed_secret IS NOT DISTINCT FROM $2
		AND ($7::boolean IS NULL OR ((first_used IS NOT NULL OR revoked_in_use) = $7 AND revoked_at IS NOT DISTINCT FROM $8))`,
		id, before, sealed, jsonMap(set), by, at, inUse, revokedAt)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// RevokeConnectionSecret is "Revoke the secret": it removes connection
// id's secrets and records when and by whom, and whether it was in use
// then (so a new secret needs a code host role), while its secrets are
// still before (nil: it has none; it is still recorded). It returns the
// row as it is now; ok is false when the row is gone or its secrets
// changed meanwhile.
func (db *DB) RevokeConnectionSecret(ctx context.Context, id string, before []byte, by string, at time.Time) (Connection, bool, error) {
	c, err := scanConnection(db.pool.QueryRow(ctx, `UPDATE connections SET sealed_secret = NULL, secrets_set = '{}', refused_at = NULL,
		signer_left_at = NULL, signer_left = '', revoked_at = $3, revoked_by = $4, revoked_in_use = (revoked_in_use OR first_used IS NOT NULL), changed_by = $4, changed = $3
		WHERE id = $1 AND sealed_secret IS NOT DISTINCT FROM $2 RETURNING `+connectionReadCols, id, before, at, by))
	if errors.Is(err, pgx.ErrNoRows) {
		return Connection{}, false, nil
	}
	return c, err == nil, err
}

// MarkConnectionUsed records that a call made for connection id worked
// at at, made by caller (a name such as "task source", never a secret):
// the first time, the connection is in use from then on. It ends a
// refusal from at or before at (a refusal after it stays). A removed
// connection is left alone.
func (db *DB) MarkConnectionUsed(ctx context.Context, id, caller string, at time.Time) error {
	_, err := db.pool.Exec(ctx, `UPDATE connections SET first_used = COALESCE(first_used, $2), last_used = $2, last_used_by = $3,
		refused_at = CASE WHEN refused_at <= $2 THEN NULL ELSE refused_at END
		WHERE id = $1 AND (last_used IS NULL OR last_used <= $2)`, id, at, caller)
	return err
}

// MarkConnectionRefused records that connection id's source refused its
// sign-in at at (integration.SignInRefusedStatus). The first refusal
// since the last call that worked is kept ("Refused since"); a call that
// worked after at leaves it unrefused, and a connection without its
// secret (revoked) or removed is left alone.
func (db *DB) MarkConnectionRefused(ctx context.Context, id string, at time.Time) error {
	_, err := db.pool.Exec(ctx, `UPDATE connections SET refused_at = COALESCE(refused_at, $2)
		WHERE id = $1 AND sealed_secret IS NOT NULL AND (last_used IS NULL OR last_used < $2)`, id, at)
	return err
}

// MarkSignerLeft stops connection id because the person who signed in
// for it (login) has no role left in its workspace (#1366): it deletes
// its saved sign-in (its sealed secrets) and records when, while its
// secrets are still before (the sign-in that person made: a new one saved
// meanwhile is kept). ok is false when nothing changed: the row is gone,
// or its secrets changed or were removed meanwhile.
func (db *DB) MarkSignerLeft(ctx context.Context, id string, before []byte, login string, at time.Time) (bool, error) {
	if before == nil {
		return false, nil
	}
	tag, err := db.pool.Exec(ctx, `UPDATE connections SET sealed_secret = NULL, secrets_set = '{}', refused_at = NULL,
		signer_left_at = $3, signer_left = $4
		WHERE id = $1 AND sealed_secret = $2`, id, before, at, login)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// DeleteConnection removes the level's connection to integration, its
// sealed secrets with it, and returns what was removed; ok is false when
// there was none.
//
// With onlyUnused it removes the connection only while it is not in use
// (Connection.InUse), checked in the same statement as the delete, so one
// that comes into use meanwhile is never removed (#4223): when the
// connection is there but in use, it gives ErrConnectionInUse and removes
// nothing.
func (db *DB) DeleteConnection(ctx context.Context, level, levelID, integ string, onlyUnused bool) (Connection, bool, error) {
	c, err := scanConnection(db.pool.QueryRow(ctx, `DELETE FROM connections
		WHERE level_id = $1 AND level = $2 AND integration = $3
		AND NOT ($4 AND (first_used IS NOT NULL OR revoked_in_use)) RETURNING `+connectionReadCols, levelID, level, integ, onlyUnused))
	if !errors.Is(err, pgx.ErrNoRows) {
		return c, err == nil, err
	}
	if !onlyUnused {
		return Connection{}, false, nil
	}
	// Nothing removed: refused when the connection is there (in use, or
	// in use by now), fail closed.
	var there bool
	if err := db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM connections
		WHERE level_id = $1 AND level = $2 AND integration = $3)`, levelID, level, integ).Scan(&there); err != nil {
		return Connection{}, false, err
	}
	if there {
		return Connection{}, false, ErrConnectionInUse
	}
	return Connection{}, false, nil
}

// Launchers' secrets (#3590): each launcher's sealed secret is the secret
// of one connection, at level LauncherConnectionLevel, whose ID and level
// ID are the launcher's ID (so the sealed bytes stay bound to the ID they
// were sealed for) and whose launcher_id ties it to the launcher: deleting
// the launcher deletes it (migration 0114_launcher_secrets_connections.sql).
// launchers.secret is never read.

// LauncherConnectionLevel is the level of a launcher's own connection. No
// level's page lists it, and it doesn't count toward MaxLevelConnections.
const LauncherConnectionLevel = "launcher"

// launcherConnectionIntegration is the integration a launcher's connection
// names.
const launcherConnectionIntegration = "launcher"

// launcherSecretColumn is a launcher's sealed secret in a query of the
// launchers table (not aliased): its connection's, NULL without one.
const launcherSecretColumn = `(SELECT lc.sealed_secret FROM connections lc WHERE lc.launcher_id = launchers.id)`

// saveLauncherSecret keeps l's sealed secret (l.Sealed, already checked)
// as its connection's, in tx, after l's row was saved there: added the
// first time, replaced after. A connection with l's ID that isn't l's
// (none can be: connections' own IDs start with c-) is never changed.
func saveLauncherSecret(ctx context.Context, tx pgx.Tx, l launcher.Launcher) error {
	set := jsonMap(map[string]SecretSet{"secret": {At: l.Created, By: l.CreatedBy}})
	tag, err := tx.Exec(ctx, `INSERT INTO connections (id, level, level_id, integration, repo, audience, sealed_secret, secrets_set, added_by, added_by_id, at, changed_by, changed, launcher_id)
		VALUES ($1, $2, $1, $3, '', $4, $5, $6, $7, 0, $8, '', now(), $1)
		ON CONFLICT (id) DO UPDATE SET sealed_secret = EXCLUDED.sealed_secret, changed = EXCLUDED.changed,
			secrets_set = CASE WHEN connections.sealed_secret IS NOT DISTINCT FROM EXCLUDED.sealed_secret THEN connections.secrets_set ELSE EXCLUDED.secrets_set END
		WHERE connections.launcher_id = EXCLUDED.launcher_id`,
		l.ID, LauncherConnectionLevel, launcherConnectionIntegration, ConnectionAudienceAdmins, l.Sealed, set, l.CreatedBy, l.Created)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("launcher %s's secret can't be kept: another integration uses its ID; add the launcher again to get a new one", l.ID)
	}
	return nil
}

// maxLauncherSecretsLeft caps the IDs MoveLauncherSecrets lists.
const maxLauncherSecretsLeft = 100

// MoveLauncherSecrets moves the launchers' sealed secrets still kept in
// launchers.secret (one saved by a server copy not updated yet, after
// migration 0114 moved the others) onto their connections, as the
// migration does: the sealed bytes are copied as they are, never opened,
// and the old value is cleared in the same statement. A launcher whose
// connection already holds the same bytes only has its old value
// cleared. It returns how many it moved and the IDs (sorted; at most
// maxLauncherSecretsLeft) of the launchers it couldn't move: bytes that
// aren't a sealed secret, or a connection holding other bytes. Those keep
// their old value, unread. Run again, it changes nothing.
func (db *DB) MoveLauncherSecrets(ctx context.Context) (moved int, left []string, err error) {
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `WITH ins AS (
				INSERT INTO connections (id, level, level_id, integration, repo, audience, sealed_secret, secrets_set, added_by, added_by_id, at, changed_by, changed, launcher_id)
				SELECT l.id, $1, l.id, $2, '', $3, l.secret,
					jsonb_build_object('secret', jsonb_build_object('at', l.created, 'by', l.created_by)),
					l.created_by, 0, l.created, '', now(), l.id
				FROM launchers l
				WHERE l.secret IS NOT NULL AND length(l.secret) > 1 AND substring(l.secret from 1 for 1) IN ('\x01'::bytea, '\x02'::bytea)
				ON CONFLICT DO NOTHING
				RETURNING launcher_id),
			cleared AS (
				UPDATE launchers l SET secret = NULL
				WHERE l.secret IS NOT NULL AND (l.id IN (SELECT launcher_id FROM ins)
					OR EXISTS (SELECT 1 FROM connections c WHERE c.launcher_id = l.id AND c.sealed_secret = l.secret))
				RETURNING l.id)
			SELECT count(*) FROM ins`, LauncherConnectionLevel, launcherConnectionIntegration, ConnectionAudienceAdmins).Scan(&moved); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return 0, nil, err
	}
	// What is left after the move above was committed.
	rows, err := db.pool.Query(ctx, `SELECT id FROM launchers WHERE secret IS NOT NULL ORDER BY id LIMIT $1`, maxLauncherSecretsLeft)
	if err != nil {
		return moved, nil, err
	}
	left, err = pgx.CollectRows(rows, pgx.RowTo[string])
	return moved, left, err
}
