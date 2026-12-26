package web

import (
	"context"
	"errors"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/store"
)

// #2368: Remove on the Stop using page says what goes as /admin does:
// projects and settings go when Mergepace knows the owner's code host
// (this server's, or one an earlier removal saved), stay when it doesn't,
// and may go when what was saved can't be read.
func TestAdminRemoveForProjects(t *testing.T) {
	t.Parallel()
	_, app, _, _, _, _, _ := stopSite(t)
	od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}}
	if v := app.adminRemoveFor(context.Background(), od, "acme"); v.Projects != projectsGo {
		t.Errorf("with this server's code host: %+v", v)
	}
	app.GitHub = nil
	if v := app.adminRemoveFor(context.Background(), od, "acme"); v.Projects != projectsStay {
		t.Errorf("without a code host: %+v", v)
	}
	od.rows["acme"] = store.OrgDelete{Org: "acme", Host: "github.com"}
	if v := app.adminRemoveFor(context.Background(), od, "acme"); v.Projects != projectsGo {
		t.Errorf("with a saved code host: %+v", v)
	}
	od.readErr = errors.New("database down")
	if v := app.adminRemoveFor(context.Background(), od, "acme"); v.Projects != projectsMaybe {
		t.Errorf("unread: %+v", v)
	}
	// The card's first line says the same (#2430).
	for _, tc := range []struct{ projects, has, not string }{
		{projectsGo, "you can delete everything Mergepace keeps about acme here.", "but its projects"},
		{projectsStay, "you can delete what Mergepace keeps about acme here, but its projects and its repositories' settings stay (", "everything Mergepace keeps"},
		{projectsMaybe, "you can delete what Mergepace keeps about acme here, but its projects and its repositories' settings may stay (", "everything Mergepace keeps"},
	} {
		rec := httptest.NewRecorder()
		renderStopPart(t, app, rec, pageData{Repo: "acme/app", Leave: &leaveView{AdminRemove: &adminRemoveView{Owner: "acme", Projects: tc.projects}}})
		if body := rec.Body.String(); !strings.Contains(body, tc.has) || strings.Contains(body, tc.not) {
			t.Errorf("card, %s:\n%s", tc.projects, body)
		}
	}
	for _, tc := range []struct{ projects, has, not string }{
		{projectsGo, "<li>Settings of its repositories</li>", "settings stay"},
		{projectsStay, "Its projects and its repositories' settings stay: this server isn't connected to GitHub", "<li>Settings of its repositories</li>"},
		{projectsMaybe, "go only if an earlier removal recorded acme's GitHub account", "<li>Settings of its repositories</li>"},
	} {
		rec := httptest.NewRecorder()
		renderStopPart(t, app, rec, pageData{Repo: "acme/app", Leave: &leaveView{AdminRemove: &adminRemoveView{Owner: "acme", Projects: tc.projects}}})
		if body := rec.Body.String(); !strings.Contains(body, tc.has) || strings.Contains(body, tc.not) {
			t.Errorf("%s:\n%s", tc.projects, body)
		}
	}
}

