package main

// mergepace setup: --server and --code (#1070, setupcode.go below) set a
// machine up with a setup code from Mergepace's screen, check that its
// agent is installed and signed in, then start the worker, or with
// --service install it as a service (setup_service.go, #1071); --agent-user
// (#654), run once as root, makes the agents run as separate users that
// can't read the worker's keys. Design for --agent-user:
// docs/design/launch/README.md, "The agents you need, set up in one step" ›
// "4. One worker, many slots" › "Agents can't read the keys"; decisions on
// #654: one agent user per role (<user>-builder, <user>-reviewer), so slots
// of one role can't read the other role's start keys through /proc, and a
// narrow sudoers drop-in: the worker's user may run only Mergepace's agent
// runner, only as the agent users, without a password.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
)

// Where setup puts what it installs; under setupSys.root in tests.
const (
	// agentRunner is the root-owned copy of this program the worker runs
	// as an agent user: the worker's own copy is usually in its home
	// folder, which the agent users can't read.
	agentRunner = "/usr/local/lib/mergepace/mergepace"
	// agentUsersDir holds one file per worker user naming its agent users.
	agentUsersDir = "/etc/mergepace"
	sudoersDir    = "/etc/sudoers.d"
)

// agentEnvKeep is what the runner may take from the worker through sudo:
// the start's variables (runOne), the start key among them. Nothing else
// of the worker's environment reaches the agent.
var agentEnvKeep = []string{"MERGEPACE_URL", "MERGEPACE_TOKEN", "MERGEPACE_START_ID", "MERGEPACE_TIER", "MERGEPACE_REPO", "MERGEPACE_AGENT"}

// agentUsers is the file setup writes for one worker user: the agent user
// for each role and the runner to start them with.
type agentUsers struct {
	Worker   string `json:"worker"`
	Builder  string `json:"builder"`
	Reviewer string `json:"reviewer"`
	// Planner is "" in a file an older setup wrote (#2499): no planner
	// runs until setup --agent-user is run again.
	Planner string `json:"planner,omitempty"`
	Runner  string `json:"runner"`
}

// forRole is the agent user of role ("" when none: a role without its
// own agent user never borrows another role's).
func (a *agentUsers) forRole(role string) string {
	if a == nil {
		return ""
	}
	switch role {
	case "builder":
		return a.Builder
	case "reviewer":
		return a.Reviewer
	case "planner":
		return a.Planner
	}
	return ""
}

// base is the name setup --agent-user was given (the builder's user
// without "-builder").
func (a *agentUsers) base() string { return strings.TrimSuffix(a.Builder, "-builder") }

// setupSys is what setup touches on the machine (replaced in tests).
type setupSys struct {
	goos   string
	euid   func() int
	getenv func(string) string
	lookup func(name string) (*user.User, error)
	run    func(argv ...string) error // useradd, visudo
	exe    func() (string, error)
	root   string // prefix for every path written ("" on a real machine)
	out    io.Writer
}

func realSetupSys() setupSys {
	return setupSys{goos: runtime.GOOS, euid: os.Geteuid, getenv: os.Getenv, lookup: user.Lookup, exe: os.Executable, out: os.Stdout,
		run: func(argv ...string) error {
			out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
			if err != nil {
				return fmt.Errorf("%s failed: %v: %s", shellJoin(argv), err, strings.TrimSpace(string(out)))
			}
			return nil
		}}
}

