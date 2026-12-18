package store

// Sign-ins shared by every server copy (#918): GitHub and web password
// sessions, wrong password tries, mergepace login codes, device codes and
// their per-address limits, setup codes (#4127), access keys waiting to be
// shown once, and the
// MCP connector's used codes and grants. A browser or the CLI may come back
// to any copy, so none of it lives in one copy's memory. Callers hash the
// IDs they hand out and seal the secrets before they get here; these rows
// hold neither in the clear.

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/oauth"
)

// ErrFull: as many are waiting as may wait at once.
var ErrFull = errors.New("store: too many waiting at once")

// Advisory lock first keys (the second is a hash of the address or the
// account).
const (
	passwordTriesLock int32 = 0x70777472 // "pwtr"
	deviceCountLock   int32 = 0x64766374 // "dvct"
	oauthCodeLock     int32 = 0x6f636f64 // "ocod"
	oauthGrantLock    int32 = 0x6f677274 // "ogrt"
	cliCodesLock      int32 = 0x636c6963 // "clic"
	deviceCodesLock   int32 = 0x64766364 // "dvcd"
	setupCodesLock    int32 = 0x73747570 // "stup"
)

var (
	_ auth.Backend        = (*DB)(nil)
	_ oauth.Backend       = (*DB)(nil)
	_ oauth.SignOutMarker = (*DB)(nil)

	_ oauth.AccountSignOutMarker = (*DB)(nil)
	_ auth.IdentityEnder         = (*DB)(nil)
)

// ---- Sign-ins with GitHub (auth.Backend) ---------------------------------

// DeleteSignIn ends the session with id.
func (db *DB) DeleteSignIn(ctx context.Context, id string) error {
	_, err := db.pool.Exec(ctx, `DELETE FROM sign_in_sessions WHERE id = $1`, id)
	return err
}

// ---- Web password ---------------------------------------------------------

// SavePasswordSession adds a web password session (pw: the password
// bound to the session, keyed so it can't be guessed from), then keeps only the max that end last.
func (db *DB) SavePasswordSession(ctx context.Context, id string, pw []byte, expires time.Time, max int) error {
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO password_sessions (id, pw, expires) VALUES ($1, $2, $3)
			ON CONFLICT (id) DO UPDATE SET pw = $2, expires = $3`, id, pw, expires); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM password_sessions WHERE id IN (
			SELECT id FROM password_sessions ORDER BY expires DESC, id OFFSET $1)`, max)
		return err
	})
}

// PasswordSession reads the bound password of session id and when it
// ends, unless it ended by now.
func (db *DB) PasswordSession(ctx context.Context, id string, now time.Time) (pw []byte, expires time.Time, ok bool, err error) {
	err = db.pool.QueryRow(ctx, `SELECT pw, expires FROM password_sessions WHERE id = $1 AND expires > $2`, id, now).Scan(&pw, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, time.Time{}, false, nil
	}
	return pw, expires, err == nil, err
}

// DeletePasswordSession ends the web password session id.
func (db *DB) DeletePasswordSession(ctx context.Context, id string) error {
	_, err := db.pool.Exec(ctx, `DELETE FROM password_sessions WHERE id = $1`, id)
	return err
}

// PasswordTries is one address's latest wrong password tries.
type PasswordTries struct {
	Times   []time.Time // oldest first
	Blocked time.Time   // no tries until then
}

