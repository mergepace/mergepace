package apperrors

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/sign"
)

// fakeStore keeps the signatures seen and the reports saved in memory.
type fakeStore struct {
	mu       sync.Mutex
	seen     map[string]bool
	saved    []Report
	firstErr error // FirstRequest's answer, when set
	saveErr  error // SaveErrors' answer, when set
}

func (f *fakeStore) FirstRequest(_ context.Context, key, sig string, _, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.firstErr != nil {
		return false, f.firstErr
	}
	if f.seen[key+" "+sig] {
		return false, nil
	}
	f.seen[key+" "+sig] = true
	return true, nil
}

func (f *fakeStore) ForgetRequest(_ context.Context, key, sig string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.seen, key+" "+sig)
	return nil
}

func (f *fakeStore) SaveErrors(_ context.Context, _ string, reports []Report, _ time.Time) (int, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return 0, 0, f.saveErr
	}
	f.saved = append(f.saved, reports...)
	return len(reports), 0, nil
}

var errCantOpen = errors.New("can't open")

// hookTest is Hook with acme/app connected under the secret "s3cret",
// the store st and a fixed clock.
func hookTest(st *fakeStore, connErr error) (http.Handler, time.Time) {
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	return Hook(Deps{
		Tools: testTools(),
		Connection: func(_ context.Context, repo, _ string) (Connected, bool, error) {
			if connErr != nil {
				return Connected{}, false, connErr
			}
			return Connected{ID: "c-1", Secret: "s3cret"}, repo == "acme/app", nil
		},
		CantOpen: func(err error) bool { return errors.Is(err, errCantOpen) },
		Store: func() Store {
			if st == nil {
				return nil
			}
			return st
		},
		Blocked:    func(*http.Request) (bool, time.Duration) { return false, 0 },
		Failed:     func(*http.Request) (bool, time.Duration) { return true, 0 },
		Ready:      func() (string, bool) { return "", true },
		Now:        func() time.Time { return now },
		Log:        func() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) },
		ValidRepo:  func(repo string) bool { return strings.Count(repo, "/") == 1 },
		WriteErr:   func(w http.ResponseWriter, code int, msg string) { http.Error(w, msg, code) },
		WriteJSON:  func(w http.ResponseWriter, code int, _ any) { w.WriteHeader(code) },
		RetryAfter: func(wait time.Duration) string { return strconv.Itoa(int(wait / time.Second)) },
	}), now
}

// post sends body to h for acme/app, signed with the secret at at.
func post(h http.Handler, body string, at time.Time) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	mux.Handle(Route, h)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/errors/"+WebhookName+"/acme/app", strings.NewReader(body))
	sig, ts := sign.SignAt([]byte("s3cret"), []byte(body), at)
	req.Header.Set(SigHeader, sig)
	req.Header.Set(TimeHeader, ts)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

// When the errors can't be saved, the signature is forgotten, so the same
// request sent again is counted; past the connection's limit it answers
// 429; without a store, or with a secret this server can't open, 503.
func TestHookStoreFailures(t *testing.T) {
	t.Parallel()
	st := &fakeStore{seen: map[string]bool{}, saveErr: errors.New("database down")}
	h, now := hookTest(st, nil)
	body := `{"type":"E"}`
	if w := post(h, body, now); w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
		t.Fatalf("save failed: %d %s", w.Code, w.Body)
	}
	st.mu.Lock()
	st.saveErr = nil
	st.mu.Unlock()
	if w := post(h, body, now); w.Code != http.StatusOK || len(st.saved) != 1 {
		t.Fatalf("sent again: %d %s, saved %d", w.Code, w.Body, len(st.saved))
	}
	busy := &fakeStore{seen: map[string]bool{}, firstErr: ErrBusy}
	h, _ = hookTest(busy, nil)
	if w := post(h, body, now); w.Code != http.StatusTooManyRequests || len(busy.saved) != 0 {
		t.Fatalf("busy: %d %s", w.Code, w.Body)
	}
	h, _ = hookTest(nil, nil)
	if w := post(h, body, now); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "database") {
		t.Fatalf("no store: %d %s", w.Code, w.Body)
	}
	h, _ = hookTest(&fakeStore{seen: map[string]bool{}}, errCantOpen)
	if w := post(h, body, now); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "new secret") {
		t.Fatalf("can't open: %d %s", w.Code, w.Body)
	}
	h, _ = hookTest(&fakeStore{seen: map[string]bool{}}, errors.New("database down"))
	if w := post(h, body, now); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "database") {
		t.Fatalf("connection unread: %d %s", w.Code, w.Body)
	}
}

// testTools is the error tools of this package's tests: the signed webhook.
// The list of every tool Mergepace knows is tools.Tools.
func testTools() *integration.Registry[Tool] {
	var r integration.Registry[Tool]
	r.Register(Webhook{})
	return &r
}