func runSetup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	server := fs.String("server", os.Getenv("MERGEPACE_URL"), "the Mergepace server's address (the line from Mergepace's screen gives it)")
	code := fs.String("code", "", "the setup code from Mergepace's Agents screen (the line to copy there gives it)")
	service := fs.Bool("service", false, "install the worker as a service that starts with this machine (a systemd user unit on Linux, a launchd agent on macOS) instead of running it here")
	agentUser := fs.String("agent-user", "", "run the agents as separate users that can't read this worker's keys: <user>-builder, <user>-reviewer and <user>-planner (run once as root, with sudo from the worker's account)")
	worker := fs.String("worker", "", "with --agent-user: the account that runs the worker, when it isn't the one that ran sudo (e.g. building an image as root)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil // --help printed the help
		}
		return err
	}
	if err := noExtraArgs(fs); err != nil {
		return err
	}
	if strings.TrimSpace(*agentUser) != "" {
		if *service {
			return errors.New("--agent-user and --service are two steps: run sudo mergepace setup --agent-user first, then mergepace setup --service from the worker's account")
		}
		if *code != "" {
			return errors.New("--agent-user and --code are two steps: run the line from Mergepace's screen first, then sudo mergepace setup --agent-user")
		}
		return setupAgentUsers(realSetupSys(), strings.TrimSpace(*agentUser), strings.TrimSpace(*worker))
	}
	if strings.TrimSpace(*worker) != "" {
		return fmt.Errorf("--worker goes with --agent-user: %s --worker %s", setupCmd(os.Executable, ""), shellQuote(strings.TrimSpace(*worker)))
	}
	finish := startWorker
	if *service {
		// Before the code is used: on a system without a service manager
		// Mergepace knows, nothing is traded or saved.
		if err := serviceSupported(setupGOOS); err != nil {
			return err
		}
		finish = startService
	}
	if strings.TrimSpace(*code) == "" && *service {
		// The machine is already set up: only the service is new.
		if len(workingRoles(*server, time.Now())) == 0 {
			return errors.New("set this machine up first: run the line from Mergepace's Agents screen with --service at its end")
		}
		return readyThenStart(context.Background(), setupIO(), finish, true)
	}
	if strings.TrimSpace(*code) == "" {
		return fmt.Errorf("say what to set up: copy the line from Mergepace's Agents screen (it runs mergepace setup --server <server> --code <code>), or %s makes the agent users <name>-builder, <name>-reviewer and <name>-planner", setupCmd(os.Executable, ""))
	}
	u, ok := parseServer(*server)
	if !ok {
		return fmt.Errorf("%q: %s; give the server with --server https://mergepace.example.com (the line from Mergepace's screen has it)", shownRaw(*server), notAnAddress)
	}
	host, _ := os.Hostname()
	return setupWithCode(context.Background(), u, strings.TrimSpace(*code), host, os.Stdout, time.Sleep, finish, *service)
}

// setupGOOS is the system setup runs on (replaced in tests).
var setupGOOS = runtime.GOOS

// startWorker runs the worker once setup is done (replaced in tests): it
// reads the settings file setup wrote.
var startWorker = func() error { return runWork(setupAgentArgs()) }

// startService installs the worker as a service instead (replaced in
// tests), after showing what it runs ("Looser:" lines included).
var startService = func() error {
	if err := runWork(append([]string{"--print"}, setupAgentArgs()...)); err != nil {
		return err
	}
	sys, err := realServiceSys()
	if err != nil {
		return err
	}
	return installService(sys)
}

// setupPicked is the agent setup picked but didn't save (#2274: none
// installed here, so the worker finds one installed later itself), for
// startWorker and startService: "" when it saved one, or picked none.
var setupPicked string

// setupAgentArgs is the arguments that hand the worker setupPicked: the
// worker started now runs it, while the settings (and so the service,
// which runs plain mergepace work) still name no agent.
func setupAgentArgs() []string {
	if setupPicked == "" {
		return nil
	}
	return []string{"--agent", setupPicked}
}

// workingRoles is the roles this machine has a working (not expired)
// worker key for: on server, when it is given (--server, or
// MERGEPACE_URL), otherwise on any server.
func workingRoles(server string, now time.Time) []string {
	if u, ok := parseServer(server); ok {
		return setUpFor(u, now)
	}
	var roles []string
	for _, r := range workerRoles {
		if k, _, err := readKey(r); err == nil && now.Before(k.Expires) {
			roles = append(roles, r)
		}
	}
	return roles
}

// setupTerm is where setup asks a person at a terminal (replaced in
// tests): in and out, and whether both are a terminal.
type setupTerm struct {
	in          io.Reader
	out         io.Writer
	interactive bool
}

// setupIO is this process's terminal.
var setupIO = func() setupTerm {
	return setupTerm{in: os.Stdin, out: os.Stdout, interactive: loginInteractive()}
}

