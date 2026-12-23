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
