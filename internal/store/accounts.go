package store

// Accounts and their sessions (#978; docs/design/access, build order step
// 1): signing in with GitHub finds the person's account by their GitHub
// identity, or makes it, and keeps the session (a browser's) and the
// sign-in that made it under that account. Connector sign-ins (the MCP
// connector's grants, in oauth_grants) are tied to the account and bound
// to the code host identity they were approved with (SpendCode). "Sign out
// everywhere" (EndAccountSignIns) ends both kinds at once, in the
// database, so every server copy refuses them from its next check and a
// restart doesn't bring them back.

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/auth"
)

// querier is a transaction or the pool.
type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// accountLock is the advisory lock first key for finding or making an
// account (the second is a hash of the identity), so two first sign-ins
// at once make one account.
const accountLock int32 = 0x61636374 // "acct"

// maxListedSignIns bounds each kind of session AccountSignIns lists.
const maxListedSignIns = 50

// identityAccount finds the account of identity id, updating the name
// shown when it changed (a renamed login), or makes the account and the
// identity. It returns the account and identity IDs.
func identityAccount(ctx context.Context, tx pgx.Tx, id auth.Identity, now time.Time) (account, identity int64, err error) {
	if id.Provider == "" || id.Subject == "" {
		return 0, 0, errors.New("store: a sign-in without an identity")
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, hashtext($2 || '|' || $3 || '|' || $4))`,
		accountLock, id.Provider, id.Issuer, id.Subject); err != nil {
		return 0, 0, err
	}
	err = tx.QueryRow(ctx, `SELECT account_id, id FROM identities WHERE provider_config = $1 AND issuer = $2 AND subject = $3`,
		id.Provider, id.Issuer, id.Subject).Scan(&account, &identity)
	switch {
	case err == nil:
		if _, err := tx.Exec(ctx, `UPDATE identities SET display = $2 WHERE id = $1 AND display <> $2`, identity, id.Display); err != nil {
			return 0, 0, err
		}
		_, err = tx.Exec(ctx, `UPDATE accounts SET display_name = $2 WHERE id = $1 AND display_name <> $2`, account, id.Display)
		return account, identity, err
	case !errors.Is(err, pgx.ErrNoRows):
		return 0, 0, err
	}
	if err := tx.QueryRow(ctx, `INSERT INTO accounts (display_name, created) VALUES ($1, $2) RETURNING id`, id.Display, now).Scan(&account); err != nil {
		return 0, 0, err
	}
	err = tx.QueryRow(ctx, `INSERT INTO identities (account_id, provider_config, issuer, subject, display, linked_at) VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
		account, id.Provider, id.Issuer, id.Subject, id.Display, now).Scan(&identity)
	return account, identity, err
}

// CodeHostAccount finds the account of the code host identity with
// provider and subject (for GitHub, the user ID), or makes it, outside a
// sign-in: for a role given to a person by their login before they ever
// signed in, so the grant is kept under their account from the start
// (docs/design/access, "A grant to a login stores the code host and its
// stable user ID"). display is the name shown (the login). The identity's
// issuer is that of like's identity with the same provider: like is the
// signed-in account giving the role, and a server has one address per
// code host, so the person's first sign-in later finds this same account.
// Without such an identity on like it refuses (fail closed) rather than
// guess an issuer. It returns the account's ID.
func (db *DB) CodeHostAccount(ctx context.Context, provider, subject, display string, like int64, now time.Time) (int64, error) {
	if provider == "" || subject == "" || like <= 0 {
		return 0, errors.New("store: a code host account needs its provider, its ID and who asks")
	}
	var account int64
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		var issuer string
		err := tx.QueryRow(ctx, `SELECT issuer FROM identities WHERE account_id = $1 AND provider_config = $2
			ORDER BY linked_at DESC, id DESC LIMIT 1`, like, provider).Scan(&issuer)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNoLikeIdentity
		}
		if err != nil {
			return err
		}
		account, _, err = identityAccount(ctx, tx, auth.Identity{Provider: provider, Issuer: issuer, Subject: subject, Display: display}, now)
		return err
	})
	return account, err
}

