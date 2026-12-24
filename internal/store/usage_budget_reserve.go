package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/usage"
)

// ---- Reserving (build step U12, part 3) ------------------------------------
//
// docs/design/usage/README.md, "Reservations", "When reservations end" and
// "Checking a budget: atomic, never from a cache". ReserveTx decides and
// reserves in the caller's transaction, the one that records the start or
// the hand-out: it takes the locks of every level of the work's chain that
// has a usage budget (the same locks, in the same order, as counting a
// report), then reads each level's buckets, assumed usage and open
// reservations fresh, never from a cache, so two server copies can't both
// pass one budget.

// Limits on what one reservation names (the lengths the API allows).
const (
	maxReserveStart = 34
	maxReserveClaim = 100
	maxReserveTask  = 200
	maxReserveItems = 50
)

// ReserveBudget is one usage budget of the work's chain and the level it
// is set at.
type ReserveBudget struct {
	Level  BudgetLevel
	Budget usage.ChainBudget
}

// ReserveChain is what ReserveTx checks: the repository the work is in,
// every usage budget in its chain (none: nothing is checked, the
// reservations are still written) and the time of the decision.
type ReserveChain struct {
	Repo    string
	Budgets []ReserveBudget
	Now     time.Time
}

// ReserveItem is one reservation to make for a start or a hand-out.
type ReserveItem struct {
	// StartID is the run's start ID; "" for an agent that polls, whose
	// reservation counts only in its repository's budgets and ends with
	// its claim (ClaimID is then required).
	StartID, ClaimID string
	// Task or PR is what it is for.
	Task string
	PR   int
	// Kind is one of usage.ReserveKinds; Tier the tier of the agent doing
	// the work (usage.WorkTier), "" when not known (every tier's budgets).
	Kind, Tier string
	// HighEnd is the estimate's high end. A hand-out reserves only what is
	// more than the run's start already reserved for the same kind of work
	// on the same task or pull request; those reservations join the claim.
	HighEnd int64
	// Finishing is work in flight (the fixer for a broken main, reviews,
	// merges, requested changes): it may use a budget's reserve and isn't
	// spread. New work (false) may not.
	Finishing bool
	// TakeOver is the claim ID this claim takes over: its open
	// reservations move to this claim and run (the old ones end as
	// takeover_moved) and count towards HighEnd.
	TakeOver string
}

// Reserved is what ReserveTx decided. When Held, nothing was written: the
// caller rolls back its transaction and records the hold (Hold.Why is
// usage_budget or usage_pace). Otherwise IDs are the reservation rows it
// wrote, moved ones included.
type Reserved struct {
	Held bool
	Hold usage.Hold
	// Item is the index of the item that didn't fit.
	Item int
	IDs  []int64
}

// check refuses an item ReserveTx can't write as given.
func (it ReserveItem) check() error {
	switch {
	case !slices.Contains(usage.ReserveKinds, it.Kind):
		return fmt.Errorf("a reservation of kind %q isn't known: give one of %s", it.Kind, strings.Join(usage.ReserveKinds, ", "))
	case it.HighEnd < 0:
		return fmt.Errorf("a reservation's high end can't be below 0 (it was given %d)", it.HighEnd)
	case it.StartID == "" && it.ClaimID == "":
		return errors.New("a reservation without a start ID needs its claim ID: it ends with the claim")
	case it.TakeOver != "" && it.ClaimID == "":
		return errors.New("a takeover needs the new claim's ID")
	case it.TakeOver != "" && it.TakeOver == it.ClaimID:
		return errors.New("a claim can't take itself over")
	case len(it.StartID) > maxReserveStart, len(it.ClaimID) > maxReserveClaim, len(it.TakeOver) > maxReserveClaim, len(it.Task) > maxReserveTask:
		return errors.New("a reservation's start ID, claim ID or task is too long")
	case it.PR < 0:
		return fmt.Errorf("a reservation's pull request can't be %d", it.PR)
	}
	return nil
}

// reservedRow is an open reservation ReserveTx reads.
type reservedRow struct {
	id                int64
	start, task, kind string
	tier              string
	pr                int
	highEnd, used     float64
}

