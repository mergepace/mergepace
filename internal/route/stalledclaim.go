package route

import (
	"github.com/mergepace/mergepace/internal/lease"
)

// Claims of runs that stopped calling in (#62). A claim lasts the
// repository's claim length after its agent's last news, so a run that
// stops (say, at its tool's "needs input" prompt with nobody there) keeps
// the task's files busy for the whole claim. Mergepace can't see the
// tool's state, but it sees that the run stopped calling: any call
// (renew_claim, add_files, report_checks, can_merge …) is news
// (lease.Store.Seen).
//
// How long a run may stay quiet is the repository's leases.quiet_minutes
// (config.Config.QuietAfter; owner, 2026-12-19 on #120): by default the
// claim's full length, so nothing is given back before the claim ends on
// its own unless a repository sets a shorter time, and its agents are
// then told to call in more often (the renew line of their instructions).

// StalledReason is the plain reason shown on the board and in the task's
// history for a claim given back this way.
const StalledReason = "the run stopped calling in"

// ComputerQuietReason is StalledReason's counterpart for a claim given back
// because its run's computer went quiet (ReleaseQuiet).
const ComputerQuietReason = "its computer went quiet"

// ReleaseStalled gives back repo's claims whose agent hasn't called
// Mergepace for the repository's quiet time and returns them. It reads
// only the settings and the saved claims, so it costs no read of the git
// host. With no shorter quiet time set (or one Mergepace can't read, or
// settings that can't be read) it gives nothing back: each claim keeps its
// own length (fail closed). A run that keeps calling in keeps its claim;
// the run of a claim given back hears why at its next renew_claim or
// can_merge (lease.EndStalled).
func (r *Router) ReleaseStalled(repo string) ([]lease.Lease, error) {
	cfg, err := r.cfg(repo)
	if err != nil {
		return nil, err
	}
	quiet := cfg.QuietAfter()
	if quiet <= 0 {
		return nil, nil
	}
	return r.Leases.ReleaseStalled(repo, r.now().Add(-quiet))
}
