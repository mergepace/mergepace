package githubhost

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
)

// mergeAPI answers merges in turn; the last answer repeats.
type mergeAPI struct {
	API
	answers []error
	methods []string
}

func (m *mergeAPI) MergePull(_ context.Context, _, _ string, _ int, _, method string) error {
	m.methods = append(m.methods, method)
	return m.answers[min(len(m.methods), len(m.answers))-1]
}

func TestMergeSaysWhyGitHubRefused(t *testing.T) {
	t.Parallel()

	answer := func(status int, body string) error { return &github.Error{Status: status, Path: "merge", Body: body} }
	notAllowed := answer(405, `{"message":"Squash merges are not allowed on this repository."}`)
	lost := errors.New("connection reset")
	for _, c := range []struct {
		name    string
		answers []error
		want    *codehost.MergeRefusal // nil: the last answer comes back as it is
		methods []string
	}{
		{"merged", []error{nil}, nil, []string{"squash"}},
		{"second method", []error{notAllowed, nil}, nil, []string{"squash", "merge"}},
		{"no method", []error{notAllowed}, &codehost.MergeRefusal{Why: codehost.MergeOther, Status: 405, Message: "Squash merges are not allowed on this repository."}, []string{"squash", "merge", "rebase"}},
		{"base moved", []error{answer(405, `{"message":"Base branch was modified. Review and try the merge again."}`)}, &codehost.MergeRefusal{Why: codehost.MergeBaseMoved, Status: 405, Message: "Base branch was modified. Review and try the merge again."}, []string{"squash"}},
		{"not mergeable", []error{answer(405, `{"message":"Pull Request is not mergeable"}`)}, &codehost.MergeRefusal{Why: codehost.MergeNotReady, Status: 405, Message: "Pull Request is not mergeable"}, []string{"squash"}},
		{"no permission", []error{answer(403, "")}, &codehost.MergeRefusal{Why: codehost.MergeNoPermission, Status: 403, Message: "Forbidden"}, []string{"squash"}},
		{"new commits", []error{answer(409, "Head branch was modified")}, &codehost.MergeRefusal{Why: codehost.MergeOther, Status: 409, Message: "Head branch was modified", Err: codehost.ErrStale}, []string{"squash"}},
		{"gone", []error{answer(404, `{"message":"Not Found"}`)}, &codehost.MergeRefusal{Why: codehost.MergeOther, Status: 404, Message: "Not Found", Err: codehost.ErrNotFound}, []string{"squash"}},
		{"rate limit", []error{answer(403, `{"message":"API rate limit exceeded"}`)}, nil, []string{"squash"}},
		{"too many", []error{answer(429, "")}, nil, []string{"squash"}},
		{"server error", []error{answer(http.StatusBadGateway, "")}, nil, []string{"squash"}},
		{"lost answer", []error{lost}, nil, []string{"squash"}},
	} {
		api := &mergeAPI{answers: c.answers}
		a := NewAdapter(api, "github", "", "")
		a.remember("1", "acme/app")
		err := a.Merge(context.Background(), "1", 42, "abc123")
		if !slices.Equal(api.methods, c.methods) {
			t.Errorf("%s: tried %v, want %v", c.name, api.methods, c.methods)
		}
		if c.want == nil {
			if last := c.answers[len(c.answers)-1]; err != last {
				t.Errorf("%s: %v, want %v", c.name, err, last)
			}
			if r, ok := codehost.RefusedMerge(err); ok {
				t.Errorf("%s: read as a refusal: %+v", c.name, r)
			}
			continue
		}
		if r, ok := codehost.RefusedMerge(err); !ok || *r != *c.want {
			t.Errorf("%s: %+v, want %+v", c.name, r, c.want)
		}
	}
}
