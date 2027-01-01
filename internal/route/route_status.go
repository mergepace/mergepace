package route

import (
	"context"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/pace"
)

// Status is what the live board shows for one repository.
//
// Agents is always len(Running). Router.Status fills Running from claims
// only, so Agents is then the number pace and the dispatcher count
// (dispatch.RepoFacts.ActiveAgents, unchanged by #680). AddStarts adds the
// runs Mergepace started, for what pages and repo_status show; it never
// changes Claims, Target or what is decided.
type Status struct {
	Repo   string    `json:"repo"`
	At     time.Time `json:"at"`
	Agents int       `json:"agents"` // agents working now: len(Running)
	// Claims is how many agents hold a claim now (what pace counts).
	Claims int `json:"claims"`
	// Running lists the agents working now, oldest first: agents holding
	// a claim, and builder and reviewer runs Mergepace started that still
	// run (dispatch.StartRunning). A start and a claim from the same run
	// count once.
	Running    []RunningAgent `json:"running"`
	Target     int            `json:"target"`      // how many the pace rule wants
	PaceReason string         `json:"pace_reason"` // why
	// TargetUnknown: the pace target can't be worked out because the
	// repository's settings can't be read just now (Target is then 0 and
	// PaceReason says so). Never a target on the server's settings.
	TargetUnknown bool `json:"target_unknown,omitempty"`
	// FixPaceReached: a claim for a fix for an open pull request would be
	// refused with pace_reached now (the same startCheck claim_task uses,
	// main treated as green). The dispatcher starts no fix then (#6493).
	// False when the target is unknown.
	FixPaceReached bool `json:"-"`
	// ClaimRoom is how many more agents could claim one after the other
	// before the next is refused with pace_reached (0 with FixPaceReached
	// set: the next one is), at most MaxClaimRoom. The dispatcher starts no
	// more builders than that. 0 without FixPaceReached: not known.
	ClaimRoom int  `json:"-"`
	MainRed   bool `json:"main_red"`
	// MainUnread: main's test runs couldn't be read, so MainRed false says
	// nothing. MainUntested: they were read and there is none yet. Pages
	// then don't say that main's tests pass.
	MainUnread   bool `json:"-"`
	MainUntested bool `json:"-"`
	// MainRunnerLost is the newest failing run on main when main is red
	// only because CI runners were lost (no fix-main task then); nil
	// otherwise.
	MainRunnerLost *LostRun `json:"main_runner_lost,omitempty"`
	// MainDeployOnly is true while main is red and every failing run is a
	// deploy workflow (no test run) that failed once: no fixer is started
	// yet, merges still wait. False once one fails again (failedAgain).
	MainDeployOnly bool `json:"main_deploy_only,omitempty"`
	// MainFailingLink is the page of the newest failing run on main while
	// main is red, from the runs the router already read for its signals
	// (the Overview links it); "" when main is green or it isn't known.
	MainFailingLink string `json:"-"`
	// MainFailing names main's failing runs while main is red, as
	// MainState.Failing does (newest first, cleaned, at most 3), so Today
	// says which one failed (#309); nil while main is green or when no
	// failing run has a name.
	MainFailing []string `json:"-"`
	// MainHead is the commit of the newest failing run on main while main
	// is red (#6581); "" when main is green or it isn't known.
	MainHead string `json:"-"`
	// MainCIRunning: main is red, but CI is still running on main: on a
	// newer commit than the failing run's (it may be the fix), or a re-run
	// of the failing run on its commit (it may pass). No fixer is started
	// yet. False when it can't be told.
	MainCIRunning bool `json:"main_ci_running,omitempty"`
	// FixMainFor is the agent whose merge broke main (the agent of Mergepace's
	// own open revert, revertFixOf) while the fix-main task is kept for it
	// (keptForReason); "" otherwise. The dispatcher starts it again when it
	// isn't running.
	FixMainFor string `json:"-"`
	// DefaultBranch is the repository's default branch (for MayOwn).
	DefaultBranch string  `json:"-"`
	MergeHours    float64 `json:"merge_hours"` // median, last day
	// RunnerWaitMinutes is the median time CI jobs waited for a runner over
	// the last 30 minutes; 0 when it isn't known or there is none: nothing
	// is held back for it then.
	RunnerWaitMinutes float64 `json:"runner_wait_minutes,omitempty"`
	// MergesPerHour is the merges an hour the code host's up-to-date rule
	// allows, when that is what holds Target down (PaceReason says so); 0
	// when merging isn't the limit.
	MergesPerHour int `json:"merges_per_hour,omitempty"`
	// OpenLimit is the most agent pull requests that may be open (AgentPulls
	// counts them, reviewed or not): no new work starts at or over it
	// (pace.OpenLimitOf). OpenLimitPerHour is the merges an hour it comes
	// from, 0 while that isn't known.
	OpenLimit        int           `json:"open_limit,omitempty"`
	OpenLimitPerHour float64       `json:"open_limit_per_hour,omitempty"`
	AgentPulls       int           `json:"agent_pulls"`               // open agent pull requests, those set aside left out
	SetAsidePulls    []int         `json:"set_aside_pulls,omitempty"` // open agent pull requests set aside: they wait for a person and don't count in AgentPulls
	CIQueue          int           `json:"ci_queue"`
	InFlight         []InFlight    `json:"in_flight"`
	Leases           []lease.Lease `json:"leases"`
	// Taken lists the ready tasks someone has on their source's side (an
	// issue assigned to someone, or labelled for another agent), with who
	// holds them, at most MaxTaken, from the cached task list (none when
	// no list is cached).
	Taken []TakenTask `json:"taken,omitempty"`
	// DoneElsewhere lists the open pull requests whose task another merged
	// pull request did (they hold no files), at most MaxDoneElsewhere, from
	// the same snapshot: no extra reads.
	DoneElsewhere []DoneElsewhere `json:"-"`
}

