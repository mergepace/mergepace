package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/store"
)

// #1808 item 2: a payload time a little ahead (clocks differ) still acts.
func TestWebhookRecentAllowsSmallClockSkew(t *testing.T) {
	t.Parallel()

	p := webhookPayload{Issue: &webhookIssue{}}
	now := time.Now()
	for _, c := range []struct {
		at   time.Time
		want bool
	}{
		{now, true},
		{now.Add(hookAheadMax - time.Minute), true},
		{now.Add(hookAheadMax + time.Minute), false},
		{now.Add(-hookRecentFor + time.Minute), true},
		{now.Add(-hookRecentFor - time.Minute), false},
	} {
		p.Issue.UpdatedAt = json.RawMessage(`"` + stamp(c.at) + `"`)
		if got := p.recent("issues", now); got != c.want {
			t.Errorf("updated_at %s from now: recent %v, want %v", c.at.Sub(now).Round(time.Minute), got, c.want)
		}
	}
}

// dbSeen is the launcher store with a real database's list of webhook
// deliveries claimed.
type dbSeen struct {
	*fakeLaunchers
	db *store.DB
}

func (d dbSeen) ClaimWebhookSeen(ctx context.Context, key string, now time.Time) (bool, error) {
	return d.db.ClaimWebhookSeen(ctx, key, now)
}

func (d dbSeen) ForgetWebhookSeen(ctx context.Context, key string, now time.Time) error {
	return d.db.ForgetWebhookSeen(ctx, key, now)
}

func (d dbSeen) DoneWebhookSeen(ctx context.Context, key string, now time.Time) error {
	return d.db.DoneWebhookSeen(ctx, key, now)
}

// #1819, with the shared list in memory (a fake database).
func TestWebhookClaimLeftByStoppedCopy(t *testing.T) {
	t.Parallel()
	claimLeftByStoppedCopy(t, newSeenLaunchers())
}

// #1819, on a real database. Needs MERGEPACE_TEST_DATABASE_URL (CI sets
// it); skipped without it.
func TestWebhookClaimLeftByStoppedCopyShared(t *testing.T) {
	t.Parallel()
	claimLeftByStoppedCopy(t, dbSeen{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, db: sharedDB(t)})
}

// claimLeftByStoppedCopy: a delivery another server copy claimed and then
// stopped on (never given back nor marked handled) reads as handled while
// the claim is fresh; a redelivery after store.WebhookClaimFor acts, and
// once it has, the delivery is never taken over again.
func claimLeftByStoppedCopy(t *testing.T, st interface {
	LauncherStore
	WebhookSeenStore
}) {
	t.Helper()
	app, srv := boardServer(t)
	app.Launch.Store = st
	start := time.Now()
	var clock atomic.Int64
	clock.Store(start.UnixNano())
	app.Now = func() time.Time { return time.Unix(0, clock.Load()) }
	held := func() bool { return len(app.Router.Leases.AllActive(time.Now())) == 1 }
	app.Router.Leases.Grant("acme/app", "a1", "#7", []string{"p/**"}, time.Hour, start)
	body := `{"action":"closed","repository":{"full_name":"acme/app"},"issue":{"number":7,"updated_at":"` + stamp(start) + `"}}`
	// The copy that stopped claimed it and went no further.
	if ok, err := st.ClaimWebhookSeen(context.Background(), webhookKey("issues", []byte(body)), start); err != nil || !ok {
		t.Fatalf("the stopped copy's claim: %v %v", ok, err)
	}
	clock.Store(start.Add(time.Minute).UnixNano())
	if code, text := deliverBody(t, srv.URL, "issues", body); code != http.StatusOK || text != "Already handled." || !held() {
		t.Fatalf("while the claim is fresh: %d %q, held %v; want 200 Already handled. and still held", code, text, held())
	}
	clock.Store(start.Add(store.WebhookClaimFor + time.Minute).UnixNano())
	if code, text := deliverBody(t, srv.URL, "issues", body); code != http.StatusNoContent || held() {
		t.Fatalf("redelivered after the claim ran out: %d %q, held %v; want 204 and released", code, text, held())
	}
	// The handled mark is saved after the answer (doneWebhook): wait for
	// it, as another copy would only see the delivery later (#2099).
	app.waitDone()
	// Handled: another copy (nothing in its memory) never takes it over.
	other, srv2 := boardServer(t)
	other.Launch.Store = st
	other.Now = func() time.Time { return start.Add(time.Hour) }
	other.Router.Leases.Grant("acme/app", "a1", "#7", []string{"p/**"}, time.Hour, start)
	if code, text := deliverBody(t, srv2.URL, "issues", body); code != http.StatusOK || text != "Already handled." {
		t.Fatalf("handled, sent again an hour later: %d %q; want 200 Already handled.", code, text)
	}
	if len(other.Router.Leases.AllActive(time.Now())) != 1 {
		t.Fatal("a handled delivery acted again")
	}
}

