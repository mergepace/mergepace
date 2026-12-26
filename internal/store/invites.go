package store

// Invite links (#4362, part 4b of #981; docs/design/access/README.md,
// "Invite links" and "Data"): one role at one workspace (level kind
// levels.Org), given to the first signed-in person who accepts the link.
// A project's invites were moved to its workspace, at most Member
// (migration 0214_workspace_roles.sql, #808). Migration
// 0140_invites.sql says what each column holds. A link is a credential:
// its token is returned once, by MakeInvite, and only its hash is kept.
// This file keeps them, and each one made, withdrawn or accepted adds its
// audit entry in the same transaction. The access check and the People
// API (part 4d) decide who may make or withdraw one (only an Owner makes
// an Admin link) and, once organizations have their own sign-in, require
// it when accepting.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/invitemail"
	"github.com/mergepace/mergepace/internal/levels"
)

// MaxOpenInvites is the most open (unused, not withdrawn, not expired)
// invites one level has.
const MaxOpenInvites = 20

// InviteLifetime is how long an invite works after it is made.
const InviteLifetime = 7 * 24 * time.Hour

// inviteKeep is how long a level keeps an invite after it was used,
// withdrawn or expired (the audit keeps the history), so a level's rows
// stay bounded.
const inviteKeep = 30 * 24 * time.Hour

// inviteTokenBytes is how many random bytes an invite's token has: 256
// bits, above the design's 128.
const inviteTokenBytes = 32

// inviteTokenPrefix starts every invite token, so one is easy to tell
// from other secrets.
const inviteTokenPrefix = "mpi_"

// maxInviteToken caps the token AcceptInvite hashes, in bytes.
const maxInviteToken = 200

// Why an invite can't be made or accepted, in plain words. None of them
// carries the token.
var (
	ErrInvitesFull       = fmt.Errorf("There are already %d open invite links here, the most there can be. Withdraw one first.", MaxOpenInvites)
	ErrInviteUnknown     = errors.New("This invite link isn't one Mergepace knows. Check you copied all of it, or ask for a new one.")
	ErrInviteUsed        = errors.New("This invite link was already used. Ask whoever sent it for a new one.")
	ErrInviteWithdrawn   = errors.New("This invite link was withdrawn. Ask whoever sent it for a new one.")
	ErrInviteExpired     = errors.New("This invite link has expired: links work for 7 days. Ask whoever sent it for a new one.")
	ErrInviteHigherRole  = errors.New("You already have a higher role here, so this invite link would change nothing. It stays open for someone else.")
	ErrInviteMakerGone   = errors.New("Your account was deleted, so no invite link was made. Sign in again to make one.")
	errInviteOwner       = errors.New("An invite link can't give Owner. Give Owner to a named login or group instead.")
	errInviteRoleUnknown = errors.New("An invite link gives viewer, member or admin. Pick one.")
)

// Invite is one invite's row, without its token or the token's hash.
type Invite struct {
	ID      int64
	Level   levels.Kind // levels.Org
	LevelID string
	// Role is GrantViewer, GrantMember or GrantAdmin.
	Role string
	// By made it at Created; it stops working at Expires.
	By      Who
	Created time.Time
	Expires time.Time
	// UsedBy is the account ID that accepted it at UsedAt; empty while
	// unused, and once that account is deleted (UsedAt stays: it is still
	// used).
	UsedBy string
	UsedAt time.Time
	// WithdrawnAt is when it was withdrawn; zero while not.
	WithdrawnAt time.Time
	// SealedAddress is the address an open invite was emailed to, sealed
	// (InviteAddressSealID); nil for a link made to copy, and once the
	// invite is used, withdrawn or cleaned up.
	SealedAddress []byte
	// AddressSeal is what SealedAddress was sealed for when that isn't
	// the invite's own level: an invite moved from a project keeps its
	// address sealed as it was (never opened to move it). "" for the
	// level's own (InviteAddressSealID).
	AddressSeal string
	// LevelName is the code account's login, as the audit names the
	// level; set only by AcceptInvite ("" when not kept).
	LevelName string
}

// AddressSealID is what inv's SealedAddress opens with (secret.Sealer's
// id): the level it was sealed for.
func (inv Invite) AddressSealID() string {
	if inv.AddressSeal != "" {
		return inv.AddressSeal
	}
	return InviteAddressSealID(inv.Level, inv.LevelID)
}

