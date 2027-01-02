package web

import (
	"time"

	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/decisions"
	"github.com/mergepace/mergepace/internal/deploy"
	"github.com/mergepace/mergepace/internal/designdraft"
	"github.com/mergepace/mergepace/internal/designstart"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/prompts"
	"github.com/mergepace/mergepace/internal/repoprompt"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/runend"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/taskbrief"
)

// apiStartKey makes a start key for one start of the request's worker key:
// {"repo": "owner/name"}. A "start_id" sent with it is ignored: Mergepace
// always picks the start ID (#1642). The repository must be one of the key's, the App installed on
// it, and the key's maker must still have write access to it (#388).
func (s *Server) apiStartKey(w http.ResponseWriter, r *http.Request) {
	c, ok := keyClaims(r)
	if !ok || c.Kind != agenttoken.KindWorker {
		writeErr(w, http.StatusForbidden, msgOnlyComputerKey)
		return
	}
	var req struct {
		Repo string `json:"repo"`
		// StartID is still accepted from older workers but ignored:
		// Mergepace always picks the start ID, so no key can carry the
		// ID of another run's start (#1642).
		StartID string `json:"start_id"`
		// Tier is the run's highest tier; empty: no limit.
		Tier string `json:"tier"`
		// Rule and Task: for a planner or improver key, the start the
		// work check said it would be. Only compared with Mergepace's own
		// decision, never recorded as sent (#2535).
		Rule string `json:"rule"`
		Task string `json:"task"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !validRepo(req.Repo) {
		writeErr(w, http.StatusUnprocessableEntity, `Send "repo" (owner/name).`)
		return
	}
	req.StartID = launcher.NewStartID()
	// Repositories outside the key look the same as unknown ones.
	if !c.Serves(req.Repo) {
		writeErr(w, http.StatusNotFound, "This computer's key isn't for that repository.")
		return
	}
	if !s.repoStillServed(w, r, req.Repo) {
		return
	}
	if !s.makerStillWrites(w, r, c, req.Repo) {
		return
	}
	if req.Tier != "" && req.Tier != "light" && req.Tier != "standard" && req.Tier != "strong" {
		writeErr(w, http.StatusUnprocessableEntity, `"tier" must be "light", "standard" or "strong".`)
		return
	}
	// A planner's or improver's start is recorded before its key is made,
	// so the dispatcher and the work check count it like a start they made
	// (#2535): without the record, the same work kept being reported.
	recorded := false
	if (c.Role == agenttoken.RolePlanner || c.Role == agenttoken.RoleImprover) && s.Launch.Store != nil {
		id, err := s.recordWorkerStart(r.Context(), c.Role, req.Repo, req.StartID, req.Tier, req.Rule, req.Task)
		if err != nil {
			s.Log.Error("recording a worker's start", "repo", req.Repo, "err", err)
			w.Header().Set("Retry-After", "60")
			writeErr(w, http.StatusServiceUnavailable, "Couldn't record the start. Try again in a minute.")
			return
		}
		req.StartID, recorded = id, true
	}
	tok, sc, err := s.Tokens.MakeStartTier(c, req.Repo, req.StartID, req.Tier, s.Now())
	if err == nil {
		err = s.Issued.Add(sc, s.Now())
	}
	if err != nil && recorded {
		// No run gets this start: it doesn't count (dispatch skips failed
		// starts). Best effort: a start left as sent counts until it ages
		// out, which only delays the next one.
		if _, ferr := s.Launch.Store.SetStartOutcome(r.Context(), req.Repo, req.StartID, launcher.ResultFailed, "", "The start key couldn't be made."); ferr != nil {
			s.Log.Warn("marking a worker's start failed", "repo", req.Repo, "start", req.StartID, "err", ferr)
		}
	}
	if errors.Is(err, agenttoken.ErrTooManyStarts) {
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusTooManyRequests, fmt.Sprintf("This computer's key already has %d runs going on %s. Wait for one to give its task back.", agenttoken.MaxLiveStarts, req.Repo))
		return
	}
	if err != nil {
		s.Log.Error("making a start key", "repo", req.Repo, "err", err)
		writeErr(w, http.StatusServiceUnavailable, "Couldn't make a start key. Try again in a minute.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"token": tok, "start_id": sc.Start, "repo": sc.Repo, "role": sc.Role, "tier": sc.Tier,
		"expires": time.Unix(sc.Expires, 0).UTC()})
}

// recordWorkerStart records the start a planner or improver worker key
// makes itself (its --poll mode) under start ID id, or a new one if
// that ID is taken, and returns the ID used. The rule and task are
// Mergepace's own decision (roleWork), recorded only when the worker
// sent the same (what it sent is not trusted, and its agent is told
// what it sent): otherwise, or with no work now, it is a plain planner
// (or improver) start with no task, which still counts toward the
// day's planner starts and holds the next one while it runs (#2535).
//
// Deciding and recording run under the repository's lock
// (workerStartLocks), so two workers asking at once on this server copy
// record the work once: the second decides after the first's start is
// recorded and gets a plain start. Across server copies nothing stops
// both deciding the same work; the dispatcher has the same gap.
func (s *Server) recordWorkerStart(ctx context.Context, role, repo, id, tier, rule, task string) (string, error) {
	unlock, err := workerStartLocks.lock(ctx, strings.ToLower(repo))
	if err != nil {
		return "", err
	}
	defer unlock()
	st := launcher.Start{Repo: repo, Role: launcher.Role(role), Rule: string(dispatch.RulePlanner), At: s.Now(), Result: launcher.ResultSent,
		Reason: fmt.Sprintf("A computer running %ss for %s started this run itself.", role, repo)}
	if role == agenttoken.RoleImprover {
		st.Rule = string(dispatch.RuleImprover)
	}
	d, work, err := s.roleWork(ctx, repo, dispatch.Role(role), dispatch.ParseTier(cmpOr(tier, "standard")))
	if err != nil {
		// Recorded as a plain start: it can't be told what this one is for.
		s.Log.Warn("deciding a worker's start", "repo", repo, "err", err)
	}
	if err == nil && work && rule != "" && string(d.Rule) == rule && d.Task == task {
		st.Rule, st.Task, st.PR, st.Head, st.ReviewID, st.Reason = string(d.Rule), d.Task, d.PR, d.Head, d.ReviewID, d.Reason
	}
	for try := 0; ; try++ {
		st.ID = id
		err := s.Launch.Store.AddStart(ctx, st)
		if err == nil || !errors.Is(err, store.ErrStartIDTaken) || try == 2 {
			return id, err
		}
		id = launcher.NewStartID()
	}
}

// workerStartLocks is a lock per repository (lower case) held while a
// planner's or improver's own start is decided and recorded
// (recordWorkerStart). Shared by every Server in the process, as a
// repository is.
var workerStartLocks keyedLocks

// apiWorkPeek says whether a repository of the worker key has work for its
// role (#468): {"repo": "owner/name", "tier": "<highest tier it serves>"}.
// Builders: a free task of that tier or below. Reviewers: pull requests
// waiting for review or ready to merge, by number. It claims nothing, so a
// worker asks it before getting a start key.
func (s *Server) apiWorkPeek(w http.ResponseWriter, r *http.Request) {
	c, ok := keyClaims(r)
	if !ok || c.Kind != agenttoken.KindWorker {
		writeErr(w, http.StatusForbidden, msgOnlyComputerKey)
		return
	}
	var req struct {
		Repo string `json:"repo"`
		Tier string `json:"tier"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !validRepo(req.Repo) {
		writeErr(w, http.StatusUnprocessableEntity, `Send "repo" (owner/name) and, optionally, "tier".`)
		return
	}
	if !c.Serves(req.Repo) {
		writeErr(w, http.StatusNotFound, "This computer's key isn't for that repository.")
		return
	}
	if !s.makerStillWrites(w, r, c, req.Repo) {
		return
	}
	if s.Router == nil {
		writeErr(w, http.StatusServiceUnavailable, "This server has no task router; run it with mergepace serve.")
		return
	}
	busy := func(err error) {
		s.Log.Warn("work peek", "repo", req.Repo, "err", err)
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, "Couldn't read "+req.Repo+" just now. Try again in a minute.")
	}
	max := dispatch.ParseTier(cmpOr(req.Tier, "standard"))
	out := map[string]any{"repo": req.Repo, "role": c.Role}
	if c.Role == agenttoken.RoleBuilder {
		// A free task of the tiers served, or main to fix (next_task hands
		// that out first). Cached reads only: no pull request is read.
		// Fixes after review aren't handed out by next_task yet (#470).
		st, err := s.Router.Status(r.Context(), req.Repo)
		if err != nil {
			busy(err)
			return
		}
		held := false
		for _, l := range st.Leases {
			held = held || l.Task == dispatch.FixMainTask
		}
		q, err := s.Router.Queue(r.Context(), req.Repo)
		if err != nil {
			busy(err)
			return
		}
		// Main red only because CI lost its runners isn't work: a person
		// re-runs the run (#957).
		fix := st.MainRed && st.MainRunnerLost == nil && !st.MainDeployOnly && !held
		out["work"] = (q.Ready > 0 && dispatch.TierAtMost(dispatch.ParseTier(q.FreeTier), max)) || fix
		writeJSON(w, http.StatusOK, out)
		return
	}
	if c.Role == agenttoken.RolePlanner || c.Role == agenttoken.RoleImprover {
		// Work when the dispatcher's own rule would start one now: rule 3b
		// for a planner, 7a for an improver (launch design, "Mergepace
		// runs the team").
		start, work, err := s.roleWork(r.Context(), req.Repo, dispatch.Role(c.Role), max)
		if err != nil {
			busy(err)
			return
		}
		out["work"] = work
		if work {
			// Which start it would be, for a worker that makes its own
			// starts (--poll): it sends them back with its start-key call,
			// where they are recorded only if Mergepace decides the same
			// (#2535).
			out["rule"], out["task"] = string(start.Rule), start.Task
		}
		if c.Role == agenttoken.RolePlanner {
			// The labels the planner's role text names, for a worker
			// that makes its own starts (--poll): start_info doesn't
			// know those. Left out when the settings can't be read, so
			// the worker starts no planner on the defaults (#2500).
			if l, ok := s.plannerLabelSet(req.Repo); ok {
				out["labels"] = l
			}
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	if c.Role != agenttoken.RoleReviewer {
		// A role not known here has no work (fail closed).
		out["work"] = false
		writeJSON(w, http.StatusOK, out)
		return
	}
	f, err := s.repoFacts(r.Context(), req.Repo, false) // no CI reads: the work check never uses CIFailing
	if err != nil {
		busy(err)
		return
	}
	var prs []int
	strong := false
	for _, p := range f.WaitingReview {
		if !p.Strong || max == dispatch.TierStrong {
			prs = append(prs, p.PR)
			strong = strong || p.Strong
		}
	}
	for _, p := range f.ReadyToMerge {
		prs = append(prs, p.PR)
	}
	// strong: one of them needs a strong reviewer, so the run uses the
	// worker's strong tier.
	out["work"], out["prs"], out["strong"] = len(prs) > 0, prs, strong
	// pr_tasks only when they could be read ({} when none says it closes
	// a task): a worker that gets none can't tell, and fails closed.
	if t := s.prTasks(r.Context(), req.Repo, prs); t != nil {
		out["pr_tasks"] = t
	}
	writeJSON(w, http.StatusOK, out)
}

// roleWork reports, with the start it would make, whether the dispatcher would start an agent of role
// (a planner, rule 3b, or an improver, rule 7a) for repo now, for a worker
// serving tiers up to max: dispatch.Decide on the dispatcher's facts, with
// the repository's starts of the last day (and, for the planner's limit per
// issue, its starts for the questions waiting, whatever their age), its
// budget and its hold, and this worker as the role's one launcher. Nothing
// is work while starting agents is held (a pause, Watch only) or without a
// record of starts to count the limits from (fail closed); starts or
// launchers that can't be read are an error. Any other role has no work
// (fail closed).
func (s *Server) roleWork(ctx context.Context, repo string, role dispatch.Role, max dispatch.Tier) (dispatch.StartRequest, bool, error) {
	var none dispatch.StartRequest
	if (role != dispatch.RolePlanner && role != dispatch.RoleImprover) || s.Launch.Store == nil {
		return none, false, nil
	}
	if why, _ := s.StartsHold(repo); why != "" {
		return none, false, nil
	}
	f, err := s.repoFacts(ctx, repo, false) // no CI reads: neither rule uses CI
	if err != nil {
		return none, false, err
	}
	if f.Repo == "" {
		f.Repo = repo
	}
	now := s.Now()
	recent, err := s.Launch.Store.RecentStarts(ctx, repo, now.Add(-dispatch.BudgetWindow))
	if err != nil {
		return none, false, err
	}
	all := recent
	if db, ok := s.Launch.Store.(headStarter); ok && role == dispatch.RolePlanner && len(f.Questions) > 0 {
		refs := make([]string, 0, len(f.Questions))
		for _, q := range f.Questions {
			if q.Ref != "" {
				refs = append(refs, q.Ref)
			}
		}
		old, err := db.HeadStarts(ctx, repo, refs)
		if err != nil {
			return none, false, err
		}
		seen := make(map[string]bool, len(recent))
		for _, st := range recent {
			seen[st.ID] = true
		}
		all = slices.Clip(all)
		for _, st := range old {
			if !seen[st.ID] {
				seen[st.ID] = true
				all = append(all, st)
			}
		}
	}
	launchers, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		return none, false, err
	}
	waiting := map[string]bool{}
	for _, l := range launchers {
		if k, ok := s.Launch.kindFor(l.Kind); ok {
			if _, ok := k.(launcher.Availability); ok {
				waiting[l.ID] = true
			}
		}
	}
	// The starts as the dispatcher counts them (dispatch.decideStarts):
	// those the launcher refused or limited don't count.
	starts := s.previewStarts(repo, all)
	budget := f.DailyStarts
	if budget <= 0 {
		budget = dispatch.DefaultBudget
	}
	startsToday, _, err := dispatch.UsedToday(ctx, s.Launch.Store, repo, now.Add(-dispatch.BudgetWindow), recent, waiting)
	if err != nil {
		return none, false, err
	}
	d := dispatch.Decide(dispatch.Facts{Now: now, RepoFacts: f, StartFacts: dispatch.StartFacts{
		Budget:        budget,
		StartsToday:   startsToday,
		Launchers:     map[dispatch.Role]int{role: 1},
		LauncherTiers: map[dispatch.Role]map[dispatch.Tier]int{role: {max: 1}},
		Starts:        starts,
	}})
	for _, st := range d.Starts {
		if st.Role == role {
			return st, true, nil
		}
	}
	return none, false, nil
}

// prTasks gives, for each of the open pull requests prs in repo, the tasks
// it says it closes ("#12") or fixes (a Mergepace task), from the router's
// cached view: a worker whose builder slot took one of them leaves its
// review to another worker (#654). Best effort: what can't be read is left
// out, and only ever makes a worker skip a review, never take one. nil
// when the pull requests couldn't be read (the worker then can't tell
// which tasks they are for, #1067). A pull request that isn't in the cached
// list (opened after it was built) gets no entry, so it reads as unknown;
// one in the list that closes no task gets an empty list.
func (s *Server) prTasks(ctx context.Context, repo string, prs []int) map[int][]string {
	if s.Router == nil {
		return nil
	}
	if len(prs) == 0 {
		return map[int][]string{}
	}
	pulls, err := s.Router.OpenPulls(ctx, repo)
	if err != nil {
		return nil
	}
	out := map[int][]string{}
	for _, p := range pulls {
		if !slices.Contains(prs, p.Number) {
			continue
		}
		refs := []string{} // listed with none: it closes no task
		for _, n := range p.Closes {
			refs = append(refs, "#"+strconv.Itoa(n))
		}
		refs = append(refs, p.Fixes...) // github.FixedTasks: mergepace:<name> only
		out[p.Number] = refs
	}
	return out
}

// reviewTasks is what a reviewer start for one pull request is told of
// the tasks that pull request closes (prTasks), so a worker whose builder
// slot took one leaves the review to another (#654, #1067): nil for any
// other start, or when they couldn't be read; an empty list when it
// closes none.
func (s *Server) reviewTasks(ctx context.Context, st launcher.Start) *[]string {
	if st.Role != launcher.RoleReviewer || st.PR <= 0 {
		return nil
	}
	t := s.prTasks(ctx, st.Repo, []int{st.PR})
	if t == nil {
		return nil
	}
	refs, ok := t[st.PR]
	if !ok {
		return nil
	}
	refs = append([]string{}, refs...)
	return &refs
}

// apiWorkEnd ends one of the worker key's start keys once its run is over:
// {"token": "<start key>"}. A start key with no worker key behind it (from
// CI sign-in) ends itself the same way, sending its own key. A builder
// start fixing a pull request also sends "check_silent" and its agent's
// "last_words" (api_work.go, #6617).
func (s *Server) apiWorkEnd(w http.ResponseWriter, r *http.Request) {
	c, ok := keyClaims(r)
	if !ok || (c.Kind != agenttoken.KindWorker && c.Kind != agenttoken.KindStart) {
		writeErr(w, http.StatusForbidden, "Only a computer's own key (from mergepace login or mergepace setup) or a start key can do this.")
		return
	}
	var req struct {
		Token string `json:"token"`
		workEndWords
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusUnprocessableEntity, `Send "token" (the start key).`)
		return
	}
	sc, err := s.Tokens.Check(req.Token, s.Now())
	mine := sc.Parent == c.Nonce
	if c.Kind == agenttoken.KindStart {
		mine = sc.Nonce == c.Nonce // a start key ends only itself
	}
	if err != nil || sc.Kind != agenttoken.KindStart || !mine {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ended"}) // nothing of this key's left
		return
	}
	if _, err := s.Issued.Cancel(sc.Nonce, "run ended", s.Now()); err != nil {
		s.Log.Warn("could not end a run's key", "err", err)
	}
	// The skills in force are read as the start's own key, which this key
	// proved it owns: a worker key itself reads no references
	// (referenceWriter), so its end would count none (#1365).
	asStart := context.WithValue(context.WithValue(r.Context(), keyClaimsKey{}, sc), scopeKey{}, sc.Repo)
	skillsNote(s)(asStart, sc.Repo, sc.Start, req.Skills)
	if req.Check {
		// Before its claims are given back, so the dispatcher still sees
		// the builder at work until its end is checked (api_work.go).
		s.noteSilentEnd(r.Context(), sc.Repo, sc.Start, req.Words)
	}
	s.releaseHeldBy(r.Context(), sc.Repo, "token:"+sc.Nonce)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ended"})
}

