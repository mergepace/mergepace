package main

// The agent's arguments for `mergepace work` (#652): the adapter's headless
// defaults, its tier presets and the person's own arguments, which tiers a
// worker serves (--tiers), what `mergepace work --print` shows, and the
// check that the agent is installed. Design: docs/design/launch/README.md,
// "The agents you need, set up in one step" › "5. Agent adapters with
// presets". The adapters (internal/agent) name the agents and models; this
// file names none.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
	"github.com/mergepace/mergepace/internal/workerstate"
)

// tierChoice is what the person chose about tiers and arguments.
type tierChoice struct {
	tiers     string            // --tiers, e.g. "light,standard,strong" ("": standard only)
	override  map[string]string // tier → --light/--standard/--strong (set ones only)
	base      string            // --args: for every run, after the defaults and before the tier's
	agentArgs *string           // --agent-args: replaces the adapter's defaults (nil: keep them)
}

// workTiers is the tiers a worker serves and the arguments for each, put in
// front of the task: for an agent adapter, its headless defaults (or
// --agent-args), --args, then the tier's preset (or the person's --<tier>),
// so a tier's own arguments win where the agent takes the last one, as
// before the defaults existed; for any other command, --args then the
// person's --<tier>, as before. When --args sets what the presets set (a
// model), the presets are left out, so a model saved before them still runs;
// a --<tier> still replaces it for that tier.
// A worker serves standard unless --tiers says otherwise, plus every tier
// the person gave arguments for.
func workTiers(a agentpkg.Adapter, c tierChoice) (map[string]string, error) {
	served := map[string]bool{}
	if strings.TrimSpace(c.tiers) == "" {
		served["standard"] = true
	} else {
		for _, t := range strings.Split(c.tiers, ",") {
			t = strings.TrimSpace(t)
			if !slices.Contains(agentpkg.Tiers, t) {
				return nil, fmt.Errorf("--tiers: %q isn't a tier: use light, standard and strong, separated by commas, e.g. --tiers light,standard,strong", t)
			}
			served[t] = true
		}
	}
	for t, v := range c.override {
		if strings.TrimSpace(v) != "" {
			served[t] = true
		}
	}
	out := map[string]string{}
	if a == nil {
		if c.agentArgs != nil {
			return nil, errors.New("--agent-args replaces an agent's headless defaults, and this command has none: put its options in --agent or --args")
		}
		for _, t := range agentpkg.Tiers {
			if !served[t] {
				continue
			}
			o := strings.TrimSpace(c.override[t])
			if o == "" && t != "standard" {
				return nil, fmt.Errorf("this command has no tier presets: give the arguments for %s tasks with --%s \"<args>\", or leave %s out of --tiers", t, t, t)
			}
			out[t] = strings.TrimSpace(c.base + " " + o)
		}
		return out, nil
	}
	defaults := a.Defaults()
	if c.agentArgs != nil {
		defaults = splitArgs(*c.agentArgs)
	} else if err := clashesWithDefaults(a, c, served); err != nil {
		return nil, err
	}
	base := splitArgs(c.base)
	ownModel := len(a.SetByTier(base)) > 0
	for _, t := range agentpkg.Tiers {
		if !served[t] {
			continue
		}
		var preset []string
		if !ownModel {
			preset = a.Tier(t)
		}
		if o := strings.TrimSpace(c.override[t]); o != "" {
			preset = splitArgs(o)
		}
		args := slices.Concat(defaults, base, preset)
		out[t] = shellJoin(args)
	}
	return out, nil
}

// clashesWithDefaults refuses --args or a --<tier> that sets something the
// adapter's headless defaults also control, unless --agent-args replaces the
// defaults: some agents add repeated lists up, so arguments saved before the
// defaults existed (e.g. a narrower tool list) would quietly get looser.
func clashesWithDefaults(a agentpkg.Adapter, c tierChoice, served map[string]bool) error {
	check := func(flag, v string) error {
		if got := a.SetByDefaults(splitArgs(v)); len(got) > 0 {
			return fmt.Errorf("%s sets %s, and %s's headless defaults (%s) already control that, so the two together could allow more than you meant: move all those options to --agent-args \"<args>\" (it replaces the defaults), or drop them from %s (mergepace work --print shows what runs)",
				flag, strings.Join(got, " "), a.Spec().Title, shellJoin(a.Defaults()), flag)
		}
		return nil
	}
	if err := check("--args", c.base); err != nil {
		return err
	}
	for _, t := range agentpkg.Tiers {
		if served[t] {
			if err := check("--"+t, c.override[t]); err != nil {
				return err
			}
		}
	}
	return nil
}

