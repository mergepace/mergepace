package agentrules

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func blk(title, text string) Block { return Block{Title: title, Text: text} }

func kinds(cs []Change[Block]) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Says(func(s string) string { return s }))
	}
	return out
}

func TestDiffNamesWhatMoved(t *testing.T) {
	t.Parallel()
	was := []Block{blk("A", "one"), blk("B", "two"), blk("C", "three"), blk("D", "four")}
	now := []Block{blk("A", "one"), blk("B2", "two"), blk("C", "3"), blk("E", "new")}
	got := kinds(Diff(BlockShape, was, now))
	// C changed, B renamed, D→E (same place, title and text): changed.
	want := []string{"changed “C”", "renamed “B” to “B2”", "changed “E”"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestDiffRenameByIDAndTwoIdentical(t *testing.T) {
	t.Parallel()
	a := Block{Title: "Old", Text: "x", Principle: Principle{ID: "p1"}}
	b := a
	b.Title = "New"
	if got := kinds(Diff(BlockShape, []Block{a}, []Block{b})); !slices.Equal(got, []string{"renamed “Old” to “New”"}) {
		t.Errorf("rename by ID: %q", got)
	}
	b.Text = "y"
	if got := kinds(Diff(BlockShape, []Block{a}, []Block{b})); !slices.Equal(got, []string{"changed “New”"}) {
		t.Errorf("title and text together: %q", got)
	}
	x := blk("Same", "t")
	if got := kinds(Diff(BlockShape, []Block{x}, []Block{x, x})); !slices.Equal(got, []string{"added “Same”"}) {
		t.Errorf("a second identical rule is an addition, got %q", got)
	}
}

func TestUndoPutsBackOneRuleOnly(t *testing.T) {
	t.Parallel()
	was := []Block{blk("A", "one"), blk("B", "two"), blk("C", "three")}
	now := []Block{blk("A", "one"), blk("C", "three")} // B removed
	cs := Diff(BlockShape, was, now)
	if len(cs) != 1 || cs[0].Kind != Removed {
		t.Fatalf("diff %v", kinds(cs))
	}
	// Later, another rule changed and one was added.
	cur := []Block{blk("A", "one!"), blk("C", "three"), blk("Z", "z")}
	got, err := Undo(BlockShape, cur, cs[0])
	if err != nil {
		t.Fatal(err)
	}
	want := []Block{blk("A", "one!"), blk("B", "two"), blk("C", "three"), blk("Z", "z")}
	if !slices.EqualFunc(got, want, func(a, b Block) bool { return a.Title == b.Title && a.Text == b.Text }) {
		t.Errorf("got %+v", got)
	}
	if cur[0].Text != "one!" || len(cur) != 3 {
		t.Error("the list given was changed")
	}
}

func TestUndoSaysWhenChangedAgain(t *testing.T) {
	t.Parallel()
	was := []Block{blk("A", "one")}
	now := []Block{blk("A", "two")}
	ch := Diff(BlockShape, was, now)[0]
	for name, cur := range map[string][]Block{
		"edited again": {blk("A", "three")},
		"gone":         {},
	} {
		if _, err := Undo(BlockShape, cur, ch); !errors.Is(err, ErrChangedSince) {
			t.Errorf("%s: err %v, want ErrChangedSince", name, err)
		}
	}
	// A removed rule whose place was taken again.
	rm := Diff(BlockShape, []Block{blk("A", "one")}, nil)[0]
	if _, err := Undo(BlockShape, []Block{blk("A", "other")}, rm); !errors.Is(err, ErrChangedSince) {
		t.Errorf("removed rule back under its name: %v", err)
	}
	// Added: taken out again.
	add := Diff(BlockShape, nil, []Block{blk("N", "n"), blk("M", "m")})
	got, err := Undo(BlockShape, []Block{blk("N", "n"), blk("M", "m")}, add[0])
	if err != nil || len(got) != 1 || strings.TrimSpace(got[0].Title) != "M" {
		t.Errorf("undo of an addition: %v %v", got, err)
	}
}

func TestDiffReferences(t *testing.T) {
	t.Parallel()
	a := Reference{Source: "git", Address: "docs/a.md", Title: "A"}
	b := a
	b.Title = "Renamed"
	cs := Diff(ReferenceShape, []Reference{a}, []Reference{b})
	if len(cs) != 1 || cs[0].Kind != Renamed {
		t.Fatalf("got %+v", cs)
	}
	got, err := Undo(ReferenceShape, []Reference{b}, cs[0])
	if err != nil || got[0].Title != "A" {
		t.Errorf("undo: %+v %v", got, err)
	}
}