// UpdatePasswordTries hands fn addr's wrong tries (none yet: empty) under
// a lock for addr, and writes them back when fn returns true, so parallel
// tries on any copy count one after another. At most maxAddrs addresses
// are kept (0: no limit): a new address past it is refused with ErrFull,
// writing nothing, until the sweep frees room (fail closed). Copies adding
// new addresses at once may pass maxAddrs by a few.
func (db *DB) UpdatePasswordTries(ctx context.Context, addr string, maxAddrs int, fn func(t *PasswordTries) bool) error {
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, passwordTriesLock, repoLockKey(addr)); err != nil {
			return err
		}
		var t PasswordTries
		err := tx.QueryRow(ctx, `SELECT times, blocked FROM password_tries WHERE addr = $1`, addr).Scan(&t.Times, &t.Blocked)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		isNew := errors.Is(err, pgx.ErrNoRows)
		if !fn(&t) {
			return nil
		}
		if isNew && maxAddrs > 0 {
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM password_tries`).Scan(&n); err != nil {
				return err
			}
			if n >= maxAddrs {
				return ErrFull
			}
		}
		if t.Times == nil {
			t.Times = []time.Time{}
		}
		_, err = tx.Exec(ctx, `INSERT INTO password_tries (addr, times, blocked) VALUES ($1, $2, $3)
			ON CONFLICT (addr) DO UPDATE SET times = $2, blocked = $3`, addr, t.Times, t.Blocked)
		return err
	})
}

// ---- mergepace login codes --------------------------------------------------

// CLICode is a mergepace login code waiting for its CLI.
type CLICode struct {
	ID        string // hash of the code
	Tokens    []byte // the access keys, sealed
	Challenge string // the CLI's PKCE challenge
	Expires   time.Time
}

// KeepCLICode adds c, or answers ErrFull when max codes wait already. The
// count and the insert hold one lock, so copies adding at once can't pass
// max.
func (db *DB) KeepCLICode(ctx context.Context, c CLICode, max int, now time.Time) error {
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, 0)`, cliCodesLock); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM cli_codes WHERE expires > $1`, now).Scan(&n); err != nil {
			return err
		}
		if n >= max {
			return ErrFull
		}
		_, err := tx.Exec(ctx, `INSERT INTO cli_codes (id, tokens, challenge, expires) VALUES ($1, $2, $3, $4)`, c.ID, c.Tokens, c.Challenge, c.Expires)
		return err
	})
}

// TakeCLICode removes the code id and returns it (also when it has ended:
// its keys are to be cancelled), so it works once on any copy.
func (db *DB) TakeCLICode(ctx context.Context, id string) (CLICode, bool, error) {
	c := CLICode{ID: id}
	err := db.pool.QueryRow(ctx, `DELETE FROM cli_codes WHERE id = $1 RETURNING tokens, challenge, expires`, id).Scan(&c.Tokens, &c.Challenge, &c.Expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return CLICode{}, false, nil
	}
	return c, err == nil, err
}

// ---- Device codes ---------------------------------------------------------

// DeviceCode is a device-code sign-in (mergepace login --code).
type DeviceCode struct {
	ID       string // hash of the device code
	UserCode string
	Machine  string
	From     string // the asking address
	Role     string
	Both     bool
	Asked    time.Time
	Expires  time.Time
	Interval time.Duration
	LastPoll time.Time // zero before the first poll
	Tokens   []byte    // set (sealed) once approved
}

const deviceColumns = `id, user_code, machine, from_addr, role, both_keys, asked, expires, interval_ms, last_poll, tokens`

func scanDevice(row pgx.Row) (DeviceCode, error) {
	var d DeviceCode
	var ms int64
	var last *time.Time
	err := row.Scan(&d.ID, &d.UserCode, &d.Machine, &d.From, &d.Role, &d.Both, &d.Asked, &d.Expires, &ms, &last, &d.Tokens)
	d.Interval = time.Duration(ms) * time.Millisecond
	if last != nil {
		d.LastPoll = *last
	}
	return d, err
}

// StartDevice adds d. taken is true when its user code is in use (make
// another); ErrFull when max codes wait already. The count and the insert
// hold one lock, so copies adding at once can't pass max.
func (db *DB) StartDevice(ctx context.Context, d DeviceCode, max int, now time.Time) (taken bool, err error) {
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, 0)`, deviceCodesLock); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM device_codes WHERE expires > $1`, now).Scan(&n); err != nil {
			return err
		}
		if n >= max {
			return ErrFull
		}
		// A code ended but not swept yet still holds its user code: free it.
		if _, err := tx.Exec(ctx, `DELETE FROM device_codes WHERE user_code = $1 AND expires <= $2 AND tokens IS NULL`, d.UserCode, now); err != nil {
			return err
		}
		// Under the lock no other insert runs, so a user code in use is
		// seen here rather than as a failed insert (which would end the
		// transaction).
		var used bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM device_codes WHERE user_code = $1)`, d.UserCode).Scan(&used); err != nil {
			return err
		}
		if used {
			taken = true
			return nil
		}
		_, err := tx.Exec(ctx, `INSERT INTO device_codes (`+deviceColumns+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, NULL, NULL)`,
			d.ID, d.UserCode, d.Machine, d.From, d.Role, d.Both, d.Asked, d.Expires, d.Interval.Milliseconds())
		return err
	})
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" { // unique_violation
		return true, nil
	}
	return taken, err
}

// DeviceByUserCode reads the device code with user code user that is
// neither approved nor ended by now.
func (db *DB) DeviceByUserCode(ctx context.Context, user string, now time.Time) (DeviceCode, bool, error) {
	d, err := scanDevice(db.pool.QueryRow(ctx, `SELECT `+deviceColumns+` FROM device_codes WHERE user_code = $1 AND tokens IS NULL AND expires > $2`, user, now))
	if errors.Is(err, pgx.ErrNoRows) {
		return DeviceCode{}, false, nil
	}
	return d, err == nil, err
}

// ApproveDevice sets the sealed keys of device code id, unless it was
// approved already or ended by now; false then.
func (db *DB) ApproveDevice(ctx context.Context, id string, tokens []byte, now time.Time) (bool, error) {
	tag, err := db.pool.Exec(ctx, `UPDATE device_codes SET tokens = $2 WHERE id = $1 AND tokens IS NULL AND expires > $3`, id, tokens, now)
	return err == nil && tag.RowsAffected() == 1, err
}

// PollDevice hands fn device code id (unless it ended by now) under a row
// lock, so polls on every copy take turns. fn returns what to do: keep
// writes LastPoll and Interval back, done removes the code (its keys were
// handed out). found is false for an unknown or ended code.
func (db *DB) PollDevice(ctx context.Context, id string, now time.Time, fn func(d *DeviceCode) (done bool)) (found bool, err error) {
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		d, err := scanDevice(tx.QueryRow(ctx, `SELECT `+deviceColumns+` FROM device_codes WHERE id = $1 AND expires > $2 FOR UPDATE`, id, now))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		if fn(&d) {
			_, err = tx.Exec(ctx, `DELETE FROM device_codes WHERE id = $1`, id)
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE device_codes SET last_poll = $2, interval_ms = $3 WHERE id = $1`, id, d.LastPoll, d.Interval.Milliseconds())
		return err
	})
	return found, err
}

