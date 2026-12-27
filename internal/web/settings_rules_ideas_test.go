package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

// Ideas values Mergepace can't read are refused and save nothing, whatever
// else the Save carries.
func TestRulesIdeasRefused(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	for _, value := range []string{"always", "", "yes"} {
		v := openRules(t, c, site.URL)
		v.Set("label", "ready")
		v.Set("ideas", value)
		resp, body := sendForm(t, c, site.URL, v)
		if resp.StatusCode != http.StatusUnprocessableEntity ||
			!strings.Contains(body, "Nothing was saved. In “How work is handed out”: Pick one of the choices for improvement ideas.") {
			t.Errorf("ideas=%q: %d", value, resp.StatusCode)
		}
		if _, ok := app.Settings.Get("acme/app"); ok {
			t.Fatalf("ideas=%q: saved", value)
		}
	}
}

// Only admins change the ideas setting.
func TestRulesIdeasOnlyAdmins(t *testing.T) {
	t.Parallel()
	onlyAdminsSave(t, "ideas", config.IdeasDecide)
}
