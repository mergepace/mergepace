package main

// Agents as separate users (#654): when `sudo mergepace setup --agent-user`
// made agent users for this worker's account (setup.go), the worker runs
// each start as the agent user of its role, through the root-owned runner
// (`mergepace agent-run`), so the agent can't read the worker's keys; the
// start key reaches it in its environment only. The worker checks at start
// that the agent users can't open its keys (`mergepace agent-check`) and
// says in each wait whether its agents run separately. A plain install
// runs agents as the worker's own user, and says so. Also here: the
// process never reviews a pull request one of its own builder slots worked
// on. Design: docs/design/launch/README.md, "4. One worker, many slots".

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
	"github.com/mergepace/mergepace/internal/savework"
)

// agentUsersRoot prefixes agentUsersDir (tests).
var agentUsersRoot = ""

// loadAgentUsers reads the agent users setup made for the worker user
// worker; nil when there are none (a plain install). A file that is there
// but can't be read or doesn't fit is an error: the admin meant agents to
// run separately, so the worker doesn't quietly run them as itself.
func loadAgentUsers(worker string) (*agentUsers, error) {
	path := filepath.Join(agentUsersRoot, agentUsersDir, "agents-"+worker+".json")
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	fix := fmt.Sprintf("run %s again, or remove %s to run the agents as yourself", setupCmd(os.Executable, ""), path)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %v: %s", path, err, fix)
	}
	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %v: %s", path, err, fix)
	}
	if uid, ok := fileOwner(fi); !ok || uid != agentUsersOwner || fi.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("%s can be changed by others than root, so it isn't trusted: %s", path, fix)
	}
	var au agentUsers
	if err := json.Unmarshal(b, &au); err != nil {
		return nil, fmt.Errorf("%s isn't a valid agent users file (%v): %s", path, err, fix)
	}
	okName := func(name, role string) bool {
		base, found := strings.CutSuffix(name, "-"+role)
		return found && agentUserName.MatchString(base)
	}
	// No planner user is a file an older setup wrote: it still works for
	// builders and reviewers, and checkAgentUser stops a planner.
	if au.Worker != worker || !okName(au.Builder, "builder") || !okName(au.Reviewer, "reviewer") || (au.Planner != "" && !okName(au.Planner, "planner")) || !filepath.IsAbs(au.Runner) {
		return nil, fmt.Errorf("%s doesn't name this worker's agent users: %s", path, fix)
	}
	return &au, nil
}

// agentUsersOwner is who must own the agent users file: root (tests set
// their own user ID).
var agentUsersOwner = 0

// fileOwner is the user ID that owns fi; false where the system doesn't
// say (then the file isn't trusted).
func fileOwner(fi fs.FileInfo) (int, bool) {
	v := reflect.ValueOf(fi.Sys())
	if v.Kind() == reflect.Pointer && !v.IsNil() {
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return 0, false
	}
	f := v.FieldByName("Uid")
	if !f.IsValid() || !f.CanUint() {
		return 0, false
	}
	return int(f.Uint()), true
}

// agentUsersFor reads the agent users setup made for the account current
// says this is. When it can't say, agent users set up on this computer
// stop the worker rather than being ignored (fail closed); with none, it
// is a plain install.
func agentUsersFor(current func() (*user.User, error)) (*agentUsers, error) {
	me, err := current()
	if err == nil {
		return loadAgentUsers(me.Username)
	}
	dir := filepath.Join(agentUsersRoot, agentUsersDir)
	found, _ := filepath.Glob(filepath.Join(dir, "agents-*.json"))
	if len(found) == 0 {
		if _, serr := os.Stat(dir); serr == nil || errors.Is(serr, fs.ErrNotExist) {
			return nil, nil
		}
	}
	return nil, fmt.Errorf("can't tell which account this worker runs as (%v), and agents are set to run as separate users on this computer (%s): run the worker from the account you ran %s from, or remove that account's file there to run the agents as yourself",
		err, dir, setupCmd(os.Executable, ""))
}