// Status reads the board view of repo, using the same cached snapshot as
// routing. With a Fresh ctx (a decision: the dispatcher starts agents on
// its Target) it reads like Next and Claim: a board read while the
// settings in force couldn't be (settingsErr) is dropped and read again
// once, and if the settings still can't be read, or the pace limits
// can't, their error is returned (fail closed), never a target worked out
// on the server's settings.
func (r *Router) Status(ctx context.Context, repo string) (Status, error) {
	fresh, _ := ctx.Value(freshKey{}).(bool)
	var snap *snapshot
	var err error
	if fresh {
		snap, err = r.decideOn(ctx, repo) // a Dispatch ctx's reuse included
	} else {
		snap, err = r.view(ctx, repo)
	}
	if err != nil {
		return Status{}, hostErr(err)
	}
	now := r.now()
	// Claims that can't be read are an error, not "no agents": dispatch
	// skips the repository rather than start agents over the pace target.
	leases, err := r.Leases.ReadActive(repo, now)
	if err != nil {
		return Status{}, err
	}
	agents := countAgents(leases)
	// While the settings in force can't be read (ConfigFor) the board is
	// still shown, with the pace target unknown (never one on the
	// server's settings): it decides nothing then, as Next and Claim hand
	// nothing out, and a Fresh (decision) read returns the error instead.
	var d pace.Decision
	var ol pace.OpenLimit
	unknown, fixPace, room := false, false, 0
	if lim, err := r.limits(repo); err == nil {
		d = pace.Next(agents, snap.signals, lim)
		room = claimRoom(agents, snap.signals, lim)
		fixPace = room == 0
		ol = pace.OpenLimitOf(snap.signals, lim)
	} else if fresh {
		return Status{}, err
	} else {
		unknown = true
		d.Reason = targetUnknownReason
	}
	// Set-aside pull requests wait for a person: they don't count toward
	// the open limit (#6515), the same as in next_task's own check.
	aside := r.asideNow(ctx, repo, snap)
	waiting := asideAgentPulls(snap, r.openWaiting(repo, snap, aside))
	return Status{Repo: repo, At: snap.at, Agents: agents, Claims: agents, Running: RunningAgents(leases, nil, now),
		Target: d.Agents, PaceReason: d.Reason, MergesPerHour: d.MergesPerHour, OpenLimit: ol.Limit, OpenLimitPerHour: ol.PerHour, TargetUnknown: unknown, FixPaceReached: fixPace, ClaimRoom: room,
		MainRed: snap.signals.MainRed, MainUnread: !snap.mainKnown, MainUntested: snap.mainUntested, MainRunnerLost: lostRun(snap), MainDeployOnly: snap.signals.MainRed && snap.deployOnly, MainFailingLink: failingLink(snap), MainFailing: failingOnMain(snap), MainHead: failingHead(snap), MainCIRunning: snap.signals.MainRed && snap.mainFixRunning, FixMainFor: r.fixMainKeptFor(repo, snap, now), DefaultBranch: snap.branch, MergeHours: snap.signals.MergeHours, AgentPulls: max(0, snap.signals.OpenPulls-len(waiting)), SetAsidePulls: waiting,
		CIQueue: snap.signals.CIQueue, RunnerWaitMinutes: snap.runnerWaitMinutes(), InFlight: markAside(stillHolding(snap.inFlight), aside), DoneElsewhere: doneElsewhere(snap.inFlight), Leases: leases,
		Taken: r.takenTasks(repo)}, nil
}

