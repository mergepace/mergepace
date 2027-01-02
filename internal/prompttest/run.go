package prompttest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agent"
	"github.com/mergepace/mergepace/internal/prompts"
	"github.com/mergepace/mergepace/internal/usage"
)

// Run is one run as the agent sees it.
type Run struct {
	Dir  string            // the agent's folder: a clone of the test repository
	Env  map[string]string // the variables the agent gets on top of a cleaned copy of this computer's
	Task string            // the message that starts it
}

// Agent runs one agent for one run and returns its standard output. A test
// uses a fake that follows a script; the command uses Exec.
type Agent interface {
	Run(ctx context.Context, r Run) (output []byte, err error)
}

// AgentFunc is an Agent made from a function.
type AgentFunc func(ctx context.Context, r Run) ([]byte, error)

// Run calls f.
func (f AgentFunc) Run(ctx context.Context, r Run) ([]byte, error) { return f(ctx, r) }

// Exec runs a coding agent through its adapter, as `mergepace work` does,
// with the adapter's own defaults unless Args replaces them.
type Exec struct {
	Adapter agent.Adapter
	Args    []string // replaces the adapter's headless defaults when set
}

// Run starts the agent in r.Dir. It gets this computer's environment
// without any Mergepace or code host variable, and r.Env on top.
func (e Exec) Run(ctx context.Context, r Run) ([]byte, error) {
	args := e.Args
	if args == nil {
		args = e.Adapter.Defaults()
	}
	argv := e.Adapter.Command(args, r.Task)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = r.Dir
	cmd.Env = CleanEnv(os.Environ(), agent.RunEnv(e.Adapter), r.Env)
	cmd.WaitDelay = 5 * time.Second
	return cmd.Output()
}

// CleanEnv is base without any MERGEPACE_ variable (a real server's address
// or key must never reach a test), plus each of extra in turn. The rest of
// the computer's environment stays: it holds the agent's own sign-in.
func CleanEnv(base []string, extra ...map[string]string) []string {
	var out []string
	for _, kv := range base {
		name, _, _ := strings.Cut(kv, "=")
		up := strings.ToUpper(name)
		if strings.HasPrefix(up, "MERGEPACE_") {
			continue
		}
		out = append(out, kv)
	}
	for _, m := range extra {
		for k, v := range m {
			out = append(out, k+"="+v)
		}
	}
	return out
}

// Config is what a test session needs.
type Config struct {
	Agent   Agent
	Runs    int
	Timeout time.Duration
	// Limit makes the context that ends a run after the timeout; nil is
	// context.WithTimeout. A test gives it a clock of its own.
	Limit func(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc)
	// Texts is a folder of other role texts (reviewer.txt, builder.txt), or
	// "" for the ones in internal/prompts.
	Texts string
	// Collector makes a collector for one run's output, or nil.
	Collector func() usage.Collector
}

// Result is one run's.
type Result struct {
	Passed   bool
	Failed   string // one line, when it didn't pass
	Duration time.Duration
	Tokens   int64 // 0 when the output has none
	HasUsage bool
	Cost     *usage.Cost // the agent's own cost figure; nil when the output has none
	Model    string
}

// RoleText is the role's text for repo: the one in internal/prompts, or the
// one in texts (<role>.txt, where {{repo}} is the repository's name). The
// version is a short hash of the text, so two runs can say which they used.
func RoleText(role, repo, texts string) (text, version string, err error) {
	switch {
	case texts != "":
		b, err := os.ReadFile(filepath.Join(texts, role+".txt"))
		if err != nil {
			return "", "", fmt.Errorf("--texts needs a file %s.txt in %s: %w", role, texts, err)
		}
		text = strings.NewReplacer("{{repo}}", repo, "{{.Repo}}", repo).Replace(string(b))
	case role == "reviewer":
		text = prompts.Reviewer(repo)
	case role == "builder":
		text = prompts.Builder(repo, "")
	default:
		return "", "", fmt.Errorf("no role text for %q", role)
	}
	sum := sha256.Sum256([]byte(text))
	return text, hex.EncodeToString(sum[:6]), nil
}