// releaseHeldBy gives back the claims holder holds in repo: an ended
// start key's (each key holds only its own claims), so a task its run took
// and didn't give back doesn't keep its files busy until the claim
// expires. A claim it can't give back now expires as usual.
func (s *Server) releaseHeldBy(ctx context.Context, repo, holder string) {
	if s.Router == nil || s.Router.Leases == nil || repo == "" || holder == "token:" {
		return
	}
	held, err := s.Router.Leases.ReadActive(repo, s.Now())
	if err != nil {
		s.Log.Warn("ending a start key: reading its claims", "repo", repo, "err", err)
		return
	}
	// One deadline for every claim's lookup (handoff_ended.go), kept when
	// the worker stops waiting for the answer.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
	defer cancel()
	released := false
	for _, l := range held {
		if l.Holder != holder {
			continue
		}
		// Work the run pushed but didn't hand back is saved with its task
		// rather than forgotten (handoff_ended.go); then the claim is
		// given back as before.
		s.saveEndedRunBranch(ctx, l)
		if err := s.Router.Leases.Release(l.ID); err != nil && !errors.Is(err, lease.ErrNotFound) {
			s.Log.Warn("ending a start key: giving back a claim", "repo", repo, "err", err)
			continue
		}
		released = true
	}
	if released {
		s.afterRelease(repo)
	}
}

