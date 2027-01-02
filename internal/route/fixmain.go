package route

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/agentname"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/stats"
)

// FixMainRef is the ref of the "fix main" task Mergepace makes itself while
// the default branch's CI is failing (docs/design/launch/README.md, "Fixer
// for a broken main"). It is the same as dispatch.FixMainTask.
const FixMainRef = "mergepace:fix-main"

// The fix-main task's text when no failing run has a name (or the runs
// couldn't be listed): the same for every agent. With names, the task
// names the runs that failed instead (fixMainWords, #309).
const (
	fixMainTitle = "Fix the failing tests on main"
	fixMainSteps = "Find why tests fail on main, fix it in one small pull request, and say which run you fixed."
	fixMainDone  = "Tests pass on main again. The task then ends by itself, whoever fixed it."
)

// fixMainWords are the fix-main task's title, steps and done-when for
// failing (newest first): they name the runs that failed (failingNames,
// quoted), so a failing deploy with the tests green isn't handed out as
// "fix the tests" (#309). Mergepace can't tell a test run from any other
// run on main (a run's name, file or event doesn't say), so the words
// never guess which one is a test. With no names, the old words.
func fixMainWords(failing []codehost.Run) (title, steps, done string) {
	names := failingNames(failing)
	if len(names) == 0 {
		return fixMainTitle, fixMainSteps, fixMainDone
	}
	list, verb, verbs := FailingList(names), "fails", "passes"
	if len(names) > 1 {
		verb, verbs = "fail", "pass"
	}
	return "Fix " + list + " on main",
		"Find why " + list + " " + verb + " on main, fix it in one small pull request, and say which run you fixed.",
		list + " " + verbs + " on main again. The task then ends by itself, whoever fixed it."
}

// fixMainFailing is snap's default branch and failing runs, as the
// fix-main task names them: "main" and none without a snapshot.
func fixMainFailing(snap *snapshot) (branch string, failing []codehost.Run) {
	branch = "main"
	if snap != nil {
		if snap.branch != "" {
			branch = snap.branch
		}
		failing = snap.failing
	}
	return branch, failing
}

// fixMainGranted is the reason given with the fix-main task: what failed
// on main (fixMainWords' names; "Tests are failing" with none) and, when
// own (the claimer's own pull request fixing it) isn't nil, that it is
// theirs again.
func fixMainGranted(snap *snapshot, own *OwnPull) string {
	_, failing := fixMainFailing(snap)
	what, them := "Tests are failing on main", "them"
	if names := failingNames(failing); len(names) > 0 {
		what, them = FailingList(names)+" failed on main", "it"
	}
	if own != nil {
		return fmt.Sprintf("%s and pull request #%d is fixing %s, so the task is yours again. It holds no files: change whatever the fix needs.", what, own.Number, them)
	}
	return what + ", so this task comes before any other. It holds no files: change whatever the fix needs."
}

// fixBranchName starts the last part of the branch Mergepace names for
// each fix-main claim (FixMainBranch).
const fixBranchName = "fix-main-"

// fixBranchFallback is the agent branch prefix FixMainBranch uses when the
// repository lists none.
const fixBranchFallback = "agent/"

// FixMainBranch is the branch the fixer holding fix-main claim leaseID must
// push its fix to: prefix (an agent branch prefix of the repository, so the
// pull request counts as an agent's), "fix-main-" and a short hash of the
// claim's ID, which doesn't show the ID and stays the same for the claim's
// whole life, across restarts. While main is red, only an open pull request
// from a branch named for a claim of the current break may merge
// (MainState; trust design section 3: the fix is recognised from
// Mergepace's own records, never from text). "" for no claim.
func FixMainBranch(prefix, leaseID string) string {
	if strings.TrimSpace(leaseID) == "" {
		return ""
	}
	if strings.TrimSpace(prefix) == "" {
		prefix = fixBranchFallback
	}
	sum := sha256.Sum256([]byte(leaseID))
	return prefix + fixBranchName + hex.EncodeToString(sum[:6])
}

// FixBranch is fixBranch, for the server: the branch fix-main claim
// leaseID in repo pushes to (a push-only run's hand-off, #6510).
func (r *Router) FixBranch(repo, leaseID string) string { return r.fixBranch(repo, leaseID) }

// fixBranch is FixMainBranch for claim leaseID in repo, under repo's first
// agent branch prefix. While repo's settings can't be read it is the
// branch given at grant (grantedFixBranch), never one under another prefix
// (the fallback's), or "" when that isn't found: then no pull request
// counts as the fix (fail closed) until the settings can be read again.
func (r *Router) fixBranch(repo, leaseID string) string {
	if strings.TrimSpace(leaseID) == "" {
		return ""
	}
	var prefix string
	cfg, err := r.cfg(repo)
	if err != nil {
		return r.grantedFixBranch(repo, leaseID)
	}
	for _, p := range cfg.Agents.BranchPrefixes {
		if strings.TrimSpace(p) != "" {
			prefix = p
			break
		}
	}
	return FixMainBranch(prefix, leaseID)
}