// tierArgs is the arguments for a start on tier: that tier's when served,
// otherwise the nearest served tier upward (Mergepace offers a task only to
// a worker serving its tier or a stronger one), otherwise the strongest;
// a tier name it doesn't know runs with standard when served, otherwise the
// strongest, never a weaker one.
func (w *workCmd) tierArgs(tier string) string {
	if a, ok := w.tiers[tier]; ok {
		return a
	}
	i := slices.Index(agentpkg.Tiers, tier)
	if i < 0 {
		i = slices.Index(agentpkg.Tiers, "standard")
	}
	for _, t := range agentpkg.Tiers[i:] {
		if a, ok := w.tiers[t]; ok {
			return a
		}
	}
	return w.tiers[w.top()]
}

// argv is the command one start runs on tier, and what it gets on stdin.
func (w *workCmd) argv(tier, prompt string) (argv []string, stdin string) {
	args := w.tierArgs(tier)
	if a := w.adapter(); a != nil {
		// The task comes after "--", so an option taking a list (such as
		// --allowedTools) can't swallow it.
		return a.Command(agentpkg.ForHelp(a, w.help, splitArgs(args)), prompt), ""
	}
	command := w.agent
	if args != "" {
		command += " " + args
	}
	if runtime.GOOS == "windows" {
		return []string{"cmd", "/C", command}, prompt
	}
	return []string{"sh", "-c", command}, prompt
}

// printWork says what this worker runs on each tier, and for an agent
// adapter its defaults and how to check, install and sign in to it
// (mergepace work --print).
func (w *workCmd) printWork(out io.Writer) {
	a := w.adapter()
	if a != nil {
		fmt.Fprintf(out, "Agent: %s (%s, %s)\n", a.Spec().Title, a.Name(), a.Spec().Docs)
	} else {
		fmt.Fprintf(out, "Agent: the command %s (the task comes on stdin)\n", shellQuote(w.agent))
	}
	for _, t := range w.served() {
		argv, _ := w.argv(t, "<task>")
		fmt.Fprintf(out, "%-9s %s\n", t+":", shellJoin(argv))
	}
	if w.openPR != "" {
		fmt.Fprintln(out, openPRLine(w.openPR))
	}
	if a == nil {
		fmt.Fprintln(out, "Any command has no headless defaults or tier presets: its options are the ones you give.")
		return
	}
	fmt.Fprintf(out, "Headless defaults: %s (replace them with --agent-args \"<args>\"). They don't limit the network: run the worker in its own VM or container.\n", shellJoin(a.Defaults()))
	var presets []string
	for _, t := range agentpkg.Tiers {
		if p := a.Tier(t); len(p) > 0 {
			presets = append(presets, t+": "+shellJoin(p))
		}
	}
	if len(presets) > 0 {
		fmt.Fprintf(out, "Tier presets: %s (replace one with --light, --standard or --strong \"<args>\"; serve more with --tiers light,standard,strong).\n", strings.Join(presets, " · "))
	}
	for _, t := range w.served() {
		if len(a.Tier(t)) > 0 && len(a.SetByTier(splitArgs(w.tierArgs(t)))) == 0 {
			fmt.Fprintf(out, "Note: %s tasks run with no model or effort setting, because your --%s replaced the whole preset (%s) and sets none: add one (e.g. --%s \"--model <your model>\") so they don't run on the agent's own default.\n", t, t, shellJoin(a.Tier(t)), t)
		}
	}
	printLooser(out, a, w.tiers)
	su := a.Setup()
	fmt.Fprintf(out, "Check: %s · Install: %s · Sign in: %s\n", shellJoin(su.Check), su.Install, su.SignIn)
	if k := agentKeyEnv(a, os.Getenv); k != "" {
		fmt.Fprintln(out, keyLine(a, k))
	}
}

