package web

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// When "Require it" with the two packs ticked can't add them (here: the
// repository already has the most rules it may), the answer names the two
// packs in plain words, not a word the design keeps off screen (#290).
func TestSetupStarterRefusalWords(t *testing.T) {
	t.Parallel()
	rows := []setupcheck.Row{requireRow("ready"), row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}
	f := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: rows}}
	srv, app, _, c := setupSite(t, f)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		for i := range agentrules.MaxBlocks {
			st.AgentRules = append(st.AgentRules, agentrules.Block{Title: fmt.Sprintf("Rule %d", i+1), Text: "Keep changes small."})
		}
	}); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/setup/require", strings.NewReader(url.Values{"starter": {"yes"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	body := string(b)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "Security basics and Tests with code weren&#39;t added") {
		t.Fatalf("refusal: %d\n%s", resp.StatusCode, body)
	}
	if w := shownWords(body); len(w) != 0 {
		t.Errorf("the refusal shows %q, words the design keeps off screen", w)
	}
}
