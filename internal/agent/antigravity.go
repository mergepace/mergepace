package agent

import (
	"fmt"
	"strings"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/usage"
)

// Antigravity runs Google Antigravity headless: `agy --output-format
// stream-json -p <task>`. A headless run can't ask: what it isn't allowed to
// do is skipped.
type Antigravity struct{}

func init() { Register(Antigravity{}) }

// antigravitySettings are the run's own settings, which agy saves nowhere:
// the shell runs without asking (the tests, git and mergepace), and no tool
// of the account's MCP servers does, whatever the person's own settings
// allow (a deny wins). A Mergepace connector there would act as the person.
const antigravitySettings = `{"permissions":{"allow":["command(*)"],"deny":["mcp(*)"]}}`

// Name is "antigravity".
func (Antigravity) Name() string { return "antigravity" }

// Spec describes the adapter.
func (Antigravity) Spec() integration.Spec {
	return integration.Spec{Name: "antigravity", Title: "Google Antigravity", Area: integration.AreaAgent, Docs: "docs/agents/antigravity.md"}
}

// TaskOption is -p: agy takes the task as that option's value.
func (Antigravity) TaskOption() string { return "-p" }

// Command is `agy --output-format stream-json <extra> -p <task>`.
func (a Antigravity) Command(extra []string, task string) []string {
	out := append([]string{"agy", "--output-format", "stream-json"}, extra...)
	return append(out, a.TaskOption(), task)
}

// Defaults accept edits in the agent's folder and run with
// antigravitySettings.
func (Antigravity) Defaults() []string {
	return []string{"--mode", "accept-edits", "--settings", antigravitySettings}
}

// SetByDefaults finds the mode, the settings, and the option that approves
// everything.
func (Antigravity) SetByDefaults(args []string) []string {
	return optionsNamed(args, "--mode", "--settings", "--dangerously-skip-permissions")
}

// antigravityOptions are the options Looser knows.
var antigravityOptions = map[string]looserOpt{
	"--mode": {1, func(v []string) string {
		switch m := strings.Join(v, " "); m {
		case "accept-edits", "plan":
			return ""
		default:
			return fmt.Sprintf("the mode %s, which Mergepace can't compare", m)
		}
	}},
	"--settings": {1, func(v []string) string {
		if len(v) == 1 && v[0] == antigravitySettings {
			return ""
		}
		return "other settings for the run, whose permissions Mergepace can't compare"
	}},
	"--dangerously-skip-permissions": {0, always("every permission is approved")},
	"--add-dir":                      {1, func(v []string) string { return "it may also write in " + strings.Join(v, ", ") }},
	"--sandbox":                      {0, nil},
	"--model":                        {1, nil},
	"--effort":                       {1, nil},
	"--print-timeout":                {1, nil},
}

// Looser compares args with the defaults (see Adapter). Leaving out the mode
// or the settings leaves the permissions to the person's own settings.json,
// which Mergepace can't read, so that counts as looser.
func (Antigravity) Looser(args []string) []string {
	return looserWithout(args, antigravityOptions,
		[2]string{"--mode", "no mode: the one in Antigravity's own settings applies, which Mergepace can't compare"},
		[2]string{"--settings", "no settings for the run: the permissions in Antigravity's own settings apply, which Mergepace can't compare"})
}

// SetByTier is nil: there are no tier presets to clash with.
func (Antigravity) SetByTier([]string) []string { return nil }

// Tier is nil: agy has no lasting names for a light or a strong model, and
// how hard one reasons depends on the model, so every tier keeps the
// person's own.
func (Antigravity) Tier(string) []string { return nil }

// Setup: Google's own installer and sign-in. No KeyEnv: an API key alone
// does nothing (agy reads one only with another setting), so a run uses the
// sign-in saved on the machine.
func (Antigravity) Setup() Setup {
	return Setup{Check: []string{"agy", "--version"}, Install: "curl -fsSL https://antigravity.google/cli/install.sh | bash", SignIn: "agy login",
		SignedIn: []string{"agy", "login", "--status"}}
}

// Collector reads the events `agy --output-format stream-json` prints.
func (Antigravity) Collector() usage.Collector { return usage.NewAntigravityCollector() }
