package gitlab

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

func TestAddChangeLabel(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var calls []string
	srv, _ := fakeGitLabWith(t, func(w http.ResponseWriter, r *http.Request, p string) bool {
		if !strings.HasPrefix(p, "/projects/101/merge_requests/") {
			return false
		}
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, r.Method+" "+p+" "+string(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(p, "/9") {
			w.WriteHeader(http.StatusNotFound)
		}
		io.WriteString(w, `{}`)
		return true
	})
	a := newAdapter(t, srv)
	ctx := context.Background()
	if err := a.AddChangeLabel(ctx, "101", 7, "mergepace-revert"); err != nil {
		t.Fatal(err)
	}
	if want := `PUT /projects/101/merge_requests/7 {"add_labels":"mergepace-revert"}`; len(calls) != 1 || calls[0] != want {
		t.Errorf("sent %q, want %q", calls, want)
	}
	if err := a.AddChangeLabel(ctx, "101", 9, "x"); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("a merge request that isn't there: %v", err)
	}
	calls = nil
	for _, c := range []struct {
		id    string
		n     int
		label string
	}{{"../1", 7, "x"}, {"101", 0, "x"}, {"101", 7, " "}, {"101", 7, "a,b"}} {
		if err := a.AddChangeLabel(ctx, c.id, c.n, c.label); err == nil {
			t.Errorf("%+v was accepted", c)
		}
	}
	if len(calls) != 0 {
		t.Errorf("sent %q for labels it can't add", calls)
	}
}
