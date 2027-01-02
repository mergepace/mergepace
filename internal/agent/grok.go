package agent

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/usage"
)

// Grok runs Grok Build's command line headless: `grok -p <task>`, version 2
// or later (Cursor before its maker renamed it). A headless run can't ask, so
// what no allow rule names is refused. Options are those the maker's
// pages list (docs/agents/grok-build.md); none was tried with a real account.
type Grok struct{}

func init() { Register(Grok{}) }

// grokDefaults are the run's options: refuse what no rule names, write only
// in the working folder (commands keep the network, so a push works), and
// allow reading, searching, editing in its folder and shell commands.
var grokDefaults = []string{"--permission-mode", "dontAsk", "--sandbox", "workspace",
	"--allow", "Read", "--allow", "Grep", "--allow", "Edit(./**)", "--allow", "Bash"}

// Name is "grok".
func (Grok) Name() string { return "grok" }

// Spec describes the adapter.
func (Grok) Spec() integration.Spec {
	return integration.Spec{Name: "grok", Title: "Grok Build", Area: integration.AreaAgent, Docs: "docs/agents/grok-build.md"}
}

// TaskOption is -p: grok takes the task as that option's value.
func (Grok) TaskOption() string { return "-p" }

// Command is `grok --no-auto-update <extra> -p <task>`: it never updates
// itself in the middle of a run.
func (g Grok) Command(extra []string, task string) []string {
	out := append([]string{"grok", "--no-auto-update"}, extra...)
	return append(out, g.TaskOption(), task)
}

// Defaults are grokDefaults. Every call returns a new slice.
func (Grok) Defaults() []string { return append([]string(nil), grokDefaults...) }

// SetByDefaults finds the options that set the mode, the sandbox or the
// rules, and the ones that approve everything.
func (Grok) SetByDefaults(args []string) []string {
	return optionsNamed(args, "--permission-mode", "--sandbox", "--allow", "--always-approve", "--yolo")
}

// grokAllowed are the --allow rules the defaults carry.
var grokAllowed = []string{"Read", "Grep", "Edit(./**)", "Bash"}

// grokOptions are the options Looser knows.
var grokOptions = map[string]looserOpt{
	"--permission-mode": {1, func(v []string) string {
		if len(v) == 1 && v[0] == "dontAsk" {
			return ""
		}
		return fmt.Sprintf("the permission mode %s, which lets it do more than what the allow rules name", strings.Join(v, " "))
	}},
	"--sandbox": {1, func(v []string) string {
		switch strings.Join(v, " ") {
		case "workspace":
			return ""
		case "strict", "read-only": // narrower: a push may fail there
			return ""
		}
		return "the sandbox " + strings.Join(v, " ") + ", or none: it may write outside its folder"
	}},
	"--allow": {1, func(v []string) string {
		if len(v) == 1 && v[0] == "*" {
			return "a rule for every tool: everything is allowed"
		}
		if len(v) == 1 && slices.Contains(grokAllowed, v[0]) {
			return ""
		}
		return "it may also use " + strings.Join(v, " ") + " without asking"
	}},
	"--always-approve":   {0, always("every tool runs without asking")},
	"--yolo":             {0, always("every tool runs without asking")},
	"--deny":             {1, nil},
	"--model":            {1, nil},
	"--output-format":    {1, nil},
	"--no-auto-update":   {0, nil},
	"--reasoning-effort": {1, nil},
}

// Looser compares args with the defaults (see Adapter). Leaving out the mode
// or the sandbox leaves them to grok's own settings, which Mergepace can't
// read, so that counts as looser.
func (Grok) Looser(args []string) []string {
	return looserWithout(args, grokOptions,
		[2]string{"--permission-mode", "no permission mode: the one in Grok Build's own settings applies, which Mergepace can't compare"},
		[2]string{"--sandbox", "no sandbox: it is off unless Grok Build's own settings set one, and it may write outside its folder"})
}

// SetByTier is nil: there are no tier presets to clash with.
func (Grok) SetByTier([]string) []string { return nil }

// Tier is nil: every tier keeps the model Grok Build picks.
func (Grok) Tier(string) []string { return nil }

// Setup: the maker's installer and device sign-in. Its pages give no
// command that only reports the sign-in, so the check sends one fixed, short
// prompt (no text from outside) with nothing allowed: signed out, it fails
// before anything is sent. Its output is never shown or sent. No KeyEnv:
// running it in CI isn't set up yet.
func (Grok) Setup() Setup {
	return Setup{Check: []string{"grok", "--version"}, Install: grokInstall, Update: grokInstall,
		CurrentSays: grokCurrent, Legacy: []string{"cursor-agent", "--version"}, SignIn: "grok login --device-auth",
		SignedIn: []string{"grok", "--no-auto-update", "--permission-mode", "dontAsk", "-p", "Reply with the word ready."}}
}

// Collector reads nothing: its plain output has no usage to read, so a run
// reports that its usage isn't known.
func (Grok) Collector() usage.Collector { return &grokUsage{} }

// grokUsage is a collector that finds no usage.
type grokUsage struct {
	mu sync.Mutex
	n  int // bytes seen
}

func (u *grokUsage) Write(p []byte) (int, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.n += len(p)
	return len(p), nil
}

// Report is never known.
func (*grokUsage) Report(bool) (usage.Report, bool) { return usage.Report{}, false }

const grokInstall = "curl -fsSL https://x.ai/cli/install.sh | bash"

// grokCurrent reports whether `grok --version` output names version 2 or
// later. Output with no readable version counts as current.
func grokCurrent(out string) bool {
	for _, f := range strings.Fields(out) {
		f = strings.TrimPrefix(f, "v")
		i := strings.IndexByte(f, '.')
		if i < 1 {
			continue
		}
		major, err := strconv.Atoi(f[:i])
		if err != nil {
			continue
		}
		return major >= 2
	}
	return true
}
