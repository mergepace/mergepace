package github_test

import (
	"cmp"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/github"
)

// CommitMessage reads a commit's date and whole message in one call, and
// CommitTime its date; a commit without a date is an error (#1473).
func TestCommitMessage(t *testing.T) {
	t.Parallel()
	commits := map[string]string{
		"abc": `{"message":"Save\n\nMergepace-Left-Out: .env (may hold a secret)","author":{"date":"2020-01-01T00:00:00Z"},"committer":{"date":"2026-12-28T09:00:00Z"}}`,
		"def": `{"message":"no date"}`,
	}
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := commits[strings.TrimPrefix(r.URL.Path, "/repos/acme/app/commits/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
		}
		io.WriteString(w, `{"commit":`+cmp.Or(c, "null")+`}`)
	}))
	c := &github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	want := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	at, msg, err := c.CommitMessage(context.Background(), "acme", "app", "abc")
	if err != nil || !at.Equal(want) || msg != "Save\n\nMergepace-Left-Out: .env (may hold a secret)" {
		t.Fatalf("%v %q %v", at, msg, err)
	}
	if at, err := c.CommitTime(context.Background(), "acme", "app", "abc"); err != nil || !at.Equal(want) {
		t.Fatalf("the time alone: %v %v", at, err)
	}
	for _, sha := range []string{"", "def", "gone"} {
		if _, _, err := c.CommitMessage(context.Background(), "acme", "app", sha); err == nil {
			t.Errorf("%q: no error", sha)
		}
	}
}