// runCheck runs the agent user check (replaced in tests).
var runCheck = func(ctx context.Context, argv []string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = agentEnv(os.Environ(), nil)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// sudoArgv is how the worker runs the runner as agentUser: no password
// prompt (-n), the agent user's own home (-H).
func sudoArgv(agentUser, runner string, args ...string) []string {
	return append([]string{"sudo", "-n", "-H", "-u", agentUser, "--", runner}, args...)
}

// workerSecrets is what the agent users must not be able to open: the
// worker keys and their folders (with the settings files in them), of
// every setup on this computer (#1899), not only the one that runs.
func workerSecrets() []string { return setupSecrets() }

// checkAgentUser asks the runner, as the agent user, to open the worker's
// secrets: the worker starts only if it can open none, and it isn't root
// or the worker itself.
func checkAgentUser(ctx context.Context, au *agentUsers, role string) error {
	name := au.forRole(role)
	if name == "" {
		// Never as the worker or another role's user (#2499).
		return fmt.Errorf("the %s agents need their own agent user, and this machine's were made before there was one: run %s, then start the worker again",
			role, setupCmd(os.Executable, au.base()))
	}
	argv := sudoArgv(name, au.Runner, append([]string{"agent-check", "--worker-uid", strconv.Itoa(os.Getuid()), "--"}, workerSecrets()...)...)
	if err := runCheck(ctx, argv); err != nil {
		return fmt.Errorf("the %s agents are set to run as %s, but that isn't safe or doesn't work yet (%v). Fix it with %s, then start the worker again",
			role, name, err, setupCmd(os.Executable, strings.TrimSuffix(name, "-"+role)))
	}
	return nil
}

// separationLine is what the worker says at start about who its agents
// run as. Agents that run as the worker's own user get one line, with the
// link to how to keep them apart on server, the worker's Mergepace.
func separationLine(au *agentUsers, roles []string, server string) string {
	if au == nil {
		me := "this account"
		if u, err := user.Current(); err == nil {
			me = u.Username
		}
		return fmt.Sprintf("Agents run as you (%s), so they could read this worker's keys. How to keep them apart: %s/docs/reference/command-line#setup", me, strings.TrimRight(server, "/"))
	}
	var as []string
	for _, r := range roles {
		as = append(as, fmt.Sprintf("%s agents as %s", r, au.forRole(r)))
	}
	return fmt.Sprintf("Agents run as separate users that can't read this worker's keys (checked): %s.", strings.Join(as, ", "))
}

// runnerDiffers says whether the root-owned runner isn't this program
// (mergepace was updated since setup), so the worker can say to run setup
// again. Unreadable counts as the same: the check at start already ran it.
func runnerDiffers(runner string) bool {
	self, err := os.Executable()
	if err != nil {
		return false
	}
	a, err1 := fileSum(self)
	b, err2 := fileSum(runner)
	return err1 == nil && err2 == nil && a != b
}

func fileSum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// runnerKeyEnv is the variable holding a's API key that the worker passes
// to its agent users through the runner (workCmd.keyEnv), "" for none, and
// says when the runner isn't this version: an older runner can't take the
// key (#5843), so the agent users then sign in as themselves.
func runnerKeyEnv(a agentpkg.Adapter, au *agentUsers, differs bool, getenv func(string) string, out io.Writer) string {
	key := agentKeyEnv(a, getenv)
	if !differs {
		return key
	}
	fmt.Fprintf(out, "The agents' copy of mergepace (%s) isn't this version: run %s again to update it.\n", au.Runner, setupCmd(os.Executable, strings.TrimSuffix(au.Builder, "-builder")))
	if key != "" {
		fmt.Fprintf(out, "Until then the API key in %s doesn't reach the agent users, so each signs in as itself.\n", key)
	}
	return ""
}

// agentRunArgv is the command one start runs as the worker's agent user:
// the runner makes the start's folder in the agent user's own cache folder
// (a clone when --clone is set) and runs argv there. role is the run's
// (a recovery start's is recovery on any worker, #171): only a builder run
// asks for git access.
func (w *workCmd) agentRunArgv(ctx context.Context, role, repo, startID string, argv []string, pr *prRequest) []string {
	args := []string{"agent-run", "--start", startID, "--repo", repo}
	if w.clone != "" {
		args = append(args, "--clone", w.clone)
	}
	if pr != nil {
		args = append(args, "--open-pr", pr.command, "--task", pr.task, "--title", pr.title)
	}
	if role == "builder" && w.key.Token != "" {
		args = append(args, "--git") // the runner asks Mergepace for the run's git access (#6510)
	}
	if w.keyEnv != "" {
		// The key's value comes as the first line of the runner's input,
		// never in its arguments: sudo passes on only the start's
		// variables, and arguments are visible to every user (#5843).
		args = append(args, "--key-env", w.keyEnv)
	}
	if w.runnerSaves {
		args = append(args, saveArgs(ctx)...)
	}
	return sudoArgv(w.runAs, w.runner, append(append(args, "--"), argv...)...)
}

// saveArgs are the runner's arguments for the saved branch and files ctx
// keeps (withSaveClaim), for a run a worker starts as a separate agent user:
// the folder is that user's, so the runner saves it (#1481). None when saving
// is off. Neither is a secret.
func saveArgs(ctx context.Context) []string {
	c, ok := ctx.Value(saveClaimKey{}).(savework.Claim)
	if !ok {
		return nil
	}
	args := []string{"--save-branch=" + c.Branch}
	for _, p := range c.Paths {
		args = append(args, "--save-path="+p)
	}
	return args
}

// saveFlags defines saveArgs' flags on the runner's fs; once fs is parsed,
// the answer keeps what they named (withSaveClaim).
func saveFlags(fs *flag.FlagSet) func(context.Context) context.Context {
	branch := fs.String("save-branch", "", "the branch the run's edits are saved to as it goes")
	var paths []string
	fs.Func("save-path", "a file or glob of the claim that may be saved (one each)", func(p string) error {
		paths = append(paths, p)
		return nil
	})
	return func(ctx context.Context) context.Context { return withSaveClaim(ctx, *branch, paths) }
}

type sudoKey struct{}

// withSudo marks a run as going through sudo: it is stopped with SIGTERM,
// which sudo passes on to the runner (the worker may not kill the agent
// user's processes itself), and the runner stops the agent's whole tree.
func withSudo(ctx context.Context) context.Context { return context.WithValue(ctx, sudoKey{}, true) }

func throughSudo(ctx context.Context) bool { b, _ := ctx.Value(sudoKey{}).(bool); return b }

// runAgentRun is `mergepace agent-run`, run by the worker through sudo as
// an agent user: one start in a fresh folder of the agent user's own,
// removed after. The environment is what sudo kept (the start's
// variables); the agent user's own bin folders come first on PATH, where
// agent CLIs install themselves. With --key-env, the first line of its
// input is the agent's API key, given to the agent in that variable only
// (#5843); the rest is the task.
func runAgentRun(args []string) error {
	fs := flag.NewFlagSet("agent-run", flag.ContinueOnError)
	start := fs.String("start", "", "the start ID")
	repo := fs.String("repo", "", "owner/name")
	clone := fs.String("clone", "", "where clones come from")
	openPRCmd := fs.String("open-pr", "", "the command that opens the pull request after the run")
	task := fs.String("task", "", "the task's reference, for --open-pr")
	title := fs.String("title", "", "the task's title, for --open-pr")
	keyEnv := fs.String("key-env", "", "the variable the agent's API key goes in; the key is the first line of the input")
	gitAccess := fs.Bool("git", false, "ask Mergepace for the run's git access (a builder's, #6510)")
	saves := saveFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	argv := fs.Args()
	if len(argv) == 0 || *start == "" || *repo == "" || (*keyEnv != "" && !isAgentKeyEnv(*keyEnv)) {
		return errors.New("agent-run is started by mergepace work, not by hand")
	}
	if os.Geteuid() == 0 {
		return fmt.Errorf("agent-run doesn't run agents as root: run %s again from the worker's account", setupCmd(nil, ""))
	}
	dieWithParent()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	var gitVars map[string]string
	if *gitAccess {
		// With the start key sudo kept for this run: the clone, the agent
		// and --open-pr use Mergepace's git access, not the agent user's.
		gitVars = runGitAccess(ctx, serverClient(), os.Getenv("MERGEPACE_URL"), os.Getenv("MERGEPACE_TOKEN"), *repo, map[string]string{}, os.Stdout)
		ctx = withGitEnv(ctx, gitVars)
	}
	dir, err := agentRunDir(ctx, *clone, *repo, *start)
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	writeRunName(dir, os.Getenv("MERGEPACE_AGENT"), *start)
	// As the agent user: its own git settings decide (#1904).
	authorVars := map[string]string{}
	ctx = withAuthor(ctx, os.Environ(), authorVars, dir, authorNameForArgv(argv))
	key, prompt, err := readAgentRunInput(os.Stdin, *keyEnv != "")
	if err != nil {
		return err
	}
	if gitVars != nil {
		prompt = append(prompt, handOffLine...)
	}
	pf, err := writePromptFile(dir, string(prompt))
	if err != nil {
		return err
	}
	defer os.Remove(pf)
	// The adapter's own variables (#6587), then the git access, which wins.
	set := runnerAdapterEnv(argv)
	maps.Copy(set, authorVars)
	for k, v := range gitVars {
		set[k] = v
	}
	env := agentRunEnv(os.Environ(), agentPath(os.Executable, agentUserPath()), pf, *keyEnv, key, set)
	rctx, cancel := context.WithTimeout(withDir(ctx, dir), workRun)
	defer cancel()
	endSave := startSaving(saves(rctx), dir, *start, env)
	err = runAgent(rctx, argv, env, string(prompt), os.Stdout)
	endSave(rctx, err)
	if err != nil {
		return err
	}
	if *openPRCmd == "" || *clone == "" {
		return nil
	}
	// As the agent user, with its own git sign-in.
	return openPR(ctx, dir, prRequest{repo: *repo, startID: *start, task: *task, title: *title, command: *openPRCmd}, os.Stdout)
}

// agentRunEnv is the agent's environment as an agent user: what sudo kept
// (base: the start's variables), its own PATH and task file, and, with
// keyEnv, the agent's API key in that one variable (#5843), and git, the
// run's git access (runGitAccess, #6510), after what sudo kept so it wins.
func agentRunEnv(base []string, path, promptFile, keyEnv, key string, git map[string]string) []string {
	env := append(slices.Clip(base), "PATH="+path, "MERGEPACE_PROMPT_FILE="+promptFile)
	if keyEnv != "" {
		env = append(env, keyEnv+"="+key)
	}
	for _, k := range slices.Sorted(maps.Keys(git)) {
		env = append(env, k+"="+git[k])
	}
	return env
}

// runnerAdapterEnv is the run variables (agent.RunEnv) of the adapter
// whose command argv is, found by its program name: the worker names no
// adapter to the runner, so a runner of another version still runs. An
// empty map for any other command.
func runnerAdapterEnv(argv []string) map[string]string {
	set := map[string]string{}
	for _, a := range agentpkg.All() {
		if c := a.Command(nil, ""); len(argv) > 0 && c[0] == argv[0] {
			maps.Copy(set, agentpkg.RunEnv(a))
		}
	}
	return set
}

// maxAgentKey bounds the key line the runner reads.
const maxAgentKey = 64 << 10

// readAgentRunInput reads the runner's input: with keyed, the agent's API
// key on the first line, then the task (at most 16 MiB); without, the
// task alone. A key line that is missing or no key is refused, without
// saying what came (fail closed: no run without the key the worker
// meant to pass).
func readAgentRunInput(in io.Reader, keyed bool) (key string, prompt []byte, err error) {
	limit := int64(16 << 20)
	if keyed {
		limit += maxAgentKey
	}
	b, err := io.ReadAll(io.LimitReader(in, limit))
	if err != nil {
		return "", nil, err
	}
	if !keyed {
		return "", b, nil
	}
	line, rest, found := strings.Cut(string(b), "\n")
	if !found || len(line) > maxAgentKey || !okAgentKey(line) {
		return "", nil, errors.New("agent-run didn't get the agent's API key it was told to expect: start it from mergepace work, not by hand")
	}
	return line, []byte(rest), nil
}

// isAgentKeyEnv says whether name is the API key variable of an agent
// Mergepace knows: the runner sets no other variable from its arguments.
func isAgentKeyEnv(name string) bool {
	for _, a := range agentpkg.All() {
		if k := a.Setup().KeyEnv; k != "" && k == name {
			return true
		}
	}
	return false
}

// agentRunDir makes the folder for one start in the agent user's own cache
// folder, after removing the old folders an earlier start left there when
// it was killed hard (only old ones; at most a few per start).
func agentRunDir(ctx context.Context, clone, repo, start string) (string, error) {
	w := &workCmd{clone: clone}
	sweepStartDirs(w.workBase(), time.Now())
	return w.startDir(ctx, repo, start)
}

// agentUserPath is PATH for an agent user: its own bin folders first,
// where agent CLIs install themselves, then what sudo kept.
func agentUserPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return os.Getenv("PATH")
	}
	return filepath.Join(home, ".local", "bin") + string(os.PathListSeparator) + filepath.Join(home, "bin") + string(os.PathListSeparator) + os.Getenv("PATH")
}

