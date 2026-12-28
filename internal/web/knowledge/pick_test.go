package knowledge

import (
	"net/url"
	"reflect"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/docpick"
)

func TestPickedDocs(t *testing.T) {
	t.Parallel()
	got := PickedDocs(url.Values{PickField: {"document acme/app:docs/rules.md", "folder acme/api:docs", "skill acme/app:skills/Release", "document acme/app:docs/rules.md", "nothing", ""},
		"when.acme/app:skills/Release": {" Before a release "}})
	want := []agentrules.Reference{{Source: "git", Address: "acme/app:docs/rules.md", Title: "rules.md"}, {Source: "git", Address: "acme/api:docs", Title: "docs"},
		{Source: "git", Address: "acme/app:skills/Release", Kind: agentrules.KindSkill, Name: "release", When: "Before a release"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("picked %+v\nwant %+v", got, want)
	}
}

// What is ticked stays first and ticked through a search, also when it is in
// another repository; what agents already get has no box.
func TestPickRows(t *testing.T) {
	t.Parallel()
	form := url.Values{PickField: {"document acme/api:docs/a.md", "skill acme/app:skills/release"}, "when.acme/app:skills/release": {"Before a release"}}
	had := Had([]Doc{{Ref: agentrules.Reference{Source: "git", Address: "Acme/App:docs/B.md@main"}}, {Ref: agentrules.Reference{Source: "git", Address: "acme/app:docs"}, From: "acme"},
		{Ref: agentrules.Reference{Source: "web", Address: "acme/app:docs/c.md"}}})
	got := Rows("acme/app", []docpick.Item{{Kind: docpick.Skill, Path: "skills/release"}, {Kind: docpick.Folder, Path: "docs", Files: 1}, {Kind: docpick.Document, Path: "docs/B.md"}, {Kind: docpick.Document, Path: "docs/c.md"}}, form, had)
	want := []PickRow{
		{Value: "document acme/api:docs/a.md", Title: "a.md", Line: "acme/api: docs/a.md", On: true},
		{Value: "skill acme/app:skills/release", Title: "release", Line: "A skill, skills/release", On: true, WhenName: "when.acme/app:skills/release", When: "Before a release"},
		{Value: "folder acme/app:docs", Title: "docs", Line: "The folder docs, 1 text file", Have: "From acme"},
		{Value: "document acme/app:docs/B.md", Title: "B.md", Line: "docs/B.md", Have: "Added"},
		{Value: "document acme/app:docs/c.md", Title: "c.md", Line: "docs/c.md"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rows %+v\nwant %+v", got, want)
	}
}

func TestPickSays(t *testing.T) {
	t.Parallel()
	for got, want := range map[string]string{
		Counted(8, 143, ""):  "Showing 8 of 143. Search to find the others.",
		Counted(3, 3, "a"):   "3 found.",
		Counted(0, 0, "zzz"): "Nothing here is named like that.",
		Counted(0, 0, ""):    "No document, folder or skill found in these files.",
		Fits(0):              "",
		Fits(9):              "1 more fits.",
		TooMany(8, 3):        "10 documents and skills is the most, and 8 are listed. Untick 1.",
		TooMany(0, 12):       "10 documents and skills is the most. Untick 2.",
	} {
		if got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
	if TooMany(7, 3) != "" {
		t.Error("ten don't fit")
	}
}

// Several added at once have one Undo, which takes each out again.
func TestUndoOfSeveral(t *testing.T) {
	t.Parallel()
	was := []agentrules.Reference{{Source: "web", Address: "https://a", Title: "A"}}
	now := append(was[:1:1], agentrules.Reference{Source: "git", Address: "a/b:c", Title: "c"}, agentrules.Reference{Source: "git", Address: "a/b:d", Title: "d"})
	said, back := Undo(nil, nil, was, now, "v2")
	if want := hidden("action", "save", "v", "v2", "ref_remove.1", "1", "ref_remove.2", "1"); said != "2 documents → added" || !reflect.DeepEqual(back, want) {
		t.Fatalf("%q %+v", said, back)
	}
}