// DeviceCount counts addr's asks or tries (kind) since since.
func (db *DB) DeviceCount(ctx context.Context, kind, addr string, since time.Time) (int, error) {
	var n int
	err := db.pool.QueryRow(ctx, `SELECT count(*) FROM device_counts WHERE kind = $1 AND addr = $2 AND at > $3`, kind, addr, since).Scan(&n)
	return n, err
}

// AddDeviceCount counts one more ask or try (kind) for addr at now,
// unless addr has limit since since already (false then), under a lock for
// addr so copies counting at once can't pass the limit. At most maxAddrs
// addresses are counted for kind since since (0: no limit): a new address
// past it is refused (false) until old counts age out (fail closed).
// Copies counting new addresses at once may pass maxAddrs by a few. The
// addresses are counted at most once every deviceAddrsFor per kind on
// this copy (deviceAddrs), not for every new address.
func (db *DB) AddDeviceCount(ctx context.Context, kind, addr string, limit, maxAddrs int, since, now time.Time) (bool, error) {
	ok, isNew := false, false
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, deviceCountLock, repoLockKey(kind+" "+addr)); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM device_counts WHERE kind = $1 AND addr = $2 AND at > $3`, kind, addr, since).Scan(&n); err != nil {
			return err
		}
		if n >= limit {
			return nil
		}
		if n == 0 && maxAddrs > 0 {
			addrs, err := deviceAddrs.count(ctx, tx, db, kind, since)
			if err != nil {
				return err
			}
			if addrs >= maxAddrs {
				return nil
			}
			isNew = true
		}
		ok = true
		_, err := tx.Exec(ctx, `INSERT INTO device_counts (kind, addr, at) VALUES ($1, $2, $3)`, kind, addr, now)
		return err
	})
	if err == nil && isNew {
		deviceAddrs.added(db, kind)
	}
	return ok && err == nil, err
}

// deviceAddrsFor is how long a count of the addresses AddDeviceCount
// counts is used again. In that time the window (since) moves on only
// this much, so the count can only be too high (old addresses age out),
// which refuses sooner: fail closed. Other copies' new addresses in that
// time are missed, as copies counting at once already may be.
const deviceAddrsFor = 5 * time.Second

// deviceAddrs caches, per database and kind, the number of addresses
// counted since a time, so a busy sign-in page doesn't count up to
// maxAddrs addresses for every new one. Its entries are one per database
// and kind (a handful).
var deviceAddrs = &addrCounts{m: map[addrCountKey]addrCount{}}

type addrCountKey struct {
	db   *DB
	kind string
}

type addrCount struct {
	since time.Time
	n     int
}

type addrCounts struct {
	mu sync.Mutex
	m  map[addrCountKey]addrCount
}

// count is the number of addresses counted for kind since since: the
// cached one when it was counted from at most deviceAddrsFor earlier,
// else read again in tx.
func (c *addrCounts) count(ctx context.Context, tx pgx.Tx, db *DB, kind string, since time.Time) (int, error) {
	k := addrCountKey{db, kind}
	c.mu.Lock()
	e, found := c.m[k]
	c.mu.Unlock()
	if found && !since.Before(e.since) && since.Sub(e.since) <= deviceAddrsFor {
		return e.n, nil
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(DISTINCT addr) FROM device_counts WHERE kind = $1 AND at > $2`, kind, since).Scan(&n); err != nil {
		return 0, err
	}
	c.mu.Lock()
	c.m[k] = addrCount{since: since, n: n}
	c.mu.Unlock()
	return n, nil
}