// errNoLikeIdentity is CodeHostAccount's refusal when the account asking
// has no identity at the provider to take the issuer from.
var errNoLikeIdentity = errors.New("Sign in with the code host again: Mergepace needs your own sign-in there to find the person's account.")

// MaxAccountNames is the most accounts AccountNames reads at once.
const MaxAccountNames = 500

// AccountNames is the name shown of each of accounts that exists (at most
// MaxAccountNames), by ID; an account that's gone is left out.
func (db *DB) AccountNames(ctx context.Context, accounts []int64) (map[int64]string, error) {
	if len(accounts) > MaxAccountNames {
		return nil, errors.New("store: too many accounts at once")
	}
	out := map[int64]string{}
	if len(accounts) == 0 {
		return out, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT id, display_name FROM accounts WHERE id = ANY($1)`, accounts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}

// SaveSignIn finds or makes the account of s.Identity, adds s to it with
// the sign-in that made it, then keeps only the perAccount newest sessions
// of the account (sessions saved before accounts count by their user ID).
// It returns the account ID. A session whose sign-in began (s.Started;
// s.Created without it) at or before the account last signed out
// everywhere (its sessions_ended) is never saved: auth.ErrSignedOutSince,
// so a session that ended can't come back (#2123), and a sign-in in
// progress when the person signed out everywhere is ended too (#2102). It
// takes the person's lock EndAccountSignIns takes, first (the
// same order as there), so a sign-out everywhere either runs after the
// save and ends the session, or before it and refuses it.
//
// Saving a session's sign-in again replaces only that identity's row in
// session_signins: the session's other sign-ins (through a company) stay
// (#5340).
//
// A session with no GitHub user (s.User.ID 0, no token: "Sign in with
// your company") is saved with no user, login or token, under the
// account of s.Identity (the provider's identity, never an email), with
// its one sign-in s.SignIns[0] through the organization's own provider
// (SaveSessionSignIn: refused with ErrNotCompanyProvider, and the session
// deleted, when that is no longer the organization's sign-in). Such an
// account has no GitHub identity to take the person's lock for: its row
// is locked instead (sign-out everywhere updates it).
func (db *DB) SaveSignIn(ctx context.Context, s auth.SavedSession, perAccount int) (int64, error) {
	companyOnly := s.User.ID <= 0
	if companyOnly && (len(s.SignIns) != 1 || len(s.Token) != 0 || s.Identity.Provider == auth.ProviderGitHub || s.SignIns[0].Provider != s.Identity.Provider) {
		return 0, errors.New("store: a session without GitHub is made by one sign-in through an organization's own provider")
	}
	var account, identity int64
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if !companyOnly {
			if err := lockGitHubUser(ctx, tx, oauthCodeLock, s.User.ID); err != nil {
				return err
			}
		}
		acc, id, err := identityAccount(ctx, tx, s.Identity, s.Created)
		if err != nil {
			return err
		}
		account, identity = acc, id
		var ended *time.Time
		if err := tx.QueryRow(ctx, `SELECT sessions_ended FROM accounts WHERE id = $1 FOR UPDATE`, acc).Scan(&ended); err != nil {
			return err
		}
		began := s.Started
		if began.IsZero() || began.After(s.Created) {
			began = s.Created
		}
		if ended != nil && !began.After(*ended) {
			return auth.ErrSignedOutSince
		}
		idle := s.IdleUntil
		if idle.IsZero() || idle.After(s.Expires) {
			idle = s.Expires
		}
		var user *int64
		var login *string
		var token []byte
		if !companyOnly {
			user, login, token = &s.User.ID, &s.User.Login, s.Token
		}
		if _, err := tx.Exec(ctx, `INSERT INTO sign_in_sessions (id, user_id, login, token, created, expires, account_id, idle_until, device) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (id) DO UPDATE SET user_id = $2, login = $3, token = $4, created = $5, expires = $6, account_id = $7, idle_until = $8, device = $9`,
			s.ID, user, login, token, s.Created, s.Expires, acc, idle, s.Device); err != nil {
			return err
		}
		if !companyOnly {
			if _, err := tx.Exec(ctx, `INSERT INTO session_signins (session_hash, identity_id, provider_config, signed_in_at) VALUES ($1, $2, $3, $4)
				ON CONFLICT (session_hash, identity_id) DO UPDATE SET provider_config = $3, signed_in_at = $4, groups = '{}', org_id = NULL, tenant = ''`,
				s.ID, identity, s.Identity.Provider, s.Created); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `DELETE FROM sign_in_sessions WHERE id IN (
			SELECT id FROM sign_in_sessions WHERE account_id = $1 OR (account_id IS NULL AND user_id = $2)
			ORDER BY created DESC, id OFFSET $3)`, acc, s.User.ID, perAccount)
		return err
	})
	if err != nil || !companyOnly {
		return account, err
	}
	// The company sign-in is recorded under the organization's lock,
	// checking that its provider is still the organization's. Until it is,
	// the session has no sign-in and nobody holds its cookie yet; if it
	// can't be, the session goes (fail closed).
	si := s.SignIns[0]
	if si.At.IsZero() {
		si.At = s.Created
	}
	err = db.SaveSessionSignIn(ctx, s.ID, identity, si)
	if err == nil && len(s.HostToken) > 0 {
		err = db.SaveHostToken(ctx, s.ID, s.Identity.Provider, s.HostToken)
	}
	if err != nil {
		if derr := db.DeleteSignIn(ctx, s.ID); derr != nil {
			return 0, errors.Join(err, derr)
		}
		return 0, err
	}
	return account, nil
}

// LoadSignIn reads the session with id unless it ended by now: past its
// end, or idle. A session saved before accounts has account ID 0 and no
// idle end (it ends at its end). One with no GitHub sign-in has user ID 0,
// no login and no token. Its sign-ins other than GitHub's come with it
// (SessionSignIns: those through a provider that is no longer its
// organization's are left out).
func (db *DB) LoadSignIn(ctx context.Context, id string, now time.Time) (auth.SavedSession, bool, error) {
	s := auth.SavedSession{ID: id}
	err := db.pool.QueryRow(ctx, `SELECT COALESCE(user_id, 0), COALESCE(login, ''), token, created, expires, COALESCE(account_id, 0), COALESCE(idle_until, expires)
		FROM sign_in_sessions WHERE id = $1 AND expires > $2 AND COALESCE(idle_until, expires) > $2`, id, now).
		Scan(&s.User.ID, &s.User.Login, &s.Token, &s.Created, &s.Expires, &s.User.AccountID, &s.IdleUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.SavedSession{}, false, nil
	}
	if err != nil {
		return auth.SavedSession{}, false, err
	}
	signIns, err := db.SessionSignIns(ctx, id)
	if err != nil {
		return auth.SavedSession{}, false, err
	}
	for _, si := range signIns {
		if si.Provider != auth.ProviderGitHub {
			s.SignIns = append(s.SignIns, si)
		}
	}
	return s, true, nil
}

// TouchSignIn moves session id's idle end on to idleUntil (never past the
// session's end, never back).
func (db *DB) TouchSignIn(ctx context.Context, id string, idleUntil time.Time) error {
	_, err := db.pool.Exec(ctx, `UPDATE sign_in_sessions SET idle_until = LEAST($2::timestamptz, expires)
		WHERE id = $1 AND (idle_until IS NULL OR idle_until < LEAST($2::timestamptz, expires))`, id, idleUntil)
	return err
}

// signInsOf is the SQL condition for one account's rows ($1 the account
// ID, $2 the code host user ID): rows saved before accounts have none and
// are found by the user ID.
const signInsOf = `((account_id = $1 AND $1 <> 0) OR user_id = $2)`

// EndAccountSignIns is EndIdentitySignIns for the GitHub user userID
// without knowing the server's GitHub address: it can't make an account
// for a person who has none (sessions saved before accounts), so it
// refuses then (fail closed). auth uses EndIdentitySignIns.
func (db *DB) EndAccountSignIns(ctx context.Context, accountID, userID int64, now time.Time) (auth.EndedSignIns, error) {
	return db.EndIdentitySignIns(ctx, accountID, auth.Identity{Provider: auth.ProviderGitHub, Subject: strconv.FormatInt(userID, 10)}, now)
}

// EndIdentitySignIns ends every session of the account accountID (and
// those of the GitHub user id names, saved before accounts): browsers'
// are deleted, connectors' are ended, and the account's sessions_ended
// moves to now and its sign-out count (sign_outs) goes up by one, so a
// connector sign-in approved before it is refused when its app collects
// it (SpendCode: its sign-out mark changed), as is a sign-in with GitHub
// begun before it (SaveSignIn). A person with no account yet (sessions
// saved before accounts) gets one here, made from id as at sign-in (its
// issuer the server's GitHub address), so sessions_ended is always
// recorded (#2096, #2102). One transaction.
func (db *DB) EndIdentitySignIns(ctx context.Context, accountID int64, id auth.Identity, now time.Time) (auth.EndedSignIns, error) {
	if id.Provider != auth.ProviderGitHub {
		return auth.EndedSignIns{}, errors.New("store: signing out everywhere needs a GitHub identity")
	}
	userID, err := strconv.ParseInt(id.Subject, 10, 64)
	if err != nil {
		return auth.EndedSignIns{}, errors.New("store: a GitHub identity's subject is its user ID")
	}
	var out auth.EndedSignIns
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		out = auth.EndedSignIns{}
		// SpendCode's and SaveSignIn's lock for each GitHub user of the
		// account (#2102: not only the one signing out), in order, so a
		// connector sign-in being collected now either commits first (and
		// is ended here) or sees the new mark (and is refused).
		users, err := accountGitHubUsers(ctx, tx, accountID, userID)
		if err != nil {
			return err
		}
		for _, u := range users {
			if err := lockGitHubUser(ctx, tx, oauthCodeLock, u); err != nil {
				return err
			}
		}
		if err := ensureConnectorAccount(ctx, tx, userID, id, now); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM sign_in_sessions WHERE `+signInsOf, accountID, userID)
		if err != nil {
			return err
		}
		out.Web = tag.RowsAffected()
		tag, err = tx.Exec(ctx, `UPDATE oauth_grants SET ended = true, last = NULL, last_at = NULL
			WHERE `+signInsOf+` AND NOT ended AND expires > $3`, accountID, userID, now)
		if err != nil {
			return err
		}
		out.Connector = tag.RowsAffected()
		_, err = tx.Exec(ctx, `UPDATE accounts SET sessions_ended = $3, sign_outs = sign_outs + 1 WHERE id = $1
			OR id IN (SELECT account_id FROM identities WHERE provider_config = $4 AND subject = $2::bigint::text)`,
			accountID, userID, now, auth.ProviderGitHub)
		return err
	})
	return out, err
}

