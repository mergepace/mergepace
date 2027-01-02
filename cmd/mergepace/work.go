package main

// mergepace work (#468): runs the agent only when there is work. Design:
// docs/design/launch/README.md, "Fewer steps to start agents" › "Running".
// Each pass asks Mergepace, per repository of the worker key, whether its
// role has work (/api/v1/work/peek); when it does, it gets a start key for
// one start, takes the task (builders), runs the agent with only the start
// key in its environment, renews the claim while it runs, gives it back
// and ends the start key. Waiting workers that Mergepace starts directly
// (/api/v1/work/wait) come with #469.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
	mpusage "github.com/mergepace/mergepace/internal/usage"
	"github.com/mergepace/mergepace/internal/workerstate"
)

// workRun is how long one agent run may take: a little under a start
// key's life, so the claim can still be given back with it.
const workRun = 3*time.Hour - 5*time.Minute

// renewMin is the shortest time between renewals (shorter in tests).
var renewMin = 10 * time.Second

// workCmd is one worker: its key, its agent and its tiers.
type workCmd struct {
	key    workerKey
	agent  string            // "claude", "codex" or a command
	tiers  map[string]string // served tier → the agent's arguments before the task (work_agent.go)
	name   string            // the agent's base name
	only   string            // one repository, when set
	out    io.Writer
	client *http.Client
	slots  *slots // the starts this process runs at once (nil: no limit)
	dir    string // where each start's folder is made ("": the cache folder)
	clone  string // where clones come from, "{repo}" for owner/name ("": an empty folder)
	// openPR is --open-pr: the person's command that opens a pull request
	// after a builder run, once the worker pushed its branch ("": the agent
	// pushes and opens it itself).
	openPR string
	// runAs is the agent user this key's starts run as, through runner
	// (work_agentuser.go); "" runs them as the worker's own user.
	runAs, runner string
	// separate: every role's agents run as an agent user (stated in each
	// wait).
	separate bool
	// keyEnv is the variable holding the agent's API key (agentKeyEnv)
	// that each start through the runner passes to the agent user, its
	// value as the first line of the runner's input (#5843); "" passes
	// none. Agents run as the worker's own user get it in their
	// environment as it is (agentEnv).
	keyEnv string
	// runnerSaves: the runner is this version, so it knows the arguments
	// that say where a run's edits are saved (saveArgs, #1481).
	runnerSaves bool
	// version is this build's version, sent in every wait so the server can
	// tell a worker that is too old to update ("" sends none).
	version string
	// ready is whether the agent is installed and signed in, for a worker
	// nobody watches at a terminal (nil: it was checked at start).
	ready *agentWatch
	// own is the pull requests this process's builder slots worked on,
	// shared by its keys: its reviewer slots don't review them.
	own *ownPRs
	// run runs the agent (replaced in tests).
	run func(ctx context.Context, argv []string, env []string, stdin string, out io.Writer) error
	// usageTo, when set, is where usage reports go instead of the server
	// (tests).
	report func(ctx context.Context, token string, r mpusage.Report) error

	mu    sync.Mutex // guards cur and snaps (the renewal sends snapshots)
	cur   *runUsage
	snaps int
	// sendMu makes usage reports go out one at a time, in order, so a
	// snapshot from the renewal can't follow the run's final report.
	sendMu sync.Mutex
	// sleep replaces sleepCtx between waits (tests only; nil: real time).
	sleep func(context.Context, time.Duration) bool
	// warn is where the repeated-answer line goes (tests only; nil: stderr).
	warn io.Writer
	// ff is the backoff after agents that end at once, shared by every
	// slot of the process (work_failfast.go, #6509); nil: none.
	ff *failFast
	// pre is the check that the agent can work here, shared by every slot
	// (work_preflight.go, #6579); nil: none.
	pre *preflight
	// help is what the agent's own help says (agentHelp), machine this
	// computer's name and startLine the command that starts this worker again
	// (ownStartCommand), sent in every wait.
	help, machine, startLine string
	// fastEnd and fastLease: this run's agent ended at once with its claim
	// held; its claim is given back as such (releaseFast).
	fastEnd   bool
	fastLease string
}

