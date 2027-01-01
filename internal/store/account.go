package store

// "Delete my account" (#1905; docs/design/trust, section 13): what
// Mergepace keeps about one person goes, and history keeps what happened
// with DeletedAccount in place of their login. The web side deletes in
// three steps, each safe to run again, while the person is still signed
// in: the launchers and integration connections they added, with their
// sealed secrets, first (DeleteAccountLaunchers), then their keys are cancelled (through the
// key list, so every server copy refuses them at once), then the rest
// (DeleteAccount), which signs them out everywhere.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
)

// DeletedAccount is what history shows in place of a deleted account's
// login. It has spaces, so no login on the code host can be it.
const DeletedAccount = "a deleted account"

// Account is the person whose data is deleted: their account ID on the
// code host and their login now.
type Account struct {
	ID    int64
	Login string
}

// valid says a has both an ID and a login: without either, nothing is
// deleted (an empty login would match the rows nobody made).
func (a Account) valid() bool {
	return a.ID > 0 && strings.TrimSpace(a.Login) != "" && !strings.EqualFold(a.Login, DeletedAccount)
}

var errNoAccount = errors.New("no account to delete: both its ID and its login are needed")

// AccountDeleted counts what DeleteAccount removed or renamed.
type AccountDeleted struct {
	// SignIns are sign-ins with the code host on this server.
	SignIns int64
	// Connections are the connector's sign-ins and codes, and keys made
	// for the person waiting to be shown once.
	Connections int64
	// Personal are notifications, followed pull requests, what they chose
	// to be emailed, their address and the links sent for it, the
	// repositories they looked at, the roles given to them and a CI
	// launcher they asked for that wasn't added yet.
	Personal int64
	// Renamed are the rows of history that now show DeletedAccount.
	Renamed int64
	// Invites are the open invite links they made, now withdrawn.
	Invites int64
}

// DeleteAccountLaunchers deletes the launchers the person added (by
// their account ID, created_by_id), their sealed secrets with them, and
// returns them with the secrets left out, so the caller can cancel each
// one's CI start keys and record the removal. Launchers saved before IDs
// were kept (created_by_id 0) are deleted by the login that added them
// only when loginIsTheirs: the caller read from the code host that the
// login belongs to the person's account now. Otherwise they stay
// (OldAccountLaunchers lists them), since the login may have been
// someone else's then. The integration connections they added (by
// added_by_id) go too, with their sealed secrets (docs/design/access,
// "Company-only accounts": "its connections removed"). Run it before
// anything else of DeleteAccount's: sealed secrets go first.
func (db *DB) DeleteAccountLaunchers(ctx context.Context, a Account, loginIsTheirs bool) ([]launcher.Launcher, error) {
	if !a.valid() {
		return nil, errNoAccount
	}
	var list []launcher.Launcher
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		// Their pending CI offer first, so no server copy adds a launcher
		// in their name after this.
		if _, err := tx.Exec(ctx, accountCIOffers, a.ID, a.Login); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, accountConnections, a.ID); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `DELETE FROM launchers
			WHERE `+accountLaunchersWhere+`
			RETURNING `+launcherColumns, a.ID, a.Login, loginIsTheirs)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, scanLauncher)
		return err
	})
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].Sealed = nil
	}
	return list, nil
}

// MaxAccountRepoLaunchers caps AccountRepoLaunchers' list.
const MaxAccountRepoLaunchers = 500

// accountLaunchersWhere is the launchers DeleteAccountLaunchers deletes
// for account ID $1 and login $2 ($3: the login is theirs).
const accountLaunchersWhere = `created_by_id = $1 OR ($3 AND created_by_id = 0 AND lower(created_by) = lower($2) AND created_by <> '')`

