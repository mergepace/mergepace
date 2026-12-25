package web

import (
	"context"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
)

var aboutCodeSection = regexp.MustCompile(`(?s)<section id="about-code".*?</section>`)

// aboutCodePage is the block as the Rules page's agent-rules fold draws it.
func aboutCodePage(t *testing.T, c *http.Client, site string) string {
	t.Helper()
	_, page := get(t, c, site+"/r/acme/app/rules?open=agent-rules")
	return html.UnescapeString(aboutCodeSection.FindString(page))
}

// keepTree keeps acme/app's file list, as a start would have read it.
func keepTree(t *testing.T, app *Server) {
	t.Helper()
	h := &briefHost{t: t, paths: []string{"internal/web/page.go", "internal/web/page_test.go", "internal/store/db.go", "cmd/app/main.go"}}
	if _, ok := app.trees().Tree(context.Background(), h, "acme/app", "", time.Time{}); !ok {
		t.Fatal("tree not read")
	}
	h.off = true
}

// The block shows the text start_info gives, with Turn off; one press turns
// it off and the next load says so with Turn on; turning it on asks first
// when that is looser.
func TestAboutCodeBlockTurnsOffAndOn(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	keepTree(t, app)
	sec := aboutCodePage(t, c, srv.URL)
	if !strings.Contains(sec, "What agents know about your code") || !strings.Contains(sec, "Mostly Go.") || !strings.Contains(sec, ">Turn off<") {
		t.Fatalf("block:\n%s", sec)
	}
	post := func(to, confirm string) (int, string) {
		form := url.Values{"value": {to}}
		if confirm != "" {
			form.Set("confirm", confirm)
		}
		return undoPost(t, c, srv.URL, "/r/acme/app/rules/about-code", form)
	}
	if code, _ := post(config.AboutCodeOff, ""); code != http.StatusSeeOther {
		t.Fatalf("turn off: %d", code)
	}
	sec = aboutCodePage(t, c, srv.URL)
	if !strings.Contains(sec, aboutCodeOffText) || !strings.Contains(sec, ">Turn on<") || strings.Contains(sec, "Mostly Go.") {
		t.Fatalf("after off:\n%s", sec)
	}
	// Turning on is looser: nothing is saved until "Use it" sends the key back.
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/rules/about-code", strings.NewReader(url.Values{"value": {config.AboutCodeOn}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	ask := html.UnescapeString(string(b))
	key := regexp.MustCompile(`name="confirm" value="([^"]*)"`).FindStringSubmatch(ask)
	if resp.StatusCode != http.StatusOK || !strings.Contains(ask, "Looser") || key == nil {
		t.Fatalf("turn on asked nothing: %d\n%s", resp.StatusCode, ask)
	}
	if sec := aboutCodePage(t, c, srv.URL); !strings.Contains(sec, aboutCodeOffText) {
		t.Fatalf("saved before Use it:\n%s", sec)
	}
	if code, _ := post(config.AboutCodeOn, html.UnescapeString(key[1])); code != http.StatusSeeOther {
		t.Fatalf("use it: %d", code)
	}
	if sec := aboutCodePage(t, c, srv.URL); !strings.Contains(sec, "Mostly Go.") || !strings.Contains(sec, ">Turn off<") {
		t.Fatalf("after on:\n%s", sec)
	}
}

// Without a kept file list the block says so in the design's words.
func TestAboutCodeBlockWithoutFileList(t *testing.T) {
	t.Parallel()
	srv, _, _, _, c := undoSite(t)
	sec := aboutCodePage(t, c, srv.URL)
	if !strings.Contains(sec, aboutCodeNoTree) {
		t.Fatalf("block:\n%s", sec)
	}
}

// Someone who can only read sees no button, and a post from them is refused.
func TestAboutCodeBlockReadOnly(t *testing.T) {
	t.Parallel()
	srv, app, h, _, c := undoSite(t)
	keepTree(t, app)
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	sec := aboutCodePage(t, c, srv.URL)
	if !strings.Contains(sec, "Mostly Go.") || strings.Contains(sec, "<button") || strings.Contains(sec, "<form") {
		t.Fatalf("block:\n%s", sec)
	}
	if code, _ := undoPost(t, c, srv.URL, "/r/acme/app/rules/about-code", url.Values{"value": {config.AboutCodeOff}}); code != http.StatusForbidden {
		t.Fatalf("post by a writer: %d", code)
	}
	if !strings.Contains(aboutCodePage(t, c, srv.URL), "Mostly Go.") {
		t.Fatal("a refused post changed it")
	}
}

// Locked above: no button, and the block says who locked it; a post is refused.
func TestAboutCodeBlockLockedAbove(t *testing.T) {
	t.Parallel()
	srv, app, _, hl, c := undoSite(t)
	keepTree(t, app)
	hl.set(&hl.org, levelsOrg, levels.AboutCode, levels.Entry{Value: config.AboutCodeOn, Lock: levels.Locked})
	app.LevelsChanged()
	sec := aboutCodePage(t, c, srv.URL)
	if !strings.Contains(sec, "Set by the workspace") || strings.Contains(sec, "<button") {
		t.Fatalf("block:\n%s", sec)
	}
	code, _ := undoPost(t, c, srv.URL, "/r/acme/app/rules/about-code", url.Values{"value": {config.AboutCodeOff}})
	if code == http.StatusSeeOther && strings.Contains(aboutCodePage(t, c, srv.URL), aboutCodeOffText) {
		t.Fatal("a locked setting was changed")
	}
}
