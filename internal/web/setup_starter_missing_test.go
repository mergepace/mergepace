package web

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// When one of Security basics and Tests with code is already on, Require
// it offers and names only the other (#307).
func TestSetupStarterNamesOnlyMissingSet(t *testing.T) {
	t.Parallel()
	rows := []setupcheck.Row{requireRow("ready"), row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}
	f := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: rows}}
	srv, app, _, c := setupSite(t, f)
	tests, _ := agentrules.PackByID(agentrules.PackTests)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		next, _, err := applyPacks(*st, []string{agentrules.PackTests})
		if err != nil {
			t.Fatal(err)
		}
		st.AgentRules = next.AgentRules
	}); err != nil || len(tests.Lines) == 0 {
		t.Fatalf("setup: %v", err)
	}
	_, body := get(t, c, srv.URL+"/settings?repo=acme/app&open=setup")
	i := strings.Index(body, `name="starter"`)
	if i < 0 {
		t.Fatalf("no offer while Security basics is missing:\n%s", body)
	}
	offer := body[i : i+strings.Index(body[i:], "</form>")]
	wantIn(t, "offer", offer, "Also add a set of rules: Security basics", "No secret-looking text added")
	wantNotIn(t, "offer", offer, "two sets", "Tests with code", "without tests")
	if got := starterRefused([]packLine{{Title: "Security basics"}}); got != "Security basics wasn't added" {
		t.Errorf("refusal = %q", got)
	}
}