// AccountRepoLaunchers lists, with their secrets left out, every launcher
// set at a repository where a has one that DeleteAccountLaunchers would
// delete (with the same loginIsTheirs): everyone's there, not only a's, so
// the caller can judge what deleting a's makes looser in each (#4944).
// Ordered by repository, then oldest first; at most
// MaxAccountRepoLaunchers, and cut says there were more (the last
// repository may then be listed only in part).
func (db *DB) AccountRepoLaunchers(ctx context.Context, a Account, loginIsTheirs bool) (list []launcher.Launcher, cut bool, err error) {
	return db.accountRepoLaunchers(ctx, a, loginIsTheirs, MaxAccountRepoLaunchers)
}

func (db *DB) accountRepoLaunchers(ctx context.Context, a Account, loginIsTheirs bool, limit int) ([]launcher.Launcher, bool, error) {
	if !a.valid() {
		return nil, false, errNoAccount
	}
	rows, err := db.pool.Query(ctx, `SELECT `+launcherColumns+` FROM launchers
		WHERE level_kind = 'repo' AND lower(repo) IN (SELECT lower(repo) FROM launchers WHERE level_kind = 'repo' AND (`+accountLaunchersWhere+`))
		ORDER BY lower(repo), created, id LIMIT $4`, a.ID, a.Login, loginIsTheirs, limit+1)
	if err != nil {
		return nil, false, err
	}
	list, err := pgx.CollectRows(rows, scanLauncher)
	if err != nil {
		return nil, false, err
	}
	cut := len(list) > limit
	if cut {
		list = list[:limit]
	}
	for i := range list {
		list[i].Sealed = nil
	}
	return list, cut, nil
}

// MaxOldAccountLaunchers caps OldAccountLaunchers' list.
const MaxOldAccountLaunchers = 50

// OldAccountLaunchers lists, with their secrets left out, the launchers
// saved before IDs were kept (created_by_id 0) by a's login: at most
// MaxOldAccountLaunchers, oldest first, and how many there are in all
// (more than listed when the list is cut). They are the person's only if
// the login was theirs then, which Mergepace can't tell when the login
// now belongs to another account.
func (db *DB) OldAccountLaunchers(ctx context.Context, a Account) ([]launcher.Launcher, int, error) {
	return db.oldAccountLaunchers(ctx, a, MaxOldAccountLaunchers)
}

func (db *DB) oldAccountLaunchers(ctx context.Context, a Account, limit int) ([]launcher.Launcher, int, error) {
	if !a.valid() {
		return nil, 0, errNoAccount
	}
	const where = ` FROM launchers WHERE created_by_id = 0 AND lower(created_by) = lower($1) AND created_by <> ''`
	rows, err := db.pool.Query(ctx, `SELECT `+launcherColumns+where+` ORDER BY created, id LIMIT $2`, a.Login, limit)
	if err != nil {
		return nil, 0, err
	}
	list, err := pgx.CollectRows(rows, scanLauncher)
	if err != nil {
		return nil, 0, err
	}
	for i := range list {
		list[i].Sealed = nil
	}
	total := len(list)
	if total == limit {
		if err := db.pool.QueryRow(ctx, `SELECT count(*)`+where, a.Login).Scan(&total); err != nil {
			return nil, 0, err
		}
	}
	return list, total, nil
}

// accountCIOffers deletes the CI launchers the person asked Mergepace to
// add once their workflow lands ("Add agents › CI"): $1 is the account ID,
// $2 the login (for offers saved without an ID).
const accountCIOffers = `DELETE FROM ci_launcher_offers
	WHERE account_id = $1 OR (account_id = 0 AND lower(login) = lower($2) AND login <> '')`

// accountConnections deletes the integration connections the person
// added, their sealed secrets with them: $1 is the account ID. Every
// connection is added signed in, so each keeps its adder's ID.
const accountConnections = `DELETE FROM connections WHERE added_by_id = $1`

// accountInvitesUsed takes the person's Mergepace account ID out of the
// invite links they accepted (#4419): $1 is the code host account ID, the
// Mergepace account found through it, so it runs before the account goes.
// used_at stays, so each link stays used and can't be accepted again.
const accountInvitesUsed = `UPDATE invites SET used_by = '' WHERE used_by IN
	(SELECT account_id::text FROM identities WHERE provider_config = 'github' AND subject = $1::bigint::text)`

