package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/attachments"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/codehost/githubhost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/hosthooks"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/jobwatch"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/proposals"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/weakspot/keep"
	"github.com/mergepace/mergepace/internal/web"
)

// useDatabaseMu keeps two concurrent builds from both registering what
// useDatabase registers for the whole process.
var useDatabaseMu sync.Mutex

// serverInputs is everything one server copy is built from. runServe reads
// them from the environment and the flags; a test gives its own, so a copy
// can be built without a listener, signals or the process environment.
type serverInputs struct {
	Cfg         config.Config
	File        web.SettingsFile // the settings file that was read, shown on the settings page
	DatabaseURL string           // empty: no database
	StatePath   string           // the claims file, used only without a database
	Now         func() time.Time // nil: time.Now
	GH          *github.Client
	App         *ghapp.App // nil without the GitHub App
	Log         *slog.Logger
	Getenv      func(string) string // nil: os.Getenv
	Hosted      bool
	Background  duework.Mode
	SignIn      *auth.Sessions // nil without GitHub sign-in
	UIToken     string
}

// serverParts is a wired server copy: the pieces a caller drives. Nothing
// in it runs until Start.
type serverParts struct {
	App       *web.Server
	Handler   http.Handler // the pages and API, with POST /internal/tick
	Router    *route.Router
	Persister *persister         // nil without a database
	Due       *duework.Scheduler // the due-work runner (nil without a database)
	Leases    *lease.Store
	GH        *github.Client
	Setup     *setupcheck.Runner    // the Setup checks (nil without the GitHub App)
	Answers   *github.StoredAnswers // the git host's kept answers (nil without a database)
	Log       *slog.Logger

	starts                                   []func()
	ghCalls                                  *github.CallCounts
	dispDone, setupDone, statsDone, jobsDone chan struct{}
}

// Start runs the loops the copy was built with, until the context given to
// buildServer ends: in requests mode almost none, since the due-work
// scheduler runs the jobs from the tick and from requests.
func (p *serverParts) Start() {
	for _, f := range p.starts {
		f()
	}
	p.starts = nil
}

