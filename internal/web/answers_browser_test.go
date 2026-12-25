package web

import (
	"net/http"
	"net/url"
	"os"
	"testing"

	"github.com/mergepace/mergepace/internal/settings"
)

// TestAnswersOnScreenBrowser presses buttons in a real browser
// (e2e/answers.mjs): a question a page asks is on screen, an edit on
// Customize neither moves the page nor drops the focus, a task card's menu
// opens in view, a pressed control (+, −, a choice) stays where it is on
// screen even when the redraw makes the page shorter for a moment (#1140),
// hours are on the browser's clock, Turn on is asked and
// answered on Today. It runs only with MERGEPACE_E2E=1 (e2e/README.md).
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
	if code, _, body := postHX(t, tp.c, tp.srv.URL, "/r/acme/app/mode", url.Values{"mode": {settings.ModeWatch}}); code != http.StatusOK {
		t.Fatalf("Watch only: %d\n%s", code, body)
	}
	first, _, h, _, _ := firstApp(t)
	h.installed.Store(true)
	person, _ := signIn(t, first, "good")
	hours, _ := limitsLevelsSite(t)
	runE2E(t, "answers.mjs", "E2E_BASE="+tp.srv.URL, "E2E_COOKIE="+cookieLine(tp.srv.URL, tp.c),
		"E2E_FIRST_BASE="+first.URL, "E2E_FIRST_COOKIE="+cookieLine(first.URL, person),
		"E2E_HOURS_BASE="+hours.srv.URL, "E2E_HOURS_COOKIE="+cookieLine(hours.srv.URL, hours.c))
}
