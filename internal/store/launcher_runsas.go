package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
)

// SetLauncherRunsAs gives repo's launcher id, which runs as no one yet, the
// GitHub login (and its account ID) its runs sign in as, and makes that
// person its maker (created_by and created_by_id), so its reviewer starts
// can get their approval key (#2908: the Setup page's "Use my account for
// the reviewer launchers"). It changes nothing else, so it can't undo a
// pause, a tier change or a broken mark saved at the same time, and it
// changes only a launcher whose runs_as is still empty: one given a login
// meanwhile, by anyone, keeps it. It reports whether a launcher changed.
func (db *DB) SetLauncherRunsAs(ctx context.Context, repo, id, login string, accountID int64) (bool, error) {
	login = strings.TrimSpace(login)
	if login == "" || strings.ContainsFunc(login, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return false, fmt.Errorf("the login is empty or has control characters")
	}
	if accountID <= 0 {
		return false, fmt.Errorf("the account ID must be above 0")
	}
	tag, err := db.pool.Exec(ctx, `UPDATE launchers
		SET runs_as = $3, runs_as_id = $4, created_by = $3, created_by_id = $4
		WHERE lower(repo) = lower($1) AND id = $2 AND runs_as = ''`,
		repo, id, login, accountID)
	return tag.RowsAffected() > 0, err
}

// SetLauncherAdderID keeps accountID as the account of launcher id's
// maker (created_by_id) for a launcher saved before makers' account IDs
// were kept (#5342): from then on its maker's access is checked by that ID
// alone, so the login passing to someone else can't keep it working. With
// runsAsToo it also keeps accountID as its runs_as account (runs_as_id)
// when it runs as the same login and has no account ID for it yet. It
// changes only a launcher whose created_by_id is still 0 and whose maker
// is still login (any case): a non-zero ID is never overwritten, so of two
// server copies the first to save wins. It matches the launcher by its ID
// alone, so a launcher set at an organization or project level is kept
// too. It reports whether a launcher changed.
func (db *DB) SetLauncherAdderID(ctx context.Context, id, login string, accountID int64, runsAsToo bool) (bool, error) {
	login = strings.TrimSpace(login)
	if login == "" {
		return false, fmt.Errorf("the login is empty")
	}
	if accountID <= 0 {
		return false, fmt.Errorf("the account ID must be above 0")
	}
	tag, err := db.pool.Exec(ctx, `UPDATE launchers SET created_by_id = $3,
			runs_as_id = CASE WHEN $4::boolean AND runs_as_id = 0 AND runs_as <> '' AND lower(btrim(runs_as)) = lower($2)
				THEN $3 ELSE runs_as_id END
		WHERE id = $1 AND created_by_id = 0 AND lower(btrim(created_by)) = lower($2)`,
		id, login, accountID, runsAsToo)
	return tag.RowsAffected() > 0, err
}

// LauncherChange is what Team › How agents start › Change saves for one
// launcher (#3310): its roles (Roles[0] becomes its role), its tier, the
// login (and account ID, 0 when not read) its runs sign in as, and, when
// Sealed is set, its new sealed secret. By and ByID are who saved it: when
// RunsAs changes they become the launcher's maker (created_by and
// created_by_id), as SetLauncherRunsAs does, since the approval keys of
// its runs are made in the maker's name. URL, when set and not the
// launcher's address now, is its new address (#843): only with a new
// Sealed, so the secret it had is never sent to another address. Check it
// with its kind (launcher.Kind.CheckURL) first: the store only checks it
// is a plain https:// address.
//
// Automatic (Team › Change › Tier › Automatic, #1362) saves the tier as
// standard and marks it as nobody's pick, so its size is read from its
// runs again; Tier must then be standard. PickTier marks Tier as a
// person's pick even when it is the tier saved now (Standard picked over
// Automatic). With neither, a change of the tier counts as picked and
// saving the same tier keeps the mark as it is (migration 0222).
type LauncherChange struct {
	Roles     []launcher.Role
	Tier      string
	Automatic bool
	PickTier  bool
	RunsAs    string
	RunsAsID  int64
	URL       string
	By        string
	ByID      int64
	// Sealed is the new secret, sealed under the launcher's ID; nil keeps
	// the one it has.
	Sealed []byte
	At     time.Time
}

