package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/mergepace/mergepace/internal/deploy"
	"github.com/mergepace/mergepace/internal/interrupted"
	"hash/fnv"
	"log/slog"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/agentswitch"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/newdefaults"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// How often state is written to the database. Claims, access keys and
// approvals are written as they change; events within flushEvery; settings
// soon after a change, and every copy reads changed ones within 10
// seconds (#919). Only replays wait for saveEvery; shutdown always writes.
const (
	saveEvery  = 10 * time.Minute
	saveSoon   = 500 * time.Millisecond // after a change of settings or access keys
	flushEvery = 2 * time.Second        // events written, settings checked
	// settingsCheckEvery is how often a copy asks whether any copy changed
	// settings (store.DB.SettingsChanges). A change is written within
	// flushEvery, and the check runs on a flushEvery tick, so a change
	// made on another copy is used here within 2*flushEvery +
	// settingsCheckEvery: 10 seconds.
	settingsCheckEvery = 6 * time.Second
	pruneEvery         = time.Hour // old approvals deleted
	// rawCleanupEvery: how often raw history past retention.raw_days is
	// deleted (store.DB.CleanupRaw); the first run is up to an hour after
	// start, so copies don't all start it together.
	rawCleanupEvery = 24 * time.Hour
	// unreadableWarnEvery: how often a repository whose saved settings
	// can't be read here is warned about (warnUnreadable), at most
	// maxUnreadableWarned of them remembered.
	unreadableWarnEvery = 10 * time.Minute
	maxUnreadableWarned = 1000
	replaysKept         = 20    // per repository
	replaysLoaded       = 60    // brought back at start (the web app keeps 60)
	eventsLoaded        = 20000 // newest events brought back for pages (200 per repository)
	// longerLoaded bounds the events of the kinds kept longer brought back
	// at start, over all repositories. Each repository's are read up to
	// what the log keeps (events.KeepLongerMost and events.KeepCIHoldMost),
	// and the log keeps them by age (#840).
	longerLoaded = 50000
)

// repoLockStripes is how many locks repoLock spreads the repositories
// over: a fixed number, so memory stays bounded however many there are.
const repoLockStripes = 64

// heldBy names the pause holdUnreadable puts on a repository whose saved
// settings this copy can't read; it is shown as "Paused by …".
const heldBy = settings.HeldUnreadable

// waitingChange is a change of settings that waits on a row this copy
// can't read (persister.unreadableWait).
type waitingChange struct {
	changes int64 // the counter of changes when it was refused
	saved   bool
	st      settings.Settings
}

// keptLongerPerRepo is how many events of the kinds kept longer are read
// back per repository at start: as many as the log may keep (its newest
// events.KeepLongerPerRepo, and those younger than events.KeepLongerFor up
// to events.KeepLongerMost, the CI hold's for events.KeepCIHoldFor, and
// task_closed for events.KeepClosedFor), so the 3-hour rule, hand-outs, a
// CI hold and closed docs tasks survive a restart on a busy repository.
// Not just the newest events.KeepLongerPerRepo (#840). The CI hold's kinds
// and task_closed are each counted on their own (store.KeptLongerEvents),
// so busy hand-outs can't push them out.
const keptLongerPerRepo = events.KeepLongerMost + events.KeepCIHoldMost

// followingDB is a store.DB that reaches the database open() answers, or
// fails with notOpen while it answers nil (store.DB.Follow).
func followingDB(open func() *store.DB, notOpen error) *store.DB {
	db := &store.DB{}
	db.Follow(open, notOpen)
	return db
}

// conn holds the database once it is open (Load, Store) and, as a
// store.DB, answers every call of it: through the open database, or
// store.ErrNotOpen while there is none (the server sets that to
// web.ErrNoDatabase, see init). Its zero value is a database that isn't open.
type conn struct {
	store.DB
	ptr  atomic.Pointer[store.DB]
	once sync.Once
}

// Load is the open database, or nil.
func (c *conn) Load() *store.DB { return c.ptr.Load() }

// Store sets the open database.
func (c *conn) Store(db *store.DB) {
	c.ensure()
	c.ptr.Store(db)
}

// ensure makes the embedded DB follow Load. It runs before the first
// Store, and in useDatabase before the server answers, so a call on the
// DB never runs alongside it.
func (c *conn) ensure() { c.once.Do(func() { c.DB.Follow(c.ptr.Load, nil) }) }

func init() { store.ErrNotOpen = web.ErrNoDatabase }

// launcherDB saves and reads the runs' signs of life (#1861): without it,
// web's type assertion fails, no sign is kept and no run is called quiet.
var _ route.WorkerSigner = launcherDB{}

// persister keeps the database in step with what the server holds in
// memory. The server never waits for it: if the database is down, it logs
// and tries again next time.
type persister struct {
	url    string
	db     *store.DB // nil until connected
	leases *lease.Store
	prefs  *settings.Store // nil: none to keep
	app    *web.Server
	log    *slog.Logger
	now    func() time.Time
	// idHost and lookupID fill in the repository IDs of rows saved before
	// IDs were kept (fillIDs): the code host's name, and a read of a
	// repository's current ID there ("" and no error when it has none).
	// Unset: nothing is filled in.
	idHost   string
	lookupID func(ctx context.Context, repo string) (string, error)
	// lookedUp is called once fillIDs has looked every name up (see
	// fillIDs); unset: nothing waits for it.
	lookedUp func()
	// fillStartIn, when set, is fillIDs' wait before its first run
	// instead of a random one up to fillStartIn (tests).
	fillStartIn time.Duration

	mu     sync.Mutex
	loaded bool // claims moved to the database and saved state read; until then, never overwrite it
	// settingsMu: one write or read of every repository's settings at a
	// time (writeSettings, syncSettings). Taken after mu, never before it.
	// freshSettings doesn't take it: a change of settings (a pause) never
	// waits on a slow flush, only on the write of its own repository
	// (repoLock) or on syncSettings changing memory (no database call).
	settingsMu sync.Mutex
	// repoLocks: one write or read of a repository's row at a time
	// (repoLock), taken after settingsMu, never before it. syncSettings
	// takes them all, in index order, around its in-memory part only.
	repoLocks [repoLockStripes]sync.Mutex
	// verMu guards rowVers, unreadableWarned, unreadableWait, freshGen and
	// freshAt. Held only
	// around map reads and writes, never across a database call; taken
	// last.
	verMu sync.Mutex
	// rowVers: each repository's settings row version, as last read or
	// written (absent: no row), so a write based on an older copy is
	// refused (store.DB.PutSettings).
	rowVers map[string]int64
	// unreadableWarned: when warnUnreadable last warned for each
	// repository.
	unreadableWarned map[string]time.Time
	// unreadableWait: a change waiting on a row this copy can't read
	// (writeSettings), with the counter of changes then: it isn't tried
	// again until the counter moves or the change does. At most
	// maxUnreadableWarned.
	unreadableWait map[string]waitingChange
	// freshGen counts the rows freshSettings took into memory; freshAt
	// holds, for each repository, the count when it last did. A read of
	// every row (syncSettings) started before then is older than memory
	// for that repository, so it keeps memory's settings and version
	// rather than putting the older row back. Emptied by every such read;
	// at most one entry per repository.
	freshGen int64
	freshAt  map[string]int64
	// settingsSynced: every row was read once (syncSettings). Under
	// settingsMu.
	settingsSynced bool
	// settingsSeen: the counter of settings changes at the last read of
	// every row; settingsChecked: when it was last compared. Under mu.
	settingsSeen    int64
	settingsChecked time.Time
	pruned          time.Time // old approvals last deleted; under mu
	eventFails      int       // flushes in a row whose events were refused; under mu
	eventSplit      time.Time // the last search for a refused event; under mu
	prunedDropped   time.Time // old dropped repository marks last deleted; under mu
	prunedConnLog   time.Time // old connection log rows last deleted; under mu
	prunedAccess    time.Time // old saved access answers last deleted; under mu
	prunedInvites   time.Time // ended invites' addresses last cleared; under mu
	prunedComputers time.Time // worker computers a day old or of ended keys last deleted; under mu
	prunedAudit     time.Time // audit entries past store.AuditKeep last deleted; under mu
	prunedAppErrors time.Time // errors from apps past their keep times last deleted; under mu
	// tokensRead: the saved access keys were read. Until then access keys
	// are refused, so one cancelled before a restart can't work again.
	tokensRead bool
	kicks      chan struct{}
	// requests is requests mode (MERGEPACE_BACKGROUND=requests, #4895,
	// #4906): no timer saves anything. What a request changes is written
	// before its reply ends (kick, the events hook, Router.SaveWaiting);
	// what is too costly to write per change (replays, the raw history
	// cleanup) is a job on the due-work scheduler (registerDueJobs).
	requests bool
	// onSettingsChanged, when set (tests), is told of every repository
	// whose caches settingsChanged dropped.
	onSettingsChanged func(repo string)
	cleaning          atomic.Bool // cleanRaw is running
	isReady           atomic.Bool // loaded, readable without waiting for a save
	// conn: db, readable without waiting for a save; and, embedded, a
	// store.DB that reaches it, so the adapters below embed the persister
	// and need no method that only forwards a call.
	conn
	serving time.Time // when the server started answering; zero before
	// levels is the switch from repo_settings to levels (#207; levelsOn).
	levels levelsSwitch
	// rechecker does the rechecks after a settings change on this copy
	// (main sets it; nil until then).
	rechecker atomic.Pointer[levels.Rechecker]
	// steps times each step of the start (startSteps).
	steps startSteps
	// refs reads the references the levels list (main sets it; nil: a
	// save of references still saves them, and nothing reads them).
	refs *referenceReader
}

// slowStep is how long a start step may take before it is logged.
const slowStep = 5 * time.Second

// startSteps times the steps of the start, so a slow one is named in the
// log and in /readyz's 503 (#3894). Names carry no repository or secret.
type startSteps struct {
	mu      sync.Mutex
	first   time.Time // when the first step began
	cur     string    // the step running; "" between steps
	since   time.Time // when cur began
	slowest string
	longest time.Duration
	told    bool // the ready line was logged
}

// begin starts timing step name and returns what ends it.
func (s *startSteps) begin(p *persister, name string) func() {
	now := p.now()
	s.mu.Lock()
	if s.first.IsZero() {
		s.first = now
	}
	s.cur, s.since = name, now
	s.mu.Unlock()
	return func() {
		end := p.now()
		s.mu.Lock()
		d := end.Sub(now)
		if s.cur == name {
			s.cur = ""
		}
		if d > s.longest {
			s.slowest, s.longest = name, d
		}
		s.mu.Unlock()
		if d >= slowStep {
			p.log.Info("database: slow start step", "step", name, "took", d.Round(time.Second).String())
		}
	}
}

// waiting says which step is running and for how long, or "" when none is.
func (s *startSteps) waiting(now time.Time) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur == "" {
		return ""
	}
	return fmt.Sprintf("%s (%d s so far)", s.cur, int(now.Sub(s.since).Seconds()))
}

// ready logs, once, the total and the slowest step.
func (s *startSteps) ready(p *persister) {
	now := p.now()
	s.mu.Lock()
	if s.told || s.first.IsZero() {
		s.mu.Unlock()
		return
	}
	s.told = true
	total, slowest, longest := now.Sub(s.first), s.slowest, s.longest
	s.mu.Unlock()
	p.log.Info(fmt.Sprintf("database: ready after %s; slowest: %s %s",
		total.Round(time.Second), slowest, longest.Round(time.Second)))
}

// start connects and reads saved state before the server answers. Failing
// is fine: run keeps trying.
func (p *persister) start(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.app.Issued.WaitForSaved()
	if p.app.Issued != nil {
		p.app.Issued.Changed = p.kick
		p.app.Issued.Log = p.log // a cancel it can't queue is logged with the server's
	}
	p.useFresh()
	p.connectLocked(ctx)
	p.loadLocked(ctx)
	p.loadTokensLocked(ctx)
	p.serving = p.now()
	if p.db != nil {
		p.log.Info("database: on", "events_within", flushEvery.String())
		return
	}
	// DATABASE_URL is set, so the jobs one server copy runs at a time
	// wait for the database: say which, once, rather than leaving the
	// Setup tab empty without a word.
	p.log.Warn("database: not open yet, so the Setup checks don't run (the Setup tab stays empty), nor the merge check sweep or the status issues; they start once it opens. Check DATABASE_URL and that the database is up")
}

func (p *persister) connectLocked(ctx context.Context) {
	if p.db != nil {
		return
	}
	end := p.steps.begin(p, "connecting to the database and updating its tables")
	db, err := store.Open(ctx, p.url)
	end()
	if err != nil {
		p.log.Warn("database: not reachable; serving from memory and trying again", "err", err)
		return
	}
	p.db = db
	p.conn.Store(db)
	moveLauncherSecrets(ctx, p.log, db.MoveLauncherSecrets)
	p.applyServerOrgs(ctx, db)
	// A save on this copy that queues a recheck wakes this copy's
	// rechecker at once (main sets it).
	db.OnRechecks(p.kickRechecks)
}