// agentFlagHelp is the --agent flag's help: every agent adapter Mergepace
// knows, in the order a worker looks for them, then any command.
func agentFlagHelp() string {
	var names []string
	for _, a := range agentpkg.All() {
		names = append(names, a.Name())
	}
	return strings.Join(names, ", ") + ", or any command (gets the task on stdin)"
}

func runWork(args []string) error {
	fs := flag.NewFlagSet("work", flag.ContinueOnError)
	agent := fs.String("agent", "", agentFlagHelp())
	role := fs.String("role", "", "builder, reviewer or planner: serve that role only (every role signed in here when left out)")
	light := fs.String("light", "", "agent arguments for light tasks, in place of the agent's light preset (serves light tasks when set)")
	standard := fs.String("standard", "", "agent arguments for standard tasks, in place of the agent's standard preset")
	strong := fs.String("strong", "", "agent arguments for strong tasks, in place of the agent's strong preset (serves strong tasks when set)")
	tiersFlag := fs.String("tiers", "", "the tiers to serve with the agent's presets, e.g. light,standard,strong (default: standard)")
	agentArgs := fs.String("agent-args", "", "replaces the agent's headless defaults (the options that let it edit files and run commands without asking)")
	printOnly := fs.Bool("print", false, "show what runs on each tier, the agent's defaults and how to install it, then exit")
	jsonOut := fs.Bool("json", false, "with --print: answer in JSON, for scripts (adds whether this machine's keys work)")
	once := fs.Bool("once", false, "one pass, then exit")
	every := fs.Duration("every", time.Minute, "how often to ask for work")
	base := fs.String("args", "", "extra agent arguments for every run, after the defaults and the tier's")
	repo := fs.String("repo", "", "only this repository of the access key")
	name := fs.String("name", "", "the agent's name (default: worker-<this machine>)")
	poll := fs.Bool("poll", false, "ask for work every --every instead of waiting for Mergepace to start this worker")
	nslots := fs.Int("slots", 0, "how many starts to run at once, 1 to 8 (default 1)")
	settings := fs.String("settings", "", "settings file (default: work.json beside the access keys); flags win over it")
	dir := fs.String("dir", "", "where each start's fresh folder is made (default: mergepace/work in your cache folder)")
	clone := fs.String("clone", "", `clone each repository into the start's folder from this address, "{repo}" being owner/name, e.g. "https://git.example.com/{repo}.git" (default: an empty folder; the agent fetches the code itself)`)
	openPRCmd := fs.String("open-pr", "", `for agents that can't open pull requests: after each builder run, commit and push a branch with this computer's git sign-in, then run this command to open the pull request, e.g. 'gh pr create --head "$MERGEPACE_BRANCH" --title "$MERGEPACE_PR_TITLE" --body "$MERGEPACE_PR_BODY"' (needs --clone)`)
	setup := fs.String("setup", "", "which setup to start, when this computer has several (mergepace work lists them)")
	maxMinutes := fs.Int("max-minutes", 0, "stop the agent and exit after this many minutes (0: no limit), e.g. a CI job's time limit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := noExtraArgs(fs); err != nil {
		return err
	}
	if *jsonOut && !*printOnly {
		return errors.New("--json goes with --print: mergepace work --print --json")
	}
	// fail is how a problem with the settings ends the run: with --json
	// it is part of the answer, which still says whether the keys work.
	fail := func(err error) error {
		if *jsonOut {
			return printWorkJSON(stdout, nil, err)
		}
		return err
	}
	defer keepSetupPick()()
	// With several setups (#1899): the one named, or without a person
	// to ask the first one, as with one.
	if err := chooseSetup(strings.TrimSpace(*setup), "work", workInteractive() && !*printOnly); err != nil {
		return fail(err)
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	cfg, err := readWorkSettings(*settings)
	if err != nil {
		return fail(err)
	}
	for _, o := range []struct {
		name string
		dst  *string
		val  string
	}{{"agent", agent, cfg.Agent}, {"role", role, cfg.Role}, {"light", light, cfg.Light}, {"standard", standard, cfg.Standard}, {"strong", strong, cfg.Strong},
		{"tiers", tiersFlag, cfg.Tiers}, {"args", base, cfg.Args}, {"repo", repo, cfg.Repo}, {"name", name, cfg.Name}, {"dir", dir, cfg.Dir}, {"clone", clone, cfg.Clone}, {"open-pr", openPRCmd, cfg.OpenPR}} {
		if !set[o.name] && o.val != "" {
			*o.dst = o.val
		}
	}
	// --agent-args "" is a choice (no defaults at all), so it counts when set.
	var replaceDefaults *string
	switch {
	case set["agent-args"]:
		replaceDefaults = agentArgs
	case cfg.AgentArgs != nil:
		replaceDefaults = cfg.AgentArgs
	}
	if !set["slots"] && cfg.Slots != 0 {
		*nslots = cfg.Slots
	}
	if *nslots == 0 {
		*nslots = 1
	}
	if *nslots < 1 || *nslots > maxSlots {
		return fail(fmt.Errorf("--slots must be from 1 to %d", maxSlots))
	}
	if *every < time.Second {
		return fail(errors.New("--every must be at least 1s"))
	}
	if *maxMinutes < 0 {
		return fail(errors.New("--max-minutes must be 0 (no limit) or more"))
	}
	// --print --json keeps saying no agent is set, for the container's
	// start (#1406).
	if strings.TrimSpace(*agent) == "" && !*jsonOut {
		*agent = findAgent(context.Background(), workInteractive(), *once || *poll)
	}
	if strings.TrimSpace(*agent) == "" {
		if *jsonOut {
			// Not set up yet: no agent named, and no error.
			return printWorkJSON(stdout, nil, nil)
		}
		return errors.New(`say which agent to run: --agent claude, --agent codex or --agent "<command>"`)
	}
	if *role != "" && !workerRole(*role) {
		return fail(errors.New("--role must be builder, reviewer or planner"))
	}
	*openPRCmd = strings.TrimSpace(*openPRCmd)
	if *openPRCmd != "" && strings.TrimSpace(*clone) == "" {
		return fail(errOpenPRNeedsClone)
	}
	adapter, _ := agentpkg.For(strings.TrimSpace(*agent))
	tiers, err := workTiers(adapter, tierChoice{tiers: *tiersFlag, base: *base, agentArgs: replaceDefaults,
		override: map[string]string{"light": *light, "standard": *standard, "strong": *strong}})
	if err != nil {
		return fail(err)
	}
	if *printOnly {
		pw := &workCmd{agent: strings.TrimSpace(*agent), tiers: tiers, openPR: *openPRCmd}
		if *jsonOut {
			return printWorkJSON(stdout, pw, nil)
		}
		pw.printWork(os.Stdout)
		return nil
	}
	// A CI job has no local login: with --once it signs in with the job's
	// identity token or MERGEPACE_TOKEN instead (cilogin.go).
	inCI := *once && !loggedIn(*role)
	// The agent must be installed: a CI job and a person at a terminal
	// fix it now, before signing in; a service or a container keeps
	// waiting instead (below). --once and --poll never wait for
	// Mergepace, so they can't tell it the agent isn't ready: they fail
	// at once too, with the command to run, rather than do nothing.
	interactive := inCI || *once || *poll || workInteractive()
	// Agents as separate users (#654), when an admin set them up: checked
	// before any work is taken. A CI job's runner is its own machine.
	var au *agentUsers
	if !inCI {
		var err error
		if au, err = agentUsersFor(user.Current); err != nil {
			return err
		}
	}
	// Separate agent users install and sign in to the agent as
	// themselves, checked below through the runner.
	if interactive && au == nil {
		if err := agentReady(context.Background(), adapter, false); err != nil {
			return err
		}
	}
	var keys []workerKey
	if !inCI {
		var err error
		if keys, err = pickKeys(*role); err != nil {
			return err
		}
		if *repo != "" {
			keys = slices.DeleteFunc(keys, func(k workerKey) bool { return !containsFold(k.Repos, *repo) })
			if len(keys) == 0 {
				return fmt.Errorf("no signed-in access key covers %s", *repo)
			}
		}
	}
	n := strings.TrimSpace(*name)
	if n == "" {
		host, _ := os.Hostname()
		n = defaultWorkerName(host, pickedSetup.sub)
	}
	w := &workCmd{agent: strings.TrimSpace(*agent), tiers: tiers, name: n, only: *repo, out: os.Stdout,
		client: serverClient(), run: runAgent, slots: newSlots(*nslots), dir: *dir, clone: *clone, openPR: *openPRCmd, own: &ownPRs{}, version: version, ff: newFailFast()}
	if host, err := os.Hostname(); err == nil {
		w.machine = workerstate.Machine(strings.TrimSuffix(host, ".local"))
	}
	w.startLine = ownStartCommand()
	var roles []string
	for _, k := range keys {
		roles = append(roles, k.Role)
	}
	if au != nil {
		for _, r := range roles {
			if err := checkAgentUser(context.Background(), au, r); err != nil {
				return err
			}
		}
		w.runner, w.separate = au.Runner, true
		differs := runnerDiffers(au.Runner)
		w.keyEnv, w.runnerSaves = runnerKeyEnv(adapter, au, differs, os.Getenv, w.out), !differs
		if *dir != "" {
			fmt.Fprintln(w.out, "--dir is left out: each start's folder is made in its agent user's own cache folder.")
		}
	}
	if au == nil {
		// A worker killed hard leaves its starts' folders behind.
		if n := sweepStartDirs(w.workBase(), time.Now()); n > 0 {
			fmt.Fprintf(w.out, "Removed %d old start folders a stopped worker left in %s.\n", n, w.workBase())
		}
	}
	// And signed in: a CI job signs in with its own secret; separate
	// agent users are each checked as themselves, through the runner. A
	// person at a terminal signs in now; a service or a container keeps
	// waiting, offered nothing, and checks again every minute (#1071).
	check := agentCheck(func(ctx context.Context) (string, []string) { return agentState(ctx, adapter, true), nil })
	if au != nil && adapter != nil {
		var once sync.Once
		check = func(ctx context.Context) (string, []string) {
			return agentUserState(ctx, au, roles, adapter, w.keyEnv != "", w.out, &once)
		}
	}
	switch {
	case inCI:
	case interactive && au == nil:
		if err := agentReady(context.Background(), adapter, true); err != nil {
			return err
		}
	case interactive:
		if st, who := check(context.Background()); st != "" {
			fix := newAgentFix(agentUserList(au, roles), os.Getenv).only(who)
			return fmt.Errorf("%s: %s, then run mergepace work again", fix.stateLine(adapter, st), fix.step(adapter, st))
		}
	default:
		w.ready = newAgentWatch(context.Background(), adapter, check, newAgentFix(agentUserList(au, roles), os.Getenv), w.out)
	}
	if adapter != nil && !inCI && au == nil {
		w.pre = newPreflight(w.out, adapter.Spec().Title, nil)
		defer w.pre.done()
	}
	if au == nil {
		w.help = agentHelp(context.Background(), adapter)
	} else if w.clone != "" && agentpkg.KeepsTopGit(adapter) {
		fmt.Fprintf(w.out, "%s can't make a branch in the folder it starts in, so leave --clone out: it clones the repository itself.\n", adapter.Spec().Title)
	}
	if k := agentKeyEnv(adapter, os.Getenv); !inCI && k != "" && (au == nil || w.keyEnv != "") {
		fmt.Fprintln(w.out, keyLine(adapter, k))
	}
	printLooser(w.out, adapter, tiers)
	if w.openPR != "" {
		fmt.Fprintln(w.out, openPRLine(w.openPR))
	}
	if au == nil && !inCI {
		// Said once: the agents' commits then carry no computer's address (#1904).
		if line := authorStartLine(context.Background(), adapter); line != "" {
			fmt.Fprintln(w.out, line)
		}
	}
	if !inCI && len(keys) > 0 {
		fmt.Fprintln(w.out, separationLine(au, roles, keys[0].Server))
	}
	if w.adapter() == nil {
		fmt.Fprintf(w.out, "This agent command isn't %s, so its usage can't be read: its runs count as \"not known\".\n", strings.Join(agentpkg.Names(), " or "))
	}
	// The agent runs in its own process group, so a Ctrl-C or SIGTERM to
	// the worker doesn't reach it: stop it (and give its task back) here.
	// A second one quits at once.
	ctx, stop := signalContext(context.Background(), os.Stderr)
	defer stop()
	if *maxMinutes > 0 {
		limit := time.Duration(*maxMinutes) * workMinute
		var cancel context.CancelFunc
		ctx, cancel = workLimitContext(ctx, limit)
		defer cancel()
	}
	timeUp := func(err error) error { return timeUpErr(ctx, err, *maxMinutes) }
	if inCI {
		return timeUp(w.ciRun(ctx, *role, *repo))
	}
	var wg sync.WaitGroup
	defer wg.Wait() // starts still running end (their context ended) before exit
	errs := make([]error, len(keys))
	var kwg sync.WaitGroup
	for i, k := range keys {
		kw := w.fork()
		kw.key = k
		kw.runAs = au.forRole(k.Role)
		if k.Role == "builder" {
			// Before waiting for work: can a run reach each repository
			// (#6510)? A builder that can't would take tasks and give them
			// back unfinished, so it doesn't wait for work there.
			pf := gitPreflight(ctx, kw.client, k.Server, k.Token, kw.repos(), kw.clone, kw.runAs != "")
			for _, line := range pf.Warn {
				fmt.Fprintln(w.out, gitUncheckedLine(line))
			}
			for _, line := range pf.Notes {
				fmt.Fprintln(w.out, line)
			}
			if len(pf.Bad) > 0 {
				var good []string
				for _, r := range kw.repos() {
					if why, bad := pf.Bad[r]; bad {
						fmt.Fprintf(w.out, "This builder doesn't take work on %s: %s. Fix that, then run mergepace work again.\n", serverText(r), why)
					} else {
						good = append(good, r)
					}
				}
				if len(good) == 0 {
					errs[i] = errors.New("this computer's builder can't reach any repository it serves, so it doesn't wait for work: fix what is said above, then run mergepace work again")
					continue
				}
				kw.key.Repos, kw.only = good, ""
			}
		}
		fmt.Fprintln(w.out, workingLine(k.Role, kw.repos(), kw.served(), *nslots, len(keys), *poll, *every))
		if w.pre != nil && w.pre.probe == nil {
			// The first key that serves tries the agent for all of them. Set
			// before it starts: w itself has no key.
			w.pre.probe = kw.probe
		}
		kwg.Add(1)
		go func() {
			defer kwg.Done()
			errs[i] = kw.serve(ctx, &wg, *every, *poll, *once)
		}()
	}
	kwg.Wait()
	// One key being refused stops only its role; the others keep working.
	var out []error
	for _, e := range errs {
		if e != nil {
			out = append(out, e)
		}
	}
	return timeUp(errors.Join(out...))
}

// serve works one key until ctx ends or the key is refused: it waits for
// Mergepace to start it (or asks every `every`), running each start in a
// slot of its own.
func (w *workCmd) serve(ctx context.Context, wg *sync.WaitGroup, every time.Duration, poll, once bool) error {
	// Wait for Mergepace to start this worker; servers without waits (or
	// --poll) are asked every `every` instead.
	if !poll && !once {
		backoff := time.Second
		lastMsg := ""
		for {
			if !w.slots.waitFree(ctx) {
				return ctx.Err()
			}
			offers, err := w.waitOffers(ctx)
			switch {
			case err == nil:
				backoff = time.Second
				lastMsg = ""
				for _, o := range offers {
					wg.Add(1)
					go func() {
						defer wg.Done()
						defer w.slots.release()
						if err := w.fork().runStartWhy(ctx, o.repo, o.token, o.startID, o.tier, o.why); err != nil {
							fmt.Fprintln(os.Stderr, "mergepace:", err)
						}
					}()
				}
				continue
			case errors.Is(err, errNoWaits):
				fmt.Fprintln(w.out, "This server can't start waiting workers; asking for work every", every, "instead.")
			case errors.Is(err, errKeyStopped) || errors.Is(err, errUpgrade) || ctx.Err() != nil:
				return err
			case errors.Is(err, errTooManyWaits):
				// Too many waiting: ask once, then try waiting again later
				// (not before the server's Retry-After).
				if perr := w.pass(ctx); perr != nil {
					fmt.Fprintln(os.Stderr, "mergepace:", perr)
				}
				var rl *retryLater
				d := spread(every)
				if errors.As(err, &rl) {
					d = max(d, rl.d)
				}
				if !w.sleepFor(ctx, d) {
					return ctx.Err()
				}
				continue
			default:
				d := jitter(backoff)
				var rl *retryLater
				if errors.As(err, &rl) {
					// The server said when to ask again; say the same line once.
					if rl.err != nil && err.Error() != lastMsg {
						fmt.Fprintln(cmpWriter(w.warn, os.Stderr), "mergepace:", err)
						lastMsg = err.Error()
					}
					d = rl.d
					if rl.grow {
						d = max(d, jitter(backoff))
						backoff = min(backoff*2, 5*time.Minute)
					}
				} else {
					fmt.Fprintln(os.Stderr, "mergepace:", err)
					// Reconnect with full jitter, doubling up to 5 minutes.
					backoff = min(backoff*2, 5*time.Minute)
				}
				if !w.sleepFor(ctx, d) {
					return ctx.Err()
				}
				continue
			}
			break
		}
	}
	for {
		err := w.pass(ctx)
		if once || errors.Is(err, errKeyStopped) || errors.Is(err, errUpgrade) || ctx.Err() != nil {
			return err // --once: a failed pass fails the job
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "mergepace:", err)
		}
		if !sleepCtx(ctx, spread(every)) {
			return ctx.Err()
		}
	}
}