// buildServer wires one server copy from in: the same wiring main serves
// with, and the tests build copies from. It opens the database (when
// in.DatabaseURL is set) but starts no listener, no signal handler and no
// timer or loop: those start in Start, which runServe calls. ctx is how
// long the loops started by Start run.
func buildServer(ctx context.Context, in serverInputs) (*serverParts, error) {
	if in.Now == nil {
		in.Now = time.Now
	}
	if in.Getenv == nil {
		in.Getenv = os.Getenv
	}
	cfg, file, gh, ghApp := in.Cfg, in.File, in.GH, in.App
	report := problemsFrom(in.Getenv, in.Now, in.Log) // issues for the server's own errors
	report.watchCrashes()
	log := report.watch
	hosted, background, signIn, uiToken := in.Hosted, in.Background, in.SignIn, in.UIToken
	var starts []func()
	later := func(f func()) { starts = append(starts, f) }
	// The code host must be a listed host (#5081): its config ID is the host
	// every saved row is keyed by, read once here.
	hostID, err := serverHost(cfg, gh.Host())
	if err != nil {
		return nil, err
	}
	log.Info("hosts", "listed", hostsSummary(cfg))
	if ghApp != nil {
		// Read each repository with its own installation's token.
		gh.RepoToken = ghApp.RepoToken
		ghApp.Limits = gh // the App's own calls share the client's limits and counts (#590)
		log.Info("running as GitHub App", "app_id", ghApp.ID)
	}
	gh.Log = log // rate limits and the hourly call counts (#572, #573)
	app, err := web.New(gh, cfg, log)
	if err != nil {
		return nil, err
	}
	app.App = ghApp
	app.Now = in.Now
	app.Launch.Presses = pressesFor(cfg, in.Now)
	app.SettingsFile = file
	if ghApp != nil {
		// The status issue, where a repository's own .mergepace.yml turns
		// it on: only issues the App itself opened are its own.
		app.RepoFiles = gh
		app.StatusIssues = github.IssueWriter{C: gh, Author: appLogin(ghApp)}
	}
	app.Commit = version
	app.WebhookSecret = in.Getenv("MERGEPACE_WEBHOOK_SECRET")
	if err := checkWebhookSecret(app.WebhookSecret); err != nil {
		return nil, err
	}
	app.WebhookSecretOld = in.Getenv("MERGEPACE_WEBHOOK_SECRET_OLD")
	if err := checkOldWebhookSecret(app.WebhookSecret, app.WebhookSecretOld); err != nil {
		return nil, err
	}
	leases, err := lease.Open(in.StatePath)
	if err != nil {
		return nil, err
	}
	prefs := &settings.Store{Base: cfg}
	app.Settings = prefs
	// Repository IDs (#389): tokens, launchers and settings are for the
	// repository with an ID, not whichever has the name now. Tokens and
	// settings are refused while the ID can't be read (fail closed).
	if gh.Host() != "" {
		app.RepoIDs = &github.RepoIDs{Fetch: fetchRepoID(gh), FetchCreated: fetchRepoIDCreated(gh)}
		app.Issued.CurrentID = app.CurrentRepoID
		prefs.CurrentID = app.CurrentRepoID
	}
	// A connection never serves a public repository (#980): whether one
	// is public is read fresh from the code host when "may serve" is
	// saved; an error refuses it.
	app.RepoPublic = func(ctx context.Context, repo string) (bool, error) {
		owner, name, _ := strings.Cut(repo, "/")
		r, err := gh.GetRepo(ctx, owner, name)
		if err != nil {
			return false, err
		}
		return !r.Private, nil
	}
	// Each repository's settings are those of the repository with its
	// current ID (routerConfig).
	configFor := routerConfig(prefs, app.RepoIDs != nil, app.CurrentRepoID)
	app.Router = &route.Router{Src: gh, Leases: leases, Config: cfg, ConfigFor: configFor, Now: in.Now, RiskyPaths: app.RiskyPaths, Events: app.Events, Log: log}
	if ghApp != nil {
		// Mergepace's own account: an issue it opened for a planner start
		// counts as a task only as route/plannertasks.go says (#625).
		app.Router.SelfLogin = appLogin(ghApp)
	}
	// Only reviews the merge rules count end a pull request's wait for a
	// reviewer in the pace signals (#1647).
	app.Router.ReviewCounts = app.PaceReviewCounts
	// The board counts an agent's pull request as the dispatcher does (#2522).
	app.Router.AgentPull = app.AgentPull
	// A hand-off's pull request, opened by Mergepace's App, is its
	// builder's to claim and fix (#6643).
	app.Router.ListedPull = app.HandoffAppPull
	app.Router.Trains = app.PaceTrains
	// ci.rerun_failed_on_main may also be turned on in a repository's own
	// .mergepace.yml (the server's file through configFor).
	app.Router.RerunOn = app.RerunFailedOnMain
	// Where nobody chose them, the three re-runs are on by default where
	// agents may take tasks and the code host lets Mergepace write to CI,
	// once the repository was told (#1918).
	app.Router.RerunByDefault = app.RerunByDefault
	// handoff.open_pull_request and agents.authors in a repository's own
	// .mergepace.yml count too (#6598).
	app.Router.RepoFile = app.RepoFileSettings
	// A re-run the code host refuses as not allowed is noted for Setup's
	// row, and cleared by the next one it accepts (#4307).
	app.Router.RerunRefused = app.RerunRefused
	// The merge ceiling of the pace measures the last 7 days' merges from the
	// stats rows (none without a database: today's pace).
	app.Router.MergedPulls = web.MergedPulls(func() web.UsageStore { return app.Usage })
	// A label launcher's label counts as taken while the
	// launcher exists (#1014).
	app.Router.LauncherLabels = launcherLabels(storeLaunchers(app), in.Now, log)
	// Claims taken and ended go to the event log, and kick the dispatcher
	// (disp is set below when it runs; nil kicks nothing).
	var disp *dispatchKicker
	leases.OnEvent = claimEvents(app, func() *dispatchKicker { return disp })
	app.APIToken = in.Getenv("MERGEPACE_API_TOKEN")
	// Go's profiles at /debug/pprof/, for this key only (never logged).
	app.DebugToken = in.Getenv("MERGEPACE_DEBUG_TOKEN")
	// MERGEPACE_TOKEN_KEY's keys: access keys, the connector and the
	// sealed secrets derive theirs from it; during a rotation the previous
	// value (MERGEPACE_TOKEN_KEY_OLD) still opens and checks what it made.
	keys, err := readTokenKeys(in.Getenv("MERGEPACE_TOKEN_KEY"), in.Getenv("MERGEPACE_TOKEN_KEY_OLD"))
	if err != nil {
		return nil, err
	}
	if keys.signer != nil {
		app.Tokens = keys.signer
		// Launcher secrets are sealed with it too (the launcher API).
		app.Launch.Sealer = keys.sealer
	}
	switch {
	case keys.sameOld:
		log.Warn("MERGEPACE_TOKEN_KEY_OLD is the same as MERGEPACE_TOKEN_KEY, so there is nothing to rotate: remove MERGEPACE_TOKEN_KEY_OLD")
	case keys.rotating() && in.DatabaseURL == "":
		// Without a database nothing sealed is kept: nothing to move, so
		// Today tells server admins at once (#4547).
		log.Info(rotationFinished)
		app.RotationLeft = func() string { return tokenKeyOld }
	case keys.rotating():
		log.Info("MERGEPACE_TOKEN_KEY is being rotated: saved secrets move onto the new key in the background, and Mergepace says when MERGEPACE_TOKEN_KEY_OLD can be removed")
	}
	// The MCP connector needs sign-in, the GitHub App and a signing key.
	if signIn != nil && ghApp != nil && app.Tokens != nil {
		app.OAuth = oauth.NewWithOld(signIn.PublicURL(), keys.root, keys.old)
		signIn.ForConnector(app.OAuth)
		// The consent page says what the connector's tools let an app do,
		// in the person's saved repositories (#1799).
		app.OAuth.Words = web.ConsentWords(app)
		log.Info("MCP connector is on", "url", app.OAuth.Resource())
	}
	switch {
	case app.APIToken == "" && app.Tokens == nil:
		log.Info("agent API is off; set MERGEPACE_TOKEN_KEY (per-repository access keys) or MERGEPACE_API_TOKEN to turn it on")
	case app.APIToken != "" && ghApp != nil:
		log.Warn("MERGEPACE_API_TOKEN works on every installed repository (allowed by MERGEPACE_ALLOW_SHARED_TOKEN); it can't approve pull requests and must name the repository when listing claims; prefer per-repository access keys (MERGEPACE_TOKEN_KEY)")
	}
	warnKeysWithoutDatabase(log, app.Tokens != nil, in.DatabaseURL)
	app.UIToken = uiToken
	app.Auth = signIn
	app.MoreSignIns.Hosts, app.MoreSignIns.Groups = hostSignIns(cfg, signIn, in.Getenv, log)
	app.DocSignIns = docSignIns(cfg, signIn, &sources.Default, in.Getenv, log)
	// Server settings show only to whoever runs the server (never on the
	// hosted one): see web.Server.serverAdmin.
	app.Hosted = hosted
	app.Background = background
	app.TickSecret = strings.TrimSpace(in.Getenv(tickSecretEnv))
	if msg := tickWarning(background, app.TickSecret); msg != "" {
		log.Warn(msg)
	}
	app.ServerAdmins = web.ParseServerAdmins(in.Getenv("MERGEPACE_SERVER_ADMINS"))
	// The worker container image "Add agents" offers (docs/worker-container.md):
	// a typo stops the server here rather than hiding the choice.
	if err := checkWorkerImage(app); err != nil {
		return nil, err
	}
	if signIn != nil {
		signIn.SetLog(log)
		log.Info("GitHub sign-in is on; the web password is not used", "public_url", signIn.PublicURL())
	}
	routes, err := app.Routes()
	if err != nil {
		return nil, err
	}

	// The database, when set, keeps replays across restarts and holds the
	// claims: they are read from it on every call, so every server copy
	// sees the same ones. It is opened and read before serving; if it can't
	// be reached, replays are served from memory and Mergepace keeps trying
	// in the background.
	var keeper *persister
	p := &serverParts{App: app, Log: log, GH: gh}
	// In requests mode (#4905) no loop of its own starts: every background
	// job is registered on the due-work scheduler, which a tick or a
	// request runs. In always mode the loops start as before.
	loops := loopStarter{mode: background, later: later}
	jobs := dueJobs{App: app, Leases: leases}
	var due *duework.Scheduler          // the due-work scheduler (nil without a database)
	var ghCalls *github.CallCounts      // saves the GitHub call counts (nil without a database)
	var ghAnswers *github.StoredAnswers // keeps GitHub's answers for conditional requests (nil without a database)
	if url := in.DatabaseURL; url != "" {
		keeper = &persister{url: url, leases: leases, prefs: prefs, app: app, log: log, now: in.Now, kicks: make(chan struct{}, 1)}
		if app.RepoIDs != nil {
			keeper.idHost, keeper.lookupID = hostID, lookupRepoID(app.RepoIDs)
			// A webhook reaches one copy: the IDs it drops are shared
			// through the database, and every copy reads them every few
			// seconds (#3163).
			app.RepoIDs.Shared = repoIDDropsDB{conn: keeper.conn.Load, host: hostID}
			later(func() {
				go safe.Restart(ctx, "repository ID drops", func(ctx context.Context) { app.RepoIDs.RunDrops(ctx, log) })
			})
		}
		prefs.Changed = keeper.kick
		// It registers the worker launcher kind once for the process, checking
		// first: two copies built at once (a test) must not both find it
		// missing.
		useDatabaseMu.Lock()
		useDatabase(app, keeper)
		useDatabaseMu.Unlock()
		makeTasksFromErrors(app, keeper.conn.Load, cfg, log)
		// Every copy saves its GitHub calls per installation and caller
		// about once a minute, at the hour's turn and when it stops, so
		// the Settings page sums them across copies and restarts (#3138).
		ghCalls = gh.KeepCalls(githubCallsDB{keeper.conn.Load}, "")
		later(func() { go safe.Restart(ctx, "github call counts", ghCalls.Run) })
		// GitHub's answers to reads are kept in the database too, so a new
		// copy asks with If-None-Match from the start and copies share
		// them (#3162).
		ghAnswers = gh.KeepAnswers(githubCacheDB{keeper.conn.Load})
		later(func() { go safe.Restart(ctx, "github answers cache", ghAnswers.Run) })
		// A commit's accounts and a pull request's changes at a head are
		// saved in the database too, so a restart or another copy doesn't
		// ask GitHub again (#3509).
		gh.KeepCommitFacts(commitFactsDB{keeper.conn.Load})
		// Each repository's recent CI runs and jobs, from the workflow run
		// and workflow job events, are kept in the database: while they
		// arrive, main's runs and the runner wait are read there instead of
		// asking GitHub, and copies share them (#3500).
		gh.KeepRuns(ciRunsDB{conn: keeper.conn.Load, host: hostID})
		// The same runs say which workflow files run on pull requests, so a
		// failing deploy alone starts no fixer (#304).
		app.Router.PullWorkflows = pullWorkflowsDB{conn: keeper.conn.Load, host: hostID}
		// Tasks given back as already done, and the reviewers' verdicts,
		// are kept in the database, so every server copy and a restart
		// hold the same tasks and start no second reviewer (#64).
		app.Router.AlreadyDone = alreadyDoneDB{keeper.conn.Load}
		// An alert webhook reaches one copy: the change is marked in the
		// database, so every copy reads the open alerts again before its
		// next merge decision instead of keeping "no alerts".
		gh.KeepAlertMarks(alertMarksDB{conn: keeper.conn.Load, host: hostID})
		// The apps whose check suites stay queued with no check runs in a
		// repository are noted in the database, so every copy and a
		// restart stop waiting for them on later commits (#169).
		gh.KeepNoRunApps(noRunAppsDB{conn: keeper.conn.Load, host: hostID, now: in.Now})
		// Each account's new pull requests and comments, from webhooks,
		// are counted in the database, so every copy counts every write
		// and a restart keeps them (#3377).
		app.CountAccountWritesIn(accountWritesDB{keeper.conn.Load})
		// Improvement proposals an improver run sends (#3408) are kept in
		// the database, so every copy lists the same ones and a restart
		// keeps them.
		app.Proposals = &proposals.Keeper{Store: proposalsDB{keeper.conn.Load}}
		// The helper's suggestions (the token report's) and the weekly run
		// are kept in the database too (#159).
		useTokenReport(app, keeper.conn.Load)
		// On a hosted server each organization's secrets are sealed with
		// its own key (#983), and those still sealed with the server key
		// are moved onto it, on one server copy at a time.
		useOrgKeys(app.Launch.Sealer, keeper.conn.Load, hosted)
		if hosted && app.Launch.Sealer != nil {
			reseal := newOrgReseal(func() orgSecretsDB {
				if db := keeper.conn.Load(); db != nil {
					return db
				}
				return nil
			}, app.Launch.Sealer, log)
			jobs.Reseal = func(ctx context.Context) { reseal.once(ctx) }
		}
		// During a rotation of MERGEPACE_TOKEN_KEY every copy moves what
		// is still sealed with the old key onto the new one, and saves the
		// answer (a server fact), which Today's Needs you shows server
		// admins (#4547). A start without MERGEPACE_TOKEN_KEY_OLD clears it.
		facts := func() serverFactsDB {
			if db := keeper.conn.Load(); db != nil {
				return db
			}
			return nil
		}
		if keys.rotating() {
			rotation := newTokenKeyReseal(func() resealDB {
				if db := keeper.conn.Load(); db != nil {
					return db
				}
				return nil
			}, keys.sealer, log)
			rotation.facts = facts
			app.RotationLeft = rotation.state.Left
			later(func() { go safe.Restart(ctx, "token key re-seal", rotation.run) })
		} else {
			later(func() { go forgetRotation(ctx, facts, time.Minute, sleepCtx, log) })
		}
		// The one due-work scheduler (#4899): background jobs register on
		// it, and the tick and, in requests mode, each request run them.
		var err error
		due, err = duework.New(dueWorkDB{keeper.conn.Load}, duework.Options{Holder: dueHolder(), Now: in.Now, Log: log})
		if err != nil {
			return nil, err
		}
		// UseDueWork, then the database for webhook work: in requests mode
		// a delivery's work is saved there, so it doesn't stall once the
		// CPU is throttled.
		if err := useDueWork(app, due, webhookWorkDB{keeper.conn.Load}); err != nil {
			return nil, err
		}
		watchJobs(due, app)
		routerStarts(app.Router, keeper)
		// Each task handed out carries its usage estimate, which the stats
		// worker keeps up to date (#305).
		if app.Router != nil {
			app.Router.Estimates = routerEstimates(keeper.conn.Load)
		}
		shareWaits(ctx, later, app, keeper.conn.Load, url, in.Getenv, background, log)
		if app.SignIns != nil { // shared by useDatabase (shareSignIns)
			jobs.SignIns = true
		}
		if k := app.MoreSignIns.Hooks; k != nil { // set by useDatabase too
			if err := registerHostHooks(k, due); err != nil {
				return nil, err
			}
		}
		disp = newDispatcher(app, launcherDB{keeper}, log)
		if disp != nil && background == duework.Requests {
			// No loop of its own: its backstop, launch and usage jobs run
			// on the scheduler, and an event brings one forward.
			disp.runner.Background = background
			disp.runner.Wake = func(job, repo string) { wakeJob(due, job, repo) }
			jobs.Runner, jobs.RunnerRepos = disp.runner, disp.Repos
		}
		sctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		keeper.start(sctx)
		cancel()
		later(func() { go keeper.run(ctx) })
		// The references the server and each repository list are read
		// and pinned, and kept in the database (#4540).
		keeper.refs = newReferenceReader(keeper.conn.Load, cfg.AgentReferences, log)
		// git references are read through the GitHub client, by each
		// repository's saved ID (#4994).
		if app.GitHub != nil {
			keeper.refs.readGitThrough(gitDocs{app.GitHub}, app.GitHub.Host())
		}
		// Pages of sources that read through a workspace's connection
		// (Confluence) are read through it, checked on every read (#1015).
		keeper.refs.readDocsThrough(app.Launch.Sealer, docSourceClient)
		// Connections made by signing in (Connect with Google) renew
		// their sign-in before a read, one at a time (#1256).
		renewDocSignIns(keeper.refs, app.DocSignIns, app.Launch.Sealer, log)
		// They stop when the person who signed in has no role left in the
		// workspace, checked before each read (#1366).
		keeper.refs.stopWhenSignerLeaves(web.DocLeaver(app))
		app.ReadDoc = func(ctx context.Context, r store.StoredReference) agentrules.Read {
			read, _ := keeper.refs.readReference(ctx, r)
			return read
		}
		later(func() { go safe.Restart(ctx, "references", keeper.refs.run) })
		// The one-time copy of today's settings into levels, and the
		// switch that reads them (#207), on with the pages (projects
		// design, build step 6; #210). The copy runs
		// once fillIDs' first round has looked every saved name up, so it
		// reads rows with the repository IDs they can get, even while a
		// name whose lookup keeps failing keeps fillIDs going.
		keeper.levels.on = levelsOn
		// Saves of the settings levels hold write the repository's level
		// as well as repo_settings from now on (#2810); decisions read
		// levels only once the switch above is on.
		app.UseLevels(keeper.readLevels, func() web.LevelsStore {
			if db := keeper.conn.Load(); db != nil {
				return db
			}
			return nil
		})
		// While the copy hasn't moved a repository's saved settings yet,
		// its settings levels hold are read-only, so the copy can't write
		// over a change made meanwhile.
		app.UseLevelsMoving(keeper.levelsMoving)
		lc := levelsCopy{base: cfg, host: hostID, getRepo: gh.GetRepo, pause: levelsCopyPause, version: version, log: log}
		lookedUp := make(chan struct{})
		keeper.lookedUp = func() { close(lookedUp) }
		later(func() { go keeper.fillIDs(ctx) })
		later(func() {
			go func() {
				select {
				case <-ctx.Done():
					return
				case <-lookedUp:
				}
				keeper.copyLevels(ctx, lc)
			}()
		})
		// The stats worker keeps the stats rows up to date, and re-reads
		// the stored 7-day reports on its timer. Without a database it
		// isn't started.
		sw := newStatsWorker(keeper.conn.Load, app.BudgetCountFor, app.Router, app.Events, func() {
			if keeper.ready() {
				app.RefreshReplays(0, 1)
			}
		}, log)
		// task_seen, the open list's read time and lost days come from
		// the router and the events log.
		if app.Router != nil {
			sw.OpenAt = app.Router.CachedOpenAt
			sw.ReadyRepos = app.Router.CachedTaskRepos
			sw.Ready = app.Router.CachedReadyTasks
			sw.Checks = app.Router.CachedTaskChecks
		}
		if app.Events != nil {
			sw.Record = app.Events.Add
			sw.LostDays = app.Events.LostDays
		}
		// Only the repository's own events count, not an older one's with
		// the same name (#481).
		sw.HistorySince = func(repo string) (time.Time, bool) { return web.HistorySince(app, repo) }
		// Auto suggestions are applied through the Rules page's saves.
		sw.Applier = app.SuggestApplier(suggestApplyDB(keeper.conn.Load))
		if background == duework.Requests {
			sw.Requests = true
			sw.OnKick = func(repo string) { wakeJob(due, stats.RepoJobName, repo) }
		}
		jobs.Stats = sw
		p.statsDone = loops.start(func() { safe.Restart(ctx, "stats", sw.Run) })
		// Projects deleted more than 30 days ago are removed for good,
		// about hourly, at a random time, on one server copy at a time
		// (#920).
		purge := newProjectPurge(func() projectPurger {
			if db := keeper.conn.Load(); db != nil {
				return db
			}
			return nil
		}, log)
		jobs.Purge = func(ctx context.Context) { purge.once(ctx) }
		// An organization's data is deleted 30 days after the app was
		// uninstalled from all its repositories, or at once when its owner
		// asks: the batches start every few minutes, at a random time, on
		// one server copy at a time, without waiting for a page view or a
		// delivery (#2008).
		jobs.OrgDeletes = true
		// Each pull request's merge rules check runs on one server copy at
		// a time, so its result is posted, and its merge tried, once.
		// After a settings change, one copy at a time queues each
		// repository's open pull requests for the check again.
		app.LockRechecks(func(ctx context.Context, repo string) (func(), bool, error) {
			db := keeper.conn.Load()
			if db == nil {
				return nil, false, errDatabaseNotOpen
			}
			l, ok, err := db.TryRecheckLock(ctx, repo)
			if !ok {
				return nil, false, err
			}
			return l.Unlock, true, nil
		})
		// Each "may merge" result is saved before it is posted, so the
		// recheck after a change finds it on any copy, after a restart too.
		app.KeepMergeYes(func() web.MergeYesStore {
			if db := keeper.conn.Load(); db != nil {
				return db
			}
			return nil
		})
		// What each check last posted is saved, so a restart or another
		// copy doesn't post an unchanged result again (#4008).
		app.KeepPostedChecks(func() web.PostedCheckStore {
			if db := keeper.conn.Load(); db != nil {
				return db
			}
			return nil
		})
		app.LockChecks(func(ctx context.Context, repo string, pr int) (func(), bool, error) {
			db := keeper.conn.Load()
			if db == nil {
				return nil, false, errDatabaseNotOpen
			}
			l, ok, err := db.TryCheckLock(ctx, repo, pr)
			if !ok {
				return nil, false, err
			}
			return l.Unlock, true, nil
		})
		// One leader copy per repository (#3953): its decisions are made
		// on the copy holding its leader lock; other copies pass it their
		// work through the database.
		app.LeadRepos(func(ctx context.Context, repo string) (web.LeadLock, bool, error) {
			db := keeper.conn.Load()
			if db == nil {
				return nil, false, errDatabaseNotOpen
			}
			l, ok, err := db.TryLeadLock(ctx, repo)
			if !ok {
				return nil, false, err // a nil interface, not a nil *store.RepoLock
			}
			return l, true, nil
		}, func() web.Handoffs {
			if db := keeper.conn.Load(); db != nil {
				return db
			}
			return nil
		})
	}

	if keeper == nil {
		disp = newDispatcher(app, nil, log) // logs why it's off
	}
	// The Setup checker keeps every installed repository's Setup rows fresh
	// for the Setup page. It needs the GitHub App.
	if ghApp != nil {
		// Whether CI runs on the merge queue's event (#4790): read by the
		// Setup check only while merge.queue names a queue, once per head
		// of the default branch, and saved; the Setup page reads the
		// saved answer.
		kept, tree := app.SetupTrees()
		queueCI := &github.WorkflowEvents{Client: gh, Kept: kept, Tree: tree}
		if keeper != nil {
			queueCI.Saved = mergeQueueFactsDB{keeper.conn.Load}
		}
		runner := &setupcheck.Runner{
			Host: &github.SetupReader{Client: gh, App: ghApp, Hook: &ghapp.Hook{App: ghApp}, AppID: ghApp.ID, Known: app,
				QueueCI: queueCI, QueueEvent: app.MergeQueueEvent},
			Settings: web.SetupSettings{Store: prefs, Now: in.Now, DB: func() setupcheck.Database {
				switch {
				case keeper == nil:
					return setupcheck.DatabaseNone
				case keeper.ready():
					return setupcheck.DatabaseOK
				}
				return setupcheck.DatabaseDown
			}},
			Log: log,
			Now: in.Now,
			// Each repository on its own pace, as the merge-check sweep's.
			Pace:   app.SetupPace,
			Hosted: hosted,
		}
		if app.Events != nil {
			runner.Events = setupcheck.LogEvents{Log: app.Events, StartedBy: settings.StartedBy}
		}
		// "Repository files": from the tree already kept, with the
		// instruction files the launcher kinds declare.
		ciRan := func(context.Context, string, string, time.Time) (bool, bool) { return false, false }
		if keeper != nil {
			ciRan = ciRunsDB{conn: keeper.conn.Load, host: hostID}.ranSince
		}
		runner.RepoFiles = app.SetupRepoFiles(githubhost.Host{}.Spec(), launcherSpecs(), gitignoreReader(gh), ciRan)
		// "deploy.workflow names a file the repository doesn't have", from
		// the saved deploy fact and the tree already kept.
		runner.DeployWorkflow = app.SetupDeployWorkflow()
		// "Agents report their usage", from the stored reports, as the
		// Setup page reads it.
		runner.Usage = app
		// Whether Mergepace's own check gets the merge queue's event
		// (#4791): read once for the server while a repository sets
		// merge.queue and nothing is saved, and again when GitHub says
		// the install accepted new permissions; never on a page view.
		ownEvents := &ghapp.OwnEvents{App: ghApp}
		if keeper != nil {
			ownEvents.Saved = appEventsDB{keeper.conn.Load}
		}
		app.Setup = setupWithQueue{Runner: runner, ci: queueCI, own: ownEvents, log: log}
		jobs.Setup = runner
		p.Setup = runner
		if due != nil {
			// The scheduler runs the checks: an event after a long quiet
			// wakes the repository's job, which checks it and goes on at
			// its pace (#5126).
			runner.Wake = func(repo string) { wakeJob(due, jobSetup, strings.ToLower(repo)) }
		}
		setupRun := func(ctx context.Context) {
			runner.Run(integration.WithPriority(integration.WithCaller(ctx, "setup checks"), integration.Background))
		}
		if keeper != nil {
			// Several server copies: the rows are saved in the database,
			// so every copy shows the same ones, and one copy at a time
			// checks the repositories (#1200), as a job (jobs.Setup).
			runner.Saved = setupSaved{db: keeper.conn.Load}
		} else {
			p.setupDone = loops.start(func() { safe.Restart(ctx, "setup checks", setupRun) })
		}
	}
	// The dispatcher starts agents (docs/design/launch/README.md); it stops
	// on shutdown, before the database closes.
	p.dispDone = make(chan struct{})
	later(func() {
		started := loops.dispatcher(disp, ctx)
		go func() { <-started; close(p.dispDone) }()
	})
	// The leads of this copy (#3953): kept, handed over on shutdown, and
	// the work other copies pass here taken (nothing without a database).
	later(func() { go app.RunLeader(ctx) })
	// The merge rules check on pull requests (needs the GitHub App).
	later(func() { go app.StartChecks(ctx) })
	// With a database, one copy at a time also re-checks the open agent pull
	// requests it reads from the code host, not only the ones it posted a
	// check on (#1200): a job of app.CheckJobs.
	if keeper != nil {
		// After a change that can change merge decisions (projects design,
		// "After a change: recheck open pull requests"): the copy that
		// saved it holds the "may merge" results posted there (saved in
		// the database by any copy) and queues the open pull requests
		// again at once; any copy takes what is left (a copy that stopped
		// halfway, a restart). Each copy also holds and rechecks results
		// decided on older settings (its own, and the saved ones).
		rechecker := &levels.Rechecker{Queue: keeper.recheckQueue, Scope: app.RecheckScope, Hold: app.HoldRepos, Requeue: app.RequeueRepos, Log: log,
			Requests: background == duework.Requests}
		if background == duework.Requests {
			// A save's recheck runs at once: its kick wakes the job (#5126).
			rechecker.Wake = func() { wakeJob(due, levels.RecheckJobName, "") }
		}
		keeper.rechecker.Store(rechecker)
		jobs.Rechecker = rechecker
		loops.start(func() { rechecker.Run(ctx) })
		later(func() { go app.RecheckStale(ctx) })
	}
	later(func() {
		var told operatorTold
		if keeper != nil {
			told = toldFor(app, keeper.conn.Load, log)
		}
		report.start(ctx, app.StatusIssues, keeper, cfg.Tasks.Label, due, told)
	})
	// The status issue (docs/design/ui, "When you're away"), on one server
	// copy at a time with a database, so two copies never open two issues.
	if keeper != nil {
		loops.keep(ctx, app.KeepStatusIssues)
	} else {
		later(func() { go app.KeepStatusIssues(ctx) })
	}
	// The daily digest (#155), sent by one server copy at a time; the
	// connections it is set in live in the database, so none without one.
	if keeper != nil {
		loops.keep(ctx, app.KeepDigests)
	}
	// The deploy fact and deploy_missing (#860), read by one server copy
	// at a time; the facts live in the database, so none without one.
	if keeper != nil {
		loops.keep(ctx, app.KeepDeployFacts)
	}
	// The token report (#159): a weekly job per repository, registered on
	// the due-work scheduler (one copy runs a repository's pair at a time);
	// the suggestions live in the database, so none without one.
	if keeper != nil {
		loops.keep(ctx, app.KeepTokenReports)
	}
	// The cases of server errors that stayed away close by themselves
	// (#736): a job on the due-work scheduler, woken when a case opens.
	if keeper != nil {
		loops.keep(ctx, keepErrorCases(due, keeper.conn.Load, toldFor(app, keeper.conn.Load, log), log))
		// GitHub's hourly limit running out (#2007): its admins are told at
		// once, and the operator's case closes when it is back.
		loops.keep(ctx, keepLimitOut(due, app, keeper.conn.Load, toldFor(app, keeper.conn.Load, log), log))
	}
	// Weak spots (docs/design/weakspots): one daily job for all copies, and
	// the counts each copy keeps in memory; the counts live in the
	// database, so none without one.
	if keeper != nil && cfg.WeakSpots.On() {
		loops.keep(ctx, keepWeakSpots(due, app, cfg, keeper.conn.Load, in.Getenv, log))
		loops.start(func() { savePresses(ctx, app.Launch.Presses, keep.Who(cfg), keeper.conn.Load, app.Now, log) })
	}
	// The fixes of an app's errors that time alone ends (quiet for two days,
	// or never deployed), and the tasks that wait for one: saved rows only.
	if d, ok := app.TaskHooks.(errorTasksDB); ok && keeper != nil {
		loops.keep(ctx, keepJob(due, jobErrorFixes, d.lookAtErrorFixes, log))
	}
	// Trials of "Mergepace tries changes and keeps what helps" (#553): a
	// job per repository on the due-work scheduler, reading saved facts
	// only; the trials live in the database, so none without one.
	if keeper != nil {
		loops.keep(ctx, web.KeepLearning(app, learnTrials(keeper.conn.Load)))
	}
	// Repository-owned keys whose maker lost admin start their grace
	// even when nobody uses them (#388): with a database, on one server
	// copy at a time (#920).
	sweepKeys := func(ctx context.Context) {
		app.SweepOwnedKeys(integration.WithPriority(integration.WithCaller(ctx, "key sweep"), integration.Background), time.Hour)
	}
	jobs.OwnedKeys = true
	if keeper == nil {
		later(func() { go sweepKeys(ctx) })
	}
	// Every server copy follows the access keys the others make and cancel
	// (a light read of what changed, every few minutes), so the claims
	// can tell who made another copy's key, and a launcher removed while
	// the database couldn't be written has its CI start keys cancelled
	// without anyone opening a page. Without a database it does nothing.
	later(func() { go app.Issued.KeepFresh(ctx, 0, nil, log) })
	// Claims that run out are noted as expired within a minute. It runs on
	// every server copy: with the claims in the database, each expired
	// claim is deleted, and so noted, by one copy only (Claims.Expire).
	loops.start(func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				safe.Step(ctx, "claim expiry", func() { leases.Expire(now) })
			}
		}
	})
	if err := jobs.register(due, background); err != nil {
		return nil, err
	}
	if due != nil {
		p.jobsDone = loops.start(func() { due.Loop(ctx, backgroundWorkers, olderCopyRuns(keeper.conn.Load)) })
	}
	p.Handler, p.Router, p.Persister, p.Due, p.Leases = routes, app.Router, keeper, due, leases
	p.ghCalls, p.Answers = ghCalls, ghAnswers
	p.starts = starts
	return p, nil
}

