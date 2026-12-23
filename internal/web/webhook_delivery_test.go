package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

// TestWebhookClientOwnTransport keeps webhookClient off the shared default
// transport that closing any httptest server resets (#3197).
func TestWebhookClientOwnTransport(t *testing.T) {
	t.Parallel()
	tr, ok := webhookClient.Transport.(*http.Transport)
	if !ok || tr == nil || tr == http.DefaultTransport {
		t.Fatalf("webhookClient.Transport = %v, want its own *http.Transport", webhookClient.Transport)
	}
}

func TestWebhookRefreshesRouting(t *testing.T) {
	t.Parallel()

	var reads atomic.Int32
	inner := fakeHost(t)
	defer inner.Close()
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.RequestURI(), "/repos/acme/app/pulls?") && r.URL.Query().Get("state") == "open" {
			reads.Add(1)
		}
		resp, err := inner.Client().Get(inner.URL + r.URL.RequestURI())
		if err != nil {
			t.Error(err)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}))
	defer gh.Close()
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	store, _ := lease.Open("")
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: time.Now}
	app.WebhookSecret = "s3cret"
	srv := serveApp(t, app)

	ctx := context.Background()
	app.Router.Next(ctx, "acme/app", "a1")
	app.Router.Next(ctx, "acme/app", "a2")
	if reads.Load() != 1 {
		t.Fatalf("open PRs read %d times before the webhook, want 1 (cached)", reads.Load())
	}

	body := `{"action":"closed","repository":{"full_name":"Acme/App"},"pull_request":{"number":3,"closed_at":"` + stamp(time.Now()) + `"}}`
	if code := deliver(t, srv.URL, "pull_request", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("signed delivery got %d", code)
	}
	app.Router.Next(ctx, "acme/app", "a3")
	if reads.Load() != 2 {
		t.Fatalf("open PRs read %d times after the webhook, want 2", reads.Load())
	}
}

func TestWebhookRefusesBadDeliveries(t *testing.T) {
	t.Parallel()

	srv, done := apiServer(t, "")
	defer done()
	body := `{"action":"opened"}`
	// Webhooks off without a secret.
	if code := deliver(t, srv.URL, "ping", body, sign("x", body)); code != http.StatusServiceUnavailable {
		t.Fatalf("no secret: got %d, want 503", code)
	}

	gh := fakeHost(t)
	defer gh.Close()
	app, _ := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	app.WebhookSecret = "s3cret"
	app.UIToken = "pw" // the web password must not apply to webhooks
	s2 := serveApp(t, app)
	cases := []struct {
		name, sig string
		want      int
	}{
		{"unsigned", "", http.StatusUnauthorized},
		{"wrong secret", sign("nope", body), http.StatusUnauthorized},
		{"signed", sign("s3cret", body), http.StatusNoContent},
	}
	for _, c := range cases {
		if code := deliver(t, s2.URL, "ping", body, c.sig); code != c.want {
			t.Errorf("%s: got %d, want %d", c.name, code, c.want)
		}
	}
	if code := deliver(t, s2.URL, "ping", "not json", sign("s3cret", "not json")); code != http.StatusBadRequest {
		t.Errorf("junk body: got %d, want 400", code)
	}
	if code := deliver(t, s2.URL, "", body, sign("s3cret", body)); code != http.StatusUnauthorized {
		t.Errorf("no event name: got %d, want 401", code)
	}
	big := strings.Repeat("x", maxWebhookBody+1)
	if code := deliver(t, s2.URL, "ping", big, sign("s3cret", big)); code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized: got %d, want 413", code)
	}
}

// During a rotation a delivery signed with either the webhook secret or the
// old one (MERGEPACE_WEBHOOK_SECRET_OLD) is accepted; one signed with
// neither, or unsigned, is refused. Without an old secret only the current
// one works, and an old secret alone never turns webhooks on.
func TestWebhookAcceptsOldSecretDuringRotation(t *testing.T) {
	t.Parallel()
	gh := fakeHost(t)
	defer gh.Close()
	body := `{"action":"opened"}`
	for _, tc := range []struct {
		name, current, old string
		sig                string
		want               int
	}{
		{"rotation: new secret", "new-secret", "old-secret", sign("new-secret", body), http.StatusNoContent},
		{"rotation: old secret", "new-secret", "old-secret", sign("old-secret", body), http.StatusNoContent},
		{"rotation: neither", "new-secret", "old-secret", sign("other", body), http.StatusUnauthorized},
		{"rotation: unsigned", "new-secret", "old-secret", "", http.StatusUnauthorized},
		{"no old: current", "new-secret", "", sign("new-secret", body), http.StatusNoContent},
		{"no old: earlier secret", "new-secret", "", sign("old-secret", body), http.StatusUnauthorized},
		{"no old: empty-key signature", "new-secret", "", sign("", body), http.StatusUnauthorized},
		{"old alone: webhooks off", "", "old-secret", sign("old-secret", body), http.StatusServiceUnavailable},
	} {
		app, _ := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
		app.WebhookSecret = tc.current
		app.WebhookSecretOld = tc.old
		srv := serveApp(t, app)
		if code := deliver(t, srv.URL, "ping", body, tc.sig); code != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, code, tc.want)
		}
		srv.Close()
	}
}

