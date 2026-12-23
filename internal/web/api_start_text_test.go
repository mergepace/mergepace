package web

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/settings"
)

// textStartsDB is a startsDB that saves start_info's role_text_version as
// store.DB.SaveStartText does (the first one kept), or fails with failSave.
type textStartsDB struct {
	*startsDB
	mu       sync.Mutex
	saves    int
	versions map[string]string // start ID → version
	failSave error
}

func (d *textStartsDB) SaveStartText(_ context.Context, repo, startID, version string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.saves++
	if d.failSave != nil {
		return d.failSave
	}
	if repo != "acme/app" {
		return errors.New("saved under " + repo)
	}
	if _, ok := d.versions[startID]; !ok {
		d.versions[startID] = version
	}
	return nil
}

func (d *textStartsDB) saved(id string) (string, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.versions[id], d.saves
}

// textStartsApp is startInfoApp's server with a launcher store that saves
// which instructions each start got, logging to the buffer it returns.
func textStartsApp(t *testing.T, failSave error) (*Server, *textStartsDB, *bytes.Buffer) {
	t.Helper()
	_, app, db, _ := startInfoApp(t)
	tdb := &textStartsDB{startsDB: db, versions: map[string]string{}, failSave: failSave}
	var logs bytes.Buffer
	app.Launch.Store = tdb
	app.Log = slog.New(slog.NewTextHandler(&logs, nil))
	app.Settings = &settings.Store{Base: app.Router.Config}
	return app, tdb, &logs
}

// A start that calls start_info has its version saved; asking again after
// its text changed keeps the first (#549).
func TestStartInfoSavesTextVersion(t *testing.T) {
	t.Parallel()
	app, db, _ := textStartsApp(t, nil)
	first := startInfoAs(t, app, "s-00000000b1")
	if got, n := db.saved("s-00000000b1"); got != first.RoleTextVersion || n != 1 {
		t.Fatalf("saved %q in %d saves, want %q in 1", got, n, first.RoleTextVersion)
	}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentRules = []agentrules.Block{{Title: "New rule", Text: "Changed text."}}
	}); err != nil {
		t.Fatal(err)
	}
	again := startInfoAs(t, app, "s-00000000b1")
	if again.RoleTextVersion == first.RoleTextVersion {
		t.Fatal("the text didn't change: the test proves nothing")
	}
	if got, _ := db.saved("s-00000000b1"); got != first.RoleTextVersion {
		t.Fatalf("after a changed text the saved version is %q, want the first, %q", got, first.RoleTextVersion)
	}
	reviewer := startInfoAs(t, app, "s-00000000a1")
	if got, _ := db.saved("s-00000000a1"); got != reviewer.RoleTextVersion || got == "" {
		t.Fatalf("reviewer start saved %q, want %q", got, reviewer.RoleTextVersion)
	}
}

// A failed save is logged, without the text, and the run still gets its
// whole answer (#549).
func TestStartInfoAnswersWhenTextSaveFails(t *testing.T) {
	t.Parallel()
	app, db, logs := textStartsApp(t, errors.New("database down"))
	ans := startInfoAs(t, app, "s-00000000b1")
	if ans.RoleText == "" || ans.RoleTextVersion == "" || ans.StartID != "s-00000000b1" {
		t.Fatalf("answer without its instructions: %+v", ans)
	}
	if _, n := db.saved("s-00000000b1"); n != 1 {
		t.Fatalf("%d saves, want 1", n)
	}
	out := logs.String()
	if !strings.Contains(out, "couldn't save which instructions a start got") || !strings.Contains(out, "database down") || !strings.Contains(out, "s-00000000b1") {
		t.Fatalf("the failed save isn't logged:\n%s", out)
	}
	// Not the text, nor any line of it.
	for _, line := range strings.Split(ans.RoleText, "\n") {
		if line = strings.TrimSpace(line); len(line) > 20 && strings.Contains(out, line) {
			t.Fatalf("the log holds the role text (%q):\n%s", line, out)
		}
	}
}

// A recovery start's version is saved too: it answers before the other
// roles' end (#549).
func TestRecoveryStartInfoSavesTextVersion(t *testing.T) {
	t.Parallel()
	_, app, _, st := recoveryStartSite(t)
	tdb := &textStartsDB{startsDB: app.Launch.Store.(*startsDB), versions: map[string]string{}}
	app.Launch.Store = tdb
	ans, err := app.startInfo(connectorCtx("octo", 1), st, lease.AccountHolder(1), "octo")
	if err != nil {
		t.Fatal(err)
	}
	if got, n := tdb.saved(st.ID); got != ans.RoleTextVersion || got == "" || n != 1 {
		t.Fatalf("saved %q in %d saves, want %q in 1", got, n, ans.RoleTextVersion)
	}
}