// setupIOTo is setupIO writing to out.
func setupIOTo(out io.Writer) setupTerm {
	t := setupIO()
	t.out = out
	return t
}

// readyThenStart gets the worker's agent ready (setupAgent), then starts
// the worker with finish (service: finish installs it as a service).
func readyThenStart(ctx context.Context, term setupTerm, finish func() error, service bool) error {
	cfg, err := readWorkSettings("")
	if err != nil {
		return err
	}
	// One reader for every question setup asks, so nothing typed ahead is
	// lost between them.
	term.in = bufio.NewReader(term.in)
	// Separate agent users each sign in as themselves (setup
	// --agent-user said how); the worker checks them as each of them.
	au, auErr := agentUsersFor(user.Current)
	if auErr != nil {
		fmt.Fprintf(term.out, "Couldn't check the agent's sign-in here: %v\n", auErr)
	}
	look := auErr == nil && au == nil
	// Agent users made before planners had their own (#2499): a planner
	// never runs as another role's user, so the worker would stop; say
	// the one command now instead.
	if au != nil && au.Planner == "" && slices.Contains(workingRoles("", time.Now()), "planner") {
		return fmt.Errorf("this machine now runs planner agents too, and they need their own agent user: run %s, then start the worker again", setupCmd(os.Executable, au.base()))
	}
	a, ok := agentpkg.For(strings.TrimSpace(cfg.Agent))
	if !ok {
		a = nil
	}
	if strings.TrimSpace(cfg.Agent) == "" {
		// The screen didn't name the agent (#1000): pick the one
		// installed here. Agent users install it as themselves, so this
		// account can't look.
		var installed bool
		a, installed = pickAgent(ctx, term, look)
		// #2274: with none installed, nothing is saved, so the worker
		// finds an agent installed later itself; the worker started now
		// still runs the one setup named (setupPicked).
		switch {
		case a != nil && (installed || !look):
			if _, err := setWorkSettings(func(c *workSettings) { c.Agent = a.Name() }); err != nil {
				return err
			}
		case a != nil:
			setupPicked = a.Name()
			defer func() { setupPicked = "" }()
		}
	}
	if look && a != nil {
		setupAgent(ctx, a, term, service)
	}
	return finish()
}

// setupAgent asks the agent adapter whether its agent is installed and
// signed in. At a terminal it gives the one command to run and waits for
// Enter, until the agent is ready (or the input ends); without one it
// doesn't wait: the worker waits instead, offered nothing, and checks
// again every minute. service says the worker is installed as a service
// next (whose own messages go to its log); otherwise the worker starts
// here and says itself what isn't ready, so setup doesn't say it too.
func setupAgent(ctx context.Context, a agentpkg.Adapter, term setupTerm, service bool) {
	in := bufio.NewReader(term.in)
	for {
		st := agentState(ctx, a, true)
		if st == "" {
			fmt.Fprintf(term.out, "%s is installed and signed in.\n", a.Spec().Title)
			return
		}
		if !term.interactive {
			if service {
				fmt.Fprintf(term.out, "%s: run %s on this machine. Until then the worker waits and Mergepace offers it nothing; it checks again every minute.\n", agentStateLine(a, st), agentStep(a, st))
			}
			return
		}
		fmt.Fprintf(term.out, "%s. Run %s in another terminal, then press Enter.\n", agentStateLine(a, st), agentStep(a, st))
		if _, err := in.ReadString('\n'); err != nil {
			if service {
				fmt.Fprintf(term.out, "No answer: the service waits, offered nothing, until you run %s here; it checks again every minute.\n", agentStep(a, st))
			} else {
				// At a terminal the worker stops at once and says what to run.
				fmt.Fprintln(term.out, "No answer.")
			}
			return
		}
	}
}

