package web

import (
	"context"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
)

// The reconciler (#3941, #3951): what a server copy decides from and keeps
// only in memory is rebuilt after a restart, or on another copy, from what
// is saved and from the code host's kept answers, rather than waiting for
// an event that won't come again. It only triggers: apart from listing
// each repository's open pull requests once at start, it reads nothing at
// the code host itself. Every decision it leads to is made by the merge
// rules check as for an event, from saved inputs (Save, don't recompute)
// and the kept answers (github.StoredAnswers: an unchanged answer is a
// 304, which the code host doesn't count).
//
//   - Merge decisions (Server.merges, checkQueue.last): at start each
//     open pull request without a check saved on its head within its pace
//     is queued once, spread over the first minutes so a restart is no
//     herd (startupChecks, queueStartupCheck). One checked on its head by
//     an earlier copy keeps that copy's saved check (#3697), and the
//     dispatcher decides it when it needs a decision (#3611).
//   - Pull requests the merge brake held (brakeState.held): kept in
//     memory only, so that each is checked soon after the brake lifts
//     (brakeRecheck). A brake that lifts by itself (main green 30 minutes
//     with until_green, the hour of the cap or of a dropped delivery
//     passing) sends no event, so after a restart those pull requests
//     would wait for the sweep's backstop. At start, while the saved
//     brake holds a repository, its pull requests that keep an earlier
//     copy's check are noted held again (reconcileHeld); the others are
//     noted when their own check runs.
//   - After that, the sweep (runSweepJob) looks again at each
//     repository's own pace: the backstop for a missed event.

// startupChecks queues the open pull requests of the installed
// repositories (at most 50), since events missed while the server was down
// aren't sent again.
func (s *Server) startupChecks(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	repos, err := s.App.InstalledRepos(ctx)
	if err != nil {
		s.Log.Warn("merge check: listing installed repositories at start", "err", err)
		return
	}
	for i, repo := range repos {
		if i == 50 {
			break
		}
		s.queueRepoChecksFor(repo, true)
	}
}

const (
	// startupGap is the time between two checks queued at start
	// (queueStartupCheck), and startupSlots how many get their own time:
	// after a restart the open pull requests (checks left waiting for CI
	// among them) are each decided again once, spread over
	// startupGap*startupSlots (10 minutes), not all at once (#3622).
	startupGap   = 2 * time.Second
	startupSlots = 300
)

// queueStartupCheck queues pull request pr of repo for a check after a
// restart: each one queued at start gets the next startupGap slot, so
// they are read spread over time. It isn't an event (the repository isn't
// made busy by it), and an event's sooner check keeps its time.
func (s *Server) queueStartupCheck(repo string, pr int) {
	if !s.checksOn() || pr <= 0 || !validRepo(repo) {
		return
	}
	q := s.queue()
	q.mu.Lock()
	n := q.started
	q.started++
	q.mu.Unlock()
	delay := checkDelay
	if s.CheckDelay != 0 {
		delay = s.CheckDelay
	}
	s.forgetPR(repo, pr)
	s.putFrom(checkJob{repo: repo, pr: pr, at: s.Now().Add(delay + time.Duration(n%startupSlots)*startupGap)}, true, false)
}

// reconcileHeld is the reconciler's part for the brake after a restart.
// kept are repo's open pull requests whose check an earlier server copy
// saved on their head, so they aren't checked again at start. While the
// brake holds repo as its saved state says (the stop after a bad merge,
// the cap, a dropped delivery), each is noted held, and brakeRecheck
// checks it soon after the brake lifts, as the copy that held it would
// have. A pull request that wasn't held before costs one check then; one
// left out waits for an event or the sweep, as before.
//
// Nothing is noted while saved settings load or the brake's saved state
// can't be read: the brake isn't known then, and noting every pull request
// would check them all once it is, which the saved checks are there to
// spare (#3697). Merges stay held meanwhile by the check itself (fail
// closed); this only decides how soon a held pull request is looked at
// again. Main red isn't counted here: main turning green is an event
// (mainTurned), which checks every open pull request again.
//
// It reads no pull request and no file at the code host: the rules are the
// saved ones, with the repository IDs kept in memory; the brake reads the
// saved holds, the event log and the router's kept view of main.
func (s *Server) reconcileHeld(ctx context.Context, repo string, kept []int) {
	if len(kept) == 0 || s.Settings != nil && !s.settingsReady() {
		return
	}
	ctx, cancel := context.WithTimeout(integration.WithCaller(ctx, "merge brake"), brakeReadFor)
	defer cancel()
	// The saved rules, with the repository IDs kept in memory: the brake's
	// choices are saved settings, and nothing here reads the code host.
	cfg, err := s.repoConfigSaved(keptIDsOnly(ctx), repo)
	if err != nil {
		return
	}
	if _, _, err := s.deliveryHoldRead(repo); err != nil {
		return // can't be read: the brake isn't known
	}
	if why, _ := s.mergeBrakeWhyAny(repo, cfg.Merge); why == "" {
		return
	}
	for _, pr := range kept {
		s.noteHeld(repo, pr)
	}
}