// failingOnMain is Status.MainFailing: nil while main is green.
func failingOnMain(snap *snapshot) []string {
	if snap == nil || !snap.signals.MainRed {
		return nil
	}
	return failingNames(snap.failing)
}

// failingLink is Status.MainFailingLink: the link of the newest failing
// run on main that has one, "" while main is green or none has (or the
// link is too long to open whole).
// failingHead is the commit of the newest failing run on main while main is
// red, "" otherwise.
func failingHead(snap *snapshot) string {
	if snap == nil || !snap.signals.MainRed || len(snap.failing) == 0 {
		return ""
	}
	return snap.failing[0].SHA
}

func failingLink(snap *snapshot) string {
	if snap == nil || !snap.signals.MainRed {
		return ""
	}
	for _, run := range snap.failing { // newest first
		if link := cleanLine(run.WebURL); link != "" {
			if len(link) > maxRunLink {
				return "" // a link cut short wouldn't open
			}
			return link
		}
	}
	return ""
}

// targetUnknownReason is Status.PaceReason while the pace target can't
// be worked out (Status.TargetUnknown).
const targetUnknownReason = "Unknown for now: this repository's settings can't be read just now, so no agents are started and no tasks handed out until they can. Nothing to do: Mergepace tries again by itself."

// AddStarts adds the runs Mergepace started (starts: repo's recent ones)
// to st.Running and sets Agents to its length, as of now. Display only:
// Claims, Target and PaceReason stay as they are, so pace and dispatch
// decide exactly as before (#680).
func (st *Status) AddStarts(starts []dispatch.Start, now time.Time) {
	st.Running = RunningAgents(st.Leases, starts, now)
	st.Agents = len(st.Running)
}

// Running agent roles and states (RunningAgent).
const (
	RoleBuilder  = "builder"
	RoleFixer    = "fixer" // a builder started to fix a pull request
	RoleReviewer = "reviewer"

	// AgentStarting is a start sent that hasn't called Mergepace yet.
	AgentStarting = "starting"
	// AgentWorking is an agent that called Mergepace (or holds a claim).
	AgentWorking = "working"
)

// RunningAgent is one agent working in a repository now.
type RunningAgent struct {
	// Name is the agent's name, or the start ID for a start whose run
	// hasn't claimed anything.
	Name    string `json:"name"`
	StartID string `json:"start_id,omitempty"`
	Role    string `json:"role"` // builder, fixer or reviewer
	// Task is what a builder works on; PR the pull request a reviewer
	// reviews or a fixer fixes.
	Task  string    `json:"task,omitempty"`
	PR    int       `json:"pr,omitempty"`
	Since time.Time `json:"since"`
	State string    `json:"state"` // starting or working
	// HandGuided marks a person's own session working by hand
	// (HandGuided), not a run Mergepace or a launcher started.
	HandGuided bool `json:"hand_guided,omitempty"`
}