// PageEventKinds are the kinds of events whose agent is a person's login
// (events.ByPersonKinds), for renaming them in server memory too. In the
// database, DeleteAccount finds them by by_person, saved on each row.
func PageEventKinds() []string { return events.ByPersonKinds() }

// accountDeletes are DeleteAccount's deletes: $1 is the account ID.
var accountDeletes = []string{
	`DELETE FROM sign_in_sessions WHERE user_id = $1`,
	`DELETE FROM oauth_grants WHERE user_id = $1`,
	`DELETE FROM oauth_codes WHERE user_id = $1`,
	`DELETE FROM new_keys WHERE user_id = $1`,
	`DELETE FROM notifications WHERE person = $1`,
	`DELETE FROM notification_reads WHERE person = $1`,
	`DELETE FROM pr_follows WHERE person = $1`,
	`DELETE FROM email_choices WHERE person = $1`,
	`DELETE FROM email_asks WHERE person = $1`,
	`DELETE FROM repo_viewers WHERE person = $1`,
	// The reports they sent, with their messages (#860): each is its own
	// operator case, and the report and its messages go with it.
	`DELETE FROM operator_cases WHERE id IN (SELECT case_id FROM operator_reports WHERE person = $1)`,
	// Invites they emailed in the last day still count for the workspace
	// (invitemail.ADay), without who sent them.
	`UPDATE invite_sends SET person = '' WHERE person = $1::bigint::text`,
	// The roles given to their account (#4372): by its Mergepace account
	// ID, read before the account goes.
	`DELETE FROM grants WHERE grantee_kind = 'account' AND grantee IN
		(SELECT account_id::text FROM identities WHERE provider_config = 'github' AND subject = $1::bigint::text)`,
	// The account and its sign-in methods (#978): signing in again later
	// makes a new one. The company groups kept with it (account_groups,
	// #1639) go with it.
	`DELETE FROM accounts WHERE id IN (SELECT account_id FROM identities WHERE provider_config = 'github' AND subject = $1::bigint::text)`,
}

