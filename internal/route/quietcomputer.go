package route

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workerstate"
)

// Claims of runs whose computer went quiet (#1861). While a run goes on,
// its worker sends a sign of life once a minute (POST /api/v1/work/alive),
// also while its agent doesn't call Mergepace. A computer that went to
// sleep sends none: after workerstate.QuietAfter its task says so, and
// workerstate.QuietGrace later its claims are given back, as a stalled
// claim is (lease.EndComputerQuiet: what the run pushed is kept for the next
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
// after a restart nobody is quiet before workerstate.QuietAfter. The later
// of the run's sign and l's own LastNews counts. ok is false when l's run
// has no sign: it is then never quiet.
func QuietOf(l lease.Lease, signs map[string]time.Time, heardSince, now time.Time) (v workerstate.Verdict, ok bool) {
	id, ok := claimStart(l)
	if !ok {
		return workerstate.Verdict{Presence: workerstate.Working}, false
	}
	last, ok := signs[id]
	if !ok || last.IsZero() {
		return workerstate.Verdict{Presence: workerstate.Working}, false
	}
	// The claim's own news (granted, renewed, seen) counts as a sign too:
	// a run that still calls in is never quiet, even when its worker's
	// signs stopped reaching this server (an older server copy answered
	// one, or saving them fails).
	if news := l.LastNews(); news.After(last) {
		last = news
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
	return r.Leases.ReleaseComputerQuiet(repo, func(l lease.Lease) bool {
		v, _ := QuietOf(l, signs, heardSince, now)
		return v.Presence == workerstate.GiveBack
	})
}

// WorkerSigner saves and reads the runs' signs of life (*store.DB is one):
// NoteWorkerSign saves one at most once store.WorkerSignEvery, and
// WorkerSigns reads the last of each run, with its computer's name.
type WorkerSigner interface {
	NoteWorkerSign(ctx context.Context, repo, startID string, now time.Time) (bool, error)
	WorkerSigns(ctx context.Context, repo string, starts []string) (map[string]store.WorkerSign, error)
}

// SignWait bounds one read or save of the signs: the database only.
const SignWait = 5 * time.Second

// SignsOf is ws's QuietSigns: the times alone, each read bounded by
// SignWait.
func SignsOf(ctx context.Context, ws WorkerSigner) QuietSigns {
	return func(repo string, starts []string) (map[string]time.Time, error) {
		signs, err := readSigns(ctx, ws, repo, starts)
		return signTimes(signs), err
	}
}

func readSigns(ctx context.Context, ws WorkerSigner, repo string, starts []string) (map[string]store.WorkerSign, error) {
	ctx, cancel := context.WithTimeout(ctx, SignWait)
	defer cancel()
	return ws.WorkerSigns(ctx, repo, starts)
}

func signTimes(signs map[string]store.WorkerSign) map[string]time.Time {
	out := make(map[string]time.Time, len(signs))
	for id, w := range signs {
		out[id] = w.At
	}
	return out
}

// Alive is a run's sign of life (POST /api/v1/work/alive): it saves it for
// repo's start startID with ws (nil: none kept; saveErr says why one
// wasn't), and says whether the run, whose start key is holder, is to end:
// it holds no claim in repo now and one of its claims was given back because
// the run stopped. ended is then why the newest of those was
// (lease.EndStalled or lease.EndComputerQuiet), "" while the run goes on.
// Claims that can't be read count as still held. The sign never makes a
// claim longer.
func Alive(ctx context.Context, leases *lease.Store, ws WorkerSigner, repo, startID, holder string, now time.Time) (ended string, saveErr error) {
	if ws != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), SignWait)
		_, saveErr = ws.NoteWorkerSign(ctx, repo, startID, now)
		cancel()
	}
	return stoppedGivenBack(leases, repo, holder, now), saveErr
}

func stoppedGivenBack(leases *lease.Store, repo, holder string, now time.Time) string {
	if leases == nil || holder == "" || holder == "token:" {
		return ""
	}
	ends, err := leases.ReadEnds(repo, now)
	if err != nil {
		return ""
	}
	var last lease.End
	for _, e := range ends {
		if e.Holder == holder && lease.StoppedRun(e.Reason) && !e.At.Before(last.At) {
			last = e
		}
	}
	if last.Reason == "" {
		return ""
	}
	active, err := leases.ReadActive(repo, now)
	if err != nil || slices.ContainsFunc(active, func(l lease.Lease) bool { return l.Holder == holder }) {
		return ""
	}
	return last.Reason
}

// TaskQuietLine is a task's line while its run's computer is quiet
// (workerstate.QuietLine, each time marked as UTC so a page shows it in
// the viewer's time), "" when none of the claims on task is quiet, or the
// claims or the signs can't be read (nothing is said early).
func TaskQuietLine(ctx context.Context, leases *lease.Store, ws WorkerSigner, repo, task string, heardSince, now time.Time) string {
	if leases == nil || ws == nil || task == "" {
		return ""
	}
	active, err := leases.ReadActive(repo, now)
	if err != nil {
		return ""
	}
	var held []lease.Lease
	for _, l := range active {
		if strings.EqualFold(l.Task, task) {
			held = append(held, l)
		}
	}
	starts := RunStarts(held)
	if len(starts) == 0 {
		return ""
	}
	signs, err := readSigns(ctx, ws, repo, starts)
	if err != nil {
		return ""
	}
	for _, l := range held {
		v, ok := QuietOf(l, signTimes(signs), heardSince, now)
		if !ok || (v.Presence != workerstate.Quiet && v.Presence != workerstate.GiveBack) {
			continue
		}
		id, _ := claimStart(l)
		computer := signs[id].Computer
		if computer == "" {
			computer = "Its computer"
		}
		return QuietLineUTC(computer, v.WentQuiet, v.GiveBackAt)
	}
	return ""
}

// QuietLineUTC is workerstate.QuietLine with each time in UTC and marked
// so ("09:05 UTC"), which pages show in the viewer's own time.
func QuietLineUTC(computer string, wentQuiet, giveBackAt time.Time) string {
	a, b := wentQuiet.UTC(), giveBackAt.UTC()
	line := workerstate.QuietLine(computer, a, b)
	line = strings.Replace(line, " went quiet at "+a.Format("15:04")+".", " went quiet at "+a.Format("15:04")+" UTC.", 1)
	return strings.Replace(line, " next agent at "+b.Format("15:04")+".", " next agent at "+b.Format("15:04")+" UTC.", 1)
}