// RunningAgents lists the agents working now: one per agent holding a
// claim (by name and holder, as countAgents), and one per builder or
// reviewer start still running at now (dispatch.StartRunning) whose run
// holds no claim (its start ID ends no claim's agent name) and wasn't
// refused one (dispatch.Start.ClaimRefused). Oldest first.
func RunningAgents(leases []lease.Lease, starts []dispatch.Start, now time.Time) []RunningAgent {
	out := []RunningAgent{}
	byStart := map[string]int{} // start ID (lower case) → index in out
	seen := map[string]bool{}
	for _, l := range leases {
		key := l.Agent + "\x00" + l.Holder
		if seen[key] {
			continue
		}
		seen[key] = true
		a := RunningAgent{Name: l.Agent, Role: RoleBuilder, Task: l.Task, Since: l.Granted, State: AgentWorking, HandGuided: HandGuided(l.Agent)}
		if _, id, ok := launcher.StartIDFromAgent(l.Agent); ok {
			a.StartID = id
			if _, dup := byStart[id]; !dup {
				byStart[id] = len(out)
			}
		}
		out = append(out, a)
	}
	for _, s := range starts {
		if s.Role != dispatch.RoleBuilder && s.Role != dispatch.RoleReviewer {
			continue
		}
		role := RoleBuilder
		switch {
		case s.Role == dispatch.RoleReviewer:
			role = RoleReviewer
		case s.PR != 0:
			role = RoleFixer
		}
		id := strings.ToLower(s.ID)
		if i, ok := byStart[id]; ok && id != "" {
			// The run holds a claim: counted once, as its claim (which
			// keeps it working however long ago it last called), with
			// what it was started for.
			out[i].Role = role
			if out[i].PR == 0 {
				out[i].PR = s.PR
			}
			if s.At.Before(out[i].Since) {
				out[i].Since = s.At
			}
			continue
		}
		if !dispatch.StartRunning(s, now) || s.ClaimRefused() {
			// A start whose claim was refused never works: no line for it.
			continue
		}
		state := AgentStarting
		if dispatch.StartCalledIn(s) {
			state = AgentWorking
		}
		a := RunningAgent{Name: s.ID, StartID: s.ID, Role: role, Since: s.At, State: state}
		if role == RoleBuilder {
			a.Task = s.Task
		} else {
			a.PR = s.PR
		}
		if id != "" {
			byStart[id] = len(out)
		}
		out = append(out, a)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Since.Before(out[j].Since) })
	return out
}

// filesAtOnce is how many pull requests' files rebuild reads at the same
// time: a busy repository's snapshot doesn't wait for one read after
// another, and the git host never sees more than a few at once.
const filesAtOnce = 4

// pullsFiles is pullFiles for each of open, in the same order, reading up
// to filesAtOnce at the same time. The first read that fails stops the
// others, and its error is returned.
func (r *Router) pullsFiles(ctx context.Context, repo string, open []codehost.Change) ([][]string, error) {
	out := make([][]string, len(open))
	workers := min(filesAtOnce, len(open))
	if workers <= 1 {
		for i, p := range open {
			files, err := r.pullFiles(ctx, repo, p)
			if err != nil {
				return nil, err
			}
			out[i] = files
		}
		return out, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		next     atomic.Int64
		wg       sync.WaitGroup
		failOnce sync.Once
		failed   error
	)
	for range workers {
		wg.Go(func() {
			for {
				i := int(next.Add(1)) - 1
				if i >= len(open) || ctx.Err() != nil {
					return
				}
				files, err := r.pullFiles(ctx, repo, open[i])
				if err != nil {
					failOnce.Do(func() { failed = err; cancel() })
					return
				}
				out[i] = files
			}
		})
	}
	wg.Wait()
	if failed != nil {
		return nil, failed
	}
	if err := ctx.Err(); err != nil {
		return nil, err // the caller gave up before every read was made
	}
	return out, nil
}

