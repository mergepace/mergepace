package mergerule

import (
	"slices"
	"strings"
	"testing"
)

// A file counts for no folder only when it was added and sits directly in a
// listed folder (#498); everything else, and everything unsure, counts.
func TestWithoutStandalone(t *testing.T) {
	t.Parallel()
	folders := []string{"docs/changes"}
	for name, c := range map[string]struct {
		files, added, folders, want []string
	}{
		"added in the folder":        {[]string{"docs/changes/a.md"}, []string{"docs/changes/a.md"}, folders, nil},
		"changed there":              {[]string{"docs/changes/a.md"}, nil, folders, []string{"docs/changes/a.md"}},
		"added below it":             {[]string{"docs/changes/x/a.md"}, []string{"docs/changes/x/a.md"}, folders, []string{"docs/changes/x/a.md"}},
		"added beside it":            {[]string{"docs/changes2/a.md"}, []string{"docs/changes2/a.md"}, folders, []string{"docs/changes2/a.md"}},
		"another case":               {[]string{"Docs/changes/a.md"}, []string{"Docs/changes/a.md"}, folders, []string{"Docs/changes/a.md"}},
		"the rest still counts":      {[]string{"docs/changes/a.md", "web/a.go"}, []string{"docs/changes/a.md", "web/a.go"}, folders, []string{"web/a.go"}},
		"no folder listed":           {[]string{"docs/changes/a.md"}, []string{"docs/changes/a.md"}, nil, []string{"docs/changes/a.md"}},
		"a list that can't be read":  {[]string{"docs/changes/a.md"}, []string{"docs/changes/a.md"}, []string{"docs/changes", "docs/**"}, []string{"docs/changes/a.md"}},
		"top-level file, bad folder": {[]string{"go.mod"}, []string{"go.mod"}, []string{"."}, []string{"go.mod"}},
	} {
		if got := WithoutStandalone(c.files, c.added, c.folders); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestStandaloneCandidate(t *testing.T) {
	t.Parallel()
	folders := []string{"docs/changes"}
	if !AnyInStandalone([]string{"web/a.go", "docs/changes/a.md"}, folders) {
		t.Error("a file in a listed folder: want true")
	}
	if AnyInStandalone([]string{"web/a.go", "docs/changes/x/a.md"}, folders) || AnyInStandalone([]string{"docs/changes/a.md"}, []string{"*"}) {
		t.Error("no file in a usable listed folder: want false")
	}
}

func TestStandaloneFoldersError(t *testing.T) {
	t.Parallel()
	for _, ok := range [][]string{nil, {}, {"docs/changes"}, {"changes", "docs/guide/whats new"}} {
		if err := StandaloneFoldersError(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	many := make([]string, MaxStandaloneFolders+1)
	for i := range many {
		many[i] = "f" + strings.Repeat("x", i)
	}
	for _, bad := range [][]string{{""}, {"."}, {"/"}, {"/docs"}, {"docs/"}, {"docs//a"}, {"../docs"}, {"docs/../a"}, {"./docs"}, {"docs/**"}, {"docs/[a]"},
		{`docs\a`}, {" docs"}, {"docs,a"}, {"docs\na"}, {"docs\u202ea"}, {strings.Repeat("a", MaxPattern+1)}, {"docs", "docs"}, many} {
		if err := StandaloneFoldersError(bad); err == nil {
			t.Errorf("%.40q: accepted", bad)
		}
		if got := StandaloneFoldersIn(bad); got != nil {
			t.Errorf("%.40q in force as %.40q, want none (fail closed)", bad, got)
		}
	}
	if got := CleanStandaloneFolders([]string{" docs/changes/ ", "", "docs/changes", "a"}); !slices.Equal(got, []string{"docs/changes", "a"}) {
		t.Errorf("cleaned: %q", got)
	}
}

func TestStandaloneChanges(t *testing.T) {
	t.Parallel()
	got := StandaloneChanges([]string{"a", "b"}, []string{"b", "c"})
	if len(got) != 2 || got[0].Kind != ChangeLooser || !strings.HasPrefix(got[0].Text, "Looser: ") || !strings.Contains(got[0].Text, "in c ") ||
		got[1].Kind != ChangeStricter || !strings.HasPrefix(got[1].Text, "Stricter: ") || !strings.Contains(got[1].Text, "in a ") {
		t.Fatalf("got %+v", got)
	}
	if got := StandaloneChanges([]string{"a", "b"}, []string{"b", "a"}); len(got) != 0 {
		t.Fatalf("another order: %+v", got)
	}
	// Case matters, as it does when a file is compared: "A" is a new folder.
	if got := StandaloneChanges([]string{"a"}, []string{"A"}); len(got) != 2 {
		t.Fatalf("another case: %+v", got)
	}
}
