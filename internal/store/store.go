// Package store keeps Mergepace's state in PostgreSQL: agents' claims and
// finished replays, settings, events, approvals, the access keys made,
// the launchers that start agents with the record of their starts, the
// stats numbers, and agents' usage reports.
//
// Claims are the exception to what follows: they live in the database
// (Claims), so every server copy hands out each task once.
//
// For the rest the database is a backup, not the source of truth while the
// server runs: everything works from memory, and changes are written every
// few minutes and at shutdown. That keeps a scale-to-zero database (such as
// Neon's free plan) asleep most of the time, and Mergepace keeps working if
// the database is down or out of quota.
package store

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mergepace/mergepace/internal/slowpage"

	"github.com/mergepace/mergepace/internal/agentname"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/settings"
)

//go:embed migrations/*.sql
var migrations embed.FS

// SchemaKey is a short hash of the embedded migrations: it changes whenever
// one is added or edited. Tests use it to name a template database.
func SchemaKey() string {
	h := sha256.New()
	names, _ := fs.Glob(migrations, "migrations/*.sql")
	sort.Strings(names)
	for _, name := range names {
		b, _ := migrations.ReadFile(name)
		h.Write([]byte(name))
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// DB is a connection to the database.
type DB struct {
	// pool is the connection pool; the zero value is a DB that isn't open
	// (every call fails with ErrNotOpen), and Follow makes one that reaches
	// another DB once that is open (reach.go).
	pool poolRef
	// root, set by Follow: the DB this one reaches, or nil while that
	// isn't open.
	root func() *DB
	// orgLimits, when set (SetOrgLimits), are this DB's caps per
	// organization instead of the server's (UseOrgLimits).
	orgLimits atomic.Pointer[orglimits.Limits]
	// holdsClean is the background clean-up of old holds (holds.go).
	holdsClean holdsCleaner
	// byteOrder caches whether the database sorts text byte by byte
	// (byteOrdered): 0 not read yet, 1 yes, 2 no.
	byteOrder atomic.Int32
	// claims are the locks this copy holds (claims.go), made by the first
	// one taken; repoLocks is the lock connection of the advisory locks taken
	// beside them while a copy of an older version may run (dispatch.go).
	claims    atomic.Pointer[claims]
	repoLocks atomic.Pointer[repoLocks]
	// renameSlots limits the older kind of rename lock (locks.go), made by
	// the first one.
	renameSlots atomic.Pointer[chan struct{}]
	// recheckKick is what a save calls once a recheck is queued (OnRechecks).
	recheckKick atomic.Pointer[func()]
}

// serverOrgLimits are the caps per organization from the server's
// .mergepace.yml (UseOrgLimits); nil is the defaults.
var serverOrgLimits atomic.Pointer[orglimits.Limits]

// UseOrgLimits sets the caps per organization every DB counts against
// (org_limits in the server's .mergepace.yml): call it once at start,
// before the server answers. Until then the defaults apply.
func UseOrgLimits(l orglimits.Limits) { serverOrgLimits.Store(&l) }

// SetOrgLimits sets db's own caps per organization, over the server's
// (tests).
func (db *DB) SetOrgLimits(l orglimits.Limits) { db.orgLimits.Store(&l) }

// limits are the caps per organization db counts against.
func (db *DB) limits() orglimits.Limits {
	if db.root != nil {
		if r := db.root(); r != nil {
			return r.limits()
		}
	}
	if l := db.orgLimits.Load(); l != nil {
		return *l
	}
	if l := serverOrgLimits.Load(); l != nil {
		return *l
	}
	return orglimits.Default()
}

// orgLock is the first key of the advisory locks under which one
// organization's keys or launchers are counted and added (the second is
// orgLockKey): one per cap, so adding a key never waits on adding a
// launcher.
const (
	orgKeysLock      int32 = 0x6f726b79 // "orky"
	orgLaunchersLock int32 = 0x6f726c61 // "orla"
)

// orgLockKey is the second key of org's advisory lock: the hash of its
// lower-case name, so Acme and acme share one.
func orgLockKey(org string) int32 {
	h := fnv.New32a()
	h.Write([]byte("mergepace org " + strings.ToLower(org)))
	return int32(h.Sum32())
}

// lockOrgs takes the advisory lock (first) of each organization in orgs,
// in order of their lower-case names, so two transactions taking several
// never wait on each other in a circle.
func lockOrgs(ctx context.Context, tx pgx.Tx, first int32, orgs []string) error {
	keys := make([]string, 0, len(orgs))
	for _, o := range orgs {
		keys = append(keys, strings.ToLower(o))
	}
	sort.Strings(keys)
	for _, k := range slices.Compact(keys) {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, first, orgLockKey(k)); err != nil {
			return err
		}
	}
	return nil
}

// Open connects to url and brings the schema up to date.
func Open(ctx context.Context, url string) (*DB, error) { return openWith(ctx, url, nil) }

// openWith is Open with dial, when not nil, as the way every connection of
// the pool, and of the locks made from its settings, is dialled: a test
// counts the connections a copy holds with it.
func openWith(ctx context.Context, url string, dial pgconn.DialFunc) (*DB, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, errors.New("DATABASE_URL isn't a valid PostgreSQL connection string")
	}
	if dial != nil {
		cfg.ConnConfig.DialFunc = dial
	}
	cfg.MaxConns = maxConns(os.Getenv("MERGEPACE_DB_MAX_CONNS"))
	cfg.MaxConnIdleTime = time.Minute // let a scale-to-zero database sleep
	cfg.MinConns = 0
	cfg.ConnConfig.Tracer = waitTracer{}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	db := &DB{pool: poolRef{p: pool}}
	if err := db.migrate(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("updating the database schema: %w", err)
	}
	return db, nil
}

// maxConns is the pool size from MERGEPACE_DB_MAX_CONNS: 4 when unset or
// not a whole number from 1 to 100.
func maxConns(v string) int32 {
	if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 1 && n <= 100 {
		return int32(n)
	}
	return 4
}

// Close waits for a background clean-up still running (none starts
// after), then lets go of every lock, and closes the lock connection and
// the connection pool.
func (db *DB) Close() {
	db.holdsClean.close()
	if c := db.claims.Load(); c != nil {
		c.stop()
	}
	if l := db.repoLocks.Load(); l != nil {
		l.stop()
	}
	db.pool.Close()
}

// Ping asks the database for an answer now, so a lost connection shows up
// at once (the health check for an outside uptime checker uses it).
func (db *DB) Ping(ctx context.Context) error { return db.pool.Ping(ctx) }

// migrate applies the embedded migrations not applied yet, in order, each in
// its own transaction, holding an advisory lock so two servers can't race.
// A migration whose first line is noTx runs outside a transaction (see
// runNoTx).
//
// The lock is taken by trying again every 200 ms, never with the blocking
// pg_advisory_lock (see migrateFrom). An older copy of the server that still
// uses the blocking call and starts while this one builds an index
// CONCURRENTLY can deadlock with it: PostgreSQL then aborts one of the two,
// which recovers by starting again. When a copy waits for the lock, or a
// statement runs for more than slowMigration, one line is logged, so a slow
// start doesn't look like a hang.
func (db *DB) migrate(ctx context.Context) error {
	return db.migrateFrom(ctx, migrations)
}

// noTx marks a migration that can't run in a transaction, such as one that
// builds an index CONCURRENTLY.
const noTx = "-- mergepace: no transaction"

// slowMigration is how long waiting for the migration lock, or one
// no-transaction statement, may take before a line is logged. A var so
// tests can shorten it.
var slowMigration = 5 * time.Second

