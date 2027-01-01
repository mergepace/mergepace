package agent_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agent"
)

func TestOpenCodeLooser(t *testing.T) {
	t.Parallel()
	const (
		noProfile = "no agent profile: the permissions in OpenCode's own settings apply, which Mergepace can't compare"
		noPure    = "no --pure: plugins of the account are loaded, which Mergepace can't compare"
	)
	o := agent.OpenCode{}
	for _, c := range []struct {
		args []string
		want []string
	}{
		{append(o.Defaults(), "--model", "p/m", "--variant=high"), nil},
		{[]string{"--pure=true", "--agent=mergepace"}, nil},
		{nil, []string{noProfile, noPure}},
		{append(o.Defaults(), "--auto"), []string{"every permission that would be asked about is approved"}},
		{[]string{"--pure", "--agent", "build"}, []string{"the agent profile build, whose permissions Mergepace can't compare"}},
		{[]string{"--pure=false", "--agent", "mergepace"}, []string{"plugins of the account are loaded, which Mergepace can't compare"}},
		{append(o.Defaults(), "--dir", "/srv"), []string{"it works in /srv instead of its own folder"}},
	} {
		if got := o.Looser(c.args); !slices.Equal(got, c.want) {
			t.Errorf("%q:\n got %q\nwant %q", c.args, got, c.want)
		}
	}
	if got := o.SetByDefaults([]string{"--agent=build", "-m", "x", "--auto"}); !slices.Equal(got, []string{"--agent=build", "--auto"}) {
		t.Errorf("SetByDefaults: %q", got)
	}
}

// The profile the defaults name is the one Env defines, and it denies every
// tool first, so a tool nobody listed (an MCP server's) stays denied.
func TestOpenCodeProfile(t *testing.T) {
	t.Parallel()
	conf := agent.RunEnv(agent.OpenCode{})["OPENCODE_CONFIG_CONTENT"]
	var c struct {
		Agent map[string]struct {
			Mode       string                     `json:"mode"`
			Permission map[string]json.RawMessage `json:"permission"`
		} `json:"agent"`
	}
	if err := json.Unmarshal([]byte(conf), &c); err != nil {
		t.Fatal(err)
	}
	d := agent.OpenCode{}.Defaults()
	p, ok := c.Agent[d[slices.Index(d, "--agent")+1]]
	if !ok || p.Mode != "primary" {
		t.Fatalf("Env doesn't define the profile %q names: %s", d, conf)
	}
	if string(p.Permission["*"]) != `"deny"` || !strings.Contains(conf, `"permission":{"*":"deny",`) {
		t.Errorf("the first rule must deny every tool (the last match wins): %s", conf)
	}
	for _, tool := range []string{"webfetch", "websearch", "task", "external_directory"} {
		if _, ok := p.Permission[tool]; ok {
			t.Errorf("the profile allows %s", tool)
		}
	}
}

// `opencode auth list` succeeds when signed out, so its counts are read.
func TestOpenCodeSignedIn(t *testing.T) {
	t.Parallel()
	says := agent.OpenCode{}.Setup().SignedInSays
	for out, want := range map[string]bool{
		"┌  Credentials ~/.local/share/opencode/auth.json\n│\n└  0 credentials\n":                            false,
		"┌  Credentials\n│\n●  OpenCode Zen api\n│\n└  1 credentials\n":                                      true,
		"└  0 credentials\n\n┌  Environment\n│\n●  Anthropic ANTHROPIC_API_KEY\n└  1 environment variable\n": true,
		"└  10 credentials": true,
		"something else":    true, // no count: the exit code decides
	} {
		if got := says(out); got != want {
			t.Errorf("%q: signed in %v, want %v", out, got, want)
		}
	}
}

// In CI the key's variable follows from the model's provider; a model
// without one, or a provider whose sign-in isn't one key, leaves it to the
// person.
func TestOpenCodeModelKeyEnv(t *testing.T) {
	t.Parallel()
	m, ok := agent.AnyModelOf(agent.OpenCode{})
	if !ok || m.ModelOption() != "--model" {
		t.Fatalf("OpenCode runs any provider's models: %v", ok)
	}
	for model, want := range map[string]string{
		"openrouter/anthropic/claude-sonnet-4.5": "OPENROUTER_API_KEY",
		"anthropic/claude-sonnet-4-5":            "ANTHROPIC_API_KEY",
		" OpenAI/gpt-5 ":                         "OPENAI_API_KEY",
		"opencode/big-pickle":                    "OPENCODE_API_KEY",
		"google/gemini-2.5-pro":                  "GOOGLE_GENERATIVE_AI_API_KEY",
		"fireworks-ai/some-model":                "FIREWORKS_AI_API_KEY",
		"amazon-bedrock/some-model":              "",
		"github-copilot/gpt-5":                   "",
		"no-provider":                            "",
		"openrouter/":                            "",
		"":                                       "",
		"$(id)/x":                                "",
		"-x/y":                                   "",
	} {
		if got := m.ModelKeyEnv(model); got != want {
			t.Errorf("ModelKeyEnv(%q) = %q, want %q", model, got, want)
		}
	}
	if got := m.ModelKeyEnv(m.ModelExample()); got == "" {
		t.Errorf("the example %q names no key", m.ModelExample())
	}
	// Agents with a model of their own aren't asked for one.
	for _, name := range []string{"claude", "codex"} {
		a, _ := agent.For(name)
		if _, ok := agent.AnyModelOf(a); ok {
			t.Errorf("%s is asked for a model", name)
		}
	}
}
