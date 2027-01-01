package deploy

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/sign"
)

// hookTest is Hook with fakes: one connected repository, acme/app, with
// secret "s3cret".
type hookTest struct {
	st     *fakePreviews
	fails  int
	saved  []string
	secret string
	h      http.Handler
}

func newHookTest() *hookTest {
	ht := &hookTest{st: &fakePreviews{}, secret: "s3cret"}
	ht.h = Hook(HookDeps{
		Secret: func(_ context.Context, repo string) (string, bool, error) {
			return ht.secret, repo == "acme/app" && ht.secret != "", nil
		},
		Store:   func() PreviewStore { return ht.st },
		Blocked: func(*http.Request) bool { return ht.fails >= 3 },
		Failed:  func(*http.Request) bool { ht.fails++; return ht.fails < 3 },
		Saved:   func(repo string) { ht.saved = append(ht.saved, repo) },
		ValidRepo: func(repo string) bool {
			return strings.Count(repo, "/") == 1 && !strings.HasPrefix(repo, "/") && !strings.HasSuffix(repo, "/")
		},
		Now: func() time.Time { return t0 },
		Log: slog.Default,
		WriteErr: func(w http.ResponseWriter, code int, msg string) {
			w.WriteHeader(code)
			io.WriteString(w, msg) //nolint:errcheck
		},
		WriteJSON: func(w http.ResponseWriter, code int, v any) {
			w.WriteHeader(code)
			json.NewEncoder(w).Encode(v) //nolint:errcheck
		},
	})
	return ht
}

// send posts body to repo's address, signed with secret at signed.
func (ht *hookTest) send(repo, body, secret string, signed time.Time) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	mux.Handle(HookRoute, ht.h)
	r := httptest.NewRequest(http.MethodPost, "/api/v1/previews/"+repo, strings.NewReader(body))
	sig, ts := sign.SignAt([]byte(secret), []byte(body), signed)
	r.Header.Set(SigHeader, sig)
	r.Header.Set(TimeHeader, ts)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

// A signed report of a ready preview is saved with its commit, and
// Mergepace never opens the address it is sent.
func TestHookSavesAndNeverOpens(t *testing.T) {
	t.Parallel()
	var opened atomic.Int32
	app := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { opened.Add(1) }))
	defer app.Close()
	ht := newHookTest()
	body := `{"commit":"` + head + `","state":"ready","url":"` + app.URL + `/","environment":"pr-7"}`
	w := ht.send("acme/app", body, "s3cret", t0)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"saved"`) {
		t.Fatalf("answer: %d %s", w.Code, w.Body)
	}
	p := ht.st.saved["acme/app@"+head]
	if p.Ready(head) != app.URL+"/" || p.Source != WebhookName || p.Environment != "pr-7" {
		t.Fatalf("saved: %+v", p)
	}
	if len(ht.saved) != 1 || ht.saved[0] != "acme/app" {
		t.Fatalf("the dispatcher wasn't woken: %v", ht.saved)
	}
	// The same report again changes nothing and wakes nobody.
	if w := ht.send("acme/app", body, "s3cret", t0); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"unchanged"`) || len(ht.saved) != 1 {
		t.Fatalf("again: %d %s %v", w.Code, w.Body, ht.saved)
	}
	if n := opened.Load(); n != 0 {
		t.Fatalf("Mergepace opened the preview %d times", n)
	}
}

// Every way a signature fails, and an address with no connection, answer
// the same, are counted against the sender, and save nothing.
func TestHookRefusesUnsigned(t *testing.T) {
	t.Parallel()
	body := `{"commit":"` + head + `","state":"ready","url":"https://pr-7.example.com"}`
	for name, send := range map[string]func(ht *hookTest) *httptest.ResponseRecorder{
		"wrong secret": func(ht *hookTest) *httptest.ResponseRecorder { return ht.send("acme/app", body, "other", t0) },
		"signed too early": func(ht *hookTest) *httptest.ResponseRecorder {
			return ht.send("acme/app", body, "s3cret", t0.Add(-WebhookWindow-time.Second))
		},
		"not connected": func(ht *hookTest) *httptest.ResponseRecorder { return ht.send("acme/other", body, "s3cret", t0) },
		"no secret (revoked)": func(ht *hookTest) *httptest.ResponseRecorder {
			ht.secret = ""
			return ht.send("acme/app", body, "", t0)
		},
	} {
		ht := newHookTest()
		w := send(ht)
		if w.Code != http.StatusUnauthorized || w.Body.String() != msgNotSigned || ht.fails != 1 || ht.st.saves != 0 {
			t.Errorf("%s: %d %q fails %d saves %d", name, w.Code, w.Body, ht.fails, ht.st.saves)
		}
	}
	// Too many bad signatures from one address: it waits.
	ht := newHookTest()
	for range 3 {
		ht.send("acme/app", body, "other", t0)
	}
	if w := ht.send("acme/app", body, "s3cret", t0); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Fatalf("blocked: %d", w.Code)
	}
}

// A signed body that isn't a usable report says what to send and saves
// nothing: an http address, one with a password, an older short commit.
func TestHookRefusesBadBody(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		`{"commit":"` + head + `","state":"ready","url":"http://pr-7.example.com"}`,
		`{"commit":"` + head + `","state":"ready","url":"https://me:pw@pr-7.example.com"}`,
		`{"commit":"abc1234","state":"ready","url":"https://pr-7.example.com"}`,
		`{"commit":"` + head + `","state":"ready"}`,
		`{"commit":"` + head + `","state":"gone"}`,
		`not json`,
		`{} {}`,
	} {
		ht := newHookTest()
		if w := ht.send("acme/app", body, "s3cret", t0); w.Code != http.StatusBadRequest || w.Body.String() != msgBody || ht.st.saves != 0 {
			t.Errorf("%s: %d %q", body, w.Code, w.Body)
		}
	}
}

// The webhook's Spec passes the integrations' checks, in its own area, and
// keeps one secret Mergepace makes.
func TestWebhookSpec(t *testing.T) {
	t.Parallel()
	spec := Webhook{}.Spec()
	if err := spec.Check(); err != nil {
		t.Fatal(err)
	}
	if spec.Area != AreaDeployTool || len(spec.Secrets) != 1 || spec.Secrets[0].Key != WebhookSecret || !spec.Secrets[0].Made {
		t.Fatalf("spec: %+v", spec)
	}
	var r integration.Registry[integration.Connectable]
	integration.RegisterConnectableIn(&r, Webhook{})
	if _, err := (Webhook{}).Test(context.Background(), integration.Connection{}); err == nil {
		t.Fatal("a connection with no secret tested fine")
	}
	if msg, err := (Webhook{}).Test(context.Background(), integration.Connection{Secrets: map[string]string{WebhookSecret: "s"}}); err != nil || msg == "" {
		t.Fatalf("test: %q %v", msg, err)
	}
}
