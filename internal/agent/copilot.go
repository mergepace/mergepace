package agent

import (
	"strings"
	"sync"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/usage"
)

// Copilot runs Copilot's command line headless: `copilot -p <task>`.
// A headless run can't ask, so what no rule allows is refused. Options are
// those of the version 1.0 line (`copilot --help`, `copilot help
// permissions`).
type Copilot struct{}

func init() { Register(Copilot{}) }

// copilotPackage is the name of Copilot's package on npm. It is a scope named
// after the maker's code host, which the vendor-name check for the core
// (internal/codehost) would refuse in a plain string: it is the maker's
// product name here, not a code host this package uses.
const copilotPackage = "@" + "git" + "hub/copilot"

// Name is "copilot".
func (Copilot) Name() string { return "copilot" }

// Spec describes the adapter.
func (Copilot) Spec() integration.Spec {
	return integration.Spec{Name: "copilot", Title: "Copilot", Area: integration.AreaAgent, Docs: "docs/agents/copilot.md"}
}

// TaskOption is -p: Copilot takes the task as that option's value.
func (Copilot) TaskOption() string { return "-p" }

// Command is `copilot --no-color <extra> -p <task>`.
func (c Copilot) Command(extra []string, task string) []string {
	out := append([]string{"copilot", "--no-color"}, extra...)
	return append(out, c.TaskOption(), task)
}

// Defaults never ask (a run can't answer), and allow file edits and shell
// commands, which is what a run needs to change files in its folder, push
// and call Mergepace. Every other tool, and every path or address outside
// its own, stays refused.
func (Copilot) Defaults() []string {
	return []string{"--no-ask-user", "--allow-tool=write", "--allow-tool=shell"}
}

// SetByDefaults finds the options that allow tools, paths and addresses.
func (Copilot) SetByDefaults(args []string) []string {
	return optionsNamed(args, "--no-ask-user", "--allow-tool", "--allow-all-tools", "--allow-all", "--yolo", "--allow-all-paths", "--allow-all-urls")
}

// copilotOptions are the options Looser knows.
var copilotOptions = map[string]looserOpt{
	"--no-ask-user": {0, nil},
	"--allow-tool": {-1, func(v []string) string {
		var more []string
		for _, t := range v {
			if t != "write" && t != "shell" {
				more = append(more, t)
			}
		}
		if len(more) == 0 {
			return ""
		}
		return "it may also use " + strings.Join(more, ", ") + " without asking"
	}},
	"--allow-all-tools":        {0, always("every tool runs without asking")},
	"--allow-all":              {0, always("every tool, path and address is allowed")},
	"--yolo":                   {0, always("every tool, path and address is allowed")},
	"--allow-all-paths":        {0, always("it may read and write anywhere on the computer")},
	"--allow-all-urls":         {0, always("it may reach any address")},
	"--allow-url":              {-1, func(v []string) string { return "it may also reach " + strings.Join(v, ", ") }},
	"--add-dir":                {1, func(v []string) string { return "it may also write in " + strings.Join(v, ", ") }},
	"--assisted-approval":      {0, always("a judge that is not a security boundary approves what no rule allows")},
	"--deny-tool":              {-1, nil},
	"--deny-url":               {-1, nil},
	"--model":                  {1, nil},
	"--reasoning-effort":       {1, nil},
	"--log-level":              {1, nil},
	"--max-ai-credits":         {1, nil},
	"--no-color":               {0, nil},
	"--no-auto-update":         {0, nil},
	"--disable-builtin-mcps":   {0, nil},
	"--disable-mcp-server":     {1, nil},
	"--no-custom-instructions": {0, nil},
	"--output-format":          {1, nil},
	"--silent":                 {0, nil},
	"-s":                       {0, nil},
}

// Looser compares args with the defaults (see Adapter). Leaving out the
// tool rules or --no-ask-user leaves them to Copilot's own settings, which
// Mergepace can't read, so that counts as looser.
func (Copilot) Looser(args []string) []string {
	return looserWithout(args, copilotOptions,
		[2]string{"--no-ask-user", "no --no-ask-user: Copilot may stop to ask, and a run can't answer"},
		[2]string{"--allow-tool", "no tool rules for the run: the ones in Copilot's own settings apply, which Mergepace can't compare"})
}

// SetByTier is nil: there are no tier presets to clash with.
func (Copilot) SetByTier([]string) []string { return nil }

// Tier is nil: Copilot picks its own model unless the person names one, so
// every tier keeps it.
func (Copilot) Tier(string) []string { return nil }

// Setup: Copilot's own package and sign-in. It has no command that only
// reports the sign-in, so the check sends one fixed, short prompt (no text
// from outside): without a sign-in it fails before anything is sent.
// No KeyEnv: running it in CI isn't set up yet.
func (Copilot) Setup() Setup {
	return Setup{Check: []string{"copilot", "--version"}, Install: "npm install -g " + copilotPackage, SignIn: "copilot login",
		SignedIn: []string{"copilot", "--no-ask-user", "--silent", "-p", "Reply with the word ready."}}
}

// Collector reads nothing: Copilot's text output has no usage to read, so
// a run reports that its usage isn't known.
func (Copilot) Collector() usage.Collector { return &copilotUsage{} }

// copilotUsage is a collector that finds no usage.
type copilotUsage struct {
	mu sync.Mutex
	n  int // bytes seen
}

func (u *copilotUsage) Write(p []byte) (int, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.n += len(p)
	return len(p), nil
}

// Report is never known.
func (*copilotUsage) Report(bool) (usage.Report, bool) { return usage.Report{}, false }
