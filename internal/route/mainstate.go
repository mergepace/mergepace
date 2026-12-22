package route

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
)

// MainState is what the merge decision needs to know about repo's default
// branch (trust design, section 3, "No merging while main is red"), from
// the same snapshot as Status.
type MainState struct {
	// Red: tests fail on the default branch now.
	Red bool
	// Known: the default branch's runs could be read. When false, Red says
	// nothing, and the caller treats main as red (fail closed).
	Known bool
	// ReadAt is when the default branch's runs this answer comes from were
	// read from the git host (when that read started): the answer may come
	// from a kept view, so a caller that knows main turned since (a newer
	// main_red) can tell it is stale (#4000). Zero when not known.
	ReadAt time.Time
	// FixPulls are the open pull requests recognised as the fix for the
	// current break from Mergepace's own records (fixPull); empty while
	// main is green. The dispatcher and next_task use the same list
	// (fixMainPRs, #3061).
	FixPulls []int
	// Unrecognised are the open pull requests that say they fix main
	// ("Fixes mergepace:fix-main", from the same repository, opened for
	// this break) but aren't in FixPulls: the merge brake refuses them like
	// any other, and they don't hold the fix-main task. Named so a person
	// can see why (#3061); what they say never makes one the fix.
	Unrecognised []int
	// Failing names main's failing workflows (or checks), newest first,
	// each once and at most maxFailingNames, so the merge brake can say
	// which one holds merges ("deploy" failed on main) and a failing
	// deploy reads apart from failing tests (#270). Wording only: Red
	// decides. Names come from the git host: data to show, cleaned to one
	// line and cut to maxFailingName runes. Empty while main is green or
	// when no failing run has a name.
	Failing []string
}

// maxFailingNames and maxFailingName bound MainState.Failing.
const (
	maxFailingNames = 3
	maxFailingName  = 60
)

// fixClaimScan is how many of a repository's newest events MainState looks
// through for claims of the fix-main task (and their branches).
const fixClaimScan = 1000

// MainState reads repo's default branch as the merge decision needs it.
func (r *Router) MainState(ctx context.Context, repo string) (MainState, error) {
	snap, err := r.view(ctx, repo)
	if err != nil {
		return MainState{}, hostErr(err)
	}
	st := MainState{Red: snap.signals.MainRed, Known: snap.mainKnown, ReadAt: snap.partAt[partMain]}
	if !st.Known || !st.Red {
		return st, nil
	}
	st.FixPulls = r.fixMainPRs(repo, snap, r.claimsShown(repo))
	st.Failing = failingNames(snap.failing)
	for _, f := range snap.inFlight {
		if f.saysFixMain(snap) && !slices.Contains(st.FixPulls, f.PR) {
			st.Unrecognised = append(st.Unrecognised, f.PR)
		}
	}
	return st, nil
}

// claimsShown are repo's claims as Leases.Active reads them (none without
// a claim store, or when they can't be read): for MainState and
// FixMainPulls, which have no claims read for a decision at hand.
func (r *Router) claimsShown(repo string) []lease.Lease {
	if r.Leases == nil {
		return nil
	}
	return r.Leases.Active(repo, r.now())
}

// fixMainPRs are the open pull requests in snap that are the fix for main's
// current break: the one definition the merge brake (MainState), the
// dispatcher (FixMainPulls) and the hand-out of the fix-main task
// (fixMainPulls, taken) share (#3061). It comes from Mergepace's own records
// only (fixMainBranches, fixPull): what a pull request says doesn't count.
// active is repo's claims, as the caller read them. None while main is
// green or can't be read.
func (r *Router) fixMainPRs(repo string, snap *snapshot, active []lease.Lease) []int {
	if snap == nil || !snap.mainKnown || !snap.signals.MainRed {
		return nil
	}
	since := r.breakSince(repo, snap.greenAt)
	if since.IsZero() {
		// No known start of the break: count only claims made since main
		// has surely been red (redSeen), and with nothing to tell that by,
		// none (fail closed: an old fix-main pull request left open must
		// not pass a new break).
		if since = r.redSeen(repo, snap.redFrom, snap.failing); since.IsZero() {
			return nil
		}
	}
	branches := r.fixMainBranches(repo, since, active)
	var out []int
	for _, f := range snap.inFlight {
		if fixPull(f, branches, since) {
			out = append(out, f.PR)
		}
	}
	return out
}