// InviteAccept is who accepts an invite, and when: their account and the
// code host account they are signed in with (its stable ID, as a grant
// needs, and its login, for the audit).
type InviteAccept struct {
	Account        int64
	CodeHost       string
	CodeHostUserID string
	Login          string
	At             time.Time
}

// auditInvite adds the audit entry what for inv, by who, in tx.
func auditInvite(ctx context.Context, tx pgx.Tx, who Who, inv Invite, what, summary string) (levels.Ref, error) {
	ref, err := grantLevelRef(ctx, tx, inv.Level, inv.LevelID)
	if err != nil {
		return levels.Ref{}, err
	}
	return ref, addAudit(ctx, tx, who, ref, what, summary)
}

// checkInviteRole refuses a role an invite can't give: Owner, or one that
// isn't a role (fail closed).
func checkInviteRole(role string) error {
	switch role {
	case GrantViewer, GrantMember, GrantAdmin:
		return nil
	case GrantOwner:
		return errInviteOwner
	}
	return errInviteRoleUnknown
}

// inviteTokenHash is what is stored for token: its SHA-256, in lowercase
// hex.
func inviteTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// newInviteToken makes a token: inviteTokenPrefix and inviteTokenBytes
// random bytes from crypto/rand, base64url without padding.
func newInviteToken() string {
	b := make([]byte, inviteTokenBytes)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand doesn't fail on supported systems
	}
	return inviteTokenPrefix + base64.RawURLEncoding.EncodeToString(b)
}

func invitesLockKey(level levels.Kind, levelID string) int64 {
	h := fnv.New64a()
	h.Write([]byte("mergepace invites " + string(level) + " " + levelID))
	return int64(h.Sum64())
}

const inviteCols = `id, level, level_id, role, by, by_login, created, expires, used_by, used_at, withdrawn_at, address, address_seal`

func scanInvite(row pgx.Row) (Invite, error) {
	var inv Invite
	var level string
	var usedBy *string
	var usedAt, withdrawnAt *time.Time
	err := row.Scan(&inv.ID, &level, &inv.LevelID, &inv.Role, &inv.By.ID, &inv.By.Login,
		&inv.Created, &inv.Expires, &usedBy, &usedAt, &withdrawnAt, &inv.SealedAddress, &inv.AddressSeal)
	inv.Level = levels.Kind(level)
	if usedBy != nil {
		inv.UsedBy = *usedBy
	}
	if usedAt != nil {
		inv.UsedAt = *usedAt
	}
	if withdrawnAt != nil {
		inv.WithdrawnAt = *withdrawnAt
	}
	return inv, err
}

// MakeInvite makes an invite giving role at the level, by who at now, and
// returns it with its token: the only time the token is returned (only
// its hash is stored). It expires InviteLifetime after now. role is
// viewer, member or admin, never owner; the level is refused
// ErrInvitesFull when it already has MaxOpenInvites open invites, and
// ErrInviteMakerGone when by's account is gone (deleted, or never
// signed in). The
// level's invites that ended more than 30 days ago are removed. It is in
// the audit log, written in the same transaction.
func (db *DB) MakeInvite(ctx context.Context, level levels.Kind, levelID, role string, by Who, now time.Time) (Invite, string, error) {
	made, err := db.makeInvites(ctx, level, levelID, role, by, now, [][]byte{nil}, nil)
	if err != nil {
		return Invite{}, "", err
	}
	return made[0].Invite, made[0].Token, nil
}

// MadeInvite is an invite just made, with its token: the only time it is
// returned.
type MadeInvite struct {
	Invite
	Token string
}

// InviteAddressSealID is what an emailed invite's address is sealed for
// (secret.Sealer's id): the level, so it opens nowhere else.
func InviteAddressSealID(level levels.Kind, levelID string) string {
	return "invite-address:" + string(level) + ":" + levelID
}

// lockInviteSends locks, in tx and until it ends, what MakeEmailInvites
// counts in invite_sends: the workspace's sends, then the person's, always
// in that order so two sends never wait on each other in a cycle. Two
// sends for other workspaces and other people never wait at all; two for
// one workspace, or by one person, can't both take its last places of a
// day.
func lockInviteSends(ctx context.Context, tx pgx.Tx, workspace, person string) error {
	for _, key := range []string{"workspace " + workspace, "person " + person} {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "invite_sends:"+key); err != nil {
			return err
		}
	}
	return nil
}

