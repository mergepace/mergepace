package agent

import (
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/usage"
)

// OpenCode runs OpenCode headless: `opencode run --format json`. It works
// with the model provider the person signed in to, so it has no model of
// its own to pick.
type OpenCode struct{}

func init() { Register(OpenCode{}) }

// openCodeProfile is the agent profile Env defines and Defaults run with.
const openCodeProfile = "mergepace"

// openCodeConfig defines openCodeProfile. Its rules come after the person's
// own (OpenCode's last matching rule wins), so nothing in their settings or
// in the checkout widens or breaks a run: every tool is denied, the tools of
// their MCP servers included (a Mergepace connector there would act as the
// person), then the file tools and the shell are allowed. A headless run
// can't ask, so files that hold secrets are denied rather than asked about.
const openCodeConfig = `{"agent":{"` + openCodeProfile + `":{"mode":"primary","description":"Runs one Mergepace task","permission":{` +
	`"*":"deny","read":{"*":"allow","*.env":"deny","*.env.*":"deny","*.env.example":"allow"},` +
	`"edit":"allow","glob":"allow","grep":"allow","list":"allow","bash":"allow","todowrite":"allow","skill":"allow"}}}}`

// Name is "opencode".
func (OpenCode) Name() string { return "opencode" }

// Spec describes the adapter.
func (OpenCode) Spec() integration.Spec {
	return integration.Spec{Name: "opencode", Title: "OpenCode", Area: integration.AreaAgent, Docs: "docs/agents/opencode.md"}
}

// Command is `opencode run --format json --title Mergepace <extra> --
// <task>`. The title saves the extra model call OpenCode otherwise makes to
// name the session.
func (OpenCode) Command(extra []string, task string) []string {
	return withTask([]string{"opencode", "run", "--format", "json", "--title", "Mergepace"}, extra, task)
}

// Env defines the profile the defaults run with.
func (OpenCode) Env() map[string]string {
	return map[string]string{"OPENCODE_CONFIG_CONTENT": openCodeConfig}
}

// Defaults run the profile Env defines, without the account's plugins.
func (OpenCode) Defaults() []string { return []string{"--pure", "--agent", openCodeProfile} }

// SetByDefaults finds the profile and plugin options, and --auto, which
// approves what the profile would refuse to ask about.
func (OpenCode) SetByDefaults(args []string) []string {
	return optionsNamed(args, "--pure", "--no-pure", "--agent", "--auto")
}

// openCodeOptions are the options Looser knows.
var openCodeOptions = map[string]looserOpt{
	"--pure": {0, func(v []string) string {
		if len(v) == 0 || v[0] == "true" {
			return ""
		}
		return "plugins of the account are loaded, which Mergepace can't compare"
	}},
	"--agent": {1, func(v []string) string {
		if len(v) == 1 && v[0] == openCodeProfile {
			return ""
		}
		return fmt.Sprintf("the agent profile %s, whose permissions Mergepace can't compare", strings.Join(v, " "))
	}},
	"--auto":      {0, always("every permission that would be asked about is approved")},
	"-m":          {1, nil},
	"--model":     {1, nil},
	"--variant":   {1, nil},
	"--title":     {1, nil},
	"--thinking":  {0, nil},
	"--log-level": {1, nil},
	"--dir": {1, func(v []string) string {
		return fmt.Sprintf("it works in %s instead of its own folder", strings.Join(v, " "))
	}},
}

// Looser compares args with the defaults (see Adapter). Leaving out the
// profile or --pure leaves the permissions and plugins to OpenCode's own
// settings, which Mergepace can't read, so that counts as looser.
func (OpenCode) Looser(args []string) []string {
	return looserWithout(args, openCodeOptions,
		[2]string{"--agent", "no agent profile: the permissions in OpenCode's own settings apply, which Mergepace can't compare"},
		[2]string{"--pure", "no --pure: plugins of the account are loaded, which Mergepace can't compare"})
}

// SetByTier is nil: there are no tier presets to clash with.
func (OpenCode) SetByTier([]string) []string { return nil }

// Tier is nil: OpenCode runs any provider's models and has no names for a
// light or a strong one, so every tier keeps the person's default model.
func (OpenCode) Tier(string) []string { return nil }

// ModelOption is --model: OpenCode names models provider/model.
func (OpenCode) ModelOption() string { return "--model" }

// ModelExample is a model of OpenRouter's, whose key the docs use.
func (OpenCode) ModelExample() string { return "openrouter/anthropic/claude-sonnet-4.5" }

// openCodeKeys are the providers whose key variable isn't the usual
// name, and ("") those whose sign-in isn't one key.
var openCodeKeys = map[string]string{
	"google":         "GOOGLE_GENERATIVE_AI_API_KEY",
	"google-vertex":  "",
	"amazon-bedrock": "",
}

// ModelKeyEnv is the key variable of the provider model starts with
// (provider/model): the usual name, or OpenCode's own for the few that
// differ. "" without a provider.
func (OpenCode) ModelKeyEnv(model string) string {
	provider, rest, ok := strings.Cut(strings.TrimSpace(model), "/")
	if !ok || rest == "" {
		return ""
	}
	provider = strings.ToLower(provider)
	if k, known := openCodeKeys[provider]; known {
		return k
	}
	return providerKeyEnv(provider)
}

// Setup: OpenCode's own package and sign-in. KeyEnv is the key of
// OpenCode's own model service; in CI the key follows from the model's
// provider (ModelKeyEnv).
func (OpenCode) Setup() Setup {
	return Setup{Check: []string{"opencode", "--version"}, Install: "npm install -g opencode-ai", SignIn: "opencode auth login",
		SignedIn: []string{"opencode", "auth", "list"}, SignedInSays: openCodeSignedIn, KeyEnv: "OPENCODE_API_KEY"}
}

// openCodeSignIns finds the counts `opencode auth list` ends its parts
// with: saved sign-ins, and providers with a key in the environment.
var openCodeSignIns = regexp.MustCompile(`\b([0-9]+) (?:credentials?|environment variables?)\b`)

// openCodeSignedIn reads `opencode auth list`, which succeeds when signed
// out too: signed in when it counts at least one sign-in or key. Output
// without a count leaves the answer to the exit code.
func openCodeSignedIn(out string) bool {
	counts := openCodeSignIns.FindAllStringSubmatch(out, -1)
	for _, c := range counts {
		if strings.Trim(c[1], "0") != "" {
			return true
		}
	}
	return len(counts) == 0
}

// Collector reads the events `opencode run --format json` prints.
func (OpenCode) Collector() usage.Collector { return usage.NewOpenCodeCollector() }

// Said reads the text of OpenCode's messages and why a run failed.
func (OpenCode) Said(line []byte) string {
	var e struct {
		Type string `json:"type"`
		Part struct {
			Text string `json:"text"`
		} `json:"part"`
		Error struct {
			Name string `json:"name"`
			Data struct {
				Message string `json:"message"`
			} `json:"data"`
		} `json:"error"`
	}
	if json.Unmarshal(line, &e) != nil {
		return ""
	}
	switch e.Type {
	case "text":
		return e.Part.Text
	case "error":
		return cmp.Or(e.Error.Data.Message, e.Error.Name)
	}
	return ""
}
