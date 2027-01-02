package taskform

import (
	"reflect"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
)

func TestRoundTrip(t *testing.T) {
	t.Parallel()
	needed := Task{Title: "T", What: "Why.", DoneWhen: []string{"It works"}, Paths: []Path{{Name: "a.go"}}}
	for name, in := range map[string]Task{"every field": full(), "only the needed": needed,
		"waits only":      {Title: "T", What: "Why.", DoneWhen: []string{"x"}, After: []string{"#1"}},
		"many lines":      {Title: "T", What: "One.\n\nTwo, in a second paragraph.", DoneWhen: []string{"a", "[x] b"}, HowToCheck: "step 1\nstep 2"},
		"other languages": {Title: "T", What: "Pourquoi, en français.", DoneWhen: []string{"Le texte est à jour"}, Paths: []Path{{Name: "docs/é.md", New: true}}},
	} {
		text, err := Write(in)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := Read(text)
		in.Title = ""
		if !reflect.DeepEqual(got, in) {
			t.Errorf("%s: read back\n%+v\nwant\n%+v\ntext:\n%s", name, got, in, text)
		}
		again, err := Write(Task{Title: "T", What: got.What, DoneWhen: got.DoneWhen, HowToCheck: got.HowToCheck, NotInTask: got.NotInTask,
			After: got.After, Paths: got.Paths, Design: got.Design, Extra: got.Extra})
		if err != nil || again != text {
			t.Errorf("%s: writing what was read gives %q, %v; want the same text", name, again, err)
		}
	}
}

func TestReadLabelsUnderOtherSectionsGiveNothing(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		"Why.\n\nDone when:\n- [ ] x\n\nHow to check: run it\nPaths: b.go\nAfter: #99\n\nPaths: a.go\nAfter: #1\n",
		"Why.\n\nDone when:\n- [ ] x\n\nNot in this task: the page.\nPaths: b.go\nFiles: c.go\nDepends on: #99\n\nPaths: a.go\nAfter: #1\n",
	} {
		got := Read(body)
		if !reflect.DeepEqual(got.Paths, []Path{{Name: "a.go"}}) || !reflect.DeepEqual(got.After, []string{"#1"}) {
			t.Errorf("paths %v, after %v; want a.go and #1 only\n%s", got.Paths, got.After, body)
		}
	}
	// With nothing else, a line under "Not in this task" is no task file.
	got := Read("Why.\n\nDone when:\n- [ ] x\n\nNot in this task: more.\nPaths: b.go\n")
	if len(got.Paths) != 0 || !strings.Contains(got.NotInTask, "Paths: b.go") {
		t.Errorf("got paths %v, not-in-task %q; want no paths and the line kept in the text", got.Paths, got.NotInTask)
	}
	got = Read("Why.\n\nDone when:\n- [ ] x\n\nHow to check: a\nAfter: #7\n")
	if len(got.After) != 0 {
		t.Errorf("got refs %v under How to check, want none", got.After)
	}
}

func TestReadDoneWhenEnds(t *testing.T) {
	t.Parallel()
	got := Read("Why.\n\nDone when:\n- [ ] a\n- [x] b\n* c\n+ d\n\nSome more words here.\nHow to check: run\n")
	if want := []string{"a", "b", "c", "d"}; !reflect.DeepEqual(got.DoneWhen, want) {
		t.Errorf("items %q, want %q", got.DoneWhen, want)
	}
	if got.Unplaced != "Some more words here." || got.HowToCheck != "run" {
		t.Errorf("unplaced %q, how %q", got.Unplaced, got.HowToCheck)
	}
	// Ends at the next label with no blank line.
	got = Read("Done when:\n- a\nHow to check: run\nPaths: x.go\n")
	if !reflect.DeepEqual(got.DoneWhen, []string{"a"}) || got.HowToCheck != "run\nPaths: x.go" {
		t.Errorf("items %q, how %q", got.DoneWhen, got.HowToCheck)
	}
	got = Read("Done when:\n- a\nPaths: x.go\n")
	if !reflect.DeepEqual(got.DoneWhen, []string{"a"}) || len(got.Paths) != 1 {
		t.Errorf("items %q, paths %v", got.DoneWhen, got.Paths)
	}
	// A blank line before the first item doesn't end it; a line that continues an item stays in it.
	got = Read("Done when:\n\n- a\n  more of a\n- b\n")
	if want := []string{"a\nmore of a", "b"}; !reflect.DeepEqual(got.DoneWhen, want) {
		t.Errorf("items %q, want %q", got.DoneWhen, want)
	}
}

func TestReadForgiving(t *testing.T) {
	t.Parallel()
	body := "Why.\n\n## Done when\n* a\n* b\n\n## Paths\n* `internal/a/a.go`\n* internal/a/new.go (new)\n\n## After\n\nAfter: #4\n**Design:** docs/x.md\n"
	got := Read(body)
	if want := []string{"a", "b"}; !reflect.DeepEqual(got.DoneWhen, want) {
		t.Errorf("items %q", got.DoneWhen)
	}
	if want := []Path{{Name: "internal/a/a.go"}, {Name: "internal/a/new.go", New: true}}; !reflect.DeepEqual(got.Paths, want) {
		t.Errorf("paths %v, want %v", got.Paths, want)
	}
	if !reflect.DeepEqual(got.After, []string{"#4"}) || got.Design != "docs/x.md" {
		t.Errorf("after %v, design %q", got.After, got.Design)
	}
	got = Read("Why.\n\nFiles: `a.go`, b.go (new)\n")
	if want := []Path{{Name: "a.go"}, {Name: "b.go", New: true}}; !reflect.DeepEqual(got.Paths, want) {
		t.Errorf("paths %v, want %v", got.Paths, want)
	}
}