// pickAgent is the agent the worker runs when nothing names one: the agent
// adapter whose agent is installed here (look: whether this account can
// check), asking at a terminal only when there are several (chooseAgent).
// installed says one was found. With none installed (or look false) it is
// the first adapter, and setupAgent then gives the command to install it.
// nil only when there is no adapter.
func pickAgent(ctx context.Context, term setupTerm, look bool) (a agentpkg.Adapter, installed bool) {
	all := agentpkg.All()
	if len(all) == 0 {
		return nil, false
	}
	if !look {
		fmt.Fprintf(term.out, "The worker runs %s. To run another agent, set \"agent\" in %s.\n", agentTitle(all[0]), workSettingsPath())
		return all[0], false
	}
	found := installedAgents(ctx)
	if len(found) == 0 {
		fmt.Fprintf(term.out, "No agent Mergepace knows is installed on this machine, so the worker runs %s.\n", agentTitle(all[0]))
		return all[0], false
	}
	return chooseAgent(term, found), true
}

// installedAgents is the agent adapters whose agent is installed here, in
// the adapters' order.
func installedAgents(ctx context.Context) []agentpkg.Adapter {
	var found []agentpkg.Adapter
	for _, a := range agentpkg.All() {
		if agentState(ctx, a, false) == "" {
			found = append(found, a)
		}
	}
	return found
}

// chooseAgent is the one of found (at least one) the worker runs: the only
// one, or the first without a terminal; with several at a terminal it
// asks.
func chooseAgent(term setupTerm, found []agentpkg.Adapter) agentpkg.Adapter {
	switch {
	case len(found) == 1:
		fmt.Fprintf(term.out, "Found %s on this machine: the worker runs it.\n", agentTitle(found[0]))
		return found[0]
	case !term.interactive:
		fmt.Fprintf(term.out, "Found %s on this machine: the worker runs %s. To run another, set \"agent\" in %s.\n",
			agentTitles(found), agentTitle(found[0]), workSettingsPath())
		return found[0]
	}
	fmt.Fprintln(term.out, "Found several agents on this machine:")
	for i, a := range found {
		fmt.Fprintf(term.out, "  %d. %s\n", i+1, agentTitle(a))
	}
	in := bufio.NewReader(term.in)
	for {
		fmt.Fprintf(term.out, "Which one should the worker run? Press Enter for 1: ")
		line, err := in.ReadString('\n')
		line = strings.TrimSpace(line)
		if line == "" && err != nil {
			fmt.Fprintf(term.out, "\nNo answer: the worker runs %s.\n", agentTitle(found[0]))
			return found[0]
		}
		if line == "" {
			return found[0]
		}
		if n, convErr := strconv.Atoi(line); convErr == nil && n >= 1 && n <= len(found) {
			return found[n-1]
		}
		if err != nil {
			fmt.Fprintf(term.out, "\nNo answer: the worker runs %s.\n", agentTitle(found[0]))
			return found[0]
		}
		fmt.Fprintf(term.out, "Type a number from 1 to %d.\n", len(found))
	}
}

// agentTitle is the agent's name as people read it.
func agentTitle(a agentpkg.Adapter) string {
	return cmpOrStr(a.Spec().Title, a.Name())
}

// agentTitles is the agents' names as people read them: "A and B", "A, B
// and C".
func agentTitles(as []agentpkg.Adapter) string {
	var t []string
	for _, a := range as {
		t = append(t, agentTitle(a))
	}
	if len(t) < 2 {
		return strings.Join(t, "")
	}
	return strings.Join(t[:len(t)-1], ", ") + " and " + t[len(t)-1]
}

