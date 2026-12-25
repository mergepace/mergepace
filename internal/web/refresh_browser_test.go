package web

import (
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/stuck"
)

// TestRefreshKeepsStateBrowser opens Today, signed in, in a real browser
// (e2e/refresh.mjs): a refresh keeps the folds, the scroll position, typed
// text and what a press said, and a press always answers on screen, also
// when it fails. A scroll made after a refresh is asked for and before it is
// drawn is kept too: the page doesn't jump back. It runs only with MERGEPACE_E2E=1 (e2e/README.md).
func TestRefreshKeepsStateBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()

	srv, app, c, _, _ := proposalsServer(t, "admin")
	now := time.Now()
	flakyReds(app, now, 2, 3)
	d := liveData{Repo: "acme/app"}
	for i := range 8 {
		d.Stuck = append(d.Stuck, stuckLine{Item: stuck.Item{Kind: stuck.MergeConflict, Ref: fmt.Sprintf("PR #%d", 70+i), Since: now, Why: "It conflicts with main.", Fix: "Update it."}, URL: "https://github.com/acme/app/pull/70"})
	}
	d.Stuck = append(d.Stuck, stuckLine{Item: stuck.Item{Kind: stuck.FlakyTest, Ref: "TestA", Since: now, Why: "It failed, then passed.", Fix: "Copy this task and give it to an agent.", Copy: "Fix the flaky test TestA."}})
	seedLive(app, "acme/app", true, now, d, false)
	base, _ := url.Parse(srv.URL)
	var cookies []string
	for _, k := range c.Jar.Cookies(base) {
		cookies = append(cookies, k.Name+"="+k.Value)
	}
	runE2E(t, "refresh.mjs", "E2E_BASE="+srv.URL, "E2E_COOKIE="+strings.Join(cookies, "; "))
}

// What a press did is outside every part that refreshes, so no refresh
// takes it away, and each answer replaces what the last one said.
func TestPressAnswerIsOutsideWhatRefreshes(t *testing.T) {
	t.Parallel()
	app, press, live, _, _ := proposalsSite(t, "admin")
	flakyReds(app, time.Now(), 2, 3)
	live()
	id := int64(1)
	_, out := press(applyPath(id), nil)
	said, rest, ok := strings.Cut(strings.TrimPrefix(out, `<div id="said" hx-swap-oob="innerHTML">`), `<div id="status-live"`)
	if !ok || !strings.HasPrefix(out, `<div id="said" hx-swap-oob="innerHTML">`) || !strings.Contains(said, "Before you apply") {
		t.Fatalf("the question isn't in #said:\n%s", out)
	}
	if strings.Contains(rest, `id="proposal-note"`) {
		t.Error("the question is in Needs you too, where a refresh takes it away")
	}
	if strings.Contains(live(), `id="said"`) {
		t.Error("a refresh touches #said")
	}
	_, out = press(skipPath(id), nil)
	if strings.Contains(out, "Before you apply") || !strings.Contains(out, "Skipped") {
		t.Errorf("the next answer didn't replace the question:\n%s", out)
	}
}
