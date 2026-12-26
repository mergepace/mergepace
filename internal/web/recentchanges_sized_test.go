package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// #1395: Recent changes names a connection by the size Mergepace reads.
func TestRecentChangesUseReadSizes(t *testing.T) {
	t.Parallel()
	site, app, db, _, _ := runsAsSite(t)
	_ = site
	app.Launch.Store = &sizedStarts{startsDB: db, read: map[string]string{"l-1": "strong"}}
	l := db.saved["l-1"]
	l.Tier = ""
	db.saved["l-1"] = l
	app.Events.Add(events.Event{At: time.Now(), Repo: "acme/app", Kind: events.LauncherRunsAsChanged, Agent: "octo", Launcher: "l-1",
		Detail: describe(l) + ": now runs as octo (was no one)"})
	list := app.withRunsAs(context.Background(), "acme/app", nil)
	if len(list) == 0 || !strings.Contains(list[0].What, "strong") {
		t.Fatalf("Recent changes: %+v, want the read size", list)
	}
}
