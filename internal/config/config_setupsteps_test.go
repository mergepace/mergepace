package config

import (
	"slices"
	"strings"
	"testing"
)

// #816: ci.setup_steps keeps exact text names only. A name that isn't
// text (a number, a true, a map, a null), is empty, too long or carries a
// control character counts as not named, and never breaks the file.
func TestSetupSteps(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", MaxSetupStepName+1)
	for _, tc := range []struct {
		name, yaml string
		want       SetupSteps
	}{
		{"not set", "ci:\n  runners: 2\n", nil},
		{"names kept exactly", "ci:\n  setup_steps:\n    - Run ./.github/actions/check-disk\n    - \" Check disk \"\n", SetupSteps{"Run ./.github/actions/check-disk", " Check disk "}},
		{"not text", "ci:\n  setup_steps:\n    - 12\n    - true\n    - ~\n    - {a: b}\n    - [x]\n    - Check disk\n", SetupSteps{"Check disk"}},
		{"quoted number is text", "ci:\n  setup_steps:\n    - \"12\"\n", SetupSteps{"12"}},
		{"empty, spaces, too long, control", "ci:\n  setup_steps:\n    - \"\"\n    - \"   \"\n    - " + long + "\n    - \"a\\tb\"\n", nil},
		{"repeats once", "ci:\n  setup_steps: [Check disk, Check disk]\n", SetupSteps{"Check disk"}},
		{"not a list", "ci:\n  setup_steps: Check disk\n", nil},
		{"a map", "ci:\n  setup_steps:\n    a: b\n", nil},
	} {
		c, err := parse(Default(), "test.yml", []byte(tc.yaml))
		if err != nil {
			t.Errorf("%s: parse: %v", tc.name, err)
			continue
		}
		if !slices.Equal(c.CI.SetupSteps, tc.want) {
			t.Errorf("%s: setup_steps = %q, want %q", tc.name, c.CI.SetupSteps, tc.want)
		}
	}
	var many strings.Builder
	many.WriteString("ci:\n  setup_steps:\n")
	for i := range MaxSetupSteps + 5 {
		many.WriteString("    - step " + strings.Repeat("i", i+1) + "\n")
	}
	if c, err := parse(Default(), "test.yml", []byte(many.String())); err != nil || len(c.CI.SetupSteps) != MaxSetupSteps {
		t.Errorf("capped: %d names, %v; want %d", len(c.CI.SetupSteps), err, MaxSetupSteps)
	}
}

// #816: the repository's own file adds its ci.setup_steps to the server's,
// exact names, no repeats; a file that can't be parsed adds none.
func TestRepoRouterSetupSteps(t *testing.T) {
	t.Parallel()
	got := RepoRouter([]byte("ci:\n  setup_steps:\n    - Check disk\n    - 3\n    - Set up runner\n"))
	if !slices.Equal(got.SetupSteps, SetupSteps{"Check disk", "Set up runner"}) {
		t.Fatalf("read %q", got.SetupSteps)
	}
	base := Default()
	base.CI.SetupSteps = SetupSteps{"Set up runner", "Warm cache"}
	c := got.Apply(base)
	if want := (SetupSteps{"Set up runner", "Warm cache", "Check disk"}); !slices.Equal(c.CI.SetupSteps, want) {
		t.Fatalf("applied %q, want %q", c.CI.SetupSteps, want)
	}
	if !slices.Equal(base.CI.SetupSteps, SetupSteps{"Set up runner", "Warm cache"}) {
		t.Fatalf("the base changed: %q", base.CI.SetupSteps)
	}
	if bad := RepoRouter([]byte("ci: [\n")); bad.SetupSteps != nil {
		t.Fatalf("unparsable file: %q", bad.SetupSteps)
	}
	if c := (RepoRouterSettings{}).Apply(base); !slices.Equal(c.CI.SetupSteps, base.CI.SetupSteps) {
		t.Fatalf("nothing named changed the server's: %q", c.CI.SetupSteps)
	}
}
