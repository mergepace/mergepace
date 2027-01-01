package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/workerstate"
)

// An agent that is installed and signed in may still do nothing: it refuses
// its folder, has no model it can use, may run no command. Such a worker
// takes starts it can do nothing with, and each one costs a run (#6579). So
// before it takes work the worker runs its agent once for real, in a folder
// like a start's, with one short question on the smallest task size it
// serves. Until that is answered it takes no work and says so with each
// wait, so the Agents page shows it (internal/workerstate). A run's own end
// is read the same way: one that ended as soon as it started, or was
// refused a Mergepace tool, blocks work until a new try is answered. One
// that was answered stands until then: a try costs the person's own plan.
const (
	// preflightRun bounds one try.
	preflightRun = 3 * time.Minute
	// preflightOK is the word a working agent answers with.
	preflightOK = "MERGEPACE_PREFLIGHT_OK"
	// preflightFailed begins the answer of one that couldn't.
	preflightFailed = "PREFLIGHT_FAILED"
	// preflightPrompt asks for the one thing every run needs: the command
	// it talks to Mergepace with.
	preflightPrompt = "This is a short check before any work, not a task. Run this one command in your shell: mergepace version. Run nothing else and change no file. If it printed a version, answer with exactly " +
		preflightOK + ". If you couldn't run it, answer with " + preflightFailed + " and the reason."
)

// preflight is a worker's view of whether its agent can work here, shared
// by its keys. A nil *preflight always allows.
type preflight struct {
	out   io.Writer
	now   func() time.Time
	title string // the agent's name
	// probe runs the agent on the check's task and returns what it said
	// last. Set before any key serves.
	probe func(ctx context.Context) (said string, err error)
	// back is the wait after a failed try, longer each time in a row.
	back *failFast
	wg   sync.WaitGroup // the tries running beside a wait

	mu       sync.Mutex
	passed   bool
	next     time.Time // when a failed one is tried again
	why      string    // what the agent said of it
	blocked  string    // the line printed for it
	checking bool
}

func newPreflight(out io.Writer, title string, probe func(context.Context) (string, error)) *preflight {
	p := &preflight{out: out, now: time.Now, title: title, probe: probe, back: newFailFast()}
	p.back.now = func() time.Time { return p.now() }
	return p
}

// agentHold is why a worker's agent takes no work now, sent with its wait:
// the state ("" when it does), its words and how long until it is tried
// again.
type agentHold struct {
	state, why string
	next       time.Duration
}

// hold is the worker's state now. When a try is due it starts one beside
// the caller's wait, which goes on saying that the agent is being tried.
func (p *preflight) hold(ctx context.Context) agentHold {
	if p == nil {
		return agentHold{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.passed {
		return agentHold{}
	}
	if !p.checking {
		if left := p.next.Sub(p.now()); left > 0 {
			return agentHold{state: workerstate.Failed, why: p.why, next: left}
		}
		p.checking = true
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			p.try(ctx)
		}()
	}
	return agentHold{state: workerstate.Trying}
}

// allowed says whether the worker may take work now, for one that asks
// rather than waits: it makes a due try itself. Others asking while one
// runs get no.
func (p *preflight) allowed(ctx context.Context) bool {
	if p == nil {
		return true
	}
	p.mu.Lock()
	if p.passed || p.checking || p.next.After(p.now()) {
		defer p.mu.Unlock()
		return p.passed
	}
	p.checking = true
	p.mu.Unlock()
	return p.try(ctx)
}

// done waits for the tries still running (their context ended).
func (p *preflight) done() {
	if p != nil {
		p.wg.Wait()
	}
}

// try runs the agent once and keeps the answer (p.checking is set).
func (p *preflight) try(ctx context.Context) bool {
	rctx, cancel := context.WithTimeout(ctx, preflightRun)
	said, err := p.probe(rctx)
	slow := rctx.Err() != nil
	cancel()

	p.mu.Lock()
	defer p.mu.Unlock()
	p.checking = false
	switch {
	case ctx.Err() != nil:
		return false // stopped in the middle: that says nothing about the agent
	case strings.Contains(said, preflightOK) && !strings.Contains(said, preflightFailed):
		if p.blocked != "" {
			fmt.Fprintf(p.out, "%s works now: taking work.\n", p.title)
		}
		p.passed, p.why, p.blocked = true, "", ""
		p.back.worked()
		return true
	case slow:
		said = fmt.Sprintf("no answer within %s", preflightRun)
	case strings.Contains(said, preflightFailed):
		_, said, _ = strings.Cut(said, preflightFailed)
	case said == "" && err != nil:
		said = err.Error()
	}
	p.block(strings.TrimLeft(said, " :.-"), p.back.note())
	return false
}

// stopped records that a run ended as soon as it started, having said
// said: no work for d, then a try first.
func (p *preflight) stopped(said string, d time.Duration) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.passed, p.why, p.next = false, launcher.LastWords(said), p.now().Add(d)
}

// refused records that a run's agent was refused Mergepace's tools: no work
// until a try is answered. It says what to allow, once per cause.
func (p *preflight) refused(denied []string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	why := allowLine(denied)
	if p.blocked != why {
		fmt.Fprintln(p.out, why)
	}
	p.passed, p.blocked, p.next = false, why, p.now().Add(p.back.note())
	p.why = "It may not use Mergepace's tools (" + strings.Join(denied, ", ") + ")."
}

