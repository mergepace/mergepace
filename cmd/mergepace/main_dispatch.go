package main

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/tierread"
	"github.com/mergepace/mergepace/internal/web"
)

// noDispatcher is logged once when Mergepace can't start agents.
const noDispatcher = "Mergepace won't start agents: set DATABASE_URL and MERGEPACE_TOKEN_KEY."

// launcherReposEvery is how often the list of repositories with launchers
// is read again; a launcher added, resumed or tested adds its repository
// at once.
const launcherReposEvery = 5 * time.Minute

// launcherReposTimeout bounds one read of that list.
const launcherReposTimeout = 5 * time.Second

// dispatchDB is what the dispatcher needs from the database: the runner's
// store and the list of repositories with launchers.
type dispatchDB interface {
	dispatch.Store
	LauncherRepos(ctx context.Context) ([]string, error)
}

// dispatchStopWait is how long shutdown waits for the dispatcher (with the
// other steps it fits Cloud Run's 10 s kill timeout).
var dispatchStopWait = 2 * time.Second

// waitDispatcher waits for the dispatcher to stop, at most dispatchStopWait;
// then it logs one line and shutdown goes on.
func waitDispatcher(done <-chan struct{}, log *slog.Logger) {
	select {
	case <-done:
	case <-time.After(dispatchStopWait):
		log.Warn("shutdown: the dispatcher didn't stop in time; going on without it", "waited", dispatchStopWait.String())
	}
}

// launcherReposRetry is how soon the repositories read is tried again while
// no read has worked yet (the database not connected at start).
const launcherReposRetry = 5 * time.Second

// dispatchKicker runs the dispatcher (dispatch.Runner) and decides which
// kicks reach it: only repositories with launchers, from a list kept in
// memory, so a kick for any other repository costs nothing. A nil
// *dispatchKicker does nothing.
type dispatchKicker struct {
	runner *dispatch.Runner
	db     dispatchDB
	log    *slog.Logger
	now    func() time.Time

	mu    sync.Mutex
	repos map[string]string // lower-case name → name
	// owners are the organizations (lower-case logins) with launchers at
	// their level or their projects' (#220), read with repos: each of
	// their repositories may be served by one, so its kicks run it too.
	owners map[string]bool
	read   time.Time // when repos was last read; zero: never
	tried  time.Time // when a read was last started
	retry  bool      // a retry read is under way
	// added is what Changed added while a read was under way, kept when
	// that read's answer replaces repos.
	added map[string]string
	// loading counts the reads under way: added is kept until the last
	// of them has applied its answer, so no stale answer drops a repository
	// Changed added while it was read.
	loading int
	// planRepos is every installed repository, for the backstop to note
	// its agent plan; read again every launcherReposEvery. The loop spreads
	// them over the minute like the others.
	planRepos func(ctx context.Context) ([]string, error)
	planList  []string
	planRead  time.Time // when planList was last read well; zero: never
	planBusy  bool      // a read of planList is under way
}