// setupWithCode sets this machine up with a setup code: it trades the code
// for a request, waits until the person who made the code approves it on
// Mergepace's screen, saves the keys (one per role), the screen's choices
// and the code's hash in the setup's folder (setup_folders.go), then
// starts the worker of that setup. A code is always used, also on a
// computer that already has a setup (#1899): that one stays as it is.
// Only the line this computer used before starts its setup again without
// the server, so a restarted container never uses its old code again.
func setupWithCode(ctx context.Context, u *url.URL, code, machine string, out io.Writer, sleep func(time.Duration), finish func() error, service bool) error {
	defer keepSetupPick()()
	hash := codeHash(u, code)
	e, used := setupWithHash(u, hash, time.Now())
	if service && (used && e.sub != "" || !used && len(listSetups()) > 0) {
		// Said before the code is used. The service runs the first
		// setup only; a second one has no service yet.
		fmt.Fprintln(out, "This computer already has a setup, and a service here runs only that one: the new setup runs in this window for now. Keep the window open while it works.")
		finish, service = startWorker, false
	}
	if used {
		usePickedSetup(e)
		fmt.Fprintf(out, "This computer used this line before, so the code isn't used again: starting %s (%s).\n", e.name, describeSetup(e.setupFacts))
		return readyThenStart(ctx, setupIOTo(out), finish, service)
	}
	ctx, cancel := context.WithTimeout(ctx, loginWait)
	defer cancel()
	got, err := tradeSetupCode(ctx, u, code, machine, out, sleep)
	if err != nil {
		return err
	}
	facts := answerFacts(u, got)
	place, replaces, others := placeForAnswer(facts)
	usePickedSetup(place)
	var roles []string
	for _, k := range got.Keys {
		k.Server = u.String()
		if _, err := saveKey(k); err != nil {
			return fmt.Errorf("saving the %s key: %w", k.Role, err)
		}
		roles = append(roles, k.Role)
	}
	path, err := saveSetupSettings(got)
	if err != nil {
		return err
	}
	if err := saveCodeHash(hash); err != nil {
		return err
	}
	fmt.Fprint(out, approvedLine(roles, got.Keys[0].Repos, path))
	fmt.Fprint(out, addedLine(facts, replaces, others))
	return readyThenStart(ctx, setupIOTo(out), finish, service)
}

// approvedLine says which keys setup saved, for which repositories (from
// the server, so cleaned: serverText) and where the settings are. The
// roles are known ones (signInAnswer.keys checks them).
func approvedLine(roles, repos []string, path string) string {
	clean := make([]string, len(repos))
	for i, r := range repos {
		clean[i] = serverText(r)
	}
	return fmt.Sprintf("Approved: %s access keys for %s, settings in %s.\n", andList(roles), strings.Join(clean, ", "), path)
}

// setUpFor is the roles the picked setup has a working (not expired)
// worker key for, on server u.
func setUpFor(u *url.URL, now time.Time) []string {
	d, err := setupKeyDir()
	if err != nil {
		return nil
	}
	return setUpIn(d, u, now)
}

// setUpIn is setUpFor for the setup in dir.
func setUpIn(dir string, u *url.URL, now time.Time) []string {
	var roles []string
	for _, r := range workerRoles {
		k, _, err := readKeyAt(filepath.Join(dir, "worker-"+r+".json"))
		if err != nil || !now.Before(k.Expires) {
			continue
		}
		if ku, ok := parseServer(k.Server); ok && strings.EqualFold(ku.String(), u.String()) {
			roles = append(roles, r)
		}
	}
	return roles
}

// setupAnswer is what an approved setup code gives the machine.
type setupAnswer struct {
	Keys  []workerKey `json:"keys"`
	Agent string      `json:"agent"`
	Tiers []string    `json:"tiers"`
	Slots int         `json:"slots"`
}