// applyServerOrgs applies the server file's orgs: (docs/design/orgs,
// "Server file, API and MCP") once the database opens: its organizations
// made or renamed, the code accounts Mergepace knows linked and the
// others kept as pending links until their code host gives their ID, and
// its projects set. It reads no code host. Every start applies it again,
// so the database follows the file; a file with no orgs: drops the
// pending links and file projects saved before (the organizations and
// projects stay). When the database refuses it (a code account the file
// would move away from an organization with its own settings, a name
// another organization has), nothing changes and the log says what to
// change.
func (p *persister) applyServerOrgs(ctx context.Context, db *store.DB) {
	if p.app == nil {
		return
	}
	list, err := p.app.Config.ServerOrgs()
	if err != nil {
		// Validate refused it at start already; nothing is applied.
		p.log.Warn("settings file: orgs: not applied", "err", err)
		return
	}
	end := p.steps.begin(p, "applying the settings file's organizations")
	err = workspaces.Service{Store: db}.ApplyFile(ctx, list)
	end()
	if err != nil {
		var fe *store.FileWorkspaceError
		if errors.As(err, &fe) {
			p.log.Warn("settings file: orgs: not applied, nothing changed. Change the file and restart: " + fe.Msg)
			return
		}
		p.log.Warn("settings file: orgs: not applied, nothing changed; it is tried again at the next start", "err", err)
	}
}

// moveLauncherSecrets moves the launchers' sealed secrets a server copy not
// updated yet saved the old way onto the credential store (move:
// store.DB.MoveLauncherSecrets), once the database opens, and logs what
// it couldn't move by launcher ID only: never a secret, sealed or not.
func moveLauncherSecrets(ctx context.Context, log *slog.Logger, move func(context.Context) (int, []string, error)) {
	moved, left, err := move(ctx)
	if err != nil {
		log.Warn("launcher secrets: moving the ones saved the old way failed; it runs again at the next start", "err", err)
		return
	}
	if moved > 0 {
		log.Info("launcher secrets: moved to the credential store", "moved", moved)
	}
	if len(left) > 0 {
		log.Warn("launcher secrets: some can't be moved to the credential store, so these launchers can't start; remove each one and add it again", "launchers", strings.Join(left, ","))
	}
}

// kickRechecks wakes this copy's rechecker, once main has set it: in
// requests mode that wakes the recheck job on the due-work scheduler, so
// the save is rechecked at once there too (levels.Rechecker.Kick, #5126).
func (p *persister) kickRechecks() {
	if r := p.rechecker.Load(); r != nil {
		r.Kick()
	}
}

// recheckQueue is the database's queue of rechecks after a settings
// change; nil while the database isn't connected.
func (p *persister) recheckQueue() levels.RecheckQueue {
	if db := p.conn.Load(); db != nil {
		return db
	}
	return nil
}

// errNoDB: the database isn't reachable, so claim history is unknown.
var errNoDB = errors.New("database not available")

// agentClaimed says whether agent ever claimed a task in repo (the saved
// event log). Without the database it's an error, never "no".
func (p *persister) agentClaimed(ctx context.Context, repo, agent string) (bool, error) {
	db := p.conn.Load()
	if db == nil {
		return false, errNoDB
	}
	return db.AgentClaimed(ctx, repo, agent)
}

// pauseEvents is store.DB.PauseEvents for the router's merge time (#5622).
// Without the database it's an error, and the router leaves nothing out.
func (p *persister) pauseEvents(ctx context.Context, repo string, from, to time.Time) ([]events.Event, error) {
	return readSpan(p, (*store.DB).PauseEvents, ctx, repo, from, to)
}

// levelPauses is store.DB.LevelPausePeriods for the router's merge time
// (#5711). Without the database it's an error, and the router leaves
// nothing out.
func (p *persister) levelPauses(ctx context.Context, repo string, from, to time.Time) ([]events.StopPeriod, error) {
	return readSpan(p, (*store.DB).LevelPausePeriods, ctx, repo, from, to)
}

// readSpan is read on the open database for repo between from and to
// (pauseEvents, levelPauses), or errNoDB without the database.
func readSpan[T any](p *persister, read func(*store.DB, context.Context, string, time.Time, time.Time) ([]T, error), ctx context.Context, repo string, from, to time.Time) ([]T, error) {
	db := p.conn.Load()
	if db == nil {
		return nil, errNoDB
	}
	return read(db, ctx, repo, from, to)
}

// keyClaimed says whether the key with nonce ever claimed a task in repo
// (the saved event log, #520). Without the database it's an error, never
// "no".
func (p *persister) keyClaimed(ctx context.Context, repo, nonce string) (bool, error) {
	db := p.conn.Load()
	if db == nil {
		return false, errNoDB
	}
	return db.KeyClaimed(ctx, repo, nonce)
}

// repoClaimed says whether any agent ever claimed a task in repo (the
// saved event log), for the first run (#651). Without the database it's an
// error.
func (p *persister) repoClaimed(ctx context.Context, repo string) (bool, error) {
	db := p.conn.Load()
	if db == nil {
		return false, errNoDB
	}
	return db.RepoClaimed(ctx, repo)
}

// repoHasEvents says whether the saved event log keeps any event of repo,
// so a repository worked in before isn't taken for a new one (#1334).
// Without the database it's an error.
func (p *persister) repoHasEvents(ctx context.Context, repo string) (bool, error) {
	db := p.conn.Load()
	if db == nil {
		return false, errNoDB
	}
	return db.RepoHasEvents(ctx, repo)
}

// taskClaims are the saved claim_granted events of tasks in repo (#481).
// Without the database it's an error.
func (p *persister) taskClaims(ctx context.Context, repo string, tasks []string) ([]events.Event, error) {
	db := p.conn.Load()
	if db == nil {
		return nil, errNoDB
	}
	return db.TaskClaims(ctx, repo, tasks, maxTaskClaims)
}

// firstTaskClaim is the saved claim task of repo was handed out with
// (#4325). Without the database it's an error, never "none".
func (p *persister) firstTaskClaim(ctx context.Context, repo, task string) (events.Event, bool, error) {
	db := p.conn.Load()
	if db == nil {
		return events.Event{}, false, errNoDB
	}
	return db.FirstTaskClaim(ctx, repo, task)
}

// taskAddedPaths is the saved files the agents of task of repo added to
// their claims (#4389), at most maxTaskAdded events. Without the database
// it's an error, never "none".
func (p *persister) taskAddedPaths(ctx context.Context, repo, task string) ([]string, error) {
	db := p.conn.Load()
	if db == nil {
		return nil, errNoDB
	}
	return db.TaskAddedPaths(ctx, repo, task, maxTaskAdded)
}

// ClaimsActive is the saved claims of repo active from from to to that
// keep keeps, with their paths (#1634, events.ClaimReader). Without the database it's an
// error, never "none".
func (p *persister) ClaimsActive(ctx context.Context, repo string, from, to time.Time, keep func(events.Event) bool, limit, scan int) ([]events.Event, error) {
	db := p.conn.Load()
	if db == nil {
		return nil, errNoDB
	}
	return db.ClaimsActive(ctx, repo, from, to, keep, limit, scan)
}

var _ events.ClaimReader = (*persister)(nil)

// ping asks the database for an answer now: an error when it isn't
// connected, or when it no longer answers.
func (p *persister) ping(ctx context.Context) error {
	db := p.conn.Load()
	if db == nil {
		return errNoDB
	}
	return db.Ping(ctx)
}

// maxTaskClaims bounds the claims read for one pull request's builders.
const maxTaskClaims = 200

// maxTaskAdded bounds the claim_paths_added events read for one task's
// merge decision.
const maxTaskAdded = 200

