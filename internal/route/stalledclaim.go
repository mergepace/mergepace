package route

import (
	"time"

	"github.com/mergepace/mergepace/internal/lease"
)

// Claims of runs that stopped calling in (#62). A claim lasts the
// repository's claim length after its agent's last news, so a run that
// stops (say, at its tool's "needs input" prompt with nobody there) keeps
// the task's files busy for hours. Mergepace can't see the tool's state,
// but it sees that the run stopped calling: any call (renew_claim,
// add_files, report_checks, can_merge …) is news (lease.Store.Seen).

// StalledAfter is how long a claim's agent may go without a call before
// the claim is given back.
const StalledAfter = 20 * time.Minute

// StalledReason is the plain reason shown on the board and in the task's
// history for a claim given back this way.
const StalledReason = "the run stopped calling in"

// ReleaseStalled gives back repo's claims whose agent hasn't called
// Mergepace for StalledAfter and returns them. It reads only the saved
// claims, so it costs no read of the git host. A run that keeps calling
// in keeps its claim; the run of a claim given back hears why at its next
// renew_claim or can_merge (lease.EndStalled).
func (r *Router) ReleaseStalled(repo string) ([]lease.Lease, error) {
	return r.Leases.ReleaseStalled(repo, r.now().Add(-StalledAfter))
}
