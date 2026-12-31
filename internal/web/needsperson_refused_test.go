package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/store"
)

// A workspace connection whose source refuses the sign-in is one Needs you
// item on its repositories' Today, however many documents it reads, with
// a link to its form on Settings › Workspace › Documents; only for a
// viewer who may change the repository's rules. A revoked connection, or
// one that works, is none.
func TestRefusedConnectionIsOneNeedsYouItem(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 25, 9, 12, 0, 0, time.UTC)
	conn := store.Connection{ID: "c-1", Level: docconnect.Level, LevelID: apiOrg.ID, Integration: "confluence",
		Scope: map[string]string{"spaces": "ENG\nOPS"}, MayServe: []string{"acme/app"}, SealedSecret: []byte("sealed"), RefusedAt: &since}
	revoked := store.Connection{ID: "c-2", Level: docconnect.Level, LevelID: apiOrg.ID, Integration: "notion", RefusedAt: &since}
	conns := &fakeConnections{rows: map[string]store.Connection{conn.ID: conn, revoked.ID: revoked}}
	site := func(perm string) func() []refusedNeed {
		o := newLevelPageSite(t)
		o.perm(perm)
		o.app.Connections = conns
		return func() []refusedNeed {
			t.Helper()
			r := o.signedIn(httptest.NewRequest(http.MethodGet, "/r/acme/app", nil))
			return refusedNeedsFor(context.Background(), o.app, r, "acme/app")
		}
	}
	if got := site("read")(); len(got) != 0 {
		t.Errorf("a reader sees %+v", got)
	}
	needs := site("admin")
	got := needs()
	if len(got) != 1 || got[0].Name != "confluence" || got[0].Link != "/w/acme/knowledge?open=d6&connect=confluence" {
		t.Fatalf("needs: %+v", got)
	}
	d := liveData{Repo: "acme/app", Refused: got}
	var rows []uiRow
	for _, row := range d.NeedRows() {
		if row.Title == "Sign in again: Confluence refused Mergepace's sign-in" {
			rows = append(rows, row)
		}
	}
	if len(rows) != 1 || rows[0].Action == nil || rows[0].Action.Label != "Sign in again" || rows[0].Action.Href != got[0].Link ||
		len(rows[0].Details) != 1 || rows[0].Details[0] != "Refused since Fri Dec 25, 09:12 UTC." {
		t.Fatalf("rows: %+v", rows)
	}

	conns.mu.Lock()
	conn.RefusedAt = nil
	conns.rows = map[string]store.Connection{conn.ID: conn, revoked.ID: revoked}
	conns.mu.Unlock()
	if got := needs(); len(got) != 0 {
		t.Errorf("working again: %+v", got)
	}
}

// The banner names a refused connection when it is the first item shown, and
// its order is the list's order.
func TestFirstNeedNamesRefusedConnection(t *testing.T) {
	t.Parallel()
	d := liveData{Repo: "acme/app", Refused: []refusedNeed{{Refused: docconnect.Refused{Name: "confluence"}, Link: "/w/acme/knowledge?open=d6&connect=confluence"}}}
	n := d.FirstNeed()
	if n == nil || n.Href != d.Refused[0].Link || n.Action != "Sign in again" {
		t.Fatalf("first %+v", n)
	}
	rows := d.NeedRows()
	if len(rows) == 0 || !strings.HasSuffix(rows[0].Title, n.Text) {
		t.Fatalf("banner %q, list %+v", n.Text, rows)
	}
}

// A connection that stopped because the person who signed in left the
// workspace is one Needs you item too, naming them, with Connect again;
// connecting again ends it.
func TestLeftConnectionIsOneNeedsYouItem(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	conn := store.Connection{ID: "c-1", Level: docconnect.Level, LevelID: apiOrg.ID, Integration: "googledocs",
		MayServe: []string{"acme/app"}, SignerLeftAt: &since, SignerLeft: "ana"}
	conns := &fakeConnections{rows: map[string]store.Connection{conn.ID: conn}}
	o := newLevelPageSite(t)
	o.perm("admin")
	o.app.Connections = conns
	needs := func() []refusedNeed {
		t.Helper()
		r := o.signedIn(httptest.NewRequest(http.MethodGet, "/r/acme/app", nil))
		return refusedNeedsFor(context.Background(), o.app, r, "acme/app")
	}
	got := needs()
	if len(got) != 1 || got[0].Link != "/w/acme/knowledge?open=d6&connect=googledocs" {
		t.Fatalf("needs: %+v", got)
	}
	d := liveData{Repo: "acme/app", Refused: got}
	rows := d.NeedRows()
	if len(rows) == 0 || rows[0].Title != "Connect again: Google Docs stopped: ana left the workspace" || rows[0].Action == nil ||
		rows[0].Action.Label != "Connect again" || rows[0].Details[0] != "Stopped Sat Dec 26, 09:00 UTC." {
		t.Fatalf("rows: %+v", rows)
	}
	if n := d.FirstNeed(); n == nil || n.Action != "Connect again" {
		t.Fatalf("first: %+v", n)
	}
	conns.mu.Lock()
	conn.SignerLeftAt, conn.SignerLeft, conn.SealedSecret = nil, "", []byte("sealed")
	conns.rows = map[string]store.Connection{conn.ID: conn}
	conns.mu.Unlock()
	if got := needs(); len(got) != 0 {
		t.Errorf("connected again: %+v", got)
	}
}