// grantedFixBranch is the branch claim leaseID's claim_granted event
// recorded (FixMainDetail) among repo's newest events: the one ending in
// the claim's own hash, whatever its prefix. "" when none is found.
func (r *Router) grantedFixBranch(repo, leaseID string) string {
	if r.Events == nil {
		return ""
	}
	end := strings.TrimPrefix(FixMainBranch(fixBranchFallback, leaseID), fixBranchFallback) // "fix-main-<hash>"
	for _, e := range r.Events.Recent(repo, fixClaimScan) {
		if e.Kind != events.ClaimGranted || e.Task != FixMainRef {
			continue
		}
		if b, _ := FixBranchIn(e.Detail); strings.HasSuffix(b, end) {
			return b
		}
	}
	return ""
}

// fixBranchMark starts the part of a fix-main claim_granted event's Detail
// that records its branch (FixMainDetail).
const fixBranchMark = "branch "

// FixMainDetail is the Detail of the claim_granted event for claim l, given
// the Detail it has otherwise ("" or "from <session>"). A fix-main claim's
// records its branch (fixBranch), so the link between the claim and its
// pull request outlives the claim (fixers give the claim back once the
// pull request is open). Then the task's own tier ("; tier <tier>, when
// the task is in the cached task list; stats.TierDetail) and, last, any claim's records the usage estimate
// handed out with it (claimEstimate, stats.EstimateDetail: "; estimate
// <median> <low> <high> <confidence> <group>"), so actual vs estimate can
// be stored when the task ends. FixBranchIn reads both back.
func (r *Router) FixMainDetail(l lease.Lease, detail string) string {
	if l.Task == FixMainRef {
		if b := r.fixBranch(l.Repo, l.ID); b != "" {
			if detail == "" {
				detail = fixBranchMark + b
			} else {
				detail += "; " + fixBranchMark + b
			}
		}
	}
	if tier, ok := r.listedTier(l.Repo, l.Task); ok {
		detail = stats.TierDetail(detail, tier)
	}
	if r.Estimates != nil {
		if e, ok := r.claimEstimate(l, ""); ok {
			detail = stats.EstimateDetail(detail, e)
		} else {
			// Estimates are kept but none can be worked out just now: close
			// the Detail, so a session name in "from …" is never read back
			// as the estimate (stats.NoEstimateDetail).
			detail = stats.NoEstimateDetail(detail)
		}
	}
	return detail
}

// FixBranchIn is the branch a fix-main claim_granted event's Detail records
// (FixMainDetail), and the Detail without it and without the estimate it
// keeps; "" and the Detail without the estimate when it records no branch.
// The branch and the estimate are the last parts, so a session name in
// "from …" can't pass for them.
func FixBranchIn(detail string) (branch, rest string) {
	_, detail, _ = stats.CutEstimate(detail)
	_, detail, _ = stats.CutTier(detail)
	if i := strings.LastIndex(detail, "; "+fixBranchMark); i >= 0 {
		branch, rest = detail[i+len("; "+fixBranchMark):], detail[:i]
	} else if b, ok := strings.CutPrefix(detail, fixBranchMark); ok {
		branch = b
	}
	if branch == "" || strings.ContainsAny(branch, " \t\n") || !strings.Contains(branch, fixBranchName) {
		return "", detail
	}
	return branch, rest
}

// maxRunName caps a run's name in the fix-main task's text.
const maxRunName = 100

// maxRunLink caps a run's link in the fix-main task's text.
const maxRunLink = 300

// cleanLine turns control characters (newlines included) into spaces and
// trims s, so outside text stays on one line.
func cleanLine(s string) string {
	return strings.TrimSpace(strings.Map(func(c rune) rune {
		if c < ' ' || c == 0x7f {
			return ' '
		}
		return c
	}, s))
}

// fixMainTask is the fix-main task for snap (nil when no snapshot is at
// hand: the text then says the runs couldn't be listed), as handed out with
// a claim: its text names the claim's branch (fixBranch, Router.fixBranch).
// With no claim ("", e.g. in the queue) it names none. It has no files, so it
// never blocks other work.
func fixMainTask(snap *snapshot, fixBranch string) *Task {
	branch, failing := fixMainFailing(snap)
	title, _, done := fixMainWords(failing)
	return &Task{Ref: FixMainRef, Title: title, Body: fixMainBody(branch, fixBranch, failing), DoneWhen: done,
		Paths: []string{}, Priority: UrgentPriority, SourceName: "mergepace"}
}

// keptForReason is the answer to an agent other than the one whose merge
// broke main while the fix-main task is kept for that one (grantFixMain):
// the pull request, the agent and until when.
const keptForReason = "Tests are failing on main since #%d merged, and the task to fix them is kept for %s, who made that change, until %s. Call next_task for other work."