// newDispatcher builds the dispatcher over db. Without a database (db nil)
// or MERGEPACE_TOKEN_KEY (no sealer to open launcher secrets), it logs
// noDispatcher once and returns nil.
func newDispatcher(app *web.Server, db dispatchDB, log *slog.Logger) *dispatchKicker {
	if db == nil || app.Launch.Sealer == nil {
		log.Info(noDispatcher)
		return nil
	}
	var kinds dispatch.Kinds = packageKinds{}
	if app.Launch.Kinds != nil {
		kinds = app.Launch.Kinds
	}
	now := app.Now
	if now == nil {
		now = time.Now
	}
	k := &dispatchKicker{db: db, log: log, now: now, repos: map[string]string{}}
	k.runner = &dispatch.Runner{
		RepoFacts:    app.RepoFacts,
		NotePlan:     app.NotePlan,
		NoteFixWaits: app.Router.NoteFixersReady,
		Store:        checkingStore{Store: db, check: app.CheckLaunchers, added: app.StartAdded, saved: app.HoldStartTask, repoID: app.CurrentRepoID, leads: app.LeadsRepo, log: log},
		Kinds:        kinds,
		Sealer:       app.Launch.Sealer,
		Hold:         app.StartsHold, // the words and the code from one read
		LastSeen:     app.StartLastSeen,
		Events:       app.Events,
		Log:          log,
		Now:          now,
	}
	if l, ok := db.(launcherDB); ok {
		// Usage budgets: the runner reads them fresh and records each
		// start in the reserving transaction (usage design, "The
		// dispatcher"). Settings that can't be read stop the repository's
		// starts.
		k.runner.Usage = dispatchUsage{l: l, added: app.StartAdded, saved: app.HoldStartTask}
		k.runner.UsageChain = app.DispatchUsageChain
	}
	if app.App != nil {
		k.planRepos = app.App.InstalledRepos
	}
	if app.GitHub != nil {
		// Mergepace's own budget at the code host: no new work while it is
		// low (#573). It reads only what earlier answers said.
		gh := app.GitHub
		k.runner.CodeHostLow = func(repo string) (time.Time, bool) {
			owner, name, ok := strings.Cut(repo, "/")
			if !ok {
				return time.Time{}, false
			}
			return gh.NewWorkHeldUntil(owner, name)
		}
	}
	if l, ok := db.(holdKeeper); ok {
		// When each hold started, saved so it counts from its first start
		// across restarts and server copies (#1457).
		k.runner.KeepHolds = l.KeepHolds
	}
	if m, ok := db.(orgMergeReader); ok {
		// The monthly merge cap per organization on a shared server
		// (#90): the server file's caps, the saved counts and graces, and
		// the plan provider's saved plans when the host named one (#91).
		// app.Plans is set after the dispatcher is made, so it is read at
		// each ask.
		plan := func(ctx context.Context, org string) (plans.Plan, bool, error) {
			if app.Plans.Provider == nil || app.Plans.Store == nil {
				return plans.Plan{}, false, nil
			}
			return app.Plans.Store.PlanOf(ctx, org)
		}
		k.runner.OrgCap = dispatch.OrgCapOf(store.OrgLimits, m.OrgMonthMerges, m.GraceStart, plan)
		app.OrgCapState = func(ctx context.Context, org string, now time.Time) orglimits.CapState {
			return store.OrgLimits().StateOf(ctx, org, now, m.OrgMonthMerges, m.GraceStart, plan)
		}
	}
	if l, ok := db.(codeHostLimitReader); ok {
		// Run passes the start of the window it reads the recent starts
		// for, so both cover the same starts.
		k.runner.CodeHostLimits = l.CodeHostLimits
	}
	// The agents' own writes, counted per account from webhooks: the
	// launchers whose starts called in as an account near GitHub's
	// secondary limits on content creation wait (#573).
	k.runner.AccountWritesHeld = app.AccountWritesHeld
	if cs, ok := db.(dispatch.CreditStore); ok {
		// Accounts out of credits hold their launchers until a try's run
		// calls in (#1468).
		k.runner.Credits = cs
	}
	if app.Router != nil {
		// A fix builder refused its claim for files an open pull request
		// holds is started again once that pull request merges or closes
		// (#3481): the open pull requests come from the snapshot the facts
		// were read from.
		rt := app.Router
		rt.HeldReasons = k.runner.Held // pull requests held for a person take no open-limit slot (#6578)
		k.runner.OpenPRs = func(ctx context.Context, repo string) (map[int]bool, error) {
			pulls, err := rt.OpenPulls(ctx, repo)
			if err != nil {
				return nil, err
			}
			open := make(map[int]bool, len(pulls))
			for _, p := range pulls {
				open[p.Number] = true
			}
			return open, nil
		}
	}
	// A launcher whose reviewer runs sign in as the builders' account
	// starts no reviewer: their approvals can't count (#1901).
	k.runner.ReviewersCantApprove = app.ReviewersCantApprove
	// A launcher starts nothing once the person who added it loses write
	// access to the repository (#5313), or its agent is turned off on this
	// server (#1721).
	k.runner.AddersGone = web.LaunchersStopped(app)
	k.runner.ComputerNames = web.ComputerNames(app)
	// A broken launcher gets a Test start on its own now and then (#2448).
	k.runner.TryBroken = app.TryBrokenLaunchers
	app.Launch.Kick = k.Changed                         // a launcher added, resumed or tested
	app.Launch.KickIfLaunchers = k.Delivery             // webhook deliveries
	app.Launch.Delivered = k.Noted                      // every webhook delivery, of any kind
	app.Launch.Visited = k.Visited                      // a page visit: starts a stopped repository again
	app.StartSetup = k.runner.StartSetup                // Setup's button: one setup run
	app.Launch.Held = k.runner.Held                     // repo_status's "held"
	app.Launch.StartKindFiles = k.runner.StartKindFiles // "Ask one of your agents which files"
	return k
}