// workInfo is `mergepace work --print --json`: what --print shows, for
// scripts such as the worker container's start (deploy/worker), so they
// never read the lines meant for people or repeat Mergepace's rules.
type workInfo struct {
	// Agent is the agent's name (claude, codex) or the command; "" until
	// the settings name one (setup hasn't finished).
	Agent string `json:"agent"`
	// Title is the agent's name as people read it (adapters only).
	Title string `json:"title,omitempty"`
	// Runs is what runs on each served tier, the task as "<task>".
	Runs map[string][]string `json:"runs,omitempty"`
	// Check, Install and SignIn are the adapter's commands, each a line
	// for sh -c (adapters only; any command has none).
	Check   string `json:"check,omitempty"`
	Install string `json:"install,omitempty"`
	SignIn  string `json:"sign_in,omitempty"`
	// KeyEnv is the name of the variable the agent's API key goes in
	// (the adapter's; adapters only), so a script can ask for the key
	// without naming a vendor. Only the name: the key itself is never in
	// the answer.
	KeyEnv string `json:"key_env,omitempty"`
	// Keys is the roles with a working (not expired) worker key for the
	// server MERGEPACE_URL names (any server when it's not set), as
	// mergepace setup counts them; KeysWork is whether there is one, so
	// the worker can start without a setup code.
	Keys     []string `json:"keys"`
	KeysWork bool     `json:"keys_work"`
	// Error is why the settings can't be used ("" when they can); Agent
	// is then always "".
	Error string `json:"error,omitempty"`
}

// printWorkJSON writes w's workInfo (w nil: no agent yet) as one JSON
// line; err is a problem with the settings, given in it.
func printWorkJSON(out io.Writer, w *workCmd, err error) error {
	info := workInfo{Keys: workingRoles(os.Getenv("MERGEPACE_URL"), time.Now())}
	if info.Keys == nil {
		info.Keys = []string{}
	}
	info.KeysWork = len(info.Keys) > 0
	if err != nil {
		info.Error = err.Error()
	}
	if w != nil {
		info.Agent = w.agent
		info.Runs = map[string][]string{}
		for _, t := range w.served() {
			info.Runs[t], _ = w.argv(t, "<task>")
		}
		if a := w.adapter(); a != nil {
			su := a.Setup()
			info.Title, info.Check, info.Install, info.SignIn, info.KeyEnv = a.Spec().Title, shellJoin(su.Check), su.Install, su.SignIn, su.KeyEnv
		}
	}
	return json.NewEncoder(out).Encode(info)
}

// checkAgent runs an adapter's check command and returns its output
// (replaced in tests). The output of a sign-in check is never shown or
// sent.
var checkAgent = func(ctx context.Context, argv []string) (string, error) {
	if _, err := exec.LookPath(argv[0]); err != nil {
		return "", fmt.Errorf("%s isn't on this computer's PATH", argv[0])
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = agentEnv(os.Environ(), nil) // no Mergepace key reaches it
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s failed: %v", shellJoin(argv), err)
	}
	return string(out), nil
}

// What the worker knows of its agent (sent on each wait as
// agent_state, #1071): ready (""), not installed, or not signed in.
const (
	agentNotInstalled = workerstate.NotInstalled
	agentNotSignedIn  = workerstate.NotSignedIn
)

// agentHelp is what the installed agent's own help says, for an adapter
// whose arguments depend on its version; "" for any other, or when it can't
// be read.
func agentHelp(ctx context.Context, a agentpkg.Adapter) string {
	h, ok := a.(agentpkg.Helper)
	if !ok {
		return ""
	}
	out, err := checkAgent(ctx, h.Help())
	if err != nil {
		return ""
	}
	return out
}

// agentState is whether the adapter's agent is ready here: "" when it is
// (or for any command, which has nothing to check), agentNotInstalled, or
// agentNotSignedIn when signIn asks for that check too. The sign-in
// check's output is never shown or sent: Mergepace never sees the agent's
// own sign-in.
func agentState(ctx context.Context, a agentpkg.Adapter, signIn bool) string {
	if a == nil {
		return ""
	}
	su := a.Setup()
	if _, err := checkAgent(ctx, su.Check); err != nil {
		return agentNotInstalled
	}
	if signIn && len(su.SignedIn) > 0 && agentKeyEnv(a, os.Getenv) == "" {
		out, err := checkAgent(ctx, su.SignedIn)
		if err != nil || (su.SignedInSays != nil && !su.SignedInSays(out)) {
			return agentNotSignedIn
		}
	}
	return ""
}

