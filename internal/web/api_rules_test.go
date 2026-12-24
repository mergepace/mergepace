package web

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/decisions"
	"github.com/mergepace/mergepace/internal/settings"
)

// Rules says agents read the decisions before every task. next_task and
// claim_task carry them, marked as data, so an agent that Mergepace didn't
// start has them too: only start_info gave them. rules_version covers them:
// an unchanged list isn't sent again, one more decision is.
func TestTaskAnswersCarryDecisions(t *testing.T) {
	t.Parallel()
	srv, app, done := countingAPIServer(t, "secret", nil)
	defer done()
	app.Settings = &settings.Store{Base: app.Router.Config}
	setModeForTest(t, app, "acme/app", settings.ModeFull)
	rows := &decisionsFake{}
	app.Launch.Store = &decisionsStartsDB{startsDB: newStartsDB(), rows: rows}
	record := func(issue int, text string) {
		t.Helper()
		d, err := decisions.New("acme/app", issue, text, "octo", time.Date(2026, 12, 1, issue, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rows.SaveDecision(context.Background(), d); err != nil {
			t.Fatal(err)
		}
	}
	// texts are the decisions of an answer, newest first.
	texts := func(out map[string]any) string {
		block, _ := out["decisions"].(map[string]any)
		if block == nil {
			return ""
		}
		if note, _ := block["note"].(string); note != decisions.Note {
			t.Fatalf("the decisions aren't marked as data: %v", block)
		}
		var got []string
		for _, d := range block["decisions"].([]any) {
			got = append(got, d.(map[string]any)["text"].(string))
		}
		return strings.Join(got, " | ")
	}
	ask := func(path, body string) map[string]any {
		t.Helper()
		code, out := post(t, srv.URL+"/api/v1/"+path, "secret", body)
		if code != http.StatusOK || out["status"] != "assigned" {
			t.Fatalf("%s: %d %v, want a task", path, code, out)
		}
		return out
	}

	const next = `{"repo":"acme/app","agent":"b1"}`
	if out := ask("next", next); out["decisions"] != nil {
		t.Fatalf("no decision recorded, and the answer has %v", out["decisions"])
	}
	record(1, "Use Postgres, not MySQL")
	out := ask("next", next)
	if got := texts(out); got != "Use Postgres, not MySQL" {
		t.Fatalf("next_task: decisions %q", got)
	}
	if got := texts(ask("claim", `{"repo":"acme/app","agent":"b2","task":"tidy-up","paths":["docs/x.md"]}`)); got != "Use Postgres, not MySQL" {
		t.Errorf("claim_task: decisions %q", got)
	}

	// The version it saw covers them, also after a can_merge in between: an
	// answer that has no decisions keeps the ones the caller has.
	version, _ := out["rules_version"].(string)
	sent := func(version string) string {
		return `{"repo":"acme/app","agent":"b1","rules_version":"` + version + `"}`
	}
	merge := app.rulesFor(context.Background(), "acme/app").unlessSent(version) // as can_merge and approve_pr answer
	if !merge.RulesUnchanged || merge.RulesVersion != version || merge.Decisions != nil {
		t.Errorf("can_merge: %+v, want its rules unchanged and version %q", merge, version)
	}
	if out := ask("next", sent(version)); out["rules_unchanged"] != true || out["decisions"] != nil || out["rules_version"] != version {
		t.Errorf("nothing changed, and the answer has them again: %v", out)
	}
	// One that saw only the rules gets the decisions, without the rules.
	rules, _, _ := strings.Cut(version, ".")
	if out := ask("next", sent(rules)); out["rules_unchanged"] != true || texts(out) != "Use Postgres, not MySQL" {
		t.Errorf("it saw the rules alone: %v, want the decisions", out)
	}
	record(2, "Dates are UTC")
	if out := ask("next", sent(version)); out["rules_unchanged"] != true || texts(out) != "Dates are UTC | Use Postgres, not MySQL" {
		t.Errorf("one more decision: %v, want both, newest first", out)
	}
	// None stands any more: the answer is whole, so it drops the ones it has.
	rows.mu.Lock()
	rows.rows = nil
	rows.mu.Unlock()
	if out := ask("next", sent(version)); out["rules"] == nil || out["decisions"] != nil || out["rules_version"] != rules {
		t.Errorf("no decision stands: %v, want the rules alone", out)
	}
}