// codeHostLimitReader is a dispatchDB that also reads which starts' runs
// reported the code host's API limit (store.DB.CodeHostLimits); with one,
// their launchers wait for the reset.
type codeHostLimitReader interface {
	CodeHostLimits(ctx context.Context, repo string, since time.Time) (map[string]time.Time, error)
}

// holdKeeper is a dispatchDB that also saves when each hold started
// (store.DB.KeepHolds).
type holdKeeper interface {
	KeepHolds(ctx context.Context, repo string, reasons []string, now time.Time) (map[string]time.Time, error)
}

// launcherDB must stay a holdKeeper: newDispatcher finds it by a type
// assertion, so a changed signature would forget each hold's start at every
// restart silently.
var _ holdKeeper = launcherDB{}

// KeepHolds saves when each hold started (store.DB.KeepHolds); without a
// database it returns web.ErrNoDatabase, and the dispatcher counts from its
// own memory.
func (l launcherDB) KeepHolds(ctx context.Context, repo string, reasons []string, now time.Time) (map[string]time.Time, error) {
	db, err := l.db()
	if err != nil {
		return nil, err
	}
	return db.KeepHolds(ctx, repo, reasons, now)
}

// launcherDB must stay a codeHostLimitReader: newDispatcher finds it by a
// type assertion, so a changed signature would turn the hold off silently.
var _ codeHostLimitReader = launcherDB{}

// CodeHostLimits reads the stored code_host_limit reports
// (store.DB.CodeHostLimits); without a database it returns
// web.ErrNoDatabase, which stops the dispatcher's run (fail closed).
func (l launcherDB) CodeHostLimits(ctx context.Context, repo string, since time.Time) (map[string]time.Time, error) {
	db, err := l.db()
	if err != nil {
		return nil, err
	}
	return db.CodeHostLimits(ctx, repo, since)
}

// orgMergeReader reads an organization's merged agent pull requests in a
// month, as saved (#90).
type orgMergeReader interface {
	OrgMonthMerges(ctx context.Context, org string, month time.Time) (int, error)
	GraceStart(ctx context.Context, org string, month, now time.Time) (time.Time, error)
}

// launcherDB feeds the monthly merge cap; the check keeps newDispatcher's
// type assertion matching, so a changed signature can't turn the cap off.
var _ orgMergeReader = launcherDB{}

// OrgMonthMerges is the saved count of org's merged agent pull requests in
// month (store.DB.OrgMonthMerges).
func (l launcherDB) OrgMonthMerges(ctx context.Context, org string, month time.Time) (int, error) {
	db, err := l.db()
	if err != nil {
		return 0, err
	}
	return db.OrgMonthMerges(ctx, org, month)
}

// GraceStart is when org's grace began this month, starting it at now.
func (l launcherDB) GraceStart(ctx context.Context, org string, month, now time.Time) (time.Time, error) {
	return onDB(l.db, func(db *store.DB) (time.Time, error) { return db.GraceStart(ctx, org, month, now) })
}

// launcherDB must stay a web.CodeHostKeys: the waiting workers find it by
// a type assertion, so a changed signature would turn the per-key hold off
// silently.
var _ web.CodeHostKeys = launcherDB{}

