// Package sim is Mergepace's simulator: it runs the real server (task
// router, merge rules, agent API) and the real dispatcher against a fake
// code host with its rate limits and secondary limits, fake CI (run time,
// runners, failures and flaky runs) and fake agents (task time, review
// time, failure rate), on a simulated clock, and reports merges an hour,
// time to merge, waits by cause, API calls an hour per installation, CPU,
// memory and database queries. It makes no real API calls and no AI calls.
// Design: docs/design/launch/README.md, "From 1 agent to 1,000 or more",
// "The simulator"; how to run it: docs/simulator.md.
package sim

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

// Config is one simulation.
type Config struct {
	// Agents is how many agents can run at once, spread evenly over the
	// repositories (at least one each).
	Agents int
	// Repos is how many repositories; Orgs how many owners (installations)
	// they are spread over (default 1).
	Repos int
	Orgs  int
	// OrgAgents, when set, gives each organization its own number of
	// agents (organization i is org<i+1>) and replaces Agents, Repos and
	// Orgs: an organization gets one repository for each 20 of its agents
	// (at least one). The report then says how Mergepace answered each
	// organization (Report.Orgs).
	OrgAgents []int
	// OrgCalls is the calls a minute the first organization (org1) may
	// make (org_limits calls_per_minute, for it only); 0, and every other
	// organization, take the server's default. It sets the server's caps
	// for the process while the run lasts.
	OrgCalls int
	// OrgWaits, with OrgAgents, is how many waiting workers (mergepace
	// work) each organization opens a wait for every round, each holding
	// one slot for a moment. OrgWaitSlots is the waiting worker slots
	// cap for org1 only (0, and every other organization: the server's
	// default). The report counts each organization's waits and those
	// refused.
	OrgWaits     []int
	OrgWaitSlots int
	// Hours is how long the simulated run lasts; Step how far the clock
	// moves each round (default 1 minute).
	Hours float64
	Step  time.Duration
	// TaskTime is how long a builder takes for a task (or a fix), and
	// ReviewTime a reviewer for a review; both vary by ±25%. FailRate is
	// the share of agent runs that end without doing their work.
	TaskTime   time.Duration
	ReviewTime time.Duration
	FailRate   float64
	// FailFirst makes the first builder run in each repository end without
	// its work, whatever FailRate says (a new repository whose first run
	// fails, #1417).
	FailFirst bool
	// MainRedAt breaks main from the nth CI run on each repository's main
	// (one run a merge; 0 for none): its runs fail until the fixer's pull
	// request merges, so main goes red and a fixer has to land the fix.
	// Not the 1st: a main that was never green has no known start of its
	// break, and Mergepace then lets no fix merge (fail closed).
	MainRedAt int
	// FlakyMain makes main's CI flaky (#4622): tests that fail and pass
	// when run again, and fail once more. Needs Checks (the re-run comes
	// as a webhook).
	FlakyMain FlakyMain
	// HostLimitRate is the share of agent runs stopped by the code host's
	// API limit on their own calls: each ends without its work and
	// reports end code_host_limit, with its reset HostLimitReset later
	// (default 30 minutes), so its launcher waits until then.
	HostLimitRate  float64
	HostLimitReset time.Duration
	// Workers, when more than 0, starts the agents through waiting
	// workers (`mergepace work`) instead of launchers: that many worker
	// keys per repository and role, each running one agent at a time. A
	// run the code host's limit stops holds only its own key until the
	// reset, or, with HostLimitAccount, every key of its repository (they
	// run as one account, as when that account comes close to the limit
	// on new content). When every waiting key of a role is held, the
	// dispatcher's hold names the limit and its reset.
	Workers          int
	HostLimitAccount bool
	// MinAgents is each repository's "fewest agents" setting (default 1):
	// above 1, builders start a minute apart until that many work, before
	// any merge.
	MinAgents int
	// TasksPerRun is how many tasks a builder takes before it stops
	// (the builder prompt's "up to 3 pieces of work per run").
	TasksPerRun int
	// CI is the fake CI; Limits the code host's limits on Mergepace's
	// own calls, per installation.
	CI     CI
	Limits HostLimits
	// UpToDate makes the code host require pull requests to be up to date
	// with main before they merge, so the pace target is capped by how
	// fast pull requests can merge (merging is the limit).
	UpToDate bool
	// SharedFilePulls opens that many pull requests in each repository at
	// the start, each changing a file of its own under one directory that
	// its task's Paths covers, all failing CI: each needs a fixer and the
	// fixers need each other's files (#3847).
	SharedFilePulls int
	// HeldTasks, when more than 0, gives each repository only that many
	// ready tasks, every one waiting for an issue that stays open (its
	// "After:" line), and adds no more: next_task hands none out, so the
	// dispatcher must start no builder (#4631).
	HeldTasks int
	// PlannerDaily, when more than 0, turns the planner on with that many
	// runs a day that wrote no task (planner_daily, #4700). Each repository
	// then starts with only its agents' worth of ready tasks and no more
	// appear by themselves: a runway planner run (PlannerTime long) writes
	// them, which is what the run counts as AgentRuns["planner plan"].
	PlannerDaily int
	PlannerTime  time.Duration
	// RestartAt restarts the server once, that long into the run (0: never):
	// every copy stops and starts again knowing only what the database
	// keeps (see dbState), and the dispatcher starts again from its saved
	// starts. The running agents carry on with their keys.
	RestartAt time.Duration
	// Copies is how many server copies share the one database (default 1).
	// The agents' calls go to the copies in turn; the first copy leads every
	// repository, so the dispatcher runs there (design: one leader copy for
	// each repository).
	Copies int
	// Checks runs the merge rules check loop and the startup reconcile on
	// every copy, against a fake GitHub App (app.go), so a restart shows
	// whether the decisions they rebuild come back (#3611, #3622). Without
	// it the server has no App and runs neither (checksOn is false).
	Checks bool
	// Seed makes runs repeatable.
	Seed uint64
	// Log gets the server's and the dispatcher's log; nil discards it.
	Log *slog.Logger
	// beforeRestart and afterRestart, when set, run just before every copy
	// stops for the restart (RestartAt) and just after they started again:
	// the tests look at the server there.
	beforeRestart, afterRestart func(*runState)
}

// Defaults are the settings `mergepace sim` starts from.
func Defaults() Config {
	return Config{Agents: 10, Repos: 1, Orgs: 1, Hours: 8, Step: time.Minute,
		TaskTime: 30 * time.Minute, ReviewTime: 10 * time.Minute, FailRate: 0.05, TasksPerRun: 3,
		HostLimitReset: 30 * time.Minute, MinAgents: 1, PlannerTime: 5 * time.Minute,
		CI:     CI{RunTime: 10 * time.Minute, Runners: 20, FailRate: 0.1, FlakyRate: 0.05},
		Limits: HostLimits{Hourly: 5000, WritesPerMinute: 80, WritesPerHour: 500, Concurrent: 100},
		Seed:   1}
}