// runAgentStateCheck runs the runner's agent check and returns its output
// (replaced in tests).
var runAgentStateCheck = func(ctx context.Context, argv []string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = agentEnv(os.Environ(), nil)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// agentUserState is whether a is installed and signed in for every agent
// user of roles, checked as each of them through the runner: the least
// ready state wins (not installed, then not signed in). A check that
// fails or answers nothing Mergepace can read counts as not installed
// (fail closed), except a runner older than this check, which can't say:
// the worker then goes on as before and says to update the runner, once.
// who is the agent users in that state, so the next step names only them.
// keyed is whether the worker passes the agent's API key to the agent users
// (workCmd.keyEnv): then not being signed in as an agent user doesn't count,
// the key is the sign-in (#5843); being installed still does.
func agentUserState(ctx context.Context, au *agentUsers, roles []string, a agentpkg.Adapter, keyed bool, out io.Writer, warned *sync.Once) (state string, who []string) {
	// The roles are checked at the same time: each is a sudo call.
	states := make([]string, len(roles))
	var wg sync.WaitGroup
	for i, r := range roles {
		wg.Add(1)
		go func() {
			defer wg.Done()
			argv := sudoArgv(au.forRole(r), au.Runner, "agent-check", "--worker-uid", strconv.Itoa(os.Getuid()), "--agent", a.Name())
			got, err := runAgentStateCheck(ctx, argv)
			st := agentNotInstalled
			if line, ok := lastLine(got, "state: "); ok && err == nil {
				switch line {
				case "ready":
					st = ""
				case agentNotSignedIn:
					st = agentNotSignedIn
					if keyed {
						st = "" // the key is the sign-in
					}
				}
			} else if strings.Contains(got, "flag provided but not defined: -agent") {
				warned.Do(func() {
					fmt.Fprintf(out, "The agents' copy of mergepace is older and can't check that %s is signed in as each agent user: run %s again to update it.\n", a.Spec().Title, setupCmd(os.Executable, strings.TrimSuffix(au.forRole(r), "-"+r)))
				})
				st = ""
			}
			states[i] = st
		}()
	}
	wg.Wait()
	worst := ""
	for _, st := range states {
		if agentStateRank(st) > agentStateRank(worst) {
			worst = st
		}
	}
	if worst == "" {
		return "", nil
	}
	for i, r := range roles {
		if states[i] == worst {
			who = append(who, au.forRole(r))
		}
	}
	return worst, who
}

// agentStateRank orders agent states from ready (0) to not installed.
func agentStateRank(st string) int {
	switch st {
	case "":
		return 0
	case agentNotSignedIn:
		return 1
	}
	return 2
}

// lastLine is the value of the last line of out starting with prefix.
func lastLine(out, prefix string) (string, bool) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(strings.TrimSpace(lines[i]), prefix); ok {
			return strings.TrimSpace(v), true
		}
	}
	return "", false
}