// workInteractive says whether a person is at a terminal to install or
// sign in to the agent now (replaced in tests).
var workInteractive = func() bool { return loginInteractive() }

// workMinute is --max-minutes' unit (shorter in tests).
var workMinute = time.Minute

// workLimitContext ends ctx with errTimeLimit after limit (replaced in tests,
// which end it when the agent has started rather than by a timer).
var workLimitContext = func(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, limit, errTimeLimit)
}

// errTimeLimit is the cause of the context's end when --max-minutes is up.
var errTimeLimit = errors.New("the --max-minutes limit was reached")

// timeUpErr turns err into a plain message when ctx ended at the time
// limit (--max-minutes). A pass that succeeded as the limit came stays a
// success.
func timeUpErr(ctx context.Context, err error, maxMinutes int) error {
	if err == nil {
		return nil
	}
	if errors.Is(context.Cause(ctx), errTimeLimit) {
		return fmt.Errorf("stopped: the time limit (--max-minutes %d) was reached, so the agent and the programs it started were stopped and any task it held was given back", maxMinutes)
	}
	return err
}

// notifyContext is signal.NotifyContext (replaced in tests).
var notifyContext = signal.NotifyContext

// signalContext ends on the first Ctrl-C or SIGTERM, so the worker can stop
// the agent and give its task back; after that the signals are no longer
// caught, so a second one quits at once.
func signalContext(parent context.Context, msg io.Writer) (context.Context, func()) {
	ctx, stop := notifyContext(parent, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		select {
		case <-done:
		case <-ctx.Done():
			select {
			case <-done: // ended by the worker, not by a signal
			default:
				if parent.Err() == nil {
					stop()
					fmt.Fprintln(msg, "mergepace: stopping the agent and giving its task back; press Ctrl-C again to quit at once.")
				}
			}
		}
	}()
	var once sync.Once
	// The returned func waits for the watcher to finish, so nothing is
	// written after it returns.
	return ctx, func() { once.Do(func() { close(done) }); stop(); <-exited }
}

