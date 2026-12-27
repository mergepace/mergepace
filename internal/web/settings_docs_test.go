package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/github"
)

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// teamSite is settingsSite whose git host also lists the repository's files
// (docs/, internal/, cmd/ and a dot-folder), counting those reads.
func teamSite(t *testing.T) (*httptest.Server, *Server, *atomic.Int64) {
	t.Helper()
	host := fakeHost(t)
	t.Cleanup(host.Close)
	var trees atomic.Int64
	front := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app/branches/main" {
			io.WriteString(w, `{"commit":{"sha":"c1"}}`)
			return
		}
		if r.URL.Path == "/repos/acme/app/git/trees/c1" {
			trees.Add(1)
			io.WriteString(w, `{"tree":[{"path":"README.md"},{"path":"cmd"},{"path":"cmd/main.go"},{"path":"docs/a.md"},{"path":".github/x.yml"},{"path":"internal/a/b.go"},{"path":"internal/c.go"}],"truncated":false}`)
			return
		}
		githubtest.Proxy(host).ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	site, app := settingsSite(t)
	app.GitHub = &github.Client{BaseURL: front.URL, HTTP: githubtest.HTTP(front)}
	return site, app, &trees
}