// #1808 item 1, with the shared list in memory (a fake database).
func TestWebhookClaimedBeforeHandled(t *testing.T) {
	t.Parallel()
	db := newSeenLaunchers()
	claimedBeforeHandled(t, db, db)
}

// #1808 item 1, with two server copies on one real database. Needs
// MERGEPACE_TEST_DATABASE_URL (CI sets it); skipped without it.
func TestWebhookClaimedBeforeHandledShared(t *testing.T) {
	t.Parallel()
	db := sharedDB(t)
	claimedBeforeHandled(t, dbSeen{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, db: db},
		dbSeen{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, db: db})
}

// claimedBeforeHandled: of two server copies (on st1 and st2, one shared
// list) given the same delivery while the first is still handling it, the
// second answers "Already handled." at once and does nothing; a delivery
// whose handling failed is given back, so redelivering it, to either copy,
// acts.
func claimedBeforeHandled(t *testing.T, st1, st2 LauncherStore) {
	t.Helper()
	var reads atomic.Int32
	var mu sync.Mutex
	gate, broken := make(chan struct{}), false
	asked := make(chan struct{}) // closed when the first read reaches GitHub
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if reads.Add(1) == 1 {
			close(asked)
		}
		mu.Lock()
		g, b := gate, broken
		mu.Unlock()
		select {
		case <-g:
		case <-time.After(10 * time.Second):
		}
		if b {
			http.Error(w, "boom", http.StatusBadGateway)
			return
		}
		http.NotFound(w, r) // gone: the delivery acts
	}))
	t.Cleanup(gh.Close)
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	copyOn := func(st LauncherStore) *httptest.Server {
		app, err := New(client, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		app.WebhookSecret = "s3cret"
		app.Launch.Store = st
		srv := serveApp(t, app)
		return srv
	}
	srv1, srv2 := copyOn(st1), copyOn(st2)

	body := `{"action":"deleted","repository":{"full_name":"acme/app"}}`
	first := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, srv1.URL+"/webhooks/github", strings.NewReader(body))
		req.Header.Set("X-GitHub-Event", "repository")
		req.Header.Set("X-GitHub-Delivery", "d-first")
		req.Header.Set("X-Hub-Signature-256", sign("s3cret", body))
		resp, err := webhookClient.Do(req)
		if err != nil {
			first <- 0
			return
		}
		resp.Body.Close()
		first <- resp.StatusCode
	}()
	select {
	case <-asked:
	case <-t.Context().Done():
		t.Fatal("the first copy never asked GitHub")
	}
	// The first copy is handling it: the second does nothing.
	if code, text := deliverBody(t, srv2.URL, "repository", body); code != http.StatusOK || text != "Already handled." {
		t.Fatalf("second copy while the first handles it: %d %q; want 200 Already handled.", code, text)
	}
	mu.Lock()
	close(gate)
	mu.Unlock()
	if code := <-first; code != http.StatusNoContent {
		t.Fatalf("first copy: %d; want 204", code)
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("GitHub read %d times; want once (the second copy acted too)", n)
	}

	// Handling fails: the claim is given back.
	other := `{"action":"deleted","repository":{"full_name":"acme/other"}}`
	mu.Lock()
	broken = true
	mu.Unlock()
	if code, _ := deliverBody(t, srv1.URL, "repository", other); code != http.StatusServiceUnavailable {
		t.Fatalf("GitHub failing: %d; want 503", code)
	}
	mu.Lock()
	broken = false
	mu.Unlock()
	if code, text := deliverBody(t, srv2.URL, "repository", other); code != http.StatusNoContent {
		t.Fatalf("redelivered to the other copy: %d %q; want 204", code, text)
	}
	mu.Lock()
	broken = true
	mu.Unlock()
	third := `{"action":"deleted","repository":{"full_name":"acme/third"}}`
	if code, _ := deliverBody(t, srv1.URL, "repository", third); code != http.StatusServiceUnavailable {
		t.Fatalf("GitHub failing: %d; want 503", code)
	}
	mu.Lock()
	broken = false
	mu.Unlock()
	if code, text := deliverBody(t, srv1.URL, "repository", third); code != http.StatusNoContent {
		t.Fatalf("redelivered to the same copy: %d %q; want 204", code, text)
	}
	if code, text := deliverBody(t, srv2.URL, "repository", third); code != http.StatusOK || text != "Already handled." {
		t.Fatalf("handled, sent again: %d %q; want 200 Already handled.", code, text)
	}
}