// accountGitHubUsers is the GitHub user IDs (the lock keys, as SpendCode
// and SaveSignIn take them through lockGitHubUser) of the GitHub users of
// account accountID, with userID's, each once and in order, so two transactions taking several never wait on
// each other in a circle.
func accountGitHubUsers(ctx context.Context, tx pgx.Tx, accountID, userID int64) ([]int64, error) {
	keys := []int64{userID}
	if accountID != 0 {
		rows, err := tx.Query(ctx, `SELECT subject FROM identities WHERE account_id = $1 AND provider_config = $2`, accountID, auth.ProviderGitHub)
		if err != nil {
			return nil, err
		}
		subjects, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, err
		}
		for _, sub := range subjects {
			if u, err := strconv.ParseInt(sub, 10, 64); err == nil {
				keys = append(keys, u)
			}
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys), nil
}

// AccountSignIns lists the account's live sessions: browsers' first, then
// connectors', each newest first and at most maxListedSignIns.
func (db *DB) AccountSignIns(ctx context.Context, accountID, userID int64, now time.Time) ([]auth.SignIn, error) {
	rows, err := db.pool.Query(ctx, `SELECT id, created, LEAST(COALESCE(idle_until, expires), expires), device FROM sign_in_sessions
		WHERE `+signInsOf+` AND expires > $3 AND COALESCE(idle_until, expires) > $3 ORDER BY created DESC, id LIMIT $4`,
		accountID, userID, now, maxListedSignIns)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (auth.SignIn, error) {
		var s auth.SignIn
		return s, row.Scan(&s.ID, &s.Created, &s.Ends, &s.Where)
	})
	if err != nil {
		return nil, err
	}
	rows, err = db.pool.Query(ctx, `SELECT `+grantHash+`, created, expires, app FROM oauth_grants
		WHERE `+signInsOf+` AND NOT ended AND expires > $3 ORDER BY created DESC, id LIMIT $4`,
		accountID, userID, now, maxListedSignIns)
	if err != nil {
		return nil, err
	}
	conn, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (auth.SignIn, error) {
		s := auth.SignIn{Connector: true}
		return s, row.Scan(&s.ID, &s.Created, &s.Ends, &s.Where)
	})
	return append(out, conn...), err
}