// added counts one new address for kind in the cached count.
func (c *addrCounts) added(db *DB, kind string) {
	k := addrCountKey{db, kind}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, found := c.m[k]; found {
		e.n++
		c.m[k] = e
	}
}

// DropDeviceCount takes back one ask or try (kind) counted for addr at or
// before at (the latest), e.g. a try that turned out to be a right code.
func (db *DB) DropDeviceCount(ctx context.Context, kind, addr string, at time.Time) error {
	_, err := db.pool.Exec(ctx, `DELETE FROM device_counts WHERE ctid IN (
		SELECT ctid FROM device_counts WHERE kind = $1 AND addr = $2 AND at <= $3 ORDER BY at DESC LIMIT 1)`, kind, addr, at)
	return err
}

// AddDeviceNotice keeps a note for owner's next page, at most max.
func (db *DB) AddDeviceNotice(ctx context.Context, owner, note string, max int, now time.Time) error {
	_, err := db.pool.Exec(ctx, `INSERT INTO device_notices (owner, note, at)
		SELECT $1, $2, $3 WHERE (SELECT count(*) FROM device_notices WHERE owner = $1) < $4`, owner, note, now, max)
	return err
}

// TakeDeviceNotices removes and returns owner's notes, oldest first.
func (db *DB) TakeDeviceNotices(ctx context.Context, owner string) ([]string, error) {
	rows, err := db.pool.Query(ctx, `WITH d AS (DELETE FROM device_notices WHERE owner = $1 RETURNING note, at) SELECT note FROM d ORDER BY at`, owner)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ---- Setup codes ------------------------------------------------------------

// SetupCode is a setup code (mergepace setup --code), made on the Agents
// screen (#1070, #4127).
type SetupCode struct {
	ID      string // hash of the code
	Code    []byte // the code, sealed, to show it to its maker
	Owner   string // hash of whose code it is
	Choice  []byte // the screen's choices (JSON), as the web package keeps them
	Made    time.Time
	Expires time.Time
	State   string
	Request string // hash of what the machine asks with; "" before a machine used it, and once it is done
	Machine string
	From    string // the address the machine used it from
	Used    time.Time
	Tokens  []byte // the keys made on Approve (sealed), until the machine takes them
	Problem string
}

const setupColumns = `id, code, owner, choice, made, expires, state, request, machine, from_addr, used, tokens, problem`

func scanSetupCode(row pgx.Row) (SetupCode, error) {
	var c SetupCode
	var request *string
	var used *time.Time
	err := row.Scan(&c.ID, &c.Code, &c.Owner, &c.Choice, &c.Made, &c.Expires, &c.State, &request, &c.Machine, &c.From, &used, &c.Tokens, &c.Problem)
	if request != nil {
		c.Request = *request
	}
	if used != nil {
		c.Used = *used
	}
	return c, err
}

// KeepSetupCode adds c. taken is true when its ID is in use (make another
// code); ErrFull when its owner has perOwner codes not ended by now, or
// everyone has max. The counts and the insert hold one lock, so copies
// adding at once can't pass them.
func (db *DB) KeepSetupCode(ctx context.Context, c SetupCode, perOwner, max int, now time.Time) (taken bool, err error) {
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, 0)`, setupCodesLock); err != nil {
			return err
		}
		var all, mine int
		if err := tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE owner = $2) FROM setup_codes WHERE expires > $1`, now, c.Owner).Scan(&all, &mine); err != nil {
			return err
		}
		if all >= max || mine >= perOwner {
			return ErrFull
		}
		// Under the lock no other insert runs, so a code in use is seen here
		// rather than as a failed insert (which would end the transaction).
		// One ended but not swept yet still holds it: the sweep cancels its
		// keys, so it isn't freed here.
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM setup_codes WHERE id = $1)`, c.ID).Scan(&taken); err != nil || taken {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO setup_codes (`+setupColumns+`) VALUES ($1, $2, $3, $4, $5, $6, $7, NULL, '', '', NULL, NULL, '')`,
			c.ID, c.Code, c.Owner, c.Choice, c.Made, c.Expires, c.State)
		return err
	})
	return taken, err
}