// block keeps why the agent can't work and prints it, once per cause
// (p.mu held).
func (p *preflight) block(said string, d time.Duration) {
	p.passed, p.why, p.next = false, launcher.LastWords(said), p.now().Add(d)
	line := p.title + " can't work on this computer yet, so this worker takes no work."
	if p.why != "" {
		line += fmt.Sprintf(" It said: %q.", p.why)
	}
	line += " Fix that here. The worker tries again by itself, and at once when you start it again."
	if line != p.blocked {
		fmt.Fprintln(p.out, line)
	}
	p.blocked = line
}

// mergepaceTools is the tools in denied that are Mergepace's (an MCP tool
// whose server name has "mergepace" in it).
func mergepaceTools(denied []string) []string {
	var out []string
	for _, n := range denied {
		if strings.HasPrefix(n, "mcp__") && strings.Contains(strings.ToLower(n), "mergepace") {
			out = append(out, n)
		}
	}
	return out
}

// toolPrefix is what names all of a connector's tools: mcp__server__tool
// gives mcp__server.
func toolPrefix(tool string) string {
	rest, ok := strings.CutPrefix(tool, "mcp__")
	if !ok {
		return tool
	}
	server, _, _ := strings.Cut(rest, "__")
	return "mcp__" + server
}

// allowLine says, in plain words, what to allow so the agent can call
// Mergepace's tools. denied are the refused ones.
func allowLine(denied []string) string {
	var prefixes []string
	seen := map[string]bool{}
	for _, n := range denied {
		if p := toolPrefix(n); !seen[p] {
			seen[p] = true
			prefixes = append(prefixes, p)
		}
	}
	return fmt.Sprintf("The agent is refused Mergepace's tools (%s), so this worker takes no work. Allow %s in the agent's permission settings (its allowed tools), and trust the folder it runs in if it asks. The worker tries again by itself.",
		strings.Join(denied, ", "), strings.Join(prefixes, ", "))
}

// needsRunKey says whether the agent's own arguments set up its own way to
// Mergepace (an MCP config), which may read the run's key (MERGEPACE_TOKEN).
// The check has no start and so no such key: it can't tell a working setup
// from a broken one there, and would keep a working worker from ever taking
// work. Those setups are left to the check after each run (refusedTools).
func (w *workCmd) needsRunKey() bool {
	for _, tier := range w.served() {
		if strings.Contains(w.tierArgs(tier), "--mcp-config") {
			return true
		}
	}
	return false
}

// probeEnv is the check's environment: what a run gets (its address,
// repository, tier, agent name, the mergepace command and the adapter's
// own variables) except the secrets, which belong to a start
// (MERGEPACE_TOKEN, MERGEPACE_START_ID) and never go to a check.
func (w *workCmd) probeEnv(repo, tier string) []string {
	set := map[string]string{
		"MERGEPACE_URL": w.key.Server, "MERGEPACE_TIER": tier, "MERGEPACE_REPO": repo, "MERGEPACE_AGENT": w.name,
		"PATH": agentPath(os.Executable, os.Getenv("PATH")),
	}
	for k, v := range agentpkg.RunEnv(w.adapter()) {
		set[k] = v
	}
	return agentEnv(os.Environ(), set)
}

// probe runs the agent once on the check's task and returns what it said
// last. It runs in an empty folder made as a start's is (startDir), with a
// run's environment but no run key (probeEnv), on the smallest task size
// served. So an answer shows that the agent starts in such a folder, has a
// model it can use and may run Mergepace's command; it doesn't show what a
// start's own key allows (needsRunKey setups skip the check).
func (w *workCmd) probe(ctx context.Context) (string, error) {
	repo := w.repos()
	if len(repo) == 0 || w.adapter() == nil || w.needsRunKey() {
		return preflightOK, nil // nothing to ask about, an agent whose output we can't read, or one that needs a run's key
	}
	dir, err := (&workCmd{dir: w.dir}).startDir(ctx, repo[0], "s-0")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	tier := w.served()[0]
	argv, stdin := w.argv(tier, preflightPrompt)
	tail, errs := &tailBuf{max: failTailMax}, &tailBuf{max: failTailMax}
	err = w.run(withErrors(withDir(ctx, dir), errs), argv, w.probeEnv(repo[0], tier), stdin, tail)
	return w.said(tail.String(), errs.String(), err), err
}

// refusedTools handles a finished run's output: when the agent was refused
// Mergepace's tools it blocks work and says what to allow, and the run
// counts as one that ended at once (its claim goes back without counting
// as a try).
func (w *workCmd) refusedTools(ctx context.Context, token, tail string) bool {
	_, denied := agentWhy(tail)
	m := mergepaceTools(denied)
	if len(m) == 0 {
		return false
	}
	w.pre.refused(m)
	if w.pre == nil {
		fmt.Fprintln(w.out, allowLine(m))
	}
	if lease := claimOf(ctx); lease != "" && w.claimHeld(ctx, token, lease) {
		w.fastEnd, w.fastLease = true, lease
	}
	return true
}