// revertFix is what Mergepace's own records say of the revert it opened by
// itself for main's current break ("Undo after main breaks", #5307).
type revertFix struct {
	// PR is the pull request whose merge broke main, Revert the open pull
	// request that undoes it.
	PR, Revert int
	// Agent is who made PR: the agent of the newest claim on its task
	// before it merged, "" when that isn't known.
	Agent string
	// At is when the revert was opened.
	At time.Time
}

// revertFixOf is the revert Mergepace opened by itself for main's current
// break in repo (snap), while it is open: from the newest auto_reverted
// event recorded since the break started (breakSince, else redSeen, as
// fixMainPRs; none when neither is known), never from what a pull request
// says. Its agent comes from the merged pull request's pr_merged event
// (its task) and the newest claim_granted event on that task before the
// merge. false while main is green or can't be read, and when there is no
// such revert, or it isn't open.
func (r *Router) revertFixOf(repo string, snap *snapshot) (revertFix, bool) {
	if snap == nil || r.Events == nil || !snap.mainKnown || !snap.signals.MainRed {
		return revertFix{}, false
	}
	since := r.breakSince(repo, snap.greenAt)
	if since.IsZero() {
		if since = r.redSeen(repo, snap.redFrom, snap.failing); since.IsZero() {
			return revertFix{}, false
		}
	}
	lists := [][]events.Event{r.Events.KeptLonger(repo), r.Events.Recent(repo, fixClaimScan)}
	var rf revertFix
	for _, list := range lists {
		for _, e := range list {
			if e.Kind != events.AutoReverted || e.PR <= 0 || e.At.Before(since) || !e.At.After(rf.At) {
				continue
			}
			n, err := strconv.Atoi(e.Detail)
			if err != nil || n <= 0 || !slices.ContainsFunc(snap.inFlight, func(f InFlight) bool { return f.PR == n && !f.fork }) {
				continue
			}
			rf = revertFix{PR: e.PR, Revert: n, At: e.At}
		}
	}
	if rf.Revert == 0 {
		return revertFix{}, false
	}
	rf.Agent = changeAgent(lists, rf.PR)
	return rf, true
}

// changeAgent is the agent that made pull request pr, from lists (a
// repository's events): the newest claim_granted on the task its
// pr_merged event names, granted before it merged. "" when not known.
func changeAgent(lists [][]events.Event, pr int) string {
	var task string
	var merged time.Time
	for _, list := range lists {
		for _, e := range list {
			if e.Kind == events.PRMerged && e.PR == pr && e.Task != "" {
				task, merged = e.Task, e.At
			}
		}
	}
	if task == "" {
		return ""
	}
	var agent string
	var at time.Time
	for _, list := range lists {
		for _, e := range list {
			if e.Kind == events.ClaimGranted && e.Agent != "" && strings.EqualFold(e.Task, task) && e.At.Before(merged) && e.At.After(at) {
				agent, at = e.Agent, e.At
			}
		}
	}
	return agent
}

// fixMainKeptFor is the agent the fix-main task is kept for at now (see
// grantFixMain): who made the change Mergepace's own revert undoes, for as
// long as a claim lasts from the revert. "" when it is kept for no one, or
// the claim length can't be read.
func (r *Router) fixMainKeptFor(repo string, snap *snapshot, now time.Time) string {
	rf, ok := r.revertFixOf(repo, snap)
	if !ok || rf.Agent == "" {
		return ""
	}
	ttl, err := r.TTLFor(repo)
	if err != nil || !now.Before(rf.At.Add(ttl)) {
		return ""
	}
	return rf.Agent
}

// fixMainTaskFor is fixMainTask for repo: while the revert Mergepace
// opened by itself for this break is open (revertFixOf), it is titled
// "Fix #N: it broke main" and its steps link the revert.
func (r *Router) fixMainTaskFor(repo string, snap *snapshot, fixBranch string) *Task {
	t := fixMainTask(snap, fixBranch)
	if rf, ok := r.revertFixOf(repo, snap); ok {
		t.Title = fmt.Sprintf("Fix #%d: it broke main", rf.PR)
		_, failing := fixMainFailing(snap)
		_, steps, _ := fixMainWords(failing)
		t.Body = fmt.Sprintf(revertFixSteps, rf.Revert, rf.PR, rf.PR) + strings.TrimPrefix(t.Body, steps)
	}
	return t
}

// revertFixSteps replaces fixMainSteps while Mergepace's own revert is
// open: the revert, the pull request it undoes, and that one again.
const revertFixSteps = "Mergepace opened #%d to undo #%d, whose merge made tests fail on main. Find why #%d broke them, fix it in one small pull request, and say which run you fixed."

// failedTwiceNote is added to the fix-main task when a failing run failed
// again on its second attempt (a builder reported a flake and Mergepace ran
// it again, #6445, or anyone did): it is not a flake.
const failedTwiceNote = "Failed twice: not a flake. A failing run was run again and failed again, so don't report it as flaky: find the cause and fix it."

