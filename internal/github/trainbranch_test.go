package github

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
)

func TestTrainBranchCalls(t *testing.T) {
	t.Parallel()
	var deleted []string
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/app/merges":
			b, _ := io.ReadAll(r.Body)
			switch {
			case strings.Contains(string(b), `"head":"good"`) && strings.Contains(string(b), `"base":"mergepace/train/3"`):
				w.WriteHeader(http.StatusCreated)
				io.WriteString(w, `{"sha":"merged1"}`)
			case strings.Contains(string(b), `"head":"already"`):
				w.WriteHeader(http.StatusNoContent)
			case strings.Contains(string(b), `"head":"clash"`):
				w.WriteHeader(http.StatusConflict)
				io.WriteString(w, `{"message":"Merge conflict"}`)
			case strings.Contains(string(b), `"head":"blank"`):
				w.WriteHeader(http.StatusCreated)
				io.WriteString(w, `{}`)
			default:
				w.WriteHeader(http.StatusNotFound)
				io.WriteString(w, `{"message":"Not Found"}`)
			}
		case r.URL.Path == "/repos/acme/app/git/ref/heads/mergepace/train/3":
			io.WriteString(w, `{"ref":"refs/heads/mergepace/train/3","object":{"sha":"branchhead"}}`)
		case r.URL.Path == "/repos/acme/app/git/commits/c1":
			io.WriteString(w, `{"sha":"c1","tree":{"sha":"t1"}}`)
		case r.URL.Path == "/repos/acme/app/git/commits/notree":
			io.WriteString(w, `{"sha":"notree"}`)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/repos/acme/app/git/refs/heads/"):
			b := strings.TrimPrefix(r.URL.Path, "/repos/acme/app/git/refs/heads/")
			deleted = append(deleted, b)
			switch b {
			case "gone":
				w.WriteHeader(http.StatusUnprocessableEntity)
				io.WriteString(w, `{"message":"Reference does not exist"}`)
			case "locked":
				w.WriteHeader(http.StatusForbidden)
				io.WriteString(w, `{"message":"Forbidden"}`)
			default:
				w.WriteHeader(http.StatusNoContent)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	ctx := context.Background()

	if sha, err := c.MergeIntoBranch(ctx, "acme", "app", "mergepace/train/3", "good", "m"); err != nil || sha != "merged1" {
		t.Errorf("merge = %q, %v; want merged1", sha, err)
	}
	if sha, err := c.MergeIntoBranch(ctx, "acme", "app", "mergepace/train/3", "already", ""); err != nil || sha != "branchhead" {
		t.Errorf("nothing to merge = %q, %v; want the branch's head", sha, err)
	}
	if _, err := c.MergeIntoBranch(ctx, "acme", "app", "mergepace/train/3", "clash", ""); !errors.Is(err, ErrMergeConflict) {
		t.Errorf("conflict = %v, want ErrMergeConflict", err)
	}
	if _, err := c.MergeIntoBranch(ctx, "acme", "app", "mergepace/train/3", "blank", ""); err == nil {
		t.Error("a merge without its commit must be an error")
	}
	if _, err := c.MergeIntoBranch(ctx, "acme", "app", "mergepace/train/3", "missing", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing head = %v, want not found", err)
	}

	if tree, err := c.CommitTree(ctx, "acme", "app", "c1"); err != nil || tree != "t1" {
		t.Errorf("tree = %q, %v", tree, err)
	}
	for _, sha := range []string{"notree", "nothere"} {
		if _, err := c.CommitTree(ctx, "acme", "app", sha); err == nil {
			t.Errorf("%s: an answer without a tree must be an error", sha)
		}
	}

	if err := c.DeleteBranch(ctx, "acme", "app", "mergepace/train/3"); err != nil {
		t.Errorf("delete: %v", err)
	}
	if err := c.DeleteBranch(ctx, "acme", "app", "gone"); err != nil {
		t.Errorf("a branch already gone: %v, want no error", err)
	}
	if err := c.DeleteBranch(ctx, "acme", "app", "locked"); err == nil {
		t.Error("a refused delete must be an error")
	}
	if deleted[0] != "mergepace/train/3" {
		t.Errorf("deleted %q, want the train branch with its slashes", deleted[0])
	}
}

// The two calls that start a train's CI once (#1168): a commit made on no
// branch, and the branch moved forward to it, never forced.
func TestTrainCommitCalls(t *testing.T) {
	t.Parallel()
	var got []string
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.Path+" "+string(b))
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/app/git/commits":
			w.WriteHeader(http.StatusCreated)
			if strings.Contains(string(b), `"tree":"blank"`) {
				io.WriteString(w, `{}`)
				return
			}
			io.WriteString(w, `{"sha":"c2"}`)
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/acme/app/git/refs/heads/mergepace/train/3":
			io.WriteString(w, `{"ref":"refs/heads/mergepace/train/3","object":{"sha":"c2"}}`)
		case r.Method == http.MethodPatch:
			w.WriteHeader(http.StatusUnprocessableEntity)
			io.WriteString(w, `{"message":"Update is not a fast forward"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	ctx := context.Background()

	if sha, err := c.CreateCommit(ctx, "acme", "app", "t1", "Test it", []string{"p1"}); err != nil || sha != "c2" {
		t.Fatalf("commit = %q, %v; want c2", sha, err)
	}
	if want := `POST /repos/acme/app/git/commits {"message":"Test it","tree":"t1","parents":["p1"]}`; got[0] != want {
		t.Errorf("asked %s, want %s", got[0], want)
	}
	if _, err := c.CreateCommit(ctx, "acme", "app", "blank", "m", []string{"p1"}); err == nil {
		t.Error("a commit without its SHA must be an error")
	}
	if err := c.MoveBranch(ctx, "acme", "app", "mergepace/train/3", "c2"); err != nil {
		t.Fatalf("move: %v", err)
	}
	if want := `PATCH /repos/acme/app/git/refs/heads/mergepace/train/3 {"force":false,"sha":"c2"}`; got[2] != want {
		t.Errorf("asked %s, want %s: never forced", got[2], want)
	}
	var ge *Error
	if err := c.MoveBranch(ctx, "acme", "app", "moved", "c2"); !errors.As(err, &ge) || ge.Status != http.StatusUnprocessableEntity {
		t.Errorf("a refused move = %v, want the 422", err)
	}
}