func (c Config) check() error {
	var bad []string
	if c.Agents < 1 {
		bad = append(bad, "--agents must be 1 or more")
	}
	if c.Repos < 1 {
		bad = append(bad, "--repos must be 1 or more")
	}
	if c.Orgs < 1 || c.Orgs > c.Repos {
		bad = append(bad, "--orgs must be from 1 to the number of repositories")
	}
	if c.Hours <= 0 || c.Hours > 24*7 {
		bad = append(bad, "--hours must be more than 0 and at most 168")
	}
	if c.Step < time.Second || c.Step > 10*time.Minute {
		bad = append(bad, "--step must be from 1s to 10m")
	}
	if c.TaskTime <= 0 || c.ReviewTime <= 0 || c.CI.RunTime <= 0 {
		bad = append(bad, "task, review and CI times must be more than 0")
	}
	for _, r := range []float64{c.FailRate, c.HostLimitRate, c.CI.FailRate, c.CI.FlakyRate} {
		if r < 0 || r >= 1 {
			bad = append(bad, "rates must be from 0 to below 1")
			break
		}
	}
	if c.Workers < 0 || c.Workers > 100 {
		bad = append(bad, "--workers must be from 0 to 100")
	}
	if c.TasksPerRun < 1 {
		bad = append(bad, "--tasks-per-run must be 1 or more")
	}
	if c.Copies < 0 || c.Copies > 2 {
		bad = append(bad, "the server copies must be 1 or 2")
	}
	if c.RestartAt < 0 || c.RestartAt >= time.Duration(c.Hours*float64(time.Hour)) {
		bad = append(bad, "the restart must come during the run")
	}
	if c.FlakyMain.Tests < 0 || c.FlakyMain.Tests > 30 || c.FlakyMain.AgainAt < 0 {
		bad = append(bad, "the flaky tests must be from 0 to 30, and come back after the start")
	}
	if c.FlakyMain.Tests > 0 && !c.Checks {
		bad = append(bad, "flaky tests on main need the merge rules check loop (Checks), which takes the re-run's webhook")
	}
	if c.RestartAt > 0 && len(c.OrgWaits) > 0 {
		bad = append(bad, "a restart can't be combined with waiting workers")
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "; ") + ".")
	}
	return nil
}

// clock is the simulated time every part reads.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

// simStart is when every run's clock starts: a fixed date at midnight, so
// two runs with the same seed see the same windows (an hour's calls, a
// day's starts) whenever they run, also on either side of midnight.
var simStart = time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)

// newClock is a run's clock, at simStart.
func newClock() *clock { return &clock{t: simStart} }

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// The fake agents' states.
const (
	stAsk    = iota // asks Mergepace for a task
	stBuild         // works on a task, then opens a pull request
	stFix           // fixes a pull request, then pushes
	stReview        // reviews a pull request, then approves and merges
	stPlan          // writes the ready tasks the repository lacks, then ends
	stDone
)

type agent struct {
	id, name, repo string
	role           launcher.Role
	rule           string
	pr             int
	token          string
	nonce          string // its token's
	state          int
	at             time.Time // when it acts next
	lease          string
	task           route.Task
	tasks          int
	started        time.Time
	// hostLimited: the code host's limit stops this run at its first
	// step (Config.HostLimitRate, rolled once per run).
	hostLimited bool
	// worker is the waiting worker key running it (Config.Workers), or nil.
	worker *worker
}

// worker is a simulated waiting worker key (Config.Workers): it serves
// one repository and role, every tier, with one slot.
type worker struct {
	repo  string
	role  launcher.Role
	busy  bool
	until time.Time // held for the code host's limits until then
}

// prTrack is what the simulator remembers of each pull request.
type prTrack struct {
	claimed  time.Time // when its task was claimed
	opened   time.Time
	merged   time.Time
	reviewAt time.Time // when the first reviewer was started for it
}

// runState is one simulation in progress.
type runState struct {
	handouts        map[string][]handout // the tasks next_task gave, by lower-case repository; guarded by mu
	slow            string               // the first wait that didn't settle in time (noteSlow); guarded by mu
	cfg             Config
	clock           *clock
	host            *Host
	app             *web.Server // the first copy: the leader (see Config.Copies)
	api             *httptest.Server
	disp            *dispatch.Runner
	copies          []*serverCopy
	db              *dbState
	ccfg            config.Config
	key             string // the access keys' signing key (hex)
	log             *slog.Logger
	restart         bool // the restart was done
	hookN           int  // deliveries sent so far (hooks.go)
	down            bool // the server is down for this step's deliveries (hooks.go)
	mergesAtRestart int
	postsAtRestart  int
	store           *memStore
	signer          *agenttoken.Signer
	repos           []string
	areas           map[string][]string
	perRepo         map[string]int
	label           string
	rng             *rand.Rand
	http            *http.Client

	mu          sync.Mutex
	agents      []*agent
	running     map[string]int       // repo → agents running
	claimers    map[string]bool      // "repo agent"
	keyClaim    map[string]bool      // "repo nonce": keys that claimed (#520)
	waiters     []waiter             // waiting workers of Config.OrgWaits
	workers     map[string][]*worker // lower-case repo → its waiting worker keys (Config.Workers)
	firstFailed map[string]bool      // repos whose first builder run was failed (FailFirst)
	starts      int                  // the dispatcher's starts asked of the fake agents
	startsNo    int                  // of those, refused: no free agent (or worker) in the repository
	prs         map[string]*prTrack  // "repo#pr"
	answers     map[string]int       // next_task answers by status
	held        map[string]int       // the dispatcher's held reasons → repository-minutes
	heldCode    map[string]int       // the same, by the dispatcher's hold code
	runsBy      map[string]int       // agent runs by role and rule
	failed      int                  // agent runs that ended without their work
	limited     int                  // of which stopped by the code host's limit
	apiCalls    atomic.Int64         // the agents' calls to Mergepace
	apiErrs     map[string]int
	refused     map[string]int // can_merge refusals by what was missing
	merges      int
	orgs        map[string]*orgStats // by lower-case owner
	warm        time.Time            // answer times count from here (the first reads of each repository are slow)
	// waitKind is the server's waiting workers (Server.WorkerKind), read
	// to tell when a waiter's wait is open; only with Config.OrgWaits.
	waitKind   launcher.Availability
	budgetHeld func(repo string) bool // Mergepace holds its own new work for the code host's budget
	chk        *checker               // the no-stall checks (check.go)
	stops      map[string]stopAnswer  // lower-case repo → its newest can_merge answer
}

// orgStats is how Mergepace answered one organization's agents.
type orgStats struct {
	next, canMerge      []time.Duration // wall-clock answer times
	calls, refused      int             // calls, and those answered 429 (over its calls cap)
	waits, waitsRefused int             // waiting worker calls, and those answered 429 (over its slots cap)
}

// maxSamples bounds the answer times kept for each organization and call.
const maxSamples = 1 << 20

// orgRepos is how many repositories an organization with n agents gets.
func orgRepos(n int) int { return max(1, (n+19)/20) }

// noteCall records one agent call to Mergepace for its organization.
func (s *runState) noteCall(repo, path string, took time.Duration, status int) {
	org := strings.ToLower(orglimits.OrgOf(repo))
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.orgs == nil {
		s.orgs = map[string]*orgStats{}
	}
	o := s.orgs[org]
	if o == nil {
		o = &orgStats{}
		s.orgs[org] = o
	}
	o.calls++
	if status == http.StatusTooManyRequests {
		o.refused++
		return
	}
	// Only answers count for the times: a refused call is counted as
	// refused. Those in the first half hour don't: every repository's first
	// reads happen then, in both runs, with the large organization's
	// start-up crowding the small one's.
	if s.clock.now().Before(s.warm) {
		return
	}
	switch path {
	case "/api/v1/next":
		if len(o.next) < maxSamples {
			o.next = append(o.next, took)
		}
	case "/api/v1/can-merge":
		if len(o.canMerge) < maxSamples {
			o.canMerge = append(o.canMerge, took)
		}
	}
}

