package web

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/events"
)

// #4924: removing the builder launcher that runs on the reviewer's
// account makes the reviewer's approvals count, as stopping it building
// does (#4496): the Change form's Remove lists it as "Looser:" first,
// removes it only with that confirmation, and Today › Needs you shows the
// same item a roles change does until an admin opens it.
func TestLauncherRemoveLooser(t *testing.T) {
	t.Parallel()
	const path = "/r/acme/app/agents/launcher-remove"
	const line = `Reviewer approvals from "Reviewer · standard" now count as another reviewer: it runs as mallory.`
	site, app, db, browser, _ := connSite(t)

	form := changeForm(t, browser, site, "l-b")
	if !strings.Contains(form, "Looser:") || !strings.Contains(form, line) {
		t.Fatalf("Remove doesn't say what gets looser:\n%s", form)
	}
	confirm := formValue(t, form, "confirm")

	// Without the confirmation (or with another one), nothing is removed
	// and the row's place says why (over htmx, which swaps only a 200), or
	// the page is refused.
	if code, _ := postPage(t, browser, site, path, url.Values{"launcher": {"l-b"}}); code != http.StatusConflict {
		t.Fatalf("remove without confirming, without script: %d", code)
	}
	for _, v := range []url.Values{{"launcher": {"l-b"}}, {"launcher": {"l-b"}, "confirm": {"other"}}} {
		code, _, body := postHX(t, browser, site, path, v)
		if code != http.StatusOK || !strings.Contains(html.UnescapeString(body), "Nothing was removed: removing it now lets more through. Looser: "+line) {
			t.Fatalf("remove without confirming (%v): %d\n%s", v, code, body)
		}
		connOf(t, db, "l-b")
	}
	if n := app.runsAsNeedFor("acme/app"); n != nil {
		t.Fatalf("an item before anything was removed: %+v", n)
	}

	code, _, body := postHX(t, browser, site, path, url.Values{"launcher": {"l-b"}, "confirm": {confirm}})
	if code != http.StatusOK || !strings.Contains(html.UnescapeString(body), "Removed.") {
		t.Fatalf("remove: %d\n%s", code, body)
	}
	db.mu.Lock()
	_, still := db.saved["l-b"]
	db.mu.Unlock()
	if still {
		t.Fatal("the launcher wasn't removed")
	}
	n := app.runsAsNeedFor("acme/app")
	want := "removed the builder launcher, so the reviewer's approvals of its pull requests now count. Check that it is the change you want."
	if n == nil || !strings.Contains(n.Text, want) {
		t.Fatalf("item %+v, want %q", n, want)
	}
	if code, loc := pressRunsAs(t, browser, http.MethodPost, site+n.Action, site); code != http.StatusSeeOther || loc != "/settings?repo=acme/app&open=changes" {
		t.Fatalf("See the change: %d %q", code, loc)
	}
	if n := app.runsAsNeedFor("acme/app"); n != nil {
		t.Fatalf("still an item after it was opened: %+v", n)
	}
}

// #4924: removing a launcher that makes no approvals count asks nothing
// new (no "Looser:", no confirmation) and is no Needs you item.
func TestLauncherRemoveNothingLooser(t *testing.T) {
	t.Parallel()
	const path = "/r/acme/app/agents/launcher-remove"
	site, app, db, browser, _ := connSite(t)
	form := changeForm(t, browser, site, "l-r")
	if strings.Contains(form, "Looser:") || strings.Contains(form, `name="confirm"`) {
		t.Fatalf("Remove of the reviewer asks about looser:\n%s", form)
	}
	code, _, body := postHX(t, browser, site, path, url.Values{"launcher": {"l-r"}})
	if code != http.StatusOK || !strings.Contains(html.UnescapeString(body), "Removed.") {
		t.Fatalf("remove: %d\n%s", code, body)
	}
	db.mu.Lock()
	_, still := db.saved["l-r"]
	db.mu.Unlock()
	if still {
		t.Fatal("the launcher wasn't removed")
	}
	if n := app.runsAsNeedFor("acme/app"); n != nil {
		t.Fatalf("an item for a removal that makes nothing count: %+v", n)
	}
}

// #4924: the API's removal (DELETE /api/v1/launchers/{id}) asks nothing,
// but a removal that makes approvals count is recorded so, and Needs you
// and Recent changes show it.
func TestLauncherRemoveAPIRecordsLooser(t *testing.T) {
	t.Parallel()
	_, app, _, _, _ := connSite(t)
	_, looser, found, err := app.removeLauncherNow(context.Background(), "acme/app", "l-b", launcherBy, false, "")
	if err != nil || !found || len(looser) != 0 {
		t.Fatalf("remove: found %v, looser %v, err %v", found, looser, err)
	}
	ev := app.Events.KeptLonger("acme/app")
	if len(ev) == 0 || ev[0].Kind != events.LauncherRemoved || !strings.HasSuffix(ev[0].Detail, rolesCountsOther) {
		t.Fatalf("events kept: %+v", ev)
	}
	if n := app.runsAsNeedFor("acme/app"); n == nil {
		t.Fatal("no Needs you item for the API's removal")
	}
	list := app.withRunsAs(context.Background(), "acme/app", nil)
	if len(list) != 1 || list[0].What != "Builder launcher" || list[0].Change != "removed" {
		t.Fatalf("Recent changes: %+v", list)
	}
}

func TestRemovedChangeOf(t *testing.T) {
	t.Parallel()
	for detail, ok := range map[string]bool{
		"l-1 (pasted builder, h)" + rolesCountsOther: true,
		"l-1 (pasted builder, h)":                    false,
		"something else":                             false,
	} {
		c, got := removedChangeOf(events.Event{Kind: events.LauncherRemoved, Agent: "sjn", Detail: detail})
		if got != ok || ok && (!c.Looser || !c.Roles || !c.Removed || c.WasRoles != "builder" || c.Role != "" || c.moved()) {
			t.Errorf("%q: %v %+v", detail, got, c)
		}
	}
}
