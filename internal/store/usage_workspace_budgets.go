package store

// Workspace budgets: a usage budget a workspace keeps for a chosen set of
// its repositories (#805; docs/design/workspace/README.md, "Moving today's
// data across", step 3). Each is one project's shared budget as it was
// when projects became groups (migration 0212_workspace_budgets): its ID
// is that project's, its repositories that project's then. A repository
// added to the project later doesn't join it, and one whose code account
// isn't linked to the workspace doesn't count in it.
//
// Its usage is kept in usage_buckets under level kind BudgetShared and its
// ID, and its open reservations are matched by the repositories it holds
// (or, made before their key was known, by the project they were made in,
// project_key, which is its ID): this period's spend and open
// reservations kept.

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
)

// BudgetShared is the budget level kind of a workspace budget (levels.Ref
// Kind SharedKind in a chain's budgets).
const BudgetShared = string(levels.Shared)

// SharedKind is the kind a workspace budget's level has in the budgets in
// force (levels.LevelBudget.Level): its ID is the budget's, its Name the
// budget's name.
const SharedKind = levels.Shared

// MaxRepoWorkspaceBudgets caps the workspace budgets read for one
// repository (after the move it is in at most one).
const MaxRepoWorkspaceBudgets = 20

// MaxWorkspaceBudgets caps the workspace budgets listed for one workspace.
const MaxWorkspaceBudgets = 1000

// WorkspaceBudget is one workspace budget.
type WorkspaceBudget struct {
	ID          string
	WorkspaceID string
	Name        string
	Budgets     settings.Budgets
	Version     int64
	// MovedFrom is "project" for one moved from a project.
	MovedFrom string
	// Repos are the names of the repositories it holds, for display,
	// sorted; only WorkspaceBudgetsOf fills them.
	Repos []string
}

// Ref is the budget as a level of the budgets in force.
func (b WorkspaceBudget) Ref() levels.Ref {
	return levels.Ref{Kind: SharedKind, ID: b.ID, Name: b.Name}
}

// decodeBudgets reads a workspace budget's stored budgets. One that can't
// be read is an error, never no budget (fail closed).
func decodeBudgets(id string, raw []byte) (settings.Budgets, error) {
	d, ok := levels.Lookup(levels.UsageBudgets)
	if !ok {
		return nil, errors.New("usage budgets aren't a known setting")
	}
	v, err := decodeValue(d, raw)
	if err != nil {
		return nil, fmt.Errorf("The workspace budget %s can't be read (%v), so Mergepace starts no work it counts in. Ask a workspace admin to set it again.", id, err)
	}
	b, _ := v.(settings.Budgets)
	if err := b.Validate(); err != nil {
		return nil, fmt.Errorf("The workspace budget %s can't be used (%v), so Mergepace starts no work it counts in. Ask a workspace admin to set it again.", id, err)
	}
	return b, nil
}

// readRepoWorkspaceBudgets is the workspace budgets repo counts in, in tx:
// those that hold it, of the workspace its code account is linked to now.
func readRepoWorkspaceBudgets(ctx context.Context, tx pgx.Tx, repo Repository) ([]WorkspaceBudget, error) {
	rows, err := tx.Query(ctx, `SELECT b.id::text, b.workspace_id::text, b.name, b.budgets, b.version, b.moved_from
		FROM workspace_budget_repos r JOIN workspace_budgets b ON b.id = r.budget_id
		JOIN workspace_sources s ON s.org_id = b.workspace_id AND s.host = $1 AND s.owner_id = $3
		WHERE r.host = $1 AND r.repo_id = $2 ORDER BY b.id LIMIT `+fmt.Sprint(MaxRepoWorkspaceBudgets),
		repo.Host, repo.RepoID, repo.OwnerID)
	if err != nil {
		return nil, err
	}
	return collectWorkspaceBudgets(rows)
}

func collectWorkspaceBudgets(rows pgx.Rows) ([]WorkspaceBudget, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (WorkspaceBudget, error) {
		var b WorkspaceBudget
		var raw []byte
		if err := row.Scan(&b.ID, &b.WorkspaceID, &b.Name, &raw, &b.Version, &b.MovedFrom); err != nil {
			return b, err
		}
		var err error
		b.Budgets, err = decodeBudgets(b.ID, raw)
		return b, err
	})
}