// #2430: Remove on the Stop using page says, as /admin does, when the
// owner's removal is under way (no button, unless pressing it again gives
// it its code host) or finished (pressing it deletes what was saved since,
// and its confirmation says so).
func TestAdminRemoveForUnderWayOrFinished(t *testing.T) {
	t.Parallel()
	_, app, _, _, _, _, _ := stopSite(t)
	app.orgDeleter().running.Store(true) // no batch runs meanwhile
	od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}}
	now := app.Now()
	render := func(v *adminRemoveView) string {
		rec := httptest.NewRecorder()
		renderStopPart(t, app, rec, pageData{Repo: "acme/app", Leave: &leaveView{AdminRemove: v}})
		return rec.Body.String()
	}
	const button = `action="/admin/remove"`

	// Nothing asked: the button, nothing said about a removal.
	v := app.adminRemoveFor(context.Background(), od, "acme")
	if p := render(v); v.Removing || !v.Finished.IsZero() || !strings.Contains(p, button) || strings.Contains(p, "Removing acme") || strings.Contains(p, "was deleted on") {
		t.Errorf("none: %+v\n%s", v, p)
	}

	// Under way, with its code host: how far it got, and no button.
	od.rows["acme"] = store.OrgDelete{Org: "acme", Host: "github.com", Reason: store.OrgDeleteAsked, Due: now, Started: now, Done: 3, Total: 9}
	v = app.adminRemoveFor(context.Background(), od, "acme")
	if p := render(v); !v.Removing || v.NoHost || !strings.Contains(p, "Removing acme… (3 of 9)") || strings.Contains(p, button) || strings.Contains(p, "You run this server") {
		t.Errorf("under way: %+v\n%s", v, p)
	}
	// Asked and about to start counts as under way, as on /admin.
	od.rows["acme"] = store.OrgDelete{Org: "acme", Host: "github.com", Reason: store.OrgDeleteAsked, Due: now}
	if v = app.adminRemoveFor(context.Background(), od, "acme"); !v.Removing || v.HasTotal {
		t.Errorf("about to start: %+v", v)
	}

	// Under way without its code host, on a server that knows it: the
	// button, to give it.
	od.rows["acme"] = store.OrgDelete{Org: "acme", Reason: store.OrgDeleteAsked, Due: now, Started: now, Done: 3, Fails: 1}
	v = app.adminRemoveFor(context.Background(), od, "acme")
	if p := render(v); !v.Removing || !v.NoHost || !v.CanFillHost || v.Projects != projectsGo ||
		!strings.Contains(p, "Press <strong>Remove acme</strong> below to remove them too.") || !strings.Contains(p, button) {
		t.Errorf("under way, no host: %+v\n%s", v, p)
	}
	// On a server that doesn't: what to do, no button.
	app.GitHub = nil
	v = app.adminRemoveFor(context.Background(), od, "acme")
	if p := render(v); !v.Removing || !v.NoHost || v.CanFillHost ||
		!strings.Contains(p, "This server isn't connected to GitHub: they stay until it is, then press <strong>Remove acme</strong> here again.") || strings.Contains(p, button) {
		t.Errorf("under way, no host anywhere: %+v\n%s", v, p)
	}

	// Finished: when, and what pressing it again deletes.
	fin := now.Add(-time.Hour)
	od.rows["acme"] = store.OrgDelete{Org: "acme", Host: "github.com", Reason: store.OrgDeleteAsked, Due: fin, Started: fin, Finished: fin}
	v = app.adminRemoveFor(context.Background(), od, "acme")
	if v.Removing || !v.Finished.Equal(fin) || v.Projects != projectsGo {
		t.Fatalf("finished: %+v", v)
	}
	inOrder(t, render(v), "acme's data was deleted on", "What Mergepace saved since is deleted if you press <strong>Remove acme</strong> again.",
		button, "acme's data was already deleted on", "this deletes what Mergepace saved about acme since.", "Remove acme</button>")

	// Unread: said, and the button stays as before.
	od.readErr = errors.New("database down")
	v = app.adminRemoveFor(context.Background(), od, "acme")
	if p := render(v); !v.Unread || !strings.Contains(p, "couldn't read whether a removal of acme is under way just now") || !strings.Contains(p, button) {
		t.Errorf("unread: %+v\n%s", v, p)
	}
}

// #4944: Stop using removes the builder that ran on the reviewer's
// account but can't remove the reviewer: the reviewer's approvals now
// count, so the builder's removal says so and Today › Needs you shows it,
// as the Agents page's Remove does (#4924).
func TestStopUsingRemovalMakesApprovalsCount(t *testing.T) {
	t.Parallel()
	_, app, db, _, _ := connSite(t)
	app.Launch.Store = stopFailing{startsDB: db, fail: "l-r"}
	n, total, err := app.removeLaunchers(context.Background(), "acme/app", "sjn", func(launcher.Launcher) bool { return true })
	if err == nil || n != 1 || total != 2 {
		t.Fatalf("removed %d of %d, err %v; want 1 of 2 and an error", n, total, err)
	}
	ev := removedEvents(app, "acme/app")
	if len(ev) != 1 || ev[0].Kind != events.LauncherRemoved || ev[0].Launcher != "l-b" || !strings.HasSuffix(ev[0].Detail, rolesCountsOther) {
		t.Fatalf("events: %+v", ev)
	}
	want := "removed the builder launcher, so the reviewer's approvals of its pull requests now count."
	if item := app.runsAsNeedFor("acme/app"); item == nil || !strings.Contains(item.Text, want) {
		t.Fatalf("Needs you: %+v, want %q", item, want)
	}
}