// runAgentCheck is `mergepace agent-check`, run by the worker through sudo
// as an agent user at start: it fails when it runs as root or as the
// worker, or when it can open any of the paths given (the worker's keys
// and their folder).
//
// With --agent <name> it instead checks, as the agent user, that the agent
// is installed and signed in, and prints one line, "state: " and ready,
// not_installed or not_signed_in (agentUserState reads it); the sign-in
// check's own output is never shown.
func runAgentCheck(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("agent-check", flag.ContinueOnError)
	workerUID := fs.Int("worker-uid", -1, "the worker's user ID")
	agentName := fs.String("agent", "", "the agent adapter whose install and sign-in to check")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if uid := os.Getuid(); uid == 0 || uid == *workerUID || *workerUID < 0 {
		return fmt.Errorf("the agent user is root or the worker's own account (user ID %d)", uid)
	}
	if *agentName != "" {
		a, ok := agentpkg.For(*agentName)
		if !ok {
			return fmt.Errorf("%q isn't an agent this mergepace knows", *agentName)
		}
		os.Setenv("PATH", agentUserPath()) // where agent CLIs install themselves for this user
		st := agentState(context.Background(), a, true)
		if st == "" {
			st = "ready"
		}
		fmt.Fprintln(out, "state: "+st)
		return nil
	}
	if opened := canOpen(fs.Args()); len(opened) > 0 {
		return fmt.Errorf("the agent user can open %s: make them readable only by the worker's account (chmod 700 for the folder, 600 for the files)", strings.Join(opened, ", "))
	}
	fmt.Fprintf(out, "ok: user ID %d can't open the worker's %d secret paths\n", os.Getuid(), len(fs.Args()))
	return nil
}

