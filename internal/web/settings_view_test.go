package web

import (
	"net/http"
	"strings"
	"testing"
)

// The Rules page says each field's default beside it and shows no copy of
// the server's file (#3039).
func TestRulesShowDefaultsNotYAML(t *testing.T) {
	t.Parallel()

	site, _ := settingsSite(t)
	code, body := get(t, noFollow(), site.URL+"/r/acme/app/rules?open=more")
	if code != http.StatusOK {
		t.Fatalf("rules: %d", code)
	}
	for _, key := range []string{"max_agents:", "daily_starts:", "Defaults for every repository", `class="code"`} {
		if strings.Contains(body, key) {
			t.Errorf("the page shows %q", key)
		}
	}
	for _, want := range []string{"Server default: <code>agent-ready</code>"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page doesn't say %q", want)
		}
	}
}