// useDatabase wires app to keeper's database, as the server does when
// DATABASE_URL is set: claims, settings, launchers and starts (start_info
// included), webhook events recorded once (#741), and usage. Tests build the server with it too, so a store
// method the server needs and launcherDB lacks shows up there (#894).
func useDatabase(app *web.Server, keeper *persister) {
	keeper.conn.ensure()
	keeper.useRequests(app)
	app.ReadAgain = func(ctx context.Context, id int64) (store.StoredReference, bool, error) {
		return keeper.refs.again(ctx, id)
	}
	app.AgentClaimed = keeper.agentClaimed
	app.KeyClaimed = keeper.keyClaimed
	app.TaskClaims = keeper.taskClaims
	app.FirstTaskClaim = keeper.firstTaskClaim
	app.TaskAddedPaths = keeper.taskAddedPaths
	app.Events.UseClaims(keeper)
	app.RepoClaimed = keeper.repoClaimed
	app.RepoHasEvents = keeper.repoHasEvents
	app.SettingsKept = true
	app.SettingsReady = keeper.ready
	app.Launch.Store = launcherDB{keeper}
	app.Launch.Agents = agentswitch.New(func() (agentswitch.Store, error) { return launcherDB{keeper}.db() }, keeper.now)
	app.EventOnce = launcherDB{keeper}
	app.Usage = usageDB{keeper}
	app.Why = usageDB{keeper}
	app.Notify = notifyDB{keeper}
	app.DatabaseReady = keeper.ready
	app.SetStartWaiting(func() string { return keeper.steps.waiting(keeper.now()) })
	app.DatabasePing = keeper.ping
	// A wait for an owner's yes is saved with its person, so every device
	// and server copy says so (#1795).
	app.InstallWaits = installWaitsDB{keeper.conn.Load}
	// Waiting workers (mergepace work) are started through their own
	// launcher kind, which needs this server's waits.
	if _, ok := launcher.KindFor(launcher.KindWorker); !ok {
		launcher.Register(app.WorkerKind())
	}
	if v, err := strconv.Atoi(os.Getenv("MERGEPACE_WAIT_SECONDS")); err == nil && v >= 20 {
		app.WaitLength = time.Duration(v) * time.Second
	}
	shareSignIns(app, keeper.conn.Load, keeper.log)
	// Found entries are saved per repository, so a restart and every
	// server copy use the same ones (ui design, "Lists found in each
	// repository").
	app.TreeCache().Saved = func() codehost.FoundStore {
		if db := keeper.conn.Load(); db != nil {
			return db
		}
		return nil
	}
	// The agents seen are kept per repository in the database, so every
	// server copy sees the same names and acceptances (#157).
	app.SeenAgents = &agents.Book{Store: agentsDB{followingDB(keeper.conn.Load, errAgentsNotConnected)}}
	// Tasks a person allowed while ideas is decide are kept in the
	// database, so every server copy and a restart hold the same ones
	// (#2649).
	if app.Router != nil {
		app.Router.TaskAllows = keeper.taskAllows
		// The approved text of each task is kept in the database, so every
		// server copy and a restart hold the same tasks edited after they
		// were labelled by someone without write access (#5319).
		app.Router.TaskTexts = taskTextsDB{keeper.conn.Load}
		// The tasks Mergepace writes for planner starts are kept in the
		// database, so every server copy and a restart count the same
		// ones (#625).
		app.Router.PlannerTasks = plannerTasksDB{keeper.conn.Load}
		// Tasks set aside after too many review rounds, or too big, aren't
		// handed out (#316): the rounds are the database's (app.TaskRounds
		// below), the limits in force read fresh for each call.
		app.Router.Holds = app.Holds()
		// Claims given back are counted per task in the database, so every
		// server copy and a restart count the same ones: a task given back
		// twice in a row with no pull request is set aside (#5114).
		app.Router.GiveBacks = taskGiveBacksDB{keeper.conn.Load}
		// Tasks held for builder starts on their way are kept in the
		// database, so every server copy and a restart hand the held task
		// to its start and to no one else (#5876).
		app.Router.StartHolds = startHoldsDB{keeper.conn.Load}
		// Tasks a person joined into one with the Report's "Make one task"
		// are kept in the database: those Mergepace couldn't close are set
		// aside on every server copy and after a restart (#34).
		made := followingDB(keeper.conn.Load, errNoDB)
		app.Router.Joined = made
		app.MadeTasks = made
		if app.Router.Leases != nil {
			app.Router.Leases.GaveBack = app.Router.NoteGiveBack
		}
		// Every hand-out reserves its estimate against the usage budgets,
		// in its claim's own transaction (#314).
		app.Router.Usage = handOutUsage{l: launcherDB{keeper}, chain: app.DispatchUsageChain}
		// Mergepace's own task list (#249) is kept in the database, and read
		// beside GitHub's issues by each repository that turns it on.
		app.Router.TaskSources = append(ownTaskSources(app.Router, app.Events, ownTasksDB{followingDB(keeper.conn.Load, errNoDB)}, app.RepoOpenTasksMax),
			trackerSources(app).TaskSources()...)
		// A fix builder's claim refused for a file an open pull request
		// holds, or for a broken main, is kept with its start, so every
		// server copy and a restart leave it out of the review's tries
		// (#3481).
		app.Router.NoteStartClaim = keeper.noteStartClaim
		// Prerequisites (After:) read as closed are kept in the database,
		// so a new server copy or a restart doesn't read each of them
		// again (#3696).
		app.Router.Closed = closedIssuesDB{keeper.conn.Load}
		// When each issue was reopened is kept in the database, so no
		// server copy, nor a restart, calls a task done by a merge from
		// before the reopen (#1210).
		app.Router.Reopened = followingDB(keeper.conn.Load, errNoDB)
		// Each repository's snapshot parts are kept in the database, so
		// a new server copy or a restart doesn't read the young ones from
		// the git host again (#3698).
		app.Router.Saved = snapshotsDB{keeper.conn.Load}
		app.Router.SaveNow = keeper.requests
		// Tasks that wait for an open pull request add_files found are
		// kept in the database, so every server copy and a restart skip
		// them until that pull request merges or closes (#3522).
		app.Router.PRWaits = taskWaitsDB{keeper.conn.Load}
		// Pushed branches whose pull requests couldn't be opened are kept
		// in the database, so every server copy and a restart keep their
		// files held and hand the task out to continue them (#6256).
		app.Router.Handoffs = handoffsDB{keeper.conn.Load}
		// Paths a person kept on Today for a task with no Paths line
		// ("Use these") are kept in the database, so every server copy and
		// a restart route the task with them (#4123).
		app.Router.KeptPaths = keptPathsDB{keeper.conn.Load}
		// Quarantined flaky tests, and the tests each failed job named,
		// are kept in the database, so a restart or another server copy
		// keeps the same list and doesn't read a failed job again
		// (#3940). A test counts only while the flaky test issue
		// Mergepace opened for it is open; without a way to find it, none
		// does.
		// It also counts each quarantined test's job runs on main, so its
		// issue can close once the test stops failing (#331).
		app.Router.Quarantine = quarantineDB{keeper.conn.Load}
		if f, ok := app.StatusIssues.(route.FlakyIssueFinder); ok {
			app.Router.FlakyIssues = f
		}
	}
	// "Allow" on the Overview saves to the same table (#2650).
	app.AllowTask = keeper.allowTask
	// The dispatcher counts review rounds, and "Hand it out again" starts
	// them over, in the same table (#316).
	app.TaskRounds = taskRoundsDB{keeper.conn.Load}
	// The checks agents report on a pull request's head are kept in the
	// database, so every server copy and a restart see the same ones
	// (#154).
	app.AgentChecks = agentChecksDB{keeper.conn.Load}
	// The time with a request in flight is kept per copy and hour in the
	// database, so the daily line's 7-day share survives restarts and
	// deploys (#4917).
	app.InFlight = inFlightDB{keeper.conn.Load}
	// The rule-checked principles' results on each head are kept in the
	// database, so a restart or another server copy shows them on the
	// merge rules check without reading the head again (#3491), and so
	// are the reviewers' principle answers (#5528).
	app.KeepPrincipleResults(principleResultsDB{keeper.conn.Load})
	// Let it merge's waivers are kept in the database, so every server
	// copy and a restart see the same ones (#3741).
	app.PrincipleWaivers = principleWaiversDB{keeper.conn.Load}
	// Security findings are kept in the database, sealed, so every server
	// copy and a restart see the same ones (#5351).
	app.SecurityFindings = securityFindingsDB{keeper.conn.Load}
	// Triage notes are kept in the database, so every server copy and a
	// restart see the same ones, and a second note of an issue is refused
	// on each (#5597).
	app.TriageNotes = triageNotesDB{keeper.conn.Load}
	// Needs you items a person hid (risky-file patterns answered "Not
	// these") are kept in the database, so a restart or another server
	// copy doesn't ask about them again (#5656).
	app.NeedsHidden = needsHiddenDB{keeper.conn.Load}
	// Each merge's changed files are kept in the database, so the
	// co-change list behind suggested files is built from saved facts and
	// a restart or another server copy never reads them again (#6195).
	app.MergedFiles = mergedFilesDB{keeper.conn.Load}
	// The code and test patterns code_without_tests uses are kept in the
	// database, so a restart or another server copy neither finds a test
	// pattern "new" again nor puts one in force without an admin (#3677).
	app.KeepPrinciplePatterns(principlePatternsDB{keeper.conn.Load})
	// The merge-check sweep's pace and each pull request's last check are
	// kept in the database, so a new server copy or a restart doesn't
	// check every open pull request again (#3697).
	app.KeepSweepFacts(sweepFactsDB{keeper.conn.Load})
	// The deploy fact is kept in the database, so a restart and every
	// server copy read the same one (#860).
	// The deploy facts' store keeps each pull request's preview too
	// (#1523), so Try the app's wait and address survive a restart.
	app.Deploys = previewsDB{deployDB{keeper.conn.Load}}
	// Each Report read is shared by every server copy, so a page polled
	// across copies sees one read (#3062).
	app.ReplayJobs = replayJobsDB{keeper.conn.Load}
	app.ReplayLists = replayListsDB{keeper.conn.Load}
	// Each repository's page data (Today's cards first) is kept in the
	// database, so a deploy or another server copy answers the first visit
	// from it at once (#4704, #6052).
	app.KeepPageSnaps(pageSnapsDB{keeper.conn.Load})
	// Each person's last list of repositories is kept in the database, so
	// a new sign-in, a deploy or another server copy shows All
	// repositories from it at once (#6276).
	app.KeepRepoLists(repoListsDB{keeper.conn.Load})
	// Whether each repository is private is saved, for what pages say
	// only, so "Who gets it?" counts the same after a restart and on every
	// server copy (#1756).
	web.KeepVisibility(app, followingDB(keeper.conn.Load, errNoDB))
	// The last push to each branch is kept in the database, so a restart
	// or another server copy still passes over a branch a run left behind
	// (#4220).
	app.BranchPushes = branchPushesDB{keeper.conn.Load}
	// What each repository was told about the settings that became on by
	// default is kept there too (branchPushesDB's NewDefaults methods), so
	// a restart or another server copy never tells it twice and counts the
	// same 24 hours (#1916).
	// A merge hold after a dropped delivery is kept in the database, so
	// every server copy and a restart hold the same repositories (#3378).
	app.MergeHolds = mergeHoldsDB{keeper.conn.Load}
	// The fresh-base rule's passes and holds are kept in the database, so
	// two server copies never let two pull requests in one folder through
	// together, and a restart keeps them (#3807).
	app.FreshPasses = freshPassesDB{keeper.conn.Load}
	// Since when each open pull request's review state has been unknown
	// is kept in the database, so a restart or another server copy counts
	// one unknown too long without waiting another 10 minutes (#5925).
	app.UnknownSince = unknownSinceDB{keeper.conn.Load}
	// The green statuses a merge decision's CI read left out only for who
	// posted them are kept in the database, so a restart or another server
	// copy starts from what was seen (#5963).
	app.DroppedStatuses = droppedStatusesDB{keeper.conn.Load}
	// The merges Mergepace reverted by itself because they broke main are
	// kept in the database, so a restart or another server copy never
	// opens a second revert of one (#5307).
	app.AutoReverts = autoRevertsDB{keeper.conn.Load}
	// Each repository's task webhook secret and the signed requests
	// already acted on are kept in the database, so every server copy
	// checks the same secret and acts on a request once (#254).
	app.TaskHooks = taskHooksDB{keeper.conn.Load}
	// Roles given at organizations and projects, and their invite links,
	// are kept in the database, so every server copy and a restart count
	// the same grants (#4364). Until it is connected every call fails, and
	// a change that needs a grant is refused (fail closed).
	people := followingDB(keeper.conn.Load, errNoDB)
	app.People = people
	// Whether an organization requires its own sign-in is read from the
	// same database; until it is connected every answer is "required"
	// (fail closed), so no grant counts there (#5330).
	app.CompanyRequired = people.CompanyRequires()
}

// noteStartClaim records what a claim of a started run was answered on its
// start (store.DB.NoteStartClaim, #3481). Not recorded (no database, or the
// write failed), the start counts as a try, as before.
func (p *persister) noteStartClaim(ctx context.Context, repo, startID, holder, task string, c route.StartClaim) {
	db := p.conn.Load()
	if db == nil {
		return
	}
	if _, err := db.NoteStartClaim(ctx, repo, startID, holder, task, store.StartClaim(c)); err != nil {
		p.log.Warn("couldn't record a started run's claim answer; the start counts as a try", "repo", repo, "start", startID, "err", err)
	}
}

// allowTask saves that by allowed task in repo for the Paths line whose
// route.PathsKey is pathsKey (#2650). Without the database it's an error,
// so nothing is allowed and the task stays held.
func (p *persister) allowTask(ctx context.Context, repo, task, pathsKey, by string, at time.Time) error {
	db := p.conn.Load()
	if db == nil {
		return errNoDB
	}
	return db.AllowTask(ctx, repo, task, pathsKey, by, at)
}

// taskAllows are the saved allows of tasks in repo held for a person
// (#2649). Without the database it's an error, so they stay held.
func (p *persister) taskAllows(ctx context.Context, repo string, tasks []string) (map[string]string, error) {
	db := p.conn.Load()
	if db == nil {
		return nil, errNoDB
	}
	return db.TaskAllows(ctx, repo, tasks)
}

func (p *persister) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.db != nil {
		p.db.Close()
	}
}

// load brings back what was saved before the restart.
func (p *persister) load(ctx context.Context) {
	p.useFresh()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.loadLocked(ctx)
	p.loadTokensLocked(ctx)
}

func (p *persister) loadLocked(ctx context.Context) {
	if p.loaded || p.db == nil {
		return
	}
	// Claims live in the database from now on (#916): every server copy
	// reads and changes the same ones there, and they are never part of
	// the regular save. Claims made in memory before the database answered
	// move along.
	end := p.steps.begin(p, "moving claims to the database")
	err := p.leases.UseBackend(p.db.Claims(), p.now())
	end()
	if err != nil {
		p.log.Warn("database: couldn't move claims to the database; working from memory and trying again later", "err", err)
		return
	}
	if p.prefs != nil {
		// Settings are read from the database from now on, and every
		// change is written as it happens (#919); a change made here before
		// the read stays and is written next.
		end := p.steps.begin(p, "reading saved settings")
		m, bad, err := p.syncSettings(ctx, true)
		end()
		if err != nil {
			p.log.Warn("database: couldn't read saved settings; working from memory and trying again later", "err", err)
			return
		}
		if len(bad) > 0 {
			p.log.Warn("database: skipped saved settings it couldn't read; those repositories count as paused on this server copy until it can (nothing merges, starts or is handed out there). If another server copy runs a newer version, update this one; otherwise save those repositories' settings again", "repos", bad)
		}
		p.settingsChecked = p.now()
		p.log.Info("database: restored settings", "repos", m)
	}
	p.loaded = true
	p.isReady.Store(true)
	p.steps.ready(p)
	endRest := p.steps.begin(p, "reading saved approvals and events")
	defer endRest()
	p.shareApprovalsLocked(ctx)
	if es, err := p.db.RecentEvents(ctx, events.KeepPerRepo, eventsLoaded, p.now()); err != nil {
		p.log.Warn("database: couldn't read recent events", "err", err)
	} else {
		p.app.Events.Restore(es)
	}
	// Review hand-outs and their verdicts, apart from the busy kinds that
	// can crowd them out of the read above (#664).
	if es, err := p.db.KeptLongerEvents(ctx, keptLongerPerRepo, longerLoaded, p.now()); err != nil {
		p.log.Warn("database: couldn't read recent review hand-outs", "err", err)
	} else {
		p.app.Events.RestoreLonger(es)
	}
	// From now on the rules read every copy's events from the database
	// (the 3-hour rule, hand-outs, the CI hold), with this copy's own not
	// written yet (#919). What was read above stays for when the database
	// can't be read.
	p.app.Events.UseBackend(p.db.Events())
	rs, err := p.db.LoadReplays(ctx, replaysLoaded)
	if err != nil {
		p.log.Warn("database: couldn't read saved replays", "err", err)
	}
	m := p.app.RestoreReplays(rs)
	p.log.Info("database: restored", "replays", m)
}

// loadTokensLocked moves the access keys to the database once (#917):
// it reads the saved ones (made and cancelled), merges them with any made
// since the server started and writes those right away. From then on every
// key made, cancelled or checked goes to the database, so every server
// copy sees it at once.
func (p *persister) loadTokensLocked(ctx context.Context) {
	if p.tokensRead || p.db == nil {
		return
	}
	end := p.steps.begin(p, "reading saved access keys")
	err := p.app.Issued.UseBackend(ctx, p.db.Keys(), p.now())
	end()
	if err != nil {
		p.log.Warn("database: couldn't read saved access keys; access keys are refused until they can be read", "err", err)
		return
	}
	p.tokensRead = true
	p.log.Info("database: access keys are in the database", "tokens", len(p.app.Issued.All(p.now())))
	// Tokens made or cancelled in memory meanwhile are written now.
	p.saveTokensLocked(ctx)
}

// saveTokensLocked writes the access keys made or cancelled since the last
// save.
func (p *persister) saveTokensLocked(ctx context.Context) {
	if !p.tokensRead {
		return
	}
	list, mark := p.app.Issued.Unsaved(p.now())
	if len(list) == 0 {
		p.app.Issued.Saved(mark) // only expired ones changed: nothing to write
		return
	}
	if err := p.db.SaveTokens(ctx, list, p.now()); err != nil {
		p.log.Warn("database: couldn't save access keys; will try again", "err", err)
		return
	}
	p.app.Issued.Saved(mark)
}

// shareApprovalsLocked moves the approvals to the database (#919): those
// made in memory meanwhile are written, and from then on every approval is
// written before the API answers and counted on every copy. On a failure
// it is tried again at the next flush.
func (p *persister) shareApprovalsLocked(ctx context.Context) {
	if p.app.Approvals.Shared() {
		return
	}
	if err := p.app.Approvals.UseBackend(ctx, p.db.Approvals()); err != nil {
		p.log.Warn("database: couldn't move approvals to the database; trying again", "err", err)
	}
}