// canOpen lists the paths this process can open (a folder: list).
func canOpen(paths []string) []string {
	var out []string
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			continue // can't open it, or it isn't there: either way unreadable
		}
		readable := true
		if fi, err := f.Stat(); err == nil && fi.IsDir() {
			_, err := f.ReadDir(1)
			readable = err == nil || errors.Is(err, io.EOF)
		}
		f.Close()
		if readable {
			out = append(out, p)
		}
	}
	return out
}

// ownPRs is the pull requests and tasks this process's builder slots
// worked on, per repository: its reviewer slots never review those pull
// requests, or one that closes those tasks, whatever keys the server sees.
// Bounded: at most maxOwnPRs entries, dropping the oldest, each kept for
// ownPRsKeep (a Mergepace task such as mergepace:fix-main, whose ref comes
// back each time main breaks, for ownReusedKeep).
type ownPRs struct {
	mu sync.Mutex
	at map[string]time.Time // "owner/name#N" or "owner/name task REF" (lower case) → when
}

const (
	maxOwnPRs  = 500
	ownPRsKeep = 7 * 24 * time.Hour
	// ownReusedKeep is how long a task whose ref is used again (a
	// Mergepace task, mergepace:<name>) is kept: long enough for the
	// review of the pull request that does it, short enough that the
	// next time it comes back isn't skipped.
	ownReusedKeep = 12 * time.Hour
	// ownRecent is how long after a builder slot took a task in a
	// repository its reviewer slots don't review a pull request there
	// whose tasks Mergepace didn't say (an older server, or start_info
	// not answering): a run's length and the time its review waits.
	ownRecent = 6 * time.Hour
)

