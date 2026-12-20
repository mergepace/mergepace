package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
)

// #3163: a repository deleted, renamed or transferred, or the app removed
// from it, drops its kept ID at once (every name kept with its ID too, and
// a rename's new name), so a repository replaced under the same name is
// never served the old ID: the next use reads GitHub again. Other names
// stay kept, and a delivery that changes no ID drops nothing.
func TestWebhookDropsKeptRepoIDs(t *testing.T) {
	t.Parallel()

	inst := `"installation":{"id":7,"account":{"login":"acme","id":1}}`
	cases := []struct {
		name, event, body string
		dropped           []string // names whose kept ID must be gone
	}{
		{"repository deleted", "repository",
			`{"action":"deleted","repository":{"id":42,"full_name":"acme/app"},` + inst + `}`,
			[]string{"acme/app", "acme/was-app"}},
		{"repository renamed", "repository",
			`{"action":"renamed","repository":{"id":42,"full_name":"acme/new"},"changes":{"repository":{"name":{"from":"app"}}},` + inst + `}`,
			[]string{"acme/app", "acme/was-app", "acme/new"}},
		{"repository transferred", "repository",
			`{"action":"transferred","repository":{"id":42,"full_name":"other/app"},"changes":{"owner":{"from":{"organization":{"login":"acme"}}}},` + inst + `}`,
			[]string{"acme/app", "acme/was-app"}},
		{"installation deleted", "installation",
			`{"action":"deleted",` + inst + `,"repositories":[{"id":42,"full_name":"acme/app"}]}`,
			[]string{"acme/app", "acme/was-app"}},
		{"installation_repositories removed", "installation_repositories",
			`{"action":"removed",` + inst + `,"repositories_removed":[{"id":42,"full_name":"acme/app"}],"repositories_added":[]}`,
			[]string{"acme/app", "acme/was-app"}},
		{"installation_repositories added", "installation_repositories",
			`{"action":"added",` + inst + `,"repositories_added":[{"id":42,"full_name":"acme/app"}],"repositories_removed":[]}`,
			nil},
		{"repository edited", "repository",
			`{"action":"edited","repository":{"id":42,"full_name":"acme/app"},` + inst + `}`,
			nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gh := fakeHost(t)
			defer gh.Close()
			client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
			app, err := New(client, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatal(err)
			}
			app.WebhookSecret = "s3cret"
			// GitHub's answers: acme/was-app is an old name of acme/app
			// (GitHub still answers for it with the same ID), acme/new
			// held another repository's ID when it was read.
			ids := map[string]string{"acme/app": "42", "acme/was-app": "42", "acme/new": "99", "acme/keep": "5"}
			var down atomic.Bool
			now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
			app.RepoIDs = &github.RepoIDs{
				Now: func() time.Time { return now },
				Fetch: func(_ context.Context, owner, name string) (string, error) {
					if down.Load() {
						return "", errors.New("GitHub is down")
					}
					return ids[owner+"/"+name], nil
				},
			}
			ctx := context.Background()
			for repo, id := range ids {
				if got, err := app.RepoIDs.Current(ctx, repo); err != nil || got != id {
					t.Fatalf("%s: %q, %v; want %s", repo, got, err, id)
				}
			}
			// From here on any read fails: only kept IDs answer.
			down.Store(true)
			srv := serveApp(t, app)
			deliverBody(t, srv.URL, tc.event, tc.body)

			gone := map[string]bool{}
			for _, repo := range tc.dropped {
				gone[repo] = true
				if got, err := app.RepoIDs.Cached(repo); !errors.Is(err, github.ErrIDUnknown) {
					t.Errorf("%s still kept: %q, %v; want ErrIDUnknown", repo, got, err)
				}
				if got, err := app.RepoIDs.Current(ctx, repo); !errors.Is(err, github.ErrIDUnknown) {
					t.Errorf("%s served without reading GitHub: %q, %v", repo, got, err)
				}
			}
			for repo, id := range ids {
				if gone[repo] {
					continue
				}
				if got, err := app.RepoIDs.Cached(repo); err != nil || got != id {
					t.Errorf("%s dropped: %q, %v; want %s kept", repo, got, err, id)
				}
			}
		})
	}
}