// pullFiles returns a pull request's files, read again only when its head
// commit changes.
func (r *Router) pullFiles(ctx context.Context, repo string, p codehost.Change) ([]string, error) {
	key := strings.ToLower(repo) + "#" + strconv.Itoa(p.Number)
	r.mu.Lock()
	if r.files == nil {
		r.files = map[string]prFiles{}
	}
	if c, ok := r.files[key]; ok && p.HeadSHA != "" && c.sha == p.HeadSHA && c.hasFile {
		r.mu.Unlock()
		return c.files, nil
	}
	r.mu.Unlock()
	owner, name, _ := strings.Cut(repo, "/")
	var files []string
	var err error
	if at, ok := r.SrcOf(repo).(PullFilesAt); ok && p.HeadSHA != "" {
		files, err = at.PullFilesAt(ctx, owner, name, p.Number, p.HeadSHA)
	} else {
		files, err = r.SrcOf(repo).PullFiles(ctx, owner, name, p.Number)
	}
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	c := r.files[key]
	if c.sha != p.HeadSHA {
		c = prFiles{sha: p.HeadSHA}
	}
	c.files = files
	c.hasFile = true
	r.files[key] = c
	r.mu.Unlock()
	return files, nil
}

// pullEntries is pullFiles for PullEntries: the entry names, read again only
// when the head commit changes.
func (r *Router) pullEntries(ctx context.Context, pe PullEntries, repo string, p codehost.Change) ([]string, error) {
	key := strings.ToLower(repo) + "#" + strconv.Itoa(p.Number)
	r.mu.Lock()
	if c, ok := r.files[key]; ok && p.HeadSHA != "" && c.sha == p.HeadSHA && c.entries != nil {
		r.mu.Unlock()
		return c.entries, nil
	}
	r.mu.Unlock()
	owner, name, _ := strings.Cut(repo, "/")
	names, err := pe.PullEntryNames(ctx, owner, name, p.Number)
	if err != nil {
		return nil, err
	}
	if names == nil {
		names = []string{}
	}
	r.mu.Lock()
	if r.files == nil {
		r.files = map[string]prFiles{}
	}
	c := r.files[key]
	if c.sha != p.HeadSHA {
		c = prFiles{sha: p.HeadSHA}
	}
	c.entries = names
	r.files[key] = c
	r.mu.Unlock()
	return names, nil
}

// MaxPullFiles is how many changed files the git host lists for one pull
// request (GitHub's cap). A list this long may have been cut.
const MaxPullFiles = 3000

// TaskPaths is the Paths of repo's ready task ref ("#12") from the task
// list cached within the task cache time. ok is false when the list isn't
// cached or doesn't hold the task. It never calls a task source.
func (r *Router) TaskPaths(repo, ref string) (paths []string, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range r.tasks[strings.ToLower(repo)].tasks {
		if t.Ref == ref {
			return slices.Clone(t.Paths), true
		}
	}
	return nil, false
}

// ListedPaths is TaskPaths for a claim that names no files (#1824): the
// Paths of repo's ready task ref, reading the task list again when it
// isn't remembered (readTaskLists: once, and one read shared by every
// caller asking at the same moment), so a claim right after a merge or an
// event isn't told the task isn't on the list. ok is false only after a
// list that was read, or remembered, doesn't hold the task; err is the
// read's error, when the list isn't remembered and can't be read.
func (r *Router) ListedPaths(ctx context.Context, repo, ref string) (paths []string, ok bool, err error) {
	tasks, _, _, err := r.readTaskLists(ctx, repo, false)
	if err != nil {
		return nil, false, hostErr(err)
	}
	if t, ok := listedTask(tasks, ref); ok {
		return slices.Clone(t.Paths), true, nil
	}
	return nil, false, nil
}

