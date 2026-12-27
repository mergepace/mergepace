package web

import (
	"context"
	"net/http"
	"testing"

	"github.com/mergepace/mergepace/internal/settings"
)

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
