package github

import (
	"context"
	"net/http"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
)

func TestPullReviewComments(t *testing.T) {
	t.Parallel()
	c := fixedPathClient(t, "/repos/acme/app/pulls/7/reviews/99/comments",
		`[{"path":"b.go","line":3,"body":"later","created_at":"2026-12-02T00:00:00Z"},{"path":"a.go","line":9,"body":"first","created_at":"2026-12-01T00:00:00Z"}]`)
	got, err := c.PullReviewComments(context.Background(), "acme", "app", 7, 99)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Path != "a.go" || got[0].Line != 9 || got[0].Body != "first" || got[1].Path != "b.go" {
		t.Fatalf("comments %+v, want a.go:9 then b.go:3", got)
	}
}

// fixedPathClient is a client of a fake host that answers body on path only.
func fixedPathClient(t *testing.T, path, body string) *Client {
	t.Helper()
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(body))
	}))
	return &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
}