// newServer wires the real Mergepace server to the fake host h on clk's
// time, as a run and the scenario tests use it: the GitHub client reading
// h with the server's token, the router on ccfg with its claims in memory,
// and access keys signed with key (hex). The caller sets the rest (who
// claimed, waits) and serves app.Handler().
func newServer(h *Host, clk *clock, ccfg config.Config, log *slog.Logger, key string) (*web.Server, *github.Client, error) {
	gh := &github.Client{BaseURL: h.URL(), HTTP: &http.Client{Timeout: 30 * time.Second, Transport: h.Client().Transport}, Log: log, Now: clk.now,
		RepoToken: func(context.Context, string, string) (string, error) { return serverToken, nil }}
	app, err := web.New(gh, ccfg, log)
	if err != nil {
		return nil, nil, err
	}
	app.Now, app.NoStartupChecks = clk.now, true
	if app.Tokens, err = agenttoken.NewSigner(key); err != nil {
		return nil, nil, err
	}
	leases, err := lease.Open("")
	if err != nil {
		return nil, nil, err
	}
	leases.Now = clk.now
	app.Router = &route.Router{Src: gh, Leases: leases, Config: ccfg, Now: clk.now, Events: app.Events, Log: log}
	// Claims taken and ended go to the event log, as the server does: the
	// fix-main claim's branch is read back from it.
	leases.OnEvent = app.ClaimEvent
	return app, gh, nil
}

// Run runs one simulation and reports what happened.
func Run(ctx context.Context, cfg Config) (*Report, error) {
	if len(cfg.OrgAgents) > 0 {
		cfg.Agents, cfg.Repos, cfg.Orgs = 0, 0, len(cfg.OrgAgents)
		for _, n := range cfg.OrgAgents {
			if n < 1 {
				return nil, errors.New("every organization needs 1 or more agents.")
			}
			cfg.Agents += n
			cfg.Repos += orgRepos(n)
		}
	}
	if cfg.OrgCalls < 0 || cfg.OrgWaitSlots < 0 {
		return nil, errors.New("the calls a minute and the waiting slots for each organization must be 0 or more.")
	}
	if len(cfg.OrgWaits) > 0 && len(cfg.OrgWaits) != len(cfg.OrgAgents) {
		return nil, errors.New("OrgWaits needs one number for each organization in OrgAgents.")
	}
	for _, n := range cfg.OrgWaits {
		if n < 0 {
			return nil, errors.New("the waiting workers of an organization must be 0 or more.")
		}
	}
	if cfg.Orgs == 0 {
		cfg.Orgs = 1
	}
	if cfg.Step == 0 {
		cfg.Step = time.Minute
	}
	if cfg.TasksPerRun == 0 {
		cfg.TasksPerRun = 1
	}
	if cfg.Copies == 0 {
		cfg.Copies = 1
	}
	if cfg.HostLimitReset <= 0 {
		cfg.HostLimitReset = 30 * time.Minute
	}
	if err := cfg.check(); err != nil {
		return nil, err
	}
	clk := newClock()
	log := cfg.Log
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	} else {
		// The log's times are the simulated clock's, not the wall clock's.
		log = slog.New(simTime{log.Handler(), clk.now})
	}
	s := &runState{cfg: cfg, clock: clk, store: newMemStore(), areas: map[string][]string{}, perRepo: map[string]int{},
		rng: rand.New(rand.NewPCG(cfg.Seed, cfg.Seed+1)), running: map[string]int{}, claimers: map[string]bool{}, keyClaim: map[string]bool{}, firstFailed: map[string]bool{},
		prs: map[string]*prTrack{}, answers: map[string]int{}, held: map[string]int{}, heldCode: map[string]int{}, runsBy: map[string]int{},
		chk: newChecker(), stops: map[string]stopAnswer{}, apiErrs: map[string]int{}, refused: map[string]int{}, workers: map[string][]*worker{}, handouts: map[string][]handout{}}
	s.host = newHost(clk.now, cfg.Limits, cfg.CI, cfg.Seed+2)
	s.host.redAt = cfg.MainRedAt
	s.host.flakyCfg = cfg.FlakyMain
	defer s.host.Close()
	s.host.upToDate = cfg.UpToDate
	s.host.hooks = cfg.Checks

	if cfg.OrgCalls > 0 || cfg.OrgWaitSlots > 0 {
		var caps config.OrgCaps
		if cfg.OrgCalls > 0 {
			caps.CallsPerMinute = &cfg.OrgCalls
		}
		if cfg.OrgWaitSlots > 0 {
			caps.WaitingSlots = &cfg.OrgWaitSlots
		}
		store.UseOrgLimits(orglimits.From(config.OrgLimits{Orgs: map[string]config.OrgCaps{"org1": caps}}))
		defer store.UseOrgLimits(orglimits.Default())
	}
	ccfg := config.Default()
	s.label = ccfg.Tasks.Label
	ccfg.Pace.DailyStarts = 100000
	if cfg.PlannerDaily > 0 {
		ccfg.Planner, ccfg.PlannerDaily = config.PlannerQuestionsAndPlans, cfg.PlannerDaily
	}
	// Repositories and their agents.
	type plan struct {
		name string
		n    int
	}
	var plans []plan
	if len(cfg.OrgAgents) > 0 {
		for o, agents := range cfg.OrgAgents {
			repos := orgRepos(agents)
			for r := range repos {
				plans = append(plans, plan{fmt.Sprintf("org%d/repo%d", o+1, r+1), agents/repos + min(1, max(0, agents%repos-r))})
			}
		}
	} else {
		for i := range cfg.Repos {
			n := cfg.Agents / cfg.Repos
			if i < cfg.Agents%cfg.Repos {
				n++
			}
			plans = append(plans, plan{fmt.Sprintf("org%d/repo%d", i%cfg.Orgs+1, i+1), max(n, 1)})
		}
	}
	for _, pl := range plans {
		name, n := pl.name, pl.n
		s.perRepo[name] = n
		var areas []string
		for a := range max(4, 3*n) {
			areas = append(areas, fmt.Sprintf("area%d", a+1))
		}
		s.areas[name] = areas
		s.repos = append(s.repos, name)
		if cfg.HeldTasks > 0 {
			s.host.addRepo(name, areas, 0, s.label)
			s.host.addHeldTasks(name, cfg.HeldTasks, s.label)
			continue
		}
		if cfg.PlannerDaily > 0 {
			s.host.addRepo(name, areas, n, s.label)
			continue
		}
		s.host.addRepo(name, areas, 4*n+4, s.label)
	}
	maxPer := 1
	for _, n := range s.perRepo {
		maxPer = max(maxPer, n)
	}
	ccfg.Pace.MaxAgents = maxPer
	ccfg.Pace.MinAgents = min(max(1, cfg.MinAgents), maxPer)

	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(s.rng.IntN(256))
	}
	s.key, s.ccfg, s.log = fmt.Sprintf("%x", key), ccfg, log
	s.db = &dbState{events: &events.Log{}, issued: &agenttoken.Registry{}, approvals: &approvals.Store{}, seen: &agents.Book{Store: &agents.Memory{}}, sweep: newMemSweepFacts(), posted: &memPosted{}, quarantine: newMemQuarantine(), issues: newSimIssues(s.host), cards: &web.MemoryLiveCards{}}
	var err error
	if s.db.leases, err = lease.Open(""); err != nil {
		return nil, err
	}
	s.db.leases.Now = s.clock.now
	defer s.stopCopies()
	s.http = &http.Client{Timeout: time.Minute, Transport: &http.Transport{MaxIdleConnsPerHost: 256}}
	if err := s.startCopies(); err != nil {
		return nil, err
	}
	s.budgetHeld = func(repo string) bool {
		owner, name, _ := strings.Cut(repo, "/")
		_, held := s.copies[0].gh.NewWorkHeldUntil(owner, name)
		return held
	}
	if err := s.makeWaiters(); err != nil {
		return nil, err
	}
	if len(s.waiters) > 0 {
		s.waitKind, _ = s.app.WorkerKind().(launcher.Availability)
		if s.waitKind == nil {
			return nil, errors.New("the server's waiting workers can't say when a wait is open")
		}
		defer s.app.StopWaits()
	}

	// One launcher per tier serving every role, as a team set up with one
	// agent setup per tier has (launch design, "Launchers serve several
	// roles"); with Workers, the worker launchers Mergepace makes, one per
	// role (strong: it serves every tier), and the keys waiting for them.
	for _, name := range s.repos {
		if cfg.Workers > 0 {
			for _, role := range []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer} {
				l := launcher.Launcher{ID: fmt.Sprintf("sim-%s-worker-%s", strings.ReplaceAll(name, "/", "-"), role), Repo: name,
					Host: "sim", RepoID: fmt.Sprint(s.host.repoID(name)), Kind: launcher.KindWorker, Role: role, Tier: "strong"}
				s.store.launchers[strings.ToLower(name)] = append(s.store.launchers[strings.ToLower(name)], l)
				for range cfg.Workers {
					s.workers[strings.ToLower(name)] = append(s.workers[strings.ToLower(name)], &worker{repo: name, role: role})
				}
			}
			continue
		}
		for _, tier := range []string{"light", "standard", "strong"} {
			l := launcher.Launcher{ID: fmt.Sprintf("sim-%s-%s", strings.ReplaceAll(name, "/", "-"), tier), Repo: name,
				Host: "sim", RepoID: fmt.Sprint(s.host.repoID(name)), Kind: kindName, Role: launcher.RoleBuilder,
				Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}, Tier: tier, RunsAs: "sim-team"}
			if cfg.PlannerDaily > 0 {
				l.Roles = append(l.Roles, launcher.RolePlanner)
			}
			s.store.launchers[strings.ToLower(name)] = append(s.store.launchers[strings.ToLower(name)], l)
		}
	}

	// Measure from here.
	var ms runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&ms)
	startHeap := ms.HeapAlloc
	var peakHeap uint64
	cpu0 := cpuTime()
	wall := time.Now()
	start := clk.now()
	s.warm = start.Add(30 * time.Minute)
	end := start.Add(time.Duration(cfg.Hours * float64(time.Hour)))
	steps := 0
	for clk.now().Before(end) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		clk.add(cfg.Step)
		steps++
		s.waitReads() // before the host moves on (#2339)
		if cfg.RestartAt > 0 && !s.restart && !clk.now().Before(start.Add(cfg.RestartAt)) {
			if err := s.restartServer(); err != nil {
				return nil, err
			}
		}
		s.host.tick()
		if steps == 3 && cfg.SharedFilePulls > 0 {
			// The pull requests appear a few minutes in, and the code host
			// tells Mergepace, as its webhook does.
			for _, name := range s.repos {
				s.host.seedBrokenPulls(name, s.areas[name][0]+"/**", s.label, cfg.SharedFilePulls)
				s.app.Router.Invalidate(name)
			}
		}
		s.refillTasks()
		s.moveAgents(ctx)
		s.waitAll(ctx)
		s.dispatchAll(ctx)
		if err := s.deliverEvents(ctx); err != nil {
			return nil, err
		}
		if err := s.settleChecks(ctx); err != nil {
			return nil, err
		}
		s.checkRound()
		if steps%10 == 0 {
			runtime.ReadMemStats(&ms)
			peakHeap = max(peakHeap, ms.HeapAlloc)
		}
	}
	// Reads the last step started finish before the totals are taken, or
	// whether the code host counts them depends on timing (#4174).
	s.waitReads()
	runtime.ReadMemStats(&ms)
	peakHeap = max(peakHeap, ms.HeapAlloc)
	rep := s.report(start, clk.now(), time.Since(wall), cpuTime()-cpu0, peakHeap, startHeap, ms.Sys)
	red, longest := s.host.MainRed()
	rep.MainRedMinutes, rep.MainRedLongest = red.Minutes(), longest.Minutes()
	rep.Flaky = s.flakyReport()
	if s.slow != "" {
		return nil, errors.New(s.slow)
	}
	rep.ChecksPosted = s.host.checkPostCount()
	if s.restart {
		rep.MergesAfterRestart = rep.Merges - s.mergesAtRestart
		rep.ChecksAfterRestart = s.host.checkPostCount() - s.postsAtRestart
	}
	if len(s.chk.found) > 0 {
		return rep, &stallError{found: s.chk.found}
	}
	return rep, nil
}