// ReserveTx checks items against every budget in chain and, when they all
// fit (each counted before the next is checked), writes their
// reservations, in tx (READ COMMITTED, the default: under the locks each
// read sees what was committed before). Its reads never come from a cache.
func ReserveTx(ctx context.Context, tx pgx.Tx, chain ReserveChain, items []ReserveItem) (Reserved, error) {
	repo := strings.TrimSpace(chain.Repo)
	if repo == "" {
		return Reserved{}, errors.New("ReserveTx needs the repository the work is in")
	}
	if len(items) == 0 || len(items) > maxReserveItems {
		return Reserved{}, fmt.Errorf("ReserveTx takes 1 to %d items (it was given %d)", maxReserveItems, len(items))
	}
	for _, it := range items {
		if err := it.check(); err != nil {
			return Reserved{}, err
		}
	}
	now := chain.Now.UTC()
	if now.IsZero() {
		return Reserved{}, errors.New("ReserveTx needs the time of the decision")
	}
	var iso string
	if err := tx.QueryRow(ctx, `SELECT current_setting('transaction_isolation')`).Scan(&iso); err != nil {
		return Reserved{}, err
	}
	if iso != "read committed" {
		// A snapshot taken before the locks could miss another copy's
		// reservation: refuse rather than decide on old numbers.
		return Reserved{}, fmt.Errorf("ReserveTx needs a READ COMMITTED transaction, not %s", iso)
	}
	levels := make([]BudgetLevel, len(chain.Budgets))
	for i, b := range chain.Budgets {
		levels[i] = b.Level
	}
	lv, err := lockBudgetLevels(ctx, tx, repo, levels)
	if err != nil {
		return Reserved{}, err
	}
	// The repository's key: its claims' and runs' reservations made under
	// an earlier name (a rename or transfer) are still its own.
	keys, err := reservationKeys(ctx, tx, repo, chain.Budgets)
	if err != nil {
		return Reserved{}, err
	}
	// The runs whose reservations move or join a claim, after the levels'
	// locks, in order, as counting a report takes one.
	var takeovers []string
	starts := map[string]bool{}
	for _, it := range items {
		if it.StartID != "" {
			starts[it.StartID] = true
		}
		if it.TakeOver != "" {
			takeovers = append(takeovers, it.TakeOver)
		}
	}
	moving, err := claimReservations(ctx, tx, repo, keys.repo, takeovers, false)
	if err != nil {
		return Reserved{}, err
	}
	for _, r := range moving {
		if r.start != "" {
			starts[r.start] = true
		}
	}
	runs := make([]string, 0, len(starts))
	for s := range starts {
		runs = append(runs, s)
	}
	slices.Sort(runs)
	for _, s := range runs {
		if err := (usageRun{repo: repo, start: s}).lock(ctx, tx); err != nil {
			return Reserved{}, err
		}
	}
	// Read again under the runs' locks, the rows locked for this
	// transaction (only now: counting a report locks its run, then its
	// rows).
	if moving, err = claimReservations(ctx, tx, repo, keys.repo, takeovers, true); err != nil {
		return Reserved{}, err
	}

	// What each item adds: its high end less what moves to it and what its
	// run's start already reserved for it.
	type plan struct {
		item  ReserveItem
		moved []reservedRow
		join  []reservedRow
		add   int64
	}
	plans := make([]plan, len(items))
	var wants []usage.Want
	var wantItem []int
	taken := map[int64]bool{}
	for i, it := range items {
		p := plan{item: it}
		var covered int64
		for _, r := range moving {
			if r.claim != it.TakeOver || taken[r.id] {
				continue
			}
			taken[r.id] = true
			p.moved = append(p.moved, r.reservedRow)
			open := usage.Ceil(r.highEnd - r.used)
			covered = min(covered, math.MaxInt64-open) + open
			if r.start == "" && it.StartID != "" {
				// Counted in the repository only so far: it now counts in
				// shared budgets too, so it must fit them.
				wants, wantItem = append(wants, usage.Want{Tier: r.tier, Amount: open, Finishing: it.Finishing, In: usage.InShared}), append(wantItem, i)
			}
		}
		if it.StartID != "" && (it.Task != "" || it.PR > 0) {
			join, err := startReserved(ctx, tx, repo, keys.repo, it)
			if err != nil {
				return Reserved{}, err
			}
			for _, r := range join {
				if taken[r.id] {
					continue
				}
				taken[r.id] = true
				p.join = append(p.join, r)
				covered = min(covered, math.MaxInt64-usage.Ceil(r.highEnd)) + usage.Ceil(r.highEnd)
			}
		}
		p.add = max(0, it.HighEnd-covered)
		if p.add > 0 {
			in := usage.InAll
			if it.StartID == "" {
				in = usage.InRepo
			}
			wants, wantItem = append(wants, usage.Want{Tier: it.Tier, Amount: p.add, Finishing: it.Finishing, In: in}), append(wantItem, i)
		}
		plans[i] = p
	}

	checks, err := budgetChecks(ctx, tx, repo, lv, chain.Budgets, now)
	if err != nil {
		return Reserved{}, err
	}
	if h, i, ok := usage.FitsAll(checks, wants, now); !ok {
		return Reserved{Held: true, Hold: h, Item: wantItem[i]}, nil
	}

	var out Reserved
	for _, p := range plans {
		it := p.item
		for _, r := range p.moved {
			// The old run keeps only what it used: the rest is the new
			// run's now, so neither run's reserved total (its cap, its
			// assumed amount) counts it twice.
			if _, err := tx.Exec(ctx, `UPDATE usage_reservations SET released_at = $2, released_why = $3,
				high_end = LEAST(high_end, GREATEST(used, 0)) WHERE id = $1 AND released_at IS NULL`,
				r.id, now, usage.ReleasedTakeover); err != nil {
				return Reserved{}, err
			}
			id, err := insertReservation(ctx, tx, repo, keys, it.StartID, it.ClaimID, r.task, r.pr, r.kind, r.tier, math.Max(0, r.highEnd-r.used), now)
			if err != nil {
				return Reserved{}, err
			}
			out.IDs = append(out.IDs, id)
		}
		for _, r := range p.join {
			if _, err := tx.Exec(ctx, `UPDATE usage_reservations SET claim_id = $2 WHERE id = $1`, r.id, it.ClaimID); err != nil {
				return Reserved{}, err
			}
		}
		if p.add > 0 {
			id, err := insertReservation(ctx, tx, repo, keys, it.StartID, it.ClaimID, it.Task, it.PR, it.Kind, it.Tier, float64(p.add), now)
			if err != nil {
				return Reserved{}, err
			}
			out.IDs = append(out.IDs, id)
		}
	}
	return out, nil
}

