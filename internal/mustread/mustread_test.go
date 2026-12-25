package mustread

import (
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