// refillTasks keeps each repository's ready tasks at twice its agents, as a
// planner would.
func (s *runState) refillTasks() {
	if s.cfg.HeldTasks > 0 || s.cfg.PlannerDaily > 0 {
		return // a planner run writes them (stPlan)
	}
	for _, name := range s.repos {
		s.writeTasks(name)
	}
}

// writeTasks adds the ready tasks name lacks (twice its agents) and says
// how many were added.
func (s *runState) writeTasks(name string) int {
	added := 0
	for n := s.host.readyTasks(name); n < 2*s.perRepo[name]+2; n++ {
		s.host.addTask(name, s.areas[name], s.label)
		added++
	}
	return added
}

// dispatchAll runs the dispatcher for every repository, one after the
// other in a fixed order, so the same seed starts the same agents.
func (s *runState) dispatchAll(ctx context.Context) {
	for _, name := range s.repos {
		if err := s.disp.Run(ctx, name); err != nil && ctx.Err() == nil {
			s.noteErr("dispatcher: " + short(err.Error()))
		}
		held := s.disp.Held(name)
		now := s.clock.now()
		s.mu.Lock()
		for _, h := range held {
			// A hold for the code host's limits always says when it
			// resets.
			if h.Code == dispatch.HoldCodeHostLimit && !h.Resets.After(now) {
				s.apiErrs["dispatcher: a code_host_limit hold without its reset"]++
			}
			s.held[heldCause(h.Why)] += int(s.cfg.Step / time.Minute)
			if h.Code != "" {
				s.heldCode[string(h.Code)] += int(s.cfg.Step / time.Minute)
			}
		}
		s.mu.Unlock()
	}
}

// heldCause shortens a held reason to its cause, without numbers, so
// reasons group.
func heldCause(why string) string {
	var b strings.Builder
	for _, r := range why {
		if r >= '0' && r <= '9' {
			if !strings.HasSuffix(b.String(), "N") {
				b.WriteRune('N')
			}
			continue
		}
		b.WriteRune(r)
	}
	out := b.String()
	if i := strings.IndexAny(out, ":("); i > 20 {
		out = out[:i]
	}
	return short(strings.TrimSpace(out))
}

func short(s string) string {
	if len(s) > 120 {
		return s[:117] + "..."
	}
	return s
}

// startAgent is a launcher start: a fake agent run, if the repository has
// one free. With Config.Workers, a waiting worker key of its role runs it,
// if one is free and not held.
func (s *runState) startAgent(req launcher.Request) bool {
	ok := s.tryStart(req)
	s.mu.Lock()
	s.starts++
	if !ok {
		s.startsNo++
	}
	s.mu.Unlock()
	return ok
}

func (s *runState) tryStart(req launcher.Request) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	// A planner run takes no builder's place.
	if req.Role != launcher.RolePlanner && s.running[req.Repo] >= s.perRepo[req.Repo] {
		return false
	}
	var wk *worker
	if s.cfg.Workers > 0 {
		if wk = s.freeWorker(req.Repo, req.Role, s.clock.now()); wk == nil {
			return false
		}
	}
	s.running[req.Repo]++
	now := s.clock.now()
	tok, c, err := s.mintKey(req.Repo, now)
	if err == nil {
		err = s.app.Issued.Add(c, now)
	}
	if err != nil {
		s.running[req.Repo]--
		s.apiErrs["token: "+short(err.Error())]++
		return false
	}
	a := &agent{id: req.StartID, name: fmt.Sprintf("sim-%s-%s", req.Role, req.StartID), repo: req.Repo, role: req.Role,
		pr: req.PR, token: tok, nonce: c.Nonce, at: now, started: now, hostLimited: s.rng.Float64() < s.cfg.HostLimitRate, worker: wk}
	if wk != nil {
		wk.busy = true
	}
	rule := "task"
	switch {
	case req.Role == launcher.RolePlanner:
		a.state, rule = stPlan, "plan"
		a.at = now.Add(s.cfg.PlannerTime)
	case req.Role == launcher.RoleReviewer:
		a.state, rule = stReview, "review"
		a.at = now.Add(jitter(s.rng, s.cfg.ReviewTime))
		if t := s.prs[prKey(req.Repo, req.PR)]; t != nil && t.reviewAt.IsZero() {
			t.reviewAt = now
		}
	case req.PR != 0:
		a.state, rule = stFix, "fix"
		a.at = now.Add(jitter(s.rng, s.cfg.TaskTime/2))
	default:
		a.state = stAsk
	}
	a.rule = rule
	s.runsBy[string(req.Role)+" "+rule]++
	s.agents = append(s.agents, a)
	return true
}