// MakeEmailInvites makes one invite as MakeInvite does for each of sealed,
// the addresses they will be emailed to (InviteAddressSealID), all or
// none, and counts them for workspace (the level key of the workspace) and
// by. Past a limit it is refused with an invitemail.Refusal: more than
// invitemail.AtOnce, more open than fit here, or more than invitemail.ADay
// in a day.
//
// check, when given, is run in the transaction with the level's open
// invites, after the level is locked: two sends at once to one address
// can't both pass it. Its error refuses the send and is returned as is.
func (db *DB) MakeEmailInvites(ctx context.Context, level levels.Kind, levelID, role, workspace string, sealed [][]byte, by Who, now time.Time, check func(open []Invite) error) ([]MadeInvite, error) {
	switch {
	case len(sealed) == 0:
		return nil, invitemail.ErrNone
	case len(sealed) > invitemail.AtOnce:
		return nil, invitemail.ErrMany
	case workspace == "":
		return nil, errors.New("Invites sent by email need their workspace.")
	}
	for _, a := range sealed {
		if len(a) == 0 {
			return nil, errors.New("An invite sent by email needs its address, sealed.")
		}
	}
	return db.makeInvites(ctx, level, levelID, role, by, now, sealed, func(tx pgx.Tx, now time.Time) error {
		if check != nil {
			open, err := openInvites(ctx, tx, level, levelID, now)
			if err != nil {
				return err
			}
			if err := check(open); err != nil {
				return err
			}
		}
		if err := lockInviteSends(ctx, tx, workspace, by.ID); err != nil {
			return err
		}
		var here, theirs int
		if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE workspace = $1), count(*) FILTER (WHERE person = $2)
			FROM invite_sends WHERE at > $3 AND (workspace = $1 OR person = $2)`,
			workspace, by.ID, now.Add(-invitemail.Day)).Scan(&here, &theirs); err != nil {
			return err
		}
		if err := invitemail.Room(len(sealed), here, theirs); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO invite_sends (workspace, person, at) SELECT $1, $2, $3 FROM generate_series(1, $4::int)`,
			workspace, by.ID, now, len(sealed))
		return err
	})
}

// CleanInviteAddresses clears the address of every invite that is no
// longer open at now, and deletes the counts of emails older than a day.
func (db *DB) CleanInviteAddresses(ctx context.Context, now time.Time) (int64, error) {
	tag, err := db.pool.Exec(ctx, `UPDATE invites SET address = NULL WHERE address IS NOT NULL
		AND (used_at IS NOT NULL OR withdrawn_at IS NOT NULL OR expires <= $1)`, now.UTC())
	if err != nil {
		return 0, err
	}
	_, err = db.pool.Exec(ctx, `DELETE FROM invite_sends WHERE at <= $1`, now.Add(-invitemail.Day).UTC())
	return tag.RowsAffected(), err
}