func (db *DB) migrateFrom(ctx context.Context, files fs.FS) error {
	conn, err := db.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	const lockID = 0x6d657267 // "merg"
	// Wait for the lock by trying again, not with pg_advisory_lock: a
	// session blocked in that call holds a snapshot, and an index built
	// CONCURRENTLY by the lock's holder waits for every older snapshot, so
	// the two would deadlock.
	waitStart, logged := time.Now(), false
	for {
		var got bool
		if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", lockID).Scan(&got); err != nil {
			return err
		}
		if got {
			break
		}
		if !logged && time.Since(waitStart) > slowMigration {
			logged = true
			slog.Info("updating the database schema: waiting for another copy")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	defer conn.Exec(context.Background(), "SELECT pg_advisory_unlock($1)", lockID) //nolint:errcheck
	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (name text PRIMARY KEY, applied timestamptz NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	names, err := fs.Glob(files, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, name := range names {
		var done bool
		if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE name = $1)", name).Scan(&done); err != nil {
			return err
		}
		if done {
			continue
		}
		sql, err := fs.ReadFile(files, name)
		if err != nil {
			return err
		}
		if first, _, _ := strings.Cut(string(sql), "\n"); strings.TrimSpace(first) == noTx {
			if hasUnsplittable(string(sql)) {
				return fmt.Errorf("%s: no-transaction migrations hold plain statements only (no $ quoting, no E'…' strings); split it or run it in a transaction", name)
			}
			if err := runNoTx(ctx, conn.Conn(), name, string(sql)); err != nil {
				return err
			}
			continue
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, string(sql)); err != nil {
			tx.Rollback(ctx) //nolint:errcheck
			return fmt.Errorf("%s: %w", name, err)
		}
		if _, err := tx.Exec(ctx, "INSERT INTO schema_migrations (name) VALUES ($1)", name); err != nil {
			tx.Rollback(ctx) //nolint:errcheck
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	return nil
}

// runNoTx runs a no-transaction migration one statement at a time, and
// records it only once every statement worked. A failure leaves it
// unrecorded, so the next start runs the whole file again: each statement
// must be safe to repeat (IF EXISTS, IF NOT EXISTS, and an index build that
// may have failed half way is dropped before it is built again).
func runNoTx(ctx context.Context, conn *pgx.Conn, name, sql string) error {
	for _, stmt := range splitSQL(sql) {
		timer := time.AfterFunc(slowMigration, func() {
			msg := "updating the database schema: still running"
			if w := strings.ToUpper(firstWords(stmt)); strings.HasPrefix(w, "CREATE INDEX") || strings.HasPrefix(w, "CREATE UNIQUE INDEX") {
				msg = "updating the database schema: building index"
			}
			slog.Info(msg, "migration", name, "statement", firstWords(stmt))
		})
		_, err := conn.Exec(ctx, stmt)
		timer.Stop()
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	_, err := conn.Exec(ctx, "INSERT INTO schema_migrations (name) VALUES ($1)", name)
	return err
}

// firstWords is the start of a statement, for a log line: no more than 60
// characters on one line.
func firstWords(stmt string) string {
	stmt = strings.Join(strings.Fields(stmt), " ")
	if len(stmt) > 60 {
		stmt = stmt[:60] + "…"
	}
	return stmt
}

// hasUnsplittable reports whether sql holds something splitSQL can't split
// safely: dollar quoting or an E'…' string with backslash escapes, outside
// comments and ordinary quotes. Nested /* */ comments are fine.
func hasUnsplittable(sql string) bool {
	for i := 0; i < len(sql); i++ {
		c := sql[i]
		switch {
		case c == '\'':
			if i > 0 && (sql[i-1] == 'E' || sql[i-1] == 'e') && (i < 2 || !isIdentByte(sql[i-2])) {
				return true
			}
			end := strings.IndexByte(sql[i+1:], '\'')
			for end >= 0 && i+1+end+1 < len(sql) && sql[i+1+end+1] == '\'' { // '' inside a string
				i += end + 2
				end = strings.IndexByte(sql[i+1:], '\'')
			}
			if end < 0 {
				return false
			}
			i += end + 1
		case c == '"':
			end := strings.IndexByte(sql[i+1:], '"')
			if end < 0 {
				return false
			}
			i += end + 1
		case c == '-' && strings.HasPrefix(sql[i:], "--"):
			end := strings.IndexByte(sql[i:], '\n')
			if end < 0 {
				return false
			}
			i += end
		case c == '/' && strings.HasPrefix(sql[i:], "/*"):
			i += commentLen(sql[i:]) - 1
		case c == '$':
			return true
		}
	}
	return false
}

func isIdentByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

// commentLen is the length of the /* */ comment at the start of s, nested
// comments included (PostgreSQL nests them); all of s when unclosed.
func commentLen(s string) int {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch {
		case strings.HasPrefix(s[i:], "/*"):
			depth++
			i++
		case strings.HasPrefix(s[i:], "*/"):
			depth--
			i++
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(s)
}

// splitSQL splits a migration into statements at each semicolon outside
// quotes and comments, dropping comment-only parts. It knows '…' and "…"
// quotes and -- and (nested) /* */ comments, not dollar quoting or E'…'
// strings: no-transaction migrations hold plain statements only, which
// hasUnsplittable checks before they run.
func splitSQL(sql string) []string {
	var out []string
	var cur strings.Builder
	flush := func() {
		if stmt := strings.TrimSpace(cur.String()); stmt != "" && !onlyComments(stmt) {
			out = append(out, stmt)
		}
		cur.Reset()
	}
	for i := 0; i < len(sql); i++ {
		c := sql[i]
		switch {
		case c == '\'' || c == '"':
			end := strings.IndexByte(sql[i+1:], c)
			if end < 0 { // not closed: the rest is the string
				cur.WriteString(sql[i:])
				i = len(sql)
				break
			}
			cur.WriteString(sql[i : i+end+2])
			i += end + 1
		case c == '-' && strings.HasPrefix(sql[i:], "--"):
			end := strings.IndexByte(sql[i:], '\n')
			if end < 0 {
				end = len(sql) - i
			}
			cur.WriteString(sql[i : i+end])
			i += end - 1
		case c == '/' && strings.HasPrefix(sql[i:], "/*"):
			n := commentLen(sql[i:])
			cur.WriteString(sql[i : i+n])
			i += n - 1
		case c == ';':
			flush()
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	return out
}

// onlyComments reports whether stmt holds nothing but -- and /* */ comments.
func onlyComments(stmt string) bool {
	for i := 0; i < len(stmt); {
		switch {
		case stmt[i] == ' ' || stmt[i] == '\t' || stmt[i] == '\n' || stmt[i] == '\r':
			i++
		case strings.HasPrefix(stmt[i:], "--"):
			end := strings.IndexByte(stmt[i:], '\n')
			if end < 0 {
				return true
			}
			i += end
		case strings.HasPrefix(stmt[i:], "/*"):
			i += commentLen(stmt[i:])
		default:
			return false
		}
	}
	return true
}

// ---- Replays -------------------------------------------------------------

// Replay is a finished replay as saved.
type Replay struct {
	ID      string
	Repo    string
	Days    int
	Started time.Time
	Error   string
	Report  json.RawMessage // nil when it failed
}

// SaveReplays stores finished replays (inserting new ones, leaving saved
// ones as they are) and keeps only the newest keep per repository.
func (db *DB) SaveReplays(ctx context.Context, list []Replay, keep int) error {
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		repos := map[string]bool{}
		for _, r := range list {
			var report any
			if len(r.Report) > 0 {
				report = r.Report
			}
			if _, err := tx.Exec(ctx, `INSERT INTO replays (id, repo, days, started, error, report) VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (id) DO NOTHING`,
				r.ID, r.Repo, r.Days, r.Started, r.Error, report); err != nil {
				return err
			}
			repos[strings.ToLower(r.Repo)] = true
		}
		for repo := range repos {
			if _, err := tx.Exec(ctx, `DELETE FROM replays WHERE lower(repo) = $1 AND id NOT IN
				(SELECT id FROM replays WHERE lower(repo) = $1 ORDER BY started DESC LIMIT $2)`, repo, keep); err != nil {
				return err
			}
		}
		return nil
	})
}

// LoadReplays returns the newest finished replays, newest first.
func (db *DB) LoadReplays(ctx context.Context, limit int) ([]Replay, error) {
	rows, err := db.pool.Query(ctx, `SELECT id, repo, days, started, error, report FROM replays ORDER BY started DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Replay, error) {
		var r Replay
		var report []byte
		err := row.Scan(&r.ID, &r.Repo, &r.Days, &r.Started, &r.Error, &report)
		r.Report = report
		return r, err
	})
}

// ---- Settings ------------------------------------------------------------

// LoadSettings returns every repository's saved settings, and the names of
// rows it couldn't read (skipped, so one bad row can't stop the rest).
// Each row is read as LoadSettingsRows and SettingsRow read it
// (readSettingsRow): a row a newer version saved, or one that doesn't
// pass Validate, counts as unreadable, and the columns' gone ID is applied.
func (db *DB) LoadSettings(ctx context.Context) (list []settings.Settings, bad []string, err error) {
	rows, err := db.pool.Query(ctx, `SELECT repo, settings, host, repo_id FROM repo_settings ORDER BY repo`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var repo, host, id string
		var b []byte
		if err := rows.Scan(&repo, &b, &host, &id); err != nil {
			return nil, nil, err
		}
		st, ok := readSettingsRow(repo, b, host, id)
		if !ok {
			bad = append(bad, repo)
			continue
		}
		list = append(list, st)
	}
	return list, bad, rows.Err()
}

// SaveSettings replaces the saved settings with list, in one transaction.
//
// Repository IDs recorded in the database (by FillRepoIDs or RenameRepo,
// which write only the database) are kept when list doesn't have them
// yet. The table is locked first, so a fill or rename can't commit between
// reading the recorded IDs and writing. Settings in list without an ID
// get, in this order:
//   - when their name's row has an ID: that ID, or gone
//     (settings.RepoIDGone) when the row is gone, or when its settings
//     are in list under another name and these differ (these are then
//     another repository's, left at the name a renamed one took). Two
//     repositories may hold the same settings, so the name comes first;
//   - otherwise the ID of a row holding the same settings (equal but for
//     name and ID), under any name: a list that hasn't seen a rename
//     keeps the renamed repository's settings under its old name, still
//     by its ID;
//   - otherwise none, for FillRepoIDs.
//
// When two settings have one ID, the most recently updated keeps it (then
// the first name in order), as settings.Store chooses, and the others are
// marked gone: never used and never filled in again.
func (db *DB) SaveSettings(ctx context.Context, list []settings.Settings) error {
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `LOCK TABLE repo_settings IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT repo, host, repo_id, settings FROM repo_settings`)
		if err != nil {
			return err
		}
		type recorded struct {
			repo, host, id string
			body           string // the settings, name and ID left out (sameSettings)
		}
		byName := map[string]recorded{}
		var withID []recorded
		for rows.Next() {
			var r recorded
			var b []byte
			if err := rows.Scan(&r.repo, &r.host, &r.id, &b); err != nil {
				rows.Close()
				return err
			}
			var st settings.Settings
			if json.Unmarshal(b, &st) == nil {
				r.body = settingsBody(st)
			}
			r.repo = strings.ToLower(r.repo)
			byName[r.repo] = r
			if r.id != "" && r.id != settings.RepoIDGone {
				withID = append(withID, r)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		// Rows with an ID whose settings list holds, maybe under another
		// name (it hasn't seen a rename yet): those settings get the ID.
		byBody := map[string]recorded{}
		for _, r := range withID {
			if _, dup := byBody[r.body]; !dup && r.body != "" {
				byBody[r.body] = r
			}
		}
		// A name whose row has an ID is matched by its name; only the
		// others are matched by their settings, which two repositories may
		// share.
		byOwnName := func(k string) (recorded, bool) {
			r, ok := byName[k]
			return r, ok && r.id != ""
		}
		matched := map[string]bool{} // rows whose settings list has under another name
		for _, st := range list {
			k := strings.ToLower(st.Repo)
			if _, own := byOwnName(k); own || st.RepoID != "" {
				continue
			}
			if r, ok := byBody[settingsBody(st)]; ok && r.repo != k {
				matched[r.repo] = true
			}
		}
		out := make([]settings.Settings, 0, len(list))
		for _, st := range list {
			if st.RepoID == "" {
				k := strings.ToLower(st.Repo)
				r, ok := byOwnName(k)
				if !ok {
					if r, ok = byBody[settingsBody(st)]; !ok {
						r, ok = byName[k]
					}
				}
				switch {
				case !ok || r.id == "":
				case r.id == settings.RepoIDGone || (r.repo == k && matched[k] && r.body != settingsBody(st)):
					// Gone, or these are other settings under the name a
					// renamed repository's row now has.
					st.Host, st.RepoID = r.host, settings.RepoIDGone
				default:
					st.Host, st.RepoID = r.host, r.id
				}
			}
			out = append(out, st)
		}
		// One repository has one row: the most recently updated keeps the
		// ID (then the first name), as settings.Store chooses.
		winner := map[string]int{}
		for i, st := range out {
			if st.RepoID == "" || st.RepoID == settings.RepoIDGone {
				continue
			}
			ik := st.Host + " " + st.RepoID
			j, ok := winner[ik]
			if !ok {
				winner[ik] = i
				continue
			}
			o := out[j]
			if st.UpdatedAt.After(o.UpdatedAt) || (st.UpdatedAt.Equal(o.UpdatedAt) && strings.ToLower(st.Repo) < strings.ToLower(o.Repo)) {
				winner[ik] = i
			}
		}
		for i := range out {
			st := &out[i]
			if st.RepoID == "" || st.RepoID == settings.RepoIDGone {
				continue
			}
			if w, ok := winner[st.Host+" "+st.RepoID]; !ok || w != i {
				// A second name with the ID: saved as gone, so it isn't
				// used (fail closed) and never filled in again.
				st.RepoID = settings.RepoIDGone
			}
		}
		if _, err := tx.Exec(ctx, "DELETE FROM repo_settings"); err != nil {
			return err
		}
		for _, st := range out {
			b, err := json.Marshal(st)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO repo_settings (repo, settings, updated_at, host, repo_id) VALUES ($1,$2,$3,$4,$5)
				ON CONFLICT (repo) DO UPDATE SET settings = EXCLUDED.settings, updated_at = EXCLUDED.updated_at,
					host = EXCLUDED.host, repo_id = EXCLUDED.repo_id`,
				strings.ToLower(st.Repo), b, st.UpdatedAt, st.Host, st.RepoID); err != nil {
				return err
			}
		}
		return bumpSettingsChanges(ctx, tx)
	})
}

// ---- Events --------------------------------------------------------------

// KeepEvents is how long events are kept unless the server's
// retention.raw_days says otherwise (config.DefaultRawDays: 400 days).
const KeepEvents = 400 * 24 * time.Hour

// AddEvents appends events. Old ones are deleted apart, once a day
// (CleanupRaw), not on every write: each server copy writes every few
// seconds. now is unused, kept so callers need not change.
//
// Each row keeps whether its agent is a person's login (by_person, from
// events.ByPerson), so "Delete my account" finds it (#2592), and that
// person's account ID (account_id, #2335; 0 when not known), saved as is
// so the event read back compares equal to the one in memory.
func (db *DB) AddEvents(ctx context.Context, list []events.Event, now time.Time) error {
	rows := make([][]any, len(list))
	for i, e := range list {
		rows[i] = []any{e.At, e.Repo, e.Kind, e.Agent, e.Task, e.PR, e.Detail, e.MakerID, e.Maker, e.Holder, e.Launcher, eventPaths(e), eventByPerson(e.Kind), e.AccountID, eventTitle(e), eventProgram(e), eventLink(e)}
	}
	_, err := db.pool.CopyFrom(ctx, pgx.Identifier{"events"}, []string{"at", "repo", "kind", "agent", "task", "pr", "detail", "maker_id", "maker", "holder", "launcher_id", "paths", "by_person", "account_id", "title", "program", "link"}, pgx.CopyFromRows(rows))
	return err
}

// eventProgram is the program saved with e (#1800): a claim's, cut by
// agentname.Program (outside text); none for the other kinds.
func eventProgram(e events.Event) string {
	if e.Kind != events.ClaimGranted {
		return ""
	}
	return agentname.Program(e.Program)
}

// eventTitle is the title saved with e: a merged pull request's (#723), as
// the delivery gave it, or the first line of a review's text (#1948), cut
// to events.TitleMax characters; none for the other kinds. Outside text:
// saved and shown as text, never acted on.
func eventTitle(e events.Event) string {
	if e.Kind != events.PRMerged && e.Kind != events.Review {
		return ""
	}
	if r := []rune(e.Title); len(r) > events.TitleMax {
		return string(r[:events.TitleMax-1]) + "…"
	}
	return e.Title
}

// eventLink is the link saved with e (#1948): a review's, when it fits
// events.LinkMax; none for the other kinds. Outside text: shown as a link,
// never acted on.
func eventLink(e events.Event) string {
	if e.Kind != events.Review || len(e.Link) > events.LinkMax {
		return ""
	}
	return e.Link
}

// eventByPerson is events.ByPerson: a var only so a test can add a kind,
// as a new one would be added there.
var eventByPerson = events.ByPerson

// eventPaths is the paths saved with e (#1634): a claim's
// (events.ClaimPaths, so one with none known saves events.AllPaths, every
// file), or the files added to one (claim_paths_added, #2749), none for the
// other kinds.
func eventPaths(e events.Event) []string {
	if e.Kind != events.ClaimGranted && e.Kind != events.ClaimPathsAdded {
		return []string{}
	}
	return events.ClaimPaths(e.Paths.List()).List()
}

// DeleteOldEvents deletes events older than keep, in batches of
// RawBatch, and reports how many. The audit log's (events.AuditKinds) stay
// at least AuditEventsKeep, even when keep (retention.raw_days) is shorter:
// the trust design keeps them longer than other events (section 6).
func (db *DB) DeleteOldEvents(ctx context.Context, now time.Time, keep time.Duration) (int64, error) {
	if keep >= AuditEventsKeep {
		return db.deleteBatched(ctx, "events", "at < $1", now.Add(-keep))
	}
	n, err := db.deleteBatchedArgs(ctx, "events", "at < $1 AND NOT (kind = ANY($2))", now.Add(-keep), events.AuditKinds())
	if err != nil {
		return n, err
	}
	audit, err := db.deleteBatched(ctx, "events", "at < $1", now.Add(-AuditEventsKeep))
	return n + audit, err
}

// RecentEvents returns each repository's newest events (at most perRepo,
// from the last 30 days, total at most limit), newest first. The stats-only
// kinds are left out, so many of them never crowd out the rest.
func (db *DB) RecentEvents(ctx context.Context, perRepo, limit int, now time.Time) ([]events.Event, error) {
	rows, err := db.pool.Query(ctx, `SELECT at, repo, kind, agent, task, pr, detail, maker_id, maker, holder, launcher_id, account_id, title, program, link FROM (
		SELECT *, row_number() OVER (PARTITION BY lower(repo) ORDER BY at DESC, id DESC) AS n
		FROM events WHERE at > $3 AND NOT (kind = ANY($4))) e
		WHERE n <= $1 ORDER BY at DESC, id DESC LIMIT $2`, perRepo, limit, now.Add(-30*24*time.Hour), events.StatsOnly())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanEvent)
}

// KeptLongerEvents returns each repository's newest events of the kinds the
// event log keeps longer (events.KeptLongerKinds: review hand-outs and the
// verdicts that end them, and the CI hold's events), from the last day,
// newest first. RecentEvents' cap counts every kind, so in a busy repository
// it can leave these out; they are read on their own.
//
// The cap is perRepo per repository for the hand-out kinds, and perRepo
// for each of the CI hold's kinds and for task_closed on their own
// (ownCapKinds), so many hand-outs and verdicts in a day never push out a
// hold that began hours ago (#884) or a docs task closed as needing no
// docs. task_closed events are read from the last events.KeepClosedFor,
// as long as the log keeps them; server_version_changed is read however
// old (the log keeps the newest, so a restart can tell its version was
// already counted, #2972). The total, at most limit, keeps those
// kinds' events first (they are few), then the newest of the rest.
func (db *DB) KeptLongerEvents(ctx context.Context, perRepo, limit int, now time.Time) ([]events.Event, error) {
	rows, err := db.pool.Query(ctx, `SELECT at, repo, kind, agent, task, pr, detail, maker_id, maker, holder, launcher_id, account_id, title, program, link FROM (
		SELECT * FROM (
			SELECT *, row_number() OVER (
				PARTITION BY lower(repo), CASE WHEN kind = ANY($5) THEN kind ELSE '' END
				ORDER BY at DESC, id DESC) AS n
			FROM events WHERE kind = ANY($4) AND (at > $3 OR kind = $6 AND at > $7 OR kind = $8 OR kind = $9 AND at > $10)) e
		WHERE n <= $1 ORDER BY kind = ANY($5) DESC, at DESC, id DESC LIMIT $2) k
		ORDER BY at DESC, id DESC`, perRepo, limit, now.Add(-24*time.Hour), events.KeptLongerKinds(), ownCapKinds,
		events.TaskClosed, now.Add(-events.KeepClosedFor), events.ServerVersionChanged,
		events.HandoffPROpened, now.Add(-events.KeepHandoffFor))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanEvent)
}

