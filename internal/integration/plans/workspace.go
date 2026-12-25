package plans

import "sort"

// One plan per workspace (#804; docs/design/workspace/README.md, "Moving
// today's data across", step 5): each code account keeps the plan its own
// subscription gives it, and the workspace that holds the accounts uses
// one of them, the kept one. Decided (owner, 2026-12-24):
//   - accounts with different plans: the workspace keeps the highest, so
//     nobody loses what they pay for;
//   - two paid plans: the workspace follows the one it kept, and a change
//     to the other one doesn't touch it (its owners are told they pay
//     twice);
//   - when the kept plan ends while another is still paid, the other takes
//     over, so a paying workspace never drops to Free.

// Account is one code account's own plan: Org is its lower-case login.
type Account struct {
	Org  string
	Plan Plan
}

// Higher says whether a ranks above b as the plan a workspace keeps: a
// paid plan before an unpaid one, then the bigger cap (no cap is the
// biggest), then the account's name, so the choice is the same on every
// server copy.
func Higher(a, b Account) bool {
	if a.Plan.Paid != b.Plan.Paid {
		return a.Plan.Paid
	}
	if ca, cb := capRank(a.Plan), capRank(b.Plan); ca != cb {
		return ca > cb
	}
	return a.Org < b.Org
}

// capRank orders caps: no cap (0) above any number.
func capRank(p Plan) int64 {
	if p.MergesPerMonth <= 0 {
		return 1 << 62
	}
	return int64(p.MergesPerMonth)
}

// Keep is the account whose plan a workspace uses, from its accounts'
// plans and the one it kept before (kept, "" for none): the kept one
// while it is still among them and paid, else the highest (Higher).
// False when no account has a plan.
func Keep(accounts []Account, kept string) (Account, bool) {
	var best Account
	found := false
	for _, a := range accounts {
		if kept != "" && a.Org == kept && a.Plan.Paid {
			return a, true
		}
		if !found || Higher(a, best) {
			best, found = a, true
		}
	}
	return best, found
}

// Bigger says whether moving from plan old (had: there was one) to now
// gives a bigger cap, so the new cap gets a fresh grace: no plan before,
// or a capped plan before and now no cap or a bigger one. A renewal or a
// smaller cap keeps the grace (owner, 19 Dec: no fresh grace on a
// downgrade or a cancellation).
func Bigger(now, old Plan, had bool) bool {
	if !had {
		return true
	}
	if !old.Capped() {
		return false
	}
	return !now.Capped() || now.MergesPerMonth > old.MergesPerMonth
}

// Standing is where one code account stands in its workspace's plan.
type Standing struct {
	// Plan is the plan the account's workspace uses (Has: there is one);
	// for an account in no workspace, its own.
	Plan Plan
	Has  bool
	// From is the account whose plan that is (lower-case login).
	From string
	// Own is the account's own plan (OwnHas: it has one).
	Own    Plan
	OwnHas bool
	// AlsoPaid lists the workspace's other accounts that pay for a plan
	// the workspace doesn't use, sorted: their owners pay twice.
	AlsoPaid []string
}

// StandingOf is org's Standing from its workspace's accounts' plans
// (org's own among them when it has one) and the account the workspace
// kept before.
func StandingOf(org string, accounts []Account, kept string) Standing {
	var s Standing
	k, ok := Keep(accounts, kept)
	if ok {
		s.Plan, s.Has, s.From = k.Plan, true, k.Org
	}
	for _, a := range accounts {
		if a.Org == org {
			s.Own, s.OwnHas = a.Plan, true
		}
		if ok && a.Org != k.Org && a.Plan.Paid {
			s.AlsoPaid = append(s.AlsoPaid, a.Org)
		}
	}
	sort.Strings(s.AlsoPaid)
	return s
}