func prKey(repo string, pr int) string { return fmt.Sprintf("%s#%d", strings.ToLower(repo), pr) }

// freeWorker is a waiting worker key of repo and role with its slot free
// and not held at now, or nil (s.mu held).
func (s *runState) freeWorker(repo string, role launcher.Role, now time.Time) *worker {
	for _, w := range s.workers[strings.ToLower(repo)] {
		if w.role == role && !w.busy && !now.Before(w.until) {
			return w
		}
	}
	return nil
}

// heldWorkers is, when no key of repo and role waits free and unheld,
// until when the first free key held for the code host's limits is (held
// true), as the server's waiting workers say it (s.mu held).
func (s *runState) heldWorkers(repo string, role launcher.Role, now time.Time) (time.Time, bool) {
	var first time.Time
	for _, w := range s.workers[strings.ToLower(repo)] {
		if w.role != role || w.busy {
			continue
		}
		if !now.Before(w.until) {
			return time.Time{}, false
		}
		if first.IsZero() || w.until.Before(first) {
			first = w.until
		}
	}
	return first, !first.IsZero()
}

// holdWorkers holds a's worker key (with HostLimitAccount, every key of
// its repository) until until (s.mu held).
func (s *runState) holdWorkers(a *agent, until time.Time) {
	if a.worker == nil {
		return
	}
	held := []*worker{a.worker}
	if s.cfg.HostLimitAccount {
		held = s.workers[strings.ToLower(a.repo)]
	}
	for _, w := range held {
		if until.After(w.until) {
			w.until = until
		}
	}
}

// moveAgents lets every agent whose time has come take its next step.
func (s *runState) moveAgents(ctx context.Context) {
	now := s.clock.now()
	s.mu.Lock()
	var due []*agent
	for _, a := range s.agents {
		if a.state != stDone && !a.at.After(now) {
			due = append(due, a)
		}
	}
	s.mu.Unlock()
	// With OrgAgents, org1 (the noisy one) takes its turn after the other
	// organizations: their calls are answered while no other agent's call
	// is, so their answer times show what Mergepace's own state costs
	// them (the large organization's claims, lists, limits).
	var first, rest []*agent
	for _, a := range due {
		if len(s.cfg.OrgAgents) > 0 && !strings.HasPrefix(a.repo, "org1/") {
			first = append(first, a)
		} else {
			rest = append(rest, a)
		}
	}
	for _, batch := range [][]*agent{first, rest} {
		s.stepAll(ctx, batch)
	}
	s.mu.Lock()
	kept := s.agents[:0]
	for _, a := range s.agents {
		if a.state == stDone {
			s.running[a.repo]--
			if a.worker != nil {
				a.worker.busy = false
			}
			continue
		}
		kept = append(kept, a)
	}
	s.agents = kept
	s.mu.Unlock()
}

// stepAll steps agents one after the other, in the order they started,
// so the same seed gives the same run.
func (s *runState) stepAll(ctx context.Context, agents []*agent) {
	for _, a := range agents {
		s.step(ctx, a)
	}
}

// seededStartIDs makes start IDs as launcher.NewStartID does ("s-" and 10
// hex characters), drawn from a generator seeded with seed, so a run with
// the same seed makes the same IDs in the same order. It has its own lock,
// as starts may be made while runState's is held.
func seededStartIDs(seed uint64) func() string {
	var mu sync.Mutex
	rng := rand.New(rand.NewPCG(seed, seed+1))
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return fmt.Sprintf("s-%010x", rng.Uint64()&(1<<40-1))
	}
}

// chance draws a random number under the lock (rand.Rand isn't safe for
// use at once).
func (s *runState) chance(p float64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rng.Float64() < p
}

func (s *runState) jitter(d time.Duration) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return jitter(s.rng, d)
}

// step is one agent's next action.
func (s *runState) step(ctx context.Context, a *agent) {
	now := s.clock.now()
	if a.hostLimited {
		// The code host refused the run's own calls: it stops and reports
		// end code_host_limit with the reset.
		s.store.addHostLimit(a.repo, a.id, now.Add(s.cfg.HostLimitReset))
		s.mu.Lock()
		s.holdWorkers(a, now.Add(s.cfg.HostLimitReset))
		s.failed++
		s.limited++
		s.mu.Unlock()
		s.release(ctx, a)
		a.state = stDone
		return
	}
	switch a.state {
	case stAsk:
		var res struct {
			Status string       `json:"status"`
			Task   *route.Task  `json:"task"`
			Lease  *lease.Lease `json:"lease"`
		}
		if !s.callAPI(ctx, a, "/api/v1/next", map[string]any{"repo": a.repo, "agent": a.name}, &res) {
			a.state = stDone
			return
		}
		s.mu.Lock()
		s.answers[res.Status]++
		s.mu.Unlock()
		if res.Status != route.Assigned || res.Task == nil || res.Lease == nil {
			a.state = stDone
			return
		}
		a.task, a.lease = *res.Task, res.Lease.ID
		s.mu.Lock()
		s.handouts[strings.ToLower(a.repo)] = append(s.handouts[strings.ToLower(a.repo)], handout{at: now, ref: res.Task.Ref})
		s.mu.Unlock()
		s.mu.Lock()
		s.claimers[strings.ToLower(a.repo)+" "+strings.ToLower(a.name)] = true
		s.keyClaim[strings.ToLower(a.repo)+" "+a.nonce] = true
		s.mu.Unlock()
		a.state, a.at = stBuild, now.Add(s.jitter(s.cfg.TaskTime))
	case stBuild:
		first := false
		if s.cfg.FailFirst {
			s.mu.Lock()
			if !s.firstFailed[a.repo] {
				s.firstFailed[a.repo], first = true, true
			}
			s.mu.Unlock()
		}
		if first || s.chance(s.cfg.FailRate) {
			s.failRun(a)
			s.release(ctx, a)
			a.state = stDone
			return
		}
		body := "Closes #" + fmt.Sprint(a.task.Number)
		if a.task.Number == 0 {
			body = "Fixes " + a.task.Ref
		}
		var file string
		if len(a.task.Paths) > 0 {
			file = strings.TrimSuffix(a.task.Paths[0], "**") + "main.go"
		} else {
			file = s.host.aFile(a.repo) // a file main has, so it isn't read as a submodule
		}
		head := fmt.Sprintf("claude/%s-%s", strings.TrimPrefix(a.task.Ref, "#"), a.id)
		if a.task.Ref == route.FixMainRef {
			// The fixer pushes to the branch Mergepace names for its claim.
			head = route.FixMainBranch("claude/", a.lease)
		}
		var pr struct {
			Number int `json:"number"`
		}
		ok := s.callHost(ctx, http.MethodPost, a.repo, "pulls", map[string]any{
			"title": a.task.Title, "body": body, "head": head,
			"base": "main", "sim_files": []string{file}, "sim_broken": s.chance(s.cfg.CI.FailRate)}, &pr)
		if ok && pr.Number > 0 {
			s.mu.Lock()
			s.prs[prKey(a.repo, pr.Number)] = &prTrack{claimed: a.started, opened: now}
			s.mu.Unlock()
		}
		s.release(ctx, a)
		a.tasks++
		if a.tasks >= s.cfg.TasksPerRun {
			a.state = stDone
			return
		}
		a.state, a.at = stAsk, now
	case stPlan:
		// The tasks it writes are first seen by the next read of the ready
		// list: the stats worker saves that as task_seen, here the store.
		if s.writeTasks(a.repo) > 0 {
			s.store.addSeen(a.repo, now)
		}
		a.state = stDone
	case stFix:
		if s.chance(s.cfg.FailRate) {
			s.failRun(a)
			a.state = stDone
			return
		}
		s.callHost(ctx, http.MethodPatch, a.repo, fmt.Sprintf("pulls/%d", a.pr), map[string]any{"sim_push": true, "sim_broken": s.chance(s.cfg.CI.FailRate)}, nil)
		a.state = stDone
	case stReview:
		a.state = stDone
		if s.chance(s.cfg.FailRate) {
			s.failRun(a)
			return
		}
		var p struct {
			Head struct {
				SHA string `json:"sha"`
			} `json:"head"`
			State string `json:"state"`
		}
		if !s.callHost(ctx, http.MethodGet, a.repo, fmt.Sprintf("pulls/%d", a.pr), nil, &p) || p.State != "open" {
			return
		}
		ans, ok := s.canMerge(ctx, a)
		if ok && !ans.Allowed {
			s.callAPI(ctx, a, "/api/v1/approve", map[string]any{"repo": a.repo, "agent": a.name, "pr": a.pr, "head": p.Head.SHA}, nil)
			ans, ok = s.canMerge(ctx, a)
		}
		if !ok {
			return
		}
		if !ans.Allowed {
			s.mu.Lock()
			s.refused[heldCause(ans.Needs)]++
			s.mu.Unlock()
			return
		}
		var m struct {
			Merged bool `json:"merged"`
		}
		if s.callHost(ctx, http.MethodPut, a.repo, fmt.Sprintf("pulls/%d/merge", a.pr), map[string]any{"sha": ans.Head, "merge_method": "merge"}, &m) && m.Merged {
			s.mu.Lock()
			s.merges++
			if t := s.prs[prKey(a.repo, a.pr)]; t != nil {
				t.merged = s.clock.now()
			}
			s.mu.Unlock()
			s.app.Router.Invalidate(a.repo)
		}
	}
}