// agentKeyEnv is the name of the variable that holds a's API key (the
// adapter's KeyEnv) when getenv sets it, not empty, as one line: an API key
// in the worker's environment counts as the agent's sign-in, and it is
// passed to the agent (#5843). "" when the adapter names no variable or
// it isn't set. Only the name: the value is read where the agent starts
// and is never logged, printed or sent.
func agentKeyEnv(a agentpkg.Adapter, getenv func(string) string) string {
	if a == nil {
		return ""
	}
	name := a.Setup().KeyEnv
	if name == "" || !okAgentKey(getenv(name)) {
		return ""
	}
	return name
}

// okAgentKey says whether v can be an API key: not empty, on one line
// (the runner reads it as the first line of its input).
func okAgentKey(v string) bool {
	return strings.TrimSpace(v) != "" && !strings.ContainsAny(v, "\r\n\x00")
}

// keyLine is what --print and the worker say about a sign-in with an API
// key: the variable's name only, never its value.
func keyLine(a agentpkg.Adapter, name string) string {
	return fmt.Sprintf("%s signs in with the API key in %s, so its sign-in command isn't needed.", a.Spec().Title, name)
}

// agentStep is the one command a person runs next for state.
func agentStep(a agentpkg.Adapter, state string) string {
	if state == agentNotInstalled {
		return a.Setup().Install
	}
	return a.Setup().SignIn
}

// agentStateLine says, in plain words, what state means for a.
func agentStateLine(a agentpkg.Adapter, state string) string {
	if state == agentNotInstalled {
		return a.Spec().Title + " isn't installed on this machine"
	}
	return a.Spec().Title + " isn't signed in on this machine"
}

// agentReady checks that the adapter's agent is installed (and, with
// signIn, signed in); when it isn't, the error gives the commands to run.
func agentReady(ctx context.Context, a agentpkg.Adapter, signIn bool) error {
	st := agentState(ctx, a, signIn)
	if st == "" {
		if a == nil {
			return nil
		}
		return agentOldError(ctx, a)
	}
	su := a.Setup()
	if st == agentNotSignedIn {
		return fmt.Errorf("%s. Sign in with: %s\nthen run mergepace work again", agentStateLine(a, st), su.SignIn)
	}
	if su.Legacy != nil && su.Update != "" {
		if _, err := checkAgent(ctx, su.Legacy); err == nil {
			return fmt.Errorf("%s, but its older command %s is. Update it with: %s\nthen run mergepace work again", agentStateLine(a, st), su.Legacy[0], su.Update)
		}
	}
	return fmt.Errorf("%s. Install it with: %s\nthen sign in with: %s\nthen run mergepace work again (mergepace work --print shows what it runs)", agentStateLine(a, st), su.Install, su.SignIn)
}

// agentOldError is nil when the installed agent is new enough (or its
// version can't be read); otherwise it names the command that updates it.
func agentOldError(ctx context.Context, a agentpkg.Adapter) error {
	su := a.Setup()
	if su.CurrentSays == nil || su.Update == "" {
		return nil
	}
	out, err := checkAgent(ctx, su.Check)
	if err != nil || su.CurrentSays(out) {
		return nil
	}
	return fmt.Errorf("%s is installed, but it is too old to run work here. Update it with: %s\nthen run mergepace work again", a.Spec().Title, su.Update)
}

// agentRecheck is how often a worker whose agent isn't ready checks again;
// agentReadyRecheck is how often it checks a ready agent, so a sign-in that
// ends later shows on the Agents screen instead of as failed runs.
var (
	agentRecheck      = time.Minute
	agentReadyRecheck = 5 * time.Minute
)

// agentWatch is a worker's view of its agent when nobody is at a terminal
// to fix it (a service, a container): while the agent isn't installed or
// signed in, the worker keeps waiting with that state on each wait, so
// Mergepace offers it nothing and the Agents screen says what to run;
// it checks again every agentRecheck, and every agentReadyRecheck while
// ready. Shared by the worker's keys; nil means always ready.
type agentWatch struct {
	a     agentpkg.Adapter
	check agentCheck // the agent's state (agentState, or agentUserState per agent user)
	fix   agentFix   // where and as whom the next step runs
	out   io.Writer
	now   func() time.Time

	mu       sync.Mutex
	state    string
	who      []string // the agent users in state (nil: all of them, or none)
	at       time.Time
	checking bool // a check runs (outside mu): the others use the last state
}

