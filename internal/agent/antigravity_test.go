package agent_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/mergepace/mergepace/internal/agent"
)

func TestAntigravityLooser(t *testing.T) {
	t.Parallel()
	const (
		noMode     = "no mode: the one in Antigravity's own settings applies, which Mergepace can't compare"
		noSettings = "no settings for the run: the permissions in Antigravity's own settings apply, which Mergepace can't compare"
		other      = "other settings for the run, whose permissions Mergepace can't compare"
	)
	a := agent.Antigravity{}
	for _, c := range []struct {
		args []string
		want []string
	}{
		{append(a.Defaults(), "--model", "m", "--effort=low", "--sandbox"), nil},
		{nil, []string{noMode, noSettings}},
		{append(a.Defaults(), "--dangerously-skip-permissions"), []string{"every permission is approved"}},
		{append([]string{"--mode", "auto"}, a.Defaults()[2:]...), []string{"the mode auto, which Mergepace can't compare"}},
		{[]string{"--mode=plan", "--settings", "mine.json"}, []string{other}},
		{append(a.Defaults(), "--add-dir", "/srv"), []string{"it may also write in /srv"}},
	} {
		if got := a.Looser(c.args); !slices.Equal(got, c.want) {
			t.Errorf("%q:\n got %q\nwant %q", c.args, got, c.want)
		}
	}
	if got := a.SetByDefaults([]string{"--mode=auto", "--model", "x", "--settings", "s"}); !slices.Equal(got, []string{"--mode=auto", "--settings"}) {
		t.Errorf("SetByDefaults: %q", got)
	}
}

// The run's settings allow the shell alone, and deny the tools of the
// account's MCP servers, a Mergepace connector among them.
func TestAntigravitySettings(t *testing.T) {
	t.Parallel()
	d := agent.Antigravity{}.Defaults()
	var s struct {
		Permissions struct{ Allow, Ask, Deny []string } `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(d[slices.Index(d, "--settings")+1]), &s); err != nil {
		t.Fatal(err)
	}
	if p := s.Permissions; !slices.Equal(p.Allow, []string{"command(*)"}) || !slices.Equal(p.Deny, []string{"mcp(*)"}) || p.Ask != nil {
		t.Errorf("the run's permissions: %+v", p)
	}
}
