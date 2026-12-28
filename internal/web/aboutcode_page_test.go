package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
)

// keepTree keeps acme/app's file list, as a start would have read it.
func keepTree(t *testing.T, app *Server) {
	t.Helper()
	h := &briefHost{t: t, paths: []string{"internal/web/page.go", "internal/web/page_test.go", "internal/store/db.go", "cmd/app/main.go"}}
	if _, ok := app.trees().Tree(context.Background(), h, "acme/app", "", time.Time{}); !ok {
		t.Fatal("tree not read")
	}
	h.off = true
}

// Turning it on again asks first: it is looser, as agents are told more.
func TestAboutCodeTurnsOffAndOn(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	keepTree(t, p.app)
	if body := p.save("code", url.Values{"prompts.about_code": {config.AboutCodeOff}}); !strings.Contains(body, aboutCodeOffText) || strings.Contains(body, "Mostly Go.") {
		t.Fatalf("after off:\n%s", body)
	}
	form := panelForm(p.open("code"))
	form.Set("prompts.about_code", config.AboutCodeOn)
	if _, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/code", form); !strings.Contains(body, "Looser") {
		t.Fatalf("turning it on asked nothing:\n%s", body)
	}
	if on, _, _ := aboutCodeNow(context.Background(), p.app, "acme/app"); on {
		t.Fatal("saved before the yes button")
	}
	if body := p.save("code", url.Values{"prompts.about_code": {config.AboutCodeOn}}); !strings.Contains(body, "Mostly Go.") {
		t.Fatalf("after on:\n%s", body)
	}
}

// Without a kept file list the panel says so in the design's words.
func TestAboutCodeWithoutFileList(t *testing.T) {
	t.Parallel()
	if body := newPanelSite(t).open("code"); !strings.Contains(body, aboutCodeNoTree) {
		t.Fatalf("panel:\n%s", body)
	}
}

// Someone who may not change it sees the text, and a post from them is
// refused.
func TestAboutCodeReadOnly(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	keepTree(t, p.app)
	p.setPerm("write")
	if body := p.open("code"); !strings.Contains(body, "Mostly Go.") || strings.Contains(body, `<button type="submit"`) {
		t.Fatalf("panel:\n%s", body)
	}
	if code, _ := undoPost(t, p.c, p.srv.URL, "/r/acme/app/panel/code", url.Values{"prompts.about_code": {config.AboutCodeOff}}); code != http.StatusForbidden {
		t.Fatalf("post by a writer: %d", code)
	}
	if !strings.Contains(p.open("code"), "Mostly Go.") {
		t.Fatal("a refused post changed it")
	}
}

// Locked above: no button, and the panel says who locked it; a post is
// refused.
func TestAboutCodeLockedAbove(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	keepTree(t, p.app)
	p.hl.set(&p.hl.org, levelsOrg, levels.AboutCode, levels.Entry{Value: config.AboutCodeOn, Lock: levels.Locked})
	p.app.LevelsChanged()
	body := p.open("code")
	if !strings.Contains(body, "the workspace") && !strings.Contains(body, "acme") || strings.Contains(body, `<button type="submit"`) {
		t.Fatalf("panel:\n%s", body)
	}
	p.hx(http.MethodPost, "/r/acme/app/panel/code", url.Values{"prompts.about_code": {config.AboutCodeOff}})
	if on, _, _ := aboutCodeNow(context.Background(), p.app, "acme/app"); !on {
		t.Fatal("a locked setting was changed")
	}
}
