package docconnect_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
	"github.com/mergepace/mergepace/internal/store"
)

// searchFake plays Confluence's search: the space ENG has the page
// "Secret plans" (7); down makes it fail.
type searchFake struct {
	f     *integrationtest.Fake
	mu    sync.Mutex
	calls int
	down  bool
}

func newSearchFake(t *testing.T) *searchFake {
	t.Helper()
	sf := &searchFake{f: integrationtest.Start(t, confluence(t).Spec())}
	sf.f.Serve(func(w http.ResponseWriter, r *http.Request) {
		sf.mu.Lock()
		sf.calls++
		down := sf.down
		sf.mu.Unlock()
		if down {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{map[string]any{"id": "7", "title": "Secret plans", "space": map[string]any{"key": "ENG"}}}})
	})
	return sf
}

func (sf *searchFake) count() int {
	sf.mu.Lock()
	defer sf.mu.Unlock()
	return sf.calls
}

func confluenceLister(t *testing.T) sources.Lister {
	t.Helper()
	l, ok := sources.ListerOf(confluence(t))
	if !ok {
		t.Fatal("confluence can't list")
	}
	return l
}

// pages lists through st with sf's token, each call's Use kept.
func pages(sf *searchFake, st *fakeStore) (*docconnect.Pages, *[]integration.Use) {
	var mu sync.Mutex
	var uses []integration.Use
	return &docconnect.Pages{Store: st, Client: sf.f.Client,
		Open: func(context.Context, store.Connection) (map[string]string, error) {
			return map[string]string{"token": sf.f.Secret}, nil
		},
		Guard: func(c store.Connection, forRepo string) *integration.Guard {
			return &integration.Guard{Spec: (&sources.Confluence{}).Spec(), Scope: c.Scope, MayServe: c.MayServe, For: forRepo, Test: forRepo == "",
				Log: func(_ context.Context, u integration.Use) { mu.Lock(); uses = append(uses, u); mu.Unlock() }}
		}}, &uses
}

func searchConn(sf *searchFake) store.Connection {
	return store.Connection{ID: "c-1", Level: docconnect.Level, LevelID: ws, Integration: "confluence",
		Options: map[string]string{"url": sf.f.URL + "/wiki"}, Scope: map[string]string{"spaces": "ENG"},
		MayServe: []string{appRepo}, SealedSecret: []byte("sealed")}
}

// A private repository the connection serves, and the workspace's own
// Rules, list the titles; the log of the calls holds none.
func TestPagesList(t *testing.T) {
	t.Parallel()
	sf := newSearchFake(t)
	st := &fakeStore{}
	st.put(searchConn(sf))
	p, uses := pages(sf, st)
	for _, place := range []docconnect.Place{{Workspace: ws, Repo: appRepo, Private: true}, {Workspace: ws}} {
		got := p.List(context.Background(), confluenceLister(t), place, "plans", 8)
		if got.Err != nil || len(got.Pages) != 1 || got.Pages[0] != (sources.Listed{Title: "Secret plans", Address: "ENG:7"}) {
			t.Fatalf("%+v: %+v", place, got)
		}
	}
	if len(*uses) != 2 || (*uses)[0].Reach.Entry != "ENG" || (*uses)[0].For != appRepo {
		t.Errorf("uses: %+v", *uses)
	}
	if s := fmt.Sprintf("%+v", *uses); strings.Contains(s, "Secret") || strings.Contains(s, "plans") {
		t.Errorf("a title or the words looked for are in the log: %s", s)
	}
}

// Anywhere a page may not go, nothing is asked of the service.
func TestPagesListFailsClosed(t *testing.T) {
	t.Parallel()
	sf := newSearchFake(t)
	noSecret, other := searchConn(sf), searchConn(sf)
	noSecret.SealedSecret = nil
	other.MayServe = []string{"acme/other"}
	for name, c := range map[string]struct {
		conn         *store.Connection
		place        docconnect.Place
		notConnected bool
	}{
		"public":        {&other, docconnect.Place{Workspace: ws, Repo: "acme/other"}, false},
		"not served":    {&other, docconnect.Place{Workspace: ws, Repo: appRepo, Private: true}, true},
		"no connection": {nil, docconnect.Place{Workspace: ws, Repo: appRepo, Private: true}, true},
		"no secret":     {&noSecret, docconnect.Place{Workspace: ws, Repo: appRepo, Private: true}, true},
		"no workspace":  {&other, docconnect.Place{Repo: appRepo, Private: true}, true},
	} {
		st := &fakeStore{}
		if c.conn != nil {
			st.put(*c.conn)
		}
		p, _ := pages(sf, st)
		got := p.List(context.Background(), confluenceLister(t), c.place, "", 8)
		if got.Pages != nil || got.Err == nil || got.NotConnected != c.notConnected {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if n := sf.count(); n != 0 {
		t.Errorf("%d calls made where no page may go", n)
	}
}

// A service that doesn't answer says so, offers the link, and shows none
// of its answer or the secret.
func TestPagesListServiceDown(t *testing.T) {
	t.Parallel()
	sf := newSearchFake(t)
	sf.down = true
	st := &fakeStore{}
	st.put(searchConn(sf))
	p, _ := pages(sf, st)
	got := p.List(context.Background(), confluenceLister(t), docconnect.Place{Workspace: ws, Repo: appRepo, Private: true}, "", 8)
	if got.Err == nil || got.NotConnected || !strings.Contains(got.Err.Error(), "Paste the page's link") || strings.Contains(got.Err.Error(), sf.f.Secret) {
		t.Errorf("%+v", got)
	}
}