// start_info (launch design, "Mergepace runs the team", part 1, #662): a
// run Mergepace started asks, with the start ID from its start text, what
// it was started for and the role text it follows. Only a caller with
// write access to the start's repository gets an answer; a role-bound key
// only for starts of its own role, a start key only for its own start.
// The first caller is bound to the start (its connector account or its
// key; asking again with the same one answers again), later callers are
// told it is taken. It answers only while the start is sent or pending, at
// most launcher.StartInfoWindow after it was made, and counts as the
// start's call-in. The answer holds no outside text: "why" holds only
// numbers and refs, never titles or bodies.

// startInfoAnswer is what start_info and GET /api/v1/starts/{start_id}
// answer.
type startInfoAnswer struct {
	// The must-read references for the start's role, first
	// (mustReader.start).
	mustReadPart
	StartID string   `json:"start_id"`
	Repo    string   `json:"repo"`
	Role    string   `json:"role"`
	Tier    string   `json:"tier"`
	Why     startWhy `json:"why"`
	// RoleText is what the run does: its instructions. RoleTextVersion
	// changes whenever the text does.
	RoleText        string `json:"role_text"`
	RoleTextVersion string `json:"role_text_version"`
	// Skills are the skills for the start's role, also listed in RoleText
	// (answerReferences). Left out when there are none.
	Skills []skillOut `json:"skills,omitempty"`
	// SkillsOnly is skills_only in force (#180): the worker starts an
	// agent that can limit skills with only the ones in Skills. Left out
	// when it is off.
	SkillsOnly bool `json:"skills_only,omitempty"`
	// ApprovalKey is a reviewer start's approval key (#2375): given once,
	// in the first answer through the connector, never in the role text.
	// Empty for every other answer.
	ApprovalKey string `json:"approval_key,omitempty"`
	// ApprovalKeyMissing is why a reviewer start's first answer through
	// the connector has no approval key (#3167), in plain words; never the
	// key. AccountClaimedTasks, with it, says the connector account has
	// claimed tasks in the repository, so its approvals without a key
	// don't count. Both left out otherwise.
	ApprovalKeyMissing  string `json:"approval_key_missing,omitempty"`
	AccountClaimedTasks bool   `json:"account_claimed_tasks,omitempty"`
	// RecoveryCase is a recovery start's case: Mergepace's own facts about
	// what is stuck, nothing from outside (#171). Left out for the other
	// roles.
	RecoveryCase string `json:"recovery_case,omitempty"`
	// RecoveryKey is a recovery start's recovery key, given once in the
	// first answer through the connector, like ApprovalKey: only it can
	// answer (recovery_answer's key). Empty for every other answer.
	RecoveryKey string `json:"recovery_key,omitempty"`
	// RecoveryKeyMissing is why a recovery start's answer through the
	// connector has no recovery key, in plain words (one of the
	// keyMissing reasons); never the key. Left out otherwise.
	RecoveryKeyMissing string `json:"recovery_key_missing,omitempty"`
	// Data is facts for the run, marked as data, not instructions: an
	// improver start's team report (teamreport.go). Left out for the
	// other roles.
	Data *startData `json:"data,omitempty"`
	// Decisions is the newest decisions people recorded for the repository
	// that aren't struck (#4939): background data, marked as outside text,
	// for every role. Left out when there are none.
	Decisions *decisions.Data `json:"decisions,omitempty"`
	// FailingLogs is, for a builder started for failing CI, the end of
	// each failing job's log on its head as saved (start_logs.go, #6640),
	// marked as outside text, or a note that there are none. Left out for
	// every other start.
	FailingLogs *failingLogs `json:"failing_logs,omitempty"`
	// ReviewFindings is, for a builder started to fix requested changes,
	// the newest requested-changes review on the head: its text and inline
	// comments, from an account with write access only (start_review.go,
	// #81), marked as outside text. Left out for every other start.
	ReviewFindings *fixFindings `json:"review_findings,omitempty"`
	// Kind is the kind of reviewer the start was made for
	// (docs/design/kinds/README.md, "Who reviews what"): its run reviews
	// for that kind only, and RoleText is that kind's. Left out for the
	// general reviewer and every other start.
	Kind string `json:"kind,omitempty"`
	// KindsAlsoLook, for the general reviewer, are the kinds of reviewers
	// started for the same commit, also named in RoleText, so it doesn't
	// go deep where they look. Left out when there are none.
	KindsAlsoLook []string `json:"kinds_also_look,omitempty"`
	// Preview, for a Try the app run, is the https address of a ready
	// preview of exactly why.head (#1523, startPreview): the run opens it
	// instead of starting the app. Mergepace never opens it. Outside text
	// from a deploy tool, checked as an address only. Left out when there
	// is none, and for every other start.
	Preview string `json:"preview,omitempty"`
	// TakeNewWork is a builder start's answer to "then take new work": false
	// when no free task fits its tier or the open pull request limit is
	// reached (#6453), with NoNewWorkWhy saying which. Left out for the
	// other roles.
	TakeNewWork  *bool  `json:"take_new_work,omitempty"`
	NoNewWorkWhy string `json:"take_new_work_why,omitempty"`
}

// startWhy is why a start was made, in numbers and refs only.
type startWhy struct {
	Rule     string `json:"rule,omitempty"`
	PR       int    `json:"pr,omitempty"`
	Task     string `json:"task,omitempty"`
	Head     string `json:"head,omitempty"`
	ReviewID string `json:"review_id,omitempty"`
	// PRTasks: for a review start, the tasks the pull request says it
	// closes ([] for none), so a worker whose builder slot took one of
	// them doesn't review it (#654). Left out for builder starts, and when
	// they couldn't be read.
	PRTasks *[]string `json:"pr_tasks,omitempty"`
}

// startInfoErr is a start_info refusal: its words and HTTP status.
type startInfoErr struct {
	code int
	msg  string
}

func (e *startInfoErr) Error() string { return e.msg }

// maxStartsByID is how many repositories' starts with one start ID
// start_info looks through when no repository is named.
const maxStartsByID = 20

// ruleRe is a dispatcher rule name.
var ruleRe = regexp.MustCompile(`^[a-z0-9_-]{1,40}$`)

// validStartID reports whether id is written like a start ID.
func validStartID(id string) bool {
	_, got, ok := launcher.StartIDFromAgent("run-" + id)
	return ok && got == id
}

var (
	errNoStart     = &startInfoErr{http.StatusNotFound, "No start with that ID that you can use. Check the start ID at the end of the message that started you; if it's right, stop."}
	errStartsOff   = &startInfoErr{http.StatusServiceUnavailable, "start_info needs the server's database, and it isn't available right now. Stop; Mergepace starts another run later."}
	errStartTaken  = &startInfoErr{http.StatusConflict, "This start is already taken. Stop."}
	errStartClosed = &startInfoErr{http.StatusGone, "This start has ended, or was made more than 3 hours ago. Stop."}
)