// Events is the events.Backend on db (#919): each repository's events as
// every server copy wrote them, for the event log's Recent and KeptLonger.
func (db *DB) Events() *EventRows { return &EventRows{db: db} }

// EventRows reads one repository's events from the events table.
type EventRows struct{ db *DB }

var _ events.Backend = (*EventRows)(nil)

func scanEvent(row pgx.CollectableRow) (events.Event, error) {
	var e events.Event
	into := []any{&e.At, &e.Repo, &e.Kind, &e.Agent, &e.Task, &e.PR, &e.Detail, &e.MakerID, &e.Maker, &e.Holder, &e.Launcher, &e.AccountID, &e.Title, &e.Program, &e.Link}
	err := row.Scan(into...)
	e.At = e.At.UTC()
	return e, err
}

// Recent returns up to n of repo's newest events from the last 30 days,
// newest first, stats-only kinds left out (as RecentEvents, for one
// repository). It reads the events_repo_at index.
func (r *EventRows) Recent(ctx context.Context, repo string, n int, now time.Time) ([]events.Event, error) {
	rows, err := r.db.pool.Query(ctx, `SELECT at, repo, kind, agent, task, pr, detail, maker_id, maker, holder, launcher_id, account_id, title, program, link FROM events
		WHERE lower(repo) = lower($1) AND at > $3 AND NOT (kind = ANY($4))
		ORDER BY at DESC, id DESC LIMIT $2`, repo, n, now.Add(-30*24*time.Hour), events.StatsOnly())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanEvent)
}