// rerunFailedTwice reports whether a failing workflow run is on its second
// attempt or later: it failed, was run again, and failed again.
func rerunFailedTwice(failing []codehost.Run) bool {
	for _, f := range failing {
		if f.IsCI() && f.Attempt >= 2 {
			return true
		}
	}
	return false
}

// fixMainBody says what to do, which branch to push the fix to (fixBranch;
// left out when ""), and which runs fail on branch, newest first.
func fixMainBody(branch, fixBranch string, failing []codehost.Run) string {
	var b strings.Builder
	_, steps, _ := fixMainWords(failing)
	b.WriteString(steps)
	b.WriteString("\n\n")
	if rerunFailedTwice(failing) {
		b.WriteString(failedTwiceNote)
		b.WriteString("\n\n")
	}
	if fixBranch != "" {
		fmt.Fprintf(&b, "Push the fix to the branch %s and open the pull request from it: while main fails, only a pull request from that branch may merge, and while it is open no one else is given this task.\n\n", fixBranch)
	}
	if len(failing) == 0 {
		fmt.Fprintf(&b, "Mergepace couldn't list the failing runs just now. Look at the newest CI runs on %s to find the one that fails.", branch)
		return b.String()
	}
	fmt.Fprintf(&b, "Failing runs on %s:", branch)
	for _, run := range failing {
		name := cleanLine(run.Name)
		if name == "" {
			name = "(no name)"
		}
		if len(name) > maxRunName {
			name = strings.ToValidUTF8(name[:maxRunName], "") + "…"
		}
		var facts []string
		if run.IsCI() && run.ID != "" { // a check's or status's ID isn't shown anywhere
			facts = append(facts, fmt.Sprintf("run %s", run.ID))
		}
		if sha := run.SHA; sha != "" {
			facts = append(facts, "commit "+sha[:min(len(sha), 7)])
		}
		if !run.Created.IsZero() {
			facts = append(facts, run.Created.UTC().Format("2006-01-02 15:04 UTC"))
		}
		fmt.Fprintf(&b, "\n- %s", name)
		if len(facts) > 0 {
			fmt.Fprintf(&b, ": %s", strings.Join(facts, ", "))
		}
		if link := cleanLine(run.WebURL); link != "" {
			if len(link) > maxRunLink {
				link = strings.ToValidUTF8(link[:maxRunLink], "") + "…"
			}
			fmt.Fprintf(&b, "\n  %s", link)
		}
	}
	return b.String()
}

// ownCheck is Mergepace's own check on commits (web.CheckName): it says
// whether a pull request may merge, not whether tests pass, so it never
// makes main red.
const ownCheck = OwnCheck

// OwnCheck is ownCheck for the web package's test that the two names match.
const OwnCheck = "Mergepace merge rules"

// checkReader is a git host that can read a branch's check runs and commit
// statuses (github.Client.BranchChecks). With a Source without it, only
// workflow runs (BranchRuns) say whether main is red, as before.
type checkReader interface {
	CIChecks(ctx context.Context, owner, name, branch, skip string, actions bool) ([]codehost.Run, error)
}

// runKey is what makes runs the same check: a workflow, or a check run or
// commit status, of one name. A commit status counts like a check run of
// its name (CI that posts a status named "ci" re-reports that check), so
// the newer of the two decides. Workflow runs are kept apart, so a status
// named like a workflow doesn't hide it.
func runKey(r codehost.Run) string {
	kind := r.Kind
	switch {
	case r.IsCI():
		kind = ""
	case kind == codehost.KindStatus:
		kind = codehost.KindCheck
	}
	return string(kind) + "\x00" + r.Name
}

// failingRuns is the newest finished run of each workflow (or check run,
// or commit status) when it failed, newest first. runs is sorted newest
// first in place.
func failingRuns(runs []codehost.Run) []codehost.Run {
	var out []codehost.Run
	seen := map[string]bool{}
	sort.SliceStable(runs, func(i, j int) bool { return runs[i].Created.After(runs[j].Created) })
	for _, r := range runs {
		failed := r.Failing()
		if (r.Result != codehost.RunPassed && !failed) || seen[runKey(r)] {
			continue // not finished, or not the workflow's newest finished run
		}
		seen[runKey(r)] = true
		if failed {
			out = append(out, r)
		}
	}
	return out
}

// breakStart is when the current break on main began, as far as runs show:
// for each workflow whose newest finished run failed, the time of its
// newest successful run, and the earliest of those. It is zero when a
// failing workflow has no successful run in runs (the break may be older:
// nothing is ruled out), or when nothing fails.
func breakStart(runs []codehost.Run) time.Time {
	type latest struct {
		finished, success time.Time
		failed            bool
	}
	byName := map[string]*latest{}
	for _, r := range runs {
		failed := r.Failing()
		if r.Result != codehost.RunPassed && !failed {
			continue
		}
		l := byName[runKey(r)]
		if l == nil {
			l = &latest{}
			byName[runKey(r)] = l
		}
		if r.Created.After(l.finished) {
			l.finished, l.failed = r.Created, failed
		}
		if r.Result == codehost.RunPassed && r.Created.After(l.success) {
			l.success = r.Created
		}
	}
	var start time.Time
	for _, l := range byName {
		if !l.failed {
			continue
		}
		if l.success.IsZero() {
			return time.Time{}
		}
		if start.IsZero() || l.success.Before(start) {
			start = l.success
		}
	}
	return start
}