// sharedDrops is the database the server copies share for dropped
// repository IDs (github.RepoIDDropStore), in memory.
type sharedDrops struct {
	mu    sync.Mutex
	drops []github.RepoIDDrop
	down  bool
}

func (d *sharedDrops) AddRepoIDDrops(_ context.Context, drops []github.RepoIDDrop) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down {
		return errors.New("connection refused")
	}
	d.drops = append(d.drops, drops...)
	return nil
}

func (d *sharedDrops) RepoIDDropsSince(context.Context, time.Time, int64, int) ([]github.RepoIDDrop, error) {
	return nil, nil
}

func (d *sharedDrops) DeleteRepoIDDropsBefore(context.Context, time.Time) error { return nil }

// #3163: with several server copies, the IDs a delivery drops are written
// for the other copies (the delivery's name, old name and ID). When they
// can't be, the delivery is forgotten here anyway and answers 503 so it is
// sent again, and nothing more changes; a delivery that drops nothing
// writes nothing.
func TestWebhookSharesDroppedRepoIDs(t *testing.T) {
	t.Parallel()
	inst := `"installation":{"id":7,"account":{"login":"acme","id":1}}`
	renamed := `{"action":"renamed","repository":{"id":42,"full_name":"acme/new"},"changes":{"repository":{"name":{"from":"app"}}},` + inst + `}`
	edited := `{"action":"edited","repository":{"id":42,"full_name":"acme/app"},` + inst + `}`
	setup := func(t *testing.T, down bool) (*Server, *sharedDrops, string) {
		gh := fakeHost(t)
		t.Cleanup(gh.Close)
		client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
		app, err := New(client, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		app.WebhookSecret = "s3cret"
		shared := &sharedDrops{down: down}
		app.RepoIDs = &github.RepoIDs{
			Fetch:  func(context.Context, string, string) (string, error) { return "42", nil },
			Shared: shared,
		}
		if _, err := app.RepoIDs.Current(context.Background(), "acme/app"); err != nil {
			t.Fatal(err)
		}
		srv := serveApp(t, app)
		return app, shared, srv.URL
	}

	t.Run("shared", func(t *testing.T) {
		t.Parallel()
		_, shared, url := setup(t, false)
		if code, text := deliverBody(t, url, "repository", edited); code >= 300 {
			t.Fatalf("edited: %d %s", code, text)
		}
		if len(shared.drops) != 0 {
			t.Fatalf("edited wrote %+v, want nothing", shared.drops)
		}
		if code, text := deliverBody(t, url, "repository", renamed); code >= 300 {
			t.Fatalf("renamed: %d %s", code, text)
		}
		var names, ids []string
		for _, d := range shared.drops {
			if d.Name != "" {
				names = append(names, d.Name)
			}
			if d.ID != "" {
				ids = append(ids, d.ID)
			}
		}
		if strings.Join(names, ",") != "acme/new,acme/app" || strings.Join(ids, ",") != "42" {
			t.Fatalf("written names %v, IDs %v; want acme/new,acme/app and 42", names, ids)
		}
	})
	t.Run("database down", func(t *testing.T) {
		t.Parallel()
		app, _, url := setup(t, true)
		code, text := deliverBody(t, url, "repository", renamed)
		if code != http.StatusServiceUnavailable || !strings.Contains(text, "Redeliver") {
			t.Fatalf("renamed with the database down: %d %q; want 503 asking for a redelivery", code, text)
		}
		if _, err := app.RepoIDs.Cached("acme/app"); !errors.Is(err, github.ErrIDUnknown) {
			t.Fatalf("acme/app on this copy: %v, want ErrIDUnknown (forgotten here anyway)", err)
		}
		if code, text := deliverBody(t, url, "repository", edited); code >= 300 {
			t.Fatalf("edited with the database down: %d %s; want it handled (nothing to share)", code, text)
		}
	})
}