// tradeSetupCode trades code for a request and waits for its approval.
func tradeSetupCode(ctx context.Context, u *url.URL, code, machine string, out io.Writer, sleep func(time.Duration)) (setupAnswer, error) {
	var start struct {
		Request  string `json:"request"`
		Interval int    `json:"interval"`
		Error    string `json:"error"`
	}
	st, err := postJSON(ctx, u.String()+"/api/v1/cli/setup", map[string]string{"code": code, "machine": machine}, &start)
	if err != nil {
		return setupAnswer{}, fmt.Errorf("couldn't reach Mergepace at %s (%w), so nothing started. Check the address and the network, then run the line again, or make a new one on Mergepace's Agents screen", shown(u), err)
	}
	if st != http.StatusOK || start.Request == "" {
		if msg := serverText(start.Error); msg != "" {
			return setupAnswer{}, errors.New(msg)
		}
		return setupAnswer{}, fmt.Errorf("using the setup code failed (%d). Make a new line on Mergepace's Agents screen and run it again", st)
	}
	fmt.Fprintf(out, "Go back to Mergepace's screen and press Approve for the machine %q. Waiting...\n", cmpOrStr(machine, "(no name)"))
	interval := time.Duration(max(start.Interval, 1)) * time.Second
	for {
		sleep(interval)
		if ctx.Err() != nil {
			return setupAnswer{}, errors.New("nobody approved it in time. Make a new line on Mergepace's Agents screen and run it again")
		}
		var got struct {
			setupAnswer
			Error       string `json:"error"`
			Description string `json:"error_description"`
			Interval    int    `json:"interval"`
		}
		st, err := postJSON(ctx, u.String()+"/api/v1/cli/setup/token", map[string]string{"request": start.Request}, &got)
		switch {
		case err != nil || st >= 500:
			// The network or a proxy may come back: keep waiting until
			// the code ends.
			continue
		case st == http.StatusOK && len(got.Keys) > 0:
			// An older server answers builder and reviewer keys only;
			// a newer one may add a planner key (#2477).
			for _, k := range got.Keys {
				if k.Token == "" || !workerRole(k.Role) || len(k.Repos) == 0 {
					return setupAnswer{}, errors.New("the server's answer has a key this version can't read. Update mergepace with the line from Mergepace's screen")
				}
			}
			return got.setupAnswer, nil
		case got.Error == "authorization_pending":
		case got.Error == "slow_down":
			interval = max(time.Duration(got.Interval)*time.Second, interval+5*time.Second)
		case serverText(got.Description) != "":
			return setupAnswer{}, errors.New(serverText(got.Description))
		default:
			return setupAnswer{}, fmt.Errorf("setting up failed (%s). Make a new line on Mergepace's Agents screen and run it again", strings.TrimSpace(fmt.Sprintf("%d %s", st, serverText(got.Error))))
		}
	}
}

// saveSetupSettings writes the screen's choices (agent, tiers, slots) to
// the worker's settings file beside the keys, keeping what else is in it,
// and serving every role the machine has a key for.
func saveSetupSettings(a setupAnswer) (string, error) {
	_, err := setWorkSettings(func(cfg *workSettings) {
		if a.Agent != "" {
			cfg.Agent = a.Agent
		}
		if len(a.Tiers) > 0 {
			cfg.Tiers = strings.Join(a.Tiers, ",")
		}
		if a.Slots > 0 {
			cfg.Slots = a.Slots
		}
		cfg.Role = ""
	})
	return workSettingsPath(), err
}

// workSettingsPath is the worker's settings file beside the keys, as
// shown ("work.json" when the folder can't be told).
func workSettingsPath() string {
	d, err := setupKeyDir()
	if err != nil {
		return "work.json"
	}
	return filepath.Join(d, "work.json")
}

// setWorkSettings changes the worker's settings file beside the keys with
// change, keeping what else is in it, and returns what it wrote. A half
// written file is never in place.
func setWorkSettings(change func(*workSettings)) (workSettings, error) {
	d, err := setupKeyDir()
	if err != nil {
		return workSettings{}, err
	}
	cfg, err := readWorkSettings("")
	if err != nil {
		return cfg, err
	}
	change(&cfg)
	b, _ := json.MarshalIndent(cfg, "", "  ")
	return cfg, writePrivate(filepath.Join(d, "work.json"), append(b, '\n'))
}

// setupCmd is the command that runs setup for base ("<name>" when empty),
// with this program's absolute path when exe gives one (nil: never):
// sudo's secure_path usually leaves out ~/.local/bin and ~/go/bin, where
// mergepace is installed, so "sudo mergepace" would say "command not
// found".
func setupCmd(exe func() (string, error), base string) string {
	self := `"$(command -v mergepace)"`
	if exe != nil {
		if p, err := exe(); err == nil && filepath.IsAbs(p) {
			self = shellQuote(p)
		}
	}
	if base == "" {
		base = "<name>"
	}
	return "sudo " + self + " setup --agent-user " + base
}