// redStart is since when main has surely been red, as far as runs show:
// for each workflow that fails now (its newest run that passed or failed,
// as failingRuns decides it, failed), when the earliest run of its
// unbroken failing streak among runs finished (UpdatedAt, or CreatedAt
// when that is earlier or unknown), and the earliest of those. That
// workflow has failed ever since, so main has been red since then whatever
// else ran. Runs not finished yet are passed over, and so are cancelled,
// skipped and neutral runs newer than the workflow's newest failure; below
// that failure, any finished run that isn't a failure (a pass, but also
// cancelled, skipped, neutral …) ends the streak, since it can't show main
// stayed red (fail closed). Zero when nothing fails or no failing streak
// has a time.
func redStart(runs []codehost.Run) time.Time {
	type streak struct {
		from      time.Time
		ended     bool // a passing run came before (older than) the streak
		newestBad bool // the workflow's newest finished run failed
		seen      bool
	}
	sorted := slices.Clone(runs)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Created.After(sorted[j].Created) })
	byName := map[string]*streak{}
	for _, r := range sorted {
		if r.Result == "" {
			continue // not finished yet
		}
		failed := r.Failing()
		st := byName[runKey(r)]
		if st == nil {
			st = &streak{}
			byName[runKey(r)] = st
		}
		if !st.seen {
			if r.Result != codehost.RunPassed && !failed {
				// Cancelled, skipped, neutral …: as in failingRuns, it
				// doesn't decide whether the workflow fails now.
				continue
			}
			st.seen, st.newestBad = true, failed
		}
		if !st.newestBad || st.ended {
			continue
		}
		if !failed {
			st.ended = true
			continue
		}
		at := r.Created
		if r.Updated.After(at) {
			at = r.Updated
		}
		if !at.IsZero() {
			st.from = at
		}
	}
	var start time.Time
	for _, st := range byName {
		if st.newestBad && !st.from.IsZero() && (start.IsZero() || st.from.Before(start)) {
			start = st.from
		}
	}
	return start
}

// saysFixMain says whether f, an open pull request, says it fixes the
// fix-main task ("Fixes mergepace:fix-main"), comes from the same
// repository (not a fork) and was opened for the current break, not before
// the failing workflows last passed (a pull request with no known opening
// time counts). It is outside text: it never makes f the fix (fixMainPRs
// decides that); it only lets a pull request the merge brake refuses be
// named (MainState.Unrecognised, #3061).
func (f InFlight) saysFixMain(snap *snapshot) bool {
	if f.PR == 0 || f.fork || !slices.Contains(f.fixes, FixMainRef) {
		return false
	}
	return snap.greenAt.IsZero() || f.opened.IsZero() || !f.opened.Before(snap.greenAt)
}

// fixMainClaims are the agents holding a claim on the fix-main task among
// active (a repository's claims).
func fixMainClaims(active []lease.Lease) []string {
	var out []string
	for _, l := range active {
		if l.Task == FixMainRef {
			out = append(out, l.Agent)
		}
	}
	return out
}

// fixMainPulls are the open pull requests in snap that are the fix for
// main's current break (fixMainPRs: from Mergepace's records, as the merge
// brake lets them merge), as "PR #12": a fixer that gave its claim back
// after opening its pull request still holds the task while that pull
// request is open. One that only says it fixes main ("Fixes
// mergepace:fix-main") from another branch doesn't hold it (#3061): the
// brake would never let it merge, so main would stay red with nobody
// fixing it. Pull requests in except (by number) don't count: the
// claimer's own (see claimFixMain).
func (r *Router) fixMainPulls(repo string, snap *snapshot, active []lease.Lease, except map[int]string) []string {
	if snap == nil {
		return nil
	}
	fix := r.fixMainPRs(repo, snap, active)
	var out []string
	for _, f := range snap.inFlight {
		if _, own := except[f.PR]; own {
			continue
		}
		if slices.Contains(fix, f.PR) {
			out = append(out, f.Source)
		}
	}
	return out
}

// fixMainHolders are who holds the fix-main task: the agents with a claim
// on it among active (the repository's claims), then the pull requests
// that fix it (fixMainPulls), leaving out the pull requests in except.
func (r *Router) fixMainHolders(repo string, snap *snapshot, active []lease.Lease, except map[int]string) []string {
	return append(fixMainClaims(active), r.fixMainPulls(repo, snap, active, except)...)
}