type canMergeAnswer struct {
	Allowed bool   `json:"allowed"`
	Needs   string `json:"needs"`
	Head    string `json:"head"`
}

func (s *runState) canMerge(ctx context.Context, a *agent) (canMergeAnswer, bool) {
	var ans canMergeAnswer
	ok := s.callAPI(ctx, a, "/api/v1/can-merge", map[string]any{"repo": a.repo, "agent": a.name, "pr": a.pr}, &ans)
	if ok {
		s.noteStop(a.repo, ans)
	}
	return ans, ok
}

func (s *runState) failRun(a *agent) {
	s.mu.Lock()
	s.failed++
	s.mu.Unlock()
}

func (s *runState) release(ctx context.Context, a *agent) {
	if a.lease == "" {
		return
	}
	s.callAPI(ctx, a, "/api/v1/release", map[string]any{"lease_id": a.lease}, nil)
	a.lease = ""
}

// callAPI calls Mergepace's agent API with the agent's key.
func (s *runState) callAPI(ctx context.Context, a *agent, path string, body, out any) bool {
	s.waitReads()
	s.apiCalls.Add(1)
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.copyFor(a.id).api.URL+path, bytes.NewReader(b))
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Content-Type", "application/json")
	began := time.Now()
	resp, err := s.http.Do(req)
	if err != nil {
		s.noteErr("mergepace " + path + ": " + short(err.Error()))
		return false
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	s.noteCall(a.repo, path, time.Since(began), resp.StatusCode)
	if resp.StatusCode/100 != 2 && resp.StatusCode != http.StatusConflict {
		var e struct {
			Error string `json:"error"`
		}
		json.Unmarshal(raw, &e)
		s.noteErr(fmt.Sprintf("mergepace %s: %d %s", path, resp.StatusCode, heldCause(e.Error)))
		return false
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			s.noteErr("mergepace " + path + ": " + short(err.Error()))
			return false
		}
	}
	return true
}

// callHost calls the fake code host with the agents' own token.
func (s *runState) callHost(ctx context.Context, method, repo, sub string, body, out any) bool {
	// A background refresh the last call started finishes first, so it
	// reads the host as it was, not as this call leaves it (#2339).
	s.waitReads()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.host.URL()+"/repos/"+repo+"/"+sub, rd)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "token "+agentToken)
	resp, err := s.host.Client().Do(req)
	if err != nil {
		s.noteErr("code host: " + short(err.Error()))
		return false
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		s.noteErr(fmt.Sprintf("code host %s %s: %d", method, shape(sub), resp.StatusCode))
		return false
	}
	if out != nil {
		return json.Unmarshal(raw, out) == nil
	}
	return true
}

func (s *runState) noteErr(what string) {
	s.mu.Lock()
	s.apiErrs[what]++
	s.mu.Unlock()
}

// sortedKeys lists m's keys, largest count first.
func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if m[keys[i]] != m[keys[j]] {
			return m[keys[i]] > m[keys[j]]
		}
		return keys[i] < keys[j]
	})
	return keys
}

// waiter is a simulated waiting worker of one organization (Config.OrgWaits):
// it only opens waits, to count the waiting slots cap, and is given no work.
// Its key also serves a repository of its own (probe), which no other key
// serves, so the server's waiting workers tell when its wait is open.
type waiter struct {
	org, repo, probe, token string
}

// makeWaiters makes the waiting workers' keys: Config.OrgWaits of them for
// each organization, on its first repository.
func (s *runState) makeWaiters() error {
	now := s.clock.now()
	for o, n := range s.cfg.OrgWaits {
		org := fmt.Sprintf("org%d", o+1)
		repo := org + "/repo1"
		for i := range n {
			probe := fmt.Sprintf("%s/wait%d", org, i+1)
			tok, c, err := s.signer.MakeWorker([]string{repo, probe}, "builder", "", 0, now)
			if err == nil {
				err = s.app.Issued.Add(c, now)
			}
			if err != nil {
				return err
			}
			s.waiters = append(s.waiters, waiter{org: org, repo: repo, probe: probe, token: tok})
		}
	}
	return nil
}

// settleWithin bounds how long (wall-clock) the simulator waits for the
// server to answer or open one wait, or to close it: a safety net only, a
// healthy server takes well under a millisecond.
const settleWithin = time.Minute

// noteSlow records that a wait didn't settle in settleWithin (a machine too
// busy to run the server's goroutines). Run then fails with an error, since a
// report that counted it as one more error would differ from the same
// seed's other runs only by how loaded the machine was.
func (s *runState) noteSlow(what string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.slow == "" {
		s.slow = "mergepace wait: " + what + ". The machine may be too busy: run the simulation again."
	}
}

// waitAll is one round of waits: each waiting worker's wait is opened in
// turn, in a fixed order, and kept open until the server has answered it
// (refused) or holds it open, so each holds its slot while the next asks
// for one. Then the round ends them all. The scenario's rounds, not the
// server's wall-clock timer, decide how long a wait lasts, so the same seed
// gives the same refusals.
func (s *runState) waitAll(ctx context.Context) {
	if len(s.waiters) == 0 {
		return
	}
	round, end := context.WithCancel(ctx)
	defer end()
	answers := make([]chan waitAnswer, len(s.waiters))
	var open []int // the waiters whose waits the server holds open
	for i, w := range s.waiters {
		got := make(chan waitAnswer, 1)
		answers[i] = got
		go func() {
			st, err := s.openWait(round, w)
			got <- waitAnswer{st, err}
		}()
		switch a, ok := s.settle(got, w.probe, true); {
		case !ok:
			s.noteSlow("neither answered nor open in time")
			open = append(open, i)
		case a == nil:
			open = append(open, i)
		case a.err != nil:
			s.noteErr("mergepace wait: " + short(a.err.Error()))
		default:
			s.noteWait(w.org, a.status)
		}
	}
	end()
	for _, i := range open {
		s.noteEnded(s.waiters[i].org, <-answers[i], ctx.Err())
		// The server closes it once it sees the round ended: wait for that,
		// so the key's next wait isn't taken for a second one.
		if _, ok := s.settle(nil, s.waiters[i].probe, false); !ok {
			s.noteSlow("still open after the round ended")
		}
	}
}