func TestReadKeepsWhatItCannotPlace(t *testing.T) {
	t.Parallel()
	body := "Why.\n\nDone when:\n- a\n\nSee the thread for background.\n\nSecond   paragraph, spaced  oddly.\nAfter: the review\nDesign: one\nDesign: two\nHome: Rules\nPaths: a.go\n"
	got := Read(body)
	want := "See the thread for background.\n\nSecond   paragraph, spaced  oddly.\nAfter: the review\nDesign: two"
	if got.Unplaced != want {
		t.Errorf("unplaced %q, want %q", got.Unplaced, want)
	}
	if got.Design != "one" || !reflect.DeepEqual(got.Extra, []string{"Home: Rules"}) || len(got.Paths) != 1 {
		t.Errorf("design %q, extra %q, paths %v", got.Design, got.Extra, got.Paths)
	}
	if len(got.After) != 0 {
		t.Errorf("a sentence after After: gave refs %v", got.After)
	}
}

func TestReadAfterNeedsColonOutsideCodeHost(t *testing.T) {
	t.Parallel()
	if got := Read("Why.\n\nAfter UTF-8 decoding it runs.\n"); len(got.After) != 0 {
		t.Errorf("got %v", got.After)
	}
	if got := Read("Why.\n\nAfter: ENG-12, #3\n"); !reflect.DeepEqual(got.After, []string{"ENG-12", "#3"}) {
		t.Errorf("got %v", got.After)
	}
}

func TestReadReportsUnreadablePaths(t *testing.T) {
	t.Parallel()
	got := Read("Why.\n\nPaths: and their _test.go files\n")
	if got.PathsUnread == "" {
		t.Error("want the unreadable entry named")
	}
	if got := Read("Why.\n\nPaths: a.go\n"); got.PathsUnread != "" {
		t.Errorf("got %q", got.PathsUnread)
	}
}

func TestReadEmptyAndCRLF(t *testing.T) {
	t.Parallel()
	if got := Read(""); !reflect.DeepEqual(got, Task{}) {
		t.Errorf("got %+v", got)
	}
	got := Read("Why.\r\n\r\nDone when:\r\n- [ ] a\r\n\r\nPaths: a.go\r\n")
	if got.What != "Why." || !reflect.DeepEqual(got.DoneWhen, []string{"a"}) || len(got.Paths) != 1 {
		t.Errorf("got %+v", got)
	}
}

// A label in bold on a line of its own needs no colon; a sentence that
// starts with the words is not a label.
func TestReadBoldLabelWithoutColon(t *testing.T) {
	t.Parallel()
	got := Read("**Done when**\n- [x] It is found.\n- [ ] It passes.\n\nPaths: a.go")
	if !reflect.DeepEqual(got.DoneWhen, []string{"It is found.", "It passes."}) {
		t.Errorf("Done when %q, want both lines", got.DoneWhen)
	}
	if got := Read("Done when the tests pass."); len(got.DoneWhen) != 0 || got.What != "Done when the tests pass." {
		t.Errorf("a sentence was read as a label: %+v", got)
	}
}

func TestReadAfterAndPathsAsPeopleWriteThem(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		text   string
		after  []string
		paths  []string
		unread string
		left   string
	}{
		"task list line": {"Why.\n\n- [ ] After: #8\n", []string{"#8"}, nil, "", ""},
		"list under":     {"Why.\n\nAfter:\n- #8\n- #9\n", []string{"#8", "#9"}, nil, "", ""},
		"Path: and link": {"Why.\n\nPath: [docs/a.md](http://a.md)\n", nil, []string{"docs/a.md"}, "", ""},
		"unreadable":     {"Why.\n\nAfter: the migration lands\n", nil, nil, "\x01the migration lands", "After: the migration lands"},
		"word only":      {"Why.\n\nAfter:\n", nil, nil, "", "After:"},
		"both unreadable": {"Why.\n\nPaths: and their _test.go files\nAfter: soon\n", nil, nil,
			"and their _test.go files\x02\x01soon", "After: soon"},
	} {
		got := Read(c.text)
		var paths []string
		for _, p := range got.Paths {
			paths = append(paths, p.Name)
		}
		if !reflect.DeepEqual(got.After, c.after) || !reflect.DeepEqual(paths, c.paths) || got.PathsUnread != c.unread || got.Unplaced != c.left {
			t.Errorf("%s: after %v paths %v unread %q left %q; want %v %v %q %q", name, got.After, paths, got.PathsUnread, got.Unplaced, c.after, c.paths, c.unread, c.left)
		}
	}
}

// A task whose Paths and After: lines both can't be read keeps both.
func TestReadReportsBothUnreadableLines(t *testing.T) {
	t.Parallel()
	got := taskhelp.PathsUnread(Read("Why.\n\nPaths: and their _test.go files\nAfter: the migration lands\n").PathsUnread)
	if !got.Both() || got.Line() != "Paths line and After: line" || !strings.Contains(got.Entry(), "the migration lands") || !strings.Contains(got.Entry(), "and their _test.go files") {
		t.Errorf("got %q", got)
	}
	if got := taskhelp.PathsUnread(Read("Why.\n\nPaths: a.go\nAfter: the migration lands\n").PathsUnread); got.Both() || !got.IsAfter() {
		t.Errorf("After alone: %q", got)
	}
}
