package store

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/events"
)

// The operator's People pages (docs/design/operator/README.md, "Screens",
// "What an operator may see"). Saved data only: nothing here asks the code
// host, and nothing here reads an email address, a key or a secret.

// MaxOperatorAccounts is the most accounts one page of the list holds.
const MaxOperatorAccounts = 50

// operatorWorkspacesMax is the most workspaces one person's page lists.
const operatorWorkspacesMax = 50

// OperatorPerson is one account in the list.
type OperatorPerson struct {
	ID      int64
	Name    string
	Created time.Time
}

// OperatorAccounts lists accounts, newest first, one page at a time: at most
// limit (1 to MaxOperatorAccounts) whose ID is below before (0: from the
// newest). A q that isn't blank keeps the accounts whose name, or the
// login of one of their sign-ins, holds it (any case). The page is read by
// the primary key, so a long list costs no more per page.
func (db *DB) OperatorAccounts(ctx context.Context, q string, before int64, limit int) ([]OperatorPerson, error) {
	limit = min(max(limit, 1), MaxOperatorAccounts)
	q = strings.TrimSpace(q)
	pattern := "%" + likeEscaper.Replace(strings.ToLower(q)) + "%"
	rows, err := db.pool.Query(ctx, `SELECT a.id, a.display_name, a.created FROM accounts a
		WHERE ($1 = 0 OR a.id < $1)
		AND ($2 = '' OR lower(a.display_name) LIKE $3 ESCAPE '\'
			OR EXISTS (SELECT 1 FROM identities i WHERE i.account_id = a.id AND lower(i.display) LIKE $3 ESCAPE '\'))
		ORDER BY a.id DESC LIMIT $4`, before, q, pattern, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (OperatorPerson, error) {
		var p OperatorPerson
		err := row.Scan(&p.ID, &p.Name, &p.Created)
		p.Created = p.Created.UTC()
		return p, err
	})
}

// OperatorPersonWorkspace is where one person has a role given in
// Mergepace, and how far they got there. A step never reached is the zero
// time. Roles from the code host aren't saved, so they aren't here.
type OperatorPersonWorkspace struct {
	Owner, Role string
	// Keys is the access keys they made in it; Agents the agents they
	// added to its repositories.
	Keys, Agents int
	// Code, Agent, Taken and Merged are the earliest times of the steps
	// "a repository", "an agent", "a first task" and "a first merge"
	// across its repositories.
	Code, Agent, Taken, Merged time.Time
	// OnlyOwner: they are its Owner and Mergepace gave no other account
	// that role there. Owners from the code host aren't saved, so they
	// aren't counted.
	OnlyOwner bool
}

// OperatorIdentity is one GitHub sign-in of an account: the GitHub user
// ID and its login, which deleting the account goes by (Account). Never
// shown on a page.
type OperatorIdentity struct {
	UserID int64
	Login  string
}

// OperatorPersonDetail is one account's page.
type OperatorPersonDetail struct {
	OperatorPerson
	// SignIns is how they sign in, one entry for each way ("Code host", or
	// "Company sign-in"); never a login or an address.
	SignIns []string
	// LastSeen is their latest saved sign-in; zero when none is kept.
	LastSeen   time.Time
	Workspaces []OperatorPersonWorkspace
	// CodeHost are their sign-ins with the code host (GitHub), oldest
	// first; none for an account that signs in only through a company.
	CodeHost []OperatorIdentity
}

