package dispatch

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/prompts"
)

// Asking an agent which files a kind reads records one improver start with
// rule kind_files, naming the kind in its reason, and one at a time: a
// second press while it works starts nothing, and a setup run doesn't count.
func TestStartKindFilesOneRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addLauncher("l-improver0001", "acme/app", launcher.RoleImprover)
	h.kind.answer("l-improver0001", launcher.Outcome{Result: launcher.ResultSent})
	if res := h.press(); res.Status != SetupStarted {
		t.Fatalf("setup press: %+v", res)
	}
	ask := func() SetupResult {
		t.Helper()
		res, err := h.runner.StartKindFiles(context.Background(), "acme/app", "Database")
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := ask(); res.Status != SetupStarted || res.StartID == "" {
		t.Fatalf("a setup run working doesn't hold a kind-files run: %+v", res)
	}
	made := h.store.made(0)
	if len(made) != 2 || made[1].Role != launcher.RoleImprover || made[1].Rule != string(RuleKindFiles) {
		t.Fatalf("starts recorded: %+v", made)
	}
	calls := h.kind.Calls()
	if len(calls) != 2 || !strings.Contains(calls[1].Request.Reason, `kind of work "Database"`) {
		t.Fatalf("the reason names the kind: %+v", calls)
	}
	h.clock.Add(time.Minute)
	if res := ask(); res.Status != SetupIsWorking {
		t.Fatalf("second press: %+v, want working", res)
	}
	if !KindFilesWorking(DecideStarts(h.store.made(0), nil), h.clock.Now()) {
		t.Error("KindFilesWorking should see the run")
	}
	if _, err := h.runner.StartKindFiles(context.Background(), "acme/app", "a\nb"); err == nil {
		t.Error("a name on two lines was accepted")
	}
}

func TestRuleKindFilesIsThePromptsRule(t *testing.T) {
	t.Parallel()
	if string(RuleKindFiles) != prompts.KindFilesRule {
		t.Fatalf("RuleKindFiles %q, prompts.KindFilesRule %q", RuleKindFiles, prompts.KindFilesRule)
	}
}