// save writes what changed since the last save: what flush writes, and
// the replays.
func (p *persister) save(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.connectLocked(ctx)
	p.flushLocked(ctx)
	if !p.loaded {
		return // writing now would erase what we haven't read yet
	}
	if rs := p.app.UnsavedReplays(); len(rs) > 0 {
		if err := p.db.SaveReplays(ctx, rs, replaysKept); err != nil {
			p.log.Warn("database: couldn't save replays; will try again", "err", err)
		} else {
			ids := make([]string, len(rs))
			for i, r := range rs {
				ids[i] = r.ID
			}
			p.app.MarkSaved(ids)
		}
	}
	// Shared Report reads nobody wrote for a month go (#3062).
	if _, err := p.db.DeleteOldReplayJobs(ctx, p.now().Add(-store.ReplayJobKeep)); err != nil {
		p.log.Warn("database: couldn't delete old shared report reads; will try again", "err", err)
	}
	// Page data of repositories nobody opened for a month goes (#4704).
	if _, err := p.db.DeleteOldPageSnaps(ctx, p.now().Add(-store.PageSnapsKeep)); err != nil {
		p.log.Warn("database: couldn't delete old saved page data; will try again", "err", err)
	}
	// Saved lists of repositories too old to show go (#6276).
	if _, err := p.db.DeleteOldRepoLists(ctx, p.now().Add(-store.RepoListsKeep)); err != nil {
		p.log.Warn("database: couldn't delete old saved lists of repositories; will try again", "err", err)
	}
	// The time with a request in flight, when due (#4917).
	if err := p.app.SaveInFlight(ctx); err != nil {
		p.log.Warn("database: couldn't save the time with a request in flight; will try again", "err", err)
	}
}

// unwritten counts what this copy holds that the database doesn't have
// yet, by kind: events, changed settings and replays. It takes no lock the
// database calls hold, so it answers even while a write is stuck.
func (p *persister) unwritten() (evs, prefs, replays int) {
	es, _ := p.app.Events.PendingMarks()
	if p.prefs != nil {
		prefs = len(p.prefs.Unwritten())
	}
	return len(es), prefs, len(p.app.UnsavedReplays())
}

// saveAtShutdown is the last write: it runs save (the persister's own save
// at shutdown) and waits for it only until ctx ends, so a database that
// doesn't answer never holds the stop up past the host's kill time. It logs
// one line with the counts of what wasn't written (kinds and numbers only:
// no repository, name or payload) and reports whether the save finished.
// When it didn't, the save may still be running: the caller must not close
// the database or wait for it.
func (p *persister) saveAtShutdown(ctx context.Context, save func(context.Context)) bool {
	done := make(chan struct{})
	go func() {
		defer close(done)
		save(ctx)
	}()
	finished := true
	select {
	case <-done:
	case <-ctx.Done():
		finished = false
	}
	evs, prefs, replays := p.unwritten()
	switch {
	case !finished:
		p.log.Warn("shutdown: the database didn't answer in time, so the last save wasn't finished; the next copy will start without what was waiting",
			"events", evs, "settings", prefs, "replays", replays)
	case evs+prefs+replays > 0:
		p.log.Warn("shutdown: some changes couldn't be saved; the next copy will start without them",
			"events", evs, "settings", prefs, "replays", replays)
	}
	return finished
}

// Limits on the search for an event the database refuses (writeEventsLocked).
const (
	eventSplitAfter = 3           // failed flushes in a row before searching
	eventSplitEvery = time.Minute // searches at most this often
	eventSplitCalls = 400         // writes in one search
	eventSplitDown  = 20          // failed writes in a row: the database is away
)

// errSplitStop ends a search: a limit was reached, so the events wait.
var errSplitStop = errors.New("stop searching for the event the database refuses")

// writeEventsLocked writes the pending events. When the batch keeps being
// refused it is split in halves, so the one event the database can't keep
// (not the database being away: then nothing is written and all wait) is
// found, dropped and counted (Events.Discard), and all the others are
// saved: one bad event never holds every later one up until the list
// overflows.
func (p *persister) writeEventsLocked(ctx context.Context) {
	es, marks := p.app.Events.PendingMarks()
	if len(es) == 0 {
		return
	}
	if err := p.db.AddEvents(ctx, es, p.now()); err != nil {
		p.log.Warn("database: couldn't save events; will try again", "err", err)
		p.eventFails++
		if now := p.now(); len(es) > 1 && ctx.Err() == nil && p.eventFails >= eventSplitAfter && now.Sub(p.eventSplit) >= eventSplitEvery {
			p.eventSplit = now
			p.splitEventsLocked(ctx, es, marks)
		}
		return
	}
	p.eventFails = 0
	p.dropClosedBranchTries(ctx, es)
	p.dropDoneMergeQueued(ctx, es)
	p.countOrgMerges(ctx, es)
	p.eventsWritten(marks[len(marks)-1])
}

// dropClosedBranchTries forgets Mergepace's tries to update the branches of
// the pull requests es says merged or closed (#4706), once their events
// are saved. One that fails stays until the repository's rows are bounded
// (store.MaxBranchTries, store.BranchTriesKeep).
func (p *persister) dropClosedBranchTries(ctx context.Context, es []events.Event) {
	closed := map[string][]int{}
	for _, e := range es {
		if (e.Kind == events.PRMerged || e.Kind == events.PRClosed) && e.Repo != "" && e.PR > 0 {
			closed[e.Repo] = append(closed[e.Repo], e.PR)
		}
	}
	for repo, prs := range closed {
		if err := p.db.DropBranchTries(ctx, repo, prs); err != nil {
			p.log.Warn("database: couldn't forget the branch update tries of closed pull requests", "repo", repo, "err", err)
		}
	}
}

// countOrgMerges adds each merged agent pull request es says merged to its
// organization's month (#90; the monthly merge cap), once its event is
// saved. A merge not marked a person's counts as an agent's, as for the
// merge brake (stats.PersonPR: fail closed). The same merge saved again
// counts once; one that fails is logged and not counted. A merge into a
// public repository never counts.
func (p *persister) countOrgMerges(ctx context.Context, es []events.Event) {
	for _, e := range es {
		if e.Kind != events.PRMerged || e.Repo == "" || e.PR <= 0 || stats.PersonPR(e) || e.RepoPublic {
			continue
		}
		if err := p.db.AddOrgMerge(ctx, e.Repo, e.PR, e.At); err != nil {
			p.log.Warn("database: couldn't count a merged agent pull request in its organization's month", "repo", e.Repo, "err", err)
		}
	}
}

// dropDoneMergeQueued forgets the heads Mergepace added to the merge queue
// (#4839) of the pull requests es says closed, merged (once the merge's
// audit entry, which reads the saved head, is recorded) or moved on to
// another head, once their events are saved. One that fails stays until
// the repository's rows are bounded (store.MaxMergeQueued,
// store.MergeQueuedKeep).
func (p *persister) dropDoneMergeQueued(ctx context.Context, es []events.Event) {
	done := map[string][]int{}
	for _, e := range es {
		if e.Repo == "" || e.PR <= 0 {
			continue
		}
		switch e.Kind {
		case events.MergeRecorded, events.PRClosed:
			done[e.Repo] = append(done[e.Repo], e.PR)
		case events.PRPushed:
			if e.Detail == "" {
				continue
			}
			if err := p.db.DropMergeQueuedMoved(ctx, e.Repo, e.PR, e.Detail); err != nil {
				p.log.Warn("database: couldn't forget the merge queue add of a pull request that moved on", "repo", e.Repo, "err", err)
			}
		}
	}
	for repo, prs := range done {
		if err := p.db.DropMergeQueued(ctx, repo, prs); err != nil {
			p.log.Warn("database: couldn't forget the merge queue adds of closed pull requests", "repo", repo, "err", err)
		}
	}
}

// splitEventsLocked is the search writeEventsLocked starts. Whatever it
// settles is taken off the list even when it stops part-way (a limit, the
// shutdown, the database away), so no event is saved twice; the rest wait.
func (p *persister) splitEventsLocked(ctx context.Context, es []events.Event, marks []uint64) {
	calls, fails := eventSplitCalls, 0
	bad, done, ok := splitEvents(es, func(part []events.Event) error {
		if calls <= 0 || fails >= eventSplitDown || ctx.Err() != nil {
			return errSplitStop
		}
		calls--
		if err := p.db.AddEvents(ctx, part, p.now()); err != nil {
			fails++
			return err
		}
		fails = 0
		return nil
	})
	if done == 0 {
		return // nothing settled: the database is away, or a limit came first
	}
	if len(bad) > 0 {
		p.log.Warn("database: dropped events it can't keep; the others were saved", "dropped", len(bad))
		p.app.Events.Discard(bad)
	}
	if ok && done == len(es) {
		p.eventFails = 0
	}
	p.dropClosedBranchTries(ctx, es[:done])
	p.dropDoneMergeQueued(ctx, es[:done])
	p.countOrgMerges(ctx, es[:done])
	p.eventsWritten(marks[done-1])
}

// eventsWritten drops the saved events from the list and logs any dropped
// unsaved since the last write.
func (p *persister) eventsWritten(mark uint64) {
	if dropped := p.app.Events.Written(mark); dropped > 0 {
		p.log.Warn("database: events were dropped before they could be saved", "dropped", dropped)
	}
}

// splitEvents writes es with write, in halves where a write fails, oldest
// first. done is how many events from the start are settled: saved, or
// in bad (refused alone). An event refused alone counts as bad only once a
// later write succeeded, which shows the database is up: one refused at the
// end, or when the search stops, isn't settled and waits (done stops
// before it). ok is false when write answered errSplitStop.
func splitEvents(es []events.Event, write func([]events.Event) error) (bad []events.Event, done int, ok bool) {
	var suspects []int // refused alone, not confirmed yet
	var rec func(lo, hi int) bool
	rec = func(lo, hi int) bool {
		err := write(es[lo:hi])
		if err == nil {
			for _, i := range suspects {
				bad = append(bad, es[i])
			}
			suspects, done = nil, hi
			return true
		}
		if errors.Is(err, errSplitStop) {
			return false
		}
		if hi-lo == 1 {
			suspects = append(suspects, lo)
			return true
		}
		m := lo + (hi-lo)/2
		return rec(lo, m) && rec(m, hi)
	}
	ok = rec(0, len(es))
	return bad, done, ok
}

// flush writes the events, settings and access keys not written yet, and
// every settingsCheckEvery reads the settings other copies changed. It
// doesn't connect: save does, every minute while the database is away.
func (p *persister) flush(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.flushLocked(ctx)
}

func (p *persister) flushLocked(ctx context.Context) {
	if p.db == nil {
		return
	}
	// Events first: a slow settings read or write, or one not loaded
	// yet, never keeps them waiting (nor, at shutdown, uses up the time
	// that is left), and they need nothing loaded to be written.
	p.writeEventsLocked(ctx)
	p.loadLocked(ctx)
	p.loadTokensLocked(ctx)
	p.saveTokensLocked(ctx)
	if !p.loaded {
		return // writing now would erase settings we haven't read yet
	}
	p.shareApprovalsLocked(ctx)
	if p.prefs != nil {
		p.writeSettings(ctx, p.db)
		if now := p.now(); now.Sub(p.settingsChecked) >= settingsCheckEvery {
			if _, _, err := p.syncSettings(ctx, false); err != nil {
				p.log.Warn("database: couldn't read settings changed on other server copies; will try again", "err", err)
			} else {
				p.settingsChecked = now
			}
		}
	}
	// Once an hour, not on every write of events (#1284); each kept on
	// its own, so one failing doesn't run the other on every flush.
	// Saved approval carry-over decisions (#5061) go with the approvals
	// they are about.
	p.pruneDue(ctx, &p.pruned, "approvals", p.db.DeleteOldApprovals, p.db.DeleteOldApprovalCarries, p.db.DeleteOldChangeRequests)
	// Audit entries of organization, project and repository changes past
	// their 400 days (store.AuditKeep, #5083), and the changes of
	// accounts' sign-in methods, kept as long (#5331).
	p.pruneDue(ctx, &p.prunedAudit, "audit entries", p.db.DeleteOldAudit, p.db.DeleteOldAccountChanges)
	// The text of errors from a team's app 30 days after they were last
	// seen, the rest after 400, also for repositories that send none any
	// more (#569).
	p.pruneDue(ctx, &p.prunedAppErrors, "errors from apps", p.db.DeleteOldAppErrors)
	// The addresses of emailed invites that have ended (#655).
	p.pruneDue(ctx, &p.prunedInvites, "invite addresses", p.db.CleanInviteAddresses)
	// Computers workers waited from, a day after they were last here or
	// once their key ended, also when no worker waits again (#1860).
	p.pruneDue(ctx, &p.prunedComputers, "worker computers", p.db.DeleteOldComputers)
	// Marks of repositories the app was removed from, past their keep
	// time, even while nothing more is removed (#2074).
	if now := p.now(); now.Sub(p.prunedDropped) >= pruneEvery {
		if _, err := p.db.DeleteOldDropped(ctx); err != nil {
			p.log.Warn("database: couldn't delete old marks of removed repositories; will try again", "err", err)
		} else {
			p.prunedDropped = now
		}
	}
	// Rows of the connections' read and write log past their 90 days, also
	// for organizations that add none any more (#2645).
	if now := p.now(); now.Sub(p.prunedConnLog) >= pruneEvery {
		if _, err := p.db.DeleteOldConnectionLog(ctx, now); err != nil {
			p.log.Warn("database: couldn't delete old connection log rows; will try again", "err", err)
		} else {
			p.prunedConnLog = now
		}
	}
	// Saved answers about access too old to be used any more (#4009), and
	// the marks of owners whose events stopped arriving.
	if now := p.now(); now.Sub(p.prunedAccess) >= pruneEvery {
		err := p.db.PruneAccessFacts(ctx, web.AccessFactKinds, now.Add(-web.AccessBackstopMax))
		if err == nil {
			err = p.db.PruneAccessFacts(ctx, web.AccessSeenKinds, now.Add(-web.AccessEventsFor))
		}
		if err != nil {
			p.log.Warn("database: couldn't delete old saved access answers; will try again", "err", err)
		} else {
			p.prunedAccess = now
		}
	}
}