// grantHash is the SQL for a connector sign-in's ID as the account page
// shows it (auth.SignIn.ID): the SHA-256 of its grant ID, in lowercase
// hex, as auth hashes a browser session's ID. The grant ID itself never
// leaves the server.
const grantHash = `encode(sha256(convert_to(id, 'UTF8')), 'hex')`

// EndConnectorSignIn ends the one live connector sign-in (an agent app's
// grant) of the account whose ID (auth.SignIn.ID, grantHash) is id, as
// AccountSignIns lists it: never another account's. Its access and
// refresh tokens stop at once on every server copy, which read the grant
// on each call (oauth.Server.Verify). It returns the sign-in it ended,
// so the page can name the app; found is false when id is none of the
// account's live connector sign-ins (it ended already, is someone else's,
// or never was), with nothing ended. The browser sign-ins and the
// account's other apps are left as they are, and the account's sign-out
// mark doesn't move: an app approved but not yet collected isn't this
// one.
func (db *DB) EndConnectorSignIn(ctx context.Context, accountID, userID int64, id string, now time.Time) (s auth.SignIn, found bool, err error) {
	s = auth.SignIn{Connector: true, ID: id}
	err = db.pool.QueryRow(ctx, `UPDATE oauth_grants SET ended = true, last = NULL, last_at = NULL
		WHERE `+signInsOf+` AND NOT ended AND expires > $3 AND `+grantHash+` = $4
		RETURNING created, expires, app`, accountID, userID, now, id).Scan(&s.Created, &s.Ends, &s.Where)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.SignIn{}, false, nil
	}
	if err != nil {
		return auth.SignIn{}, false, err
	}
	return s, true, nil
}