// CodeHostLimitedKeys reads the worker keys whose runs reported the code
// host's API limit (store.DB.CodeHostLimitedKeys), for the waiting
// workers' per-key hold (#573).
func (l launcherDB) CodeHostLimitedKeys(ctx context.Context, since time.Time) (map[string]time.Time, error) {
	db, err := l.db()
	if err != nil {
		return nil, err
	}
	return db.CodeHostLimitedKeys(ctx, since)
}

// launcherDB must stay a web.FastEndKeys, for the same reason: the hold for
// agents that end as soon as they start (#6509).
var _ web.FastEndKeys = launcherDB{}

// FastEndedWorkerKeys reads the worker keys whose last two runs ended at
// once (store.DB.FastEndedWorkerKeys).
func (l launcherDB) FastEndedWorkerKeys(ctx context.Context, since time.Time) (map[string]time.Time, error) {
	return viaDB(l, func(db *store.DB) (map[string]time.Time, error) {
		return db.FastEndedWorkerKeys(ctx, since)
	})
}

// viaDB runs read on the database, or returns web.ErrNoDatabase (fail
// closed) while there is none. New launcherDB reads use it instead of
// repeating the check.
func viaDB[T any](l launcherDB, read func(*store.DB) (T, error)) (T, error) {
	return onDB(l.db, read)
}

// onDB runs read on the database get returns, or returns get's error (fail
// closed) while there is none.
func onDB[T any](get func() (*store.DB, error), read func(*store.DB) (T, error)) (T, error) {
	db, err := get()
	if err != nil {
		var zero T
		return zero, err
	}
	return read(db)
}

// launcherDB must stay a web.AccountKeys, for the same reason: the waiting
// workers' hold for accounts near GitHub's limits on new content.
var _ web.AccountKeys = launcherDB{}

// KeysCalledInAs reads the worker keys whose starts called in as one of
// logins (store.DB.KeysCalledInAs), for the waiting workers' hold for
// accounts near GitHub's secondary limits on content creation (#573).
func (l launcherDB) KeysCalledInAs(ctx context.Context, logins []string, since time.Time) (map[string][]string, error) {
	db, err := l.db()
	if err != nil {
		return nil, err
	}
	return db.KeysCalledInAs(ctx, logins, since)
}

// claimEvents is the claims' OnEvent: each claim taken or ended goes to the
// event log (web.Server.ClaimEvent), then its repository is kicked if it has
// launchers. disp is read on each event, since the dispatcher is built after
// the claims; while it returns nil, nothing is kicked.
func claimEvents(app *web.Server, disp func() *dispatchKicker) func(kind string, l lease.Lease) {
	return func(kind string, l lease.Lease) {
		app.ClaimEvent(kind, l)
		disp().Kick(l.Repo)
	}
}

// launcherSpecs are the specs of the registered launcher kinds that have
// one: their InstructionFiles are the vendor files "Repository files" knows.
func launcherSpecs() []integration.Spec {
	var out []integration.Spec
	for _, n := range launcher.Kinds() {
		if k, ok := launcher.KindFor(n); ok {
			if sp, ok := k.(interface{ Spec() integration.Spec }); ok {
				out = append(out, sp.Spec())
			}
		}
	}
	return out
}

// packageKinds is the launcher package's own registry, where adapters add
// themselves.
type packageKinds struct{}

func (packageKinds) KindFor(name string) (launcher.Kind, bool) { return launcher.KindFor(name) }

// start runs the dispatcher's loop until ctx ends. The channel closes once
// the loop and its runs have stopped (at once for a nil k).
func (k *dispatchKicker) start(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	if k == nil {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		// Its git host reads count as the dispatcher's (#573).
		k.runner.Loop(integration.WithCaller(ctx, "dispatcher"), k.Repos)
	}()
	return done
}

// Delivery is for the kicks a webhook delivery (or a check or review that
// came with one) causes: it notes that webhooks arrive for repo, which lets
// the backstop slow down, even for a repository with no launchers, then kicks
// it as Kick does.
func (k *dispatchKicker) Delivery(repo string) {
	if k == nil {
		return
	}
	k.runner.Delivered(repo)
	k.Kick(repo)
}

