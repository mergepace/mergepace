package gitlab

import "testing"

// The commit a merge made is told for each way GitLab merges, and never for a
// merge request that isn't merged.
func TestMergeSHA(t *testing.T) {
	t.Parallel()
	a := &Adapter{}
	for _, c := range []struct {
		name string
		mr   mergeRequest
		want string
	}{
		{"merge commit", mergeRequest{State: "merged", SHA: "h", MergeCommitSHA: "m"}, "m"},
		{"merge commit of a squash", mergeRequest{State: "merged", SHA: "h", MergeCommitSHA: "m", SquashSHA: "s"}, "m"},
		{"fast-forward of a squash", mergeRequest{State: "merged", SHA: "h", SquashSHA: "s"}, "s"},
		{"fast-forward", mergeRequest{State: "merged", SHA: "h"}, "h"},
		{"open", mergeRequest{State: "opened", SHA: "h", MergeCommitSHA: "m"}, ""},
		{"closed", mergeRequest{State: "closed", SHA: "h"}, ""},
	} {
		if got := c.mr.change(a).MergeSHA; got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