// accountRenames are DeleteAccount's history rows that name the person:
// @id is the account ID, @id_text the same as text (the levels tables keep
// it so), @login the login and @gone DeletedAccount. IDs stay, and so do
// every claim's agent name and the login of the key behind it (events.maker
// on claim_granted): the merge rules compare them (a reviewer's key or
// connector approval against the builder's, web's prBuilders), so taking
// them out would let more through. Only the login shown elsewhere goes.
var accountRenames = []string{
	// Who made a key: by account ID, or by login for keys saved before
	// IDs were kept. changed moves, so every copy reads the row again.
	`UPDATE agent_tokens SET made_by = @gone, changed = now()
		WHERE (maker_id = @id OR (maker_id = 0 AND lower(made_by) = lower(@login) AND made_by <> '')) AND made_by <> @gone`,
	`UPDATE agent_tokens SET cancelled_by = @gone, changed = now()
		WHERE (cancelled_by_id = @id OR (cancelled_by_id = 0 AND lower(cancelled_by) = lower(@login) AND cancelled_by <> '')) AND cancelled_by <> @gone`,
	// What the person did on a page (an event's agent is their login
	// then), only for the kinds that name a person (by_person, set on
	// insert from events.ByPerson; rows an older copy writes get it from
	// migration 0107's trigger): an agent's bare name may equal the login,
	// and its events aren't the person's. An event that keeps an account
	// ID (account_id, #2335) is the person's only by that ID, whatever its
	// agent reads, so someone signing in again with the same login keeps
	// their new events; one without (0: saved before IDs were kept, or by
	// an older copy) by the login, as before. by_person keeps the
	// events_by_person_account and events_by_person indexes in use.
	`UPDATE events SET agent = CASE WHEN agent LIKE '% (access key)' THEN @gone || ' (access key)' ELSE @gone END
		WHERE by_person AND account_id = @id AND agent <> @gone AND agent <> @gone || ' (access key)'`,
	`UPDATE events SET agent = @gone WHERE by_person AND account_id = 0 AND lower(agent) = lower(@login)`,
	`UPDATE events SET agent = @gone || ' (access key)' WHERE by_person AND account_id = 0 AND lower(agent) = lower(@login || ' (access key)')`,
	// Who changed someone else's integration, and set its secrets (the
	// ones they added are gone already, DeleteAccountLaunchers; no
	// account ID is kept for these, so by login).
	`UPDATE connections SET added_by = @gone WHERE lower(added_by) = lower(@login) AND added_by <> ''`,
	`UPDATE connections SET changed_by = @gone WHERE lower(changed_by) = lower(@login) AND changed_by <> ''`,
	`UPDATE connections SET revoked_by = @gone WHERE lower(revoked_by) = lower(@login) AND revoked_by <> ''`,
	// Who moved a reference's pin by a push (shown on Report only; no
	// merge rule or access check reads it).
	`UPDATE agent_references SET push_by = @gone WHERE lower(push_by) = lower(@login) AND push_by <> ''`,
	// Who added or changed a skill, and who kept or removed it, in its
	// Needs-you item (skill_reviews, #179; logins only).
	`UPDATE skill_reviews SET by_login = @gone WHERE lower(by_login) = lower(@login) AND by_login <> ''`,
	`UPDATE skill_reviews SET decided_by = @gone WHERE lower(decided_by) = lower(@login) AND decided_by <> ''`,
	// Who tested a connection, in its read and write log (#980).
	`UPDATE connection_log SET by_login = @gone WHERE lower(by_login) = lower(@login) AND by_login <> ''`,
	`UPDATE connections SET secrets_set = (SELECT jsonb_object_agg(k, CASE WHEN lower(v->>'by') = lower(@login) THEN jsonb_set(v, '{by}', to_jsonb(@gone::text)) ELSE v END) FROM jsonb_each(secrets_set) AS e(k, v))
		WHERE EXISTS (SELECT 1 FROM jsonb_each(secrets_set) AS e(k, v) WHERE lower(v->>'by') = lower(@login))`,
	// Settings and the audit list.
	`UPDATE audit SET by_login = @gone WHERE by_id = @id_text AND by_login <> @gone`,
	`UPDATE level_settings SET updated_by_login = @gone WHERE updated_by_id = @id_text AND updated_by_login <> @gone`,
	`UPDATE level_settings_history SET by_login = @gone WHERE by_id = @id_text AND by_login <> @gone`,
	// Who gave a role (grants.by is their ID, the way the levels tables
	// keep it), and who pressed "Hand it out again" (a login only).
	`UPDATE grants SET by_login = @gone WHERE by = @id_text AND by_login <> @gone`,
	// Who made an invite link (invites.by is their ID, as grants keep it;
	// #4419): open, used or withdrawn.
	`UPDATE invites SET by_login = @gone WHERE by = @id_text AND by_login <> @gone`,
	`UPDATE task_round_marks SET reset_by = @gone WHERE lower(reset_by) = lower(@login) AND reset_by <> ''`,
	`UPDATE projects SET made_by_login = @gone WHERE made_by_id = @id_text AND made_by_login <> @gone`,
	`UPDATE deleted_projects SET made_by_login = @gone WHERE made_by_id = @id_text AND made_by_login <> @gone`,
	`UPDATE deleted_projects SET deleted_by_login = @gone WHERE deleted_by_id = @id_text AND deleted_by_login <> @gone`,
	// Who made an organization, and who linked a code account to one.
	`UPDATE workspaces SET made_by_login = @gone WHERE made_by_id = @id_text AND made_by_login <> @gone`,
	`UPDATE workspace_sources SET linked_by_login = @gone WHERE linked_by_id = @id_text AND linked_by_login <> @gone`,
	// Usage they sent or ignored. The starts their connector called in on
	// keep the login (launcher_starts.mcp_login): StartsKeepOtherAccount
	// compares it with a launcher's runs_as to catch a login that changed
	// hands, so renaming it would loosen that check.
	`UPDATE usage_reports SET login = @gone WHERE lower(login) = lower(@login) AND login <> ''`,
	`UPDATE usage_runs SET login = @gone WHERE lower(login) = lower(@login) AND login <> ''`,
	`UPDATE usage_reports SET ignored_by = @gone WHERE lower(ignored_by) = lower(@login) AND ignored_by <> ''`,
	// Who stopped a run on the Agents page (#1020): by account ID, as
	// every stop made signed in keeps it. The stop itself stays.
	`UPDATE launcher_starts SET stopped_by = @gone WHERE stopped_by_id = @id AND stopped_by <> @gone`,
	// Agents seen: who accepted one, and the login behind its latest call
	// (shown only; acceptance is accepted_at, and the next call writes
	// the caller's login again).
	`UPDATE agents_seen SET accepted_by = @gone WHERE lower(accepted_by) = lower(@login) AND accepted_by <> ''`,
	`UPDATE agents_seen SET login = @gone WHERE lower(login) = lower(@login) AND login <> ''`,
	// Who of the team answered a report (#860; a login only).
	`UPDATE operator_report_messages SET by_login = @gone WHERE from_team AND lower(by_login) = lower(@login) AND by_login <> @gone`,
}