// Slow requests without the secret take no slot: while more of them than
// there are slots are still sending, a signed delivery is worked on, and
// each slow one is cut off after webhookReadFor (#1629). It changes
// webhookReadFor, so it doesn't run in parallel.
func TestWebhookSlowUnsignedTakesNoSlot(t *testing.T) {
	oldReadFor := webhookReadFor
	t.Cleanup(func() { webhookReadFor = oldReadFor })
	webhookReadFor = 300 * time.Millisecond

	gh := fakeHost(t)
	defer gh.Close()
	app, _ := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	app.WebhookSecret = "s3cret"
	// The handler runs as soon as a request's headers are in, before its
	// body is read: count the slow requests as they arrive.
	var arrivals atomic.Int32
	allArrived := make(chan struct{})
	inner := app.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Hub-Signature-256") == "sha256="+strings.Repeat("0", 64) && arrivals.Add(1) == maxWebhookCalls+2 {
			close(allArrived)
		}
		inner.ServeHTTP(w, r)
	}))
	defer srv.Close()

	addr := strings.TrimPrefix(srv.URL, "http://")
	var conns []net.Conn
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()
	for range maxWebhookCalls + 2 {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
		// Headers that look right, then a body that never comes.
		fmt.Fprintf(c, "POST /webhooks/github HTTP/1.1\r\nHost: x\r\nX-GitHub-Event: ping\r\nX-Hub-Signature-256: sha256=%s\r\nContent-Length: 100\r\n\r\n{", strings.Repeat("0", 64))
	}
	select { // the slow requests reach the handler
	case <-allArrived:
	case <-t.Context().Done():
		t.Fatal("the slow requests never reached the handler")
	}

	body := `{"zen":"hi","repository":{"full_name":"acme/app"}}`
	if code := deliver(t, srv.URL, "ping", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("signed delivery while slow requests send: got %d, want 204", code)
	}
	if _, held := app.deliveryHold("acme/app"); held {
		t.Fatal("a delivery that wasn't dropped holds the brake")
	}
	for i, c := range conns {
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, err := io.ReadAll(c)
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			t.Fatalf("slow request %d wasn't cut off", i)
		}
	}
}

// busyApp is an app whose every webhook slot is taken, and a delivery sent
// straight to its handler, for tests on fake time (synctest).
func busyApp() (app *Server, send func(event, body, sig string) int) {
	app, _ = New(&github.Client{BaseURL: "http://unused.invalid"}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	app.WebhookSecret = "s3cret"
	for range cap(app.hooks) {
		app.hooks <- struct{}{}
	}
	h := app.Handler()
	return app, func(event, body, sig string) int {
		r := httptest.NewRequest(http.MethodPost, "/webhooks/github", strings.NewReader(body))
		r.Header.Set("X-GitHub-Event", event)
		r.Header.Set("X-Hub-Signature-256", sig)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
}

// A signed delivery dropped because every slot stayed busy holds the
// merges-per-hour brake for its repository only (#1629).
func TestWebhookDroppedDeliveryHoldsBrake(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		app, send := busyApp()
		body := `{"action":"closed","repository":{"full_name":"acme/app"}}`
		if code := send("pull_request", "not signed", sign("nope", "not signed")); code != http.StatusUnauthorized {
			t.Fatalf("unsigned while busy: got %d, want 401", code)
		}
		if _, held := app.deliveryHold("acme/app"); held {
			t.Fatal("an unsigned request holds the brake")
		}
		began := time.Now()
		if code := send("pull_request", body, sign("s3cret", body)); code != http.StatusServiceUnavailable {
			t.Fatalf("signed while busy: got %d, want 503", code)
		}
		if d := time.Since(began); d != webhookSlotWait {
			t.Fatalf("waited %v for a slot, want %v", d, webhookSlotWait)
		}
		if until, held := app.deliveryHold("Acme/App"); !held || until.Before(time.Now().Add(dropHeldFor-time.Minute)) {
			t.Fatalf("dropped delivery: hold %v until %v, want about an hour", held, until)
		}
		if _, held := app.deliveryHold("acme/other"); held {
			t.Fatal("another repository is held")
		}
	})
}

// A signed delivery that finds every slot busy waits for one, so a burst
// of updates isn't turned away and merging isn't held for an hour.
func TestWebhookWaitsForSlot(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		app, send := busyApp()
		time.AfterFunc(webhookSlotWait-time.Second, func() { <-app.hooks }) // work in a slot ends

		body := `{"zen":"hi","repository":{"full_name":"acme/app"}}`
		if code := send("ping", body, sign("s3cret", body)); code != http.StatusNoContent {
			t.Fatalf("signed while busy for a moment: got %d, want 204", code)
		}
		if _, held := app.deliveryHold("acme/app"); held {
			t.Fatal("a delivery that waited for its slot holds the brake")
		}
		if len(app.hooks) != cap(app.hooks)-1 {
			t.Fatal("the delivery kept its slot")
		}
	})
}