// Noted is for every webhook delivery about repo, of any kind: it notes
// that webhooks arrive for repo, which lets the backstop slow down, and
// runs nothing.
func (k *dispatchKicker) Noted(repo string) {
	if k == nil {
		return
	}
	k.runner.Delivered(repo)
}

// Visited is for a page visit to repo: a repository with launchers whose
// backstop stopped runs once and starts again; nothing else happens.
func (k *dispatchKicker) Visited(repo string) {
	if k == nil || !k.has(repo) {
		return
	}
	k.runner.Visited(repo)
}

// Kick asks for a run of repo when it has launchers.
func (k *dispatchKicker) Kick(repo string) {
	if k == nil {
		return
	}
	if !k.has(repo) {
		k.retryFirstRead(repo)
		return
	}
	k.runner.Kick(repo)
}

// retryFirstRead is for a kick that found no list yet because the first
// read didn't work (the database wasn't connected at start): the read is
// tried again, at most every launcherReposRetry and never more than one at a
// time, and repo is kicked if the list then has it. The kick itself isn't
// held up.
func (k *dispatchKicker) retryFirstRead(repo string) {
	k.mu.Lock()
	if !k.read.IsZero() || k.retry || (!k.tried.IsZero() && k.now().Sub(k.tried) < launcherReposRetry) {
		k.mu.Unlock()
		return
	}
	k.retry = true
	k.mu.Unlock()
	go func() {
		k.load(integration.WithCaller(context.Background(), "dispatcher"))
		k.mu.Lock()
		k.retry = false
		k.mu.Unlock()
		if k.has(repo) {
			k.runner.Kick(repo)
		}
	}()
}

// Changed is called when one of repo's launchers was added, resumed or
// tested: repo has launchers now, so it is added to the list and run.
func (k *dispatchKicker) Changed(repo string) {
	if k == nil {
		return
	}
	k.mu.Lock()
	k.repos[strings.ToLower(repo)] = repo
	if k.added != nil {
		k.added[strings.ToLower(repo)] = repo
	}
	k.mu.Unlock()
	k.runner.Kick(repo)
}

func (k *dispatchKicker) has(repo string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	_, ok := k.repos[strings.ToLower(repo)]
	if owner, _, cut := strings.Cut(strings.ToLower(repo), "/"); !ok && cut {
		ok = k.owners[owner]
	}
	return ok
}

// launcherOwnersReader is a dispatchDB that also lists the organizations
// with launchers at a level (store.DB.LauncherOwners).
type launcherOwnersReader interface {
	LauncherOwners(ctx context.Context) ([]string, error)
}

var _ launcherOwnersReader = launcherDB{}

// load reads the list of repositories with launchers and, when it worked,
// replaces the kept one (keeping what Changed added meanwhile).
func (k *dispatchKicker) load(ctx context.Context) {
	k.mu.Lock()
	k.tried = k.now()
	if k.loading == 0 || k.added == nil {
		k.added = map[string]string{}
	}
	k.loading++
	k.mu.Unlock()
	defer func() {
		k.mu.Lock()
		if k.loading--; k.loading == 0 {
			k.added = nil
		}
		k.mu.Unlock()
	}()
	rctx, cancel := context.WithTimeout(ctx, launcherReposTimeout)
	list, err := k.db.LauncherRepos(rctx)
	var owners []string
	if or, ok := k.db.(launcherOwnersReader); ok && err == nil {
		owners, err = or.LauncherOwners(rctx)
	}
	cancel()
	switch {
	case errors.Is(err, web.ErrNoDatabase):
		// Not connected yet: nothing to run until it is. Kick tries again
		// every launcherReposRetry until the first read works.
	case err != nil:
		if ctx.Err() == nil {
			k.log.Warn("dispatch: couldn't read the repositories with launchers; trying again in a minute", "err", err)
		}
	default:
		repos := make(map[string]string, len(list))
		for _, r := range list {
			repos[strings.ToLower(r)] = r
		}
		byOwner := make(map[string]bool, len(owners))
		for _, o := range owners {
			byOwner[strings.ToLower(o)] = true
		}
		k.mu.Lock()
		for key, r := range k.added {
			repos[key] = r
		}
		k.repos, k.owners, k.read = repos, byOwner, k.now()
		k.mu.Unlock()
	}
}

