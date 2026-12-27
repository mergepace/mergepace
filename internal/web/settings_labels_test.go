package web

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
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

// Saving urgent_label on the Settings page makes an issue with that label
// show the "Urgent" tag in Up next.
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

	form := goodForm()
	form.Set("urgent_label", "urgent")
	if resp, body := sendForm(t, c, srv.URL, form); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d %s", resp.StatusCode, body)
	}
	code, body := get(t, c, srv.URL+"/r/acme/app/live")
	if code != http.StatusOK || strings.Count(body, `<span class="ui-pill warn">Urgent</span>`) != 1 {
		t.Fatalf("Up next after saving urgent_label: %d, want one Urgent tag\n%s", code, body)
	}
}

// After a failed settings save the Rules tab still shows whether GitHub
// enforces the check.
func TestFailedSaveShowsRequireState(t *testing.T) {
	t.Parallel()

	srv, _, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "write" // not an admin: the save is refused
	h.mu.Unlock()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/settings", strings.NewReader(url.Values{"action": {"save"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(b), "It isn&#39;t required yet") && !strings.Contains(string(b), "It isn't required yet") {
		t.Fatalf("failed save: %d, want 403 with the require state:\n%s", resp.StatusCode, b)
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
	c := noFollow()
	for i := 0; i < 3; i++ {
		if _, body := get(t, c, site.URL+"/r/acme/app/rules?open=more"); !strings.Contains(body, `<option value="security">`) {
			t.Fatalf("view %d: labels not listed:\n%s", i+1, body)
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
	c := noFollow()
	for i := 0; i < 2; i++ {
		if _, body := get(t, c, site.URL+"/r/acme/app/rules?open=more"); strings.Contains(body, "couldn't read this repository's labels") {
			t.Fatalf("view %d: a repository with no labels shows the read error:\n%s", i+1, body)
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
	c := noFollow()
	if _, body := get(t, c, siteA.URL+"/r/acme/app/rules?open=more"); !strings.Contains(body, `<option value="security">`) {
		t.Fatalf("server A: labels not listed:\n%s", body)
	}
	if _, body := get(t, c, siteB.URL+"/r/acme/app/rules?open=more"); !strings.Contains(body, `<option value="security">`) {
		t.Fatalf("server B: labels not listed:\n%s", body)
	}
	if a, b := readsA.Load(), readsB.Load(); a != 1 || b != 1 {
		t.Fatalf("labels read %d times on server A and %d on server B, want 1 each", a, b)
	}
}