func insertReservation(ctx context.Context, tx pgx.Tx, repo string, keys levelKeys, start, claim, task string, pr int, kind, tier string, high float64, now time.Time) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `INSERT INTO usage_reservations (repo, start_id, claim_id, task, pr, kind, tier, high_end, created, org_key, project_key, repo_key)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) RETURNING id`,
		repo, start, claim, task, pr, kind, tier, high, now, keys.org, keys.project, keys.repo).Scan(&id)
	return id, err
}

// levelKeys are the keys of the levels a reservation counts against
// (#2825): its organization's level key (host:owner_id), its project's ID
// and its repository's level key (host:repo_id), "" for one not known.
// Shared budgets match open reservations by them, so a rename doesn't
// stop a reservation counting; one not known is matched by name, as
// before.
type levelKeys struct {
	org, project, repo string
}

// reservationKeys reads repo's level keys: those of the chain's levels
// with a budget (the code host's IDs, as the settings at levels name
// them), and for the rest what the store has under repo's name now, each
// only when exactly one key matches (migration 0093 fills the reservations
// open at upgrade the same way): the repository's from its settings row or
// its project row, its project from the repository's key (only a project
// of the organization the repository is in now: a project row left from
// before a transfer names the old one), its organization from its project,
// else the one organization with the owner's login.
func reservationKeys(ctx context.Context, tx pgx.Tx, repo string, budgets []ReserveBudget) (levelKeys, error) {
	var k levelKeys
	for _, b := range budgets {
		key := strings.TrimSpace(b.Level.Key)
		switch b.Level.Kind {
		case BudgetOrg:
			k.org = key
		case BudgetProject, BudgetShared:
			// A workspace budget's ID is the project's it was moved
			// from: reservations made in either count in it.
			k.project = strings.ToLower(key)
		case BudgetRepo:
			k.repo = key
		}
	}
	if !isRepoKey(k.repo) {
		k.repo = ""
	}
	err := tx.QueryRow(ctx, `WITH rk AS (
			SELECT CASE WHEN $2 <> '' THEN $2 ELSE `+repoKeyByName+` END AS k
		), pk AS (
			SELECT CASE WHEN $3 <> '' THEN $3 ELSE coalesce((SELECT p.project_id::text FROM project_repos p
				JOIN projects pr ON pr.id = p.project_id JOIN host_owners o ON o.host = pr.host AND o.owner_id = pr.owner_id, rk
				WHERE p.host || ':' || p.repo_id = rk.k AND o.owner_login <> ''
					AND lower(o.owner_login) = lower(split_part($1, '/', 1))), '') END AS k
		)
		SELECT rk.k, pk.k, CASE WHEN $4 <> '' THEN $4 ELSE coalesce(
			(SELECT p.host || ':' || p.owner_id FROM projects p WHERE p.id::text = pk.k),
			(SELECT min(k) FROM (SELECT DISTINCT host || ':' || owner_id AS k FROM host_owners
				WHERE lower(owner_login) = lower(split_part($1, '/', 1)) AND owner_login <> '') o HAVING count(*) = 1),
			'') END
		FROM rk, pk`, repo, k.repo, k.project, k.org).Scan(&k.repo, &k.project, &k.org)
	return k, err
}