// agentCheck is the agent's state ("" when ready) and, with agent users,
// the ones in that state (nil: every agent user, or there are none).
type agentCheck func(ctx context.Context) (state string, who []string)

// newAgentWatch checks a once (with check) and says so when it isn't ready;
// fix says where and as whom the person runs the next step.
func newAgentWatch(ctx context.Context, a agentpkg.Adapter, check agentCheck, fix agentFix, out io.Writer) *agentWatch {
	if a == nil {
		return nil
	}
	w := &agentWatch{a: a, check: check, fix: fix, out: out, now: time.Now}
	w.state, w.who = check(ctx)
	w.at = w.now()
	if w.state != "" {
		f := fix.only(w.who)
		fmt.Fprintf(out, "%s, so Mergepace offers this worker nothing until you %s. The worker waits and checks again every minute.\n", f.stateLine(a, w.state), f.step(a, w.state))
	}
	return w
}

// agentFix is where and as whom a person runs the agent's next step (its
// install or sign-in command): here as the worker's own user, as each
// agent user (sudo -iu), or in the worker's container (docker exec).
type agentFix struct {
	// users is the agent users the agents run as (none: the worker's own
	// user).
	users []string
	// container is the worker's container, for docker exec lines ("":
	// not in one). The worker image sets it (MERGEPACE_CONTAINER).
	container string
	// home is an agent user's home folder ("" when unknown).
	home func(user string) string
}

// containerEnv names the container the worker runs in, as people's docker
// commands name it (deploy/worker/Dockerfile sets it).
const containerEnv = "MERGEPACE_CONTAINER"

// newAgentFix is the agentFix for a worker whose agents run as users (none:
// as itself), in the container getenv names, if any.
func newAgentFix(users []string, getenv func(string) string) agentFix {
	return agentFix{users: users, container: strings.TrimSpace(getenv(containerEnv)), home: func(name string) string {
		if u, err := user.Lookup(name); err == nil {
			return u.HomeDir
		}
		return ""
	}}
}

// only is f for the agent users who (the ones whose agent isn't ready);
// f itself when who is empty.
func (f agentFix) only(who []string) agentFix {
	if len(who) > 0 {
		f.users = who
	}
	return f
}

// stateLine says, in plain words, what state means for a, for whom.
func (f agentFix) stateLine(a agentpkg.Adapter, state string) string {
	if len(f.users) == 0 {
		return agentStateLine(a, state)
	}
	if state == agentNotInstalled {
		return fmt.Sprintf("%s isn't installed for the agent users (%s)", a.Spec().Title, strings.Join(f.users, " and "))
	}
	return fmt.Sprintf("%s isn't signed in as the agent users (%s)", a.Spec().Title, strings.Join(f.users, " and "))
}

// step is what a person does next for state, whole, to copy: "run <cmd>
// here", the same as each agent user, or the docker exec line(s) in the
// worker's container. In the container the agent's tool is installed
// once, as the worker, where the agent users can run it; each agent user
// signs in as itself, in its own home.
func (f agentFix) step(a agentpkg.Adapter, state string) string {
	cmd := agentStep(a, state)
	switch {
	case f.container != "" && state == agentNotInstalled:
		// An install command may be a shell line (curl … | sh).
		return fmt.Sprintf("run docker exec -it %s sh -c %s", shellQuote(f.container), shellQuote(cmd))
	case f.container != "" && len(f.users) == 0:
		return fmt.Sprintf("run docker exec -it %s %s", shellQuote(f.container), cmd)
	case f.container != "":
		var lines []string
		for _, u := range f.users {
			line := "docker exec -it -u " + shellQuote(u)
			if h := f.home(u); h != "" {
				line += " -w " + shellQuote(h)
			}
			lines = append(lines, line+" "+shellQuote(f.container)+" "+cmd)
		}
		return "run, once for each agent user: " + strings.Join(lines, " and ")
	case len(f.users) > 0:
		var lines []string
		for _, u := range f.users {
			lines = append(lines, "sudo -iu "+shellQuote(u))
		}
		return fmt.Sprintf("run %s as each agent user (%s, then the command, then exit)", cmd, strings.Join(lines, "; "))
	}
	return "run " + cmd + " here"
}