// appLogin is the GitHub App's own account ("<slug>[bot]"), "" while its
// name can't be read.
func appLogin(a *ghapp.App) func(context.Context) string {
	return func(ctx context.Context) string {
		if slug := a.Slug(ctx); slug != "" {
			return slug + "[bot]"
		}
		return ""
	}
}

// watchJobs has the due-work jobs that must keep finishing watched:
// /healthz/deep says which one is late (jobwatch). A job that is off, or
// not registered here, is never late, so the list can name every job that
// may run. Jobs woken only by events (no pace) are not listed. The weekly
// ones' names are theirs in internal/web.
func watchJobs(due *duework.Scheduler, app *web.Server) {
	for name, every := range map[string]time.Duration{
		jobClaimExpiry:       time.Minute,
		jobReseal:            resealEvery,
		jobSignIns:           web.SweepSignInsEvery,
		jobHostHooks:         hosthooks.Every,
		jobPurge:             purgeEvery,
		jobOrgDeletes:        orgDeleteEvery,
		jobOwnedKeys:         time.Hour,
		"token report":       7 * 24 * time.Hour,
		"prompt suggestions": 7 * 24 * time.Hour,
	} {
		due.Expect(name, every)
	}
	web.SetLateJobs(app, func(ctx context.Context, now time.Time) []jobwatch.Late {
		late, _ := due.Late(ctx, now) // unreadable rows: this copy's own finishes decide
		return late
	})
}