// runnerLostReason is the answer while main is red only because CI runners
// were lost: no code is broken, so no agent is sent to fix it.
const runnerLostReason = "Tests on main stopped because the CI runner was lost, not because of the code, so there is nothing for an agent to fix: a person needs to re-run the run and check the runner. Merges wait until then; call next_task for other work."

// lostLocked is the runner-lost cache, made on first use; when full it
// gives up the busiest organization's oldest answer, never another's
// (#3508). The caller holds r.mu.
func (r *Router) lostLocked() *listcache.LRU[string, bool] {
	if r.lost == nil {
		r.lost = listcache.NewLRU[string, bool](maxLostKept, maxLostKept, repoOwner)
	}
	return r.lost
}

// maxLostKept caps the runner-lost answers a Router remembers.
const maxLostKept = 500

// runnerReader is a git host that can tell a failed run that failed only
// because its runner was lost (github.Client.RunnerLost). With a Source
// without it, every failing run counts as a failure, as before.
type runnerReader interface {
	CIRunnerLost(ctx context.Context, owner, name, runID string, attempt int) (bool, error)
}

// LostRun is a run on main that failed only because its CI runner was
// lost: what Stuck shows so a person can re-run it.
type LostRun struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	// Link is the run's page on the git host; empty when it isn't known.
	Link string `json:"link,omitempty"`
}

// Ref names the run for people: its link, or "run <ID>" when the link
// isn't known; empty for a nil run.
func (l *LostRun) Ref() string {
	if l == nil {
		return ""
	}
	if l.Link != "" {
		return l.Link
	}
	return fmt.Sprintf("run %d", l.ID)
}

