package snap

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

// The same page's data as code of several ages has it. Each version's types
// are named alike by being unnamed, as Grown's own saved type is.
type (
	grownV1 struct {
		Title string
		Rows  []struct{ Name string }
		At    time.Time
	}
	grownInner struct{ A int }
	grownLater struct{ A int }
)

// saveAs is d saved by code whose data is T.
func saveAs[T any](t *testing.T, version int, d T, unsaved ...string) []byte {
	t.Helper()
	b, err := NewGrown[T](version, unsaved...).Encode(d)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestGrownRoundTrip(t *testing.T) {
	t.Parallel()
	g := NewGrown[grownV1](1)
	in := grownV1{Title: "a", Rows: []struct{ Name string }{{"x"}, {"y"}}, At: time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)}
	b, err := g.Encode(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := g.Decode(b)
	if err != nil || !reflect.DeepEqual(in, out) {
		t.Fatalf("got %+v, %v", out, err)
	}
}

// Data saved before a field was added reads as older data, the new field
// empty; Decode itself still refuses it.
func TestGrownReadsDataWithFewerFields(t *testing.T) {
	t.Parallel()
	type now struct {
		Title string
		Rows  []struct{ Name string }
		At    time.Time
		Added *int
	}
	g := NewGrown[now](1)
	b := saveAs(t, 1, grownV1{Title: "a", Rows: []struct{ Name string }{{"x"}}})
	if _, err := g.Decode(b); !errors.Is(err, ErrShape) {
		t.Fatalf("Decode: %v, want ErrShape", err)
	}
	d, err := g.DecodeOlder(b)
	if err != nil || d.Title != "a" || len(d.Rows) != 1 || d.Added != nil {
		t.Fatalf("DecodeOlder: %+v, %v", d, err)
	}
}

// Everything but an added field is refused.
func TestGrownRefusesOtherChanges(t *testing.T) {
	t.Parallel()
	type row struct{ Name, Note string }
	type now struct {
		Title string
		N     int
		In    grownInner
		Rows  []row
	}
	g := NewGrown[now](2)
	for name, b := range map[string][]byte{
		"removed (or saved by newer code)": saveAs(t, 2, struct {
			Title, Gone string
			N           int
		}{Title: "a"}),
		"renamed": saveAs(t, 2, struct{ Heading string }{"a"}),
		"another type": saveAs(t, 2, struct {
			Title string
			N     string
		}{Title: "a"}),
		"a type of another name": saveAs(t, 2, struct{ In grownLater }{}),
		"value to pointer":       saveAs(t, 2, struct{ In *grownInner }{}),
		"removed deep down": saveAs(t, 2, struct {
			Deep struct{ Rows []struct{ Name, Gone string } }
		}{}),
		"another version":     saveAs(t, 1, now{Title: "a"}),
		"not saved by a page": saveAs(t, 2, struct{}{}),
	} {
		if d, err := g.DecodeOlder(b); !errors.Is(err, ErrShape) {
			t.Errorf("%s: %+v, %v; want ErrShape", name, d, err)
		}
	}
	for _, b := range [][]byte{nil, []byte("garbage")} {
		if _, err := g.DecodeOlder(b); err == nil {
			t.Error("garbage was read")
		}
	}
}

// A change inside a nested type counts as one of the page's own.
func TestGrownRefusesANestedChange(t *testing.T) {
	t.Parallel()
	type now struct{ Rows []struct{ Name string } }
	b := saveAs(t, 1, struct{ Rows []struct{ Name, Gone string } }{})
	if _, err := NewGrown[now](1).DecodeOlder(b); !errors.Is(err, ErrShape) {
		t.Fatalf("got %v, want ErrShape", err)
	}
	b = saveAs(t, 1, struct{ Rows []struct{ Name int } }{})
	if _, err := NewGrown[now](1).DecodeOlder(b); !errors.Is(err, ErrShape) {
		t.Fatalf("got %v, want ErrShape", err)
	}
}

// Unexported fields and those named as never saved are no part of the
// shape, whatever their type, and aren't saved.
func TestGrownShapeLeavesOutWhatIsNotSaved(t *testing.T) {
	t.Parallel()
	type before struct {
		D struct {
			Title  string
			Viewer string
		}
	}
	type after struct {
		D struct {
			Title  string
			Viewer *grownInner
			hidden int
			Wake   chan int
		}
	}
	a, b := NewGrown[before](1, "D.Viewer"), NewGrown[after](1, "D.Viewer")
	if a.Shape() != b.Shape() {
		t.Error("a field that is never saved changed the shape")
	}
	var in before
	in.D.Title, in.D.Viewer = "a", "someone"
	data, err := a.Encode(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := b.Decode(data)
	if err != nil || out.D.Title != "a" || out.D.Viewer != nil || out.D.hidden != 0 {
		t.Fatalf("%+v, %v", out, err)
	}
	if same, _ := a.Decode(data); same.D.Viewer != "" {
		t.Errorf("a field named as never saved was saved: %q", same.D.Viewer)
	}
	defer func() {
		if recover() == nil {
			t.Error("a name the type hasn't was accepted")
		}
	}()
	NewGrown[before](1, "D.Nobody")
}

// Older data is given out by EntryOlder alone, with one read behind it
// however new it is; everyone else gets it only once that read is in.
func TestOlderDataIsForShowingOnly(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	st := &MemoryStore{}
	saveAt(t, st, "acme/app", "old:x", now) // just saved: age starts no read
	r := newRewarmPage(st, &now)
	r.block = make(chan struct{})
	r.page.Fresh, r.page.MaxAge = time.Hour, time.Hour
	r.page.DecodeOlder = func(b []byte) (string, error) { return string(b), nil }
	h := fakeHost{&now}

	for range 2 {
		res, ok := r.page.EntryOlder(h, nil, "acme/app")
		if !ok || !res.Older || !res.Updating || res.D != "old:x" {
			t.Fatalf("EntryOlder: %+v, %v", res, ok)
		}
	}
	if res, ok := r.page.Entry(h, nil, "acme/app"); ok || res.D != "" {
		t.Errorf("Entry gave out older data: %+v", res)
	}
	if _, has, _, wait := r.page.Peek(h, nil, "acme/app"); has || wait == nil {
		t.Errorf("Peek: has %v, reading %v", has, wait != nil)
	}
	if _, ok := r.page.Kept(h, "acme/app"); ok {
		t.Error("Kept gave out older data")
	}
	if _, ok := r.page.Held(h, "acme/app"); ok {
		t.Error("Held gave out older data")
	}
	if r.page.Known(h, "acme/app") {
		t.Error("Known counts older data")
	}
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := r.page.Wait(h, gone, nil, "acme/app"); ok {
		t.Error("Wait gave out older data when its time was up")
	}

	close(r.block)
	r.page.Cache(h).WG.Wait()
	if n := r.reads.Load(); n != 1 {
		t.Errorf("%d reads, want 1", n)
	}
	res, ok := r.page.Entry(h, nil, "acme/app")
	if !ok || res.Older || res.D != "new:read" {
		t.Errorf("after the read: %+v, %v", res, ok)
	}
}

// Older data that can be shown is still read again after an update, without
// a visit (#725).
func TestRewarmReadsOlderDataToo(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	st := &MemoryStore{}
	saveAt(t, st, "acme/app", "old:x", now.Add(-time.Hour))
	r := newRewarmPage(st, &now)
	r.page.DecodeOlder = func(b []byte) (string, error) { return string(b), nil }
	if n := r.page.Rewarm(context.Background(), fakeHost{&now}, rewarmOpts(now)); n != 1 {
		t.Fatalf("read %d repositories, want 1", n)
	}
}