// KeptLonger returns repo's events of the kinds kept longer, newest first,
// with the caps and ages KeptLongerEvents reads them with at start, for one
// repository; the event log trims them as it trims its own.
//
// Merge decisions wait for this read, so its cost must not grow with how
// many events a repository has: it reads the events_audit index (lower(repo),
// kind, at DESC, id DESC), one short read of at most the cap per kind, and
// ranks only those.
func (r *EventRows) KeptLonger(ctx context.Context, repo string, now time.Time) ([]events.Event, error) {
	kinds := events.KeptLongerKinds()
	since := make([]time.Time, len(kinds))
	for i, kind := range kinds {
		since[i] = keptLongerSince(kind, now)
	}
	rows, err := r.db.pool.Query(ctx, `SELECT at, repo, kind, agent, task, pr, detail, maker_id, maker, holder, launcher_id, account_id, title, program, link FROM (
		SELECT e.*, row_number() OVER (
			PARTITION BY CASE WHEN e.kind = ANY($4) THEN e.kind ELSE '' END
			ORDER BY e.at DESC, e.id DESC) AS n
		FROM unnest($2::text[], $3::timestamptz[]) AS k(kind, since)
		CROSS JOIN LATERAL (
			SELECT id, at, repo, kind, agent, task, pr, detail, maker_id, maker, holder, launcher_id, account_id, title, program, link FROM events
			WHERE lower(repo) = lower($1) AND kind = k.kind AND at > k.since
			ORDER BY at DESC, id DESC LIMIT $5) e) r
		WHERE n <= $5 ORDER BY at DESC, id DESC`, repo, kinds, since, ownCapKinds, events.KeepLongerMost+events.KeepCIHoldMost)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanEvent)
}