// Repos is the repositories with launchers, for the loop's once-a-minute
// backstop. The list is read again when it is older than
// launcherReposEvery; while it can't be read, the last one is kept and the
// read is tried again on the next call. The lock isn't held while reading,
// so a kick (from a claim event, with the claims locked) never waits for
// the database.
func (k *dispatchKicker) Repos(ctx context.Context) []string {
	k.mu.Lock()
	fresh := !k.read.IsZero() && k.now().Sub(k.read) < launcherReposEvery
	k.mu.Unlock()
	if !fresh {
		k.load(ctx)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	out := make([]string, 0, len(k.repos))
	for _, r := range k.repos {
		out = append(out, r)
	}
	// The other installed repositories have no launchers: their run only
	// notes the agent plan.
	for _, r := range k.installed(ctx) {
		if _, ok := k.repos[strings.ToLower(r)]; !ok {
			out = append(out, r)
		}
	}
	sort.Strings(out)
	return out
}

// installed is the installed repositories, read at most every
// launcherReposEvery after a good read; the last list is kept while a read
// fails, and a failed read is tried again on the next call (the backstop's,
// a minute later), one read at a time. Called with k.mu held, which it
// releases while reading.
func (k *dispatchKicker) installed(ctx context.Context) []string {
	if k.planRepos == nil {
		return nil
	}
	if !k.planBusy && (k.planRead.IsZero() || k.now().Sub(k.planRead) >= launcherReposEvery) {
		k.planBusy = true
		k.mu.Unlock()
		rctx, cancel := context.WithTimeout(ctx, launcherReposTimeout)
		list, err := k.planRepos(rctx)
		cancel()
		k.mu.Lock()
		k.planBusy = false
		if err != nil {
			if ctx.Err() == nil {
				k.log.Warn("dispatch: couldn't list the installed repositories; trying again in a minute", "err", err)
			}
		} else {
			k.planList, k.planRead = list, k.now()
		}
	}
	return k.planList
}

// checkingStore is the dispatcher's store that, after saving a start's
// result, checks that repository's launchers (web.Server.CheckLaunchers),
// so a repository whose only launcher never calls in gets it marked broken.
// After saving a new start it also tells added (web.Server.StartAdded), so
// the board shows the pending start at once, and saved
// (web.Server.HoldStartTask), so a builder start for new work has its task
// held for it (#5876).
//
// It is also the dispatcher's dispatch.LevelStore (#220): the launchers in
// force for a repository, its organization's and project's included, when
// its Store has them (launcherDB), else the repository's own.
type checkingStore struct {
	dispatch.Store
	check func(ctx context.Context, repo string) error
	added func(repo string)
	// saved gets each start saved (web.Server.HoldStartTask); nil: none.
	saved func(ctx context.Context, s launcher.Start)
	// repoID reads a repository's code host and ID (web.Server.CurrentRepoID,
	// kept a while): for a repository whose organization has something set
	// at a level, and for the dispatcher's check of launchers saved for a
	// replaced repository (RepoIDOf, #56); nil reads none (fail closed at
	// a level; no launcher counts as replaced).
	repoID func(ctx context.Context, repo string) (host, id string)
	// leads says whether this server copy leads repo (web.Server.LeadsRepo,
	// #3953): the dispatcher runs a repository only on its leader, with
	// the rest of its decisions. nil: every repository (tests).
	leads func(ctx context.Context, repo string) bool
	log   *slog.Logger
}

// TryLockRepo takes repo's dispatcher lock (dispatch.Store) only on the
// server copy that leads repo; elsewhere it is held by another run. The
// lock it gives asks again on each later run that reuses it (leaderLock),
// so a kept lock never outlives the lead.
func (c checkingStore) TryLockRepo(ctx context.Context, repo string) (dispatch.RepoLock, bool, error) {
	if c.leads != nil && !c.leads(ctx, repo) {
		return nil, false, nil
	}
	lock, ok, err := c.Store.TryLockRepo(ctx, repo)
	if err != nil || !ok || c.leads == nil {
		return lock, ok, err
	}
	return leaderLock{RepoLock: lock, repo: repo, leads: c.leads}, true, nil
}

// leaderLock is a dispatcher lock held only while this copy leads its
// repository (#3953). The dispatcher keeps its lock between runs and asks
// Alive before reusing it: each such run asks leads again, which also
// counts as work for the lead, so the lead isn't let go of while the
// dispatcher still runs the repository here. Once another copy leads it
// (or who leads can't be told: fail closed), Alive says no, the kept lock
// is let go of and a fresh one is refused.
type leaderLock struct {
	dispatch.RepoLock
	repo  string
	leads func(ctx context.Context, repo string) bool
}

// Alive says whether this copy still leads the repository and, when the
// lock can ask the database, whether it still holds.
func (l leaderLock) Alive(ctx context.Context) bool {
	if !l.leads(ctx, l.repo) {
		return false
	}
	if a, ok := l.RepoLock.(interface{ Alive(context.Context) bool }); ok {
		return a.Alive(ctx)
	}
	return true
}

// levelLaunchers is a dispatchDB that knows the launchers at a level
// (launcherDB).
type levelLaunchers interface {
	LaunchersInForce(ctx context.Context, r store.LauncherRepo) ([]launcher.Launcher, error)
	SharedStarts(ctx context.Context, launcherIDs []string, since time.Time) ([]launcher.Start, error)
	SetSharedBroken(ctx context.Context, id, reason string) (bool, error)
}

var (
	_ levelLaunchers            = launcherDB{}
	_ dispatch.LevelStore       = checkingStore{}
	_ dispatch.RepoIDReader     = checkingStore{}
	_ dispatch.LauncherLocker   = checkingStore{}
	_ dispatch.SharedLimitStore = checkingStore{}
	_ dispatch.LauncherLocker   = launcherDB{}
	_ dispatch.SharedLimitStore = launcherDB{}
)

// LaunchersInForce is repo's launchers in force. It asks without the
// repository's IDs first: nothing is set at a level of most organizations,
// and then no code host read is needed. Only when the store needs them
// (store.ErrLauncherLevelsUnknown) are they read and it asks again.
//
// Each launcher nobody picked a size for gets the size read from its
// newest usage report (#21, tierread.Read), so a strong task goes to one
// read as strong and never to one read as lighter. When the sizes can't
// be read, those launchers count as standard (fail closed).
func (c checkingStore) LaunchersInForce(ctx context.Context, repo string) ([]launcher.Launcher, error) {
	ls, err := c.launchersInForce(ctx, repo)
	if err != nil {
		return ls, err
	}
	r, _ := c.Store.(tierread.Reader)
	read, rerr := tierread.Read(ctx, r, ls)
	if rerr != nil && c.log != nil {
		c.log.Warn("dispatch: couldn't read the connection sizes read from usage reports; those count as standard", "repo", repo, "err", rerr)
	}
	return read, nil
}

// launchersInForce is LaunchersInForce before the sizes read are applied.
func (c checkingStore) launchersInForce(ctx context.Context, repo string) ([]launcher.Launcher, error) {
	ll, ok := c.Store.(levelLaunchers)
	if !ok {
		return c.Store.RepoLaunchers(ctx, repo)
	}
	r := store.LauncherRepo{Name: repo}
	ls, err := ll.LaunchersInForce(ctx, r)
	if !errors.Is(err, store.ErrLauncherLevelsUnknown) || c.repoID == nil {
		return ls, err
	}
	r.Host, r.RepoID = c.repoID(ctx, repo)
	return ll.LaunchersInForce(ctx, r)
}

// launcherDB reads the sizes read from usage reports (#21) for the
// dispatcher and the pages.
var _ tierread.Reader = launcherDB{}

// TierWeek, TierSuggestionDismissed and DismissTierSuggestion are the
// database's, for Team's "Small tasks could run on a lighter model"
// (#21).
func (l launcherDB) TierWeek(ctx context.Context, repo string, since time.Time) (tierread.Week, error) {
	db, err := l.db()
	if err != nil {
		return tierread.Week{}, err
	}
	return db.TierWeek(ctx, repo, since)
}

func (l launcherDB) TierSuggestionDismissed(ctx context.Context, repo string) (time.Time, error) {
	db, err := l.db()
	if err != nil {
		return time.Time{}, err
	}
	return db.TierSuggestionDismissed(ctx, repo)
}

func (l launcherDB) DismissTierSuggestion(ctx context.Context, repo, by string, until time.Time) error {
	db, err := l.db()
	if err != nil {
		return err
	}
	return db.DismissTierSuggestion(ctx, repo, by, until)
}

// TiersRead is the database's (store.DB.TiersRead).
func (l launcherDB) TiersRead(ctx context.Context, ids []string) (map[string]string, error) {
	db, err := l.db()
	if err != nil {
		return nil, err
	}
	return db.TiersRead(ctx, ids)
}

// RepoIDOf is repo's current code host and ID (dispatch.RepoIDReader),
// both "" without a way to read them or while they can't be read.
func (c checkingStore) RepoIDOf(ctx context.Context, repo string) (host, id string) {
	if c.repoID == nil {
		return "", ""
	}
	return c.repoID(ctx, repo)
}

// SharedStarts is the recent starts, in every repository, of launchers at
// a level; none without a store that keeps them.
func (c checkingStore) SharedStarts(ctx context.Context, launcherIDs []string, since time.Time) ([]launcher.Start, error) {
	if ll, ok := c.Store.(levelLaunchers); ok {
		return ll.SharedStarts(ctx, launcherIDs, since)
	}
	return nil, nil
}

// SetSharedBroken saves a launcher at a level broken or working; nothing
// without a store that keeps them.
func (c checkingStore) SetSharedBroken(ctx context.Context, id, reason string) (bool, error) {
	if ll, ok := c.Store.(levelLaunchers); ok {
		return ll.SetSharedBroken(ctx, id, reason)
	}
	return false, nil
}

// WithLauncherLock runs fn holding a launcher's lock, shared by every
// repository and server copy; without a store that has it, fn runs
// as it is (one server copy, no database).
func (c checkingStore) WithLauncherLock(ctx context.Context, id string, fn func(ctx context.Context) error) error {
	if lk, ok := c.Store.(dispatch.LauncherLocker); ok {
		return lk.WithLauncherLock(ctx, id, fn)
	}
	return fn(ctx)
}

// SharedCodeHostLimits is until when each launcher at a level is held by
// the code host's limit, reported in any repository; none without a store
// that keeps them.
func (c checkingStore) SharedCodeHostLimits(ctx context.Context, launcherIDs []string, since time.Time) (map[string]time.Time, error) {
	if ls, ok := c.Store.(dispatch.SharedLimitStore); ok {
		return ls.SharedCodeHostLimits(ctx, launcherIDs, since)
	}
	return nil, nil
}

func (c checkingStore) AddStart(ctx context.Context, s launcher.Start) error {
	if err := c.Store.AddStart(ctx, s); err != nil {
		return err // nothing saved: nothing to show
	}
	if c.added != nil {
		c.added(s.Repo)
	}
	if c.saved != nil {
		c.saved(ctx, s)
	}
	return nil
}

func (c checkingStore) SetStartOutcome(ctx context.Context, repo, startID string, result launcher.Result, runID, detail string) (bool, error) {
	ok, err := c.Store.SetStartOutcome(ctx, repo, startID, result, runID, detail)
	if err != nil || !ok {
		return ok, err // nothing saved: nothing new to check
	}
	if err := c.check(ctx, repo); err != nil {
		c.log.Warn("dispatch: checking launchers", "repo", repo, "err", err)
	}
	return ok, nil
}