// OperatorPersonOf reads one account by ID; found is false for an ID no
// account has.
func (db *DB) OperatorPersonOf(ctx context.Context, id int64) (d OperatorPersonDetail, found bool, err error) {
	err = db.pool.QueryRow(ctx, `SELECT id, display_name, created FROM accounts WHERE id = $1`, id).Scan(&d.ID, &d.Name, &d.Created)
	if err == pgx.ErrNoRows {
		return d, false, nil
	}
	if err != nil {
		return d, false, err
	}
	d.Created = d.Created.UTC()

	rows, err := db.pool.Query(ctx, `SELECT provider_config, display, subject FROM identities WHERE account_id = $1 ORDER BY id LIMIT 20`, id)
	if err != nil {
		return d, true, err
	}
	var logins []string
	seen := map[string]bool{}
	for rows.Next() {
		var provider, login, subject string
		if err := rows.Scan(&provider, &login, &subject); err != nil {
			rows.Close()
			return d, true, err
		}
		way := "Company sign-in"
		if strings.EqualFold(provider, "github") {
			way = "Code host"
			logins = append(logins, strings.ToLower(login))
			if user, err := strconv.ParseInt(subject, 10, 64); err == nil && user > 0 {
				d.CodeHost = append(d.CodeHost, OperatorIdentity{UserID: user, Login: login})
			}
		}
		if !seen[way] {
			seen[way] = true
			d.SignIns = append(d.SignIns, way)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return d, true, err
	}

	var last *time.Time
	if err := db.pool.QueryRow(ctx, `SELECT max(created) FROM sign_in_sessions WHERE account_id = $1`, id).Scan(&last); err != nil {
		return d, true, err
	}
	if last != nil {
		d.LastSeen = last.UTC()
	}

	d.Workspaces, err = db.operatorPersonWorkspaces(ctx, id, logins)
	return d, true, err
}

// operatorPersonWorkspaces lists the workspaces where account has a role,
// with its keys, agents and steps in each.
func (db *DB) operatorPersonWorkspaces(ctx context.Context, account int64, logins []string) ([]OperatorPersonWorkspace, error) {
	rows, err := db.pool.Query(ctx, `SELECT lower(h.owner_login), max(CASE g.role WHEN 'owner' THEN 4 WHEN 'admin' THEN 3 WHEN 'member' THEN 2 ELSE 1 END),
			bool_or(g.role = 'owner' AND NOT EXISTS (SELECT 1 FROM grants o WHERE o.level = g.level AND o.level_id = g.level_id
				AND o.role = 'owner' AND NOT (o.grantee_kind = 'account' AND o.grantee = $1::text)))
		FROM grants g JOIN host_owners h ON g.level_id = h.host || ':' || h.owner_id
			OR g.level_id = (SELECT s.org_id::text FROM workspace_sources s WHERE s.host = h.host AND s.owner_id = h.owner_id)
		WHERE g.level = 'org' AND g.grantee_kind = 'account' AND g.grantee = $1::text AND h.owner_login <> ''
		GROUP BY lower(h.owner_login) ORDER BY lower(h.owner_login) LIMIT $2`, strconv.FormatInt(account, 10), operatorWorkspacesMax)
	if err != nil {
		return nil, err
	}
	roles := [...]string{"", "viewer", "member", "admin", "owner"}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (OperatorPersonWorkspace, error) {
		var w OperatorPersonWorkspace
		var rank int
		err := row.Scan(&w.Owner, &rank, &w.OnlyOwner)
		w.Role = roles[min(max(rank, 0), 4)]
		return w, err
	})
	if err != nil {
		return nil, err
	}
	for i := range out {
		w := &out[i]
		if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM agent_tokens WHERE maker_id = $1 AND lower(repo) LIKE $2 ESCAPE '\'`,
			account, likeEscaper.Replace(w.Owner)+"/%").Scan(&w.Keys); err != nil {
			return nil, err
		}
		if len(logins) > 0 {
			if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM agents_seen WHERE lower(repo) LIKE $2 ESCAPE '\' AND lower(accepted_by) = ANY($1)`,
				logins, likeEscaper.Replace(w.Owner)+"/%").Scan(&w.Agents); err != nil {
				return nil, err
			}
		}
		if err := db.operatorSteps(ctx, w); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// operatorSteps fills in how far a workspace got: the earliest time of each
// onboarding step across its repositories (one small grouped read).
func (db *DB) operatorSteps(ctx context.Context, w *OperatorPersonWorkspace) error {
	rows, err := db.pool.Query(ctx, `SELECT detail, min(at) FROM events
		WHERE lower(repo) LIKE $1 ESCAPE '\' AND kind = $2 AND detail IN ($3, $4, $5, $6)
		GROUP BY detail`, likeEscaper.Replace(w.Owner)+"/%", events.OnboardingStep,
		events.OnboardingCode, events.OnboardingAgent, events.OnboardingTaskTaken, events.OnboardingFirstMerge)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var step string
		var at time.Time
		if err := rows.Scan(&step, &at); err != nil {
			return err
		}
		switch step {
		case events.OnboardingCode:
			w.Code = at.UTC()
		case events.OnboardingAgent:
			w.Agent = at.UTC()
		case events.OnboardingTaskTaken:
			w.Taken = at.UTC()
		case events.OnboardingFirstMerge:
			w.Merged = at.UTC()
		}
	}
	return rows.Err()
}

// OperatorRole is one role given in Mergepace on a workspace.
type OperatorRole struct {
	Account int64
	Name    string
	Role    string
}

// OperatorWorkspacePeople lists the roles given in Mergepace to accounts on
// the workspace owner (any case), the highest role first, at most limit
// (1 to MaxOperatorAccounts). Roles from the code host aren't saved.
func (db *DB) OperatorWorkspacePeople(ctx context.Context, owner string, limit int) ([]OperatorRole, error) {
	limit = min(max(limit, 1), MaxOperatorAccounts)
	rows, err := db.pool.Query(ctx, `SELECT a.id, a.display_name, g.role FROM grants g
		JOIN accounts a ON a.id::text = g.grantee
		WHERE g.level = 'org' AND g.grantee_kind = 'account'
		AND g.level_id IN (SELECT host || ':' || owner_id FROM host_owners WHERE lower(owner_login) = $1
			UNION SELECT s.org_id::text FROM host_owners h JOIN workspace_sources s ON s.host = h.host AND s.owner_id = h.owner_id WHERE lower(h.owner_login) = $1)
		ORDER BY CASE g.role WHEN 'owner' THEN 4 WHEN 'admin' THEN 3 WHEN 'member' THEN 2 ELSE 1 END DESC, a.id
		LIMIT $2`, strings.ToLower(strings.TrimSpace(owner)), limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (OperatorRole, error) {
		var r OperatorRole
		err := row.Scan(&r.Account, &r.Name, &r.Role)
		return r, err
	})
}
