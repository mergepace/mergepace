package needslist

import (
	"maps"
	"slices"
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

func TestGroupsAddUpToTheCount(t *testing.T) {
	t.Parallel()
	l := New([]Item{{ID: "1", Repo: "acme/web"}, {ID: "2", Repo: "acme/app"}, {ID: "3", Repo: "acme/api"}, {ID: "4", Repo: "acme/api"},
		{ID: "5", Shared: true}, {ID: "5", Shared: true, Repo: "acme/app"}})
	var got []string
	n := 0
	for _, g := range l.Groups([]string{"acme/app", "acme/web", "acme/api"}) {
		got = append(got, g.Name)
		n += len(g.Items)
	}
	if want := []string{"api", "app", "web", "All your repositories"}; !slices.Equal(got, want) || n != l.Count() {
		t.Errorf("groups %v with %d items, want %v with %d", got, n, want, l.Count())
	}
	two := New([]Item{{ID: "1", Repo: "acme/web"}, {ID: "2", Repo: "octo/web"}})
	if g := two.Groups(nil); g[0].Name != "acme/web" || g[1].Name != "octo/web" {
		t.Errorf("two owners: %+v", g)
	}
	if got := (Item{Looser: []string{"Looser: it merges."}}).Loosens(); got.Lines[0] != "Looser: it merges." || (Item{}).Loosens() != nil {
		t.Errorf("loosens %v", got)
	}
}

// A reason that only says the title again isn't shown.
func TestReason(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ title, why, want string }{
		{"An agent made no changes #70", "An agent made no changes.", ""},
		{"Main is red", "Main is red", ""},
		{"Review rounds used up #4", "Three reviews asked for changes.", "Three reviews asked for changes."},
	} {
		if got := (Item{Title: tc.title, Why: tc.why}).Reason(); got != tc.want {
			t.Errorf("%q, %q: %q", tc.title, tc.why, got)
		}
	}
}