// syncSettings reads every repository's saved settings into memory
// (settings.Store.Sync), keeping those changed here and not written yet.
// Unless all, it reads them only when the counter of changes moved since
// the last read, so a copy asks one small question every
// settingsCheckEvery. It returns how many repositories' settings changed
// and the rows it couldn't read. The repositories whose settings changed
// drop what was worked out from the old ones (settingsChanged).
//
// The database is read without any repository's lock, so a change of
// settings (freshSettings) never waits on it; memory is then changed with
// every repository's lock held, and a row freshSettings took into memory
// after the read began wins over the read's older copy of it.
func (p *persister) syncSettings(ctx context.Context, all bool) (int, []string, error) {
	p.settingsMu.Lock()
	defer p.settingsMu.Unlock()
	start := p.freshCount()
	if !all {
		v, err := p.db.SettingsChanges(ctx)
		if err != nil {
			return 0, nil, err
		}
		if v == p.settingsSeen {
			return 0, nil, nil
		}
	}
	rows, changes, bad, err := p.db.LoadSettingsRows(ctx)
	if err != nil {
		return 0, nil, err
	}
	list := make(map[string]settings.Settings, len(rows))
	vers := make(map[string]int64, len(rows))
	for k, r := range rows {
		list[k], vers[k] = r.Settings, r.Version
	}
	touched, n := p.syncLocked(rows, list, vers, bad, changes, start)
	for _, k := range touched {
		p.settingsChanged(k)
	}
	return n, bad, nil
}

// syncLocked is the in-memory part of syncSettings, with every
// repository's lock held (taken in order, after settingsMu): the database
// was read with none, so a pause never waits on that read. It returns the
// repositories whose caches go and how many repositories' settings
// changed.
func (p *persister) syncLocked(rows map[string]store.SavedSettings, list map[string]settings.Settings, vers map[string]int64, bad []string, changes, start int64) ([]string, int) {
	for i := range p.repoLocks {
		p.repoLocks[i].Lock()
	}
	defer func() {
		for i := range p.repoLocks {
			p.repoLocks[i].Unlock()
		}
	}()
	// Rows freshSettings took into memory after the read began, when
	// memory's version is at least the read's (or the read has no row):
	// Sync leaves them as they are (as it does rows it can't read) and
	// their versions stay those memory is based on. freshSettings marks a
	// row after reading it, so its copy can be older than this read's (a
	// pause saved in between): then the read's row is taken.
	skip := slices.Clone(bad)
	p.verMu.Lock()
	newer := make(map[string]int64, len(p.freshAt))
	for k, at := range p.freshAt {
		if at <= start {
			continue
		}
		if rv, inRead := vers[k]; !inRead || p.rowVers[k] >= rv {
			newer[k] = p.rowVers[k]
			skip = append(skip, k)
		}
	}
	clear(p.freshAt)
	p.verMu.Unlock()
	for k, v := range newer {
		delete(list, k)
		if v == 0 {
			delete(vers, k)
		} else {
			vers[k] = v
		}
	}
	first := !p.settingsSynced
	changed, kept := p.prefs.Sync(list, skip)
	unreadable := make(map[string]bool, len(bad))
	for _, k := range bad {
		unreadable[strings.ToLower(k)] = true
	}
	touched := changed // and those rebased or held: their caches go too
	// A repository changed here keeps the version its change is based on,
	// so a newer row saved meanwhile refuses it rather than being
	// overwritten. Before the first read a change had no row to be based
	// on: it is merged onto the saved row now (settings.Store.Rebase), so
	// a pause saved by another copy stays, and based on its version.
	p.verMu.Lock()
	for _, k := range kept {
		if _, ok := newer[k]; ok {
			continue // vers[k] is already memory's
		}
		if unreadable[k] {
			// Never merged onto, nor based on, a row this copy can't
			// read: the change waits (writeSettings warns).
			delete(vers, k)
			continue
		}
		if first {
			r, there := rows[k]
			if _, dropped := p.prefs.Rebase(k, r.Settings, there); len(dropped) > 0 {
				p.log.Warn("settings changed here before the database was read don't all fit with the saved ones: kept the saved ones and every change made here that fits, a pause or stricter mode always; change these again on the repository's Merging page", "repo", k, "dropped", dropped)
			}
			touched = append(touched, k)
			continue // vers[k] is the row's version, or absent: no row
		}
		if v, ok := p.rowVers[k]; ok {
			vers[k] = v
		} else {
			delete(vers, k)
		}
	}
	// A row left as memory has it is read again at the next check: the
	// counter isn't moved to this read's, so a version that only looks
	// newer (a row deleted and saved again starts at 1) can't hide a
	// change saved meanwhile.
	if len(newer) == 0 {
		p.settingsSeen = changes
	}
	p.rowVers, p.settingsSynced = vers, true
	p.verMu.Unlock()
	// A row this copy can't read, for a repository it holds nothing for
	// (it started after the row became unreadable): paused here until it
	// can be read, never run on the server's settings (fail closed).
	for _, k := range bad {
		if p.holdUnreadable(k) {
			touched = append(touched, strings.ToLower(k))
		}
	}
	return touched, len(changed)
}

// settingsChanged has the server drop what it worked out from repo's old
// settings (cached merge decisions, the router's snapshot), after they
// changed on another copy or were rebased onto its row: the new ones are
// used at once, as on the copy where they were changed.
func (p *persister) settingsChanged(repo string) {
	if p.app != nil {
		p.app.SettingsChangedElsewhere(repo)
	}
	if p.onSettingsChanged != nil {
		p.onSettingsChanged(repo)
	}
}

// holdUnreadable pauses repo in memory when its saved row can't be read
// here and this copy holds no settings for it: until the row can be read
// it counts as paused (nothing merges, starts or is handed out), not as
// running on the server's settings. Nothing is written: the row stays as
// it is, and the next read that can read it replaces the hold. It reports
// whether it held repo.
func (p *persister) holdUnreadable(repo string) bool {
	if _, ok := p.prefs.Get(repo); ok {
		return false
	}
	st := settings.From(strings.ToLower(repo), p.prefs.Base)
	st.Paused = &settings.Pause{By: heldBy, Since: p.now().UTC()}
	if !p.prefs.Adopt(repo, st, true) {
		return false
	}
	_, held := p.prefs.Get(repo)
	return held
}

// repoLock is the lock for repo's row (one of repoLockStripes).
func (p *persister) repoLock(repo string) *sync.Mutex {
	h := fnv.New32a()
	h.Write([]byte(strings.ToLower(repo)))
	return &p.repoLocks[h.Sum32()%repoLockStripes]
}

// freshSettings is settings.Store.Fresh: it reads repo's saved row right
// before a change, so the change is made on what another copy saved last.
// If it can't be read, memory's copy is used: the write then checks the
// row's version anyway. It waits only on a write of repo's row
// (repoLock) or syncSettings changing memory, never on a whole flush
// (settingsMu).
func (p *persister) freshSettings(repo string) {
	db := p.conn.Load()
	if db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	l := p.repoLock(repo)
	l.Lock()
	defer l.Unlock()
	row, ok, err := db.SettingsRow(ctx, repo)
	if err != nil {
		return
	}
	if row.Unreadable {
		// Fail closed: memory keeps what it has (a pause included), and
		// no version is taken from the row, so it is never written over.
		// With nothing in memory, the repository is held paused.
		p.warnUnreadable(repo)
		if p.holdUnreadable(repo) {
			p.settingsChanged(repo)
		}
		return
	}
	before, had := p.prefs.Get(repo)
	if p.prefs.Adopt(repo, row.Settings, ok) {
		p.setFreshRowVer(strings.ToLower(repo), row.Version)
		if after, has := p.prefs.Get(repo); has != had || !reflect.DeepEqual(before, after) {
			p.settingsChanged(repo)
		}
	}
}

// useFresh has a change of settings read the saved row first
// (freshSettings) and written at once (writeSettingsNow). Set before the
// server answers, as settings.Store.Fresh and Write ask; until the
// database is open and the saved settings read, they do nothing.
func (p *persister) useFresh() {
	if p.prefs != nil {
		p.prefs.Fresh = p.freshSettings
		p.prefs.Write = p.writeSettingsNow
	}
}

// writeSettingsNow is settings.Store.Write: it writes the changes of
// settings made here at once (writeSettings), rather than on the save
// saveSoon later, so the page shown right after a save, on any server
// copy, shows it (#1520). Until the saved settings are read it writes
// nothing (as flush). It never waits on a flush or a read of every row
// (settingsMu), so a pause doesn't either: while one runs, the change is
// written by the save saveSoon later, as is what it can't write.
func (p *persister) writeSettingsNow() {
	db := p.conn.Load()
	if db == nil || !p.ready() {
		return
	}
	if !p.settingsMu.TryLock() {
		return
	}
	defer p.settingsMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p.writeSettingsLocked(ctx, db)
}

// warnUnreadable logs, at most once every unreadableWarnEvery for each
// repository, that its saved settings can't be read here, so they are
// neither used nor written over. It reports whether it logged.
func (p *persister) warnUnreadable(repo string) bool {
	k := strings.ToLower(repo)
	now := p.now()
	p.verMu.Lock()
	defer p.verMu.Unlock()
	if at, ok := p.unreadableWarned[k]; ok && now.Sub(at) < unreadableWarnEvery {
		return false
	}
	if p.unreadableWarned == nil {
		p.unreadableWarned = map[string]time.Time{}
	}
	if len(p.unreadableWarned) >= maxUnreadableWarned {
		clear(p.unreadableWarned)
	}
	p.unreadableWarned[k] = now
	p.log.Warn("database: this repository's saved settings can't be read by this server copy, so it keeps the settings it has and doesn't save changes over them. If another copy runs a newer version, update this one; otherwise save the repository's settings again from a copy that can read them", "repo", repo)
	return true
}

// waitUnreadable notes that change c waits on a row this copy can't read,
// so it isn't tried again until the counter of changes moves or c does
// (stillWaiting); settingsMu is held.
func (p *persister) waitUnreadable(c settings.Change) {
	p.verMu.Lock()
	defer p.verMu.Unlock()
	if p.unreadableWait == nil || len(p.unreadableWait) >= maxUnreadableWarned {
		p.unreadableWait = map[string]waitingChange{}
	}
	p.unreadableWait[c.Key] = waitingChange{changes: p.settingsSeen, saved: c.Saved, st: c.Settings}
}

// stillWaiting reports whether c is the change that waits on an unreadable
// row and nothing moved since (the counter of changes, or c itself): it is
// then not tried again; settingsMu is held.
func (p *persister) stillWaiting(c settings.Change) bool {
	p.verMu.Lock()
	defer p.verMu.Unlock()
	w, ok := p.unreadableWait[c.Key]
	if !ok {
		return false
	}
	if w.changes == p.settingsSeen && w.saved == c.Saved && reflect.DeepEqual(w.st, c.Settings) {
		return true
	}
	delete(p.unreadableWait, c.Key)
	return false
}

// doneWaiting forgets key's change waiting on an unreadable row, once a
// change of key was written.
func (p *persister) doneWaiting(key string) {
	p.verMu.Lock()
	defer p.verMu.Unlock()
	delete(p.unreadableWait, key)
}

// patchSafety writes the safety settings changed here onto key's row,
// which this copy can't read (store.DB.PatchSettingsSafety); settingsMu
// is held. It returns nil when they are on the row (or there were none),
// store.ErrSettingsChanged when there is no row any more, and the
// database's error otherwise: then the change mustn't wait, so the pause
// is tried again on the next flush.
func (p *persister) patchSafety(ctx context.Context, db *store.DB, key string) error {
	sf := p.prefs.PendingSafety(key)
	if sf.Empty() {
		return nil
	}
	changed, err := db.PatchSettingsSafety(ctx, key, sf)
	switch {
	case errors.Is(err, store.ErrSettingsChanged):
		p.kickAgain() // no row now: the change is written whole next time
	case err != nil:
		p.log.Warn("database: couldn't save the pause or stricter setting made here; will try again", "repo", key, "err", err)
	case changed:
		p.log.Info("saved the pause or stricter setting made here onto settings this server copy can't read; the other changes wait", "repo", key)
	}
	return err
}

// freshCount is the count of rows freshSettings took into memory so far.
func (p *persister) freshCount() int64 {
	p.verMu.Lock()
	defer p.verMu.Unlock()
	return p.freshGen
}

// setFreshRowVer is setRowVer for a row freshSettings took into memory:
// a read of every row that began before it doesn't put an older copy back
// (syncSettings). k's lock is held.
func (p *persister) setFreshRowVer(k string, v int64) {
	p.verMu.Lock()
	defer p.verMu.Unlock()
	if p.freshAt == nil {
		p.freshAt = map[string]int64{}
	}
	p.freshGen++
	p.freshAt[k] = p.freshGen
	p.setRowVerLocked(k, v)
}

