package gitlab

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

// Without a token a public project reads, and no call carries one. GitLab
// answers /namespaces only to people signed in, so a subgroup's owner is
// read as a group.
func TestAnonymousReadsAPublicProject(t *testing.T) {
	t.Parallel()
	answers := map[string]string{
		"/projects/top%2Fsub%2Fapp": `{"id":101,"path_with_namespace":"top/sub/app","default_branch":"main","visibility":"public","namespace":{"id":12,"kind":"group","path":"sub","full_path":"top/sub","parent_id":11}}`,
		"/groups/top":               `{"id":11,"path":"top","full_path":"top","parent_id":null}`,
		"/projects/101/pipelines": `[{"id":7,"ref":"main","status":"failed","source":"push","created_at":"2026-11-21T10:00:00Z","updated_at":"2026-11-21T10:05:00Z"},
			{"id":8,"ref":"main","status":"success","source":"push","name":"Nightly","created_at":"2026-11-21T11:00:00Z","updated_at":"2026-11-21T11:05:00Z"}]`,
		"/projects/101/repository/files/a%2FCODEOWNERS/raw": "* @team",
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := r.Header.Get("Authorization"); h != "" {
			t.Errorf("%s carries %q; want no token", r.URL.Path, h)
		}
		body, ok := answers[strings.TrimPrefix(r.URL.EscapedPath(), "/api/v4")]
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	a, err := New(Config{ID: "gl", BaseURL: srv.URL, Anonymous: true, TLS: &tls.Config{RootCAs: pool}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	r, err := a.Repo(ctx, "top/sub/app")
	if err != nil || r.ID != "101" || r.OwnerID != "11" || r.Visibility != codehost.Public {
		t.Fatalf("Repo = %+v, %v; want 101 owned by 11, public", r, err)
	}
	day := time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)
	runs, err := a.RunsBetween(ctx, r.ID, "", day, day.AddDate(0, 0, 1))
	if err != nil || len(runs) != 2 {
		t.Fatalf("runs = %+v, %v; want 2", runs, err)
	}
	// One name for a project's pipelines: replay tells workflows apart by it.
	if runs[0].Name != "Pipeline" || runs[1].Name != "Nightly" || runs[0].Created.IsZero() {
		t.Errorf("names %q and %q, created %v", runs[0].Name, runs[1].Name, runs[0].Created)
	}
}