// DeleteAccount deletes, in one transaction, the person's sign-ins on
// this server (so they are signed out on every copy), the connector's
// sign-ins and codes, keys waiting to be shown, their notifications,
// followed pull requests, email choice, address and the links sent for
// it, and the roles given to their account, withdraws the invite links
// they made that are still open (#4758: a link made by a
// deleted account gives nothing), takes their account out of the invite
// links they accepted, and puts DeletedAccount in place of their login in
// history (invite links they made, and the audit lines that name them,
// included). Their access keys are cancelled before (through the key
// list), not here. Running it again finds nothing more to do. Signing in
// again later starts a new account.
func (db *DB) DeleteAccount(ctx context.Context, a Account) (AccountDeleted, error) {
	var out AccountDeleted
	if !a.valid() {
		return out, errNoAccount
	}
	args := pgx.NamedArgs{"id": a.ID, "id_text": strconv.FormatInt(a.ID, 10), "login": a.Login, "gone": DeletedAccount}
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		out = AccountDeleted{}
		// Their account's sign-in methods first (#4772): an invite link
		// being made by them now (MakeInvite locks the same rows, FOR
		// SHARE) commits before this goes on, so it is withdrawn below, or
		// waits and is refused once the account is gone.
		if _, err := tx.Exec(ctx, accountIdentities+` FOR UPDATE`, args["id_text"]); err != nil {
			return err
		}
		// The open invite links they made next: each update waits for an
		// accept or a withdraw of the same link running now, so the audit
		// line that one writes is there for renameAuditSummaries below.
		n, err := withdrawAccountInvites(ctx, tx, args)
		out.Invites += n
		if err != nil {
			return err
		}
		// The names the audit lines show them by, read before their
		// account and their invites' logins go.
		names, err := accountNames(ctx, tx, a, args)
		if err != nil {
			return err
		}
		n, err = renameAuditSummaries(ctx, tx, names)
		out.Renamed += n
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, accountInvitesUsed, a.ID)
		if err != nil {
			return err
		}
		out.Renamed += tag.RowsAffected()
		for i, q := range accountDeletes {
			tag, err := tx.Exec(ctx, q, a.ID)
			if err != nil {
				return err
			}
			switch {
			case i == 0:
				out.SignIns += tag.RowsAffected()
			case i < 4:
				out.Connections += tag.RowsAffected()
			default:
				out.Personal += tag.RowsAffected()
			}
		}
		// An offer saved since DeleteAccountLaunchers (another browser).
		tag, err = tx.Exec(ctx, accountCIOffers, a.ID, a.Login)
		if err != nil {
			return err
		}
		out.Personal += tag.RowsAffected()
		for _, q := range accountRenames {
			tag, err := tx.Exec(ctx, q, args)
			if err != nil {
				return err
			}
			out.Renamed += tag.RowsAffected()
		}
		n, err = renameMergeApprovals(ctx, tx, a.Login)
		out.Renamed += n
		if err != nil {
			return err
		}
		n, err = renameAccountSettings(ctx, tx, a.Login)
		out.Renamed += n
		if err != nil {
			return err
		}
		n, err = clearReferencesAddedBy(ctx, tx, args["id_text"].(string))
		out.Renamed += n
		return err
	})
	return out, err
}