// sleepCtx waits d, or less when ctx ends first (then it returns false).
func cmpWriter(w, def io.Writer) io.Writer {
	if w != nil {
		return w
	}
	return def
}

func (w *workCmd) sleepFor(ctx context.Context, d time.Duration) bool {
	if w.sleep != nil {
		return w.sleep(ctx, d)
	}
	return sleepCtx(ctx, d)
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// loggedIn says whether a worker key for role (any role when "") is
// saved on this computer by mergepace login or setup.
func loggedIn(role string) bool {
	roles := workerRoles
	if role != "" {
		roles = []string{role}
	}
	for _, r := range roles {
		// No config directory (path "") counts as no login.
		if _, path, err := readKey(r); err == nil || (path != "" && !errors.Is(err, fs.ErrNotExist)) {
			return true // a broken key file is reported by pickKey
		}
	}
	return false
}

// pickKey is the signed-in worker key for role (or the only one).
func pickKey(role string) (workerKey, error) {
	if role != "" {
		k, _, err := readKey(role)
		if err != nil {
			return k, fmt.Errorf("no %s worker is signed in on this computer: run mergepace login", role)
		}
		return k, nil
	}
	var found []workerKey
	var roles []string
	for _, r := range workerRoles {
		if k, _, err := readKey(r); err == nil {
			found, roles = append(found, k), append(roles, r)
		}
	}
	switch len(found) {
	case 0:
		return workerKey{}, errors.New("no worker is signed in on this computer: run mergepace login")
	case 1:
		return found[0], nil
	}
	return workerKey{}, fmt.Errorf("a %s are signed in: say which with %s (run one worker for each)", andList(roles), roleFlags(roles))
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

// defaultWorkerName is the agent's name when none is set: worker-<host>,
// and for a setup beside the first (sub, #1899) its name after it, so two
// setups side by side are two agents.
func defaultWorkerName(host, sub string) string {
	n := "worker-" + cleanName(host)
	if sub == "" {
		return n
	}
	if n += "-" + sub; len(n) > 60 {
		n = strings.TrimRight(n[:60], "-")
	}
	return n
}

func cleanName(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		}
		return '-'
	}, s)
	if len(s) > 40 {
		s = s[:40]
	}
	if s == "" {
		return "machine"
	}
	return s
}