// setRowVer records k's row version (0: no row).
func (p *persister) setRowVer(k string, v int64) {
	p.verMu.Lock()
	defer p.verMu.Unlock()
	p.setRowVerLocked(k, v)
}

// setRowVerLocked is setRowVer with verMu held.
func (p *persister) setRowVerLocked(k string, v int64) {
	if p.rowVers == nil {
		p.rowVers = map[string]int64{}
	}
	if v == 0 {
		delete(p.rowVers, k)
		return
	}
	p.rowVers[k] = v
}

// rowVer is k's row version as last read or written (0: no row).
func (p *persister) rowVer(k string) int64 {
	p.verMu.Lock()
	defer p.verMu.Unlock()
	return p.rowVers[k]
}

// writeSettings writes the settings changed here, one row at a time, each
// only if its row is still the version the change was made on. When
// another copy saved the row meanwhile, the change is merged onto that
// row (settings.Store.Rebase: nothing changed here is dropped, and where
// both changed a pause or the mode the stricter wins) and written soon
// after, on that row's version. A change waiting on a row this copy
// can't read is tried again only once the counter of changes or the
// change moved. db is the open database.
func (p *persister) writeSettings(ctx context.Context, db *store.DB) {
	if len(p.prefs.Unwritten()) == 0 {
		return
	}
	p.settingsMu.Lock()
	defer p.settingsMu.Unlock()
	p.writeSettingsLocked(ctx, db)
}

// writeSettingsLocked is writeSettings with settingsMu held.
func (p *persister) writeSettingsLocked(ctx context.Context, db *store.DB) {
	for _, c := range p.prefs.Unwritten() {
		if p.stillWaiting(c) {
			continue
		}
		if !p.writeOne(ctx, db, c) {
			return
		}
	}
}

// writeOne writes change c under its repository's lock, as writeSettings
// says; settingsMu is held. It reports false when the database failed, so
// the rest wait for the next flush.
func (p *persister) writeOne(ctx context.Context, db *store.DB, c settings.Change) bool {
	l := p.repoLock(c.Key)
	l.Lock()
	defer l.Unlock()
	base := p.rowVer(c.Key)
	var v int64
	var err error
	if c.Saved {
		v, err = db.PutSettings(ctx, c.Settings, base)
	} else {
		err = db.DeleteSettings(ctx, c.Key, base)
	}
	switch {
	case err == nil:
		p.prefs.Written(c)
		p.setRowVer(c.Key, v)
		p.doneWaiting(c.Key)
		p.saveReferences(ctx, db, c)
	case errors.Is(err, store.ErrSettingsChanged):
		row, ok, rerr := db.SettingsRow(ctx, c.Key)
		if rerr != nil {
			p.log.Warn("database: couldn't save settings; will try again", "repo", c.Key, "err", rerr)
			return false
		}
		if row.Unreadable {
			// Fail closed: never write over a row this copy can't
			// read. Only the pause, stop, starts paused or stricter
			// mode made here are put onto it, the stricter way, so
			// every copy keeps them; the rest of the change waits,
			// and isn't tried again until something moves.
			// A patch that failed isn't waited on: it is tried again
			// on the next flush.
			p.warnUnreadable(c.Key)
			if c.Saved {
				if err := p.patchSafety(ctx, db, c.Key); errors.Is(err, store.ErrSettingsChanged) {
					return true // no row now: written whole next time
				} else if err != nil {
					return false
				}
			}
			p.waitUnreadable(c)
			return true
		}
		// Memory is now based on row, whatever changed here meanwhile,
		// so the next write is made on its version.
		onHold := p.prefs.ChangedOnHold(c.Key)
		left, dropped := p.prefs.Rebase(c.Key, row.Settings, ok)
		p.setRowVer(c.Key, row.Version)
		p.settingsChanged(c.Key)
		switch {
		case len(dropped) > 0 && onHold:
			p.log.Warn("settings changed here while this server copy couldn't read the saved ones: now that it can, it kept the saved ones where they differ, and every change made here that fits, a pause or stricter mode always; change these again on the repository's Merging page", "repo", c.Key, "dropped", dropped)
		case len(dropped) > 0:
			p.log.Warn("settings changed on another server copy at the same time: kept the other copy's where both changed the same setting, and every other change made here, a pause or stricter mode always; change the dropped ones again on the repository's Merging page", "repo", c.Key, "dropped", dropped)
		}
		if left {
			p.log.Info("settings changed on another server copy at the same time: both changes kept, writing them again", "repo", c.Key)
			p.kickAgain()
		}
	default:
		p.log.Warn("database: couldn't save settings; will try again", "repo", c.Key, "err", err)
		return false
	}
	return true
}

// ready reports whether saved state has been read, so changes made now
// won't be lost to it.
func (p *persister) ready() bool { return p.isReady.Load() }

// kick is told of a change made here (settings, access keys, claims). In
// always mode it asks for a save soon and never blocks. In requests mode
// it writes at once (writeNow), before the reply that made the change
// ends: a host can stop an idle copy at any moment, so a timer might never
// fire. Never call it with p.mu held (kickAgain is for that).
func (p *persister) kick() {
	if p.requests {
		p.writeNow()
		return
	}
	p.kickAgain()
}

// kickAgain asks for another write soon, without writing: for code that
// holds p.mu or is itself writing. In requests mode the write that is
// running, or the next one, finishes it (againNow); it never blocks.
func (p *persister) kickAgain() {
	select {
	case p.kicks <- struct{}{}:
	default:
	}
}

// againMax is how many more writes one writeNow makes for changes asked
// for meanwhile (kickAgain), so a write that keeps asking can't hold a
// request for ever.
const againMax = 3

// writeNow is requests mode's write of a change: a full save while the
// database or the saved state isn't read yet (it connects), a flush
// otherwise, then again for each kickAgain made meanwhile (againMax at
// most).
func (p *persister) writeNow() {
	for range againMax + 1 {
		if db := p.conn.Load(); db == nil || !p.ready() {
			p.safeSave(context.Background())
		} else {
			p.safeFlush(context.Background())
		}
		if !p.againNow() {
			return
		}
	}
}

// againNow reports whether a write was asked for meanwhile (kickAgain),
// taking the ask.
func (p *persister) againNow() bool {
	select {
	case <-p.kicks:
		return true
	default:
		return false
	}
}

// eventAdded is requests mode's hook on events.Log.OnAdd: the event is
// written before the request that recorded it ends. It writes only
// events (the flush's other work waits for the next change or job). When
// a write is running (p.mu taken: perhaps by the code that recorded the
// event), it asks for another instead (kickAgain), which that write
// makes (writeNow) or the scheduler's save does.
func (p *persister) eventAdded() {
	if !p.mu.TryLock() {
		p.kickAgain()
		return
	}
	defer p.mu.Unlock()
	if p.db == nil {
		return
	}
	safe.Step(context.Background(), "saving events", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		p.writeEventsLocked(ctx)
	})
}

// useRequests turns requests mode on when the server is in it: events are
// written as they are recorded (eventAdded). It chains whatever hook is
// set; later setters must chain too (stats.go does).
func (p *persister) useRequests(app *web.Server) {
	if app.Background != duework.Requests || app.Events == nil {
		return
	}
	p.requests = true
	prev := app.Events.OnAdd
	app.Events.OnAdd = func(e events.Event) {
		if prev != nil {
			prev(e)
		}
		p.eventAdded()
	}
}

// jobDecisionsCleanup names the daily cleanup of decisions (#4937) on the
// due-work scheduler, and its saved row: keep it the same between versions.
const jobDecisionsCleanup = "decisions cleanup"

// jobOperatorCleanup names the daily cleanup of old operator cases and log
// lines on the due-work scheduler, and its saved row: keep it the same
// between versions.
const jobOperatorCleanup = "operator cases cleanup"

// registerDueJobs, in requests mode, puts what run's timers did on the
// due-work scheduler, each a server-wide job one copy runs at a time:
// the save of replays and the daily cleanups of raw history and of
// decisions, too costly to run per change. Everything else that was on a
// timer is written when it changes (see requests).
func (p *persister) registerDueJobs() {
	d := p.app.Due
	if d == nil {
		return
	}
	for _, j := range []duework.Job{
		{Name: "save replays", Run: func(ctx context.Context, _ string, now time.Time) (time.Time, error) {
			p.safeSave(ctx)
			return now.Add(saveEvery), nil
		}},
		{Name: "raw history cleanup", Run: func(ctx context.Context, _ string, now time.Time) (time.Time, error) {
			p.cleanRaw(ctx)
			return now.Add(rawCleanupEvery), nil
		}},
		{Name: jobDecisionsCleanup, Run: func(ctx context.Context, _ string, now time.Time) (time.Time, error) {
			return now.Add(rawCleanupEvery), p.cleanDecisions(ctx)
		}},
		{Name: jobOperatorCleanup, Run: func(ctx context.Context, _ string, now time.Time) (time.Time, error) {
			return now.Add(rawCleanupEvery), p.cleanOperatorCases(ctx)
		}},
	} {
		if err := d.Register(j); err != nil {
			p.log.Warn("database: couldn't schedule a background job; it runs only at shutdown", "job", j.Name, "err", err)
		}
	}
}

// run writes events every flushEvery, a change of settings or access keys
// saveSoon after it, and replays every saveEvery, until ctx ends (the
// shutdown save is the caller's). While the database hasn't been reached,
// it tries every minute.
func (p *persister) run(ctx context.Context) {
	// Notifications are made from events on this copy and saved in the
	// database (#858).
	go safe.Restart(ctx, "notifications", p.app.WatchNotifications)
	if p.requests {
		// No timer: see requests.
		p.registerDueJobs()
		<-ctx.Done()
		return
	}
	retry := time.NewTicker(time.Minute)
	defer retry.Stop()
	t := time.NewTicker(saveEvery)
	defer t.Stop()
	f := time.NewTicker(flushEvery)
	defer f.Stop()
	raw := time.NewTimer(rand.N(time.Hour) + time.Minute)
	defer raw.Stop()
	// A change is written a moment later, so a burst of changes is one write.
	soon := time.NewTimer(saveSoon)
	soon.Stop()
	for {
		select {
		case <-p.kicks:
			soon.Reset(saveSoon)
		case <-soon.C:
			p.safeFlush(ctx)
		case <-f.C:
			p.safeFlush(ctx)
		case <-t.C:
			p.safeSave(ctx)
		case <-raw.C:
			go safe.Step(ctx, "raw history cleanup", func() { p.cleanRaw(ctx) })
			// The decisions' daily cleanup rides the same daily timer (no
			// timer of its own); in requests mode it is a due-work job.
			go safe.Step(ctx, jobDecisionsCleanup, func() { _ = p.cleanDecisions(ctx) })
			go safe.Step(ctx, jobOperatorCleanup, func() { _ = p.cleanOperatorCases(ctx) })
			raw.Reset(rawCleanupEvery)
		case <-retry.C:
			p.mu.Lock()
			ready := p.db != nil && p.loaded && p.tokensRead
			p.mu.Unlock()
			if !ready {
				p.safeSave(ctx)
			}
		case <-ctx.Done():
			return
		}
	}
}

// cleanRaw is the daily cleanup of raw history older than
// retention.raw_days (store.DB.CleanupRaw), run apart from the flush so a
// large first cleanup never holds it up. Only one runs at a time here, and
// one server copy at a time overall. It logs how many rows went, and once
// the events table is over 5 GB, says so and names the setting.
func (p *persister) cleanRaw(ctx context.Context) {
	if !p.cleaning.CompareAndSwap(false, true) {
		return
	}
	defer p.cleaning.Store(false)
	db := p.conn.Load()
	if db == nil {
		return
	}
	days := p.app.Config.Retention.RawDays
	if days <= 0 {
		days = config.DefaultRawDays
	}
	r, err := db.CleanupRaw(ctx, p.now(), time.Duration(days)*24*time.Hour)
	if r.Events+r.Starts+r.Usage > 0 {
		p.log.Info("database: deleted raw history past retention.raw_days", "days", days, "events", r.Events, "starts", r.Starts, "usage_rows", r.Usage)
	}
	if err != nil {
		if ctx.Err() == nil {
			p.log.Warn("database: couldn't delete old raw history; will try again tomorrow", "err", err)
		}
		return
	}
	if r.EventsBytes > store.EventsSizeWarn {
		p.log.Warn("database: the events table is over 5 GB; to make it smaller, lower retention.raw_days in the server's .mergepace.yml (now "+strconv.Itoa(days)+" days; the least is "+strconv.Itoa(config.MinRawDays)+")", "events_bytes", r.EventsBytes)
	}
}

// cleanDecisions is the daily cleanup of decisions (store.DB.CleanDecisions:
// struck ones past their 400 days, and past 5,000 per repository). Two
// copies running it at once delete each row once. It logs how many went,
// never their text; a failure is logged, returned (so the due-work job
// backs off) and tried again at the next run.
func (p *persister) cleanDecisions(ctx context.Context) error {
	return p.cleanDaily(ctx, "old decisions", (*store.DB).CleanDecisions)
}

// cleanDaily runs one daily delete for the due-work jobs: it logs how many
// rows went (what names them, never their text), logs a failure, and returns
// it so the job backs off.
func (p *persister) cleanDaily(ctx context.Context, what string, del func(*store.DB, context.Context, time.Time) (int64, error)) error {
	db := p.conn.Load()
	if db == nil {
		return nil
	}
	n, err := del(db, ctx, p.now())
	if n > 0 {
		p.log.Info("database: deleted "+what, "rows", n)
	}
	if err != nil && ctx.Err() == nil {
		p.log.Warn("database: couldn't delete "+what+"; will try again", "err", err)
	}
	return err
}

