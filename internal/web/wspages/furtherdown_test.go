package wspages

import (
	"fmt"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/featurelist"
)

func repos(n int) []Added {
	var out []Added
	for i := range n {
		out = append(out, Added{Name: fmt.Sprintf("acme/r%03d", i), Rules: i % 7, Docs: i % 3, Href: fmt.Sprintf("/r/acme/r%03d/knowledge", i)})
	}
	return out
}

// The first look lists the 5 that added the most, then offers the rest.
func TestFurtherDownTopFive(t *testing.T) {
	t.Parallel()
	f := FurtherDown(repos(40), "", false)
	if len(f.Rows) != Top || !f.SeeAll || f.Total != 40 {
		t.Fatalf("%d rows, see all %v, total %d; want %d rows, See all, 40", len(f.Rows), f.SeeAll, f.Total, Top)
	}
	for i := 1; i < len(f.Rows); i++ {
		if f.Rows[i-1].Title > f.Rows[i].Title && f.Rows[i-1].Line == f.Rows[i].Line {
			t.Errorf("rows %d and %d are out of order: %q before %q", i-1, i, f.Rows[i-1].Title, f.Rows[i].Title)
		}
	}
}

// Repositories that added nothing are not "the most"; with few of them
// there is nothing more to see.
func TestFurtherDownSkipsEmpty(t *testing.T) {
	t.Parallel()
	in := []Added{{Name: "a/one", Rules: 1}, {Name: "a/two"}, {Name: "a/three"}}
	f := FurtherDown(in, "", false)
	if len(f.Rows) != 1 || f.Rows[0].Title != "a/one" || !f.SeeAll {
		t.Errorf("rows %v, see all %v; want a/one alone, and See all for the other two", f.Rows, f.SeeAll)
	}
	if f := FurtherDown(in[:1], "", false); f.SeeAll {
		t.Error("offered See all with one repository and all of it listed")
	}
	if f := FurtherDown(in[1:], "", false); len(f.Rows) != 0 || !f.SeeAll {
		t.Errorf("rows %v, see all %v; want none and See all", f.Rows, f.SeeAll)
	}
}

// A search matches names among those given and nothing else, and shows
// at most ShowMost rows, saying how many it left out.
func TestFurtherDownSearchAndCap(t *testing.T) {
	t.Parallel()
	in := repos(312)
	f := FurtherDown(in, "r01", false)
	if f.Matched != 10 || len(f.Rows) != 10 {
		t.Errorf("matched %d, rows %d; want 10 and 10", f.Matched, len(f.Rows))
	}
	for _, r := range f.Rows {
		if !strings.Contains(r.Title, "r01") {
			t.Errorf("%s doesn't match", r.Title)
		}
	}
	if f := FurtherDown(in, "NOPE", false); len(f.Rows) != 0 || f.Matched != 0 {
		t.Errorf("a name nobody has found %d rows", len(f.Rows))
	}
	all := FurtherDown(in, "", true)
	if len(all.Rows) != ShowMost || all.More != 312-ShowMost {
		t.Errorf("see all: %d rows, %d more; want %d and %d", len(all.Rows), all.More, ShowMost, 312-ShowMost)
	}
	if got := FurtherDown(in, " acme ", false); len(got.Rows) != ShowMost {
		t.Errorf("a search matching everything drew %d rows, want %d", len(got.Rows), ShowMost)
	}
}

func TestAddedLine(t *testing.T) {
	t.Parallel()
	for in, want := range map[Added]string{
		{Rules: 2, Docs: 1}: "2 rules and 1 document or skill.",
		{Rules: 1}:          "1 rule.",
		{Docs: 3}:           "3 documents and skills.",
		{}:                  "Nothing added of its own.",
	} {
		if got := in.Line(); got != want {
			t.Errorf("%+v: %q, want %q", in, got, want)
		}
	}
}

// Knowledge is a tab with two repositories or more, named as a repository's
// page is; the rows that moved there are found by it.
func TestKnowledgeTab(t *testing.T) {
	t.Parallel()
	names := func(repos int) (out []string) {
		for _, tab := range Tabs("/w/acme", featurelist.Home, repos) {
			out = append(out, tab.Text)
		}
		return out
	}
	if got := strings.Join(names(2), ","); got != "Home,Defaults,Knowledge,People,Workspace" {
		t.Errorf("tabs %s", got)
	}
	if got := strings.Join(names(1), ","); got != "Home,People,Workspace" {
		t.Errorf("tabs with one repository: %s", got)
	}
	for _, id := range []string{"d5", "d6", "addrule", "docs2", "r2", "files", "code"} {
		if !OnKnowledge(id) {
			t.Errorf("%s is not on Knowledge", id)
		}
	}
	for _, id := range []string{"d4", "level", "atonce", "", "nothing"} {
		if OnKnowledge(id) {
			t.Errorf("%s is on Knowledge", id)
		}
	}
}

// A repository's line says how many tasks got its documents only when that
// is known: a 0 never shows.
func TestAddedLineSaysSent(t *testing.T) {
	t.Parallel()
	if got := (Added{Rules: 1, Sent: 12}).Line(); got != "1 rule. Documents and skills went with 12 tasks in the last 30 days." {
		t.Errorf("line: %q", got)
	}
	if got := (Added{Rules: 1}).Line(); strings.Contains(got, "tasks") || strings.Contains(got, "0") {
		t.Errorf("unknown sent shown: %q", got)
	}
}
