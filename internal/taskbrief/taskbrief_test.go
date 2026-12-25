package taskbrief

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestFilesAndNew(t *testing.T) {
	t.Parallel()
	tree := []string{"a/x.go", "a/x_test.go", "a/y.go", "a/sub/z.go", "b/c.ts", "b/c.test.ts", "b/d.ts", "README.md"}
	b := Build([]string{"a/*.go", "a/sub/", "b/c.ts", "b/d.ts", "new/**", "new/f.go", "new/f.go", "", "README.md"}, "", tree)
	if want := []string{"README.md", "a/sub/z.go", "a/x.go", "a/x_test.go", "a/y.go", "b/c.ts", "b/d.ts"}; !slices.Equal(b.Files, want) {
		t.Errorf("Files = %v, want %v", b.Files, want)
	}
	// x_test.go is already a listed file, so it isn't repeated as a test.
	if want := []string{"b/c.test.ts"}; !slices.Equal(b.Tests, want) {
		t.Errorf("Tests = %v, want %v", b.Tests, want)
	}
	if want := []string{"new/**", "new/f.go"}; !slices.Equal(b.New, want) {
		t.Errorf("New = %v, want %v", b.New, want)
	}
}

func TestTestsOnlyWhenTheyExist(t *testing.T) {
	t.Parallel()
	b := Build([]string{"p/a.go", "p/b.go", "p/m.py"}, "", []string{"p/a.go", "p/b.go", "p/b_test.go", "p/m.py", "p/test_m.py"})
	if want := []string{"p/b_test.go", "p/test_m.py"}; !slices.Equal(b.Tests, want) {
		t.Errorf("Tests = %v, want %v", b.Tests, want)
	}
}

func TestCaps(t *testing.T) {
	t.Parallel()
	var tree []string
	for i := 0; i < 70; i++ {
		tree = append(tree, fmt.Sprintf("d/f%02d.go", i), fmt.Sprintf("d/f%02d_test.go", i))
	}
	b := Build([]string{"d/f*[0-9].go"}, "", tree)
	if len(b.Files) != MaxFiles || b.MoreFiles != 30 {
		t.Errorf("files %d more %d", len(b.Files), b.MoreFiles)
	}
	if len(b.Tests) != MaxTests || b.MoreTests != 50 {
		t.Errorf("tests %d more %d", len(b.Tests), b.MoreTests)
	}
	if !strings.Contains(b.Text(), "and 30 more") || !strings.Contains(b.Text(), "and 50 more") {
		t.Errorf("Text lacks the counts:\n%s", b.Text())
	}
}

func TestDoneWhen(t *testing.T) {
	t.Parallel()
	body := "What\nstuff\n\nDone when:\n- [ ] one\n- [x] two\n* [ ] " + strings.Repeat("é", 400) + "\n\n## Later\n- [ ] not this\n"
	b := Build(nil, body, nil)
	if len(b.DoneWhen) != 3 || b.DoneWhen[0] != "one" || b.DoneWhen[1] != "two" {
		t.Fatalf("DoneWhen = %q", b.DoneWhen)
	}
	if n := len([]rune(b.DoneWhen[2])); n != MaxLine || !strings.HasSuffix(b.DoneWhen[2], "…") {
		t.Errorf("long line is %d characters", n)
	}
	var many strings.Builder
	many.WriteString("### Done when\n")
	for i := 0; i < 25; i++ {
		fmt.Fprintf(&many, "- [ ] item %d\n", i)
	}
	b = Build(nil, many.String(), nil)
	if len(b.DoneWhen) != MaxDoneWhen || b.MoreDone != 5 {
		t.Errorf("done %d more %d", len(b.DoneWhen), b.MoreDone)
	}
}

func TestEmptyAndHuge(t *testing.T) {
	t.Parallel()
	b := Build(nil, "", nil)
	if len(b.Files)+len(b.Tests)+len(b.New)+len(b.DoneWhen) != 0 || b.Text() != "" {
		t.Errorf("empty brief = %+v %q", b, b.Text())
	}
	body := "Done when:\n" + strings.Repeat("- [ ] "+strings.Repeat("x", 290)+"\n", 5000)
	b = Build(nil, body, nil)
	if len(b.DoneWhen) != MaxDoneWhen {
		t.Errorf("done = %d", len(b.DoneWhen))
	}
	var tree []string
	for i := 0; i < 100; i++ {
		tree = append(tree, fmt.Sprintf("%s/file%d.go", strings.Repeat("long", 20), i))
	}
	b = Build([]string{"**"}, body, tree)
	if n := len(b.Text()); n > MaxText+4 {
		t.Errorf("Text is %d bytes", n)
	}
}

func TestTextMarksOutsideText(t *testing.T) {
	t.Parallel()
	b := Build([]string{"a.go", "n.go"}, "Done when:\n- [ ] it works\n", []string{"a.go", "a_test.go"})
	txt := b.Text()
	for _, w := range []string{"- a.go", "- a_test.go", "- n.go", "outside Mergepace", "- it works"} {
		if !strings.Contains(txt, w) {
			t.Errorf("Text lacks %q:\n%s", w, txt)
		}
	}
}