// keptLongerSince is how far back KeptLonger reads one kind: a day, or as
// long as the event log keeps it when that is longer.
func keptLongerSince(kind string, now time.Time) time.Time {
	switch kind {
	case events.TaskClosed:
		return now.Add(-events.KeepClosedFor)
	case events.HandoffPROpened:
		return now.Add(-events.KeepHandoffFor)
	case events.ServerVersionChanged:
		return time.Unix(0, 0) // the newest, however old
	default:
		return now.Add(-24 * time.Hour)
	}
}

// ownCapKinds are the kinds among events.KeptLongerKinds each capped on
// its own in KeptLongerEvents: the CI hold's (the events package's own
// ciHoldKinds), task_closed and a hand-off's pull request opened (kept for
// events.KeepHandoffFor, #220), which the log keeps apart from the others
// too.
var ownCapKinds = []string{events.CIHoldStarted, events.CIHoldEnded, events.CIHoldCleared, events.CIFixed, events.TaskClosed, events.ServerVersionChanged, events.HandoffPROpened}

// ---- Approvals -----------------------------------------------------------

// AddApprovals stores approvals with their token binding and deletes ones
// older than approvals.Keep. An already stored row is left as it is,
// except one that doesn't count (an unbound bare name saved before
// approvals were bound to a token): a bound approval under exactly its
// name takes its place, as approvals.Store does in memory.
func (db *DB) AddApprovals(ctx context.Context, list []approvals.Approval, now time.Time) error {
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		for _, a := range list {
			// The stored row has a's agent, so it doesn't count exactly
			// when it is unbound and that name alone doesn't count.
			conflict := `DO NOTHING`
			if a.Bound() && !(approvals.Approval{Agent: a.Agent}).Counts() {
				conflict = `(repo, pr, sha, agent, kind) DO UPDATE SET at = EXCLUDED.at, token_nonce = EXCLUDED.token_nonce, maker_id = EXCLUDED.maker_id, setup_group = EXCLUDED.setup_group, base = EXCLUDED.base, rules_version = EXCLUDED.rules_version, principles = EXCLUDED.principles WHERE approvals.token_nonce = ''`
			}
			answers, err := answersJSON(a.Principles)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO approvals (`+approvalColumns+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) ON CONFLICT `+conflict,
				strings.ToLower(a.Repo), a.PR, a.SHA, a.Agent, a.At, a.TokenNonce, a.MakerID, a.Group, a.Base, a.RulesVersion, answers, a.Kind); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, "DELETE FROM approvals WHERE at < $1", now.Add(-approvals.Keep))
		return err
	})
}

// LoadApprovals returns the approvals newer than approvals.Keep.
func (db *DB) LoadApprovals(ctx context.Context, now time.Time) ([]approvals.Approval, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+approvalColumns+` FROM approvals WHERE at >= $1 LIMIT 50000`, now.Add(-approvals.Keep))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanApproval)
}

// Approvals is the approvals.Backend on db (#919): every approval is
// written before the API answers, and every server copy counts it.
func (db *DB) Approvals() *ApprovalRows { return &ApprovalRows{db: db} }

// ApprovalRows keeps approvals in the approvals table, shared by every
// server copy.
type ApprovalRows struct{ db *DB }

var _ approvals.Backend = (*ApprovalRows)(nil)

// approvalColumns are the approvals columns as scanApproval reads them.
// base is "" for an approval saved before bases were recorded (#1631);
// principles is the reviewer's principle answers (#3723), [] when none;
// kind is the kind of reviewer it was given as (#1234), ” for the general one.
const approvalColumns = `repo, pr, sha, agent, at, token_nonce, maker_id, setup_group, base, rules_version, principles, kind`

func scanApproval(row pgx.CollectableRow) (approvals.Approval, error) {
	var a approvals.Approval
	var answers []byte
	if err := row.Scan(&a.Repo, &a.PR, &a.SHA, &a.Agent, &a.At, &a.TokenNonce, &a.MakerID, &a.Group, &a.Base, &a.RulesVersion, &answers, &a.Kind); err != nil {
		return a, err
	}
	a.At = a.At.UTC()
	var err error
	a.Principles, err = readAnswers(answers)
	return a, err
}

// answersJSON is an approval's principle answers as the principles column
// keeps them: [] when there are none.
func answersJSON(list []approvals.Answer) ([]byte, error) {
	if len(list) == 0 {
		return []byte("[]"), nil
	}
	return json.Marshal(list)
}

// readAnswers reads the principles column back. One that can't be read is
// an error, so the approvals read with it count none (fail closed) rather
// than counting answers nobody can see.
func readAnswers(b []byte) ([]approvals.Answer, error) {
	var list []approvals.Answer
	if len(b) == 0 {
		return nil, nil
	}
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("an approval's principle answers can't be read: %w", err)
	}
	if len(list) == 0 {
		return nil, nil
	}
	return list, nil
}

// Add records a as approvals.Decide says, over the approvals of its pull
// request's commit (younger than approvals.Keep), in one transaction under
// a lock on the pull request: two copies adding at once decide one after
// the other, so the same name through two keys is refused on either.
func (r *ApprovalRows) Add(ctx context.Context, a approvals.Approval) (earlier approvals.Approval, clash bool, err error) {
	repo := strings.ToLower(a.Repo)
	err = pgx.BeginFunc(ctx, r.db.pool, func(tx pgx.Tx) error {
		earlier, clash = approvals.Approval{}, false
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
			"approvals:"+repo+"#"+strconv.Itoa(a.PR)); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+approvalColumns+` FROM approvals WHERE repo = $1 AND pr = $2 AND sha = $3 AND at >= $4 ORDER BY at, agent`,
			repo, a.PR, a.SHA, time.Now().Add(-approvals.Keep))
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, scanApproval)
		if err != nil {
			return err
		}
		act, _, e, c := approvals.Decide(list, a)
		earlier, clash = e, c
		if act == approvals.Skip {
			return nil
		}
		// Insert or Replace: a row under exactly a's text is either the one
		// Decide replaces or one older than approvals.Keep; a takes its place.
		answers, err := answersJSON(a.Principles)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO approvals (`+approvalColumns+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
			ON CONFLICT (repo, pr, sha, agent, kind) DO UPDATE SET at = EXCLUDED.at, token_nonce = EXCLUDED.token_nonce,
				maker_id = EXCLUDED.maker_id, setup_group = EXCLUDED.setup_group, base = EXCLUDED.base, rules_version = EXCLUDED.rules_version,
				principles = EXCLUDED.principles`,
			repo, a.PR, a.SHA, a.Agent, a.At, a.TokenNonce, a.MakerID, a.Group, a.Base, a.RulesVersion, answers, a.Kind)
		return err
	})
	if err != nil {
		return approvals.Approval{}, false, err
	}
	return earlier, clash, nil
}

