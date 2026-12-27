package mustread

import (
	"fmt"
	"github.com/mergepace/mergepace/internal/agentrules"
	"strings"
	"testing"
	"time"
)

func ref(id string, level, size int) Ref {
	return Ref{ID: id, Name: id, Version: "v1", Size: size, Level: level, MustRead: true, Readable: true}
}

func ids(rs []Ref) string {
	var s []string
	for _, r := range rs {
		s = append(s, r.ID)
	}
	return strings.Join(s, ",")
}

func TestSelectOrderRoleFiles(t *testing.T) {
	t.Parallel()
	off := ref("off", 0, 10)
	off.MustRead = false
	rev := ref("rev", 0, 10)
	rev.Roles = []string{"reviewer"}
	db := ref("db", 2, 10)
	db.Files = []string{"internal/store/**"}
	web := ref("web", 1, 10)
	web.Files = []string{"internal/web/**"}
	all := ref("all", 3, 10)
	got := Select([]Ref{all, off, rev, db, web}, "builder", []string{"internal/store/x.go"})
	if ids(got.List) != "db,all" {
		t.Fatalf("got %q", ids(got.List))
	}
	got = Select([]Ref{all, rev, web}, "reviewer", []string{"internal/web/a.go"})
	if ids(got.List) != "rev,web,all" {
		t.Fatalf("got %q", ids(got.List))
	}
	// One kind of reviewer (docs/design/kinds, "Data"): reviewer/database
	// reads its own and reviewer's; a plain reviewer never its.
	kind := ref("kind", 0, 10)
	kind.Roles = []string{"reviewer/database"}
	if got := Select([]Ref{all, rev, kind}, "reviewer/database", nil); ids(got.List) != "kind,rev,all" {
		t.Fatalf("kind: got %q", ids(got.List))
	}
	if got := Select([]Ref{all, rev, kind}, "reviewer", nil); ids(got.List) != "rev,all" {
		t.Fatalf("reviewer: got %q", ids(got.List))
	}
}

func TestSelectLimits(t *testing.T) {
	t.Parallel()
	var refs []Ref
	for i, id := range []string{"a", "b", "c", "d", "e", "f"} {
		refs = append(refs, ref(id, i, 100))
	}
	got := Select(refs, "builder", nil)
	if ids(got.List) != "a,b,c,d,e" || ids(got.DontFit) != "f" {
		t.Fatalf("count: %q / %q", ids(got.List), ids(got.DontFit))
	}
	got = Select([]Ref{ref("a", 0, 30000), ref("b", 1, 10001), ref("c", 2, 10000)}, "builder", nil)
	if ids(got.List) != "a,c" || ids(got.DontFit) != "b" || got.DontFit[0].Size != 10001 {
		t.Fatalf("chars: %q / %q", ids(got.List), ids(got.DontFit))
	}
}

func TestMissing(t *testing.T) {
	t.Parallel()
	mark := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	a, b, c, d := ref("a", 0, 1), ref("b", 0, 1), ref("c", 0, 1), ref("d", 0, 1)
	c.MarkedAt = mark
	d.Readable = false
	got := []Read{{"a", "v1"}, {"b", "v0"}}
	list := []Ref{a, b, c, d}
	if m := Missing(list, got, mark.Add(time.Hour)); ids(m) != "b,c" {
		t.Fatalf("after mark: %q", ids(m))
	}
	if m := Missing(list, got, mark.Add(-time.Hour)); ids(m) != "b" {
		t.Fatalf("before mark: %q", ids(m))
	}
	if m := Missing(list, got, time.Time{}); ids(m) != "b,c" {
		t.Fatalf("unknown start: %q", ids(m))
	}
}

// Lines: a kept reference is received only at its version; one the task
// doesn't keep was marked after the work started, received or not; an
// unreadable one is never missing.
func TestLines(t *testing.T) {
	t.Parallel()
	list := []Ref{
		{ID: "a", Version: "1", Readable: true},
		{ID: "b", Version: "2", Readable: true},
		{ID: "c", Version: "3", Readable: true},
		{ID: "d", Version: "4"},
	}
	kept := map[string]bool{"a": true, "b": true, "d": true}
	got := []Read{{ID: "a", Version: "1"}, {ID: "b", Version: "old"}, {ID: "c", Version: "3"}}
	var out []string
	for _, l := range Lines(list, kept, got) {
		out = append(out, fmt.Sprintf("%s received=%v after=%v", l.Ref.ID, l.Received, l.After))
	}
	want := "a received=true after=false,b received=false after=false,c received=false after=true,d received=true after=false"
	if strings.Join(out, ",") != want {
		t.Fatalf("lines %v, want %s", out, want)
	}
}

// A must-read reference naming builder/<kind> is asked for only on tasks given
// that kind; builder still means every task.
func TestSelectForBuilderKinds(t *testing.T) {
	t.Parallel()
	refs := []Ref{
		{ID: "1", Name: "db", MustRead: true, Roles: []string{"builder/database"}},
		{ID: "2", Name: "all", MustRead: true, Roles: []string{"builder"}},
	}
	ids := func(roles []string) string {
		s := ""
		for _, r := range SelectFor(refs, roles, nil).List {
			s += r.ID
		}
		return s
	}
	for name, c := range map[string]struct {
		roles []string
		want  string
	}{
		"no kind":       {agentrules.BuilderRoles(nil), "2"},
		"another kind":  {agentrules.BuilderRoles([]string{"Design"}), "2"},
		"the kind":      {agentrules.BuilderRoles([]string{"Database"}), "21"},
		"a reviewer":    {[]string{"reviewer"}, ""},
		"select is one": {[]string{"builder"}, "2"},
	} {
		if got := ids(c.roles); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