// makeTasksFromErrors makes a task in Mergepace's own list when the shared
// rules (internal/faults) say an error of a team's app is worth one
// (#570): as the errors are saved, so nothing reads a service on a timer.
// What happens is app_errors.act in force for the repository (off, the
// default, makes none), and where the task goes app_errors.tasks_in (#578:
// the list, the default, or issues on the code host). The tasks work where
// the own list is off for people's tasks (route.repoFilesOnly). Which kinds were given a task is
// saved with once-keys in the database, so a restart or another server
// copy makes no second one. Without a database the errors are not saved
// either, so there is nothing to wire.
func makeTasksFromErrors(app *web.Server, conn func() *store.DB, cfg config.Config, log *slog.Logger) {
	hooks, ok := app.TaskHooks.(taskHooksDB)
	if !ok || app.Router == nil {
		return
	}
	var own *route.Builtin
	for _, s := range app.Router.TaskSources {
		if b, ok := s.(*route.Builtin); ok {
			own = b
		}
	}
	if own == nil {
		return
	}
	// inForce is repo's settings in force; an error reads as nothing set
	// (ok false), which the callers take as the strictest.
	inForce := func(repo string) (config.Config, config.AppErrorsValues, bool) {
		c := cfg
		if app.Router.Effective != nil {
			var err error
			if c, err = app.Router.Effective(repo, cfg); err != nil {
				return c, config.AppErrorsValues{}, false
			}
		}
		owner, _, _ := strings.Cut(repo, "/")
		return c, c.AppErrorsInForce(c.AppErrorsOffered(owner)), true
	}
	issues := apperrors.IssueTasks{Public: app.RepoPublic, Now: app.Now,
		TaskLabel: func(repo string) string {
			c, _, ok := inForce(repo)
			if !ok {
				return "" // no label: no agent starts on it (fail closed)
			}
			return c.Tasks.Label
		}}
	if host, ok := app.StatusIssues.(apperrors.IssueHost); ok {
		issues.Host = host
	}
	if w, ok := app.StatusIssues.(github.IssueWriter); ok && w.C != nil {
		issues.Labels = w.C
	}
	issues.Made = hooks.saveErrorIssue(app.Now)
	maker := &apperrors.Maker{
		Act: func(_ context.Context, repo string) string {
			_, v, ok := inForce(repo)
			if !ok {
				return config.AppErrorsOff // fail closed
			}
			return v.Act
		},
		Tasks: errorTasksIn{list: errorTaskList{own}, issues: issues, in: func(repo string) string {
			_, v, ok := inForce(repo)
			if !ok {
				return config.AppErrorsList // the strictest
			}
			return v.TasksIn
		}},
		Keys:  onceKeysDB{conn},
		Now:   app.Now,
		Log:   log,
		Notes: errorNotes(app, own, conn, inForce),
	}
	after := &apperrors.After{Watches: followingDB(conn, errNoDB), Tasks: errorTasksAfter{own}, Deploys: app.Deploys, Waits: maker.Notes.Waits, Act: maker.Act, Now: app.Now}
	app.TaskHooks = errorTasksDB{taskHooksDB: hooks, log: log, maker: maker, after: after, own: own}
}