// breakSince is when the current break started, as far as Mergepace can
// tell: when the failing workflows last passed (greenAt), else when main
// was last recorded green (the newest main_green event); zero when neither
// is known. Fix-main claims and pull requests from before it belong to an
// earlier break.
func (r *Router) breakSince(repo string, greenAt time.Time) time.Time {
	if !greenAt.IsZero() || r.Events == nil {
		return greenAt
	}
	var at time.Time
	for _, list := range [][]events.Event{r.Events.KeptLonger(repo), r.Events.Recent(repo, fixClaimScan)} {
		for _, e := range list {
			if e.Kind == events.MainGreen && e.At.After(at) {
				at = e.At
			}
		}
	}
	return at
}

// redSeen is a time since which main has surely been red, for when
// breakSince knows no start of the break: redFrom, when the runs show it
// (redStart: each failing workflow's unbroken failing streak among the
// runs read), else the later of the newest main_red event and the oldest
// of the failing runs (each its workflow's newest run that failed, so when
// main last failed: a new failing run moves it forward). Zero when none is
// known.
//
// redFrom comes first because main_red is recorded when a run's delivery
// arrives, while the fix-main task is handed out from polled runs: a claim
// made after the poll saw red but before the delivery was recorded is for
// this red, and must not be held (#1338). A claim from before redFrom
// can't be known to be for this red, so it doesn't count (fail closed): a
// new failing run after a passing one, or after any other finished run
// that didn't fail (cancelled, skipped …), starts a new streak, and a
// claim from before it no longer counts, so the fix is held and a person
// merges it. Preferring redFrom over a later main_red is safe: a pass
// between them would make breakSince known (greenAt or main_green), and
// that is used first.
func (r *Router) redSeen(repo string, redFrom time.Time, failing []github.Run) time.Time {
	if !redFrom.IsZero() {
		return redFrom
	}
	var at time.Time
	if r.Events != nil {
		for _, list := range [][]events.Event{r.Events.KeptLonger(repo), r.Events.Recent(repo, fixClaimScan)} {
			for _, e := range list {
				if e.Kind == events.MainRed && e.At.After(at) {
					at = e.At
				}
			}
		}
	}
	var oldest time.Time
	for _, run := range failing {
		if !run.CreatedAt.IsZero() && (oldest.IsZero() || run.CreatedAt.Before(oldest)) {
			oldest = run.CreatedAt
		}
	}
	if oldest.After(at) {
		at = oldest
	}
	return at
}

// fixMainBranches are the branches Mergepace named for the fix-main claims
// of the current break (fixBranch): those of the claims held now (active,
// as the caller read them), and those recorded on claim_granted events
// among the newest (FixMainDetail), granted at or after since (fixMainPRs
// passes breakSince, else redSeen; a zero since, which fixMainPRs never
// passes, keeps them all). They come
// only from Mergepace's own records: no pull request text adds one.
func (r *Router) fixMainBranches(repo string, since time.Time, active []lease.Lease) map[string]bool {
	out := map[string]bool{}
	for _, l := range active {
		// The later of its grant and its last renewal: a claim taken
		// again soon after it was given back keeps its first grant
		// (#2232), so renewed during this break it is this break's.
		if !since.IsZero() && maxTime(l.Granted, l.Renewed).Before(since) {
			continue // a claim for an earlier break
		}
		if l.Task != FixMainRef {
			continue // not a fix-main claim: no branch to look up
		}
		if b := r.fixBranch(repo, l.ID); b != "" {
			out[b] = true
		}
	}
	if r.Events != nil {
		for _, e := range r.Events.Recent(repo, fixClaimScan) {
			if e.Kind != events.ClaimGranted || e.Task != FixMainRef {
				continue
			}
			if !since.IsZero() && e.At.Before(since) {
				continue // a claim for an earlier break
			}
			if b, _ := FixBranchIn(e.Detail); b != "" {
				out[b] = true
			}
		}
	}
	return out
}