// NoPathsKnown reports whether repo's ready task ref is known to name no
// files: it has no Paths line (NoPathsLine) and nobody kept paths for it.
// False while that can't be told: the task isn't on the list, its Paths line
// or its kept paths can't be read, or the list can't. It reads the task list
// again only when the cached one is too old (readTaskLists): every webhook
// drops it, so a merge decision right after one finds none.
func (r *Router) NoPathsKnown(ctx context.Context, repo, ref string) (bool, error) {
	tasks, held, _, err := r.readTaskLists(ctx, repo, false)
	if err != nil {
		return false, hostErr(err)
	}
	for _, t := range append(slices.Clip(tasks), held...) {
		if t.Ref == ref {
			return t.NoPathsLine() && !t.keptUnread, nil
		}
	}
	return false, nil
}

// OutsidePaths counts the files pull request p changes that none of paths
// covers (events.Covers), out of all of them, for the pr_outside_paths
// event. Files are counted by the entries the host lists (a rename once,
// by its new name) when the Source has PullEntries; otherwise by the list
// pullFiles keeps. atLeast is true when the list reached MaxPullFiles
// entries and may be cut: there
// were then at least outside files outside paths. No paths: nothing to
// compare, so ok is false.
func (r *Router) OutsidePaths(ctx context.Context, repo string, p codehost.Change, paths []string) (outside, total int, atLeast, ok bool, err error) {
	if len(paths) == 0 {
		return 0, 0, false, false, nil
	}
	var files []string
	if pe, has := r.SrcOf(repo).(PullEntries); has {
		files, err = r.pullEntries(ctx, pe, repo, p)
	} else {
		files, err = r.pullFiles(ctx, repo, p)
	}
	if err != nil {
		return 0, 0, false, false, err
	}
	for _, f := range files {
		if !events.Covers(paths, f) {
			outside++
		}
	}
	return outside, len(files), len(files) >= MaxPullFiles, true, nil
}

// commitChecker is a git host that can sum up the checks on a commit
// (github.Client.CommitChecks).
type commitChecker interface {
	CommitChecks(ctx context.Context, owner, name, sha, skip string, skipApp int64) (string, error)
}

// maxUnreviewedRead caps the pull requests whose checks one snapshot reads
// for unreviewedPulls, so a repository with very many open agent pull
// requests never makes a snapshot read without end. Passing heads are
// remembered, so the rest are reached on the next snapshots.
const maxUnreviewedRead = 30