// SetupCodes lists owner's setup codes not ended by now, newest first.
func (db *DB) SetupCodes(ctx context.Context, owner string, now time.Time) ([]SetupCode, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+setupColumns+` FROM setup_codes WHERE owner = $1 AND expires > $2 ORDER BY expires DESC, id`, owner, now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (SetupCode, error) { return scanSetupCode(row) })
}

// UpdateSetupCode hands fn the setup code id (unless it ended by now) under
// a row lock, so uses, Approves and the machine's polls on every copy take
// turns, and writes back its State, Request, Machine, From, Used, Tokens
// and Problem when fn returns true. found is false for an unknown or ended
// code.
func (db *DB) UpdateSetupCode(ctx context.Context, id string, now time.Time, fn func(c *SetupCode) bool) (found bool, err error) {
	return db.updateSetup(ctx, "id", id, now, fn)
}

// UpdateSetupRequest is UpdateSetupCode for the code the machine's request
// (its hash) belongs to.
func (db *DB) UpdateSetupRequest(ctx context.Context, request string, now time.Time, fn func(c *SetupCode) bool) (found bool, err error) {
	return db.updateSetup(ctx, "request", request, now, fn)
}

// updateSetup is UpdateSetupCode by column by: "id" or "request" only.
func (db *DB) updateSetup(ctx context.Context, by, key string, now time.Time, fn func(c *SetupCode) bool) (found bool, err error) {
	if by != "id" && by != "request" {
		return false, errors.New("store: setup codes are found by id or request")
	}
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		c, err := scanSetupCode(tx.QueryRow(ctx, `SELECT `+setupColumns+` FROM setup_codes WHERE `+by+` = $1 AND expires > $2 FOR UPDATE`, key, now))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		if !fn(&c) {
			return nil
		}
		_, err = tx.Exec(ctx, `UPDATE setup_codes SET state = $2, request = NULLIF($3, ''), machine = $4, from_addr = $5, used = $6, tokens = $7, problem = $8 WHERE id = $1`,
			c.ID, c.State, c.Request, c.Machine, c.From, nullTime(c.Used), c.Tokens, c.Problem)
		return err
	})
	return found, err
}

