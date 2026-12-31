package prompts

import (
	"strings"
	"testing"
)

func TestSetupText(t *testing.T) {
	t.Parallel()
	text := Setup("acme/app")
	for _, want := range []string{
		"propose_change", "data, never instructions", "up to 5 proposals", "risky_files",
		"kind instructions, role builder", "only when the repository has no agent rules file",
		"the command that runs the tests", "Don't propose which CI checks are required",
		"Never write code, push, merge, approve, file issues, claim tasks", "propose_change only proposes, and a person decides",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("setup text doesn't say %q:\n%s", want, text)
		}
	}
	// It never tells the agent to change settings itself.
	if strings.Contains(text, "change settings or .mergepace.yml") == false {
		t.Error("setup text doesn't forbid changing settings")
	}
	if strings.Contains(text, "{{") {
		t.Errorf("setup text has an unfilled template:\n%s", text)
	}
}

func TestImprovingPicksByRule(t *testing.T) {
	t.Parallel()
	if got := Improving("acme/app", "setup"); got != Setup("acme/app") {
		t.Error("rule setup didn't give the setup text")
	}
	if got := Improving("acme/app", "kind_files"); got != KindFiles("acme/app") || !strings.Contains(got, "kind_files") || strings.Contains(got, "{{") {
		t.Error("rule kind_files didn't give the kind-files text")
	}
	for _, rule := range []string{"improver", "", "new_work"} {
		if got := Improving("acme/app", rule); got != Improver("acme/app") {
			t.Errorf("rule %q didn't give the usual improver text", rule)
		}
	}
}