// fixPull reports whether f is the fix for main's current break, as the
// merge brake lets it merge while main is red: an open pull request from
// the same repository (not a fork), opened for this break, whose branch is
// one Mergepace named for a fix-main claim of this break (branches), not
// opened before since (breakSince, else redSeen; zero counts nothing: fail
// closed). What the pull request says (the "Fixes mergepace:fix-main"
// line) and who opened it don't count: anyone can write the line, and
// agents often share one account.
func fixPull(f InFlight, branches map[string]bool, since time.Time) bool {
	if f.PR == 0 || f.fork || f.Branch == "" || !branches[f.Branch] || since.IsZero() {
		return false
	}
	return f.opened.IsZero() || !f.opened.Before(since)
}

// ciRunningMax is how long a run still going on main holds the fixer: the
// default claim length. A run queued for longer (say, a check waiting on
// an environment approval) no longer holds, so a fixer starts; main still
// reads red, so the merge brake is unchanged.
const ciRunningMax = 2 * time.Hour

// ciRunning reports whether CI is still running on main for a failing run,
// so no fixer is started until it ends:
//   - a run of the same workflow on a newer commit hasn't finished (#1482):
//     it may be the fix, the usual way main goes green again;
//   - the failing run is being run again on its own commit (#1932): the
//     failing run itself is going again (Status set and not completed; a
//     list read as the re-run starts can still carry the failed attempt's
//     conclusion, and GitHub lists a workflow run once, at its latest
//     attempt), or a newer run of the same name on the same commit hasn't
//     finished (the check runs of both attempts, as GitHub lists them for
//     the head commit).
//
// A run holds only while it started less than ciRunningMax before now. A
// run with no commit or no time doesn't hold, and neither does a run that
// can't be read, so the fixer starts as before (fail toward starting). A
// re-run that fails again is then the newest finished run with nothing
// running after it, so a fixer starts; a failed run nobody re-runs never
// counts (fail closed, #1535). Main stays red either way.
func ciRunning(runs, failing []github.Run, now time.Time) bool {
	return ciRunningCapped(runs, failing, nil, now)
}

// ciRunningCapped is ciRunning with the re-runs of ci.rerun_failed_on_main
// (capped, by run ID: when each was asked for or started) held for at most
// rerunWait from then rather than ciRunningMax, so a re-run that doesn't
// finish in time no longer keeps the fixer waiting.
func ciRunningCapped(runs, failing []github.Run, capped map[int64]time.Time, now time.Time) bool {
	recent := func(at time.Time) bool { return !at.IsZero() && now.Sub(at) < ciRunningMax }
	for _, f := range failing {
		if f.Status != "" && f.Status != "completed" {
			at := f.CreatedAt
			if f.RunStartedAt != nil && f.RunStartedAt.After(at) {
				at = *f.RunStartedAt // the re-run's attempt, not the first one
			}
			if c, ok := capped[f.ID]; ok && f.Kind == "" {
				if !c.IsZero() && now.Sub(c) < rerunWait && recent(at) {
					return true
				}
			} else if recent(at) {
				return true
			}
		}
		for _, r := range runs {
			// A newer commit, or the failing run's own commit when it has one.
			if runKey(r) != runKey(f) || r.HeadSHA == "" || !r.CreatedAt.After(f.CreatedAt) {
				continue
			}
			if r.Conclusion == "" && r.Status != "completed" && recent(r.CreatedAt) {
				return true
			}
		}
	}
	return false
}

// FailingList is names (MainState.Failing) for a sentence, each quoted
// (they come from the git host: data, never words of Mergepace's own):
// "ci", "ci" and "deploy", "a", "b" and "c". "" for none.
func FailingList(names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = strconv.Quote(n)
	}
	if n := len(quoted); n > 1 {
		return strings.Join(quoted[:n-1], ", ") + " and " + quoted[n-1]
	}
	return strings.Join(quoted, "")
}

// failingNames is MainState.Failing for failing, newest first.
func failingNames(failing []github.Run) []string {
	var out []string
	for _, run := range failing {
		name := cleanLine(run.Name)
		if r := []rune(name); len(r) > maxFailingName {
			name = strings.TrimSpace(string(r[:maxFailingName-1])) + "…"
		}
		if name == "" || slices.Contains(out, name) {
			continue
		}
		if len(out) == maxFailingNames {
			break
		}
		out = append(out, name)
	}
	return out
}
