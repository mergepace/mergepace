// Command mergepace helps teams run more coding agents on the same git host
// and CI. See https://github.com/mergepace/mergepace.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/githubhost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/notifier/email"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/proposals"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
	"github.com/mergepace/mergepace/internal/web/help"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "unknown"

const usage = `Mergepace merges your coding agents' pull requests, by your rules.

Start here: mergepace login, then mergepace work --agent claude

Usage:
  mergepace replay --repo owner/name [--host gitlab|bitbucket|azuredevops [--host-url URL]] [--days 7] [--json] [--config file]  Report on the past days
  mergepace serve [--addr :8080] [--state leases.json] [--config file]    Start the web app and API
  mergepace next [--repo owner/name] [--agent name] [--json]     Get your next task
  mergepace claim [--repo owner/name] --task T --paths a,b [--agent name] [--json]  Claim files for a task you chose
  mergepace leases [--repo owner/name] [--json]                  Who holds which files, and until when
  mergepace status [--repo owner/name] [--json]                  How the repository is doing now
  mergepace add-files --lease ID --paths a,b [--why "…"] [--json]   Add files your task needs beyond its own to your claim
  mergepace renew --lease ID | mergepace release --lease ID [--no-docs-needed "why"]  (renew exits 3 when the claim isn't renewed: stop)
  mergepace can-merge [--repo owner/name] --pr N [--json]        May this pull request be merged? (exit 0 yes, 3 not yet)
  mergepace report-checks [--repo owner/name] --pr N [--head SHA] --check "name=passed" ...
                                                                Report the checks you ran on a pull request's commit
  mergepace approve [--repo owner/name] --pr N --head SHA [--agent name]  Approve it as a reviewer agent (the full SHA)
  mergepace task add|edit|remove [--repo owner/name] [--ref REF] [--title …] [--url …] [--paths a,b] [--done-when …] [--priority 0-3]  Add, change or remove a task of Mergepace's list
  mergepace start-info [s-…] [--repo owner/name] [--json]       Print the instructions of a run Mergepace started
  mergepace ci [--settle 120] [--strict]                          First CI step: skip runs a newer push replaces
  mergepace login [--server URL] [--role builder|reviewer|both|planner] [--code]  Connect this computer in the browser (chosen repositories); --code for servers without one
  mergepace prompttest --agent claude [--runs 3] [--case name] [--texts folder] [--timeout 15m] [--yes] [--json]  See what an agent does with the role texts in made-up situations (uses your own agent plan)
  mergepace work --agent claude|codex|opencode|antigravity|copilot|grok|"<command>" [--tiers light,standard,strong] [--light|--standard|--strong args] [--agent-args args] [--args args] [--once] [--print]  Run the agent only when there is work (--print shows what runs)
  sudo "$(command -v mergepace)" setup --agent-user <name>        Once, as root (Linux): run the agents as <name>-builder, <name>-reviewer and <name>-planner, who can't read the worker's keys
  mergepace usage codex --repo owner/name [--start s-…] < events.jsonl  Send what a codex exec --json run used
  mergepace logout [--role builder|reviewer|planner]              Cancel this computer's access key and delete it
  mergepace uninstall [--yes]                                     Remove Mergepace from this computer: every setup's keys, its service and the program (asks first)
  mergepace sim [--agents 10] [--repos 1] [--hours 8] [--json]    Simulate agents against a fake code host and CI (docs/simulator.md)
  mergepace smoke --repo owner/name --pr N [--launcher ID]         After a deploy: check the reviewer approval-key flow on a test repository (docs/hosting.md)
  mergepace version

--json prints JSON instead of text.
replay and serve need GITHUB_TOKEN (or GH_TOKEN) with read access to the repository,
unless serve runs as a GitHub App. replay --host gitlab, bitbucket or azuredevops reads
GITLAB_TOKEN, BITBUCKET_TOKEN or AZURE_DEVOPS_TOKEN instead (a public GitLab or
Bitbucket repository needs none). GITHUB_API_URL points them at another GitHub
API (default https://api.github.com).
serve turns the agent API on when MERGEPACE_TOKEN_KEY (access keys per repository,
made on the repository's Agents tab) or MERGEPACE_API_TOKEN (one server-wide access key) is set,
and runs as a GitHub App when MERGEPACE_APP_ID is set (see docs/github-app.md).
With the GitHub App, MERGEPACE_API_TOKEN is refused unless
MERGEPACE_ALLOW_SHARED_TOKEN=1 is also set, and even then it can't approve.
Launchers (how Mergepace starts agents) are added with MERGEPACE_API_TOKEN and need
DATABASE_URL and MERGEPACE_TOKEN_KEY (see docs/launchers/README.md).
MERGEPACE_DEBUG_TOKEN turns on Go's profiles at /debug/pprof/ for that key only
(see docs/hosting.md, "Profiling the server").
serve's --addr defaults to ADDR (or PORT), and --state to MERGEPACE_STATE.
next, claim, add-files, renew, release, leases, status, can-merge, report-checks, approve, task and start-info need MERGEPACE_URL (the server's
address, for example https://mergepace.example.com) and MERGEPACE_TOKEN.
For those, --repo defaults to MERGEPACE_REPO, then to the repository of an access key
for one repository in MERGEPACE_TOKEN, so it's optional with one (replay needs --repo).
next, claim and approve need a name for this agent: --agent or MERGEPACE_AGENT,
different for each agent running at the same time.
Exit codes for next and claim: 0 task assigned, 3 wait, 4 nothing to do, 5 files busy.
serve listens on 127.0.0.1 only, unless GitHub sign-in or MERGEPACE_UI_TOKEN (the
web password) is set.
Settings are read from .mergepace.yml if present, or the file given with --config.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	code := 1 // exit code when err is set
	switch os.Args[1] {
	case "replay":
		err = runReplay(os.Args[2:])
	case "serve":
		err = runServe(os.Args[2:])
	case "next", "claim", "renew", "release", "can-merge", "approve", "add-files", "report-checks":
		switch os.Args[1] {
		case "report-checks":
			code, err = runReportChecks(os.Args[2:])
		case "next":
			code, err = runNext(os.Args[2:])
		case "can-merge":
			code, err = runCanMerge(os.Args[2:])
		case "approve":
			code, err = runApprove(os.Args[2:])
		case "add-files":
			code, err = runAddFiles(os.Args[2:])
		case "claim":
			code, err = runClaim(os.Args[2:])
		default:
			code, err = runLeaseOp(os.Args[1], os.Args[2:])
		}
		if err == nil {
			os.Exit(code)
		}
		if code == 0 {
			code = 1
		}
	case "task":
		code, err = runTask(os.Args[2:])
		if err == nil {
			os.Exit(code)
		}
	case "start-info":
		code, err = runStartInfo(os.Args[2:])
		if err == nil {
			os.Exit(code)
		}
		if code == 0 {
			code = 1
		}
	case "leases", "status":
		if os.Args[1] == "leases" {
			code, err = runLeases(os.Args[2:])
		} else {
			code, err = runStatus(os.Args[2:])
		}
		if err == nil {
			os.Exit(code)
		}
	case "ci":
		os.Exit(runCI(os.Args[2:]))
	case "usage":
		code, err = runUsageCmd(os.Args[2:])
		if err == nil {
			os.Exit(code)
		}
	case "work":
		err = runWork(os.Args[2:])
	case "setup":
		err = runSetup(os.Args[2:])
	case "prompttest":
		err = runPromptTest(os.Args[2:])
	case "agent-run": // started by mergepace work as an agent user (setup --agent-user)
		err = runAgentRun(os.Args[2:])
	case "git-credential": // git runs it inside a builder run (#6510)
		err = runGitCredential(os.Args[2:], os.Stdin, os.Stdout)
	case "agent-check": // likewise, when the worker starts
		err = runAgentCheck(os.Args[2:], os.Stdout)
	case "login":
		err = runLogin(os.Args[2:])
	case "logout":
		err = runLogout(os.Args[2:])
	case "uninstall":
		err = runUninstall(os.Args[2:])
	case "sim":
		err = runSim(os.Args[2:])
	case "smoke":
		code, err = runSmoke(os.Args[2:])
		if err == nil {
			os.Exit(code)
		}
	case "version", "--version":
		fmt.Println("mergepace", programVersion())
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
	if err != nil {
		var missing *config.MissingError
		if errors.As(err, &missing) {
			code = 2 // a usage mistake, like an unknown flag
		}
		fmt.Fprintln(os.Stderr, "mergepace:", err)
		os.Exit(code)
	}
}

func runReplay(args []string) error {
	fs := flag.NewFlagSet("replay", flag.ExitOnError)
	repo := fs.String("repo", "", "repository as owner/name")
	host := fs.String("host", "github", "git host: "+replayHostKinds)
	hostURL := fs.String("host-url", "", "address of your own GitLab or Azure DevOps server (default: the host's public address)")
	days := fs.Int("days", 7, "how many days to look back (1 to 30)")
	asJSON := fs.Bool("json", false, "print JSON instead of text")
	cfgPath := fs.String("config", config.FileName, "settings file")
	_ = fs.Parse(args)
	if err := noExtraArgs(fs); err != nil {
		return err
	}

	var src *replaySource
	owner, name, ok := strings.Cut(*repo, "/")
	if *host == "github" {
		if *hostURL != "" {
			return errors.New("--host-url is for GitLab and Azure DevOps. For GitHub Enterprise, set GITHUB_API_URL instead.")
		}
		ok = ok && github.ValidRepo(owner, name)
	} else {
		var err error
		if src, err = newReplaySource(*host, *hostURL, os.Getenv, time.Now); err != nil {
			return err
		}
		owner, name, ok = splitHostRepo(*repo)
	}
	if !ok {
		return errors.New("--repo must be owner/name, for example acme/app (group/subgroup/app on GitLab, organization/project/repo on Azure DevOps)")
	}
	if *days < 1 || *days > 30 {
		return errors.New("--days must be between 1 and 30")
	}
	cfg, _, err := loadConfig(fs, *cfgPath)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	to := time.Now().UTC()
	from := to.Add(-time.Duration(*days) * 24 * time.Hour)
	progress := func(msg string) { fmt.Fprintln(os.Stderr, "…", msg) }
	var data replay.Data
	var findCfg func(config.Config) config.Config
	if src != nil {
		if data, err = replay.Fetch(ctx, src.host, owner, name, from, to, progress); err != nil {
			return src.error(*repo, err)
		}
		findCfg = func(c config.Config) config.Config { return src.foundConfig(ctx, c, *repo) }
	} else {
		gh, err := github.FromEnv()
		if err != nil {
			return err
		}
		if data, err = replay.Fetch(ctx, githubhost.NewAdapter(gh, "github", "", ""), owner, name, from, to, progress); err != nil {
			return replayError(owner+"/"+name, gh.Token != "", err)
		}
		findCfg = func(c config.Config) config.Config { return replayConfig(ctx, c, gh, owner+"/"+name) }
	}
	// The CLI has no settings store: the replay reads the server config
	// alone, so a repository's own settings (its added agent branch
	// prefixes and accounts among them) aren't applied here. The entries
	// found in the repository's own files join its lists, as on the
	// server (ui design, "Lists found in each repository"): the generated
	// ones mark hot files as generated. A tree that can't be read adds
	// none.
	cfg = findCfg(cfg)
	rep := replay.Analyze(data, cfg, time.Now())
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	replay.WriteText(os.Stdout, rep)
	return nil
}

// replayConfig is cfg with repo's found entries, read through host, joined
// in (settings.JoinFound), as the server joins them.
func replayConfig(ctx context.Context, cfg config.Config, host route.Pickers, repo string) config.Config {
	return settings.JoinFound(cfg, web.ReadFound(ctx, host, repo), nil)
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	addr := fs.String("addr", "", "address to listen on (default: ADDR, else :PORT, else 127.0.0.1:8080, this computer only)")
	cfgPath := fs.String("config", config.FileName, "settings file")
	statePath := fs.String("state", "", "file that keeps agent claims across restarts; only used without DATABASE_URL (with a database the claims live there and this file is emptied at start) (default: MERGEPACE_STATE, else memory only)")
	_ = fs.Parse(args)
	stateGiven := false
	fs.Visit(func(f *flag.Flag) { stateGiven = stateGiven || f.Name == "state" })
	*statePath = stateFile(stateGiven, *statePath, os.Getenv("MERGEPACE_STATE"))
	*addr = listenAddr(*addr, os.Getenv("ADDR"), os.Getenv("PORT"))
	// Read first: a typo stops the server before anything starts.
	hosted, err := hostedFromEnv(os.Getenv("MERGEPACE_HOSTED"))
	if err != nil {
		return err
	}
	background, err := backgroundFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	uiToken := os.Getenv("MERGEPACE_UI_TOKEN")
	signIn, err := auth.FromEnv()
	if err != nil {
		return err
	}
	if uiToken == "" && signIn == nil && !strings.HasPrefix(*addr, "127.0.0.1:") && !strings.HasPrefix(*addr, "localhost:") {
		return errors.New("refusing to serve on " + *addr + " without sign-in: set up GitHub sign-in (docs/github-app.md) or MERGEPACE_UI_TOKEN, or listen on 127.0.0.1")
	}

	log, err := newLogger(os.Stderr, os.Getenv(logEnv), programVersion())
	if err != nil {
		return err
	}
	slog.SetDefault(log) // one format for every line, bare slog calls included
	cfg, found, err := loadConfig(fs, *cfgPath)
	if err != nil {
		return err
	}
	file := web.SettingsFile{Path: *cfgPath, Found: found}
	if found {
		if b, err := os.ReadFile(*cfgPath); err == nil {
			sum := sha256.Sum256(b)
			file.Hash, file.ReadAt = hex.EncodeToString(sum[:]), time.Now()
		}
	}
	if found {
		log.Info("settings", "file", *cfgPath)
	} else {
		log.Info("no settings file, using the defaults", "looked_for", *cfgPath)
	}
	// Caps per organization (org_limits), from the server's file only: the
	// database counts keys and launchers against them (#1539).
	store.UseOrgLimits(orglimits.ForServer(cfg.OrgLimits, hosted).WithSupport(os.Getenv(help.SupportEnv)))
	gh, err := github.FromEnv()
	if err != nil {
		return err
	}
	ghApp, err := ghapp.FromEnv()
	if err != nil {
		return err
	}
	allowShared := os.Getenv("MERGEPACE_ALLOW_SHARED_TOKEN") == "1"
	if err := web.CheckSharedToken(os.Getenv("MERGEPACE_API_TOKEN"), ghApp != nil, allowShared); err != nil {
		return err
	}
	saveWait, saveWarn := shutdownSaveWait(os.Getenv("MERGEPACE_SHUTDOWN_SAVE"))
	if saveWarn != "" {
		log.Warn(saveWarn)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	parts, err := buildServer(ctx, serverInputs{Cfg: cfg, File: file, DatabaseURL: os.Getenv("DATABASE_URL"), StatePath: *statePath,
		Now: time.Now, GH: gh, App: ghApp, Log: log, Getenv: os.Getenv, Hosted: hosted, Background: background, SignIn: signIn, UIToken: uiToken})
	if err != nil {
		return err
	}
	srv := newHTTPServer(*addr, parts.Handler)
	if signIn != nil && !signIn.Secure() && !listensOnlyHere(*addr) {
		log.Warn("MERGEPACE_PUBLIC_URL is http on this machine but the server listens on other addresses too; use https, or listen on this machine only (-addr 127.0.0.1:8080)")
	}
	app, keeper := parts.App, parts.Persister
	// The adapters the whole process shares (each registers once, so they
	// aren't part of a server copy). The start event starts workflows
	// through the git host's adapter, for repositories that turned it on
	// (launch.start_event): in the server's own file or their own
	// .mergepace.yml (app.StartEventOn, #1476). The merge queue Setup shows
	// a row for (merge.queue) and the merge path will add to: the git
	// host's own, through the same client.
	app.AlertEmail = alertEmailFrom(os.Getenv, keeper, log)
	useRecovery(app, os.Getenv, keeper, log)
	if app.Plans, err = plansFrom(cfg.Plans, os.Getenv, keeper, log); err != nil {
		return err
	}
	connectStartEvent(&github.Dispatcher{Client: gh}, app.StartEventOn)
	// The issue label launcher claims through this server's router
	// and adds its label through the same client (#1014).
	connectLabelKind(parts.Router, parts.Leases, gh, ghApp)
	registerMergeQueues(gh)
	parts.Start()
	// After an update, read again the pages opened lately whose saved data
	// has another shape, so the first visit doesn't wait (#725).
	web.RewarmPages(ctx, app)
	p := parts
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-ctx.Done()
		app.StopWaits() // open waits answer 503 at once, so shutdown isn't held up
		shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = srv.Shutdown(shutdown)
		cancel()
		waitDispatcher(p.dispDone, log)
		// The background loops get one shared 1 s, before the database
		// closes but never holding shutdown up: with the 3 s above and the
		// dispatcher's 2 s, it all ends within about 8 s (Cloud Run kills
		// 10 s after SIGTERM).
		loops := time.After(time.Second)
		for _, d := range []chan struct{}{p.setupDone, p.statsDone, p.jobsDone} {
			if d == nil {
				continue
			}
			select {
			case <-d:
			case <-loops:
			}
		}
		if keeper != nil {
			// Its own time, so a slow request at shutdown can't use it up
			// (about 6 s above + the default 2 s here fits Cloud Run's 10 s).
			// MERGEPACE_SHUTDOWN_SAVE raises it for a
			// database that is slow to wake on a host that waits longer.
			last, cancel := context.WithTimeout(context.Background(), saveWait)
			p.ghCalls.Stop(last) // this hour's GitHub calls: saved, and logged
			saved := keeper.saveAtShutdown(last, keeper.save)
			// The sweep's latest facts, so the next copy starts from them
			// (#3697).
			if err := app.SaveSweepFacts(last); err != nil {
				log.Warn("merge check sweep: couldn't save its facts at shutdown; the next copy checks those pull requests again", "err", err)
			}
			// The snapshot parts read since the last write, so the next copy
			// starts from them (#3698).
			if err := app.Router.FlushSaved(last); err != nil {
				log.Warn("router: couldn't save the snapshots at shutdown; the next copy reads them from the git host", "err", err)
			}
			p.Answers.Stop(last) // a cache: written last, with the time left
			if saved {
				keeper.close() // not after a stuck save: it holds the lock, and the process ends now
			}
			cancel()
		} else {
			gh.LogStopping()
		}
	}()
	log.Info("mergepace listening", "addr", *addr, "version", programVersion())
	// Say which features are off and why, once everything is set up.
	app.LogOffFeatures(log)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-done
	return nil
}

// replayError puts a git host refusal into plain words with what to check,
// instead of GitHub's raw answer. tokenSet says whether GITHUB_TOKEN (or
// GH_TOKEN) was set: without one GitHub's limit is far lower, so a rate
// limit says to set it.
func replayError(repo string, tokenSet bool, err error) error {
	var rl *github.RateLimitError
	if errors.As(err, &rl) {
		said := rl.LimitText(time.Now()) + " "
		if !tokenSet { // its LimitText says "this token"
			said = fmt.Sprintf("GitHub's API limit for calls without a token is used up until %s UTC. ", rl.Until.UTC().Format("15:04"))
		}
		return replayLimited(tokenSet, said)
	}
	if errors.Is(err, codehost.ErrNotFound) {
		// The adapter answers one way for a repository that isn't there, one
		// the token can't read and a token GitHub refused.
		return fmt.Errorf("Can't read %s on GitHub. Check the name, and that GITHUB_TOKEN (or GH_TOKEN) is right and can read it (private repositories need a token with access).", repo)
	}
	var ge *github.Error
	if !errors.As(err, &ge) {
		return err
	}
	limited := ge.Status == http.StatusTooManyRequests ||
		ge.Status == http.StatusForbidden && strings.Contains(strings.ToLower(ge.Body), "rate limit")
	switch {
	case limited:
		return replayLimited(tokenSet, "GitHub's rate limit was reached. ")
	case ge.Status == http.StatusNotFound || ge.Status == http.StatusForbidden:
		return fmt.Errorf("Can't read %s on GitHub. Check the name, and that GITHUB_TOKEN can read it (private repositories need a token with access).", repo)
	case ge.Status == http.StatusUnauthorized:
		return errors.New("GitHub refused the token. Check GITHUB_TOKEN (or GH_TOKEN): it may be wrong or expired.")
	}
	return fmt.Errorf("GitHub answered %d while reading %s. Try again in a few minutes.", ge.Status, repo)
}

// replayLimited is what replay says after GitHub's rate limit (said says
// which, ending in a space): without a token, set one; with one, wait.
func replayLimited(tokenSet bool, said string) error {
	if !tokenSet {
		return errors.New(said + "Without a token GitHub allows only 60 calls an hour: set GITHUB_TOKEN (or GH_TOKEN) to a token that can read the repository, then run replay again.")
	}
	return errors.New(said + "Run replay again once it resets, or with fewer --days.")
}

// routerConfig is the router's settings for one repository (ConfigFor):
// those of the repository with its current ID (settings.Store.ConfigChecked),
// when IDs are read (checked). A replaced repository has the server's
// defaults. When the ID can't be checked, neither its saved settings nor
// the defaults may decide anything: the error says so, and the router
// stops by itself (no task handed out or claimed, no claim granted;
// renewals keep each claim's own length, route.Router.RenewTTL). Without
// IDs (no code host to read them from), the settings saved under the name.
func routerConfig(prefs *settings.Store, checked bool, current func(context.Context, string) (host, id string)) func(string) (config.Config, error) {
	if !checked {
		return func(repo string) (config.Config, error) { return prefs.Config(repo), nil }
	}
	return func(repo string) (config.Config, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		host, id := current(ctx, repo)
		c, err := prefs.ConfigChecked(repo, host, id)
		if err != nil && !errors.Is(err, settings.ErrReplaced) {
			return config.Config{}, err
		}
		return c, nil
	}
}

// routerStarts lets the router read the database's reviewer starts, so a
// reviewer started for a head but not yet called in doesn't count as
// unreviewed for the pace (route.Router.HeadStarts). While the database
// isn't connected the read fails and nothing is counted as unreviewed,
// the router's safe side.
func routerStarts(r *route.Router, keeper *persister) {
	if r == nil || keeper == nil {
		return
	}
	r.HeadStarts = launcherDB{keeper}.HeadStarts
	r.PauseEvents = keeper.pauseEvents
	r.LevelPauses = keeper.levelPauses
}

// checkWorkerImage refuses a MERGEPACE_WORKER_IMAGE that isn't an image
// name, so the server stops at start (the error says what to set). It
// checks the value web.New read (app.WorkerImage), so the variable is
// read once and the check and the pages can't disagree.
func checkWorkerImage(app *web.Server) error {
	return web.CheckWorkerImage(app.WorkerImage)
}

// maxHeaderBytes caps a request's headers: a request with more is refused
// (Go's default is 1 MB, far more than any page or API call here needs).
const maxHeaderBytes = 64 << 10

// listensOnlyHere reports whether the server address addr (host:port)
// takes connections from this machine only.
func listensOnlyHere(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	return err == nil && auth.ThisMachine(host)
}

// newHTTPServer is the server's HTTP listener with its time and size limits.
func newHTTPServer(addr string, h http.Handler) *http.Server {
	return &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 3 * time.Minute, IdleTimeout: 2 * time.Minute,
		MaxHeaderBytes: maxHeaderBytes}
}

// accountWritesDB keeps the accounts' writes every server copy counts
// (github.WriteStore). Until the database is connected every call fails
// with web.ErrNoDatabase: writes are counted on this copy, and an account
// asked about waits.
type accountWritesDB struct{ conn func() *store.DB }

var _ github.WriteStore = accountWritesDB{}

func (d accountWritesDB) NoteAccountWrite(ctx context.Context, login string, at time.Time, maxAccounts, maxWrites int) error {
	db := d.conn()
	if db == nil {
		return web.ErrNoDatabase
	}
	return db.NoteAccountWrite(ctx, login, at, maxAccounts, maxWrites)
}

func (d accountWritesDB) AccountWritesSince(ctx context.Context, logins []string, since time.Time, least int) (map[string][]time.Time, error) {
	db := d.conn()
	if db == nil {
		return nil, web.ErrNoDatabase
	}
	return db.AccountWritesSince(ctx, logins, since, least)
}

// proposalsDB is the improvement proposals in the database
// (proposals.Store). Until the database is connected every call fails:
// nothing is kept, and the API says to try again later.
type proposalsDB struct{ conn func() *store.DB }

func (p proposalsDB) SaveProposal(ctx context.Context, pr store.Proposal, opts store.ProposalSave, now time.Time) (store.Proposal, error) {
	db := p.conn()
	if db == nil {
		return store.Proposal{}, web.ErrNoDatabase
	}
	return db.SaveProposal(ctx, pr, opts, now)
}

func (p proposalsDB) NewProposals(ctx context.Context, repo string, limit int) ([]store.Proposal, error) {
	db := p.conn()
	if db == nil {
		return nil, web.ErrNoDatabase
	}
	return db.NewProposals(ctx, repo, limit)
}

func (p proposalsDB) DecideProposal(ctx context.Context, repo string, id int64, state, by string, confirmedLooser bool, now time.Time) (store.Proposal, error) {
	db := p.conn()
	if db == nil {
		return store.Proposal{}, web.ErrNoDatabase
	}
	return db.DecideProposal(ctx, repo, id, state, by, confirmedLooser, now)
}

var _ proposals.Store = proposalsDB{}

// LastRepoStarts is store.DB's: the watchdog reads a repository's newest
// starts with it (internal/web/watchdog.go, #3950). It sits here rather
// than with launcherDB's other methods in persist.go only because that
// file wasn't part of the change that added it.
func (l launcherDB) LastRepoStarts(ctx context.Context, repo string, n int) ([]launcher.Start, error) {
	db, err := l.db()
	if err != nil {
		return nil, err
	}
	return db.LastRepoStarts(ctx, repo, n)
}

// loopStarter starts the loops each server copy runs for itself. In requests
// mode none starts (no timer, no goroutine): the same work is a job on the
// due-work scheduler (dueJobs), as the work of one copy at a time is in both
// modes (#4905).
type loopStarter struct {
	mode duework.Mode
	// later, when set, takes what would start now and runs it when the
	// server copy is started (buildServer), so building one starts nothing.
	later func(func())
}

// begin runs f now, or hands it to later.
func (l loopStarter) begin(f func()) {
	if l.later != nil {
		l.later(f)
		return
	}
	f()
}

// start runs loop in a goroutine and returns a channel that closes when it
// has stopped. In requests mode it starts nothing and returns nil, which
// shutdown skips.
func (l loopStarter) start(loop func()) chan struct{} {
	if l.mode == duework.Requests {
		return nil
	}
	done := make(chan struct{})
	l.begin(func() {
		go func() {
			defer close(done)
			loop()
		}()
	})
	return done
}

// keep runs f, which registers its work on the due-work scheduler and waits
// for ctx.
func (l loopStarter) keep(ctx context.Context, f func(context.Context)) {
	l.begin(func() { go f(ctx) })
}

// backgroundWorkers is how many due-work jobs one server copy runs at once:
// half of the database connections it has by default, so pages always have
// the others.
const backgroundWorkers = 2

// olderCopyRuns says whether the due-work loop waits: the database isn't
// open yet, or a server copy of a version from before that loop still does
// the work (store.DB.OldCopyRuns).
func olderCopyRuns(conn func() *store.DB) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		db := conn()
		if db == nil {
			return true, nil
		}
		return db.OldCopyRuns(ctx)
	}
}

// dispatcher starts the dispatcher's loop in always mode. In requests mode
// its jobs run on the scheduler, so the channel is already closed.
func (l loopStarter) dispatcher(k *dispatchKicker, ctx context.Context) <-chan struct{} {
	if l.mode == duework.Requests {
		done := make(chan struct{})
		close(done)
		return done
	}
	return k.start(ctx)
}

// useDueWork gives the server its due-work scheduler, then the database for
// its webhook work (UseWebhookWork must come after UseDueWork, which it
// registers on).
func useDueWork(app *web.Server, due *duework.Scheduler, work web.WebhookWorkStore) error {
	if err := app.UseDueWork(due); err != nil {
		return err
	}
	return app.UseWebhookWork(work)
}

// webhookWorkDB is the server's webhook work store (web.WebhookWorkStore):
// the database once it is open, else every call fails and the work is tried
// again later.
type webhookWorkDB struct{ conn func() *store.DB }

var _ web.WebhookWorkStore = webhookWorkDB{}

func (w webhookWorkDB) SaveWebhookWork(ctx context.Context, k store.WebhookWork, most int) (int64, error) {
	if db := w.conn(); db != nil {
		return db.SaveWebhookWork(ctx, k, most)
	}
	return 0, errDatabaseNotOpen
}

func (w webhookWorkDB) DueWebhookWork(ctx context.Context, now time.Time, n int) ([]store.WebhookWork, error) {
	if db := w.conn(); db != nil {
		return db.DueWebhookWork(ctx, now, n)
	}
	return nil, errDatabaseNotOpen
}

func (w webhookWorkDB) DoneWebhookWork(ctx context.Context, repo, key string, version int64) (bool, error) {
	if db := w.conn(); db != nil {
		return db.DoneWebhookWork(ctx, repo, key, version)
	}
	return false, errDatabaseNotOpen
}

func (w webhookWorkDB) NextWebhookWork(ctx context.Context) (time.Time, bool, error) {
	if db := w.conn(); db != nil {
		return db.NextWebhookWork(ctx)
	}
	return time.Time{}, false, errDatabaseNotOpen
}

func (w webhookWorkDB) DropOldWebhookWork(ctx context.Context, before time.Time) (int64, error) {
	if db := w.conn(); db != nil {
		return db.DropOldWebhookWork(ctx, before)
	}
	return 0, errDatabaseNotOpen
}

// wakeJob brings repo's pair of job forward on an event ("" for a
// server-wide job), so it runs at the next tick or request instead of at
// its pace. A failure costs only that: the pace runs it.
func wakeJob(due *duework.Scheduler, job, repo string) {
	if due == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := due.Wake(ctx, job, repo); err != nil {
		slog.Debug("couldn't wake a background job; its pace runs it", "job", job, "err", err)
	}
}

// dueJobs are the pieces the server's background jobs are made from. In
// requests mode each is registered on the due-work scheduler (register), in
// always mode those one copy at a time does (duework.Job.Loop);
// a piece left empty (no dispatcher, no GitHub App, no database) has no job.
type dueJobs struct {
	App    *web.Server
	Leases *lease.Store
	Runner *dispatch.Runner // the dispatcher's backstop, launch and usage jobs
	// RunnerRepos lists the repositories the dispatcher runs for.
	RunnerRepos func(context.Context) []string
	Stats       *stats.Worker     // refresh and upkeep
	Rechecker   *levels.Rechecker // rechecks after a settings change
	Reseal      func(context.Context)
	Purge       func(context.Context)
	Setup       *setupcheck.Runner
	SignIns     bool
	OrgDeletes  bool
	OwnedKeys   bool
}

// The names of the jobs that were loops of main.go, and their saved rows:
// keep them the same between versions.
const (
	jobClaimExpiry = "claim expiry"
	jobReseal      = "organization secrets re-seal"
	jobSignIns     = "sign-in sweep"
	jobPurge       = "project purge"
	jobOrgDeletes  = "organization deletes"
	jobSetup       = "setup checks"
	jobOwnedKeys   = "owned key sweep"
)

// pass makes a server-wide job of one pass of work, due again about every
// (half to one and a half times it, so copies spread out).
func pass(name string, every time.Duration, work func(context.Context)) duework.Job {
	return duework.Job{Name: name, Run: func(ctx context.Context, _ string, now time.Time) (time.Time, error) {
		safe.Step(ctx, name, func() { work(ctx) })
		return now.Add(every/2 + jitter(every)), ctx.Err()
	}, Loop: true}
}

// list is every job, in the order they are registered.
func (j dueJobs) list() []duework.Job {
	var out []duework.Job
	var repos func(context.Context) ([]string, error)
	if j.App != nil && j.App.App != nil {
		repos = j.App.App.InstalledRepos
	} else {
		repos = func(context.Context) ([]string, error) { return nil, nil }
	}
	if j.Runner != nil {
		out = append(out, j.Runner.DueJobs(j.RunnerRepos)...)
		if j.App != nil {
			// A check that becomes due when something has been stuck long
			// enough runs the dispatcher then (#138).
			out = append(out, j.App.RecoveryDueJob(j.RunnerRepos))
		}
	}
	if j.Stats != nil {
		out = append(out,
			duework.Job{Name: stats.RepoJobName, Repos: j.Stats.JobRepos, Run: j.Stats.RepoRun},
			duework.Job{Name: stats.UpkeepJobName, Run: j.Stats.UpkeepRun})
	}
	if j.Rechecker != nil {
		out = append(out, duework.Job{Name: levels.RecheckJobName, Run: j.Rechecker.RunDue})
	}
	if j.App != nil {
		out = append(out, j.App.CheckJobs(repos)...)
		// Agents' leftover branches (#1647): looked at on each repository's
		// pace, a few deleted each round where the setting is on.
		out = append(out, j.App.LeftoverJob(repos))
	}
	if j.Leases != nil {
		out = append(out, duework.Job{Name: jobClaimExpiry, Run: func(ctx context.Context, _ string, now time.Time) (time.Time, error) {
			safe.Step(ctx, jobClaimExpiry, func() { j.Leases.Expire(now) })
			return now.Add(time.Minute), ctx.Err()
		}})
	}
	if j.Reseal != nil {
		out = append(out, pass(jobReseal, resealEvery, j.Reseal))
	}
	if j.SignIns && j.App != nil {
		out = append(out, pass(jobSignIns, web.SweepSignInsEvery, j.App.SweepSignInsOnce))
	}
	if j.Purge != nil {
		out = append(out, pass(jobPurge, purgeEvery, j.Purge))
	}
	if j.OrgDeletes && j.App != nil {
		out = append(out, pass(jobOrgDeletes, orgDeleteEvery, j.App.DeleteOrgsDue))
	}
	if j.OwnedKeys && j.App != nil {
		out = append(out, pass(jobOwnedKeys, time.Hour, func(ctx context.Context) {
			j.App.SweepOwnedKeysOnce(integration.WithPriority(integration.WithCaller(ctx, "key sweep"), integration.Background))
		}))
	}
	if j.Setup != nil && j.App != nil {
		out = append(out, duework.Job{Name: jobSetup, Repos: repos, Loop: true, Run: func(ctx context.Context, repo string, now time.Time) (time.Time, error) {
			every, stopped := j.App.SetupPace(repo)
			if stopped {
				return time.Time{}, nil // a visit or an event checks it again
			}
			if last := duework.LastRun(ctx); !last.IsZero() && now.Sub(last) < every {
				return last.Add(every), nil // saved: a cold start doesn't check again
			}
			ctx = integration.WithPriority(integration.WithCaller(ctx, "setup checks"), integration.Background)
			if _, err := j.Setup.Refresh(ctx, repo); err != nil && !errors.Is(err, setupcheck.ErrNotListed) {
				return time.Time{}, err
			}
			return now.Add(every), nil
		}})
	}
	return out
}

// register puts every job on due; in always mode only those its loop runs
// (duework.Job.Loop), the others being loops of each copy.
func (j dueJobs) register(due *duework.Scheduler, mode duework.Mode) error {
	if due == nil {
		return nil
	}
	for _, job := range j.list() {
		if mode != duework.Requests && !job.Loop {
			continue
		}
		if err := due.Register(job); err != nil {
			return err
		}
	}
	return nil
}

// EnvAlertEmail is the one address the alert emails go to (#6495): main
// red for over an hour, nothing merged for two hours.
const EnvAlertEmail = "MERGEPACE_ALERT_EMAIL"

// alertEmailFrom is the server's email, once the host set
// MERGEPACE_SMTP_URL and there is a database to save what was sent (so a
// restart or another server copy never sends anything twice): people then
// choose their own emails on Notifications. Its To is the one address the
// alert emails go to, "" (no alert emails) without a usable
// MERGEPACE_ALERT_EMAIL. Otherwise it is nil. It logs what to set when the
// host set only part of it.
func alertEmailFrom(getenv func(string) string, keeper *persister, log *slog.Logger) *web.AlertEmail {
	to := strings.TrimSpace(getenv(EnvAlertEmail))
	n := email.New(getenv, "")
	switch {
	case to == "" && !n.On():
		return nil
	case !n.On():
		log.Warn("alert emails are off: " + n.Setup())
		return nil
	case keeper == nil:
		log.Warn("emails are off: they need a database to send each one once. Set DATABASE_URL and restart Mergepace.")
		return nil
	case to == "":
		log.Info("alert emails are off: set " + EnvAlertEmail + " to the address that should get them, and restart Mergepace")
	case !email.IsAddress(to):
		log.Warn("alert emails are off: " + EnvAlertEmail + " isn't one email address. Give it as name@example.com and restart Mergepace.")
		to = ""
	}
	return &web.AlertEmail{Notifier: n, To: to, Keys: alertKeysDB{keeper.conn.Load}}
}

// alertKeysDB saves which problems the alert emails sent (web.AlertEmailKeys):
// the database's event_once keys, or web.ErrNoDatabase while it isn't
// connected (then nothing is sent).
type alertKeysDB struct{ conn func() *store.DB }

var _ web.AlertEmailKeys = alertKeysDB{}

func (k alertKeysDB) ClaimEventOnce(ctx context.Context, repo, key string, now time.Time) (bool, error) {
	if db := k.conn(); db != nil {
		return db.ClaimEventOnce(ctx, repo, key, now)
	}
	return false, web.ErrNoDatabase
}

func (k alertKeysDB) ForgetEventOnce(ctx context.Context, repo, key string) error {
	if db := k.conn(); db != nil {
		return db.ForgetEventOnce(ctx, repo, key)
	}
	return web.ErrNoDatabase
}