// workerName is a worker account name setup can put in a sudoers rule and
// a file name as it is: letters, digits, '.', '_' and '-' (LDAP and AD
// names such as first.last included), nothing sudoers reads as syntax.
var workerName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,63}$`)

// sudoersAlias is a name sudoers reads as an alias or a reserved word
// (ALL, and every name of capital letters, digits and '_' that starts
// with a capital), not as the account itself.
var sudoersAlias = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// sudoersWords are the other words sudoers reads as its own, whatever
// their case.
var sudoersWords = []string{"defaults", "user_alias", "runas_alias", "host_alias", "cmnd_alias", "cmd_alias"}

// okWorkerName says whether setup can put worker in a sudoers rule as it
// is (workerName), and sudoers reads it as that account.
func okWorkerName(worker string) bool {
	return workerName.MatchString(worker) && !sudoersAlias.MatchString(worker) && !slices.Contains(sudoersWords, strings.ToLower(worker))
}

// sudoersFile is the drop-in's name for worker: sudo's #includedir skips
// every file whose name has a '.' in it (or ends in '~'), so '.' becomes
// '_'.
func sudoersFile(worker string) string {
	return "mergepace-" + strings.ReplaceAll(worker, ".", "_")
}

// agentUserName is a name useradd takes on every Linux, short enough for
// "-reviewer" after it.
var agentUserName = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,22}$`)