// cleanOperatorCases is the daily cleanup of old operator cases and log
// lines (store.DB.CleanOperatorCases), so a quiet server, where no case
// opens and no line is saved, drops them too. Two copies running it at once
// delete each row once. It logs how many went, never their text; a failure
// is logged, returned (so the due-work job backs off) and tried again at
// the next run.
func (p *persister) cleanOperatorCases(ctx context.Context) error {
	return p.cleanDaily(ctx, "old operator cases and log lines", (*store.DB).CleanOperatorCases)
}

// pruneDue runs deletes in order, once pruneEvery has passed since *last
// (under mu), stopping at the first that fails. *last moves only when all
// of them worked: a failing one is tried again at the next flush, and each
// group is kept on its own, so one failing doesn't run another on every
// flush.
func (p *persister) pruneDue(ctx context.Context, last *time.Time, what string, deletes ...func(context.Context, time.Time) (int64, error)) {
	now := p.now()
	if now.Sub(*last) < pruneEvery {
		return
	}
	for _, del := range deletes {
		if _, err := del(ctx, now); err != nil {
			p.log.Warn("database: couldn't delete old "+what+"; will try again", "err", err)
			return
		}
	}
	*last = now
}

// safeFlush is one flush with a time limit, as safeSave.
func (p *persister) safeFlush(ctx context.Context) { p.safeStep(ctx, p.flush) }

// safeSave is one save with a time limit; a panic in it is logged and counted
// (the save's lock is released by its defer), and the next save goes on.
func (p *persister) safeSave(ctx context.Context) { p.safeStep(ctx, p.save) }

// safeStep runs step (a flush or a save) with a 30-second time limit, a
// panic in it logged and counted, then finishAgain.
func (p *persister) safeStep(ctx context.Context, step func(context.Context)) {
	safe.Step(ctx, "saving", func() {
		c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		step(c)
	})
	p.finishAgain()
}

// finishAgain, in requests mode, makes the write a kickAgain asked for
// during a save or flush that no writeNow runs (the scheduler's), so it
// isn't left in memory. Always mode's loop reads the ask itself.
func (p *persister) finishAgain() {
	if p.requests && p.againNow() {
		p.safeFlush(context.Background())
	}
}

// Filling in repository IDs (#389): rows saved before IDs were kept get the
// ID of the repository at their name now, once.
const (
	fillPause   = 200 * time.Millisecond // between two lookups, so they are spread over time
	fillStartIn = time.Minute            // at most, at random, before the first run
	fillRetry   = 10 * time.Minute       // after a run that stopped early
	// fillSkippedRetry is the wait after runs that only skipped names
	// (their lookups were refused, often for good: SAML, 451), so such
	// names are asked about, and warned about, less often.
	fillSkippedRetry = time.Hour
	fillRun          = 2 * time.Hour // longest run (10,000 names at fillPause take about 35 minutes)
	fillSyncEvery    = 2 * time.Minute
)

// fillIDs fills in, once the saved state has been read, the code host and
// repository ID of the settings, launchers and access keys saved before
// IDs were kept, in the database (store.FillRepoIDs) and then in memory, so
// memory carries the IDs the database got (fillRound). A name the code host
// doesn't have is marked gone, once: such rows are never filled in later.
// Lookups are spaced out (fillPause), at most 10,000 names a run, and runs
// follow each other while names are left and rows get filled in
// (fillRound); when they stop early (the
// code host or the database unreachable, or names skipped) they are tried
// again later, at random times on each server copy. It returns when
// everything is filled in or ctx ends.
//
// p.lookedUp, if not nil, is called once, after the first round that looked
// every name up, whatever the code host answered for each (store.FillRepoIDs
// returned nil or ErrFillSkipped), or at once when there's nothing to fill
// in with: the levels copy waits for it, not for fillIDs to return, since
// one name whose lookup keeps failing keeps fillIDs going for good.
func (p *persister) fillIDs(ctx context.Context) {
	signalled := false
	signal := func() {
		if p.lookedUp != nil && !signalled {
			signalled = true
			p.lookedUp()
		}
	}
	if p.idHost == "" || p.lookupID == nil {
		signal()
		return
	}
	wait := p.fillStartIn
	if wait <= 0 {
		wait = time.Duration(rand.Int64N(int64(fillStartIn)))
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = fillRetry/2 + time.Duration(rand.Int64N(int64(fillRetry)))
		db := p.conn.Load()
		p.mu.Lock()
		ready := db != nil && p.loaded && p.tokensRead
		p.mu.Unlock()
		if !ready {
			continue // the saved state isn't read yet: memory couldn't take the IDs
		}
		fill := func(ctx context.Context) (store.FillResult, error) {
			return db.FillRepoIDs(ctx, p.idHost, func(ctx context.Context, repo string) (string, error) {
				select {
				case <-ctx.Done():
					return "", ctx.Err()
				case <-time.After(fillPause):
				}
				return p.lookupID(ctx, repo)
			})
		}
		res, n, err := fillRound(ctx, fill, func(ctx context.Context) (int, error) { return p.syncIDs(ctx, db) }, fillSyncEvery)
		if res.Names > 0 || res.Skipped > 0 || n > 0 {
			p.log.Info("repository IDs filled in", "names", res.Names, "missing", res.Missing, "rows", res.Rows, "gone", res.Gone, "skipped", res.Skipped, "in_memory", n)
		}
		if ctx.Err() == nil && (err == nil || errors.Is(err, store.ErrFillSkipped)) {
			signal()
		}
		if err == nil {
			return
		}
		if res.Names == 0 && res.Skipped > 0 && errors.Is(err, store.ErrFillSkipped) {
			// Only refused names: ask, and warn, less often.
			wait = fillSkippedRetry/2 + time.Duration(rand.Int64N(int64(fillSkippedRetry)))
		}
		p.log.Warn("filling in repository IDs stopped; trying again later", "err", err)
	}
}

// fillRunNames is how many names one run of store.FillRepoIDs takes at
// most (its maxFillNames).
const fillRunNames = 10000

// fillRound runs fill (one run of store.FillRepoIDs, at most fillRunNames
// names) again while a run took as many names as it can and changed rows,
// so more names than one run takes are all filled in. It stops at a run
// that took fewer names (none are left), or changed no row (a name looked
// up whose rows can't be filled, such as access keys saved under another
// code host, mustn't make it run forever), or at an error other than
// skipped names (store.ErrFillSkipped). Each run changes rows only once
// each, so the round always ends. Each run
// has fillRun at most. copyIDs copies what the database got to memory
// (syncIDs), every syncEvery during a run and after each, so agents'
// tokens work soon after their rows are filled in. It returns the totals
// over the runs, how many rows copyIDs changed, and the last run's error.
func fillRound(ctx context.Context, fill func(context.Context) (store.FillResult, error), copyIDs func(context.Context) (int, error), syncEvery time.Duration) (store.FillResult, int, error) {
	var total store.FillResult
	var synced atomic.Int64
	for {
		rctx, cancel := context.WithTimeout(ctx, fillRun)
		stop := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			t := time.NewTicker(syncEvery)
			defer t.Stop()
			for {
				select {
				case <-stop:
					return
				case <-rctx.Done():
					return
				case <-t.C:
					if n, err := copyIDs(rctx); err == nil {
						synced.Add(int64(n))
					}
				}
			}
		}()
		res, err := fill(rctx)
		close(stop)
		wg.Wait()
		n, serr := copyIDs(rctx)
		cancel()
		synced.Add(int64(n))
		total.Names += res.Names
		total.Missing += res.Missing
		total.Rows += res.Rows
		total.Gone += res.Gone
		total.Skipped = res.Skipped // the last run's: the same names come back each run
		if err == nil {
			err = serr
		}
		full := res.Names+res.Skipped >= fillRunNames
		if !full || res.Rows+res.Gone == 0 || ctx.Err() != nil || (err != nil && !errors.Is(err, store.ErrFillSkipped)) {
			return total, int(synced.Load()), err
		}
	}
}

// syncIDs gives the settings and access keys in memory the repository IDs
// the database has for them, where memory has none yet. Access keys are
// brought up to date by Registry.Refresh, which reads only the keys
// changed since its last read (a fill marks the rows it changes). It
// reports how many settings and access keys changed.
func (p *persister) syncIDs(ctx context.Context, db *store.DB) (int, error) {
	n := 0
	if p.prefs != nil {
		saved, _, err := db.LoadSettings(ctx)
		if err != nil {
			return n, err
		}
		n += p.prefs.FillIDsFrom(saved)
	}
	if p.app.Issued == nil {
		return n, nil
	}
	k, err := p.app.Issued.RefreshCount(ctx, p.now())
	return n + k, err
}

// lookupRepoID is persister.lookupID through ids: a repository the code
// host doesn't have (deleted, or the app not installed) gives "" and no
// error, any other failure an error.
func lookupRepoID(ids *github.RepoIDs) func(ctx context.Context, repo string) (string, error) {
	return func(ctx context.Context, repo string) (string, error) {
		id, err := ids.Current(ctx, repo)
		if errors.Is(err, github.ErrNoRepo) {
			return "", nil
		}
		return id, err
	}
}

// fetchRepoID is RepoIDs.Fetch for gh: gh.RepoID, except that with the
// GitHub App a deleted repository, or one the app was removed from, fails
// before any request with ghapp.ErrNotInstalled (the app's installation
// lookup answered 404). That is the same answer as a 404 on the repository,
// so it gives github.ErrNoRepo: the fill marks the name gone once instead of
// stopping at it on every run.
func fetchRepoID(gh *github.Client) func(ctx context.Context, owner, name string) (string, error) {
	both := fetchRepoIDCreated(gh)
	return func(ctx context.Context, owner, name string) (string, error) {
		id, _, err := both(ctx, owner, name)
		return id, err
	}
}

// fetchRepoIDCreated is fetchRepoID with the repository's creation time
// (RepoIDs.FetchCreated), from the same answer.
func fetchRepoIDCreated(gh *github.Client) func(ctx context.Context, owner, name string) (string, time.Time, error) {
	return func(ctx context.Context, owner, name string) (string, time.Time, error) {
		id, created, err := gh.RepoIDCreated(ctx, owner, name)
		if errors.Is(err, ghapp.ErrNotInstalled) {
			return "", time.Time{}, github.ErrNoRepo
		}
		return id, created, err
	}
}

// ownTaskSources are the task sources of a server with a database (#249):
// GitHub's issues, read as without one, and Mergepace's own list over st,
// whose changes drop r's cached tasks at once. maxOpen gives a repository's
// most open tasks (nil, or 0, keeps 1,000).
func ownTaskSources(r *route.Router, log *events.Log, st route.OwnTaskStore, maxOpen func(repo string) int) []route.TaskSource {
	github := route.GitHubIssues{} // no Label: the router reads Src with the labels in force
	return []route.TaskSource{github, &route.Builtin{
		Store:      st,
		Invalidate: r.Invalidate,
		Events:     log,
		Others:     []route.TaskSource{github},
		MaxOpen:    maxOpen,
	}}
}

// ownTasksDB is Mergepace's own task list in the database
// (route.OwnTaskStore). Until the database is connected every call fails,
// so the list is neither read nor changed: a repository that turned it on
// gets no tasks until then rather than an incomplete list.
type ownTasksDB struct{ *store.DB }

// gitignoreReader reads a repository's root .gitignore for the Set up step
// "Repository files", with the ETag of the last read (setupcheck.RepoFilesInput).
func gitignoreReader(gh *github.Client) func(ctx context.Context, repo, etag string) (setupcheck.GitignoreRead, error) {
	return func(ctx context.Context, repo, etag string) (setupcheck.GitignoreRead, error) {
		owner, name, ok := strings.Cut(repo, "/")
		if !ok {
			return setupcheck.GitignoreRead{}, fmt.Errorf("%q is not owner/name", repo)
		}
		r, err := gh.ReadFileIfChanged(ctx, owner, name, ".gitignore", etag)
		return setupcheck.GitignoreRead{NotModified: r.NotModified, Found: r.Found, Body: r.Body, ETag: r.ETag}, err
	}
}

// handoffsDB is route.HandoffStore on the database the persister holds
// now; without one each call is an error: release_claim keeps no pushed
// branch, and none holds files.
type handoffsDB struct{ conn func() *store.DB }

func (d handoffsDB) SaveHandoff(ctx context.Context, repo string, h route.Handoff, keep time.Duration, most int) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SavePendingHandoff(ctx, store.PendingHandoff{Repo: repo, Task: h.Task, Branch: h.Branch, Why: h.Why,
		Agent: h.Agent, Paths: h.Paths, SavedAt: h.SavedAt}, keep, most)
}

func (d handoffsDB) Handoffs(ctx context.Context, repo string, most int) ([]route.Handoff, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	rows, err := db.PendingHandoffs(ctx, repo, most)
	if err != nil {
		return nil, err
	}
	out := make([]route.Handoff, len(rows))
	for i, h := range rows {
		out[i] = route.Handoff{Task: h.Task, Branch: h.Branch, Why: h.Why, Agent: h.Agent, Paths: h.Paths, SavedAt: h.SavedAt, LastError: h.LastError}
	}
	return out, nil
}