// makeInvites makes one invite for each of addresses (nil for a link to
// copy) in one transaction; MakeInvite says how. more, when given, runs in
// it once they fit, and may refuse.
func (db *DB) makeInvites(ctx context.Context, level levels.Kind, levelID, role string, by Who, now time.Time, addresses [][]byte, more func(pgx.Tx, time.Time) error) ([]MadeInvite, error) {
	if err := checkGrantLevel(level, levelID); err != nil {
		return nil, err
	}
	if err := checkInviteRole(role); err != nil {
		return nil, err
	}
	if err := by.check(); err != nil {
		return nil, err
	}
	if by.ID == "" {
		return nil, errors.New("An invite link is made by a signed-in person. Sign in again.")
	}
	if len(by.ID) > maxGrantField || len(by.Login) > maxGrantField {
		return nil, fmt.Errorf("Who made an invite link is at most %d characters.", maxGrantField)
	}
	if now.IsZero() {
		return nil, errors.New("An invite link needs when it was made.")
	}
	now = now.UTC()
	var out []MadeInvite
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		// The maker's account first (#4772), before any other lock:
		// DeleteAccount locks the same rows before it withdraws their open
		// links, so one made while it runs is either refused here or
		// committed before it looks, and withdrawn by it.
		if err := lockInviteMaker(ctx, tx, by); err != nil {
			return err
		}
		keys, err := lockWorkspaceKeys(ctx, tx, level, levelID, invitesLockKey)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM invites WHERE level = $1 AND level_id = ANY($2)
			AND (used_at < $3 OR withdrawn_at < $3 OR expires < $3)`,
			string(level), keys, now.Add(-inviteKeep)); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM invites WHERE level = $1 AND level_id = ANY($2)
			AND used_at IS NULL AND withdrawn_at IS NULL AND expires > $3`,
			string(level), keys, now).Scan(&n); err != nil {
			return err
		}
		if n >= MaxOpenInvites {
			return ErrInvitesFull
		}
		if free := MaxOpenInvites - n; len(addresses) > free {
			return invitemail.NoRoom(free, MaxOpenInvites)
		}
		if more != nil {
			if err := more(tx, now); err != nil {
				return err
			}
		}
		key, err := peopleKey(ctx, tx, level, levelID)
		if err != nil {
			return err
		}
		for _, address := range addresses {
			token := newInviteToken()
			// Sealed for the key asked, which isn't always the one kept under.
			seal := ""
			if address != nil && key != levelID {
				seal = InviteAddressSealID(level, levelID)
			}
			inv, err := scanInvite(tx.QueryRow(ctx, `INSERT INTO invites (level, level_id, role, token_hash, by, by_login, created, expires, address, address_seal)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING `+inviteCols,
				string(level), key, role, inviteTokenHash(token), by.ID, by.Login, now, now.Add(InviteLifetime), address, seal))
			if err != nil {
				return err
			}
			how := "open for 7 days."
			if address != nil {
				how = "open for 7 days, to send by email."
			}
			if _, err := auditInvite(ctx, tx, by, inv, "invite made",
				fmt.Sprintf("Made an invite link for the %s role, %s", roleTitle(inv.Role), how)); err != nil {
				return err
			}
			out = append(out, MadeInvite{Invite: inv, Token: token})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// accountIdentities selects, for a lock, the sign-in methods of the account
// whose code host account ID is $1 (as text: invites.by, Who.ID), the
// rows DeleteAccount deletes with the account.
const accountIdentities = `SELECT id FROM identities WHERE provider_config = 'github' AND subject = $1`

// lockInviteMaker locks, in tx and until it ends, the sign-in methods of
// by's account so DeleteAccount can't delete it meanwhile, and refuses
// with ErrInviteMakerGone when there are none: the account was deleted
// after the request was signed in (#4772), or was never one (fail
// closed).
func lockInviteMaker(ctx context.Context, tx pgx.Tx, by Who) error {
	tag, err := tx.Exec(ctx, accountIdentities+` FOR SHARE`, by.ID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrInviteMakerGone
	}
	return nil
}

// WithdrawInvite withdraws the level's invite id at now, so it can't be
// accepted. ok is false when the level has no such open invite (it was
// used, withdrawn, has expired, is another level's, or never was), with
// nothing changed. by is who withdraws it; it is in the audit log,
// written in the same transaction.
func (db *DB) WithdrawInvite(ctx context.Context, level levels.Kind, levelID string, id int64, by Who, now time.Time) (Invite, bool, error) {
	if err := checkGrantLevel(level, levelID); err != nil {
		return Invite{}, false, err
	}
	if err := by.check(); err != nil {
		return Invite{}, false, err
	}
	if by.ID == "" {
		return Invite{}, false, errors.New("An invite link is withdrawn by a signed-in person. Sign in again.")
	}
	if now.IsZero() {
		return Invite{}, false, errors.New("Withdrawing an invite link needs when.")
	}
	var inv Invite
	found := false
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		keys, err := workspaceKeys(ctx, tx, level, levelID)
		if err != nil {
			return err
		}
		inv, err = scanInvite(tx.QueryRow(ctx, `UPDATE invites SET withdrawn_at = $4, address = NULL
			WHERE id = $3 AND level = $1 AND level_id = ANY($2)
			AND used_at IS NULL AND withdrawn_at IS NULL AND expires > $4
			RETURNING `+inviteCols, string(level), keys, id, now.UTC()))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		_, err = auditInvite(ctx, tx, by, inv, "invite withdrawn",
			fmt.Sprintf("Withdrew an invite link for the %s role made by %s.", roleTitle(inv.Role), inv.By.Login))
		return err
	})
	if err != nil || !found {
		return Invite{}, false, err
	}
	return inv, true, nil
}