// spread is d give or take 20%.
func spread(d time.Duration) time.Duration {
	n, err := rand.Int(rand.Reader, big.NewInt(int64(d/5)*2+1))
	if err != nil {
		return d
	}
	return d - d/5 + time.Duration(n.Int64())
}

func (w *workCmd) repos() []string {
	if w.only != "" {
		return []string{w.only}
	}
	return w.key.Repos
}

// served is the tiers this worker serves, weakest first.
func (w *workCmd) served() []string {
	var out []string
	for _, t := range []string{"light", "standard", "strong"} {
		if _, ok := w.tiers[t]; ok {
			out = append(out, t)
		}
	}
	return out
}

// top is the strongest tier served.
func (w *workCmd) top() string {
	s := w.served()
	return s[len(s)-1]
}

// adapter is the agent adapter named by --agent, nil for any other command.
func (w *workCmd) adapter() agentpkg.Adapter {
	a, _ := agentpkg.For(w.agent)
	return a
}

// findAgent is the agent the worker runs when neither a flag nor work.json
// names one (#2274): the one installed here (several: asked at a terminal,
// the first otherwise). With none installed it is "" where someone sees
// the error at once (at a terminal, or exits: --once or --poll), so
// they're told what to type; a service or a container runs the first
// agent instead and waits until it is installed, as setup tells it. Agents
// as separate users (#654) are installed as themselves, so this account
// can't look: "".
func findAgent(ctx context.Context, terminal, exits bool) string {
	if au, err := agentUsersFor(user.Current); err != nil || au != nil {
		return ""
	}
	term := setupTerm{in: os.Stdin, out: os.Stderr, interactive: terminal}
	if found := installedAgents(ctx); len(found) > 0 {
		return chooseAgent(term, found).Name()
	}
	if all := agentpkg.All(); !terminal && !exits && len(all) > 0 {
		fmt.Fprintf(term.out, "No agent Mergepace knows is installed on this machine, so the worker runs %s.\n", agentTitle(all[0]))
		return all[0].Name()
	}
	return ""
}