// clearReferencesAddedBy clears, in tx, who added each reference (#4540):
// added_by, the account ID, in the references table and in every
// repository's saved settings. The references stay, with their pins. Each
// changed settings row's version and the counter of changes move, so every
// server copy reads the rows again. It returns the rows changed.
func clearReferencesAddedBy(ctx context.Context, tx pgx.Tx, id string) (int64, error) {
	tag, err := tx.Exec(ctx, `UPDATE agent_references SET added_by = '' WHERE added_by = $1`, id)
	if err != nil {
		return 0, err
	}
	n := tag.RowsAffected()
	tag, err = tx.Exec(ctx, `UPDATE repo_settings SET version = version + 1,
			settings = jsonb_set(settings, '{agent_references}', (
				SELECT jsonb_agg(CASE WHEN jsonb_typeof(e) = 'object' AND e->>'added_by' = $1 THEN e - 'added_by' ELSE e END ORDER BY k)
				FROM jsonb_array_elements(settings->'agent_references') WITH ORDINALITY AS t(e, k)))
		WHERE jsonb_typeof(settings->'agent_references') = 'array'
			AND EXISTS (SELECT 1 FROM jsonb_array_elements(settings->'agent_references') e
				WHERE jsonb_typeof(e) = 'object' AND e->>'added_by' = $1)`, id)
	if err != nil {
		return n, err
	}
	if tag.RowsAffected() > 0 {
		if err := bumpSettingsChanges(ctx, tx); err != nil {
			return n, err
		}
	}
	return n + tag.RowsAffected(), nil
}

// withdrawAccountInvites withdraws, in tx, the invite links the person
// made (invites.by is their ID, @id_text) that are unused and not
// withdrawn, so accepting one is refused with ErrInviteWithdrawn. The
// ones still open each get an audit line, by the server, naming no one;
// expired ones are withdrawn too, without one, so a clock a little behind
// the database's can't take one for open. It returns how many were open.
func withdrawAccountInvites(ctx context.Context, tx pgx.Tx, args pgx.NamedArgs) (int64, error) {
	rows, err := tx.Query(ctx, `UPDATE invites SET withdrawn_at = now(), address = NULL
		WHERE by = @id_text AND used_at IS NULL AND withdrawn_at IS NULL AND expires > now()
		RETURNING `+inviteCols, args)
	if err != nil {
		return 0, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Invite, error) { return scanInvite(r) })
	if err != nil {
		return 0, err
	}
	var n int64
	for _, inv := range list {
		if _, err := auditInvite(ctx, tx, ServerWho, inv, "invite withdrawn", inviteWithdrawnGone(inv.Role)); err != nil {
			return n, err
		}
		n++
	}
	_, err = tx.Exec(ctx, `UPDATE invites SET withdrawn_at = now(), address = NULL
		WHERE by = @id_text AND used_at IS NULL AND withdrawn_at IS NULL`, args)
	return n, err
}