// unreviewedPulls counts the agent pull requests among pulls whose tests
// passed and that still wait for a reviewer: none was started or handed
// the head, and no review verdict is on it (pace.Signals.Unreviewed, #681)
// from an account ReviewCounts accepts (an approval through Mergepace
// always counts). What can't be read counts as not waiting: the pace then
// holds builders as before, never starts anything extra.
func (r *Router) unreviewedPulls(ctx context.Context, repo string, pulls []codehost.Change) int {
	cc, ok := r.SrcOf(repo).(commitChecker)
	if !ok || len(pulls) == 0 || r.Events == nil {
		return 0
	}
	evs := r.Events.KeptLonger(repo)
	handed := dispatch.HandedHeads(evs)
	// reviewers: per pull request in pulls, the authors of the reviews on
	// its head; approved: an approval through Mergepace is on its head.
	reviewers := map[int][]string{}
	approved := map[int]bool{}
	byNumber := map[int]string{}
	for _, p := range pulls {
		byNumber[p.Number] = p.HeadSHA
	}
	var logins []string
	seen := map[string]bool{}
	for _, e := range evs {
		head, ok := byNumber[e.PR]
		if !ok || head == "" {
			continue
		}
		switch e.Kind {
		case events.Approved:
			if headMatches(e.Detail, head) {
				approved[e.PR] = true
			}
		case events.Review:
			if _, commit, _ := strings.Cut(e.Detail, " "); headMatches(commit, head) {
				login := strings.TrimSpace(e.Agent)
				reviewers[e.PR] = append(reviewers[e.PR], login)
				if k := strings.ToLower(login); !seen[k] {
					seen[k] = true
					logins = append(logins, login)
				}
			}
		}
	}
	// Asked once per snapshot, for the authors of reviews on these heads.
	var counts dispatch.ReviewCounts
	if len(logins) > 0 && r.ReviewCounts != nil {
		counts = r.ReviewCounts(ctx, repo, logins)
	}
	reviewed := func(p codehost.Change) bool {
		if approved[p.Number] {
			return true
		}
		for _, login := range reviewers[p.Number] {
			if counts == nil || counts(login, p.Number) {
				return true
			}
		}
		return false
	}
	var waiting []codehost.Change
	for _, p := range pulls {
		if p.Draft || p.HeadSHA == "" || handed[dispatch.HeadKey(p.Number, p.HeadSHA)] || reviewed(p) {
			continue
		}
		waiting = append(waiting, p)
	}
	if len(waiting) > 0 && r.HeadStarts != nil {
		heads := make([]string, 0, len(waiting))
		for _, p := range waiting {
			heads = append(heads, p.HeadSHA)
		}
		if starts, err := r.HeadStarts(ctx, repo, heads); err == nil {
			started := map[string]bool{}
			for _, st := range starts {
				if st.Role == launcher.RoleReviewer && st.Rule == string(dispatch.RuleReview) &&
					st.Result != launcher.ResultFailed && st.Result != launcher.ResultLimited {
					started[dispatch.HeadKey(st.PR, st.Head)] = true
				}
			}
			kept := waiting[:0]
			for _, p := range waiting {
				if !started[dispatch.HeadKey(p.Number, p.HeadSHA)] {
					kept = append(kept, p)
				}
			}
			waiting = kept
		} else {
			return 0 // starts unknown: don't guess
		}
	}
	owner, name, _ := strings.Cut(repo, "/")
	n, reads := 0, 0
	for _, p := range waiting {
		key := strings.ToLower(repo) + "#" + strconv.Itoa(p.Number)
		r.mu.Lock()
		green := r.passed[key] == p.HeadSHA
		r.mu.Unlock()
		if !green {
			if reads >= maxUnreviewedRead || ctx.Err() != nil {
				break
			}
			reads++
			state, err := cc.CommitChecks(ctx, owner, name, p.HeadSHA, ownCheck, 0)
			if err != nil || state != github.ChecksPassing {
				continue
			}
			r.mu.Lock()
			if r.passed == nil {
				r.passed = map[string]string{}
			}
			r.passed[key] = p.HeadSHA
			r.mu.Unlock()
		}
		n++
	}
	return n
}

// headMatches reports whether the commit short (as events keep it: 12
// characters or more) is head.
func headMatches(short, head string) bool {
	short = strings.TrimSpace(short)
	return len(short) >= 7 && strings.HasPrefix(strings.ToLower(head), strings.ToLower(short))
}

// forgetClosed drops cached files of pull requests no longer open.
func (r *Router) forgetClosed(repo string, open []codehost.Change) {
	repo = strings.ToLower(repo)
	keep := map[string]bool{}
	for _, p := range open {
		keep[repo+"#"+strconv.Itoa(p.Number)] = true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for k := range r.files {
		if strings.HasPrefix(k, repo+"#") && !keep[k] {
			delete(r.files, k)
		}
	}
	for k := range r.passed {
		if strings.HasPrefix(k, repo+"#") && !keep[k] {
			delete(r.passed, k)
		}
	}
}

// mainRuns are the newest results on the default branch: its workflow runs
// (BranchRuns), and its check runs and commit statuses when the Source can
// read them (checkReader), so CI that only posts statuses is seen too.
// When the workflow runs can't be read (Actions off, or not given to the
// app), the checks GitHub Actions posts are read instead. Any other failed
// read is an error: main's state then stays as it was.
func (r *Router) mainRuns(ctx context.Context, owner, name, branch string) ([]codehost.Run, error) {
	runs, err := r.SrcOf(owner+"/"+name).CIRuns(ctx, owner, name, branch, mainRunsRead)
	cr, ok := r.SrcOf(owner + "/" + name).(checkReader)
	if !ok {
		return runs, err
	}
	noActions := err != nil && github.NoAccess(err)
	if err != nil && !noActions {
		return nil, err
	}
	checks, err := r.mainChecks(ctx, cr, owner, name, branch, newestHead(runs), noActions)
	if err != nil {
		return nil, err
	}
	return append(runs, checks...), nil
}