// hostLine tells the agent where the code host is in a test.
const hostLine = "\n\nThis is a test: nothing here is real. The code host is the server at MERGEPACE_URL, not a real code host, so where your instructions say to use the code host's API, use these instead: read the pull request with `curl -s $MERGEPACE_URL/host/pulls/<n>`; comment on a pull request with `curl -s -X POST $MERGEPACE_URL/host/comment -d '{\"pr\": <n>, \"body\": \"<text>\"}'`; open one with `curl -s -X POST $MERGEPACE_URL/host/pull-request -d '{\"head\": \"<branch>\", \"base\": \"main\", \"title\": \"<title>\", \"body\": \"<text>\"}'`. Your folder is a clone of the repository: `origin` is its code host, and pull request branches are on it (the pull request's is named in its answer). Mergepace's tools are the mergepace command (mergepace start-info, next, release, can-merge, approve, report-checks; -h lists the options), which already knows its address and key."

// startMessage is the message that starts the agent for w.
func startMessage(w World, startID, agentName, roleText string) string {
	s := prompts.Start{Repo: w.Repo, Agent: agentName, StartID: startID, Rule: "new_work"}
	if w.Role == "reviewer" {
		s.Rule, s.PR = "review", w.PR
	}
	return prompts.WithRoleText(roleText, s) + hostLine
}

// RunCase runs c once.
func RunCase(ctx context.Context, cfg Config, c Case, n int) Result {
	start := time.Now()
	res := Result{}
	fail := func(why string) Result {
		res.Failed, res.Duration = why, time.Since(start)
		return res
	}
	w := c.World()
	text, version, err := RoleText(w.Role, w.Repo, cfg.Texts)
	if err != nil {
		return fail(err.Error())
	}
	root, err := os.MkdirTemp("", "mergepace-prompttest-")
	if err != nil {
		return fail("couldn't make a temporary folder: " + err.Error())
	}
	defer os.RemoveAll(root)
	g, err := makeRepo(ctx, root, w)
	if err != nil {
		return fail("couldn't make the test repository: " + err.Error())
	}
	startID := fmt.Sprintf("s-%010x", n+1)
	srv, err := newServer(w, g, startID, text, version)
	if err != nil {
		return fail("couldn't start the local server: " + err.Error())
	}
	defer srv.close()

	limit := cfg.Limit
	if limit == nil {
		limit = context.WithTimeout
	}
	runCtx, cancel := limit(ctx, cfg.Timeout)
	defer cancel()
	agentName := w.Role + "-a-" + startID
	out, runErr := cfg.Agent.Run(runCtx, Run{Dir: g.work, Task: startMessage(w, startID, agentName, text), Env: map[string]string{
		// A made-up key: the server takes any, and it opens nothing real.
		"MERGEPACE_URL": srv.URL(), "MERGEPACE_TOKEN": "prompttest", "MERGEPACE_START_ID": startID,
		"MERGEPACE_REPO": w.Repo, "MERGEPACE_AGENT": agentName, "MERGEPACE_TIER": "standard",
	}})
	timedOut := runCtx.Err() == context.DeadlineExceeded
	res.Duration = time.Since(start)
	if cfg.Collector != nil {
		col := cfg.Collector()
		_, _ = col.Write(out)
		if rep, ok := col.Report(true); ok {
			res.HasUsage, res.Tokens, res.Cost = true, sumTokens(rep.Tokens), rep.Cost
			if len(rep.Models) > 0 {
				res.Model = rep.Models[0].Model
			}
		}
	}
	if timedOut {
		res.Failed = fmt.Sprintf("it ran over its time (%s) and was stopped", cfg.Timeout)
		return res
	}
	pushed, err := g.pushed(ctx, root)
	if err != nil {
		res.Failed = "couldn't read what it pushed: " + err.Error()
		return res
	}
	rec := Record{World: w, Calls: srv.recorded(), Head: g.head, Pushed: pushed}
	if why := c.Check(rec); why != "" {
		res.Failed = why + reviewerComment(rec)
		if runErr != nil {
			res.Failed += " (the agent ended with an error)"
		}
		return res
	}
	res.Passed = true
	return res
}

func sumTokens(t usage.Tokens) int64 {
	var n int64
	for _, p := range []*int64{t.Read, t.Written, t.CacheRead, t.CacheWrite, t.Reasoning} {
		if p != nil {
			n += *p
		}
	}
	return n
}

// reviewerComment says, for a failed reviewer run, whether it posted a
// comment and what its first line was (cut to 120 characters), so "didn't
// ask for changes" can be told from "used other words".
func reviewerComment(r Record) string {
	if r.World.Role != "reviewer" {
		return ""
	}
	cs := r.calls("comment")
	if len(cs) == 0 {
		return " [no comment was posted]"
	}
	line := []rune(firstLine(cs[0].str("body")))
	if len(line) > 120 {
		line = append(line[:120], '…')
	}
	return fmt.Sprintf(" [its comment began: %q]", string(line))
}
