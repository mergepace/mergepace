package reviewkinds

import (
	"slices"
	"testing"
)

// A kind's folder calls it for everything in the folder, however it is typed
// and lists saved before included (#1770).
func TestKindIsCalledByAFolderHoweverTyped(t *testing.T) {
	t.Parallel()
	for _, typed := range []string{"src/**", "src/", "src", "./src", "/src/**"} {
		k := Kind{Name: "Database", Text: "x", Size: SizeStandard, Files: []string{typed}, Builders: &Builders{On: true, Text: "y"}}
		if len(Called([]Kind{k}, Changes{Files: []string{"src/app.py"}, Whole: true})) != 1 {
			t.Errorf("%q: not called for src/app.py", typed)
		}
		if len(Called([]Kind{k}, Changes{Files: []string{"web/app.py"}, Whole: true})) != 0 {
			t.Errorf("%q: called for web/app.py", typed)
		}
		if Covers(k, []string{"src/app.py"}, true) {
			t.Errorf("%q: an approval still counts after src/app.py changed", typed)
		}
		if len(ForTask([]Kind{k}, Task{Paths: []string{"src/app.py"}})) != 1 {
			t.Errorf("%q: builders of a task on src/app.py aren't told", typed)
		}
	}
}

// Less review is said only when a file stops being read.
func TestLooserOnlyWhenAFileIsNoLongerRead(t *testing.T) {
	t.Parallel()
	kind := func(files ...string) []Kind {
		return []Kind{{Name: "Database", Text: "x", Size: SizeStandard, Files: files}}
	}
	for _, c := range []struct {
		was, now []string
		looser   bool
	}{
		{[]string{"src/"}, []string{"src/**"}, false},
		{[]string{"src/db/**"}, []string{"src/**"}, false},
		{[]string{"src/a.go", "src/b/"}, []string{"src"}, false},
		{[]string{"src/**"}, []string{"src/db/**"}, true},
		{[]string{"src/**", "web/**"}, []string{"src/**"}, true},
	} {
		if got := Looser(kind(c.was...), kind(c.now...)); (len(got) > 0) != c.looser {
			t.Errorf("%q → %q: %q, want looser %v", c.was, c.now, got, c.looser)
		}
	}
	if got := Looser(kind("src/**", "web/**"), kind("src/**")); !slices.Equal(got, []string{`Looser: the Database reviewer no longer reads "web/**".`}) {
		t.Errorf("the line is %q", got)
	}
}