// lookupStart finds start id: in repo when it is named, else among the
// repositories may allows (for a start ID used in several, the caller
// must name the repository). Starts may refuses look missing.
func (s *Server) lookupStart(ctx context.Context, repo, id string, may func(st launcher.Start) (bool, error)) (launcher.Start, error) {
	r, ok := s.Launch.Store.(StartReader)
	if s.Launch.Store == nil || !ok {
		return launcher.Start{}, errStartsOff
	}
	var found []launcher.Start
	if repo != "" {
		st, ok, err := r.Start(ctx, repo, id)
		if err != nil {
			s.Log.Warn("start_info: reading a start", "repo", repo, "start", id, "err", err)
			return launcher.Start{}, errStartsOff
		}
		if ok {
			found = append(found, st)
		}
	} else {
		all, err := r.StartsByID(ctx, id, maxStartsByID)
		if err != nil {
			s.Log.Warn("start_info: finding a start", "start", id, "err", err)
			return launcher.Start{}, errStartsOff
		}
		found = all
	}
	var mine []launcher.Start
	for _, st := range found {
		ok, err := may(st)
		if err != nil {
			return launcher.Start{}, err
		}
		if ok {
			mine = append(mine, st)
		}
	}
	switch {
	case len(mine) == 0:
		return launcher.Start{}, errNoStart
	case len(mine) > 1:
		return launcher.Start{}, &startInfoErr{http.StatusConflict, "Several of your repositories have a start with this ID. Send the repository too (repo: owner/name, from the message that started you)."}
	}
	// A run a person stopped (#1020) gets no answer.
	if code, msg := s.stoppedRefusal(ctx, mine[0].Repo, "", mine[0].ID); code != 0 {
		return launcher.Start{}, &startInfoErr{code, msg}
	}
	return mine[0], nil
}

// startInfo answers for st, which the caller may see, binding it to
// holder. login is the connector session's login ("" through the API).
func (s *Server) startInfo(ctx context.Context, st launcher.Start, holder, login string) (startInfoAnswer, error) {
	r, ok := s.Launch.Store.(StartReader)
	if !ok {
		return startInfoAnswer{}, errStartsOff
	}
	if !st.Open(s.Now()) {
		s.noteStartRefused(ctx, st, launcher.RefusedClosed)
		return startInfoAnswer{}, errStartClosed
	}
	var (
		text       string
		kindNeeded bool // a reviewer of a needed kind (#1234): it approves
	)
	switch st.Role {
	case launcher.RoleBuilder, launcher.RolePlanner:
		// Written below, once what it depends on is read: the steps for the
		// reason it was started (textScope).
	case launcher.RoleReviewer:
		text = s.reviewerText(ctx, st.Repo)
		if st.Kind != "" {
			t, needed, err := kindText(st, kindReadsOf(ctx, s, st.Repo), s.Log)
			if err != nil {
				return startInfoAnswer{}, err
			}
			text, kindNeeded = t, needed
		}
	case launcher.RoleImprover:
		text = prompts.Improving(st.Repo, st.Rule)
	case launcher.RoleQA:
		text = prompts.QA(st.Repo, s.qaAddress(ctx, st.Repo))
	case launcher.RoleSecurity:
		text = prompts.Security(st.Repo)
	case launcher.RoleTriage:
		text = prompts.Triage(st.Repo)
	case launcher.RoleRecovery:
		// The recovery text and the case only (recoveryStartInfo), once
		// the start is bound below.
	default:
		return startInfoAnswer{}, &startInfoErr{http.StatusConflict, "This start's role has no instructions on this server. Stop."}
	}
	if holder == "" {
		return startInfoAnswer{}, &startInfoErr{http.StatusForbidden, "This key can't be told apart from another, so it can't take a start. Use a key made on the repository's Agents tab, or the connector."}
	}
	// st.Holder is the worker key st was read as answered to: the bind
	// fails if the start went to another worker since (#2203).
	bound, err := r.BindStart(ctx, st.Repo, st.ID, holder, st.Holder)
	if err != nil {
		s.Log.Warn("start_info: binding a start", "repo", st.Repo, "start", st.ID, "err", err)
		return startInfoAnswer{}, errStartsOff
	}
	if !bound {
		// Usually a no-op: a taken start has mostly called in through its
		// first asker already, and only a start with no call-in keeps a
		// refusal (NoteStartRefused).
		s.noteStartRefused(ctx, st, launcher.RefusedTaken)
		return startInfoAnswer{}, errStartTaken
	}
	// The call is the start's call-in ("A start counts as working"), with
	// the connector session's account ID (#796), so the start keeps that
	// account from its first call.
	var accountID int64
	if u := mcpUser(ctx); login != "" && u != nil && strings.EqualFold(u.Login, login) {
		accountID = u.ID
	}
	s.noteStartInfoCallIn(st.Repo, st.ID, login, accountID)
	if st.Role == launcher.RoleReviewer && st.PR > 0 {
		// Its run starts: the check says a reviewer is reading it (#1806).
		s.recheckHold(st.Repo, st.PR)
	}
	tier, _, err := s.Launch.Store.StartTier(ctx, st.Repo, st.ID)
	if err != nil {
		s.Log.Warn("start_info: reading a start's tier", "repo", st.Repo, "start", st.ID, "err", err)
		tier = ""
	}
	if tier == "" {
		tier = "standard"
	}
	why := startWhy{PR: max(st.PR, 0)}
	if ruleRe.MatchString(st.Rule) {
		why.Rule = st.Rule
	}
	if prompts.IsTaskRef(st.Task) {
		why.Task = st.Task
	}
	if validHead(st.Head) {
		why.Head = strings.ToLower(st.Head)
	}
	if prompts.IsTaskRef(st.ReviewID) {
		why.ReviewID = st.ReviewID
	}
	// Which instructions the run gets is saved, the first answer's kept
	// (#549); storeparts_test checks the database keeps it.
	saver, _ := s.Launch.Store.(StartTextSaver)
	if st.Role == launcher.RoleRecovery {
		ans, err := s.recoveryStartInfo(ctx, st, startInfoAnswer{StartID: st.ID, Repo: st.Repo, Role: string(st.Role), Tier: tier}, login)
		if err == nil {
			saveStartText(ctx, saver, s.Log, st, ans.RoleTextVersion)
		}
		return ans, err
	}
	// What the text depends on is read first: whether the start takes new
	// work and which blocks its data has (#1968).
	var take *bool
	var noNewWorkWhy string
	if st.Role == launcher.RoleBuilder {
		t, w := s.takeNewWorkFor(ctx, st, tier)
		take, noNewWorkWhy = &t, w
	}
	sdata := withDesignData(s, ctx, st, s.startDataFor(ctx, st))
	switch st.Role {
	case launcher.RoleBuilder:
		text = s.builderText(ctx, st.Repo, textScope(why.Rule, take, sdata, st.Role))
	case launcher.RolePlanner:
		text = s.plannerText(ctx, st.Repo, textScope(why.Rule, take, sdata, st.Role))
	}
	if why.PR > 0 {
		why.PRTasks = s.reviewTasks(ctx, st) // reviewer starts only: a builder's needs no git host read
	}
	// The role's own instructions, then what Mergepace worked out about
	// the code (builders and reviewers only), then the blocks for its role
	// (those naming it or no role), the server's first.
	about := aboutCodeFor(st, s.trees(), s.briefFindings, func() bool {
		read := func() (*levelsRead, error) { return s.readLevels(ctx, st.Repo, s.readRepoID(ctx, st.Repo)) }
		return aboutCodeOn(s.Router, st.Repo, s.Settings != nil, read)
	})
	// A reviewer of one kind reads as reviewer/<kind>: what names it, and
	// what names reviewer (agentrules.RoleMatches).
	role := string(st.Role)
	if st.Kind != "" {
		role = agentrules.KindRole(st.Kind)
	}
	blocks := agentrules.Text(agentrules.ForRole(s.readerRules(ctx, st.Repo, s.allRulesFor(ctx, st.Repo)).Rules, role))
	// Then, on a trial's new side, the block it adds after the admins'
	// text (builders only, #557); its trial and side are saved with the
	// start.
	added := (learnSource{s}).trialText(ctx, st)
	// Then the skills for its role, as references are listed: only to a
	// caller with live write on the repository, each fetched with
	// get_reference (docs/design/projects, "Who gets them").
	_, skills := s.answerReferences(ctx, st.Repo, role)
	also := kindsAlsoLook(ctx, s.Launch.Store, s.Log, st)
	text = joinStartText(text, prompts.KindsAlsoLook(st.PR, also), about, blocks, added, prompts.SkillsText(promptSkills(skills)))
	sum := sha256.Sum256([]byte(text))
	ans := startInfoAnswer{StartID: st.ID, Repo: st.Repo, Role: string(st.Role), Tier: tier, Why: why,
		RoleText: text, RoleTextVersion: hex.EncodeToString(sum[:6]), Skills: skills, SkillsOnly: s.skillsOnly(ctx, st.Repo),
		mustReadPart: mustReaderOf(s).startAs(ctx, st, role, why), Kind: st.Kind, KindsAlsoLook: also,
		Preview: startPreview(ctx, s, st)}
	saveStartText(ctx, saver, s.Log, st, ans.RoleTextVersion)
	// A reviewer of an advice-only kind can't approve, so it gets no key;
	// one of a needed kind approves, as the general reviewer does (#1234).
	if login != "" && st.Role == launcher.RoleReviewer && (st.Kind == "" || kindNeeded) {
		// Through the connector only: a run through the API already
		// approves with its own start key.
		key, why, err := s.reviewerApprovalKey(ctx, st)
		ans.ApprovalKey = key
		if key == "" && why != "" {
			// Why there's none, logged and said (#3167), and whether the
			// run's account claimed tasks here, so its approvals without a
			// key won't count: its run then stops before reviewing. A claim
			// history that can't be read counts as claimed (fail closed:
			// the approval would be refused too).
			attrs := []any{"repo", st.Repo, "start", st.ID, "launcher", st.LauncherID, "reason", why}
			if err != nil {
				attrs = append(attrs, "err", err)
			}
			s.Log.Warn("start_info: a reviewer start's run gets no approval key", attrs...)
			ans.ApprovalKeyMissing = why
			if b := connectorBinding(ctx); b.connector {
				claimed, cerr := s.keyClaimedIn(ctx, st.Repo, b.self())
				ans.AccountClaimedTasks = claimed || cerr != nil
			}
		}
	}
	if take != nil {
		ans.TakeNewWork, ans.NoNewWorkWhy = take, noNewWorkWhy
	}
	ans.Data = sdata
	ans.FailingLogs = s.startFailingLogs(ctx, st)
	ans.ReviewFindings = s.startFixFindings(ctx, st)
	ans.Decisions = s.startDecisions(ctx, st.Repo)
	return ans, nil
}