// setupAgentUsers makes the agent users for base (one per role, made when
// missing), installs the runner, the sudoers drop-in and the file the
// worker reads, for worker, or when it is "" the worker user who ran sudo
// (an image build runs as root, so it names the worker: --worker).
func setupAgentUsers(sys setupSys, base, worker string) error {
	if sys.goos != "linux" {
		return errors.New("--agent-user works on Linux only for now: on this computer, run the worker in its own VM or container (docs/worker.md)")
	}
	if !agentUserName.MatchString(base) {
		return fmt.Errorf("%q can't be a user name: use up to 23 lower-case letters, digits, - or _, starting with a letter, e.g. --agent-user mpagent", base)
	}
	if sys.euid() != 0 {
		return fmt.Errorf("making users needs root once: run %s from the account that runs the worker", setupCmd(sys.exe, base))
	}
	who := "given with --worker"
	if worker == "" {
		who = "who ran sudo"
		worker = strings.TrimSpace(sys.getenv("SUDO_USER"))
		if worker == "" || worker == "root" {
			return fmt.Errorf("run it with sudo from the account that runs the worker (not as root itself), so Mergepace knows whose worker it is: %s (or name that account with --worker <account>)", setupCmd(sys.exe, base))
		}
	}
	if worker == "root" {
		return errors.New("--worker root: the worker can't run as root, or the agents could read its keys: name the account that runs the worker")
	}
	if !okWorkerName(worker) {
		return fmt.Errorf("the account %s (%s) has a name a sudo rule can't take as it is: run the worker from an account whose name has only letters, digits, '.', '_' or '-' and isn't all capitals (sudo reads ALL and names like it as its own words)", worker, who)
	}
	wu, err := sys.lookup(worker)
	if err != nil {
		return fmt.Errorf("the account %s (%s) can't be found: %v", worker, who, err)
	}
	// Another name for root (uid 0) is root too.
	if wu.Uid == "0" {
		return fmt.Errorf("the account %s (%s) is root under another name: the worker can't run as root, or the agents could read its keys: run setup with sudo from the account that runs the worker, which isn't root (or name it with --worker <account>)", worker, who)
	}
	au := agentUsers{Worker: worker, Builder: base + "-builder", Reviewer: base + "-reviewer", Planner: base + "-planner", Runner: agentRunner}
	for _, name := range []string{au.Builder, au.Reviewer, au.Planner} {
		u, err := sys.lookup(name)
		if err != nil {
			// A system account with its own home (for the agent's own
			// sign-in) and its own group, so it shares no group with the
			// worker.
			if err := sys.run("useradd", "--system", "--create-home", "--user-group", "--shell", "/bin/sh", name); err != nil {
				return fmt.Errorf("making the user %s: %w", name, err)
			}
			if u, err = sys.lookup(name); err != nil {
				return fmt.Errorf("the user %s was made but can't be found: %v", name, err)
			}
			fmt.Fprintf(sys.out, "Made the user %s.\n", name)
		}
		if u.Uid == "0" || u.Uid == wu.Uid || u.Username == worker {
			return fmt.Errorf("%s is root or the worker's own account, so it could read the worker's keys: pick another --agent-user", name)
		}
	}
	if err := installRunner(sys); err != nil {
		return err
	}
	if err := installSudoers(sys, au); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(au, "", "  ")
	if err := writeRootFile(sys, filepath.Join(agentUsersDir, "agents-"+worker+".json"), append(b, '\n'), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(sys.out, `Done: %s's worker now runs builder agents as %s, reviewer agents as %s and planner agents as %s, who can't read its keys.
Next, sign your agent in once as each of them (it keeps its own sign-in):
  sudo -iu %s    then your agent's install and sign-in commands (mergepace work --print shows them), then exit
  sudo -iu %s   the same
  sudo -iu %s    the same
Then restart mergepace work: it checks the agent users can't read its keys before it takes work.
`, worker, au.Builder, au.Reviewer, au.Planner, au.Builder, au.Reviewer, au.Planner)
	return nil
}

// installRunner copies this program to agentRunner, owned by root and
// readable by everyone, so the agent users can run it and nobody but root
// can change it.
func installRunner(sys setupSys) error {
	exe, err := sys.exe()
	if err != nil {
		return fmt.Errorf("finding this program: %w", err)
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	b, err := os.ReadFile(exe)
	if err != nil {
		return fmt.Errorf("reading this program: %w", err)
	}
	return writeRootFile(sys, agentRunner, b, 0o755)
}

// installSudoers writes the drop-in, checked with visudo before it is put
// in place (a broken sudoers file can lock everyone out of sudo).
func installSudoers(sys setupSys, au agentUsers) error {
	path := filepath.Join(sudoersDir, sudoersFile(au.Worker))
	// first.last and first_last share a file name: never replace another
	// worker's rule.
	if b, err := os.ReadFile(filepath.Join(sys.root, path)); err == nil && !strings.Contains(string(b), sudoersMark(au.Worker)) {
		return fmt.Errorf("%s already holds another worker's rule, so nothing was changed: run the worker from another account, or remove that file if its worker is gone", path)
	}
	tmp := filepath.Join(sys.root, sudoersDir, "."+sudoersFile(au.Worker)+".new")
	if err := os.MkdirAll(filepath.Dir(tmp), 0o750); err != nil {
		return err
	}
	if err := os.WriteFile(tmp, []byte(sudoersText(au)), 0o440); err != nil {
		return fmt.Errorf("writing %s: %w", tmp, err)
	}
	defer os.Remove(tmp)
	if err := os.Chmod(tmp, 0o440); err != nil {
		return err
	}
	if err := sys.run("visudo", "-cf", tmp); err != nil {
		return fmt.Errorf("the sudoers rule didn't pass visudo's check, so nothing was changed in %s: %w", sudoersDir, err)
	}
	return os.Rename(tmp, filepath.Join(sys.root, path))
}

// sudoersMark is the drop-in's first line's end, naming its worker.
func sudoersMark(worker string) string { return "): " + worker + "'s worker may run only\n" }

// sudoersText is the drop-in: the worker's user may run only the runner's
// two commands, only as its agent users, without a password, keeping only
// the start's variables.
func sudoersText(au agentUsers) string {
	return fmt.Sprintf(`# Written by mergepace setup --agent-user (#654): %[1]s's worker may run only
# Mergepace's agent runner, only as its agent users, without a password.
Defaults!%[2]s env_keep += "%[3]s"
%[1]s ALL=(%[4]s) NOPASSWD: %[2]s agent-run *, %[2]s agent-check *
`, au.Worker, au.Runner, strings.Join(agentEnvKeep, " "), strings.Join(slices.DeleteFunc([]string{au.Builder, au.Reviewer, au.Planner}, func(n string) bool { return n == "" }), ","))
}

// writeRootFile writes b to path (under sys.root) through a file beside
// it, so a half-written file is never in place.
func writeRootFile(sys setupSys, path string, b []byte, mode os.FileMode) error {
	full := filepath.Join(sys.root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return fmt.Errorf("making %s: %w", filepath.Dir(path), err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(full), "."+filepath.Base(full)+"-*")
	if err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return fmt.Errorf("writing %s: %w", path, err)
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), full); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	return nil
}