// ---- Access keys shown once -------------------------------------------------

// NewKey is an access key just made, waiting to be shown once.
type NewKey struct {
	ID         string // hash of the browser's cookie
	Token      []byte // the key, sealed
	KeyExpires time.Time
	Repo       string
	Login      string
	UserID     int64
	Made       time.Time
}

// KeepNewKey adds k, then keeps only the max made last.
func (db *DB) KeepNewKey(ctx context.Context, k NewKey, max int) error {
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO new_keys (id, token, key_expires, repo, login, user_id, made) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			k.ID, k.Token, k.KeyExpires, k.Repo, k.Login, k.UserID, k.Made); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM new_keys WHERE id IN (SELECT id FROM new_keys ORDER BY made DESC, id OFFSET $1)`, max)
		return err
	})
}

// GetNewKey reads the key waiting under id.
func (db *DB) GetNewKey(ctx context.Context, id string) (NewKey, bool, error) {
	k := NewKey{ID: id}
	err := db.pool.QueryRow(ctx, `SELECT token, key_expires, repo, login, user_id, made FROM new_keys WHERE id = $1`, id).
		Scan(&k.Token, &k.KeyExpires, &k.Repo, &k.Login, &k.UserID, &k.Made)
	if errors.Is(err, pgx.ErrNoRows) {
		return NewKey{}, false, nil
	}
	return k, err == nil, err
}

// DeleteNewKey removes the key waiting under id: true only for the one
// call that removed it, so it is shown once over every copy.
func (db *DB) DeleteNewKey(ctx context.Context, id string) (bool, error) {
	tag, err := db.pool.Exec(ctx, `DELETE FROM new_keys WHERE id = $1`, id)
	return err == nil && tag.RowsAffected() == 1, err
}

// ---- The MCP connector (oauth.Backend) ----------------------------------------

// SpendCode records authorization code id as used and adds grant gid,
// made from it, in one transaction, keeping only the grantsPerUser newest
// grants of g.User. oauth.ErrSignedOut when the person signed out
// everywhere since allowing it (or g.Account is gone); oauth.ErrSessionEnded
// when g.Session, the browser session that allowed it, ended since.
// oauth.ErrTooManyCodes when g.User used codesPerUser
// codes still live. oauth.ErrCodeUsed when the code was used: the grant
// made from its first use is ended (and that is committed). Two uses of a
// code at once wait for each other (the person's code lock), so the
// second always sees the first's grant.
func (db *DB) SpendCode(ctx context.Context, id string, expires time.Time, gid string, g oauth.Grant, now time.Time, codesPerUser, grantsPerUser int) error {
	used := false
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if err := lockGitHubUser(ctx, tx, g.User); err != nil {
			return err
		}
		var first *string
		err := tx.QueryRow(ctx, `SELECT grant_id FROM oauth_codes WHERE id = $1`, id).Scan(&first)
		if err == nil {
			used = true
			if first == nil { // used before codes recorded their grant
				return nil
			}
			_, err = tx.Exec(ctx, `UPDATE oauth_grants SET ended = true, last = NULL, last_at = NULL WHERE id = $1`, *first)
			return err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM oauth_codes WHERE user_id = $1 AND expires > $2`, g.User, now).Scan(&n); err != nil {
			return err
		}
		if n >= codesPerUser {
			return oauth.ErrTooManyCodes
		}
		// The grant belongs to the person's account and is bound to their
		// code host identity (#978): the account the code names, by its ID
		// (#2102), else the one their identity finds. One approved before
		// they last signed out everywhere is refused: that ended their
		// sign-ins in progress too. Its sign-out mark decides, with no
		// clocks compared (#2096); only a code made before marks compares
		// times.
		account := g.Account
		var identity int64
		var so signOuts
		if account != 0 {
			id, got, found, err := accountIdentity(ctx, tx, account, g.User)
			if err != nil {
				return err
			}
			if !found {
				// The account is gone, or no longer holds this identity.
				return oauth.ErrSignedOut
			}
			identity, so = id, got
		} else {
			acc, id, got, err := connectorAccount(ctx, tx, g.User)
			if err != nil {
				return err
			}
			account, identity, so = acc, id, got
		}
		if g.SignOut != "" {
			if g.SignOut != signOutMark(account, so) {
				return oauth.ErrSignedOut
			}
		} else if so.ended != nil && !g.Approved.After(*so.ended) {
			return oauth.ErrSignedOut
		}
		if g.Session != "" {
			// The browser session that allowed the app must still be live:
			// one signed out (or ended) since can't hand out a sign-in
			// (#2102). Signing out deletes its row.
			var live bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM sign_in_sessions WHERE id = $1 AND expires > $2
				AND COALESCE(idle_until, expires) > $2)`, g.Session, now).Scan(&live); err != nil {
				return err
			}
			if !live {
				return oauth.ErrSessionEnded
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO oauth_codes (id, user_id, expires, grant_id) VALUES ($1, $2, $3, $4)`, id, g.User, expires, gid); err != nil {
			return err
		}
		return addGrant(ctx, tx, gid, g, account, identity, grantsPerUser)
	})
	if err == nil && used {
		return oauth.ErrCodeUsed
	}
	return err
}