// #4944: Stop using that removes every launcher leaves no approvals to
// count: no removal says they do, and Needs you shows nothing.
func TestStopUsingRemovalNothingCounts(t *testing.T) {
	t.Parallel()
	_, app, _, _, _ := connSite(t)
	n, total, err := app.removeLaunchers(context.Background(), "acme/app", "sjn", func(launcher.Launcher) bool { return true })
	if err != nil || n != 2 || total != 2 {
		t.Fatalf("removed %d of %d, err %v", n, total, err)
	}
	ev := removedEvents(app, "acme/app")
	if len(ev) != 2 {
		t.Fatalf("events: %+v", ev)
	}
	for _, e := range ev {
		if e.Kind != events.LauncherRemoved || strings.HasSuffix(e.Detail, rolesCountsOther) {
			t.Errorf("event %+v says approvals now count", e)
		}
	}
	if item := app.runsAsNeedFor("acme/app"); item != nil {
		t.Fatalf("Needs you: %+v", item)
	}
}

// removalsCounting judges removals together, per repository, and fails
// closed (#4944).
func TestRemovalsCounting(t *testing.T) {
	t.Parallel()
	l := func(id, repo string, role launcher.Role, runsAs string) launcher.Launcher {
		return launcher.Launcher{ID: id, Repo: repo, Kind: "pasted", Role: role, RunsAs: runsAs}
	}
	b1, b2 := l("b1", "acme/app", launcher.RoleBuilder, "mallory"), l("b2", "acme/app", launcher.RoleBuilder, "mallory")
	r := l("r", "acme/app", launcher.RoleReviewer, "mallory")
	other := l("o", "acme/other", launcher.RoleBuilder, "mallory")
	shared := launcher.Launcher{ID: "s", Repo: "acme", Kind: "pasted", Role: launcher.RoleBuilder, RunsAs: "mallory", Level: launcher.LevelOrg}
	ids := func(m map[string]bool) []string { return slices.Sorted(maps.Keys(m)) }
	for _, c := range []struct {
		name         string
		before, gone []launcher.Launcher
		read         bool
		repos, count []string
	}{
		// Neither builder alone makes the reviewer count; both do.
		{"one of two builders", []launcher.Launcher{b1, b2, r}, []launcher.Launcher{b1}, true, nil, nil},
		{"both builders", []launcher.Launcher{b1, b2, r}, []launcher.Launcher{b1, b2}, true, []string{"acme/app"}, []string{"b1", "b2"}},
		{"everything", []launcher.Launcher{b1, r}, []launcher.Launcher{b1, r}, true, nil, nil},
		{"the reviewer", []launcher.Launcher{b1, r}, []launcher.Launcher{r}, true, nil, nil},
		// Another repository's builder keeps nobody's approvals from counting here.
		{"another repository", []launcher.Launcher{b1, r, other}, []launcher.Launcher{other}, true, nil, nil},
		{"shared", []launcher.Launcher{b1, r, shared}, []launcher.Launcher{shared}, true, nil, nil},
		// Fail closed: unread, or missing from what was read.
		{"unread", nil, []launcher.Launcher{b1, r, shared}, false, nil, []string{"b1"}},
		{"missing", []launcher.Launcher{r}, []launcher.Launcher{b1}, true, nil, []string{"b1"}},
	} {
		lines, counts := removalsCounting(c.before, c.gone, c.read)
		if got := slices.Sorted(maps.Keys(lines)); !slices.Equal(got, c.repos) {
			t.Errorf("%s: lines for %v, want %v", c.name, got, c.repos)
		}
		if got := ids(counts); !slices.Equal(got, c.count) {
			t.Errorf("%s: counts %v, want %v", c.name, got, c.count)
		}
	}
}