// signOuts is where an account stands with "Sign out everywhere": when
// it last did (nil: never) and how many times (the sign-out mark).
type signOuts struct {
	ended *time.Time
	count int64
}

// connectorAccount finds the account of the code host user userID, for a
// connector sign-in without its account's ID (a session saved before
// accounts, or a code made before codes carried it): its account and
// identity IDs (0, 0 when the person has none yet) and its signOuts. It
// matches the GitHub identity by its subject only: today a server has
// one GitHub address. Sign-ins that know their account use
// accountIdentity instead (#2102).
func connectorAccount(ctx context.Context, tx querier, userID int64) (account, identity int64, so signOuts, err error) {
	err = tx.QueryRow(ctx, `SELECT i.account_id, i.id, a.sessions_ended, a.sign_outs FROM identities i JOIN accounts a ON a.id = i.account_id
		WHERE i.provider_config = $1 AND i.subject = $2 ORDER BY i.linked_at DESC, i.id DESC LIMIT 1`,
		auth.ProviderGitHub, strconv.FormatInt(userID, 10)).Scan(&account, &identity, &so.ended, &so.count)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, signOuts{}, nil
	}
	return account, identity, so, err
}

// accountIdentity reads account (by its ID) for a connector sign-in of
// the GitHub user userID: the ID of that user's identity on the account
// and the account's signOuts. found is false when the account is gone or
// doesn't hold that identity (deleted, or unlinked since): the sign-in is
// then refused (fail closed).
func accountIdentity(ctx context.Context, tx querier, account, userID int64) (identity int64, so signOuts, found bool, err error) {
	err = tx.QueryRow(ctx, `SELECT i.id, a.sessions_ended, a.sign_outs FROM accounts a JOIN identities i ON i.account_id = a.id
		WHERE a.id = $1 AND i.provider_config = $2 AND i.subject = $3 ORDER BY i.id LIMIT 1`,
		account, auth.ProviderGitHub, strconv.FormatInt(userID, 10)).Scan(&identity, &so.ended, &so.count)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, signOuts{}, false, nil
	}
	return identity, so, err == nil, err
}