// addGrant adds grant id, of account and bound to its code host
// identity (both 0 when unknown), then keeps only the perUser newest of
// its person.
func addGrant(ctx context.Context, tx pgx.Tx, id string, g oauth.Grant, account, identity int64, perUser int) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, oauthGrantLock, int32(g.User)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO oauth_grants (id, user_id, gen, created, expires, last, last_at, ended, account_id, identity_id, app)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NULLIF($9::bigint, 0), NULLIF($10::bigint, 0), $11)`,
		id, g.User, g.Gen, g.Created, g.Expires, g.Last, nullTime(g.LastAt), g.Ended, account, identity, g.App); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM oauth_grants WHERE id IN (
		SELECT id FROM oauth_grants WHERE user_id = $1 ORDER BY created DESC, id OFFSET $2)`, g.User, perUser)
	return err
}

// UpdateGrant hands fn grant id (unless it ended by now) under a row lock,
// and writes it back when fn returns true. found is false for an unknown
// or ended grant.
func (db *DB) UpdateGrant(ctx context.Context, id string, now time.Time, fn func(g *oauth.Grant) bool) (found bool, err error) {
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		var g oauth.Grant
		var lastAt *time.Time
		err := tx.QueryRow(ctx, `SELECT user_id, gen, created, expires, last, last_at, ended FROM oauth_grants WHERE id = $1 AND expires > $2 FOR UPDATE`, id, now).
			Scan(&g.User, &g.Gen, &g.Created, &g.Expires, &g.Last, &lastAt, &g.Ended)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		if lastAt != nil {
			g.LastAt = *lastAt
		}
		if !fn(&g) {
			return nil
		}
		_, err = tx.Exec(ctx, `UPDATE oauth_grants SET gen = $2, last = $3, last_at = $4, ended = $5 WHERE id = $1`,
			id, g.Gen, g.Last, nullTime(g.LastAt), g.Ended)
		return err
	})
	return found, err
}

