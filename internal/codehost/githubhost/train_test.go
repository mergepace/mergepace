package githubhost

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
)

// The fake API's two commit calls, beside its other train calls in
// adapter_test.go.
func (f *fakeAPI) CreateCommit(_ context.Context, _, _, tree, message string, parents []string) (string, error) {
	f.calls = append(f.calls, "commit "+tree+" "+strings.Join(parents, ",")+" "+message)
	sha := "c-" + strings.Join(parents, ",")
	f.trees[sha] = tree
	return sha, nil
}

func (f *fakeAPI) MoveBranch(_ context.Context, _, _, branch, sha string) error {
	f.calls = append(f.calls, "move "+branch+" "+sha)
	return nil
}

// movedAPI is the fake API with a branch someone else moved: GitHub
// refuses to move it forward.
type movedAPI struct{ *fakeAPI }

func (movedAPI) MoveBranch(context.Context, string, string, string, string) error {
	return &github.Error{Status: 422, Path: "x"}
}

func TestAdapterTrainBranchCalls(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	api := &fakeAPI{full: "acme/app", trees: map[string]string{"m": "tm", "new-h1": "t3", "a": "t1", "b": "t1", "c": "t2"}}
	h := NewAdapter(api, "gh", "", "")
	if !h.Caps().Has(codehost.CapTrain) {
		t.Fatal("GitHub must say it can build a train's branch")
	}
	if err := h.CreateBranch(ctx, "no-such-id", "mergepace/train/1", "m"); !errors.Is(err, codehost.ErrNotFound) {
		t.Fatalf("an unknown repository = %v, want ErrNotFound", err)
	}
	r, err := h.Repo(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.CreateBranch(ctx, r.ID, "mergepace/train/1", "m"); err != nil {
		t.Fatal(err)
	}
	if sha, err := h.MergeInto(ctx, r.ID, "mergepace/train/1", "h1"); err != nil || sha != "new-h1" {
		t.Fatalf("MergeInto = %q, %v", sha, err)
	}
	if sha, err := h.StartCI(ctx, r.ID, "mergepace/train/1", "new-h1"); err != nil || sha != "c-new-h1" {
		t.Fatalf("StartCI = %q, %v", sha, err)
	}
	if same, err := h.SameTree(ctx, r.ID, "new-h1", "c-new-h1"); err != nil || !same {
		t.Errorf("the commit CI tests holds other files than the last merge: %v, %v", same, err)
	}
	if err := h.DeleteBranch(ctx, r.ID, "mergepace/train/1"); err != nil {
		t.Fatal(err)
	}
	// The branch starts at a commit of its own that skips CI, holding
	// main's files: made at main's head, the branch would start CI there.
	want := []string{
		"commit tm m Start mergepace/train/1 [skip ci]",
		"create acme/app mergepace/train/1 c-m",
		"merge mergepace/train/1 h1",
		"commit t3 new-h1 Test mergepace/train/1",
		"move mergepace/train/1 c-new-h1",
		"delete mergepace/train/1",
	}
	if !slices.Equal(api.calls, want) {
		t.Errorf("calls = %q, want %q", api.calls, want)
	}

	api.mergeErr = github.ErrMergeConflict
	if _, err := h.MergeInto(ctx, r.ID, "mergepace/train/1", "h2"); !errors.Is(err, codehost.ErrConflict) {
		t.Errorf("a conflict = %v, want ErrConflict", err)
	}
	api.mergeErr = notFound()
	if _, err := h.MergeInto(ctx, r.ID, "mergepace/train/1", "h3"); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("a missing head = %v, want ErrNotFound", err)
	}

	// A branch that moved since is refused, and nothing is answered.
	moved := NewAdapter(movedAPI{api}, "gh", "", "")
	if _, err := moved.Repo(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}
	if sha, err := moved.StartCI(ctx, r.ID, "mergepace/train/1", "new-h1"); err == nil || sha != "" {
		t.Errorf("a refused move = %q, %v: want an error and no commit", sha, err)
	}
	// A head whose files can't be read starts nothing: no commit, no move.
	api.calls = nil
	if _, err := h.StartCI(ctx, r.ID, "mergepace/train/1", "unread"); err == nil {
		t.Error("StartCI on an unread head must be an error")
	}
	if err := h.CreateBranch(ctx, r.ID, "mergepace/train/2", "unread"); err == nil {
		t.Error("CreateBranch at an unread commit must be an error")
	}
	if len(api.calls) != 0 {
		t.Errorf("calls after an unread tree: %q, want none", api.calls)
	}

	if same, err := h.SameTree(ctx, r.ID, "a", "b"); err != nil || !same {
		t.Errorf("same trees = %v, %v", same, err)
	}
	if same, err := h.SameTree(ctx, r.ID, "a", "c"); err != nil || same {
		t.Errorf("different trees = %v, %v", same, err)
	}
	if same, err := h.SameTree(ctx, r.ID, "a", "unread"); err == nil || same {
		t.Errorf("an unread tree = %v, %v: want an error, never the same", same, err)
	}
}