// ChangeLauncher saves to on repo's launcher id in one transaction, and
// only while the launcher is still as from says (the roles it serves, its
// tier, its runs_as login, its address and, when a secret is given, its
// sealed secret): a launcher removed or changed meanwhile, by anyone, is
// left as it is and ok is false. A new address without a new secret is
// refused (ErrAddressNeedsSecret). It changes nothing else, so it can't undo a pause or a
// broken mark saved at the same time.
func (db *DB) ChangeLauncher(ctx context.Context, repo, id string, from launcher.Launcher, to LauncherChange) (ok bool, err error) {
	if len(to.Roles) == 0 {
		return false, fmt.Errorf("a launcher needs at least one role")
	}
	for _, r := range to.Roles {
		if !r.Valid() {
			return false, fmt.Errorf("%q isn't a role a launcher can serve", string(r))
		}
	}
	if to.Tier == "" || !launcher.ValidTier(to.Tier) {
		return false, fmt.Errorf("the tier must be \"light\", \"standard\" or \"strong\"")
	}
	if to.Automatic && (to.Tier != "standard" || to.PickTier) {
		return false, fmt.Errorf("an automatic tier is saved as \"standard\" and is nobody's pick")
	}
	to.RunsAs = strings.TrimSpace(to.RunsAs)
	if strings.ContainsFunc(to.RunsAs+to.By, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return false, fmt.Errorf("the login has control characters")
	}
	if to.Sealed != nil {
		if err := secret.CheckSealed(to.Sealed); err != nil {
			return false, err
		}
	}
	to.URL = strings.TrimSpace(to.URL)
	if to.URL == "" {
		to.URL = from.URL
	}
	if to.URL != from.URL {
		if to.Sealed == nil {
			return false, ErrAddressNeedsSecret
		}
		// The launcher's own address check (Validate), on this address.
		addr := from
		addr.URL, addr.Secret, addr.Sealed = to.URL, "", []byte{1}
		if err := addr.Validate(); err != nil {
			return false, err
		}
	}
	roles := roleNames(to.Roles)
	if len(roles) == 1 {
		roles = roleNames(nil) // one role: kept in role alone, as SaveLauncher does
	}
	moved := !strings.EqualFold(to.RunsAs, strings.TrimSpace(from.RunsAs))
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE launchers SET role = $6, roles = $7, tier = $8, runs_as = $9,
				runs_as_id = CASE WHEN $10 THEN $11 ELSE runs_as_id END,
				created_by = CASE WHEN $10 THEN $12 ELSE created_by END,
				created_by_id = CASE WHEN $10 THEN $13 ELSE created_by_id END,
				url = $15,
				tier_picked = CASE WHEN $16 THEN false WHEN $17 THEN true ELSE tier_picked END
			WHERE lower(repo) = lower($1) AND id = $2 AND level_kind = 'repo'
				AND (CASE WHEN cardinality(roles) = 0 THEN ARRAY[role] ELSE roles END) = $3::text[]
				AND (CASE WHEN tier = '' THEN 'standard' ELSE tier END) = $4
				AND lower(runs_as) = lower($5)
				AND url = $14`,
			repo, id, roleNames(from.Serves()), launcher.TierOf(from), strings.TrimSpace(from.RunsAs),
			string(to.Roles[0]), roles, to.Tier, to.RunsAs, moved, to.RunsAsID, to.By, to.ByID, from.URL, to.URL, to.Automatic, to.PickTier)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errLauncherMoved
		}
		if to.Sealed == nil {
			return nil
		}
		set := jsonMap(map[string]SecretSet{"secret": {At: to.At, By: to.By}})
		tag, err = tx.Exec(ctx, `UPDATE connections SET sealed_secret = $3, secrets_set = $4, changed_by = $5, changed = $6
			WHERE id = $1 AND launcher_id = $1 AND sealed_secret IS NOT DISTINCT FROM $2`,
			id, from.Sealed, to.Sealed, set, to.By, to.At)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errLauncherMoved
		}
		return nil
	})
	if errors.Is(err, errLauncherMoved) {
		return false, nil
	}
	return err == nil, err
}

// ErrAddressNeedsSecret refuses a ChangeLauncher that gives a launcher a
// new address without a new secret: the one it has is never sent to
// another address.
var ErrAddressNeedsSecret = errors.New("a new address needs a new token or secret in the same change")

// errLauncherMoved ends ChangeLauncher's transaction when the launcher
// isn't as it was read any more.
var errLauncherMoved = errors.New("the launcher changed meanwhile")