// runNumber is a run's ID as the number older answers give; 0 when the code
// host's IDs aren't numbers (its link still names the run).
func runNumber(id string) int64 {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// lostRun is snap's newest lost run, or nil when main isn't red only
// because runners were lost.
func lostRun(snap *snapshot) *LostRun {
	if snap == nil || len(snap.lost) == 0 {
		return nil
	}
	run := snap.lost[0]
	link := cleanLine(run.WebURL)
	if len(link) > maxRunLink {
		link = "" // a link cut short wouldn't open
	}
	name := cleanLine(run.Name)
	if len(name) > maxRunName {
		name = strings.ToValidUTF8(name[:maxRunName], "") + "…"
	}
	return &LostRun{ID: runNumber(run.ID), Name: name, Link: link}
}

// runnerLost is failing (newest first) when every failing run failed only
// because its CI runner was lost, and nil otherwise. It fails closed: when
// the Source can't tell, or any run's jobs can't be read, it is nil and
// main counts as broken, as for any failure. Answers are kept per run
// attempt (a finished attempt's jobs don't change; a re-run is a new
// attempt), so each is read from the git host once.
func (r *Router) runnerLost(ctx context.Context, repo string, failing []codehost.Run) []codehost.Run {
	rr, ok := r.SrcOf(repo).(runnerReader)
	if !ok || len(failing) == 0 {
		return nil
	}
	for _, run := range failing {
		if !run.IsCI() {
			return nil // a check run or status: no jobs to read, a real failure
		}
	}
	owner, name, _ := strings.Cut(repo, "/")
	for _, run := range failing {
		key := fmt.Sprintf("%s#%s.%d", strings.ToLower(repo), run.ID, run.Attempt)
		r.mu.Lock()
		cache := r.lostLocked()
		r.mu.Unlock()
		lost, known := cache.Get(key)
		if !known {
			var err error
			if lost, err = rr.CIRunnerLost(ctx, owner, name, run.ID, run.Attempt); err != nil {
				return nil
			}
			cache.Put(key, lost)
		}
		if !lost {
			return nil
		}
	}
	return failing
}

// mainBrokenWait is the answer while main is red and the fix-main task
// isn't free: runners were lost (nothing to fix; lost), or fixers hold it.
// next_task then hands out other work instead (nextOn); claim_task on the
// fix-main task answers it.
func mainBrokenWait(lost bool, fixers []string) Result {
	if lost {
		return Result{Status: Wait, Why: MainBroken, Reason: runnerLostReason}
	}
	return Result{Status: Wait, Why: MainBroken, Reason: fmt.Sprintf(mainBeingFixedReason, strings.Join(fixers, ", "))}
}

// PullWorkflowStore says which workflow files the repository's kept CI runs
// show on pull requests or merge train branches (#304). An error or an empty
// list means it can't be told, and every failing run counts as a test run.
type PullWorkflowStore interface {
	PullWorkflows(ctx context.Context, repo string) ([]string, error)
}

// deployOnlyReason is the answer while main is red only because a deploy
// workflow failed (%s: the failing runs' names): the code may be fine, so no
// agent is sent to fix it.
const deployOnlyReason = "%s failed on main. That isn't a workflow that runs on pull requests, so the code may be fine and no agent is sent to fix it yet: re-run it. If it fails again, an agent gets the task to fix it. Merges wait until it passes; call next_task for other work."

// onlyDeploys is true when every one of failing is a workflow run whose file
// isn't among those the repository's kept runs show on pull requests or
// merge train branches, while some other workflow does run there. It fails
// closed: with no way to read them, no kept pull request runs, or a failing
// run that has no file (a check or status), it is false and the fixer starts
// as for any failure.
func (r *Router) onlyDeploys(ctx context.Context, repo string, failing []codehost.Run) bool {
	if r.PullWorkflows == nil || len(failing) == 0 {
		return false
	}
	paths, err := r.PullWorkflows.PullWorkflows(ctx, repo)
	if err != nil || len(paths) == 0 {
		return false
	}
	for _, run := range failing {
		if !run.IsCI() || run.WorkflowPath == "" || slices.Contains(paths, run.WorkflowPath) {
			return false
		}
	}
	return true
}

// deployOnlyWait is the answer to the fix-main task while only deploy
// workflows fail on main (snap.deployOnly), naming them as Today does.
func deployOnlyWait(snap *snapshot) Result {
	_, failing := fixMainFailing(snap)
	list := "A workflow"
	if names := failingNames(failing); len(names) > 0 {
		list = FailingList(names)
	}
	return Result{Status: Wait, Why: MainBroken, Reason: fmt.Sprintf(deployOnlyReason, list)}
}

// nextFixMain is Next while main is red: an agent that already holds a task
// keeps it (this loop only catches a claim made between renewHeld and the
// lock); otherwise the fix-main task goes to the first agent that asks,
// whatever the pace target says. When it isn't free the answer is
// mainBrokenWait, and nextOn hands out other work instead.
func (r *Router) nextFixMain(repo, agent string, by lease.By, snap *snapshot, h *handOut) (Result, error) {
	holder := by.Holder
	unlock := r.lockRepo(repo)
	defer unlock()
	now := r.now()
	active, err := r.Leases.ReadActive(repo, now)
	if err != nil {
		return Result{}, err
	}
	for _, l := range active {
		if !mine(l, agent, holder) {
			continue
		}
		nl, err := r.Leases.RenewBy(l.ID, holder, r.RenewTTL(repo, l), now)
		if err != nil {
			return Result{}, err
		}
		t := &Task{Ref: l.Task, Paths: l.Paths}
		if l.Task == FixMainRef {
			t = r.fixMainTaskFor(repo, snap, r.fixBranch(repo, nl.ID))
		}
		return Result{Status: Assigned, Reason: "You already hold this task; your claim was renewed.",
			Task: t, Lease: &nl, Own: firstOwn(ownPulls(snap, l.Task, l.Agent))}, nil
	}
	return r.grantFixMain(repo, agent, by, snap, now, active, nil, h)
}

// claimFixMain is Claim on the fix-main task: granted only while main is
// red and to one agent at a time. The task holds no files, whatever paths
// the caller named.
//
// The task's own open pull request doesn't block the claim, as for any
// task: a marked pull request agent may push to (ownPulls, the mayBeOwn
// rule) is left out of the holders and named in the answer (own_pull), so
// review findings on it can be fixed while main is red. Anyone else's
// marked pull request still holds the task (next_task then hands out other
// work).
func (r *Router) claimFixMain(repo, agent string, by lease.By, snap *snapshot, h *handOut) (Result, error) {
	holder := by.Holder
	if !snap.signals.MainRed {
		return Result{Status: Empty, Why: NoFreeTask, Reason: "Tests pass on main, so there is nothing to fix. Call next_task for your next task."}, nil
	}
	own := ownPulls(snap, FixMainRef, agent)
	unlock := r.lockRepo(repo)
	defer unlock()
	now := r.now()
	active, err := r.Leases.ReadActive(repo, now)
	if err != nil {
		return Result{}, err
	}
	if l, ok := lease.HeldIn(active, agent, FixMainRef, holder); ok {
		nl, err := r.Leases.RenewBy(l.ID, holder, r.RenewTTL(repo, l), now)
		if err != nil {
			return Result{}, err
		}
		return Result{Status: Assigned, Reason: "Claim renewed.", Task: r.fixMainTaskFor(repo, snap, r.fixBranch(repo, nl.ID)), Lease: &nl, Own: firstOwn(own)}, nil
	}
	return r.grantFixMain(repo, agent, by, snap, now, active, own, h)
}

// grantFixMain gives agent the fix-main task unless main is red only
// because CI runners were lost (nothing to fix) or someone holds it: a
// claim, or an open pull request that fixes it other than agent's own (own,
// by number; nil on next_task, where every marked pull request counts).
// repo's lock is held and active is its claims, read for this decision. An
// agent may hold it next to another task it claimed.
//
// Under usage limits (h) the hand-out is a fix round: held in quiet hours
// and at a plan limit, and it reserves its estimate, which may use a
// budget's reserve (work in flight).
func (r *Router) grantFixMain(repo, agent string, by lease.By, snap *snapshot, now time.Time, active []lease.Lease, own map[int]string, h *handOut) (Result, error) {
	holder := by.Holder
	if snap != nil && snap.lost != nil {
		return mainBrokenWait(true, nil), nil
	}
	if fixers := r.fixMainHolders(repo, snap, active, own); len(fixers) > 0 {
		return mainBrokenWait(false, fixers), nil
	}
	if snap != nil && snap.deployOnly {
		return deployOnlyWait(snap), nil
	}
	// No claim on settings that can't be read (ConfigFor).
	ttl, err := r.TTLFor(repo)
	if err != nil {
		return Result{}, err
	}
	if rf, ok := r.revertFixOf(repo, snap); ok && rf.Agent != "" && !agentname.Same(agent, rf.Agent) {
		// Offered first to the agent whose merge broke main (#5308), for
		// as long as a claim lasts from the revert.
		if until := rf.At.Add(ttl); now.Before(until) {
			return Result{Status: Wait, Why: MainBroken, Reason: fmt.Sprintf(keptForReason, rf.PR, agentname.Base(rf.Agent), until.UTC().Format("15:04 UTC"))}, nil
		}
	}
	if res, ok := h.held(); ok {
		return res, nil
	}
	var w Reservation
	if h != nil {
		w = h.forTask(Task{Ref: FixMainRef}, true)
	}
	l, err := r.Leases.GrantReserved(repo, agent, by, FixMainRef, nil, ttl, now, claimCheck(Task{Ref: FixMainRef}, agent, holder, nil), r.withinFor(h, repo, w))
	if c, ok := asClash(err); ok && c.sameTask {
		// Another server copy gave it out since the claims were read.
		return mainBrokenWait(false, []string{c.held.Agent}), nil
	}
	if res, ok := h.usageRefused(err, w); ok {
		return res, nil
	}
	if err != nil {
		return Result{}, err
	}
	return Result{Status: Assigned, Reason: fixMainGranted(snap, firstOwn(own)), Task: r.fixMainTaskFor(repo, snap, r.fixBranch(repo, l.ID)), Lease: &l, Own: firstOwn(own)}, nil
}

// noteMain remembers whether repo's default branch is red. When it is
// green, every claim on the fix-main task ends as done, and a main_fixed
// event is recorded if main was red before (as this server saw it, or as a
// claim on the fix-main task shows after a restart). Called only after the
// runs were read.
func (r *Router) noteMain(repo, branch string, red bool, now time.Time) {
	key := strings.ToLower(repo)
	unlock := r.lockRepo(repo)
	defer unlock()
	r.mu.Lock()
	was := r.red[key]
	if red {
		if r.red == nil {
			r.red = map[string]bool{}
		}
		r.red[key] = true
	} else {
		delete(r.red, key)
	}
	r.mu.Unlock()
	if red {
		return
	}
	// For the event's wording only: claims that can't be read name no one.
	fixers := fixMainClaims(r.Leases.Active(repo, now))
	// A failed save still ended the claims in memory; the next save writes it.
	n, _ := r.Leases.ReleaseTaskAs(repo, FixMainRef, "done")
	if !was && n == 0 {
		return
	}
	r.Events.Add(events.Event{At: now, Repo: repo, Kind: events.MainFixed, Agent: strings.Join(fixers, ", "),
		Task: FixMainRef, Detail: "tests pass on " + branch + " again"})
}

// FixMainPulls are the numbers of repo's open pull requests that are the
// fix for main's current break (fixMainPRs: the same list as
// MainState.FixPulls, so the dispatcher and the merge brake agree, #3061),
// from the same snapshot as Status and OpenPulls (see view and Fresh).
// None while main is green: a pull request is the fix for main only while
// main is broken.
func (r *Router) FixMainPulls(ctx context.Context, repo string) ([]int, error) {
	snap, err := r.view(ctx, repo)
	if err != nil {
		return nil, hostErr(err)
	}
	return r.fixMainPRs(repo, snap, r.claimsShown(repo)), nil
}

// MainFailingHead is the commit main's current red is on: the one commit
// every failing run on the default branch ran on, from the same snapshot
// as Status (no read of its own). "" while main is green, when its runs
// aren't known, when the failing runs are on more than one commit (each
// may fail apart from the others), or when one is a commit status (it has
// no jobs to match): a caller then knows nothing of main's failures
// (#4738).
func (r *Router) MainFailingHead(ctx context.Context, repo string) (string, error) {
	snap, err := r.view(ctx, repo)
	if err != nil {
		return "", hostErr(err)
	}
	if !snap.mainKnown || !snap.signals.MainRed || len(snap.failing) == 0 {
		return "", nil
	}
	sha := ""
	for _, f := range snap.failing {
		if f.Kind == codehost.KindStatus || f.SHA == "" || (sha != "" && !strings.EqualFold(f.SHA, sha)) {
			return "", nil
		}
		sha = f.SHA
	}
	return sha, nil
}
