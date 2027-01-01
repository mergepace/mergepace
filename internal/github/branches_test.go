package github

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
)

// Branches reads page after page, stops at most, and says when it left
// some out.
func TestBranchesPages(t *testing.T) {
	t.Parallel()
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/a/b/branches" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		n := 100
		if r.URL.Query().Get("page") == "2" {
			n = 3
		}
		var parts []string
		for i := range n {
			parts = append(parts, fmt.Sprintf(`{"name":"p%s-%d","commit":{"sha":"s%d"},"protected":%v}`, r.URL.Query().Get("page"), i, i, i == 0))
		}
		io.WriteString(w, "["+strings.Join(parts, ",")+"]")
	}))
	defer srv.Close()
	cl := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	ctx := context.Background()
	all, more, err := cl.Branches(ctx, "a", "b", 500)
	if err != nil || more || len(all) != 103 {
		t.Fatalf("every branch: %d, more %v, %v", len(all), more, err)
	}
	if !all[0].Protected || all[1].Protected || all[0].Commit.SHA != "s0" || all[102].Name != "p2-2" {
		t.Errorf("branches read wrong: %+v %+v", all[0], all[102])
	}
	some, more, err := cl.Branches(ctx, "a", "b", 50)
	if err != nil || !more || len(some) != 50 {
		t.Errorf("at most 50: %d, more %v, %v", len(some), more, err)
	}
}

// MergedFromBranch is true only for a merged pull request with exactly that
// head; one that can't be read is an error.
func TestMergedFromBranch(t *testing.T) {
	t.Parallel()
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/repos/a/b/pulls" || q.Get("state") != "closed" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch q.Get("head") {
		case "a:feat/1-merged":
			io.WriteString(w, `[{"merged_at":null,"head":{"sha":"old"}},{"merged_at":"2026-12-01T00:00:00Z","head":{"sha":"abc"}}]`)
		case "a:feat/2-closed":
			io.WriteString(w, `[{"merged_at":null,"head":{"sha":"abc"}}]`)
		default:
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	defer srv.Close()
	cl := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	ctx := context.Background()
	if ok, err := cl.MergedFromBranch(ctx, "a", "b", "feat/1-merged", "ABC"); err != nil || !ok {
		t.Errorf("merged at its head: %v %v", ok, err)
	}
	if ok, err := cl.MergedFromBranch(ctx, "a", "b", "feat/1-merged", "def"); err != nil || ok {
		t.Errorf("pushed again after the merge: %v %v", ok, err)
	}
	if ok, err := cl.MergedFromBranch(ctx, "a", "b", "feat/2-closed", "abc"); err != nil || ok {
		t.Errorf("closed without merging: %v %v", ok, err)
	}
	if _, err := cl.MergedFromBranch(ctx, "a", "b", "feat/3-down", "abc"); err == nil {
		t.Error("a read that failed counted as an answer")
	}
}
