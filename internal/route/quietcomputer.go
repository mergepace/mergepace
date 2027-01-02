package route

import (
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/workerstate"
)

// Claims of runs whose computer went quiet (#1861). While a run goes on,
// its worker sends a sign of life once a minute (POST /api/v1/work/alive),
// also while its agent doesn't call Mergepace. A computer that went to
// sleep sends none: after workerstate.QuietAfter its task says so, and
// workerstate.QuietGrace later its claims are given back, as a stalled
// claim is (lease.EndStalled: what the run pushed is kept for the next
// agent, and the run hears it at its next call). A run with no sign saved
// (an older worker, an agent not on a worker) is never quiet, and a sign
// that can't be read gives nothing back: each claim keeps its length.

// QuietSigns reads the last signs of life of repo's runs, by lower-case
// start ID; a run with none isn't in the answer.
type QuietSigns func(repo string, starts []string) (map[string]time.Time, error)

// RunStarts are the lower-case start IDs of the runs holding claims, each
// once, in the claims' order: the agent names that end in a start ID.
func RunStarts(claims []lease.Lease) []string {
	var ids []string
	seen := map[string]bool{}
	for _, l := range claims {
		if id, ok := claimStart(l); ok && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids
}

// claimStart is the lower-case start ID of claim l's run, when its agent
// name ends in one.
func claimStart(l lease.Lease) (string, bool) {
	_, id, ok := launcher.StartIDFromAgent(l.Agent)
	return strings.ToLower(id), ok
}

// QuietOf is what claim l's computer is at now (workerstate.Judge), from
// the last signs of the runs (signs, by lower-case start ID) and heardSince,
// when this server began to hear workers: time before it doesn't count, so
// after a restart nobody is quiet before workerstate.QuietAfter. ok is
// false when l's run has no sign: it is then never quiet.
func QuietOf(l lease.Lease, signs map[string]time.Time, heardSince, now time.Time) (v workerstate.Verdict, ok bool) {
	id, ok := claimStart(l)
	if !ok {
		return workerstate.Verdict{Presence: workerstate.Working}, false
	}
	last, ok := signs[id]
	if !ok || last.IsZero() {
		return workerstate.Verdict{Presence: workerstate.Working}, false
	}
	return workerstate.Judge(workerstate.Seen{LastSign: last, HoldsTask: true, HeardSince: heardSince}, now), true
}

// ReleaseQuiet gives back repo's claims whose run's computer has been
// quiet for workerstate.QuietAfter and workerstate.QuietGrace after it
// (QuietOf says give back), and returns them. It reads the saved claims
// and the saved signs only: no read of the git host. Signs that can't be
// read give nothing back (fail closed). The choice is made again inside
// the claims' change, so two server copies give a claim back once.
func (r *Router) ReleaseQuiet(repo string, read QuietSigns, heardSince time.Time) ([]lease.Lease, error) {
	if r.Leases == nil || read == nil {
		return nil, nil
	}
	now := r.now()
	active, err := r.Leases.ReadActive(repo, now)
	if err != nil {
		return nil, err
	}
	starts := RunStarts(active)
	if len(starts) == 0 {
		return nil, nil
	}
	signs, err := read(repo, starts)
	if err != nil {
		return nil, err
	}
	giveBack := false
	for _, l := range active {
		if v, _ := QuietOf(l, signs, heardSince, now); v.Presence == workerstate.GiveBack {
			giveBack = true
		}
	}
	if !giveBack {
		return nil, nil
	}
	return r.Leases.ReleaseStalledIf(repo, func(l lease.Lease) bool {
		v, _ := QuietOf(l, signs, heardSince, now)
		return v.Presence == workerstate.GiveBack
	})
}