// noteEnded records a wait that was open when its round ended, by its
// answer a: one the round's own end cut off was held for the round (200);
// one the server answered first counts as that answer (a refusal included);
// any other error is noted as one. parentErr is the error of the run's own
// context (the round's parent): when the run itself was stopped, a wait
// cut off by that isn't counted at all, neither held nor as an error.
func (s *runState) noteEnded(org string, a waitAnswer, parentErr error) {
	switch {
	case a.err != nil && parentErr != nil:
		return
	case errors.Is(a.err, context.Canceled):
		s.noteWait(org, http.StatusOK)
	case a.err != nil:
		s.noteErr("mergepace wait: " + short(a.err.Error()))
	default:
		s.noteWait(org, a.status)
	}
}

// waitAnswer is the answer to one wait: its status, or the call's error.
type waitAnswer struct {
	status int
	err    error
}

// settle waits until the wait of the waiter serving probe is answered (got,
// when not nil: its answer) or the server's waiting workers show it open
// (true) or closed (false); ok is false when neither came in settleWithin.
func (s *runState) settle(got <-chan waitAnswer, probe string, open bool) (a *waitAnswer, ok bool) {
	deadline := time.Now().Add(settleWithin)
	for spins := 0; ; spins++ {
		if got != nil {
			select {
			case r := <-got:
				return &r, true
			default:
			}
		}
		if s.waitKind.Available(probe, launcher.RoleBuilder, "standard") == open {
			return nil, true
		}
		if time.Now().After(deadline) {
			return nil, false
		}
		if spins < 100 {
			runtime.Gosched()
		} else {
			time.Sleep(50 * time.Microsecond) // let the server's goroutines run, not a wait for time
		}
	}
}

// openWait opens one wait and gives its answer's status; a wait the round
// ended gives the round's error.
func (s *runState) openWait(ctx context.Context, w waiter) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.api.URL+"/api/v1/work/wait", nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+w.token)
	resp, err := s.http.Do(req)
	if err != nil {
		return 0, err
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	return resp.StatusCode, nil
}

// noteWait records one wait for its organization.
func (s *runState) noteWait(org string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.orgs == nil {
		s.orgs = map[string]*orgStats{}
	}
	o := s.orgs[org]
	if o == nil {
		o = &orgStats{}
		s.orgs[org] = o
	}
	o.waits++
	if status == http.StatusTooManyRequests {
		o.waitsRefused++
	} else if status/100 != 2 && status != http.StatusConflict {
		s.apiErrs[fmt.Sprintf("mergepace wait: %d", status)]++
	}
}

// legacyMaker is the maker a claim with no holder matches for key, as
// store.DB.KeyClaimed reads it: 0 for the server-wide access key
// ("shared"), the account ID for a connector account ("account:<id>"),
// -1 (none) for any other key.
func legacyMaker(key string) int64 {
	if key == approvals.SharedToken {
		return 0
	}
	if rest, ok := strings.CutPrefix(key, "account:"); ok {
		if id, err := strconv.ParseInt(rest, 10, 64); err == nil && id > 0 {
			return id
		}
	}
	return -1
}

// simClaims reads the saved claims (events.ClaimReader) from the run's own
// event log, as the server reads them from the database.
type simClaims struct{ log *events.Log }

func (c simClaims) ClaimsActive(_ context.Context, repo string, from, to time.Time, keep func(events.Event) bool, limit, scan int) ([]events.Event, error) {
	all := events.ActiveClaims(c.log.Recent(repo, events.KeepPerRepo), from, to)
	if len(all) > scan {
		return nil, events.ErrTooManyClaims
	}
	var list []events.Event
	for _, e := range all {
		e.Paths = events.ClaimPaths(e.Paths.List())
		if keep == nil || keep(e) {
			list = append(list, e)
		}
	}
	if len(list) > limit {
		list = list[:limit]
	}
	return list, nil
}

// simTime is a log handler that stamps every record with the simulated
// time instead of the wall-clock time.
type simTime struct {
	slog.Handler
	now func() time.Time
}

func (h simTime) Handle(ctx context.Context, r slog.Record) error {
	r.Time = h.now()
	return h.Handler.Handle(ctx, r)
}

func (h simTime) WithAttrs(a []slog.Attr) slog.Handler { return simTime{h.Handler.WithAttrs(a), h.now} }
func (h simTime) WithGroup(n string) slog.Handler      { return simTime{h.Handler.WithGroup(n), h.now} }

// dbState is what the simulator keeps for the server copies the way the
// database keeps it for the real ones: what outlives a restart and what
// every copy sees. It is the event log (claims among them), the claims, the
// access keys made and the approvals. Everything else a copy knows (the
// router's views, the merge decisions and the queue of checks, the code
// host's budget, the dispatcher's holds) lives in the copy alone, so a
// restart or a second copy starts without it.
type dbState struct {
	events    *events.Log
	issued    *agenttoken.Registry
	approvals *approvals.Store
	seen      *agents.Book
	leases    *lease.Store
	sweep     *memSweepFacts // the merge rules check's saved facts (Config.Checks)
	posted    *memPosted
	// quarantine is the flaky tests' list and failed-test facts
	// (Config.FlakyMain), and issues the server's issue writer on the host.
	quarantine *memQuarantine
	issues     *simIssues
	// cards is each repository's saved Today cards (#4704).
	cards *web.MemoryLiveCards
}

// serverCopy is one running server and its address.
type serverCopy struct {
	app  *web.Server
	gh   *github.Client
	api  *httptest.Server
	disp *dispatch.Runner // only the first copy's, the leader's, runs
	// checks is true when the copy has a check loop to run (Config.Checks);
	// started when it has run its reconcile at start.
	checks, started bool
}

// startCopies starts Config.Copies servers on the shared database, and the
// leader's dispatcher.
func (s *runState) startCopies() error {
	s.copies = nil
	for range s.cfg.Copies {
		c, err := s.startCopy()
		if err != nil {
			return err
		}
		s.copies = append(s.copies, c)
	}
	lead := s.copies[0]
	s.app, s.api, s.disp, s.signer = lead.app, lead.api, lead.disp, lead.app.Tokens
	return nil
}

