package github

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
)

func TestClosedAt(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/issues/1":
			io.WriteString(w, `{"closed_at":null}`)
		case "/repos/o/r/issues/2":
			io.WriteString(w, `{"closed_at":"2026-12-23T15:00:00Z"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	w := IssueWriter{C: &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}}
	if at, err := w.ClosedAt(context.Background(), "o", "r", 1); err != nil || !at.IsZero() {
		t.Errorf("open issue: %v, %v", at, err)
	}
	if at, err := w.ClosedAt(context.Background(), "o", "r", 2); err != nil || !at.Equal(time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)) {
		t.Errorf("closed issue: %v, %v", at, err)
	}
	if _, err := w.ClosedAt(context.Background(), "o", "r", 3); err == nil {
		t.Error("no error for an issue that can't be read")
	}
}
