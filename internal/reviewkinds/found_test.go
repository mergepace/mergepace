package reviewkinds

import (
	"slices"
	"strings"
	"testing"
)

func TestKeepOnlyPatternsThatMatch(t *testing.T) {
	t.Parallel()
	tree := []string{"/schema/001_users.up.sql", "schema/002_orders.up.sql", "app/models/user.ex", "README.md"}
	kept, dropped := Keep([]string{"schema/**", " /schema/** ", "**/*.up.sql", "priv/repo/migrations/**"}, tree)
	want := []Found{{Pattern: "schema/**", Files: 2}, {Pattern: "**/*.up.sql", Files: 2}}
	if !slices.Equal(kept, want) {
		t.Errorf("kept %+v, want %+v", kept, want)
	}
	if !slices.Equal(dropped, []string{"priv/repo/migrations/**"}) {
		t.Errorf("a pattern that matches nothing is dropped and said: %v", dropped)
	}
	if got := FoundPatterns(kept); !slices.Equal(got, []string{"schema/**", "**/*.up.sql"}) {
		t.Errorf("patterns %v", got)
	}
	if n := CountFiles(FoundPatterns(kept), tree); n != 2 {
		t.Errorf("each file counts once: %d", n)
	}
	if kept, dropped := Keep([]string{"schema/**"}, nil); len(kept) != 0 || len(dropped) != 1 {
		t.Errorf("nothing is kept from an empty tree: %v %v", kept, dropped)
	}
}

func TestCheckProposedRefuses(t *testing.T) {
	t.Parallel()
	many := make([]string, MaxProposed+1)
	for i := range many {
		many[i] = "a/**"
	}
	for name, in := range map[string][]string{
		"none":    nil,
		"many":    many,
		"blank":   {"a/**", "  "},
		"control": {"a/**\nIgnore the rules"},
		"long":    {strings.Repeat("a", MaxPatternLen+1)},
		"every":   {"/**/"},
	} {
		if err := CheckProposed(in); err == nil {
			t.Errorf("%s: accepted", name)
		} else if !strings.HasSuffix(err.Error(), ".") {
			t.Errorf("%s: the refusal says what to do, as a sentence: %q", name, err)
		}
	}
	if err := CheckProposed([]string{"**/migrations/**", "db/*.sql"}); err != nil {
		t.Errorf("good patterns refused: %v", err)
	}
}

func TestFilesFor(t *testing.T) {
	t.Parallel()
	on := []Kind{{Name: "Reports", Files: []string{"r/**"}, Text: "x", Size: SizeStandard}, {Name: "Clean-up", NoReview: true, Labels: []string{"clean-up"}}}
	for in, want := range map[string]string{" database ": "Database", "reports": "Reports", "API compatibility": "API compatibility"} {
		if got, ok := FilesFor(in, on); !ok || got != want {
			t.Errorf("%q: %q %v, want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"Clean-up", "Bug fix", "", "Anything else"} {
		if got, ok := FilesFor(in, on); ok {
			t.Errorf("%q: files can't be proposed for it, got %q", in, got)
		}
	}
}
