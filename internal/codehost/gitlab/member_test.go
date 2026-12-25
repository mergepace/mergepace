package gitlab

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
)

// The projects a person can read the code of, as a member: GitLab is asked for
// just those.
func TestMemberRepos(t *testing.T) {
	t.Parallel()
	fail := false
	srv, _ := fakeGitLabWith(t, func(w http.ResponseWriter, r *http.Request, p string) bool {
		if p != "/projects" {
			return false
		}
		q := r.URL.Query()
		if q.Get("membership") != "true" || q.Get("min_access_level") != "20" || q.Get("archived") != "false" || q.Get("per_page") == "" {
			t.Errorf("asked for %q", r.URL.RawQuery)
		}
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			return true
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 101}, {"id": 0}, {"id": 7}})
		return true
	})
	a := newAdapter(t, srv)
	if ids, err := a.MemberRepos(context.Background()); err != nil || !slices.Equal(ids, []string{"101", "7"}) {
		t.Errorf("%q, %v", ids, err)
	}
	fail = true
	if ids, err := a.MemberRepos(context.Background()); err == nil {
		t.Errorf("no answer reads as %q", ids)
	}
}