// ownTaskPrefix starts every task key of repo (ownTaskKeyOf).
func ownTaskPrefix(repo string) string { return strings.ToLower(repo) + " task " }

// keepFor is how long key is kept.
func keepFor(key string) time.Duration {
	if _, ref, ok := strings.Cut(key, " task "); ok && strings.HasPrefix(ref, "mergepace:") {
		return ownReusedKeep
	}
	return ownPRsKeep
}

// ownSkipPause is how long a reviewer waits after leaving an offer of its
// own builders' pull request (shorter in tests): an offer nobody confirms
// goes to the next worker after 15 seconds.
var ownSkipPause = 15 * time.Second

func ownKeyOf(repo string, pr int) string { return strings.ToLower(repo) + "#" + strconv.Itoa(pr) }

func ownTaskKeyOf(repo, ref string) string {
	return ownTaskPrefix(repo) + strings.ToLower(strings.TrimSpace(ref))
}

func (o *ownPRs) add(repo string, pr int, now time.Time) {
	if pr <= 0 {
		return
	}
	o.addKey(ownKeyOf(repo, pr), now)
}

// addTask records a task (its ref, e.g. #42) a builder slot took.
func (o *ownPRs) addTask(repo, ref string, now time.Time) {
	if strings.TrimSpace(ref) == "" {
		return
	}
	o.addKey(ownTaskKeyOf(repo, ref), now)
}