// current is the agent's state, checked again when the last check is
// agentRecheck old (agentReadyRecheck while ready). The check runs outside
// the lock, so other keys' waits go on with the last state meanwhile.
func (w *agentWatch) current(ctx context.Context) string {
	if w == nil {
		return ""
	}
	w.mu.Lock()
	every := agentRecheck
	if w.state == "" {
		every = agentReadyRecheck
	}
	was, wasWho := w.state, w.who
	if w.checking || w.now().Sub(w.at) < every {
		w.mu.Unlock()
		return was
	}
	w.checking = true
	w.mu.Unlock()
	st, who := w.check(ctx)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.checking = false
	if ctx.Err() != nil {
		return was // stopped mid-check: that says nothing about the agent
	}
	w.state, w.who, w.at = st, who, w.now()
	f := w.fix.only(who)
	switch {
	case st == was && slices.Equal(who, wasWho):
	case st == "":
		fmt.Fprintf(w.out, "%s is ready now: taking work.\n", w.a.Spec().Title)
	case was == "":
		fmt.Fprintf(w.out, "%s, so Mergepace offers this worker nothing until you %s. The worker waits and checks again every minute.\n", f.stateLine(w.a, st), f.step(w.a, st))
	default:
		fmt.Fprintf(w.out, "%s: %s.\n", f.stateLine(w.a, st), f.step(w.a, st))
	}
	return st
}

// looserLines is what the arguments of the served tiers allow beyond a's
// headless defaults, each once, in tier order (nil for any command, which
// has no defaults to compare with).
func looserLines(a agentpkg.Adapter, tiers map[string]string) []string {
	if a == nil {
		return nil
	}
	var out []string
	for _, t := range agentpkg.Tiers {
		args, ok := tiers[t]
		if !ok {
			continue
		}
		for _, l := range a.Looser(splitArgs(args)) {
			if !slices.Contains(out, l) {
				out = append(out, l)
			}
		}
	}
	return out
}

// printLooser lists, under "Looser:", what the worker's arguments allow
// beyond the agent's headless defaults; nothing when they allow no more.
func printLooser(out io.Writer, a agentpkg.Adapter, tiers map[string]string) {
	lines := looserLines(a, tiers)
	if len(lines) == 0 {
		return
	}
	fmt.Fprintf(out, "Looser: your arguments allow more than %s's headless defaults (%s):\n", a.Spec().Title, shellJoin(a.Defaults()))
	for _, l := range lines {
		fmt.Fprintln(out, "  - "+l)
	}
	fmt.Fprintln(out, "To keep the defaults, remove those options from your --agent-args, --args or tier arguments (mergepace work --print shows what runs).")
}

// shellJoin shows argv as one line a person could paste into a shell.
func shellJoin(argv []string) string {
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = shellQuote(a)
	}
	return strings.Join(q, " ")
}

func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_.,=/:@+%", r))
	}) < 0 {
		return s
	}
	// A ' inside is written as '"'"' (close, a double-quoted ', reopen):
	// splitArgs reads a backslash outside quotes as itself, not as '\''.
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// splitArgs splits saved agent arguments the way a shell would: on spaces,
// except inside 'single' or "double" quotes. `--allowedTools "Bash(git
// commit:*)"` is two arguments, not three. A backslash is an escape only
// inside double quotes (before ", \, $ or `); anywhere else it is kept, so a
// Windows path such as C:\tools stays as written. A quote left open takes the
// rest of the text, so nothing is dropped. It reads back what shellJoin writes.
func splitArgs(s string) []string {
	var out []string
	var cur strings.Builder
	has := false // an empty quoted argument ("") still counts
	var quote rune
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case quote == '\'':
			if r == '\'' {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case quote == '"' && r == '\\' && i+1 < len(rs) && strings.ContainsRune("\"\\$`", rs[i+1]):
			i++
			cur.WriteRune(rs[i])
			has = true
		case quote == '"':
			if r == '"' {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, has = r, true
		case unicode.IsSpace(r):
			if has {
				out = append(out, cur.String())
				cur.Reset()
				has = false
			}
		default:
			cur.WriteRune(r)
			has = true
		}
	}
	if has {
		out = append(out, cur.String())
	}
	return out
}