// claimedRow is an open reservation of a claim.
type claimedRow struct {
	reservedRow
	claim string
}

// byRepo matches the reservations of the repository named $1 whose level
// key is $K (store.RepoKey, empty when not known): by key, so those made
// under an earlier name still match, and by its name now.
func byRepo(k int) string {
	return fmt.Sprintf(`(lower(repo) = lower($1) OR (repo_key <> '' AND repo_key = $%[1]d))`, k)
}

// claimReservations reads the open reservations of claims of repo (key its
// level key), oldest first, locked for this transaction when lock is true.
func claimReservations(ctx context.Context, tx pgx.Tx, repo, key string, claims []string, lock bool) ([]claimedRow, error) {
	if len(claims) == 0 {
		return nil, nil
	}
	forUpdate := ""
	if lock {
		forUpdate = " FOR UPDATE"
	}
	rows, err := tx.Query(ctx, `SELECT id, claim_id, start_id, task, pr, kind, tier, high_end, used FROM usage_reservations
		WHERE `+byRepo(3)+` AND claim_id = ANY($2) AND claim_id <> '' AND released_at IS NULL
		ORDER BY created, id`+forUpdate, repo, claims, key)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (claimedRow, error) {
		var r claimedRow
		return r, row.Scan(&r.id, &r.claim, &r.start, &r.task, &r.pr, &r.kind, &r.tier, &r.highEnd, &r.used)
	})
}

// startReserved reads what its run's start already reserved for the same
// kind of work on the same task or pull request and no other claim: the
// open reservations a hand-out of it joins. A start for new work reserved
// for whichever task its run takes first (no task and no pull request
// named): a hand-out of a task joins that reservation too, while no claim
// has it yet, so a run's first task isn't counted twice and its second
// reserves in full.
func startReserved(ctx context.Context, tx pgx.Tx, repo, key string, it ReserveItem) ([]reservedRow, error) {
	rows, err := tx.Query(ctx, `SELECT id, start_id, task, pr, kind, tier, high_end, used FROM usage_reservations
		WHERE `+byRepo(7)+` AND start_id = $2 AND start_id <> '' AND released_at IS NULL AND kind = $3
		AND (claim_id = '' OR claim_id = $4)
		AND (($5 <> '' AND lower(task) = lower($5)) OR ($6 > 0 AND pr = $6)
			OR ($5 <> '' AND task = '' AND pr = 0 AND claim_id = ''))
		ORDER BY created, id FOR UPDATE`, repo, it.StartID, it.Kind, it.ClaimID, it.Task, it.PR, key)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (reservedRow, error) {
		var r reservedRow
		return r, row.Scan(&r.id, &r.start, &r.task, &r.pr, &r.kind, &r.tier, &r.highEnd, &r.used)
	})
}

// budgetChecks reads every budget's state now, fresh: each level's
// buckets of the longest window and the open reservations it counts. A
// repository's own budgets count all of its open reservations, by its key
// (so those made under an earlier name count too); shared ones only those
// of runs with a start ID, of the repositories under the level (an
// organization's: those made under its key, and those of its repositories
// now, by the repository's key, so a repository transferred in brings its
// own; a project's: those of its repositories now, by the repository's
// key; the work's own always included; the server's: all). A reservation
// whose key for the level isn't known (levelKeys) is matched by name, as
// before keys were kept.
func budgetChecks(ctx context.Context, tx pgx.Tx, repo string, lv []BudgetLevel, budgets []ReserveBudget, now time.Time) ([]usage.Check, error) {
	sums, err := budgetSums(ctx, tx, repo, lv, budgets, now, false)
	if err != nil {
		return nil, err
	}
	out := make([]usage.Check, len(budgets))
	for i, b := range budgets {
		cb := b.Budget
		own := normLevel(repo, b.Level).Kind == BudgetRepo
		cb.Own = own
		out[i] = usage.Check{State: usage.State(cb, sums[i].reported, sums[i].assumed, sums[i].open, now), Own: own}
	}
	return out, nil
}

