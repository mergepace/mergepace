package web

import (
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/settings"
)

// TestAnswersOnScreenBrowser presses buttons in a real browser
// (e2e/answers.mjs): a question a page asks is on screen, an edit on
// Customize neither moves the page nor drops the focus, a task card's menu
// opens in view. It runs only with MERGEPACE_E2E=1 (e2e/README.md).
func TestAnswersOnScreenBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()

	tp := newTaskPageTest(t, "admin")
	for _, title := range []string{"First", "Second", "Third"} {
		if code, _, body := tp.post("add", url.Values{"title": {title}, "paths": {title + "/**"}}, ""); code != http.StatusSeeOther {
			t.Fatalf("add %s: %d\n%s", title, code, body)
		}
	}
	saveLines(t, tp.app, threeRules())
	if _, _, err := tp.app.Settings.Update("acme/app", func(st *settings.Settings) { st.Mode = settings.ModeWatch }); err != nil {
		t.Fatal(err)
	}
	base, _ := url.Parse(tp.srv.URL)
	var cookies []string
	for _, k := range tp.c.Jar.Cookies(base) {
		cookies = append(cookies, k.Name+"="+k.Value)
	}
	runE2E(t, "answers.mjs", "E2E_BASE="+tp.srv.URL, "E2E_COOKIE="+strings.Join(cookies, "; "))
}