// For returns the approvals of a pull request's commit sha younger than
// approvals.Keep, oldest first.
func (r *ApprovalRows) For(ctx context.Context, repo string, pr int, sha string) ([]approvals.Approval, error) {
	rows, err := r.db.pool.Query(ctx, `SELECT `+approvalColumns+` FROM approvals WHERE repo = lower($1) AND pr = $2 AND sha = $3 AND at >= $4 ORDER BY at, agent LIMIT 1000`,
		repo, pr, sha, time.Now().Add(-approvals.Keep))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanApproval)
}

// DeleteOldApprovals deletes approvals older than approvals.Keep.
func (db *DB) DeleteOldApprovals(ctx context.Context, now time.Time) (int64, error) {
	tag, err := db.pool.Exec(ctx, "DELETE FROM approvals WHERE at < $1", now.Add(-approvals.Keep))
	return tag.RowsAffected(), err
}

// ---- Access keys ---------------------------------------------------------

// tokenColumns are agent_tokens' columns as scanToken reads them.
const tokenColumns = `nonce, repo, made_by, issued, expires, cancelled, cancelled_by, owned, lost_admin, kind, role, repos, parent, maker_id, host, repo_id, repo_ids, cancelled_by_id, setup_group, name, shown, last_used`

func scanToken(row pgx.CollectableRow) (agenttoken.Issued, error) {
	var t agenttoken.Issued
	var cancelled, lost, used *time.Time
	err := row.Scan(&t.Nonce, &t.Repo, &t.By, &t.Issued, &t.Expires, &cancelled, &t.CancelledBy, &t.Owned, &lost, &t.Kind, &t.Role, &t.Repos, &t.Parent, &t.MakerID, &t.Host, &t.RepoID, &t.RepoIDs, &t.CancelledByID, &t.Group,
		&t.Name, &t.Shown, &used)
	t.Issued, t.Expires = t.Issued.UTC(), t.Expires.UTC()
	if len(t.Repos) == 0 {
		t.Repos = nil
	}
	if len(t.RepoIDs) == 0 {
		t.RepoIDs = nil
	}
	if cancelled != nil {
		t.Cancelled = cancelled.UTC()
	}
	if lost != nil {
		t.LostAdmin = lost.UTC()
	}
	if used != nil {
		t.LastUsed = used.UTC()
	}
	return t, err
}

// tokenName is t's name as saved: agenttoken.DefaultName when it has none.
func tokenName(t agenttoken.Issued) string {
	if t.Name == "" {
		return agenttoken.DefaultName
	}
	return t.Name
}

// LoadTokens returns the access keys made that haven't expired, cancelled
// ones included.
func (db *DB) LoadTokens(ctx context.Context, now time.Time) ([]agenttoken.Issued, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+tokenColumns+` FROM agent_tokens WHERE expires > $1`, now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanToken)
}

// Keys is the database as the agent keys' backend (agenttoken.Backend):
// every server copy makes, cancels and checks keys in the same rows, so a
// key cancelled on one copy is refused on every copy at its next check
// (#917).
type Keys struct{ db *DB }

// Keys returns db as the agent keys' backend.
func (db *DB) Keys() *Keys { return &Keys{db: db} }

var _ agenttoken.Backend = (*Keys)(nil)

// keysLock is the first key of the agent key limits' advisory locks (the
// second is the hash of the limit key, agenttoken.LimitKey).
const keysLock int32 = 0x6b657973 // "keys"

// tokenLimitKey is agenttoken.LimitKey in SQL; the agent_tokens_limit
// index is on it, so it must stay the same text as there.
const tokenLimitKey = `(CASE
    WHEN kind = 'worker' AND cardinality(repos) > 0 THEN lower(repos[1])
    WHEN kind = 'start' THEN 'start:' || lower(repo)
    ELSE lower(repo) END)`

// Insert adds t unless its nonce is there already, counting the limits
// over every copy's keys under the lock of t's limit key, in one
// transaction. Two keys of different limit keys made at the same moment
// on a full server can both pass the server-wide count (MaxHeld is a
// guard against filling the database, not an exact cap).
func (k *Keys) Insert(ctx context.Context, t agenttoken.Issued, now time.Time) error {
	key := agenttoken.LimitKey(t)
	return pgx.BeginFunc(ctx, k.db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, keysLock, repoLockKey(key)); err != nil {
			return err
		}
		var have bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_tokens WHERE nonce = $1)`, t.Nonce).Scan(&have); err != nil {
			return err
		}
		if have {
			return nil
		}
		if t.Kind == agenttoken.KindStart {
			var live, recent int
			if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE cancelled IS NULL), count(*) FROM agent_tokens
				WHERE `+tokenLimitKey+` = $1 AND expires > $2 AND parent = $3`, key, now, t.Parent).Scan(&live, &recent); err != nil {
				return err
			}
			if agenttoken.TooManyStarts(live, recent, t.Parent) {
				return agenttoken.ErrTooManyStarts
			}
		} else {
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM agent_tokens WHERE `+tokenLimitKey+` = $1 AND expires > $2`, key, now).Scan(&n); err != nil {
				return err
			}
			if n >= agenttoken.MaxPerRepo {
				return agenttoken.ErrRepoFull
			}
		}
		// The server-wide cap: whether a MaxHeld-th key that hasn't expired
		// exists, read on the expires index and stopping there, so a key
		// made never counts the whole table.
		var full bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_tokens WHERE expires > $1 ORDER BY expires OFFSET $2)`,
			now, agenttoken.MaxHeld-1).Scan(&full); err != nil {
			return err
		}
		if full {
			return agenttoken.ErrServerFull
		}
		if err := k.checkOrgKeys(ctx, tx, t, now); err != nil {
			return err
		}
		var cancelled, lost *time.Time
		if !t.Cancelled.IsZero() {
			cancelled = &t.Cancelled
		}
		if !t.LostAdmin.IsZero() {
			lost = &t.LostAdmin
		}
		_, err := tx.Exec(ctx, `INSERT INTO agent_tokens (`+tokenColumns+`, changed)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22, clock_timestamp())
			ON CONFLICT (nonce) DO NOTHING`,
			t.Nonce, t.Repo, t.By, t.Issued, t.Expires, cancelled, t.CancelledBy, t.Owned, lost, t.Kind, t.Role, repos(t.Repos), t.Parent, t.MakerID,
			t.Host, t.RepoID, repos(t.RepoIDs), t.CancelledByID, t.Group, tokenName(t), t.Shown, nullTime(t.LastUsed))
		return err
	})
}

// countsForOrg reports whether t counts against its organizations' cap on
// agent keys: worker and agent (access) keys that aren't cancelled. Start
// keys end with their run and aren't counted.
func countsForOrg(t agenttoken.Issued) bool {
	return (t.Kind == "" || t.Kind == agenttoken.KindWorker) && t.Cancelled.IsZero()
}