// levelSums is what one budget's level holds: its reported and assumed
// usage buckets, its open reservations by tier and, when asked for
// (budgetSums' runs), the runs holding them by tier.
type levelSums struct {
	reported, assumed []usage.Bucket
	open              []usage.Reservation
	runs              map[string]int
}

// budgetSums reads each of budgets' levelSums (one read per level), in
// budgets' order; with runs, also how many runs hold its open reservations.
// See budgetChecks for what each level counts.
func budgetSums(ctx context.Context, tx pgx.Tx, repo string, lv []BudgetLevel, budgets []ReserveBudget, now time.Time, runs bool) ([]*levelSums, error) {
	rk := repoLevelKey(lv)
	if rk == "" && len(budgets) > 0 {
		var err error
		if rk, err = repoKeyOf(ctx, tx, repo); err != nil {
			return nil, err
		}
	}
	type sums = levelSums
	read := map[BudgetLevel]*sums{}
	from := usage.BucketStart(now.Add(-time.Duration(settings.MaxRollingHours) * time.Hour)).Add(-usage.BucketSize)
	out := make([]*levelSums, 0, len(budgets))
	for _, b := range budgets {
		l := normLevel(repo, b.Level)
		if !slices.ContainsFunc(lv, func(o BudgetLevel) bool { return o.Kind == l.Kind && strings.EqualFold(o.Key, l.Key) }) {
			return nil, fmt.Errorf("a usage budget's level %s %q wasn't locked", l.Kind, l.Key)
		}
		key := BudgetLevel{Kind: l.Kind, Key: strings.ToLower(l.Key)}
		s := read[key]
		if s == nil {
			s = &sums{}
			var err error
			if s.reported, s.assumed, err = readBuckets(ctx, tx, l, repo, from); err != nil {
				return nil, err
			}
			var where string
			args := []any{repo}
			switch l.Kind {
			case BudgetRepo:
				// By the repository's key: those made under an earlier
				// name count too, those another repository made under
				// this name before don't. By the name only where the key
				// isn't known.
				where = `lower(repo) = lower($1)`
				if isRepoKey(l.Key) {
					where = `((repo_key <> '' AND repo_key = $2) OR (repo_key = '' AND lower(repo) = lower($1)))`
					args = append(args, l.Key)
				}
			case BudgetOrg:
				// By the organization's key, and by the repository's key
				// for its repositories now (one transferred in counts
				// here); by the owner's name only where the key isn't
				// known. The work's own always counts.
				where = `start_id <> '' AND ((org_key <> '' AND lower(org_key) = lower($2))
					OR ($3 <> '' AND repo_key = $3)
					OR (repo_key <> '' AND repo_key IN (` + orgRepoKeysSQL(2) + `))
					OR (org_key = '' AND lower(split_part(repo, '/', 1)) = lower(split_part($1, '/', 1))))`
				args = append(args, l.Key, rk)
			case BudgetProject:
				// The project's repositories now, by the repository's key
				// (a repository that moved takes its reservations along);
				// where that isn't known, by the project the reservation
				// was made in, or by name. The work's own always counts.
				where = `start_id <> '' AND (lower(repo) = lower($1) OR ($3 <> '' AND repo_key = $3)
					OR repo_key IN (SELECT host || ':' || repo_id FROM project_repos WHERE project_id::text = lower($2))
					OR (repo_key = '' AND ((project_key <> '' AND project_key = lower($2)) OR lower(repo) IN
						(SELECT lower(repo_name) FROM project_repos WHERE project_id::text = lower($2) AND repo_name <> ''))))`
				args = append(args, l.Key, rk)
			case BudgetShared:
				// A workspace budget: the repositories it holds, by the
				// repository's key; where that isn't known, by the
				// project it was moved from (its ID) or by name. The
				// work's own always counts.
				where = `start_id <> '' AND (lower(repo) = lower($1) OR ($3 <> '' AND repo_key = $3)
					OR repo_key IN (` + sharedRepoKeysSQL(2) + `)
					OR (repo_key = '' AND ((project_key <> '' AND project_key = lower($2)) OR lower(repo) IN (` + sharedRepoNamesSQL(2) + `))))`
				args = append(args, l.Key, rk)
			default: // the server
				where = `start_id <> ''`
			}
			rows, err := tx.Query(ctx, `SELECT tier, sum(GREATEST(0, high_end - used)) FROM usage_reservations
				WHERE released_at IS NULL AND `+where+` GROUP BY tier`, args...)
			if err != nil {
				return nil, err
			}
			if s.open, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (usage.Reservation, error) {
				var r usage.Reservation
				var open float64
				err := row.Scan(&r.Tier, &open)
				r.Open = usage.Ceil(open)
				return r, err
			}); err != nil {
				return nil, err
			}
			if runs {
				// A run is its start ID, or for an agent that polls its
				// claim; only reservations with something left open.
				rows, err := tx.Query(ctx, `SELECT tier, count(DISTINCT CASE WHEN start_id <> '' THEN 's:' || start_id ELSE 'c:' || claim_id END)
					FROM usage_reservations WHERE released_at IS NULL AND high_end > used AND `+where+` GROUP BY tier`, args...)
				if err != nil {
					return nil, err
				}
				s.runs = map[string]int{}
				var tier string
				var n int
				if _, err := pgx.ForEachRow(rows, []any{&tier, &n}, func() error {
					s.runs[tier] += n
					return nil
				}); err != nil {
					return nil, err
				}
			}
			read[key] = s
		}
		out = append(out, s)
	}
	return out, nil
}

