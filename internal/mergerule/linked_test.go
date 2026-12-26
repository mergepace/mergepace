package mergerule

import (
	"slices"
	"strings"
	"testing"
)

// The list's lines: two or more folders or globs joined by +, tidied as
// typed, refused in plain words when they can't be used.
func TestLinkedFoldersError(t *testing.T) {
	t.Parallel()
	for _, ok := range [][]string{nil, {}, {"backend/migrations + backend/db"}, {"services/*/proto + gen/**", "a + b + c"}} {
		if err := LinkedFoldersError(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	many := make([]string, MaxLinkedGroups+1)
	for i := range many {
		many[i] = strings.Repeat("a", i+1) + " + b"
	}
	wide := []string{strings.Repeat("x + ", MaxLinkedPerGroup) + "y"}
	for _, bad := range [][]string{{"backend/db"}, {"a + "}, {". + a"}, {"/a + b"}, {"a/ + b"}, {"../a + b"}, {"a + a"},
		{"a, b + c"}, {"a + b", "a + b"}, {"[a + b"}, {"a\u200b + b"}, many, wide} {
		if err := LinkedFoldersError(bad); err == nil {
			t.Errorf("%q accepted", bad)
		} else if strings.Contains(err.Error(), "\n") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	got := CleanLinkedFolders([]string{" backend/migrations/ +backend/db ", "", "backend/migrations + backend/db", "a + a + b"})
	if want := []string{"backend/migrations + backend/db", "a + b"}; !slices.Equal(got, want) {
		t.Errorf("cleaned: %q, want %q", got, want)
	}
	if got := CleanLinkedFolders(nil); got == nil {
		t.Error("an emptied list must stay a choice of none, not nil")
	}
}

// A change in one folder of a group counts as a change in all of them; an
// empty list changes nothing; a list that can't be read links everything.
func TestLinkedWiden(t *testing.T) {
	t.Parallel()
	l := LinkedOf([]string{"backend/migrations + backend/db", "api/*.proto + gen/**"})
	dirs, all := l.Widen([]string{"backend/migrations/0001.sql"}, []string{"backend/migrations"}, false)
	if want := []string{"backend/db", "backend/migrations"}; all || !slices.Equal(dirs, want) {
		t.Errorf("migration: %q %v, want %q", dirs, all, want)
	}
	dirs, _ = l.Widen([]string{"backend/db/gen/models.go"}, []string{"backend/db/gen"}, false)
	if want := []string{"backend/db", "backend/db/gen", "backend/migrations"}; !slices.Equal(dirs, want) {
		t.Errorf("deeper file: %q, want %q", dirs, want)
	}
	dirs, _ = l.Widen([]string{"api/user.proto"}, []string{"api"}, false)
	if want := []string{"api", "api/*.proto", "gen/**"}; !slices.Equal(dirs, want) {
		t.Errorf("glob: %q, want %q", dirs, want)
	}
	dirs, all = l.Widen([]string{"web/app.go"}, []string{"web"}, false)
	if all || !slices.Equal(dirs, []string{"web"}) {
		t.Errorf("outside every group: %q %v", dirs, all)
	}
	if dirs, all := (Linked{}).Widen([]string{"backend/db/x.go"}, []string{"backend/db"}, false); all || !slices.Equal(dirs, []string{"backend/db"}) {
		t.Errorf("empty list: %q %v", dirs, all)
	}
	if LinkedOf(nil).Every() || LinkedOf([]string{}).Every() {
		t.Error("an empty list must not link every folder")
	}
	bad := LinkedOf([]string{"backend/db"})
	if !bad.Every() {
		t.Fatal("a list that can't be read must link every folder")
	}
	if _, all := bad.Widen([]string{"web/app.go"}, []string{"web"}, false); !all {
		t.Error("unreadable: a change must count for every folder")
	}
	if _, all := bad.Widen(nil, nil, false); all {
		t.Error("unreadable: no change stays no change")
	}
}

// Removing a line is looser and says so first; adding one is stricter.
func TestLinkedChanges(t *testing.T) {
	t.Parallel()
	a, b := "backend/migrations + backend/db", "api + gen"
	ch := LinkedChanges([]string{a, b}, []string{b})
	if len(ch) != 1 || ch[0].Kind != ChangeLooser || !strings.HasPrefix(ch[0].Text, "Looser: ") || !strings.Contains(ch[0].Text, a) {
		t.Errorf("removed: %+v", ch)
	}
	ch = LinkedChanges(nil, []string{a})
	if len(ch) != 1 || ch[0].Kind != ChangeStricter {
		t.Errorf("added: %+v", ch)
	}
	if ch := LinkedChanges([]string{a}, []string{a}); len(ch) != 0 {
		t.Errorf("unchanged: %+v", ch)
	}
	if got := WidenLinkedFolders([]string{a}, []string{b, a}); !slices.Equal(got, []string{a, b}) {
		t.Errorf("widened: %q", got)
	}
}