// keyOrgs are the organizations t is for, as written (each once, without
// case): its repository's owner, and for a worker key each of its
// repositories' owners.
func keyOrgs(t agenttoken.Issued) []string {
	var out []string
	add := func(repo string) {
		org := orglimits.OrgOf(repo)
		if org == "" {
			return
		}
		for _, o := range out {
			if strings.EqualFold(o, org) {
				return
			}
		}
		out = append(out, org)
	}
	add(t.Repo)
	for _, r := range t.Repos {
		add(r)
	}
	return out
}

// orgKeysCount counts the keys counted against org's cap (countsForOrg)
// that haven't expired at $2; org is $1, lower-case. Both branches take
// the same kinds as countsForOrg, and the second the organizations of a
// key's repos as keyOrgs does, whatever its kind: only worker keys are
// made with repos today, but a key keyOrgs counts in an organization is
// counted there too.
const orgKeysCount = `SELECT count(*) FROM (
	SELECT nonce FROM agent_tokens
		WHERE lower(split_part(repo, '/', 1)) = $1 AND kind IN ('', 'worker') AND cancelled IS NULL AND expires > $2
	UNION
	SELECT nonce FROM agent_tokens
		WHERE kind IN ('', 'worker') AND cancelled IS NULL AND expires > $2 AND cardinality(repos) > 0
		AND EXISTS (SELECT 1 FROM unnest(repos) AS r WHERE lower(split_part(r, '/', 1)) = $1)
) k`

// checkOrgKeys refuses t (*orglimits.FullError) when one of its
// organizations already has its cap of agent keys, counted over every
// copy's keys under each organization's lock, in tx: two copies can't
// both add the last one. A worker key for repositories in several
// organizations counts once in each.
func (k *Keys) checkOrgKeys(ctx context.Context, tx pgx.Tx, t agenttoken.Issued, now time.Time) error {
	if !countsForOrg(t) {
		return nil
	}
	orgs := keyOrgs(t)
	if err := lockOrgs(ctx, tx, orgKeysLock, orgs); err != nil {
		return err
	}
	limits := k.db.limits()
	for _, org := range orgs {
		var n int
		if err := tx.QueryRow(ctx, orgKeysCount, strings.ToLower(org), now).Scan(&n); err != nil {
			return err
		}
		if c := limits.Cap(org, orglimits.Keys); n >= c {
			return &orglimits.FullError{Org: org, Kind: orglimits.Keys, Cap: c}
		}
	}
	return nil
}

// maxKeysRead bounds Keys' nonces.
const maxKeysRead = 100

// Keys reads the keys with these nonces (at most maxKeysRead), expired or
// not.
func (k *Keys) Keys(ctx context.Context, nonces []string) ([]agenttoken.Issued, error) {
	if len(nonces) > maxKeysRead {
		return nil, fmt.Errorf("at most %d keys at once, not %d", maxKeysRead, len(nonces))
	}
	rows, err := k.db.pool.Query(ctx, `SELECT `+tokenColumns+` FROM agent_tokens WHERE nonce = ANY($1)`, nonces)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanToken)
}

// Changed reads the keys not expired at now that changed after since (all
// of them for a zero since), and the database's clock read just before.
func (k *Keys) Changed(ctx context.Context, since, now time.Time) ([]agenttoken.Issued, time.Time, error) {
	var clock time.Time
	if err := k.db.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&clock); err != nil {
		return nil, time.Time{}, err
	}
	rows, err := k.db.pool.Query(ctx, `SELECT `+tokenColumns+` FROM agent_tokens WHERE expires > $1 AND ($2::timestamptz IS NULL OR changed > $2)
		LIMIT $3`, now, nullTime(since), agenttoken.MaxHeld)
	if err != nil {
		return nil, time.Time{}, err
	}
	list, err := pgx.CollectRows(rows, scanToken)
	return list, clock.UTC(), err
}

// Cancel cancels the key with nonce unless it is cancelled already, and
// returns it.
func (k *Keys) Cancel(ctx context.Context, nonce, by string, byID int64, at time.Time) (agenttoken.Issued, bool, error) {
	if _, err := k.db.pool.Exec(ctx, `UPDATE agent_tokens SET cancelled = $2, cancelled_by = $3, cancelled_by_id = $4, changed = clock_timestamp()
		WHERE nonce = $1 AND cancelled IS NULL`, nonce, at, by, byID); err != nil {
		return agenttoken.Issued{}, false, err
	}
	list, err := k.Keys(ctx, []string{nonce})
	if err != nil || len(list) == 0 {
		return agenttoken.Issued{}, false, err
	}
	return list[0], true, nil
}