// withDesignData adds data.design to the data of a start made to write a
// design (#1975); every other start's data is d as it was. Its text is
// outside text, read by internal/designstart.
func withDesignData(s *Server, ctx context.Context, st launcher.Start, d *startData) *startData {
	issue, ok := designdraft.StartIssue(st.Rule, st.Task)
	if !ok || st.Role != launcher.RolePlanner {
		return d
	}
	if d == nil {
		d = &startData{Note: designstart.Note}
	}
	var paths []string
	if cfg, ok := s.plannerSettingOf(st.Repo); ok {
		paths = cfg.DesignPaths()
	}
	var host designstart.Host
	if h := s.changeHostOf(); h != nil {
		host = h
	}
	d.Design = designstart.Read(ctx, host, st.Repo, issue, st.Reason, paths)
	return d
}

// joinStartText is a start's instructions: the role's own text, then each
// part that isn't empty, in order, a blank line before each.
func joinStartText(role string, parts ...string) string {
	text := role
	for _, p := range parts {
		if p != "" {
			text = strings.TrimRight(text, "\n") + "\n\n" + p
		}
	}
	return text
}

// StartTextSaver saves which instructions a start's run was given: the
// role_text_version start_info answered it with, the first one kept
// (store.DB.SaveStartText, #549). Never the text itself. Without it on the
// launcher store, nothing is saved and start_info answers as before.
type StartTextSaver interface {
	SaveStartText(ctx context.Context, repo, startID, version string) error
}

// saveStartText saves version as st's role_text_version through sv (nil:
// the launcher store keeps none). A failed save is logged, without the text,
// and the run still gets its answer.
func saveStartText(ctx context.Context, sv StartTextSaver, log *slog.Logger, st launcher.Start, version string) {
	if sv == nil || version == "" {
		return
	}
	if err := sv.SaveStartText(ctx, st.Repo, st.ID, version); err != nil {
		log.Warn("start_info: couldn't save which instructions a start got; its run got its answer anyway", "repo", st.Repo, "start", st.ID, "err", err)
	}
}

// startDecisions is repo's decisions block for start_info and for the
// answers that hand out a task (decisions.BlockWith, assignedRules): its own
// and, marked with where they come from, its workspace's
// (workspaceDecisionsFor), or nil when none stand, the server has no
// database or they can't be read (the run goes on without the background).
func (s *Server) startDecisions(ctx context.Context, repo string) *decisions.Data {
	ds, err := s.decisionStore()
	if err != nil {
		return nil
	}
	own, err := standingDecisions(func(limit int) ([]decisions.Decision, error) { return ds.Decisions(ctx, repo, limit) })
	if err != nil {
		s.Log.Warn("an agent's answer: reading decisions", "repo", repo, "err", err)
		return nil
	}
	from, ws := workspaceDecisionsFor(ctx, s, repo)
	return decisions.BlockWith(own, ws, from)
}

// standingDecisions reads a list through read, wider until it holds
// decisions.BlockSize that still stand or all there are: struck decisions
// come first from the store.
func standingDecisions(read func(limit int) ([]decisions.Decision, error)) ([]decisions.Decision, error) {
	for limit := decisions.BlockSize; ; limit *= 2 {
		list, err := read(limit)
		if err != nil {
			return nil, err
		}
		live := 0
		for _, d := range list {
			if d.Struck == nil {
				live++
			}
		}
		if live >= decisions.BlockSize || len(list) < limit || limit >= decisions.MaxPerRepo {
			return list, nil
		}
	}
}

// Why a reviewer start's run got no approval key (#3167): start_info logs
// it and says it in approval_key_missing, so a run that can't approve with
// a key can be traced. Plain words, never the key.
const (
	keyMissingNoAccount       = "this connector sign-in has no GitHub account ID"
	keyMissingNoKeys          = "this server can't make approval keys"
	keyMissingLauncherUnread  = "its launcher couldn't be read"
	keyMissingLauncherGone    = "its launcher was removed"
	keyMissingOwnKeys         = "its launcher's runs have their own keys"
	keyMissingNoRunsAs        = "its launcher has no runs_as account"
	keyMissingNoRepoID        = "its launcher doesn't know its repository on the code host"
	keyMissingNoReviewer      = "its launcher doesn't start reviewers"
	keyMissingReplaced        = "its launcher is from the replaced repository: an admin presses Use for this repository on its row on the Agents page"
	keyMissingGitHubLimit     = "GitHub's API limit"
	keyMissingAccountUnread   = "its launcher's runs_as account couldn't be read"
	keyMissingAccountDisputed = "its launcher's runs_as login belongs to another account now"
	keyMissingAccountGone     = "its launcher's runs_as account wasn't found"
	keyMissingOtherAccount    = "you signed in as another account than its launcher runs as"
	keyMissingStartEnded      = "the start is too old"
	keyMissingNotRecorded     = "the key couldn't be recorded"
	keyMissingGivenAlready    = "its key was given already"
	keyMissingNotMade         = "the key couldn't be made"
)

