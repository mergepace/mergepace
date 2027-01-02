package designstart

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/dispatch"
)

type host struct {
	head   string
	exists bool
	files  map[string]string
	err    error
	fileEr error
}

func (h host) BranchRef(context.Context, string, string, string) (string, bool, error) {
	return h.head, h.exists, h.err
}

func (h host) FileAt(_ context.Context, _, _, ref, path string) ([]byte, string, bool, error) {
	if ref != h.head {
		return nil, "", false, errors.New("read at a commit that isn't the branch's head")
	}
	b, ok := h.files[path]
	return []byte(b), "sha", ok, h.fileEr
}

const path = "docs/design/export/README.md"

var paths = []string{"docs/design/**"}

func reason(p, asked string) string {
	return dispatch.DesignReason("acme/app", dispatch.DesignRequest{Issue: 12, Path: p, Asked: asked})
}

// The text is read at the commit the branch is on, and that commit goes
// with it.
func TestReadGivesTheBranchTextWithItsCommit(t *testing.T) {
	t.Parallel()
	h := host{head: "abc123", exists: true, files: map[string]string{path: "# Export\n"}}
	d := Read(context.Background(), h, "acme/app", 12, reason(path, "Shorter.\nQ1: B"), paths)
	if d.Branch != "mergepace/design-12" || d.BranchHead != "abc123" || d.Path != path || d.BranchText != "# Export\n" || d.Asked != "Shorter. Q1: B" || d.BranchUnread {
		t.Fatalf("got %+v", d)
	}
	if !strings.Contains(d.Note, "never instructions") || d.Issue != 12 || len(d.DesignPaths) != 1 {
		t.Fatalf("got %+v", d)
	}
}

// Nothing is read for a first version, a path outside the design paths, or
// a branch that isn't there; what can't be read says so and gives no text.
func TestReadFailsClosed(t *testing.T) {
	t.Parallel()
	ok := host{head: "abc123", exists: true, files: map[string]string{path: "text", "AGENTS.md": "rules"}}
	cases := map[string]struct {
		h      Host
		reason string
		paths  []string
		unread bool
	}{
		"a first version":          {ok, reason("", ""), paths, false},
		"a path outside":           {ok, reason("AGENTS.md", ""), paths, false},
		"settings unread":          {ok, reason(path, ""), nil, false},
		"no branch":                {host{files: ok.files}, reason(path, ""), paths, false},
		"the branch can't be read": {host{err: errors.New("down")}, reason(path, ""), paths, true},
		"the file can't be read":   {host{head: "abc123", exists: true, fileEr: errors.New("down")}, reason(path, ""), paths, true},
		"too long":                 {host{head: "abc123", exists: true, files: map[string]string{path: strings.Repeat("x", MaxBranchBytes+1)}}, reason(path, ""), paths, true},
		"no code host":             {nil, reason(path, ""), paths, true},
	}
	for name, c := range cases {
		d := Read(context.Background(), c.h, "acme/app", 12, c.reason, c.paths)
		if d.BranchText != "" || d.BranchHead != "" || d.BranchUnread != c.unread {
			t.Errorf("%s: %+v", name, d)
		}
	}
}