// ensureConnectorAccount makes the account of the GitHub user userID when
// none has their identity (sessions saved before accounts, or by an older
// copy), as at sign-in, so signing out everywhere has an account to
// record it on. It is made from id, whose issuer is the server's GitHub
// address (auth passes it, #2102): without one it refuses (fail closed)
// rather than guess. The name shown is id's (the login), else the login
// of the person's newest session.
func ensureConnectorAccount(ctx context.Context, tx pgx.Tx, userID int64, id auth.Identity, now time.Time) error {
	account, _, _, err := connectorAccount(ctx, tx, userID)
	if err != nil || account != 0 {
		return err
	}
	if id.Issuer == "" {
		return errors.New("store: can't make an account without the server's GitHub address")
	}
	display := id.Display
	if display == "" {
		display = strconv.FormatInt(userID, 10)
		err = tx.QueryRow(ctx, `SELECT login FROM sign_in_sessions WHERE user_id = $1 AND login <> '' ORDER BY created DESC, id LIMIT 1`,
			userID).Scan(&display)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	_, _, err = identityAccount(ctx, tx, auth.Identity{Provider: auth.ProviderGitHub, Issuer: id.Issuer,
		Subject: strconv.FormatInt(userID, 10), Display: display}, now)
	return err
}

// signOutMark is the sign-out mark (oauth.SignOutMarker) of account
// (0: none yet) that signed out everywhere so.count times. It counts
// rather than reading the time, so two sign-outs always give two marks
// (#2102). It names the account too, so a new account (after the old one
// was deleted, say) never brings an old mark back.
func signOutMark(account int64, so signOuts) string {
	if account == 0 {
		return "none"
	}
	return strconv.FormatInt(account, 10) + "#" + strconv.FormatInt(so.count, 10)
}

// SignOutMark returns the GitHub user userID's sign-out mark: it changes
// each time they sign out everywhere (oauth.SignOutMarker).
func (db *DB) SignOutMark(ctx context.Context, userID int64) (string, error) {
	account, _, so, err := connectorAccount(ctx, db.pool, userID)
	if err != nil {
		return "", err
	}
	return signOutMark(account, so), nil
}

// AccountSignOutMark returns account's sign-out mark, by its ID
// (oauth.AccountSignOutMarker): the one SpendCode compares for a grant
// with that Account. An account that's gone gets a mark no grant matches.
func (db *DB) AccountSignOutMark(ctx context.Context, account int64) (string, error) {
	var so signOuts
	err := db.pool.QueryRow(ctx, `SELECT sessions_ended, sign_outs FROM accounts WHERE id = $1`, account).Scan(&so.ended, &so.count)
	if errors.Is(err, pgx.ErrNoRows) {
		return "gone", nil
	}
	if err != nil {
		return "", err
	}
	return signOutMark(account, so), nil
}

// gitHubUserLockKey is the advisory lock key of a GitHub user's lock of the
// given kind (oauthCodeLock or oauthGrantLock): the whole 64-bit ID, never
// cut to 32 bits. Multiplying by an odd constant is a one-to-one map on 64
// bits, so two IDs never share a key under one kind. The xor with the kind
// only shifts the key, so the two kinds differ for one user; a clash with
// another one-key lock stays possible and only makes a transaction wait.
func gitHubUserLockKey(kind int32, userID int64) int64 {
	return int64(uint64(userID)*0x9e3779b97f4a7c15 ^ uint64(uint32(kind)))
}

// lockGitHubUser takes, in tx, the person's lock of the given kind:
// oauthCodeLock for the code lock (SpendCode, SaveSignIn, EndAccountSignIns
// and the first sign-in's lockIdentity), oauthGrantLock for addGrant.
func lockGitHubUser(ctx context.Context, tx pgx.Tx, kind int32, userID int64) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1::bigint)`, gitHubUserLockKey(kind, userID))
	return err
}