// accountNames are the names the audit's summaries can show the person
// by: their login now, the logins their invite links were made under
// (logins can change) and the name their account shows (their login at
// their last sign-in), read in tx before any of them goes.
func accountNames(ctx context.Context, tx pgx.Tx, a Account, args pgx.NamedArgs) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT by_login FROM invites WHERE by = @id_text AND by_login <> @gone AND by_login <> ''
		UNION SELECT display_name FROM accounts WHERE display_name <> '' AND id IN
			(SELECT account_id FROM identities WHERE provider_config = 'github' AND subject = @id_text)`, args)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	names := []string{a.Login}
	for _, n := range list {
		n = strings.TrimSpace(n)
		if n == "" || strings.EqualFold(n, DeletedAccount) || strings.ContainsAny(n, " \t") {
			continue // a name with a space isn't a login, and can't be told apart in a summary
		}
		dup := false
		for _, m := range names {
			dup = dup || strings.EqualFold(m, n)
		}
		if !dup {
			names = append(names, n)
		}
	}
	return names, nil
}

// auditSummaryNames are the audit summaries that name a person, by the
// entry's what (invites.go and grants.go write them): the name sits
// between the two groups, so only that place is rewritten and a login
// that only starts like the person's is left alone.
var auditSummaryNames = map[string]*regexp.Regexp{
	"invite withdrawn": regexp.MustCompile(`^(Withdrew an invite link for the [A-Za-z]+ role made by )(\S+)(\.)$`),
	"invite accepted":  regexp.MustCompile(`^(Accepted an invite link from )(\S+)( for the [A-Za-z]+ role\.)$`),
	"role given":       regexp.MustCompile(`^(Gave )(\S+)( the [A-Za-z]+ role\.)$`),
	"role removed":     regexp.MustCompile(`^(Removed )(\S+)('s [A-Za-z]+ role\.)$`),
	"role changed":     regexp.MustCompile(`^(Changed )(\S+)('s role from [A-Za-z]+ to [A-Za-z]+\.)$`),
}

// renameAuditSummary puts DeletedAccount in place of the name in summary
// when the entry is one that names a person (auditSummaryNames) and the
// name is one of names, ignoring case. changed is false otherwise.
func renameAuditSummary(what, summary string, names []string) (string, bool) {
	re, ok := auditSummaryNames[what]
	if !ok {
		return summary, false
	}
	m := re.FindStringSubmatch(summary)
	if m == nil {
		return summary, false
	}
	for _, n := range names {
		if strings.EqualFold(m[2], n) {
			return m[1] + DeletedAccount + m[3], true
		}
	}
	return summary, false
}

