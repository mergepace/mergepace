package web

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/settings"
)

// "Mergepace merges" under "Set for you" turns merging off at once and on
// only after "Use it" (looser), for one repository, and shows the
// setting in force.
func TestSettingsTurnMergingOnAndOff(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	on := `role="switch" aria-checked="true"`
	if _, body := get(t, c, site.URL+"/r/acme/app/rules"); !strings.Contains(body, on) {
		t.Fatalf("on by default, the switch should be on:\n%s", body)
	}
	if resp, _ := sendSet(t, c, site.URL, app, setMerges, "mergepace_merges", "off", false); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("off: %d", resp.StatusCode)
	}
	if app.mergingOn(context.Background(), "acme/app") || !app.mergingOn(context.Background(), "acme/other") {
		t.Fatal("merging should be off for acme/app only")
	}
	if _, body := get(t, c, site.URL+"/r/acme/app/rules"); !strings.Contains(body, `role="switch" aria-checked="false"`) {
		t.Fatalf("the switch should be off:\n%s", body)
	}
	// Off again: nothing to save.
	if resp, _ := sendSet(t, c, site.URL, app, setMerges, "mergepace_merges", "off", false); resp.Header.Get("Location") != "/r/acme/app/rules?saved=set&unchanged=1#set-for-you" {
		t.Fatalf("off twice: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	// On is looser: nothing is saved until "Use it".
	resp, body := sendSet(t, c, site.URL, app, setMerges, "mergepace_merges", "on", false)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Looser: Mergepace merges") || app.mergingOn(context.Background(), "acme/app") {
		t.Fatalf("on without Use it: %d\n%s", resp.StatusCode, body)
	}
	if resp, _ := sendSet(t, c, site.URL, app, setMerges, "mergepace_merges", "on", true); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("on: %d", resp.StatusCode)
	}
	// On stores nothing, so the server's setting keeps applying: turned
	// off there, it's off here too.
	if st, _ := app.Settings.Get("acme/app"); st.MergepaceMerges != nil || !app.mergingOn(context.Background(), "acme/app") {
		t.Fatalf("on stored %v", st.MergepaceMerges)
	}
	settleBackground(t, app)
	app.Settings.Base.Merging.Enabled = false
	if app.mergingOn(context.Background(), "acme/app") {
		t.Fatal("the server's off should apply")
	}
	// Then the switch can't turn it on.
	if _, body := get(t, c, site.URL+"/r/acme/app/rules"); !strings.Contains(body, `aria-label="Mergepace merges" class="chip" disabled`) {
		t.Fatalf("the switch should be disabled:\n%s", body)
	}
	if resp, _ := sendSet(t, c, site.URL, app, setMerges, "mergepace_merges", "on", true); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("on while the server has it off: %d", resp.StatusCode)
	}
}

// The server's "off" holds for every repository: a repository's settings
// can't turn merging back on, and the Rules page keeps a repository's "off".
func TestMergepaceMergesServerOffIsACeiling(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, false)
	on := true
	st := settings.From("acme/app", app.Settings.Base)
	st.MergepaceMerges = &on
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("server off, repository on: merged %v", got)
	}

	app, _ = approvedSite(t, true)
	off := false
	st = settings.From("acme/app", app.Settings.Base)
	st.MergepaceMerges = &off
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	// As the Rules page saves: the stored settings with new rules.
	st = app.Settings.For("acme/app")
	p := app.Settings.Base.Merge
	st.Merge = &p
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	if app.mergingOn(context.Background(), "acme/app") {
		t.Fatal("a Rules page save turned merging back on")
	}
}

// Saving the typed settings (Advanced) while the server has merging off
// keeps what the repository had: that form never changes merging.
func TestSettingsSaveKeepsMergingWhileServerOff(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	app.Settings.Base.Merging.Enabled = false
	if resp, _ := sendForm(t, c, site.URL, goodForm()); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	if st, _ := app.Settings.Get("acme/app"); st.MergepaceMerges != nil {
		t.Fatalf("stored %v while the box was disabled", *st.MergepaceMerges)
	}
	app.Settings.Base.Merging.Enabled = true
	if !app.mergingOn(context.Background(), "acme/app") {
		t.Fatal("merging should follow the server again")
	}
}

// Mergepace merging is read for the repository with its current ID
// (#1124): a replaced repository has the server's setting, and while the
// ID can't be read nothing merges.
func TestMergingOnRepoID(t *testing.T) {
	t.Parallel()

	off := false
	app, h := idApp(t, func(st *settings.Settings) { st.MergepaceMerges = &off })
	ctx := context.Background()
	if app.mergingOn(ctx, "acme/app") {
		t.Fatal("own setting: merging on, want off")
	}
	h.set("acme/app", "43")
	if !app.mergingOn(ctx, "acme/app") {
		t.Fatal("replaced: merging off, want the server's on")
	}
	h.set("acme/app", "")
	if app.mergingOn(ctx, "acme/app") {
		t.Fatal("ID unknown: merging on, want off")
	}
}