// startCopy wires one server copy to the host and the shared database.
func (s *runState) startCopy() (*serverCopy, error) {
	app, gh, err := newServer(s.host, s.clock, s.ccfg, s.log, s.key)
	if err != nil {
		return nil, err
	}
	if s.cfg.Checks {
		// The App makes the server run the merge rules check loop and, at
		// start, the reconcile. A check waits one tick of the run's clock
		// after its event, not the real five seconds.
		if app.App, err = s.newApp(); err != nil {
			return nil, err
		}
		app.App.Limits = gh
		app.WebhookSecret = hookSecret
		app.KeepSweepFacts(s.db.sweep)
		app.KeepPostedChecks(func() web.PostedCheckStore { return s.db.posted })
		app.CheckDelay = time.Nanosecond // NoStartupChecks stays: window runs the reconcile
	}
	if s.cfg.FlakyMain.Tests > 0 {
		// The server keeps the quarantine list in its database, finds and
		// writes flaky issues on the code host, and reads the repository's
		// own settings file, which turns flaky issues on.
		app.Router.Quarantine, app.Router.FlakyIssues = s.db.quarantine, s.db.issues
		app.StatusIssues, app.RepoFiles = s.db.issues, simRepoFiles{h: s.host}
	}
	app.Events, app.Issued, app.Approvals, app.SeenAgents = s.db.events, s.db.issued, s.db.approvals, s.db.seen
	app.KeepLiveCards(s.db.cards)
	app.Router.Events, app.Router.Leases = s.db.events, s.db.leases
	// This copy's own record of who has write access, on the run's clock: the
	// shared one outlives the run and is timed on the wall clock, and the
	// host's address repeats from one run to the next, so a later run could
	// find an earlier run's answer and skip a counted call (#4598).
	app.Router.TaskSources = []route.TaskSource{route.GitHubIssues{Writers: &route.WriterCache{Now: s.clock.now}}}
	s.db.leases.OnEvent = app.ClaimEvent
	app.Router.HeadStarts = s.store.HeadStarts
	if s.cfg.PlannerDaily > 0 {
		app.Launch.Store = plannerStore{m: s.store}
	}
	if s.cfg.UpToDate {
		// The merges so far are the numbers the ceiling is worked out from.
		app.Router.MergedPulls = func(_ context.Context, repo string, _, _ time.Time) ([]stats.Pull, error) {
			return s.host.mergedRows(repo), nil
		}
	}
	// The waits of a round end when the round says so (waitAll), not on
	// the server's wall-clock timer: its longest wait is only a safety net.
	app.WaitLength = time.Minute
	app.AgentClaimed = func(_ context.Context, repo, agent string) (bool, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.claimers[strings.ToLower(repo)+" "+strings.ToLower(agent)], nil
	}
	// As store.DB.KeyClaimed: the claims of the key, connector account
	// ("account:<id>") or server-wide key ("shared") as holder, and claims
	// with no holder (saved before #1633) by maker: an account's by its ID,
	// the server-wide key's with none.
	app.KeyClaimed = func(_ context.Context, repo, nonce string) (bool, error) {
		if strings.TrimSpace(nonce) == "" {
			return false, nil
		}
		s.mu.Lock()
		claimed := s.keyClaim[strings.ToLower(repo)+" "+nonce]
		s.mu.Unlock()
		if claimed {
			return true, nil
		}
		legacy := legacyMaker(nonce)
		for _, e := range s.db.events.Recent(repo, events.KeepPerRepo) {
			if e.Kind != events.ClaimGranted {
				continue
			}
			if (e.Holder != "" && e.Holder == nonce) || (e.Holder == "" && legacy >= 0 && e.MakerID == legacy) {
				return true, nil
			}
		}
		return false, nil
	}
	// The saved claims (#1634) are the run's own events: it has no
	// database, and its log holds the claims it needs.
	app.Events.UseClaims(simClaims{app.Events})
	c := &serverCopy{app: app, gh: gh, api: httptest.NewServer(app.Handler())}
	c.disp = &dispatch.Runner{RepoFacts: app.RepoFacts, NoteFixWaits: app.Router.NoteFixersReady, Store: s.store, Kinds: simKind{sim: s}, Sealer: noSealer{},
		Now: s.clock.now, Log: s.log, Events: app.Events, LastSeen: app.StartLastSeen,
		// Seeded start IDs, so start IDs, agent names and branch names
		// repeat with the seed, not only the report (#2370).
		NewStartID: seededStartIDs(s.cfg.Seed + 3),
		// Both code host holds, as the server wires them: Mergepace's own
		// budget at the installation, and launchers whose runs hit the
		// limit (#573).
		CodeHostLow: func(repo string) (time.Time, bool) {
			owner, name, _ := strings.Cut(repo, "/")
			return gh.NewWorkHeldUntil(owner, name)
		},
		CodeHostLimits: s.store.CodeHostLimits}
	c.checks = s.cfg.Checks
	return c, nil
}

// settleChecks runs every copy's merge rules check loop until it has
// nothing left to do on the run's clock, then stops it: a step's checks are
// made before the next step begins, and nothing reads the code host while
// the agents move. The loop's own timers (the sweep, the brake and CI wait
// looks) start again from the run's time with each window, so only the
// checks events queue and, in a copy's first window, its reconcile at start
// run (docs/simulator.md says so).
func (s *runState) settleChecks(ctx context.Context) error {
	for _, c := range s.copies {
		if !c.checks {
			continue
		}
		if err := s.window(ctx, c); err != nil {
			return err
		}
	}
	return nil
}

// window is one run of c's check loop (see settleChecks).
func (s *runState) window(ctx context.Context, c *serverCopy) error {
	ctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.app.StartChecks(ctx)
	}()
	defer func() {
		stop()
		<-done
	}()
	// The loop is looping once SettleChecks doesn't return at once; the
	// reconcile reads the loop's context, so it waits for the loop.
	c.app.WaitChecksLoop(ctx)
	if !c.started {
		c.started = true
		c.app.ReconcileAtStart(ctx)
	}
	return c.app.SettleChecks(ctx)
}

// stopCopies stops every running copy.
func (s *runState) stopCopies() {
	for _, c := range s.copies {
		c.api.Close()
	}
}

// restartServer stops every copy and starts them again, between two rounds:
// what a copy kept in memory is gone, what the database keeps stays. The
// dispatcher starts again too, with its saved starts and no memory of its
// own (its start IDs go on from where they were, as saved IDs can't repeat).
func (s *runState) restartServer() error {
	if s.cfg.beforeRestart != nil {
		s.cfg.beforeRestart(s)
	}
	s.waitReads()
	for _, c := range s.copies {
		if c.checks {
			// What a server saves as it shuts down (the sweep's facts).
			c.app.SaveSweepFacts(context.Background())
		}
	}
	s.stopCopies()
	s.host.takeEvents() // sent while it was down
	s.down = s.cfg.Checks
	s.store.dropLocks() // the stopped copy's database connections end with it
	s.restart = true
	s.mu.Lock()
	s.mergesAtRestart = s.merges
	s.mu.Unlock()
	s.postsAtRestart = s.host.checkPostCount()
	// New start IDs: the saved ones stay taken. Only the dispatcher's start
	// IDs read the seed from here on; s.rng is already made, so the run's
	// other random choices stay on the original seed.
	s.cfg.Seed++
	if err := s.startCopies(); err != nil {
		return err
	}
	if s.cfg.afterRestart != nil {
		s.cfg.afterRestart(s)
	}
	return nil
}

// waitReads lets every copy's background reads finish (#2339).
func (s *runState) waitReads() {
	for _, c := range s.copies {
		// The cards' reads go first: one starts router reads, and a
		// router read added while Router.WaitReads waits is a WaitGroup
		// race. Once they ended nothing starts a router read until the
		// next step (a late one is waited for by the last call).
		c.app.WaitLiveReads()
		c.app.Router.WaitReads()
		c.app.WaitLiveReads()
	}
}

// copyFor is the copy an agent's calls go to: each agent keeps to one, the
// agents spread over the copies.
func (s *runState) copyFor(agentID string) *serverCopy {
	h := fnv.New32a()
	h.Write([]byte(agentID))
	return s.copies[int(h.Sum32()%uint32(len(s.copies)))]
}

// mintKey makes an agent's access key. On a server with a GitHub App only a
// key made by a signed-in account can approve (a key with no account is the
// server-wide one, which never counts there, #423), so with Config.Checks
// the keys are the team's account's.
func (s *runState) mintKey(repo string, now time.Time) (string, agenttoken.Claims, error) {
	if s.cfg.Checks {
		return s.signer.MakeBy(repo, "sim-team", accountID("sim-team"), now)
	}
	return s.signer.Make(repo, "", now)
}