// renameAuditSummaries puts DeletedAccount in place of names in the
// audit summaries that name a person (renameAuditSummary), in tx (#4758:
// who made an invite link, who was given a role). Who made each entry is
// by_login, renamed by accountRenames. It returns the rows changed.
func renameAuditSummaries(ctx context.Context, tx pgx.Tx, names []string) (int64, error) {
	whats := make([]string, 0, len(auditSummaryNames))
	for w := range auditSummaryNames {
		whats = append(whats, w)
	}
	lower := make([]string, len(names))
	for i, n := range names {
		lower[i] = strings.ToLower(n)
	}
	rows, err := tx.Query(ctx, `SELECT id, what, summary FROM audit
		WHERE what = ANY($1) AND EXISTS (SELECT 1 FROM unnest($2::text[]) AS n WHERE strpos(lower(summary), n) > 0)
		ORDER BY id FOR UPDATE`, whats, lower)
	if err != nil {
		return 0, err
	}
	type row struct {
		id            int64
		what, summary string
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var x row
		return x, r.Scan(&x.id, &x.what, &x.summary)
	})
	if err != nil {
		return 0, err
	}
	var n int64
	for _, x := range list {
		s, changed := renameAuditSummary(x.what, x.summary, names)
		if !changed {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE audit SET summary = $2 WHERE id = $1`, x.id, s); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// renameMergeApprovals puts events.MergeDeletedName in place of login in
// the approvals of every merge record's Detail, in tx (#4390): the format
// is events.MergeDetail's, so events.RenameMergeApprovals rewrites it. It
// returns the rows changed.
func renameMergeApprovals(ctx context.Context, tx pgx.Tx, login string) (int64, error) {
	rows, err := tx.Query(ctx, `SELECT id, detail FROM events
		WHERE kind = $1 AND strpos(lower(detail), lower($2)) > 0 ORDER BY id FOR UPDATE`, events.MergeRecorded, login)
	if err != nil {
		return 0, err
	}
	type row struct {
		id     int64
		detail string
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var x row
		return x, r.Scan(&x.id, &x.detail)
	})
	if err != nil {
		return 0, err
	}
	var n int64
	for _, x := range list {
		d, changed := events.RenameMergeApprovals(x.detail, login)
		if !changed {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE events SET detail = $2 WHERE id = $1`, x.id, d); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// settingsByKeys are the keys of a repository's saved settings
// (settings.Settings) that name who did something: who saved them last,
// who paused everything, who resumed merging after a bad merge. Each
// agent pause in paused_agents has a "by" too.
var settingsByKeys = [][]string{{"updated_by"}, {"paused", "by"}, {"merge_stop", "ended_by"}}

// renameAccountSettings puts DeletedAccount in place of login (or
// "<login> (access key)") in every repository's saved settings, in tx,
// keeping every other key as it is (a row this version can't read
// included). Each changed row's version and the counter of changes move,
// so every server copy reads the rows again. It returns the rows changed.
func renameAccountSettings(ctx context.Context, tx pgx.Tx, login string) (int64, error) {
	rows, err := tx.Query(ctx, `SELECT repo, settings FROM repo_settings
		WHERE strpos(lower(settings::text), lower($1)) > 0 ORDER BY repo FOR UPDATE`, login)
	if err != nil {
		return 0, err
	}
	type row struct {
		repo string
		b    []byte
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var x row
		return x, r.Scan(&x.repo, &x.b)
	})
	if err != nil {
		return 0, err
	}
	var n int64
	for _, x := range list {
		b, changed, err := renameSettingsBy(x.b, login)
		if err != nil {
			// A row that isn't a JSON object is left as it is: no copy
			// can read it, so it shows no one.
			continue
		}
		if !changed {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE repo_settings SET settings = $2, version = version + 1 WHERE repo = $1`, x.repo, b); err != nil {
			return n, err
		}
		n++
	}
	if n > 0 {
		return n, bumpSettingsChanges(ctx, tx)
	}
	return 0, nil
}

// renameSettingsBy is renameAccountSettings for one row's JSON: changed
// is false when no key named login.
func renameSettingsBy(raw []byte, login string) ([]byte, bool, error) {
	var top map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&top); err != nil {
		return nil, false, err
	}
	changed := false
	rename := func(m map[string]any, key string) {
		v, ok := m[key].(string)
		if !ok {
			return
		}
		switch {
		case strings.EqualFold(v, login):
			m[key] = DeletedAccount
		case strings.EqualFold(v, login+accessKeySuffix):
			m[key] = DeletedAccount + accessKeySuffix
		default:
			return
		}
		changed = true
	}
	for _, path := range settingsByKeys {
		m := top
		for _, k := range path[:len(path)-1] {
			m, _ = m[k].(map[string]any)
		}
		if m != nil {
			rename(m, path[len(path)-1])
		}
	}
	if list, ok := top["paused_agents"].([]any); ok {
		for _, p := range list {
			if m, ok := p.(map[string]any); ok {
				rename(m, "by")
			}
		}
	}
	if !changed {
		return raw, false, nil
	}
	b, err := json.Marshal(top)
	return b, true, err
}

// accessKeySuffix ends the name an access key's pause is made by
// ("<login> (access key)", web's apiPauseBy).
const accessKeySuffix = " (access key)"
