package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/store"
)

// confluenceRead is a workspace's Confluence connection on a fake
// Confluence, with a page on the workspace's Rules and a reader for it:
// while refuse is set the fake refuses every sign-in.
type confluenceRead struct {
	f      *integrationtest.Fake
	db     *store.DB
	rr     *referenceReader
	now    time.Time
	ws, at string
	logs   *strings.Builder
	refuse atomic.Bool
}

func newConfluenceRead(t *testing.T) *confluenceRead {
	t.Helper()
	cf := &confluenceRead{f: integrationtest.Start(t, (&sources.Confluence{}).Spec())}
	f := cf.f
	f.Serve(func(w http.ResponseWriter, r *http.Request) {
		if cf.refuse.Load() || r.Header.Get("Authorization") != "Bearer "+f.Secret || !strings.HasSuffix(r.URL.Path, "/rest/api/content/7") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "7", "title": "Rules", "version": map[string]any{"number": 3},
			"space": map[string]any{"key": "ENG"}, "body": map[string]any{"export_view": map[string]any{"value": "<p>Be kind.</p>"}}})
	})
	db := levelsDB(t, 1)[0]
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	sealer, err := secret.NewSealer("confluence test key: thirty-two characters or more")
	if err != nil {
		t.Fatal(err)
	}
	ws := store.OrgKey("github.com", "5")
	conn := store.Connection{ID: "c-0123456789abcdef", Level: docconnect.Level, LevelID: ws, Integration: "confluence",
		Options: map[string]string{"url": f.URL + "/wiki"}, Scope: map[string]string{"spaces": "ENG"},
		Audience: store.ConnectionAudienceAdmins, MayServe: []string{"acme/app"}, AddedBy: "octo", At: now, ChangedBy: "octo", Changed: now,
		SecretsSet: map[string]store.SecretSet{"token": {At: now, By: "octo"}}}
	sealed, err := json.Marshal(map[string]string{"token": f.Secret})
	if err != nil {
		t.Fatal(err)
	}
	conn.SealedSecret = sealer.Seal(conn.ID, string(sealed))
	if err := db.AddConnection(ctx, conn); err != nil {
		t.Fatal(err)
	}
	at := store.RefAt("acme", ws)
	page := agentrules.Reference{Source: "confluence", Address: "ENG:7", Title: "Rules"}
	if _, err := db.SaveReferences(ctx, store.RefLevelOrganization, at, []agentrules.Reference{page}, now); err != nil {
		t.Fatal(err)
	}
	cf.logs = &strings.Builder{}
	rr := newReferenceReader(func() *store.DB { return db }, nil, slog.New(slog.NewTextHandler(cf.logs, nil)))
	rr.now = func() time.Time { return now }
	rr.readDocsThrough(sealer, f.Client)
	cf.db, cf.rr, cf.now, cf.ws, cf.at = db, rr, now, ws, at
	return cf
}

// A page listed on a workspace's Rules is read through the workspace's
// saved Confluence connection, on a fake Confluence: its sealed token
// opened for the read only, the call logged and the connection in use
// from then on. Removing the connection stops the reference: nothing old
// is served.
func TestConfluencePageReadThroughSavedConnection(t *testing.T) {
	t.Parallel()
	cf := newConfluenceRead(t)
	db, rr, ctx, now, ws, at, f, logs := cf.db, cf.rr, context.Background(), cf.now, cf.ws, cf.at, cf.f, cf.logs
	rr.look(ctx)
	refs, err := db.References(ctx, store.RefLevelOrganization, at)
	if err != nil || len(refs) != 1 || refs[0].Pin != "3" || refs[0].PinnedText != "Be kind." || refs[0].Problem != "" {
		t.Fatalf("read: %+v, %v", refs, err)
	}
	got, _, err := db.LevelConnection(ctx, docconnect.Level, ws, "confluence")
	if err != nil || !got.InUse() {
		t.Errorf("the connection isn't in use after a read: %+v %v", got.FirstUsed, err)
	}
	if got.FirstUsed != nil && !got.FirstUsed.Equal(now) {
		t.Errorf("in use since %v, want the reader's clock %v", got.FirstUsed, now)
	}
	if strings.Contains(logs.String(), f.Secret) {
		t.Error("the token shows in the log")
	}

	// Removed: the next read stops it, and nothing is served.
	if _, _, err := db.DeleteConnection(ctx, docconnect.Level, ws, "confluence", false); err != nil {
		t.Fatal(err)
	}
	r, read, err := db.ReadReference(ctx, refs[0].ID, rr.readReference, nil, referenceNext(now), now.Add(time.Hour), true)
	if err != nil || !read || r.Served() != "" || r.State != agentrules.StateStopped || !strings.Contains(r.Problem, "isn't connected") {
		t.Fatalf("after removing the connection: %+v, %v, %v", r.Pinned, read, err)
	}
}

