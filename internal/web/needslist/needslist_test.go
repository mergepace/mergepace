package needslist

import (
	"maps"
	"testing"
)

func ids(items []Item) string {
	out := ""
	for _, it := range items {
		out += it.ID + " "
	}
	return out
}

// Every number a page can show comes from the same items.
func TestNeedsCountIsTheSumOfItsGroups(t *testing.T) {
	t.Parallel()
	l := New([]Item{
		{ID: "a", Repo: "acme/app"},
		{ID: "b", Repo: "Acme/App"},
		{ID: "c", Repo: "acme/web"},
		{ID: "limit", Repo: "acme/app", Shared: true},
		{ID: "limit", Repo: "acme/web", Shared: true},
		{ID: "key", Shared: true},
	})
	if l.Count() != 5 {
		t.Errorf("Count = %d, want 5: the limit is one thing", l.Count())
	}
	if want := map[string]int{"acme/app": 2, "acme/web": 1, "": 2}; !maps.Equal(l.ByRepo(), want) {
		t.Errorf("ByRepo = %v, want %v", l.ByRepo(), want)
	}
	// A shared item shows on Today of the repositories it is about, and one
	// about the server on each.
	for repo, want := range map[string]string{"acme/app": "a b limit key ", "ACME/WEB": "c limit key ", "other/repo": "key ", "": "key "} {
		if got := ids(l.In(repo)); got != want {
			t.Errorf("In(%q) = %q, want %q", repo, got, want)
		}
	}
	if (List{}).Count() != 0 || len((List{}).ByRepo()) != 0 || (List{}).In("acme/app") != nil {
		t.Error("an empty list has something in it")
	}
}

// Two things that read the same are two items, each with its own ID.
func TestNeedsAlikeAreStillTwo(t *testing.T) {
	t.Parallel()
	if l := New([]Item{{ID: "a", Repo: "acme/app"}, {ID: "a", Repo: "acme/app"}}); l.Count() != 2 || ids(l.Items) != "a a-2 " {
		t.Errorf("items %q", ids(l.Items))
	}
}

func TestNeedsID(t *testing.T) {
	t.Parallel()
	if got := ID("a", "b"); got != "59b271ae1bbcb1d3" || got == ID("ab") {
		t.Errorf("ID = %q: it changed, or runs its parts together", got)
	}
}