// inviteWithdrawnGone is the audit summary of an open invite link for
// role withdrawn because whoever made it deleted their account (#4758).
func inviteWithdrawnGone(role string) string {
	return fmt.Sprintf("Withdrew an invite link for the %s role: whoever made it deleted their account.", roleTitle(role))
}

// OpenInvites returns the level's open invites at now, oldest first: the
// workspace's whole list, whichever of its keys is asked (grantLevelKeys).
// They never carry a token or its hash.
func (db *DB) OpenInvites(ctx context.Context, level levels.Kind, levelID string, now time.Time) ([]Invite, error) {
	if err := checkGrantLevel(level, levelID); err != nil {
		return nil, err
	}
	var out []Invite
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) (err error) {
		out, err = openInvites(ctx, tx, level, levelID, now)
		return err
	})
	return out, err
}

// openInvites is OpenInvites, in tx.
func openInvites(ctx context.Context, tx pgx.Tx, level levels.Kind, levelID string, now time.Time) ([]Invite, error) {
	keys, err := workspaceKeys(ctx, tx, level, levelID)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT `+inviteCols+` FROM invites
		WHERE level = $1 AND level_id = ANY($2) AND used_at IS NULL AND withdrawn_at IS NULL AND expires > $3
		ORDER BY created, id`, string(level), keys, now.UTC())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Invite, error) { return scanInvite(row) })
}

// AcceptInvite accepts the invite whose token is token for who, and adds
// its grant to who's account, in one transaction: one update that
// succeeds only while the invite is unused, not withdrawn and not expired
// marks it used, so of two accepts at once only one gives a grant. It
// returns the invite as used (with LevelName) and the grant's change; the
// grant is made by the invite's maker, and the accept is in the audit log
// by who, written in the same transaction. It is refused with ErrInviteUnknown,
// ErrInviteUsed, ErrInviteWithdrawn or ErrInviteExpired, and with
// ErrInviteHigherRole when who already has a higher role at the level
// (accepting never lowers a role; the invite stays open). Any refusal
// leaves the invite as it was.
func (db *DB) AcceptInvite(ctx context.Context, token string, who InviteAccept) (Invite, GrantChange, error) {
	if who.Account <= 0 {
		return Invite{}, GrantChange{}, errors.New("An invite link is accepted while signed in. Sign in, then open the link again.")
	}
	if who.At.IsZero() {
		return Invite{}, GrantChange{}, errors.New("Accepting an invite link needs when.")
	}
	accepter := Who{ID: who.CodeHostUserID, Login: who.Login}
	if accepter.ID == "" || accepter.check() != nil {
		return Invite{}, GrantChange{}, errors.New("An invite link is accepted while signed in. Sign in, then open the link again.")
	}
	if !inviteTokenShape(token) {
		return Invite{}, GrantChange{}, ErrInviteUnknown
	}
	at := who.At.UTC()
	hash := inviteTokenHash(token)
	var inv Invite
	var change GrantChange
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		var err error
		inv, err = scanInvite(tx.QueryRow(ctx, `UPDATE invites SET used_by = $2, used_at = $3, address = NULL
			WHERE token_hash = $1 AND used_at IS NULL AND withdrawn_at IS NULL AND expires > $3
			RETURNING `+inviteCols, hash, strconv.FormatInt(who.Account, 10), at))
		if errors.Is(err, pgx.ErrNoRows) {
			return inviteRefusal(ctx, tx, hash, at)
		}
		if err != nil {
			return err
		}
		// The invite's role at its level, checked as any grant is (fail
		// closed: a row with a role an invite can't give gives nothing).
		if err := checkInviteRole(inv.Role); err != nil {
			return err
		}
		g := Grant{Level: inv.Level, LevelID: inv.LevelID, GranteeKind: GranteeAccount,
			Grantee: strconv.FormatInt(who.Account, 10), CodeHost: who.CodeHost, CodeHostUserID: who.CodeHostUserID,
			Role: inv.Role, By: inv.By, At: at}
		if err := g.check(); err != nil {
			return err
		}
		change, err = addGrantTx(ctx, tx, g, true, GrantOwner)
		if errors.Is(err, errGrantWouldLower) {
			return ErrInviteHigherRole
		}
		if err != nil {
			return err
		}
		ref, err := auditInvite(ctx, tx, accepter, inv, "invite accepted",
			fmt.Sprintf("Accepted an invite link from %s for the %s role.", inv.By.Login, roleTitle(inv.Role)))
		inv.LevelName = ref.Name
		return err
	})
	if err != nil {
		return Invite{}, GrantChange{}, err
	}
	return inv, change, nil
}

// inviteTokenShape reports whether token could be an invite's token: it
// has the prefix and isn't too long to hash.
func inviteTokenShape(token string) bool {
	return token != "" && len(token) <= maxInviteToken && strings.HasPrefix(token, inviteTokenPrefix)
}

// inviteClosed says why inv can't be accepted at at (used, withdrawn or
// expired), or nil while it is open.
func inviteClosed(inv Invite, at time.Time) error {
	switch {
	case !inv.UsedAt.IsZero():
		return ErrInviteUsed
	case !inv.WithdrawnAt.IsZero():
		return ErrInviteWithdrawn
	case !inv.Expires.After(at):
		return ErrInviteExpired
	}
	return nil
}

// inviteRefusal says why the invite with hash can't be accepted at at.
func inviteRefusal(ctx context.Context, tx pgx.Tx, hash string, at time.Time) error {
	inv, err := scanInvite(tx.QueryRow(ctx, `SELECT `+inviteCols+` FROM invites WHERE token_hash = $1`, hash))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrInviteUnknown
	case err != nil:
		return err
	}
	if err := inviteClosed(inv, at); err != nil {
		return err
	}
	// Open after all: the update lost to a change this read doesn't see.
	// Refuse rather than guess (fail closed); a new try decides again.
	return errors.New("Accepting this invite link didn't go through. Open the link and try again.")
}

// InvitePreview is what an open invite gives, before it is accepted: the
// invite (with LevelName) and how many repositories its level has, whose
// settings, stats and task titles its role shows. ReposKnown is false
// when they can't be counted: a code account whose name isn't stored
// (its repositories are kept by name), so Repos 0 never stands for "not
// known".
type InvitePreview struct {
	Invite     Invite
	Repos      int
	ReposKnown bool
}

// PreviewInvite reads the invite whose token is token as it is at now,
// changing nothing (a read-only transaction): its level (with its name),
// its role and the number of repositories at its level, the code
// account's repositories that hold a place on this server. It is refused as AcceptInvite would be, with
// ErrInviteUnknown, ErrInviteUsed, ErrInviteWithdrawn or
// ErrInviteExpired, so it tells nothing about a link that isn't open,
// and nothing without the token.
func (db *DB) PreviewInvite(ctx context.Context, token string, now time.Time) (InvitePreview, error) {
	if !inviteTokenShape(token) {
		return InvitePreview{}, ErrInviteUnknown
	}
	if now.IsZero() {
		return InvitePreview{}, errors.New("Looking at an invite link needs when.")
	}
	var out InvitePreview
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		inv, err := scanInvite(tx.QueryRow(ctx, `SELECT `+inviteCols+` FROM invites WHERE token_hash = $1`, inviteTokenHash(token)))
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return ErrInviteUnknown
		case err != nil:
			return err
		}
		if err := inviteClosed(inv, now.UTC()); err != nil {
			return err
		}
		// Fail closed, as AcceptInvite: a row with a role an invite can't
		// give shows nothing.
		if err := checkInviteRole(inv.Role); err != nil {
			return err
		}
		ref, err := grantLevelRef(ctx, tx, inv.Level, inv.LevelID)
		if err != nil {
			return err
		}
		inv.LevelName = ref.Name
		if ref.Name != "" {
			out.ReposKnown = true
			err = tx.QueryRow(ctx, `SELECT count(*) FROM org_repos WHERE freed IS NULL
				AND CASE WHEN strpos($2, ':') = 0 THEN org_id::text = lower($2) ELSE org = $1 END`,
				strings.ToLower(ref.Name), inv.LevelID).Scan(&out.Repos)
		}
		out.Invite = inv
		return err
	})
	if err != nil {
		return InvitePreview{}, err
	}
	return out, nil
}