// #1808 item 1: while a claim can't be saved, the delivery changes nothing
// and says when to try again.
func TestWebhookClaimNotSavedChangesNothing(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	db := newSeenLaunchers()
	db.setDown(true)
	app.Launch.Store = db
	app.Router.Leases.Grant("acme/app", "a1", "#7", []string{"p/**"}, time.Hour, time.Now())
	body := `{"action":"closed","repository":{"full_name":"acme/app"},"issue":{"number":7,"updated_at":"` + stamp(time.Now()) + `"}}`
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/webhooks/github", strings.NewReader(body))
	req.Header.Set("X-GitHub-Event", "issues")
	req.Header.Set("X-Hub-Signature-256", sign("s3cret", body))
	resp, err := webhookClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("claim not saved: %d, Retry-After %q; want 503 with Retry-After", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	if len(app.Router.Leases.AllActive(time.Now())) != 1 {
		t.Fatal("a delivery whose claim couldn't be saved released a claim")
	}
	if app.hooksSeen().has(webhookKey("issues", []byte(body)), time.Now()) {
		t.Fatal("this copy remembers a delivery it didn't handle")
	}
}

// #1808 item 1: a claim given back in memory can be claimed again, and
// isn't listed twice.
func TestSeenHooksClaimForget(t *testing.T) {
	t.Parallel()

	var h seenHooks
	now := time.Now()
	if !h.claim("k", now) || h.claim("k", now) {
		t.Fatal("claimed twice, or not at all")
	}
	h.forget("k")
	if h.has("k", now) || !h.claim("k", now) {
		t.Fatal("a claim given back can't be claimed again")
	}
	if len(h.order) != 1 {
		t.Fatalf("listed %d times; want once", len(h.order))
	}
}

// #1808 item 3: each repository of an installation delivery is confirmed
// with GitHub, not only the first: an old body listing a repository the
// app still reaches next to one it doesn't frees only the second. A read
// that fails changes nothing for its repository, and the delivery answers
// 503 so a redelivery tries it again.
func TestWebhookInstallationConfirmsEachRepository(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	reached := map[string]bool{"acme/app": true}
	broken := map[string]bool{"acme/flaky": true}
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		repo := strings.TrimPrefix(r.URL.Path, "/repos/")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case broken[repo]:
			http.Error(w, "boom", http.StatusBadGateway)
		case reached[repo]:
			fmt.Fprintf(w, `{"id":5,"full_name":%q}`, repo)
		default:
			http.NotFound(w, r)
		}
	}))
	defer gh.Close()
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app, err := New(client, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.WebhookSecret = "s3cret"
	db := newOrgReposDB(10, "acme/gone", "acme/app", "acme/flaky")
	app.Launch.Store = db
	srv := serveApp(t, app)
	removed := func(repo string) bool { _, ok := app.removedAt(repo); return ok }

	body := `{"action":"deleted","installation":{"id":5},"repositories":[{"full_name":"acme/gone"},{"full_name":"acme/app"}]}`
	if code, text := deliverBody(t, srv.URL, "installation", body); code != http.StatusNoContent {
		t.Fatalf("mixed list: %d %q; want 204", code, text)
	}
	if !removed("acme/gone") || db.has("acme/gone") {
		t.Fatal("the repository GitHub no longer serves wasn't freed")
	}
	if removed("acme/app") || !db.has("acme/app") {
		t.Fatal("a repository the app still reaches was freed")
	}

	// A failed read: the others still count; 503, and a redelivery acts.
	body = `{"action":"removed","installation":{"id":5},"repositories_removed":[{"full_name":"acme/flaky"},{"full_name":"acme/gone2"}]}`
	if code, _ := deliverBody(t, srv.URL, "installation_repositories", body); code != http.StatusServiceUnavailable {
		t.Fatalf("one read failed: %d; want 503", code)
	}
	if removed("acme/flaky") || !db.has("acme/flaky") || !removed("acme/gone2") {
		t.Fatalf("one read failed: flaky removed %v, held %v; gone2 removed %v", removed("acme/flaky"), db.has("acme/flaky"), removed("acme/gone2"))
	}
	mu.Lock()
	broken["acme/flaky"] = false
	mu.Unlock()
	if code, text := deliverBody(t, srv.URL, "installation_repositories", body); code != http.StatusNoContent || !removed("acme/flaky") || db.has("acme/flaky") {
		t.Fatalf("redelivered: %d %q, flaky removed %v", code, text, removed("acme/flaky"))
	}

	// Added and removed at once: each confirmed on its own.
	mu.Lock()
	reached["acme/gone"] = true
	mu.Unlock()
	body = `{"action":"added","installation":{"id":5},"repositories_added":[{"full_name":"acme/gone"}],"repositories_removed":[{"full_name":"acme/app"}]}`
	if code, text := deliverBody(t, srv.URL, "installation_repositories", body); code != http.StatusNoContent {
		t.Fatalf("added and removed: %d %q; want 204", code, text)
	}
	if removed("acme/gone") || removed("acme/app") {
		t.Fatalf("added and removed: gone removed %v (want false), app removed %v (want false: GitHub still serves it)", removed("acme/gone"), removed("acme/app"))
	}
}
