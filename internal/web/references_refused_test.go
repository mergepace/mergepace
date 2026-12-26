package web

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// While a workspace connection's source refuses the sign-in, a page read
// through it is still served, its text the one read before, marked with
// the day of its own last good read (not the connection's last call that
// worked); one whose day isn't known says only that it was read before the
// refusal; once a read works again the mark goes. A revoked
// connection still serves nothing (TestConnectedPageServedOnlyWhileItsConnectionServes).
func TestRefusedConnectionPageServedMarked(t *testing.T) {
	t.Parallel()
	app, fl, db := orgRefsApp(t, "write")
	page := agentrules.Reference{Source: "confluence", Address: "ENG:7", Title: "Team rules"}
	fl.set(&fl.org, levelsOrg, levels.References, levels.Entry{Value: []agentrules.Reference{page}})
	app.LevelsChanged()
	orgAt := store.RefAt("acme", levelsOrg.ID)
	db.mu.Lock()
	db.at[store.RefLevelOrganization+" "+orgAt] = []store.StoredReference{
		{ID: 22, Level: store.RefLevelOrganization, Repo: orgAt, Org: "acme", Reference: page,
			Pinned:   agentrules.Pinned{Pin: "3", PinnedText: "Be kind.", State: agentrules.StateUnreadable, Problem: "can't read it"},
			LastGood: time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)},
	}
	db.mu.Unlock()
	used := time.Date(2026, 12, 24, 22, 0, 0, 0, time.UTC)
	since := time.Date(2026, 12, 25, 9, 12, 0, 0, time.UTC)
	conn := store.Connection{ID: "c-1", Level: string(levels.Org), LevelID: levelsOrg.ID, Integration: "confluence",
		Options: map[string]string{"url": "https://acme.atlassian.net/wiki"}, Scope: map[string]string{"spaces": "ENG"},
		Audience: store.ConnectionAudienceAdmins, MayServe: []string{"acme/app"}, SealedSecret: []byte("sealed"),
		LastUsed: &used, RefusedAt: &since}
	conns := &fakeConnections{rows: map[string]store.Connection{conn.ID: conn}}
	app.Connections = conns
	ctx := connectorCtx("octo", 1)

	refs := app.rulesFor(ctx, "acme/app").References
	if len(refs) == 0 || refs[0].ID != 22 || refs[0].ReadOn != "2026-12-21" {
		t.Fatalf("listed %+v, want page 22 read on 2026-12-21", refs)
	}
	for _, r := range refs[1:] {
		if r.ReadOn != "" {
			t.Errorf("%d is marked, its source reads with no connection", r.ID)
		}
	}
	got, err := app.serveReference(ctx, "acme/app", 22, "", "", true)
	if err != nil || got.Text != "Be kind." || got.ReadOn != "2026-12-21" ||
		!strings.Contains(got.Note, "Read on 21 December 2026: Confluence refuses Mergepace's sign-in since 25 December") ||
		!strings.HasPrefix(got.Note, referenceNote) {
		t.Fatalf("served: %+v %v", got, err)
	}

	// Saved before each page kept its own day: nothing made up.
	db.mu.Lock()
	db.at[store.RefLevelOrganization+" "+orgAt][0].LastGood = time.Time{}
	db.mu.Unlock()
	got, err = app.serveReference(ctx, "acme/app", 22, "", "", true)
	if err != nil || got.ReadOn != "" || !strings.Contains(got.Note, "Read before 25 December 2026: Confluence refuses") {
		t.Fatalf("day not known: %+v %v", got, err)
	}

	conns.mu.Lock()
	fine := conn
	fine.RefusedAt = nil
	conns.rows = map[string]store.Connection{fine.ID: fine}
	conns.mu.Unlock()
	got, err = app.serveReference(ctx, "acme/app", 22, "", "", true)
	if err != nil || got.ReadOn != "" || got.Note != referenceNote {
		t.Fatalf("working again: %+v %v", got, err)
	}
}