// errKeyStopped: the worker key no longer works; asking again won't help.
var errKeyStopped = errors.New("the access key no longer works")

// call posts body to path with token and decodes the answer into out.
func (w *workCmd) call(ctx context.Context, path, token string, body, out any) (int, error) {
	code, err := postServer(ctx, w.client, w.key.Server, path, token, body, out)
	// Only the worker key being refused stops the worker; a start key
	// that ended (3 hours, cancelled) ends just that start.
	if err != nil && code == http.StatusUnauthorized && token == w.key.Token {
		return code, fmt.Errorf("%w: %s Run mergepace login again", errKeyStopped, err)
	}
	return code, err
}

// serverClient is the HTTP client the worker, its agent runner and its git
// helper ask Mergepace (MERGEPACE_URL) with.
func serverClient() *http.Client { return &http.Client{Timeout: time.Minute} }

// postServer posts body to server's path with token and decodes the answer
// into out. An answer of 300 or more is an error with the server's own
// words, cleaned for the terminal (serverText), or the status.
func postServer(ctx context.Context, client *http.Client, server, path, token string, body, out any) (int, error) {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(server, "/")+path, bytes.NewReader(b))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("couldn't reach Mergepace at %s", server)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if out != nil {
		_ = json.Unmarshal(raw, out)
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		// The server's words are cleaned before they reach the terminal.
		e.Error = serverText(e.Error)
		if e.Error == "" {
			e.Error = fmt.Sprintf("Mergepace answered %d", resp.StatusCode)
		}
		return resp.StatusCode, errors.New(e.Error)
	}
	return resp.StatusCode, nil
}