func (o *ownPRs) addKey(key string, now time.Time) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.at == nil {
		o.at = map[string]time.Time{}
	}
	if len(o.at) >= maxOwnPRs {
		oldest, when := "", now
		for k, t := range o.at {
			if now.Sub(t) > keepFor(k) {
				delete(o.at, k)
			} else if t.Before(when) {
				oldest, when = k, t
			}
		}
		if len(o.at) >= maxOwnPRs {
			delete(o.at, oldest)
		}
	}
	o.at[key] = now
}

func (o *ownPRs) has(repo string, pr int, now time.Time) bool {
	if pr <= 0 {
		return false
	}
	return o.hasKey(ownKeyOf(repo, pr), now)
}

// hasAnyTask says whether a builder slot took one of the tasks refs.
func (o *ownPRs) hasAnyTask(repo string, refs []string, now time.Time) bool {
	for _, ref := range refs {
		if strings.TrimSpace(ref) != "" && o.hasKey(ownTaskKeyOf(repo, ref), now) {
			return true
		}
	}
	return false
}

func (o *ownPRs) hasKey(key string, now time.Time) bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	t, ok := o.at[key]
	return ok && now.Sub(t) <= keepFor(key)
}

// hasRecentTask says whether a builder slot took a task in repo within
// ownRecent: then a pull request there whose tasks aren't known may be
// one of them, so it isn't reviewed here (fail closed, #1067).
func (o *ownPRs) hasRecentTask(repo string, now time.Time) bool {
	if o == nil {
		return false
	}
	prefix := ownTaskPrefix(repo)
	o.mu.Lock()
	defer o.mu.Unlock()
	for k, t := range o.at {
		if strings.HasPrefix(k, prefix) && now.Sub(t) <= ownRecent {
			return true
		}
	}
	return false
}

// ownWhy says why a reviewer slot leaves repo#pr (skipReview), for the
// worker's output. repo comes from the server, so it is cleaned here
// (serverText).
func ownWhy(repo string, pr int, tasks *[]string) string {
	repo = serverText(repo)
	if tasks == nil {
		return fmt.Sprintf("%s#%d (a builder on this machine worked in %s recently, and Mergepace didn't say which task the pull request is for)", repo, pr, repo)
	}
	return fmt.Sprintf("%s#%d (a builder on this machine worked on it or on its task)", repo, pr)
}

// skipReview says whether a reviewer slot leaves the review of repo#pr to
// another worker: a builder slot here worked on it, took one of the tasks
// it closes, or, when Mergepace didn't say which tasks those are (tasks
// nil), took any task there recently.
func (o *ownPRs) skipReview(repo string, pr int, tasks *[]string, now time.Time) bool {
	if pr <= 0 {
		return false
	}
	if o.has(repo, pr, now) {
		return true
	}
	if tasks == nil {
		return o.hasRecentTask(repo, now)
	}
	return o.hasAnyTask(repo, *tasks, now)
}
