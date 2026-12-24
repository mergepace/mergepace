package route

import (
	"context"
	"testing"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/listcache"
)

// With the merged pull requests' files full of one organization's entries,
// another organization's are kept, so its next lookup reads nothing (#3508).
func TestMergedFilesEvictPerOrganization(t *testing.T) {
	t.Parallel()
	f := baseFake()
	f.files = map[int][]string{1: {"a.go"}, 2: {"b.go"}, 3: {"c.go"}}
	cf := &countFake{fake: f}
	r := newRouter(t, f)
	r.Src = cf
	r.merged = listcache.NewLRU[string, []string](3, 3, repoOwner)
	r.merged.Put("acme/app#1", []string{"a.go"})
	r.merged.Put("big/one#1", nil)
	r.merged.Put("big/two#2", nil)
	ctx := context.Background()
	if _, err := r.mergedFiles(ctx, "Big/Three", github.PullRequest{Number: 3}.Neutral()); err != nil {
		t.Fatal(err)
	}
	cf.took()
	got, err := r.mergedFiles(ctx, "acme/app", github.PullRequest{Number: 1}.Neutral())
	if err != nil || len(got) != 1 || got[0] != "a.go" {
		t.Fatalf("files = %v, %v", got, err)
	}
	if n := cf.took(); len(n) != 0 {
		t.Fatalf("another organization's files were read again: %v", n)
	}
	if _, ok := r.merged.Get("big/one#1"); ok {
		t.Fatal("the busiest organization's oldest entry was kept")
	}
	if _, ok := r.merged.Get("big/three#3"); !ok || r.merged.Len() != 3 {
		t.Fatalf("new entry missing or len = %d", r.merged.Len())
	}
}