// pass asks each repository once and runs the agent where there is work.
func (w *workCmd) pass(ctx context.Context) error {
	if w.ready.current(ctx) != "" {
		return nil // the agent isn't ready: take nothing (newAgentWatch said why)
	}
	if !w.pre.allowed(ctx) {
		return nil // the agent can't work here: take nothing (the check said why)
	}
	var errs []error
	for _, repo := range w.repos() {
		// A start needs a slot; when all are busy, ask again next time.
		if !w.slots.tryAcquire() {
			return errors.Join(errs...)
		}
		release := w.slots.release
		var peek struct {
			Work   bool  `json:"work"`
			PRs    []int `json:"prs"`
			Strong bool  `json:"strong"`
			// PRTasks: for each pull request, the tasks it says it closes;
			// nil when Mergepace didn't say (an older server, or it
			// couldn't read them).
			PRTasks map[int][]string `json:"pr_tasks"`
			// Labels: for a planner key, the repository's labels its
			// role text names; nil when Mergepace didn't say (an older
			// server, or it couldn't read them).
			Labels *repoLabels `json:"labels"`
			// Rule and Task: for a planner or improver key, which start
			// the work is for (a question, a plan, follow-ups); "" when
			// Mergepace didn't say (an older server).
			Rule string `json:"rule"`
			Task string `json:"task"`
		}
		if _, err := w.call(ctx, "/api/v1/work/peek", w.key.Token, map[string]string{"repo": repo, "tier": w.top()}, &peek); err != nil {
			if errors.Is(err, errKeyStopped) {
				release()
				return err
			}
			release()
			errs = append(errs, fmt.Errorf("%s: %w", repo, err))
			continue
		}
		if w.key.Role == "reviewer" && len(peek.PRs) > 0 {
			// Not the pull requests this process's builders worked on.
			peek.PRs = slices.DeleteFunc(peek.PRs, func(pr int) bool {
				return w.own.skipReview(repo, pr, peekTasks(peek.PRTasks, pr), time.Now())
			})
			peek.Work = peek.Work && len(peek.PRs) > 0
		}
		if !peek.Work {
			release()
			continue
		}
		if w.key.Role == "planner" && peek.Labels == nil {
			// No guessing the labels: a planner on the defaults would
			// look for, and remove, the wrong ones (fail closed).
			release()
			fmt.Fprint(w.out, noLabelsLine(repo))
			continue
		}
		var tasks *[]string
		if len(peek.PRs) == 1 {
			tasks = peekTasks(peek.PRTasks, peek.PRs[0])
		}
		err := w.fork().start(ctx, repo, peek.PRs, tasks, peek.Strong, peek.Labels, peek.Rule, peek.Task)
		release()
		if err != nil {
			if errors.Is(err, errKeyStopped) {
				return err
			}
			errs = append(errs, fmt.Errorf("%s: %w", repo, err))
		}
	}
	return errors.Join(errs...)
}

// peekTasks is the tasks pull request pr closes, from a peek's pr_tasks
// (byPR): nil when the peek didn't say.
func peekTasks(byPR map[int][]string, pr int) *[]string {
	if byPR == nil {
		return nil
	}
	t := append([]string{}, byPR[pr]...)
	return &t
}