// reviewerApprovalKey makes the approval key of reviewer start st for the
// connector session that asked start_info for it (#2375; docs/design/launch,
// "Keys and roles"): the reviewer key the design asks for, made by
// Mergepace instead of copied by a person. Only the start's owner gets
// one: the caller's account must be the account st's launcher runs as
// (runs_as, its account ID read now, not the background call-in record),
// so another writer who names the start (start IDs are on the board) gets
// none and doesn't use up the start's one key. A launcher without
// runs_as, or whose account can't be read, gives none (fail closed). The
// key is bound to that account (agenttoken.Claims.RunAs). One per start
// on every server copy (the start's record in the one-key-per-start table
// CI sign-in uses), so asking again gives none. It counts as made by the
// person who added st's launcher, and ends with the start
// (StartInfoWindow after it was made). With no key to give, it returns
// "" and why (one of the keyMissing reasons, #3167) and the error behind
// it, if any: the run then approves through the connector as before. Only
// for launchers that start runs through a code host routine or webhook (a
// worker's and a CI job's runs have their own start keys). The key is
// never logged; the caller logs why.
func (s *Server) reviewerApprovalKey(ctx context.Context, st launcher.Start) (key, why string, err error) {
	if st.Role != launcher.RoleReviewer {
		return "", "", nil
	}
	u := mcpUser(ctx)
	if u == nil || u.ID <= 0 {
		return "", keyMissingNoAccount, nil
	}
	_, once := s.ciDeps()
	if once == nil {
		return "", keyMissingNoKeys, nil
	}
	l, found, err := s.findLauncher(ctx, st.Repo, st.LauncherID)
	if err != nil {
		return "", keyMissingLauncherUnread, err
	}
	if !found {
		return "", keyMissingLauncherGone, nil
	}
	// A launcher saved for an earlier repository of the same name (#56):
	// a key bound to that repository would be refused on every approval.
	if host, id := s.CurrentRepoID(ctx, st.Repo); launcherReplaced(l, st.Repo, host, id) {
		return "", keyMissingReplaced, nil
	}
	if !s.givesApprovalKey(l) {
		return "", s.whyNoApprovalKey(l), nil
	}
	if why := s.notRunsAs(ctx, l, st.Repo, u.ID); why != "" {
		return "", why, nil
	}
	// The maker whose write access stands behind the key: the person who
	// added the launcher, or, for one added with the server-wide access
	// key (no person, #2914), its runs_as account, which is the caller
	// (checked above). Its write access is checked on every approval.
	by, byID := strings.TrimSpace(l.CreatedBy), l.CreatedByID
	if by == "" || byID == 0 {
		by, byID = strings.TrimSpace(l.RunsAs), u.ID
	}
	now := s.Now()
	end := st.At.Add(launcher.StartInfoWindow)
	if !end.After(now) {
		return "", keyMissingStartEnded, nil
	}
	// Recorded before the key can be made (#2383), so a start whose run
	// got a key always reads as such: its refusal then still holds its
	// launcher (ReviewersCantApprove). Without the record, no key.
	if ks, ok := s.Launch.Store.(StartKeyStore); ok {
		if marked, err := ks.MarkStartKeyGiven(ctx, st.Repo, st.ID); err != nil || !marked {
			return "", keyMissingNotRecorded, err
		}
	}
	ok, err := once.UseCIToken(ctx, approvalKeyOnceID(st), st.Repo, st.ID, end, now)
	if err != nil {
		return "", keyMissingNotRecorded, err
	}
	if !ok {
		// Its run asked again (#3202): it has no key now, so a hold of its
		// launcher says no key rather than the same account. Not recorded:
		// the hold says "same account" (it reads as a run that got one).
		if ks, ok := s.Launch.Store.(StartKeyStore); ok {
			if _, err := ks.MarkStartKeyAskedAgain(ctx, st.Repo, st.ID); err != nil {
				return "", keyMissingGivenAlready, err
			}
		}
		return "", keyMissingGivenAlready, nil
	}
	tok, c, err := s.Tokens.MakeLauncherStart(agenttoken.Repo{Name: st.Repo, Host: l.Host, ID: l.RepoID}, l.ID, st.ID, u.ID, by, byID, end, now)
	if err == nil {
		err = s.Issued.Add(c, now)
	}
	if err != nil {
		return "", keyMissingNotMade, err
	}
	return tok, "", nil
}

// whyNoApprovalKey is why givesApprovalKey is false for l (#3167).
func (s *Server) whyNoApprovalKey(l launcher.Launcher) string {
	_, once := s.ciDeps()
	switch {
	case s.Tokens == nil || s.Issued == nil || once == nil:
		return keyMissingNoKeys
	case launcher.SingleRoleKind(l.Kind):
		return keyMissingOwnKeys
	case !slices.Contains(l.Serves(), launcher.RoleReviewer):
		return keyMissingNoReviewer
	case strings.TrimSpace(l.RunsAs) == "":
		return keyMissingNoRunsAs
	}
	return keyMissingNoRepoID
}

// gitHubHeld says whether GitHub's API limit holds back reads for repo
// now: its installation's, or the one account reads (the App's own, or a
// plain token's) use, is used up or below the background reserve. It
// never calls GitHub.
func (s *Server) gitHubHeld(repo string) bool {
	if s.GitHub == nil {
		return false
	}
	owner, name, _ := strings.Cut(repo, "/")
	if s.GitHub.Limited(owner, name) != nil {
		return true
	}
	now := s.Now()
	for _, u := range s.GitHub.Usage() {
		if u.Installation != "app" && u.Installation != "token" {
			continue
		}
		if now.Before(u.LimitedUntil) || (now.Before(u.Reset) && integration.Reserved(integration.Background, u.Remaining, u.Limit)) {
			return true
		}
	}
	return false
}

// givesApprovalKey says whether reviewer starts of launcher l get their
// own approval key when their run asks start_info for it through the
// connector as the account l runs as (reviewerApprovalKey, #2375): this
// server can make and keep such keys, and l is a routine or webhook (not a
// worker or CI launcher, whose runs have their own start keys) that starts
// reviewers, knows its repository on the code host, and has runs_as. The
// key's maker, whose write access stands behind its approvals, is the
// person who added l or, when the server-wide access key added it, its
// runs_as account (#2914). The account check is left to the call.
func (s *Server) givesApprovalKey(l launcher.Launcher) bool {
	if s.Tokens == nil || s.Issued == nil {
		return false
	}
	if _, once := s.ciDeps(); once == nil {
		return false
	}
	return !launcher.SingleRoleKind(l.Kind) && slices.Contains(l.Serves(), launcher.RoleReviewer) && l.Host != "" && l.RepoID != "" &&
		strings.TrimSpace(l.RunsAs) != ""
}

// notRunsAs is why account is not the start's owner, the account launcher
// l on repo runs as (a keyMissing reason), or "" when it is.
// launcherAccount gives 0 without one and a negative ID while it can't be
// told: neither matches anyone (fail closed).
func (s *Server) notRunsAs(ctx context.Context, l launcher.Launcher, repo string, account int64) string {
	switch acct := s.launcherAccount(ctx, l); {
	case acct == runsAsUnread && s.gitHubHeld(repo):
		// Read again after the reset (launcherAccount remembers a failed
		// read only for a minute); until then, say why (#3167).
		return keyMissingGitHubLimit
	case acct == runsAsUnread:
		return keyMissingAccountUnread
	case acct == runsAsDisputed:
		return keyMissingAccountDisputed
	case acct <= 0:
		return keyMissingAccountGone
	case acct != account:
		return keyMissingOtherAccount
	}
	return ""
}

// approvalKeyOnceID is the record that keeps start st to one approval key.
func approvalKeyOnceID(st launcher.Start) string {
	return "approval-key:" + strings.ToLower(st.Repo) + "/" + st.ID
}

// questionLabel is repo's question label, for the builder's role text; ""
// (the role text's default) when there's no router.
func (s *Server) questionLabel(repo string) string {
	if s.Router == nil {
		return ""
	}
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil {
		return "" // the settings can't be read: the role text's default
	}
	return cfg.Tasks.QuestionLabel
}

// awayEnds is the day repo's away mode ends, read from its saved settings
// (memory only, no read of the code host); zero when it is off or its
// settings can't be read, so the planner's text gets no guessed date.
func (s *Server) awayEnds(repo string) time.Time {
	if s.Settings == nil {
		return time.Time{}
	}
	st, ok := s.Settings.Get(repo)
	if !ok {
		return time.Time{}
	}
	return st.AwayOn(s.Now()).Ends()
}

// designPaths are repo's design.paths, from the saved settings in force
// (no new code host read); the default when they can't be read.
func (s *Server) designPaths(ctx context.Context, repo string) []string {
	c, err := s.repoConfigSaved(ctx, repo)
	if err != nil {
		return config.Default().DesignPaths()
	}
	return c.DesignPaths()
}

// plannerText is the planner role text start_info gives for repo, with its
// labels, skip limit, away date, design paths and whether Mergepace writes
// its tasks.
func (s *Server) plannerText(ctx context.Context, repo string, sc ...prompts.Scope) string {
	l, _ := s.plannerLabelSet(repo)
	pl := l.skipLimit()
	pl.Question, pl.Task, pl.Plan, pl.Strong, pl.Light = s.questionLabel(repo), l.Task, l.Plan, l.Strong, l.Light
	pl.WritesTasks = plannerTasksOf(s).writes(ctx, repo)
	return prompts.PlannerScoped(repo, pl, s.awayEnds(repo), s.designPaths(ctx, repo), scopeOf(sc))
}

// plannerLabels are repo's task and plan labels, for the planner's role
// text; "" (the role text's default) for each when there's no router or
// the settings can't be read.
func (s *Server) plannerLabels(repo string) (task, plan string) {
	l, _ := s.plannerLabelSet(repo)
	return l.Task, l.Plan
}

// labelSet is a repository's question, task and plan labels, as the
// peek answer reports them to a planner key.
type labelSet struct {
	Question string `json:"question"`
	Task     string `json:"task"`
	Plan     string `json:"plan"`
	Strong   string `json:"strong"`
	Light    string `json:"light"`
	// SkipLimit is the planner skip limit (0: the rule is off).
	SkipLimit *int `json:"skip_limit,omitempty"`
}

// skipLimit is l's planner skip limit as the role text takes it.
func (l labelSet) skipLimit() prompts.PlannerLabels {
	if l.SkipLimit == nil {
		return prompts.PlannerLabels{} // the default
	}
	return prompts.PlannerLabels{}.SkipLimitFor(*l.SkipLimit)
}

// plannerLabelSet is repo's labels for the planner's role text, and false
// when there's no router or its settings can't be read.
func (s *Server) plannerLabelSet(repo string) (labelSet, bool) {
	if s.Router == nil {
		return labelSet{}, false
	}
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil {
		return labelSet{}, false
	}
	limit := cfg.PlannerSkipLimitValue()
	return labelSet{Question: cfg.Tasks.QuestionLabel, Task: cfg.Tasks.Label, Plan: cfg.Tasks.PlanLabel,
		Strong: cfg.Tasks.StrongLabel, Light: cfg.Tasks.LightLabel, SkipLimit: &limit}, true
}

