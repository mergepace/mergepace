package gitlab

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

// Whether a project has an open vulnerability: resolved and dismissed ones are
// closed, any other state is open, and a project without the list, or a token
// that can't read it, isn't one without vulnerabilities.
func TestOpenAlerts(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		code int
		body string
		want int
		err  error
	}{
		"none":                 {200, `[]`, 0, nil},
		"closed ones":          {200, `[{"state":"resolved"},{"state":"dismissed"}]`, 0, nil},
		"one detected":         {200, `[{"state":"dismissed"},{"state":"detected"}]`, 1, nil},
		"a state it can't say": {200, `[{"state":"new_state"}]`, 1, nil},
		"not on the plan":      {403, `{}`, 0, codehost.ErrUnsupported},
		"no such list":         {404, `{}`, 0, codehost.ErrUnsupported},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, _ := fakeGitLabWith(t, func(w http.ResponseWriter, r *http.Request, p string) bool {
				if p != "/projects/101/vulnerabilities" {
					return false
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(c.code)
				_, _ = io.WriteString(w, c.body)
				return true
			})
			got, err := newAdapter(t, srv).OpenAlerts(context.Background(), "101")
			if got != c.want || !errors.Is(err, c.err) {
				t.Errorf("%d, %v; want %d, %v", got, err, c.want, c.err)
			}
		})
	}
	srv, hits := fakeGitLab(t)
	if _, err := newAdapter(t, srv).OpenAlerts(context.Background(), "top/app"); !errors.Is(err, codehost.ErrNotFound) || hits.Load() != 0 {
		t.Errorf("without a project ID: %v, %d calls", err, hits.Load())
	}
}