// orgRepoKeysSQL is the level keys of the repositories in the organization
// whose level key is $n now: those whose name (settings row or project
// row, both follow a rename) has the organization's login as its owner.
func orgRepoKeysSQL(n int) string {
	return fmt.Sprintf(`SELECT s.host || ':' || s.repo_id FROM repo_settings s JOIN host_owners o ON o.host = s.host
			AND lower(split_part(s.repo, '/', 1)) = lower(o.owner_login)
			WHERE lower(o.host || ':' || o.owner_id) = lower($%[1]d) AND o.owner_login <> '' AND s.repo_id NOT IN ('', '%[2]s')
		UNION SELECT r.host || ':' || r.repo_id FROM project_repos r JOIN host_owners o ON o.host = r.host
			AND lower(split_part(r.repo_name, '/', 1)) = lower(o.owner_login)
			WHERE lower(o.host || ':' || o.owner_id) = lower($%[1]d) AND o.owner_login <> '' AND r.repo_name <> ''`, n, settings.RepoIDGone)
}

// normLevel is l as its locks and buckets name it: a repository's level by
// its key, or by the repository's name when its ID isn't known; the
// server's with no key.
func normLevel(repo string, l BudgetLevel) BudgetLevel {
	switch l.Kind {
	case BudgetRepo:
		if !isRepoKey(l.Key) {
			l.Key = repo
		}
	case BudgetServer:
		l.Key = ""
	}
	return l
}

// readBuckets reads a level's reported and assumed usage buckets from
// from on, each rounded up to a whole amount. A repository's level kept by
// its key also reads the rows still kept under its name repo: those whose
// key wasn't known when they were written (migration 0095_repo_budget_levels).
func readBuckets(ctx context.Context, tx pgx.Tx, l BudgetLevel, repo string, from time.Time) (reported, assumed []usage.Bucket, err error) {
	also := ""
	if l.Kind == BudgetRepo && isRepoKey(l.Key) {
		also = repo
	}
	rows, err := tx.Query(ctx, `SELECT bucket, tier, reported, assumed FROM usage_buckets
		WHERE level_kind = $1 AND (lower(level_key) = lower($2) OR ($4 <> '' AND lower(level_key) = lower($4))) AND bucket >= $3`, l.Kind, l.Key, from, also)
	if err != nil {
		return nil, nil, err
	}
	var at time.Time
	var tier string
	var rep, ass float64
	_, err = pgx.ForEachRow(rows, []any{&at, &tier, &rep, &ass}, func() error {
		if n := usage.Ceil(rep); n > 0 {
			reported = append(reported, usage.Bucket{Start: at.UTC(), Tier: tier, Usage: n})
		}
		if n := usage.Ceil(ass); n > 0 {
			assumed = append(assumed, usage.Bucket{Start: at.UTC(), Tier: tier, Usage: n})
		}
		return nil
	})
	return reported, assumed, err
}
