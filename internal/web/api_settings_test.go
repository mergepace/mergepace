package web

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// While the repository's settings can't be read, a call is still news
// (#1193): the claim lasts the length it was last given, never the
// server's, and a claim whose length can't be told is left as it is.
func TestAPICallsAreNewsWhileSettingsUnknown(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	gh := fakeHost(t)
	defer gh.Close()
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	// A claim whose length can't be told (no grant, renewal or news time,
	// as an old or damaged saved claim may have) is kept in the file the
	// store opens.
	noLengthExpires := now.Add(time.Hour).UTC().Truncate(time.Second)
	file := filepath.Join(t.TempDir(), "leases.json")
	saved := fmt.Sprintf(`[{"id":"nolength","repo":"acme/app","agent":"builder-1","task":"#8","paths":["y/**"],"granted":"0001-01-01T00:00:00Z","expires":%q,"holder":"shared"}]`, noLengthExpires.Format(time.RFC3339))
	if err := os.WriteFile(file, []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := lease.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: func() time.Time { return now },
		ConfigFor: func(string) (config.Config, error) { return config.Config{}, settings.ErrRepoIDUnknown }}
	app.Now = func() time.Time { return now }
	app.APIToken = "secret"
	srv := serveApp(t, app)

	start := now.Add(-10 * time.Minute)
	own := 45 * time.Minute // not the server's claim length
	if own == app.Router.TTL() {
		t.Fatal("pick a length other than the server's")
	}
	l, _ := store.GrantBy("acme/app", "builder-1", "shared", "#9", []string{"x/**"}, own, start)
	call(t, "GET", srv.URL+"/api/v1/status?repo=acme/app&agent=builder-1", "secret", "")
	got, _ := store.Get(l.ID, now)
	if !got.LastSeen.Equal(now) || got.Expires.Sub(got.LastSeen) != own {
		t.Fatalf("after status: seen %v, lasting %v; want seen now and lasting %v", got.LastSeen, got.Expires.Sub(got.LastSeen), own)
	}
	// The claim with no length is left as it is: never the server's length.
	nl, ok := store.Get("nolength", now)
	if !ok || !nl.LastSeen.IsZero() || !nl.Expires.Equal(noLengthExpires) {
		t.Fatalf("claim with no length after status: found %v, seen %v, expires %v; want it unchanged (expires %v)", ok, nl.LastSeen, nl.Expires, noLengthExpires)
	}
}
