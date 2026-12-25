package web

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
)

// aboutCodeHeader starts part 2's text (repoprompt.Text).
const aboutCodeHeader = "About this repository's code ("

// aboutCodeOthers are the roles that never get part 2, with a start each
// in aboutCodeApp.
var aboutCodeOthers = []launcher.Role{launcher.RolePlanner, launcher.RoleImprover, launcher.RoleSecurity, launcher.RoleQA, launcher.RoleTriage}

// aboutCodeApp is startInfoApp's server with settings at levels in fl, the
// builders told "Run the tests.", and a start for each of aboutCodeOthers
// (s-00000000f0 and on), its server file's prompts.about_code set to file.
// With cached, acme/app's file list is kept, read from a host that fails
// the test when asked again.
func aboutCodeApp(t *testing.T, cached bool, file string) (*Server, *fakeLevels) {
	t.Helper()
	_, app, db, _ := startInfoApp(t)
	app.Config.Prompts.AboutCode = file
	app.Router.Config.Prompts.AboutCode = file
	fl := heldLevels(app)
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	app.Settings = &settings.Store{Base: app.Config}
	setOwnRules(t, app, agentrules.Block{Title: instructionsTitle("builder"), Text: "Run the tests.", Roles: []string{"builder"}})
	for i, role := range aboutCodeOthers {
		db.starts = append(db.starts, launcher.Start{ID: fmt.Sprintf("s-00000000f%d", i), Repo: "acme/app", LauncherID: "l-1", Role: role, Rule: "new_work", At: app.Now().Add(-time.Minute), Result: launcher.ResultSent})
	}
	if cached {
		h := &briefHost{t: t, paths: []string{"internal/web/page.go", "internal/web/page_test.go", "internal/store/db.go", "internal/store/db_test.go", "cmd/app/main.go"}}
		if _, ok := app.trees().Tree(context.Background(), h, "acme/app", "", time.Time{}); !ok {
			t.Fatal("tree not read")
		}
		h.off = true
	}
	return app, fl
}

// Builder and reviewer starts get the text about the code once, after the
// role's own text and before the rules' blocks; the other roles don't.
func TestStartInfoTellsAboutCode(t *testing.T) {
	t.Parallel()
	app, _ := aboutCodeApp(t, true, "")
	for _, id := range []string{"s-00000000b1", "s-00000000a1"} {
		text := startInfoAs(t, app, id).RoleText
		at := strings.Index(text, aboutCodeHeader)
		rules := strings.Index(text, "Rules for agents")
		if at < 0 || strings.Count(text, aboutCodeHeader) != 1 || rules < at {
			t.Fatalf("%s: the text about the code isn't there once, before the rules:\n%s", id, text)
		}
		if !strings.Contains(text, "- Mostly Go.") || !strings.Contains(text, "(`*_test.go`)") {
			t.Fatalf("%s: not the facts of the kept file list:\n%s", id, text[at:])
		}
		if id == "s-00000000b1" && strings.Index(text, "Run the tests.") < at {
			t.Fatalf("the admins' text came before the text about the code:\n%s", text)
		}
	}
	for i, role := range aboutCodeOthers {
		if text := startInfoAs(t, app, fmt.Sprintf("s-00000000f%d", i)).RoleText; strings.Contains(text, aboutCodeHeader) {
			t.Errorf("%s start got the text about the code", role)
		}
	}
	// Recovery starts are answered elsewhere; the text is never made for them.
	for _, role := range append(aboutCodeOthers, launcher.RoleRecovery) {
		if got := aboutCodeFor(launcher.Start{Repo: "acme/app", Role: role}, app.trees(), app.briefFindings, func() bool { return true }); got != "" {
			t.Errorf("%s: %q", role, got)
		}
	}
}

// With no file list kept the start is answered without the text, and the
// code host is never asked for one.
func TestStartInfoAboutCodeWithoutTree(t *testing.T) {
	t.Parallel()
	app, _ := aboutCodeApp(t, false, "")
	if text := startInfoAs(t, app, "s-00000000b1").RoleText; strings.Contains(text, aboutCodeHeader) {
		t.Fatalf("text about the code with no file list kept:\n%s", text)
	}
	if _, ok := app.trees().Cached("acme/app"); ok {
		t.Fatal("a file list was read for the start")
	}
	// A server with no code host at all: the briefHost would fail the test
	// if anything read through it.
	bare := &Server{Now: time.Now}
	asked := func() bool { t.Error("the setting was read with no file list kept"); return true }
	if got := aboutCodeFor(launcher.Start{Repo: "acme/app", Role: launcher.RoleBuilder}, bare.trees(), bare.briefFindings, asked); got != "" {
		t.Fatalf("bare server: %q", got)
	}
}

// Off at the repository, off and locked at the workspace, and settings that
// can't be read all leave it out; the start is still answered.
func TestStartInfoAboutCodeOff(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(fl *fakeLevels){
		"off at the repository": func(fl *fakeLevels) {
			fl.set(&fl.repo, levelsRepo, levels.AboutCode, levels.Entry{Value: config.AboutCodeOff})
		},
		"off and locked at the workspace": offAtWorkspace(levels.Locked),
		"a floor of off at the workspace": offAtWorkspace(levels.Stricter),
		"settings that can't be read": func(fl *fakeLevels) {
			fl.mu.Lock()
			fl.fail = true
			fl.mu.Unlock()
		},
	} {
		app, fl := aboutCodeApp(t, true, "")
		set(fl)
		app.LevelsChanged()
		ans := startInfoAs(t, app, "s-00000000b1")
		if strings.Contains(ans.RoleText, aboutCodeHeader) || !strings.Contains(ans.RoleText, "builder agent") {
			t.Errorf("%s: role text:\n%s", name, ans.RoleText)
		}
	}
	// The server's file turns it off when no level sets it.
	app, _ := aboutCodeApp(t, true, config.AboutCodeOff)
	if text := startInfoAs(t, app, "s-00000000a1").RoleText; strings.Contains(text, aboutCodeHeader) {
		t.Errorf("off in the server's file:\n%s", text)
	}
}

// offAtWorkspace sets off at the workspace with lock, and on at the
// repository below it.
func offAtWorkspace(lock levels.Lock) func(fl *fakeLevels) {
	return func(fl *fakeLevels) {
		fl.set(&fl.org, levelsOrg, levels.AboutCode, levels.Entry{Value: config.AboutCodeOff, Lock: lock})
		fl.set(&fl.repo, levelsRepo, levels.AboutCode, levels.Entry{Value: config.AboutCodeOn})
	}
}