func (d handoffsDB) EndHandoff(ctx context.Context, repo, task string, through time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.EndPendingHandoff(ctx, repo, task, through)
}

// The interrupted tasks (route.InterruptedStore, #1467) are kept beside
// the hand-offs: a stopped run's branch is one, its task's state the other.
var _ route.InterruptedStore = handoffsDB{}

func (d handoffsDB) SaveInterrupted(ctx context.Context, repo string, st interrupted.Stop, keep time.Duration, most int) (interrupted.Stop, error) {
	return readOnDB(d.conn, func(db *store.DB) (interrupted.Stop, error) { return db.SaveInterrupted(ctx, repo, st, keep, most) })
}

func (d handoffsDB) InterruptedTasks(ctx context.Context, repo string, most int) ([]interrupted.Stop, error) {
	return readOnDB(d.conn, func(db *store.DB) ([]interrupted.Stop, error) { return db.InterruptedTasks(ctx, repo, most) })
}

func (d handoffsDB) EndInterrupted(ctx context.Context, repo, task string, through time.Time) error {
	_, err := readOnDB(d.conn, func(db *store.DB) (struct{}, error) { return struct{}{}, db.EndInterrupted(ctx, repo, task, through) })
	return err
}

// The accounts held for credits (dispatch.CreditStore, #1468): the
// dispatcher finds them on its launcherDB by a type assertion, so this
// keeps a changed signature from turning the hold off silently. Without a
// database every call fails, which stops the dispatcher's run (fail
// closed).
var _ dispatch.CreditStore = launcherDB{}

func (l launcherDB) CreditStops(ctx context.Context, repo string, since time.Time) ([]interrupted.AccountHold, error) {
	return readOnDB(l.conn.Load, func(db *store.DB) ([]interrupted.AccountHold, error) { return db.CreditStops(ctx, repo, since) })
}

func (l launcherDB) HoldAccount(ctx context.Context, h interrupted.AccountHold) (interrupted.AccountHold, error) {
	return readOnDB(l.conn.Load, func(db *store.DB) (interrupted.AccountHold, error) { return db.HoldAccount(ctx, h) })
}

func (l launcherDB) AccountHolds(ctx context.Context, accounts, launchers []string) ([]interrupted.AccountHold, error) {
	return readOnDB(l.conn.Load, func(db *store.DB) ([]interrupted.AccountHold, error) {
		return db.AccountHolds(ctx, accounts, launchers)
	})
}

func (l launcherDB) TakeAccountTry(ctx context.Context, account interrupted.AccountKey, since, prev, now time.Time) (bool, error) {
	return readOnDB(l.conn.Load, func(db *store.DB) (bool, error) { return db.TakeAccountTry(ctx, account, since, prev, now) })
}

func (l launcherDB) FreeAccount(ctx context.Context, account interrupted.AccountKey, since, at time.Time) (bool, error) {
	return readOnDB(l.conn.Load, func(db *store.DB) (bool, error) { return db.FreeAccount(ctx, account, since, at) })
}

func (l launcherDB) NoteAccountAnswer(ctx context.Context, account interrupted.AccountKey, since time.Time, a interrupted.Answer) error {
	_, err := readOnDB(l.conn.Load, func(db *store.DB) (struct{}, error) { return struct{}{}, db.NoteAccountAnswer(ctx, account, since, a) })
	return err
}

func (l launcherDB) NoteAccountLaunchers(ctx context.Context, account interrupted.AccountKey, since time.Time, ids []string) error {
	_, err := readOnDB(l.conn.Load, func(db *store.DB) (struct{}, error) {
		return struct{}{}, db.NoteAccountLaunchers(ctx, account, since, ids)
	})
	return err
}

// repoListsDB is each person's saved list of repositories
// (web.RepoListStore, #6276). Until the database is connected every call
// fails: lists are kept in memory only.
type repoListsDB struct{ conn func() *store.DB }

var _ web.RepoListStore = repoListsDB{}

// open is the connected database, or errNoDB.
func (d repoListsDB) open() (*store.DB, error) {
	if db := d.conn(); db != nil {
		return db, nil
	}
	return nil, errNoDB
}

func (d repoListsDB) SaveRepoList(ctx context.Context, key string, repos []string, readAt time.Time) error {
	db, err := d.open()
	if err != nil {
		return err
	}
	return db.SaveRepoList(ctx, key, repos, readAt)
}

func (d repoListsDB) RepoList(ctx context.Context, key string) ([]string, time.Time, bool, error) {
	db, err := d.open()
	if err != nil {
		return nil, time.Time{}, false, err
	}
	return db.RepoList(ctx, key)
}

func (d repoListsDB) DeleteRepoList(ctx context.Context, key string) error {
	db, err := d.open()
	if err != nil {
		return err
	}
	return db.DeleteRepoList(ctx, key)
}

// launcherDB saves the failing jobs' log ends read for a head (#6640):
// without it, web's type assertion fails, no log is read, and a CI fixer's
// start_info says it has none.
var _ web.StartLogStore = launcherDB{}

// SaveStartLogs saves head's failing jobs' log ends (store.DB).
func (l launcherDB) SaveStartLogs(ctx context.Context, repo, head string, logs []store.StartLog, now time.Time) error {
	db, err := l.db()
	if err != nil {
		return err
	}
	return db.SaveStartLogs(ctx, repo, head, logs, now)
}

// StartLogs reads what SaveStartLogs saved for head (store.DB).
func (l launcherDB) StartLogs(ctx context.Context, repo, head string) ([]store.StartLog, bool, error) {
	db, err := l.db()
	if err != nil {
		return nil, false, err
	}
	return db.StartLogs(ctx, repo, head)
}

// noRunAppsDB keeps, per repository, the apps whose check suites stay
// queued with no check runs (github.NoRunNotes, #169), keyed by the git
// host as alertMarksDB. Until the database is connected every call fails:
// no app is noted, so every empty suite is waited for as before.
type noRunAppsDB struct {
	conn func() *store.DB
	host string
	now  func() time.Time // the server's clock: when an app is noted
}

var _ github.NoRunNotes = noRunAppsDB{}

func (n noRunAppsDB) NoRunApps(ctx context.Context, repo string) ([]github.NoRunApp, error) {
	db := n.conn()
	if db == nil {
		return nil, errNoDB
	}
	list, err := db.NoRunApps(ctx, n.host, repo)
	if err != nil {
		return nil, err
	}
	out := make([]github.NoRunApp, 0, len(list))
	for _, a := range list {
		out = append(out, github.NoRunApp{ID: a.ID, Slug: a.Slug, Name: a.Name})
	}
	return out, nil
}

func (n noRunAppsDB) NoteNoRunApps(ctx context.Context, repo string, apps []github.NoRunApp) error {
	db := n.conn()
	if db == nil {
		return errNoDB
	}
	list := make([]store.NoRunApp, 0, len(apps))
	for _, a := range apps {
		list = append(list, store.NoRunApp{ID: a.ID, Slug: a.Slug, Name: a.Name})
	}
	return db.NoteNoRunApps(ctx, n.host, repo, list, n.now())
}

func (n noRunAppsDB) ClearNoRunApps(ctx context.Context, repo string, apps []int64) error {
	db := n.conn()
	if db == nil {
		return errNoDB
	}
	return db.ClearNoRunApps(ctx, n.host, repo, apps)
}

var _ route.FlakyQuietStore = quarantineDB{}

// QuietTests reads repo's quarantined tests with their saved runs on the
// default branch, writing nothing (#332).
func (d quarantineDB) QuietTests(ctx context.Context, repo string) ([]route.FlakyQuiet, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	rows, err := db.Quarantined(ctx, repo, route.QuarantineMax)
	if err != nil {
		return nil, err
	}
	out := make([]route.FlakyQuiet, 0, len(rows))
	for _, q := range rows {
		out = append(out, route.FlakyQuiet{Test: q.Test, Job: q.Job, Issue: q.Issue, Since: q.QuietSince(), Runs: q.QuietRuns})
	}
	return out, nil
}

// NoteJobRun is route.FlakyQuietStore on the database (#331).
func (d quarantineDB) NoteJobRun(ctx context.Context, repo, job string, run int64, passed bool, at time.Time) ([]route.FlakyQuiet, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	rows, err := db.NoteQuarantineJob(ctx, repo, job, run, passed, at)
	if err != nil {
		return nil, err
	}
	out := make([]route.FlakyQuiet, 0, len(rows))
	for _, q := range rows {
		out = append(out, route.FlakyQuiet{Test: q.Test, Job: q.Job, Issue: q.Issue, Since: q.QuietSince(), Runs: q.QuietRuns})
	}
	return out, nil
}

// plannerTasksDB keeps the tasks Mergepace writes for planner starts in the
// database (route.PlannerTaskStore, #625). Until the database is connected
// every call fails: no such task counts, and none is written.
type plannerTasksDB struct{ conn func() *store.DB }

func plannerTask(p store.PlannerTask) route.PlannerTask {
	return route.PlannerTask{Start: p.Start, Role: p.Role, Title: p.Title, Key: p.Key, Ref: p.Ref}
}

func (d plannerTasksDB) PlannerTasks(ctx context.Context, repo string, refs []string) (map[string]route.PlannerTask, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	rows, err := db.PlannerTasks(ctx, repo, refs)
	if err != nil {
		return nil, err
	}
	out := make(map[string]route.PlannerTask, len(rows))
	for ref, p := range rows {
		out[ref] = plannerTask(p)
	}
	return out, nil
}

func (d plannerTasksDB) SavePlannerTask(ctx context.Context, repo, start, title, key string, at time.Time) (route.PlannerTask, error) {
	db := d.conn()
	if db == nil {
		return route.PlannerTask{}, errNoDB
	}
	p, err := db.SavePlannerTask(ctx, repo, start, title, key, at)
	switch {
	case errors.Is(err, store.ErrNotPlannerStart):
		return route.PlannerTask{}, route.ErrNotPlannerStart
	case errors.Is(err, store.ErrPlannerTaskLimit):
		return route.PlannerTask{}, route.ErrPlannerTaskLimit
	case errors.Is(err, store.ErrPlannerTitleTaken):
		return plannerTask(p), route.ErrPlannerTitleTaken
	case err != nil:
		return route.PlannerTask{}, err
	}
	return plannerTask(p), nil
}

func (d plannerTasksDB) SetPlannerTaskRef(ctx context.Context, repo, start, title, ref string, at time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SetPlannerTaskRef(ctx, repo, start, title, ref, at)
}

func (d plannerTasksDB) EditPlannerTaskText(ctx context.Context, repo, ref, oldKey, newKey string, at time.Time) (bool, error) {
	db := d.conn()
	if db == nil {
		return false, errNoDB
	}
	return db.EditPlannerTaskText(ctx, repo, ref, oldKey, newKey, at)
}

// previewsDB is the deploy facts' store with the previews of pull
// requests' commits (#1523, internal/deploy/preview.go): deploy.PreviewStore and the
// dispatcher's read of several at once.
type previewsDB struct{ deployDB }

var _ deploy.PreviewStore = previewsDB{}

func (d previewsDB) Preview(ctx context.Context, repo, commit string) (deploy.Preview, bool, error) {
	db := d.conn()
	if db == nil {
		return deploy.Preview{}, false, errNoDB
	}
	return db.Preview(ctx, repo, commit)
}

func (d previewsDB) Previews(ctx context.Context, repo string, commits []string) (map[string]deploy.Preview, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	return db.Previews(ctx, repo, commits)
}

func (d previewsDB) SavePreview(ctx context.Context, p deploy.Preview) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SavePreview(ctx, p)
}

// branchPushesDB keeps what each repository was told about the settings
// that became on by default (newdefaults.Store, #1916); until the database
// is connected every call fails, and nothing on only by default writes.
var _ newdefaults.Store = branchPushesDB{}

func (d branchPushesDB) NewDefaultsTold(ctx context.Context, repo string) ([]newdefaults.Told, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	return db.NewDefaultsTold(ctx, repo)
}

func (d branchPushesDB) TellNewDefault(ctx context.Context, repo, setting string, at time.Time) (newdefaults.Told, error) {
	db := d.conn()
	if db == nil {
		return newdefaults.Told{}, errNoDB
	}
	return db.TellNewDefault(ctx, repo, setting, at)
}

func (d branchPushesDB) AnswerNewDefaults(ctx context.Context, repo string, settings []string, answer string, at time.Time) (int, error) {
	db := d.conn()
	if db == nil {
		return 0, errNoDB
	}
	return db.AnswerNewDefaults(ctx, repo, settings, answer, at)
}

// installWaitsDB is web.InstallWaitStore on the database, once connected.
type installWaitsDB struct{ conn func() *store.DB }

func (d installWaitsDB) SaveInstallWait(ctx context.Context, w store.InstallWait) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SaveInstallWait(ctx, w)
}

func (d installWaitsDB) InstallWaitOf(ctx context.Context, userID int64, since time.Time) (store.InstallWait, bool, error) {
	db := d.conn()
	if db == nil {
		return store.InstallWait{}, false, errNoDB
	}
	return db.InstallWaitOf(ctx, userID, since)
}

func (d installWaitsDB) SetInstallWaitAccount(ctx context.Context, userID int64, asked time.Time, account string) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SetInstallWaitAccount(ctx, userID, asked, account)
}

func (d installWaitsDB) DropInstallWait(ctx context.Context, userID int64) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.DropInstallWait(ctx, userID)
}