// keyMaySee says whether the request's key may ask for start st: a start
// key only for its own start, a worker key only for starts of its role in
// its repositories, other keys for starts in their repository.
func keyMaySee(r *http.Request, st launcher.Start) bool {
	if sc := scope(r); sc != "" && !strings.EqualFold(sc, st.Repo) {
		return false
	}
	c, ok := keyClaims(r)
	if !ok {
		return true
	}
	switch c.Kind {
	case agenttoken.KindStart:
		return c.Start == st.ID && strings.EqualFold(c.Repo, st.Repo) && c.Role == string(st.Role)
	case agenttoken.KindWorker:
		return c.Serves(st.Repo) && c.Role == string(st.Role)
	}
	return true
}

// errNotRunsStart refuses a start_info caller through the API that isn't
// the run Mergepace started (#1664).
var errNotRunsStart = &startInfoErr{http.StatusForbidden, "Only the run Mergepace started can take this start: call start_info through the connector, or with the start's own key."}

// mayTakeStart says whether an API caller may take start st, or ask for it
// again (#1664): only the start's own key, or the worker key it was
// answered to (st.Holder). A plain access key from the Agents tab, the
// server-wide key and other workers' keys can't: they could take another
// run's start, whose ID readers can see, before the run asks. The
// connector (mcp.go) is not this path: an account with write access stays
// a first caller, as runs started by routines and webhooks call through it.
func mayTakeStart(c agenttoken.Claims, isKey bool, st launcher.Start) bool {
	if !isKey {
		return false
	}
	switch c.Kind {
	case agenttoken.KindStart:
		// keyMaySee checks it too; checked again here so this stays true
		// on its own: another start's key never takes st (#2203).
		return c.Start != "" && c.Start == st.ID && strings.EqualFold(c.Repo, st.Repo)
	case agenttoken.KindWorker:
		return c.Nonce != "" && st.Holder == c.Nonce
	}
	return false
}

// apiStart is the start the path of an /api/v1/starts/{start_id} call names
// (with ?repo=owner/name when given), once its key may have it, and the
// holder it is bound to; the error is a *startInfoErr when the caller can be
// told why not.
func apiStart(s *Server, r *http.Request) (st launcher.Start, holder string, err error) {
	id := strings.TrimSpace(r.PathValue("start_id"))
	if !validStartID(id) {
		return st, "", &startInfoErr{http.StatusUnprocessableEntity, "The start ID must look like s-7f3c01a9b2: take it from the end of the message that started you."}
	}
	repo := strings.TrimSpace(r.URL.Query().Get("repo"))
	if repo != "" && !validRepo(repo) {
		return st, "", &startInfoErr{http.StatusUnprocessableEntity, `"repo" must be owner/name, for example acme/app.`}
	}
	c, isKey := keyClaims(r)
	worker := isKey && c.Kind == agenttoken.KindWorker
	st, err = s.lookupStart(r.Context(), repo, id, func(st launcher.Start) (bool, error) {
		return keyMaySee(r, st), nil
	})
	if err == nil && !mayTakeStart(c, isKey, st) {
		err = errNotRunsStart
	}
	if err == nil && worker {
		// A worker key works on every repository it names: its maker must
		// still have write access to this one (#388).
		err = s.workerMayStart(r.Context(), c, st.Repo)
	}
	holder = apiHolder(r)
	if worker && c.Nonce != "" {
		holder = "token:" + c.Nonce // a worker key holds no claims, so its holder isn't set
	}
	return st, holder, err
}

// answerStart answers an /api/v1/starts/{start_id} call with ans, or err.
func answerStart(w http.ResponseWriter, ans any, err error) {
	var se *startInfoErr
	switch {
	case errors.As(err, &se):
		if se.code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		writeErr(w, se.code, se.msg)
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "Couldn't answer. Try again in a minute.")
	default:
		writeJSON(w, http.StatusOK, ans)
	}
}

// apiStartInfo is GET /api/v1/starts/{start_id}[?repo=owner/name]: what
// start_info answers on the connector.
func (s *Server) apiStartInfo(w http.ResponseWriter, r *http.Request) {
	st, holder, err := apiStart(s, r)
	var ans startInfoAnswer
	if err == nil {
		ans, err = s.startInfo(r.Context(), st, holder, "")
	}
	answerStart(w, ans, err)
}