// Without the key (or the database) a page from a source that reads
// through a connection says so and is stopped; a repository's page with no
// code host to ask whether it is public is stopped too.
func TestConfluencePageStoppedWithoutWhatItNeeds(t *testing.T) {
	t.Parallel()
	page := store.StoredReference{Level: store.RefLevelOrganization, Repo: "acme/github.com:5",
		Reference: agentrules.Reference{Source: "confluence", Address: "ENG:7", Title: "Rules"}}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rr := newReferenceReader(func() *store.DB { return nil }, nil, log)
	if r, _ := rr.readReference(context.Background(), page); r.Err == nil || !r.Stop || !strings.Contains(r.Err.Error(), "MERGEPACE_TOKEN_KEY") {
		t.Errorf("no key: %+v", r)
	}
	sealer, err := secret.NewSealer("confluence test key: thirty-two characters or more")
	if err != nil {
		t.Fatal(err)
	}
	rr.readDocsThrough(sealer, nil)
	repoPage := page
	repoPage.Level, repoPage.Repo = store.RefLevelRepository, "acme/app"
	if r, _ := rr.readReference(context.Background(), repoPage); r.Err == nil || !r.Stop || !strings.Contains(r.Err.Error(), "public") {
		t.Errorf("no code host: %+v", r)
	}
	if r, _ := rr.readReference(context.Background(), page); r.Err == nil || r.Stop {
		t.Errorf("no database: %+v; want a failed read, tried again later", r)
	}
}

// A source that refuses the sign-in (a token that ran out) is saved on the
// connection with its time, and the page keeps its pin, still served; the
// next read that works ends it.
func TestConfluenceRefusedSignInKeepsTheText(t *testing.T) {
	t.Parallel()
	cf := newConfluenceRead(t)
	ctx := context.Background()
	cf.rr.look(ctx)
	refs, err := cf.db.References(ctx, store.RefLevelOrganization, cf.at)
	if err != nil || len(refs) != 1 || refs[0].Pin != "3" {
		t.Fatalf("first read: %+v, %v", refs, err)
	}
	read := func(at time.Time) store.StoredReference {
		t.Helper()
		r, ok, err := cf.db.ReadReference(ctx, refs[0].ID, cf.rr.readReference, nil, referenceNext(at), at, true)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		return r
	}
	conn := func() store.Connection {
		t.Helper()
		c, _, err := cf.db.LevelConnection(ctx, docconnect.Level, cf.ws, "confluence")
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	cf.refuse.Store(true)
	refusedAt := cf.now.Add(time.Hour)
	cf.rr.now = func() time.Time { return refusedAt }
	r := read(refusedAt)
	if r.Served() != "3" || r.PinnedText != "Be kind." || r.State != agentrules.StateUnreadable || !strings.Contains(r.Problem, "refused Mergepace's sign-in") {
		t.Fatalf("refused: %+v", r.Pinned)
	}
	if c := conn(); !c.Refused() || !c.RefusedAt.Equal(refusedAt) {
		t.Fatalf("the connection isn't refused since %v: %v", refusedAt, c.RefusedAt)
	}
	cf.refuse.Store(false)
	works := refusedAt.Add(time.Hour)
	cf.rr.now = func() time.Time { return works }
	if r := read(works); r.Served() != "3" || r.Problem != "" {
		t.Fatalf("works again: %+v", r.Pinned)
	}
	if c := conn(); c.Refused() {
		t.Fatalf("still refused after a read that works: %v", c.RefusedAt)
	}
}