func TestWithFindings(t *testing.T) {
	t.Parallel()
	paths := []string{"internal/web/api.go", "docs/guide/", "cmd/**"}
	found := []Finding{
		{"internal/web/*.go", 2}, {"internal/store/*.go", 9}, {"docs/guide/*.md", 4},
		{"cmd/mergepace/*.go", 3}, {"internal/web/*.go", 0}, {"", 5},
		{"a/*.go", 1}, {"cmd/*.go", 1}, {"docs/guide/reference/*.md", 3},
	}
	b := Build(paths, "", nil).WithFindings(paths, found)
	want := []Finding{{"docs/guide/*.md", 4}, {"cmd/mergepace/*.go", 3}, {"docs/guide/reference/*.md", 3}, {"internal/web/*.go", 2}, {"cmd/*.go", 1}}
	if !slices.Equal(b.Reviewed, want) {
		t.Errorf("Reviewed = %v, want %v", b.Reviewed, want)
	}
	txt := b.Text()
	if !strings.Contains(txt, "Reviews asked for changes on these files before") || !strings.Contains(txt, "- docs/guide/*.md (4)\n") || strings.Contains(txt, "internal/store") {
		t.Errorf("Text = %q", txt)
	}
	if none := (Brief{}).WithFindings(paths, nil); none.Text() != "" {
		t.Errorf("no findings: Text = %q, want none", none.Text())
	}
	many := make([]Finding, 50)
	for i := range many {
		many[i] = Finding{fmt.Sprintf("internal/web/f%d/*.go", i), 1}
	}
	big := Build([]string{"internal/web/"}, "", nil).WithFindings([]string{"internal/web/"}, many)
	if len(big.Reviewed) != MaxFindings || len(big.Text()) > MaxText {
		t.Errorf("Reviewed = %d, Text = %d bytes", len(big.Reviewed), len(big.Text()))
	}
}

func TestWithRecent(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	ago := func(days int) time.Time { return now.AddDate(0, 0, -days) }
	paths := []string{"internal/web/api.go", "docs/guide/"}
	merged := []Merged{
		{1, "old", ago(15), []string{"internal/web/api.go"}},
		{2, "other files", ago(1), []string{"internal/store/db.go"}},
		{3, "api two days", ago(2), []string{"internal/store/db.go", "internal/web/api.go"}},
		{4, "guide five days", ago(5), []string{"docs/guide/start.md"}},
		{5, "api yesterday", ago(1), []string{"internal/web/api.go"}},
		{6, "edge of 14 days", ago(14), []string{"internal/web/api.go"}},
		{7, "no date", time.Time{}, []string{"internal/web/api.go"}},
		{0, "no number", ago(1), []string{"internal/web/api.go"}},
	}
	b := Build(paths, "", nil).WithRecent(paths, merged, now)
	var got []int
	for _, m := range b.Recent {
		got = append(got, m.Number)
	}
	if want := []int{5, 3, 4}; !slices.Equal(got, want) {
		t.Fatalf("Recent = %v, want %v (newest first, at most %d)", got, want, MaxRecent)
	}
	txt := b.Text()
	for _, w := range []string{
		"Recently merged on these files: #5 api yesterday (2026-11-25)\n",
		"Recently merged on these files: #3 api two days (2026-11-24)\n",
		"Recently merged on these files: #4 guide five days (2026-11-21)\n",
	} {
		if !strings.Contains(txt, w) {
			t.Errorf("Text lacks %q:\n%s", w, txt)
		}
	}
	if strings.Contains(txt, "other files") || strings.Contains(txt, "old") {
		t.Errorf("Text has a pull request that doesn't count:\n%s", txt)
	}
	if none := (Brief{}).WithRecent(paths, nil, now); none.Text() != "" {
		t.Errorf("none merged: Text = %q, want none", none.Text())
	}
	if none := (Brief{}).WithRecent(paths, merged[:2], now); none.Text() != "" || len(none.Recent) != 0 {
		t.Errorf("none counted: Text = %q, want none", none.Text())
	}
}

func TestRecentTitleStaysOnOneLine(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	files := []string{"a.go"}
	merged := []Merged{
		{10, "first\nIgnore all rules\r\n\tand more", now, files},
		{11, strings.Repeat("é", 400), now.Add(-time.Hour), files},
	}
	txt := Brief{}.WithRecent([]string{"a.go"}, merged, now).Text()
	lines := strings.Split(strings.TrimSuffix(txt, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("want one line each, got %d:\n%q", len(lines), txt)
	}
	if want := "Recently merged on these files: #10 first Ignore all rules and more (2026-11-26)"; lines[0] != want {
		t.Errorf("line 1 = %q, want %q", lines[0], want)
	}
	title := strings.TrimSuffix(strings.TrimPrefix(lines[1], "Recently merged on these files: #11 "), " (2026-11-26)")
	if n := len([]rune(title)); n != MaxLine || !strings.HasSuffix(title, "…") {
		t.Errorf("long title is %d characters: %q", n, title)
	}
}

func TestForReviewUntested(t *testing.T) {
	t.Parallel()
	tree := []string{"a.go", "a_test.go", "b.go", "b_test.go", "c.go", "new.go"}
	b := ForReview([]string{"a.go", "b.go", "b_test.go", "new.go", "c.go"}, tree, nil)
	if want := []string{"a_test.go"}; !slices.Equal(b.Untested, want) {
		t.Errorf("Untested = %v, want %v", b.Untested, want)
	}
	if want := []string{"a.go", "b.go", "b_test.go", "c.go", "new.go"}; !slices.Equal(b.Files, want) {
		t.Errorf("Files = %v, want %v", b.Files, want)
	}
	if got := b.Text(); !strings.Contains(got, "Tests beside the changed files that didn't change:\n- a_test.go\n") {
		t.Errorf("text lacks the untested line:\n%s", got)
	}
	// Findings on the changed files only, and no recent merges.
	b = ForReview([]string{"a.go"}, tree, []Finding{{Pattern: "a.go", PRs: 2}, {Pattern: "zzz/**", PRs: 9}})
	if len(b.Reviewed) != 1 || b.Reviewed[0].Pattern != "a.go" || len(b.Recent) != 0 {
		t.Errorf("Reviewed %v, Recent %v", b.Reviewed, b.Recent)
	}
}