// apiEndStart is POST /api/v1/starts/{start_id}/end[?repo=owner/name] with
// {"end": "done"} or {"end": "no_code"}: start_info's end on the connector
// (endSaid).
func (s *Server) apiEndStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		End string `json:"end"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req) != nil {
		writeErr(w, http.StatusUnprocessableEntity, runend.Unknown)
		return
	}
	st, holder, err := apiStart(s, r)
	var ans runend.Answer
	if err == nil {
		ans, err = endSaid(r.Context(), s, st, holder, strings.TrimSpace(req.End))
	}
	answerStart(w, ans, err)
}

// apiOrgRefuse answers with checkOrgRepo's or takeOnRepo's refusal, if
// any (Retry-After when the repositories couldn't be counted), and
// reports whether the call goes on.
func apiOrgRefuse(w http.ResponseWriter, code int, msg string) bool {
	if code == 0 {
		return true
	}
	if code == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "60")
	}
	writeErr(w, code, msg)
	return false
}

// workerMayStart checks that worker key c's maker may still work on repo
// and that the app is still installed there (on the main host).
func (s *Server) workerMayStart(ctx context.Context, c agenttoken.Claims, repo string) error {
	// Its organization's cap of repositories before anything is read
	// from the code host for it.
	if code, msg := s.checkOrgRepo(ctx, repo); code != 0 {
		return &startInfoErr{code, msg}
	}
	if s.App != nil && sourceElsewhere(s.Router, repo) == nil { // the app is installed on the main host only
		owner, name, _ := strings.Cut(repo, "/")
		if _, err := s.App.Installation(ctx, owner, name); err != nil {
			if errors.Is(err, ghapp.ErrNotInstalled) {
				s.markRemoved(repo)
				return &startInfoErr{http.StatusForbidden, removedKeyText(nil, repo)}
			}
			return &startInfoErr{http.StatusServiceUnavailable, "Couldn't check the repository with GitHub. Try again in a minute."}
		}
		if s.stillRemoved(ctx, repo) {
			return &startInfoErr{http.StatusForbidden, removedKeyText(nil, repo)}
		}
	}
	if code, msg := s.takeOnRepo(ctx, repo); code != 0 {
		return &startInfoErr{code, msg}
	}
	if s.makerChecked(c.By, c.ID) {
		ok, err := s.makerMayWrite(ctx, c.By, c.ID, repo)
		if err != nil {
			return &startInfoErr{http.StatusServiceUnavailable, hostWords(repo, "Couldn't check with GitHub whether "+c.By+" still has write access to "+repo+". Try again in a minute.")}
		}
		if !ok {
			return &startInfoErr{http.StatusForbidden, "Stopped: " + c.By + " made this access key and no longer has write access to " + repo + "."}
		}
	}
	return nil
}

// apiChecks is POST /api/v1/checks (#154): an agent reports the checks it
// ran on head, the head commit of open pull request pr, with its name.
// can_merge and the merge check show them, and merge.agent_checks can
// require them to pass. The server-wide access key can't report on a
// server with the GitHub App (it reaches every installed repository), as
// it can't approve.
func (s *Server) apiChecks(w http.ResponseWriter, r *http.Request) {
	req, ok := readReq(w, r)
	if !ok || !validRepoAgent(w, req) {
		return
	}
	if !roleReports(w, r) || !inScope(w, r, req.Repo) || !apiAgentOwner(w, r, req.Agent) {
		return
	}
	if s.sharedOnApp(r) {
		writeErr(w, http.StatusForbidden, "The server-wide access key (MERGEPACE_API_TOKEN) can't report checks on this server, since it works on every installed repository. Report them with an access key made on the Agents tab of "+req.Repo+".")
		return
	}
	startID := ""
	if c, ok := keyClaims(r); ok && c.Kind == agenttoken.KindStart {
		startID = c.Start
	}
	if msg, err := s.reportRoleRefusal(r.Context(), req.Repo, req.Agent, startID, ""); err != nil {
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, errStartUnread.msg)
		return
	} else if msg != "" {
		writeErr(w, http.StatusForbidden, msg)
		return
	}
	ans, err := s.reportChecks(r.Context(), req.Repo, req.PR, req.Head, approverName(r.Context(), req.Agent), req.Checks)
	if err != nil {
		if writeLimit(w, err) {
			return
		}
		var re *reportError
		if errors.As(err, &re) {
			writeErr(w, re.code, re.msg)
			return
		}
		writeErr(w, http.StatusBadGateway, "Couldn't save the checks just now. Nothing was saved. Try again in a minute.")
		return
	}
	s.seen(r.Context(), req.Repo, req.Agent) // news, once the checks passed
	writeJSON(w, http.StatusOK, ans)
}

// previewStarts is all as the dispatcher counts it (dispatch.DecideStarts:
// the same reading, so the preview and the dispatcher agree, #3628), minus
// the starts the launcher refused or limited: those don't count. Why a
// fixer's claim was refused comes too, so a fix refused for a held file, a
// claim or a task held for a person waits in the preview as it does in the
// dispatcher (#4393). A run's last call is the newest of the one saved and
// the one this server copy saw (callIns).
func (s *Server) previewStarts(repo string, all []launcher.Start) []dispatch.Start {
	return dispatch.DecideStarts(all, func(id string) (time.Time, bool) { return s.Launch.callIns.lastSeen(repo, id) })
}

// promptSkills are skills as a role's instructions list them.
func promptSkills(skills []skillOut) []prompts.Skill {
	out := make([]prompts.Skill, 0, len(skills))
	for _, sk := range skills {
		out = append(out, prompts.Skill{Name: sk.Name, When: sk.When, ID: sk.ID})
	}
	return out
}

// skillsOnly is skills_only in force for repo: false when nothing sets it
// or the levels are off, true when the levels can't be read (the stricter
// reading, fail closed).
func (s *Server) skillsOnly(ctx context.Context, repo string) bool {
	if s.Settings == nil {
		return false
	}
	lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil {
		return true
	}
	if lv == nil {
		return false
	}
	on, _ := lv.eff.Get(levels.SkillsOnly).Value.(bool)
	return on
}

// aboutCodeFor is the "About this code" part of st's instructions
// (docs/design/prompts/README.md, part 2), for builder and reviewer starts
// only: "" for any other role, while no file list of the repository is
// kept (it never reads one, so the start is answered at once), while
// prompts.about_code is off or can't be read, or when there is nothing
// true to say. It is made from the kept file list (trees) and the saved
// review findings: no code host call and no model. on is asked only once
// a file list is kept.
func aboutCodeFor(st launcher.Start, trees *codehost.Trees, findings func(repo string) []taskbrief.Finding, on func() bool) string {
	if st.Role != launcher.RoleBuilder && st.Role != launcher.RoleReviewer {
		return ""
	}
	tree, ok := trees.Cached(st.Repo)
	if !ok || !on() {
		return ""
	}
	return aboutCodeText(tree.Files, findings(st.Repo))
}

// aboutCodeText is part 2's text for a file list and saved findings.
func aboutCodeText(files []string, found []taskbrief.Finding) string {
	fs := make([]repoprompt.Finding, len(found))
	for i, f := range found {
		fs[i] = repoprompt.Finding(f)
	}
	return repoprompt.FactsOf(files, fs).Text()
}

// aboutCodeOn reports whether prompts.about_code is on for repo: the
// settings in force at its levels (read, used only when leveled settings
// are kept), else the server's file (not set is on). Settings that can't
// be read count as off, the stricter (fail closed).
func aboutCodeOn(router *route.Router, repo string, leveled bool, read func() (*levelsRead, error)) bool {
	return onAtLevels(router, repo, leveled, read, config.Config.AboutCodeIn, levels.AboutCodeOn)
}

// onAtLevels reports whether an on or off setting whose stricter side is off
// is on for repo: as inForce reads the settings in force at its levels (read,
// used only when leveled settings are kept), else as inFile reads the
// server's file. Settings that can't be read count as off (fail closed).
func onAtLevels(router *route.Router, repo string, leveled bool, read func() (*levelsRead, error),
	inFile func(config.Config) bool, inForce func(levels.Effective, config.Config) bool) bool {
	if router == nil {
		return false
	}
	cfg, err := router.ConfigOf(repo)
	if err != nil {
		return false
	}
	if !leveled {
		return inFile(cfg)
	}
	lv, err := read()
	if err != nil {
		return false
	}
	if lv == nil {
		return inFile(cfg)
	}
	return inForce(lv.eff, cfg)
}

// KindsOnHeadReader is a LauncherStore that knows the kinds of reviewers
// started for a pull request's commit (store.DB.KindsOnHead). Without one,
// the general reviewer isn't told which kinds also look.
type KindsOnHeadReader interface {
	KindsOnHead(ctx context.Context, repo string, pr int, head string) ([]string, error)
}

// kindsAlsoLook are the kinds of reviewers started for the commit st, a
// general reviewer's start for a pull request, was made for, read from db
// when it is a KindsOnHeadReader: saved starts, no call to the git host.
// None for every other start, and when they can't be read (then the
// general reviewer reviews as it always did).
func kindsAlsoLook(ctx context.Context, db LauncherStore, log *slog.Logger, st launcher.Start) []string {
	r, ok := db.(KindsOnHeadReader)
	if !ok || st.Role != launcher.RoleReviewer || st.Kind != "" || st.Rule != string(dispatch.RuleReview) || st.PR <= 0 || !validHead(st.Head) {
		return nil
	}
	kinds, err := r.KindsOnHead(ctx, st.Repo, st.PR, st.Head)
	if err != nil {
		log.Warn("start_info: couldn't read which kinds of reviewers also look", "repo", st.Repo, "start", st.ID, "err", err)
		return nil
	}
	return kinds
}

// kindText is the text of st, a reviewer start made for one kind
// (prompts.ReviewKind, or prompts.TryIt for Try the app), with the kind as it is in force now (read with
// reads): its name, what it looks for and its files. A kind no longer
// in force, or kinds that can't be read, refuse the start: its run stops,
// and reviews nothing with a text Mergepace can't check. needed says the
// kind's approval is needed (#1234): its run approves, and gets an
// approval key; an advice-only kind's run only comments.
func kindText(st launcher.Start, reads kindReads, log *slog.Logger) (text string, needed bool, err error) {
	kinds, err := reads.kinds(st.Repo)
	if err != nil {
		log.Warn("start_info: couldn't read the kinds of reviewers", "repo", st.Repo, "start", st.ID, "err", err)
		return "", false, &startInfoErr{http.StatusServiceUnavailable, "Mergepace can't read this repository's kinds of reviewers just now, so it can't say what this run looks for. Stop: Mergepace starts it again later."}
	}
	if k, ok := kindNamed(kinds, st.Kind); ok && reviewkinds.IsTryIt(k.Name) {
		// Try the app approves and asks for changes as every kind does
		// (#1524): needed, its run gets a key and approves.
		return prompts.TryIt(st.Repo, prompts.Kind{Name: k.Name, Text: k.Text, Needed: k.Needed()}), k.Needed(), nil
	} else if ok {
		return prompts.ReviewKind(st.Repo, prompts.Kind{Name: k.Name, Text: k.Text, Files: k.Files, Needed: k.Needed()}), k.Needed(), nil
	}
	return "", false, &startInfoErr{http.StatusConflict, fmt.Sprintf("This run was started for the %s reviewer, which is no longer on for %s. Stop: there is nothing to review.", st.Kind, st.Repo)}
}

// kindReadsOf reads repo's kinds in force through s's saved settings.
func kindReadsOf(ctx context.Context, s *Server, repo string) kindReads {
	return kindReads{
		levels: func() (*levelsRead, error) { return s.readLevels(ctx, repo, s.readRepoID(ctx, repo)) },
		router: s.Router, settings: s.Settings != nil,
		own: func() (settings.Settings, error) { own, _, err := s.settingsChecked(ctx, repo); return own, err },
	}
}

// kindReads reads the kinds of reviewers in force for a repository from
// saved settings only (kindsInForce): the settings at levels, else the
// server's (router) and the repository's own (own, when settings is true).
type kindReads struct {
	levels   func() (*levelsRead, error)
	router   *route.Router
	settings bool
	own      func() (settings.Settings, error)
}

// kinds are repo's kinds in force, and an error when they can't be read.
func (k kindReads) kinds(repo string) ([]reviewkinds.Kind, error) {
	lv, err := k.levels()
	if err != nil || lv != nil {
		return kindsInForce(lv, err, nil, nil), err
	}
	var server []reviewkinds.Kind
	if k.router != nil {
		cfg, err := k.router.ConfigOf(repo)
		if err != nil {
			return nil, err
		}
		server = cfg.Kinds
	}
	var own settings.Settings
	if k.settings {
		st, err := k.own()
		if settingsStop(err) {
			return nil, err
		}
		own = st
	}
	return kindsInForce(nil, nil, server, own.Kinds), nil
}

// startPreview is the address of the ready preview of st's exact commit
// (#1523), for a Try the app run only: "" for any other start, with none
// saved, or when it can't be read (the run then starts the app itself).
func startPreview(ctx context.Context, s *Server, st launcher.Start) string {
	if st.Role != launcher.RoleReviewer || !reviewkinds.IsTryIt(st.Kind) {
		return ""
	}
	url, err := deploy.ReadyOf(ctx, previewStore(s), st.Repo, st.Head)
	if err != nil {
		s.Log.Warn("start_info: couldn't read the commit's preview", "repo", st.Repo, "start", st.ID, "err", err)
	}
	return url
}