// CancelParent cancels the start keys made under parent not cancelled yet.
func (k *Keys) CancelParent(ctx context.Context, parent, by string, at time.Time) ([]string, error) {
	rows, err := k.db.pool.Query(ctx, `UPDATE agent_tokens SET cancelled = $2, cancelled_by = $3, cancelled_by_id = 0, changed = clock_timestamp()
		WHERE kind = 'start' AND parent = $1 AND cancelled IS NULL RETURNING nonce`, parent, at, by)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// SetLostAdmin records at as when an owned key's maker was first seen
// without admin (an earlier time stays; zero clears it), and returns the
// time in force.
func (k *Keys) SetLostAdmin(ctx context.Context, nonce string, at time.Time) (time.Time, bool, error) {
	var got time.Time
	found := false
	err := pgx.BeginFunc(ctx, k.db.pool, func(tx pgx.Tx) error {
		var lost *time.Time
		err := tx.QueryRow(ctx, `SELECT lost_admin FROM agent_tokens WHERE nonce = $1 FOR UPDATE`, nonce).Scan(&lost)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		switch {
		case lost != nil && !at.IsZero():
			got = lost.UTC() // the first time seen stays
			return nil
		case lost == nil && at.IsZero():
			return nil
		}
		got = at.UTC()
		_, err = tx.Exec(ctx, `UPDATE agent_tokens SET lost_admin = $2, changed = clock_timestamp() WHERE nonce = $1`, nonce, nullTime(at))
		return err
	})
	return got, found, err
}

// Used sets the key's last-used time to at, unless it is at most
// agenttoken.UsedEvery before at already (another copy wrote it).
func (k *Keys) Used(ctx context.Context, nonce string, at time.Time) error {
	_, err := k.db.pool.Exec(ctx, `UPDATE agent_tokens SET last_used = $2, changed = clock_timestamp()
		WHERE nonce = $1 AND (last_used IS NULL OR last_used <= $2::timestamptz - $3::interval)`,
		nonce, at, fmt.Sprintf("%d milliseconds", agenttoken.UsedEvery.Milliseconds()))
	return err
}

// CancelRepo cancels repo's access keys (an empty kind) that work at at, in any
// case, in one write, and returns their nonces. It reads them on the
// agent_tokens_limit index (an access key's limit key is its repository).
func (k *Keys) CancelRepo(ctx context.Context, repo, by string, byID int64, at time.Time) ([]string, error) {
	rows, err := k.db.pool.Query(ctx, `UPDATE agent_tokens SET cancelled = $2, cancelled_by = $3, cancelled_by_id = $4, changed = clock_timestamp()
		WHERE `+tokenLimitKey+` = lower($1) AND kind = '' AND expires > $2 AND cancelled IS NULL RETURNING nonce`, repo, at, by, byID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

var (
	_ agenttoken.UsedBackend = (*Keys)(nil)
	_ agenttoken.RepoBackend = (*Keys)(nil)
)

// repos is never nil, for the NOT NULL text[] column.
// settingsBody is st as JSON without its name, code host and ID, to tell
// whether two rows hold the same settings ("" if it can't be written).
func settingsBody(st settings.Settings) string {
	st.Repo, st.Host, st.RepoID = "", "", ""
	b, err := json.Marshal(st)
	if err != nil {
		return ""
	}
	return string(b)
}

func repos(r []string) []string {
	if r == nil {
		return []string{}
	}
	return r
}

// SaveTokens adds list to the saved access keys, in one transaction, and
// deletes expired ones. A token cancelled in the database stays cancelled,
// whatever list says, so a cancellation is never undone.
func (db *DB) SaveTokens(ctx context.Context, list []agenttoken.Issued, now time.Time) error {
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		for _, t := range list {
			var cancelled *time.Time
			if !t.Cancelled.IsZero() {
				c := t.Cancelled
				cancelled = &c
			}
			var lost *time.Time
			if !t.LostAdmin.IsZero() {
				l := t.LostAdmin
				lost = &l
			}
			// lost_admin: the earliest time any server copy saw it. A save
			// never clears it, since a copy's list may be older than
			// another copy's record: Keys.SetLostAdmin clears it when a
			// copy sees the maker with admin again.
			// host, repo_id and repo_ids: an ID once recorded never
			// changes; ones not recorded yet are filled in. name stays as
			// made; shown is filled in when empty; last_used is the latest
			// any copy saw.
			if _, err := tx.Exec(ctx, `INSERT INTO agent_tokens (`+tokenColumns+`, changed)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22, clock_timestamp())
				ON CONFLICT (nonce) DO UPDATE SET
					changed = clock_timestamp(),
					shown = CASE WHEN agent_tokens.shown = '' THEN EXCLUDED.shown ELSE agent_tokens.shown END,
					last_used = GREATEST(agent_tokens.last_used, EXCLUDED.last_used),
					host = CASE WHEN agent_tokens.host = '' THEN EXCLUDED.host ELSE agent_tokens.host END,
					repo_id = CASE WHEN agent_tokens.repo_id = '' AND (agent_tokens.host = '' OR agent_tokens.host = EXCLUDED.host)
						THEN EXCLUDED.repo_id ELSE agent_tokens.repo_id END,
					repo_ids = CASE
						WHEN agent_tokens.host <> '' AND agent_tokens.host <> EXCLUDED.host THEN agent_tokens.repo_ids
						WHEN cardinality(agent_tokens.repo_ids) = 0 THEN EXCLUDED.repo_ids
						WHEN cardinality(EXCLUDED.repo_ids) = cardinality(agent_tokens.repo_ids) AND NOT EXISTS (
							SELECT 1 FROM unnest(agent_tokens.repo_ids, EXCLUDED.repo_ids) AS u(was, cur) WHERE was <> '' AND was <> cur)
						THEN EXCLUDED.repo_ids
						ELSE agent_tokens.repo_ids END,
					lost_admin = LEAST(agent_tokens.lost_admin, EXCLUDED.lost_admin),
					cancelled_by = CASE WHEN agent_tokens.cancelled IS NULL THEN EXCLUDED.cancelled_by ELSE agent_tokens.cancelled_by END,
					cancelled_by_id = CASE WHEN agent_tokens.cancelled IS NULL THEN EXCLUDED.cancelled_by_id ELSE agent_tokens.cancelled_by_id END,
					cancelled = COALESCE(agent_tokens.cancelled, EXCLUDED.cancelled)`,
				t.Nonce, t.Repo, t.By, t.Issued, t.Expires, cancelled, t.CancelledBy, t.Owned, lost, t.Kind, t.Role, repos(t.Repos), t.Parent, t.MakerID,
				t.Host, t.RepoID, repos(t.RepoIDs), t.CancelledByID, t.Group, tokenName(t), t.Shown, nullTime(t.LastUsed)); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, "DELETE FROM agent_tokens WHERE expires <= $1", now)
		return err
	})
}

// RawBatch is how many rows one delete statement of the daily cleanup
// removes, so a large table is never locked for long. A var so tests can
// shorten it.
var RawBatch = 10000

// rawCleanupLock is the advisory lock the daily cleanup holds, so one
// server copy at a time runs it.
const rawCleanupLock = 0x6d726177 // "mraw"

// EventsSizeWarn is the size of the events table, with its indexes, past
// which the cleanup's answer asks for a warning.
const EventsSizeWarn = 5 << 30

// RawCleanup is what CleanupRaw did.
type RawCleanup struct {
	// Busy: another server copy holds the lock, so nothing was deleted.
	Busy bool
	// Events, Starts and Usage are how many rows went.
	Events, Starts, Usage int64
	// EventsBytes is the size of the events table with its indexes.
	EventsBytes int64
}

// CleanupRaw is the daily cleanup of raw history older than keep: events,
// launcher starts, and usage reports, reservations and assumed rows (the
// stats rows keep their own limits, DeleteOldStats). It deletes RawBatch
// rows per statement until none are left, on one server copy at a time
// (tryLock; a copy that doesn't get it returns Busy). It stops
// when ctx ends, with what it did so far.
func (db *DB) CleanupRaw(ctx context.Context, now time.Time, keep time.Duration) (RawCleanup, error) {
	var r RawCleanup
	lock, got, err := db.tryLock(ctx, rawCleanupLock)
	if err != nil {
		return r, err
	}
	if !got {
		r.Busy = true
		return r, nil
	}
	defer lock.Unlock()
	if r.Events, err = db.DeleteOldEvents(ctx, now, keep); err != nil {
		return r, err
	}
	if r.Starts, err = db.DeleteOldStarts(ctx, now, keep); err != nil {
		return r, err
	}
	if r.Usage, err = db.DeleteOldUsage(ctx, now, keep); err != nil {
		return r, err
	}
	rollups, err := db.DeleteOldUsageRollups(ctx, now, keep)
	r.Usage += rollups
	if err != nil {
		return r, err
	}
	err = db.pool.QueryRow(ctx, "SELECT pg_total_relation_size('events')").Scan(&r.EventsBytes)
	return r, err
}

// deleteBatched deletes the rows of table where the condition (one
// argument, $1) holds, RawBatch rows per statement, and says how many went.
func (db *DB) deleteBatched(ctx context.Context, table, where string, arg time.Time) (int64, error) {
	return db.deleteBatchedArgs(ctx, table, where, arg)
}

// deleteBatchedArgs is deleteBatched with a condition of any number of
// arguments ($1 to $len(args)).
func (db *DB) deleteBatchedArgs(ctx context.Context, table, where string, args ...any) (int64, error) {
	var n int64
	q := "DELETE FROM " + table + " WHERE ctid = ANY(ARRAY(SELECT ctid FROM " + table + " WHERE " + where + " LIMIT $" + strconv.Itoa(len(args)+1) + "))"
	args = append(args, RawBatch)
	for {
		tag, err := db.pool.Exec(ctx, q, args...)
		n += tag.RowsAffected()
		if err != nil || tag.RowsAffected() < int64(RawBatch) {
			return n, err
		}
	}
}

// waitTracer tells slowpage how long each query and bulk copy took, for the
// "slow page" line (#1405). It adds no query: it only notes start and end.
type waitTracer struct{}

type waitEndKey struct{}

func (waitTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, waitEndKey{}, slowpage.Begin(ctx, slowpage.Database, ""))
}

func (waitTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if end, ok := ctx.Value(waitEndKey{}).(func()); ok {
		end()
	}
}

func (waitTracer) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromStartData) context.Context {
	return context.WithValue(ctx, waitEndKey{}, slowpage.Begin(ctx, slowpage.Database, ""))
}

func (waitTracer) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromEndData) {
	if end, ok := ctx.Value(waitEndKey{}).(func()); ok {
		end()
	}
}