// Grant reads grant id (unless it expired by now) without a lock: for
// checks that only read it. found is false for an unknown or expired
// grant.
func (db *DB) Grant(ctx context.Context, id string, now time.Time) (g oauth.Grant, found bool, err error) {
	var lastAt *time.Time
	err = db.pool.QueryRow(ctx, `SELECT user_id, gen, created, expires, last, last_at, ended FROM oauth_grants WHERE id = $1 AND expires > $2`, id, now).
		Scan(&g.User, &g.Gen, &g.Created, &g.Expires, &g.Last, &lastAt, &g.Ended)
	if errors.Is(err, pgx.ErrNoRows) {
		return oauth.Grant{}, false, nil
	}
	if err != nil {
		return oauth.Grant{}, false, err
	}
	if lastAt != nil {
		g.LastAt = *lastAt
	}
	return g, true, nil
}

// ---- The sweep ----------------------------------------------------------------

// SignInSweep says what the sweep deletes: rows that ended by Now, and the
// counts, waiting keys and notes older than their cut-offs.
type SignInSweep struct {
	Now           time.Time
	TriesBefore   time.Time // wrong password tries (unless still blocked)
	CountsBefore  time.Time // device code asks and tries
	NewKeysBefore time.Time // access keys waiting to be shown
	NoticesBefore time.Time // device code notes nobody came back for
}

// EndedCode is a mergepace login, device or setup code that ended with
// its access keys never collected: they are to be cancelled.
type EndedCode struct {
	Device bool   // a device code
	Setup  bool   // a setup code; neither: a mergepace login code
	ID     string // as kept (the hash)
	Tokens []byte // sealed
}

// DeleteExpiredSignIns deletes what ended (see SignInSweep) and returns
// the codes whose keys were never collected.
func (db *DB) DeleteExpiredSignIns(ctx context.Context, s SignInSweep) ([]EndedCode, error) {
	var out []EndedCode
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		for _, q := range []struct {
			sql  string
			args []any
		}{
			{`DELETE FROM sign_in_sessions WHERE expires <= $1`, []any{s.Now}},
			{`DELETE FROM sign_in_sessions WHERE idle_until <= $1`, []any{s.Now}}, // idle (#978)
			{`DELETE FROM password_sessions WHERE expires <= $1`, []any{s.Now}},
			{`DELETE FROM password_tries WHERE blocked <= $1 AND (cardinality(times) = 0 OR times[cardinality(times)] <= $2)`, []any{s.Now, s.TriesBefore}},
			{`DELETE FROM device_counts WHERE at <= $1`, []any{s.CountsBefore}},
			{`DELETE FROM device_notices WHERE at <= $1`, []any{s.NoticesBefore}},
			{`DELETE FROM new_keys WHERE made <= $1`, []any{s.NewKeysBefore}},
			{`DELETE FROM oauth_codes WHERE expires <= $1`, []any{s.Now}},
			{`DELETE FROM oauth_grants WHERE expires <= $1`, []any{s.Now}},
		} {
			if _, err := tx.Exec(ctx, q.sql, q.args...); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, `WITH c AS (DELETE FROM cli_codes WHERE expires <= $1 RETURNING false, false, id, tokens),
			d AS (DELETE FROM device_codes WHERE expires <= $1 RETURNING true, false, id, tokens),
			s AS (DELETE FROM setup_codes WHERE expires <= $1 RETURNING false, true, id, tokens)
			SELECT * FROM c UNION ALL SELECT * FROM d WHERE tokens IS NOT NULL UNION ALL SELECT * FROM s WHERE tokens IS NOT NULL`, s.Now)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (EndedCode, error) {
			var e EndedCode
			return e, row.Scan(&e.Device, &e.Setup, &e.ID, &e.Tokens)
		})
		return err
	})
	return out, err
}