// errorTasksDB is the task webhook's store that also makes tasks from the
// errors it saves.
type errorTasksDB struct {
	taskHooksDB
	maker *apperrors.Maker
	after *apperrors.After
	own   *route.Builtin
	log   *slog.Logger
}

// Waiting and StartNow are the task page's Start now (web's errorStarter).
func (d errorTasksDB) Waiting(ctx context.Context, repo, ref string) (bool, error) {
	return d.maker.Waiting(ctx, repo, ref)
}

func (d errorTasksDB) StartNow(ctx context.Context, repo, ref string) (bool, error) {
	return d.maker.StartNow(ctx, repo, ref)
}

// SaveErrors saves the errors, then makes the tasks they ask for. A task
// that couldn't be made never fails the request: the errors are saved, and
// the kind's next sighting tries again.
func (d errorTasksDB) SaveErrors(ctx context.Context, repo string, reports []apperrors.Report, now time.Time) (int, int, error) {
	kept, full, err := d.taskHooksDB.SaveErrors(ctx, repo, reports, now)
	if err != nil || kept == 0 {
		return kept, full, err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), errorNotesWait+15*time.Second)
	defer cancel()
	// Whether a deployed fix worked, before a new task for the same error.
	if err := d.after.Saw(ctx, repo, reports); err != nil {
		d.log.Warn("app errors: couldn't tell whether a deployed fix worked; the next sighting tries again", "repo", repo, "err", err)
	}
	if err := d.maker.Saw(ctx, repo, reports); err != nil {
		d.log.Warn("app errors: couldn't make a task; the kind's next sighting tries again", "repo", repo, "err", err)
	}
	return kept, full, nil
}

