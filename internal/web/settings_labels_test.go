package web

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// A saved urgent_label makes an issue with that label show the "Urgent" tag
// in Up next.
func TestUrgentLabelShowsInUpNext(t *testing.T) {
	t.Parallel()

	host := fakeHost(t)
	t.Cleanup(host.Close)
	proxy := githubtest.Proxy(host)
	front := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app/issues" {
			// The urgent label is read as its own list.
			if r.URL.Query().Get("labels") == "urgent" {
				io.WriteString(w, `[{"number":5,"title":"API","body":"Paths: api/openapi.yaml","author_association":"MEMBER"}]`)
				return
			}
			io.WriteString(w, `[{"number":5,"title":"API","body":"Paths: api/openapi.yaml","author_association":"MEMBER"},{"number":6,"title":"Web","body":"Paths: web/**","author_association":"MEMBER"}]`)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	client := &github.Client{BaseURL: front.URL, HTTP: githubtest.HTTP(front)}
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	store, _ := lease.Open("")
	app.Settings = &settings.Store{Base: cfg}
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, ConfigFor: byName(app.Settings), Now: time.Now}
	srv := serveApp(t, app)
	c := noFollow()

	if _, _, err := app.updateHeld(t.Context(), heldBy{}, "acme/app", func(st *settings.Settings) { st.UrgentLabel = "urgent" }); err != nil {
		t.Fatal(err)
	}
	code, body := get(t, c, srv.URL+"/r/acme/app/live")
	if code != http.StatusOK || strings.Count(body, `<span class="ui-pill warn">Urgent</span>`) != 1 {
		t.Fatalf("Up next after saving urgent_label: %d, want one Urgent tag\n%s", code, body)
	}
}

// The Rules page reads the repository's labels once, not on every view.
func TestSettingsLabelsCached(t *testing.T) {
	t.Parallel()

	host := fakeHost(t)
	t.Cleanup(host.Close)
	var reads atomic.Int64
	counting := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app/labels" {
			reads.Add(1)
		}
		githubtest.Proxy(host).ServeHTTP(w, r)
	}))
	t.Cleanup(counting.Close)
	site, app := settingsSite(t)
	app.GitHub = &github.Client{BaseURL: counting.URL, HTTP: githubtest.HTTP(counting)}
	_ = site
	for i := 0; i < 3; i++ {
		if labels, ok := app.pickerLabels(t.Context(), "acme/app"); !ok || !slices.Contains(labels, "security") {
			t.Fatalf("view %d: labels not listed: %v %v", i+1, labels, ok)
		}
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("labels read %d times for 3 views, want 1", n)
	}
}

// countingLabels proxies the fake git host and counts the reads of the
// repository's labels. empty makes the repository have no labels.
func countingLabels(t *testing.T, empty bool) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	host := fakeHost(t)
	t.Cleanup(host.Close)
	var reads atomic.Int64
	front := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app/labels" {
			reads.Add(1)
			if empty {
				io.WriteString(w, `[]`)
				return
			}
		}
		githubtest.Proxy(host).ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	return front, &reads
}

// A repository with no labels is read as loaded: the page shows no
// "couldn't read" note, and the read is cached like any other.
func TestSettingsRepoWithNoLabels(t *testing.T) {
	t.Parallel()

	front, reads := countingLabels(t, true)
	site, app := settingsSite(t)
	app.GitHub = &github.Client{BaseURL: front.URL, HTTP: githubtest.HTTP(front)}
	_ = site
	for i := 0; i < 2; i++ {
		if labels, ok := app.pickerLabels(t.Context(), "acme/app"); !ok || len(labels) != 0 {
			t.Fatalf("view %d: a repository with no labels read as %v %v", i+1, labels, ok)
		}
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("labels read %d times for 2 views, want 1", n)
	}
}

// Two Servers don't share a label cache: each one reads the labels once.
func TestSettingsServersKeepSeparateLabelCaches(t *testing.T) {
	t.Parallel()

	frontA, readsA := countingLabels(t, false)
	frontB, readsB := countingLabels(t, false)
	siteA, appA := settingsSite(t)
	siteB, appB := settingsSite(t)
	appA.GitHub = &github.Client{BaseURL: frontA.URL, HTTP: githubtest.HTTP(frontA)}
	appB.GitHub = &github.Client{BaseURL: frontB.URL, HTTP: githubtest.HTTP(frontB)}
	_, _ = siteA, siteB
	if labels, ok := appA.pickerLabels(t.Context(), "acme/app"); !ok || !slices.Contains(labels, "security") {
		t.Fatalf("server A: labels not listed: %v", labels)
	}
	if labels, ok := appB.pickerLabels(t.Context(), "acme/app"); !ok || !slices.Contains(labels, "security") {
		t.Fatalf("server B: labels not listed: %v", labels)
	}
	if a, b := readsA.Load(), readsB.Load(); a != 1 || b != 1 {
		t.Fatalf("labels read %d times on server A and %d on server B, want 1 each", a, b)
	}
}
