package githubhost

import (
	"context"
	"errors"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
)

// cancelAPI is fakeAPI with the cancel call: it records each ask and
// answers err.
type cancelAPI struct {
	*fakeAPI
	asked []string
	err   error
}

func (c *cancelAPI) CancelBranchRuns(_ context.Context, owner, name, branch, sha string) (int, error) {
	c.asked = append(c.asked, owner+"/"+name+" "+branch+" "+sha)
	if c.err != nil {
		return 0, c.err
	}
	return 2, nil
}

// The adapter asks GitHub to stop the runs of exactly the branch and
// commit, in the repository its ID names; GitHub's refusal reads as
// codehost.ErrCancelNotAllowed, and an API without the call stops nothing.
func TestAdapterCancelRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	api := &cancelAPI{fakeAPI: &fakeAPI{full: "acme/app"}}
	h := NewAdapter(api, "gh", "", "")
	r, err := h.Repo(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := codehost.CancelRuns(ctx, h, r.ID, "mergepace/train/4", "abc"); n != 2 || err != nil {
		t.Fatalf("CancelRuns = %d, %v", n, err)
	}
	if len(api.asked) != 1 || api.asked[0] != "acme/app mergepace/train/4 abc" {
		t.Errorf("asked %q", api.asked)
	}
	if _, err := h.CancelRuns(ctx, "999", "mergepace/train/4", "abc"); !errors.Is(err, codehost.ErrNotFound) || len(api.asked) != 1 {
		t.Errorf("a repository it hasn't read = %v (asked %q), want ErrNotFound and no ask", err, api.asked)
	}
	api.err = github.ErrCancelNotAllowed
	if _, err := h.CancelRuns(ctx, r.ID, "mergepace/train/4", "abc"); !errors.Is(err, codehost.ErrCancelNotAllowed) {
		t.Errorf("refused = %v, want ErrCancelNotAllowed", err)
	}
	plain := NewAdapter(&fakeAPI{full: "acme/app"}, "gh", "", "")
	pr, _ := plain.Repo(ctx, "acme/app")
	if _, err := plain.CancelRuns(ctx, pr.ID, "mergepace/train/4", "abc"); !errors.Is(err, codehost.ErrUnsupported) {
		t.Errorf("an API without the call = %v, want ErrUnsupported", err)
	}
}