// WorkspaceBudgetsOf lists the budgets of the workspace a code account
// (host, ownerID) is linked to, with their repositories' names; none when
// it is linked to none.
func (db *DB) WorkspaceBudgetsOf(ctx context.Context, host, ownerID string) ([]WorkspaceBudget, error) {
	var out []WorkspaceBudget
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT b.id::text, b.workspace_id::text, b.name, b.budgets, b.version, b.moved_from
			FROM workspace_budgets b JOIN workspace_sources s ON s.org_id = b.workspace_id AND s.host = $1 AND s.owner_id = $2
			ORDER BY lower(b.name), b.id LIMIT `+fmt.Sprint(MaxWorkspaceBudgets), host, ownerID)
		if err != nil {
			return err
		}
		if out, err = collectWorkspaceBudgets(rows); err != nil {
			return err
		}
		for i := range out {
			if out[i].Repos, err = budgetRepoNames(ctx, tx, out[i].ID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// sharedRepoKeysSQL is the level keys of the repositories the workspace
// budget whose ID is $n holds.
func sharedRepoKeysSQL(n int) string {
	return fmt.Sprintf(`SELECT host || ':' || repo_id FROM workspace_budget_repos WHERE budget_id::text = lower($%d)`, n)
}

// sharedRepoNamesSQL is their names, in lower case.
func sharedRepoNamesSQL(n int) string {
	return fmt.Sprintf(`SELECT lower(repo_name) FROM workspace_budget_repos WHERE budget_id::text = lower($%d) AND repo_name <> ''`, n)
}

// AddShared adds the workspace budgets shared (a repository's
// StoredChain.Shared) to the budgets in force eff resolved from its chain:
// budgets add up, so work must fit these too. They take the project's
// place (after the server's and the organization's, before the
// repository's own), and count where a project's did: not while the
// server or the organization locks usage budgets (below a lock budgets are
// only kept). eff's settings are copied, never changed in place.
func AddShared(eff levels.Effective, shared []WorkspaceBudget) levels.Effective {
	if len(shared) == 0 {
		return eff
	}
	r := eff.Get(levels.UsageBudgets)
	if r.LockedBy != nil && (r.LockedBy.Kind == levels.Server || r.LockedBy.Kind == levels.Org) {
		return eff
	}
	cur, _ := r.Value.([]levels.LevelBudget)
	at := 0
	for at < len(cur) && (cur[at].Level.Kind == levels.Server || cur[at].Level.Kind == levels.Org) {
		at++
	}
	var add []levels.LevelBudget
	for _, w := range shared {
		for _, b := range w.Budgets {
			add = append(add, levels.LevelBudget{Level: w.Ref(), Budget: b})
		}
	}
	if len(add) == 0 {
		return eff
	}
	out := make([]levels.LevelBudget, 0, len(cur)+len(add))
	out = append(append(append(out, cur[:at]...), add...), cur[at:]...)
	r.Value = out
	if !r.Set {
		r.Set, r.From = true, shared[0].Ref()
	}
	settings := make(map[levels.Setting]levels.Resolved, len(eff.Settings))
	for k, v := range eff.Settings {
		settings[k] = v
	}
	settings[levels.UsageBudgets] = r
	eff.Settings = settings
	return eff
}

// SharedKey is the workspace budgets' part of a decision's chain of
// versions: "" when there are none.
func SharedKey(shared []WorkspaceBudget) string {
	out := ""
	for _, w := range shared {
		out += fmt.Sprintf("|shared:%s@%d", w.ID, w.Version)
	}
	return out
}

// WorkspaceBudgetRepos is the names of the repositories the workspace
// budget id holds, sorted; none for a budget that isn't there.
func (db *DB) WorkspaceBudgetRepos(ctx context.Context, id string) ([]string, error) {
	if !isUUID(id) {
		return nil, nil
	}
	var out []string
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		out, err = budgetRepoNames(ctx, tx, id)
		return err
	})
	return out, err
}

// budgetRepoNames is WorkspaceBudgetRepos in tx.
func budgetRepoNames(ctx context.Context, tx pgx.Tx, id string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT repo_name FROM workspace_budget_repos WHERE budget_id = $1 AND repo_name <> ''
		ORDER BY lower(repo_name) LIMIT `+fmt.Sprint(MaxProjectRepos), id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
