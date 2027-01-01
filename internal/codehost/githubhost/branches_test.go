package githubhost

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/github"
)

// The branch reads go through the GitHub client: the list, a branch's head
// (gone is codehost.ErrNotFound) and whether its head merged.
func TestAdapterBranches(t *testing.T) {
	t.Parallel()
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch p := strings.TrimPrefix(r.URL.Path, "/repos/acme/app"); p {
		case "":
			io.WriteString(w, `{"id":42,"full_name":"acme/app","default_branch":"main","owner":{"login":"acme","id":7,"type":"Organization"}}`)
		case "/branches":
			io.WriteString(w, `[{"name":"main","commit":{"sha":"m1"},"protected":true},{"name":"feat/1-x","commit":{"sha":"f1"},"protected":false}]`)
		case "/git/ref/heads/feat/1-x":
			io.WriteString(w, `{"ref":"refs/heads/feat/1-x","object":{"sha":"f2"}}`)
		case "/pulls":
			io.WriteString(w, `[{"merged_at":"2026-12-01T00:00:00Z","head":{"sha":"f1"}}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	a := NewAdapter(&github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}, "github", "", "")
	ctx := context.Background()
	repo, err := a.Repo(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	list, more, err := a.Branches(ctx, repo.ID, 10)
	if err != nil || more || len(list) != 2 || list[0] != (codehost.Branch{Name: "main", Head: "m1", Protected: true}) || list[1].Protected {
		t.Fatalf("Branches: %+v %v %v", list, more, err)
	}
	if h, err := a.BranchHead(ctx, repo.ID, "feat/1-x"); err != nil || h != "f2" {
		t.Errorf("BranchHead: %q %v", h, err)
	}
	if _, err := a.BranchHead(ctx, repo.ID, "feat/2-gone"); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("a branch that is gone: %v, want codehost.ErrNotFound", err)
	}
	if ok, err := a.MergedAt(ctx, repo.ID, "feat/1-x", "f1"); err != nil || !ok {
		t.Errorf("MergedAt: %v %v", ok, err)
	}
	// A client without the reads says so, and a repository it never read
	// is an error, never a guess.
	if _, _, err := NewAdapter(&fakeAPI{}, "gh", "", "").Branches(ctx, repo.ID, 10); !errors.Is(err, codehost.ErrUnsupported) {
		t.Errorf("a client without branch reads: %v, want codehost.ErrUnsupported", err)
	}
	if _, _, err := a.Branches(ctx, "999", 10); err == nil {
		t.Error("a repository the adapter doesn't know was listed")
	}
}