// errorTaskList puts the tasks in Mergepace's own list.
type errorTaskList struct{ list *route.Builtin }

func (l errorTaskList) PutErrorTask(ctx context.Context, repo string, t apperrors.Task) error {
	_, err := l.list.Put(ctx, repo, t.By, route.TaskInput{Ref: t.Ref, Title: t.Title, DoneWhen: t.DoneWhen, Priority: t.Priority})
	return err
}

// errorTasksIn puts each task where app_errors.tasks_in in force for its
// repository says: issues on the code host, or Mergepace's own list (the
// default, and where a value that can't be read, or no code host
// connection that writes issues, leaves it).
type errorTasksIn struct {
	list   apperrors.Tasks
	issues apperrors.IssueTasks
	in     func(repo string) string
}

func (e errorTasksIn) PutErrorTask(ctx context.Context, repo string, t apperrors.Task) error {
	if e.in(repo) == config.AppErrorsIssues && e.issues.Host != nil {
		return e.issues.PutErrorTask(ctx, repo, t)
	}
	return e.list.PutErrorTask(ctx, repo, t)
}

// onceKeysDB is the database's once-only keys (apperrors.Keys).
type onceKeysDB struct{ conn func() *store.DB }

func (d onceKeysDB) ClaimEventOnce(ctx context.Context, repo, key string, now time.Time) (bool, error) {
	return onDB(func() (*store.DB, error) { return connectedDB(d.conn) }, func(db *store.DB) (bool, error) { return db.ClaimEventOnce(ctx, repo, key, now) })
}

func (d onceKeysDB) ForgetEventOnce(ctx context.Context, repo, key string) error {
	_, err := onDB(func() (*store.DB, error) { return connectedDB(d.conn) }, func(db *store.DB) (struct{}, error) { return struct{}{}, db.ForgetEventOnce(ctx, repo, key) })
	return err
}

// launcherDB keeps the files attached to handed-out tasks (#1261), by name
// only, so a task's page and Stats show them: without these, the
// attachments.Store type assertion in internal/web fails and neither does.
var _ attachments.Store = launcherDB{}

func (l launcherDB) SaveAttached(ctx context.Context, repo string, s attachments.Saved) error {
	return dbDo(l, func(db *store.DB) error { return db.SaveAttached(ctx, repo, s) })
}

func (l launcherDB) Attached(ctx context.Context, repo, task string) (s attachments.Saved, ok bool, err error) {
	err = dbDo(l, func(db *store.DB) error {
		s, ok, err = db.Attached(ctx, repo, task)
		return err
	})
	return s, ok, err
}

func (l launcherDB) AttachedSince(ctx context.Context, repo string, since time.Time) (out []attachments.Saved, err error) {
	err = dbDo(l, func(db *store.DB) error {
		out, err = db.AttachedSince(ctx, repo, since)
		return err
	})
	return out, err
}

// launcherDB lists the kinds of reviewers started for a commit
// (store.DB.KindsOnHead, #1233), so start_info tells the general reviewer
// which kinds also look: without it, web's type assertion fails and it is
// never told.
var _ web.KindsOnHeadReader = launcherDB{}
