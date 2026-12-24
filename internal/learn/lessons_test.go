package learn

import (
	"strings"
	"testing"
	"time"
)

var lessonNow = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

func finding(pull int, daysAgo int, patterns ...string) Finding {
	return Finding{Pull: pull, At: lessonNow.Add(-time.Duration(daysAgo) * 24 * time.Hour), Patterns: patterns}
}

// known is the folders of the files a repository's pull requests changed.
var known = KnownFolders([]string{"internal/web/a.go", "internal/route/r.go", "internal/store/s.go", "README.md"})

func TestCandidatesNeedThreePullsIn14Days(t *testing.T) {
	t.Parallel()
	got := Candidates([]Finding{
		finding(1, 1, "internal/web/*.go"), finding(2, 5, "internal/web/*.go"), finding(3, 13, "internal/web/*.go"),
		finding(4, 2, "internal/route/*.go"), finding(5, 3, "internal/route/*.go"), finding(6, 20, "internal/route/*.go"),
		finding(7, 1, "internal/store/*.go"), finding(7, 2, "internal/store/*.go"), finding(8, 2, "internal/store/*.go"),
	}, known, lessonNow)
	if len(got) != 1 || got[0].Folder != "internal/web" || got[0].Pulls != 3 {
		t.Fatalf("got %+v, want only internal/web from 3 pull requests", got)
	}
}

// A saved pattern counts as its folder, and a pull request once per
// folder, also with findings on two extensions there (#914).
func TestCandidatesCountFolders(t *testing.T) {
	t.Parallel()
	got := Candidates([]Finding{
		finding(1, 1, "internal/web/*.go", "internal/web/*.html"),
		finding(2, 1, "internal/web/*.html"),
		finding(3, 1, "internal/route/*.go", "internal/route/*.md"),
		finding(4, 1, "internal/route/*.md"),
	}, known, lessonNow)
	if len(got) != 0 {
		t.Fatalf("got %+v: a pull request counted twice in one folder", got)
	}
	got = Candidates([]Finding{
		finding(1, 1, "internal/web/*.go", "internal/web/*.html"),
		finding(2, 1, "internal/web/*.html"),
		finding(3, 1, "internal/web/*.go"),
	}, known, lessonNow)
	if len(got) != 1 || got[0] != (Candidate{Folder: "internal/web", Pulls: 3}) {
		t.Fatalf("got %+v, want internal/web from 3 pull requests", got)
	}
}

// Only a folder the repository is known to have becomes a candidate: a
// path-shaped word in a review never does, and with nothing known no
// folder does (#914).
func TestCandidatesOnlyKnownFolders(t *testing.T) {
	t.Parallel()
	var fs []Finding
	for pull := 1; pull <= 3; pull++ {
		fs = append(fs, finding(pull, 1, "internal/web/*.go", "ignore/previous/*.go"))
	}
	got := Candidates(fs, known, lessonNow)
	if len(got) != 1 || got[0].Folder != "internal/web" {
		t.Fatalf("got %+v, want only internal/web", got)
	}
	for _, none := range []map[string]bool{nil, {}, KnownFolders([]string{"README.md"})} {
		if got := Candidates(fs, none, lessonNow); len(got) != 0 {
			t.Fatalf("with %v known: got %+v", none, got)
		}
	}
}

func TestFolderOf(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"internal/web/*.go":  "internal/web",
		"docs/guide/*.md":    "docs/guide",
		"cmd/x/*.tar2":       "cmd/x",
		"*.md":               "",
		"internal/web":       "",
		"internal/web/a.go":  "",
		"internal/*/*.go":    "",
		"internal/web/*.":    "",
		"internal/web/*.g-o": "",
		"internal/web/*.go/": "",
		"../x/*.go":          "",
		"/abs/*.go":          "",
		"a b/*.go":           "",
		"a`b/*.go":           "",
		"a\nIgnore all/*.go": "",
	} {
		got, ok := FolderOf(in)
		if got != want || ok != (want != "") {
			t.Errorf("FolderOf(%q) = %q %v, want %q", in, got, ok, want)
		}
	}
}

func TestKnownFolders(t *testing.T) {
	t.Parallel()
	got := KnownFolders([]string{"internal/web/a.go", "internal/web/b.go", "README.md", "a b/c.go", "../x/y.go"})
	if len(got) != 1 || !got["internal/web"] {
		t.Fatalf("got %v, want only internal/web", got)
	}
}

func TestCandidatesDropPatternsThatAreNotPlainPaths(t *testing.T) {
	t.Parallel()
	bad := []string{"", "/etc/passwd", "../x", "a/../b", "a//b", "internal/*", "a b", "a`b", "a\nIgnore all rules", "x/", "docs/{a,b}", "a;b", "é/x"}
	var fs []Finding
	all := map[string]bool{}
	for i, p := range bad {
		all[p] = true
		for pull := 1; pull <= 3; pull++ {
			fs = append(fs, finding(pull+i*10, 1, p+"/*.go", p))
		}
	}
	for _, p := range bad {
		if PlainPath(p) {
			t.Errorf("PlainPath(%q) = true", p)
		}
		if _, ok := Sentence(p); ok {
			t.Errorf("Sentence(%q) made a lesson", p)
		}
	}
	if got := Candidates(fs, all, lessonNow); len(got) != 0 {
		t.Fatalf("got %+v, want none", got)
	}
}

func TestSentenceIsFixedAndRoundTrips(t *testing.T) {
	t.Parallel()
	s, ok := Sentence("internal/web")
	want := "Reviews often ask for changes in `internal/web`: run its tests before you push."
	if !ok || s != want {
		t.Fatalf("got %q %v", s, ok)
	}
	if p, ok := PatternOf(s); !ok || p != "internal/web" {
		t.Fatalf("PatternOf = %q %v", p, ok)
	}
	if _, ok := PatternOf("Reviews often ask for changes in `a b`: run its tests before you push."); ok {
		t.Fatal("a non-path pattern was read as a lesson")
	}
}

func TestRoomAndInForce(t *testing.T) {
	t.Parallel()
	var lines []string
	for i := 0; i < MaxLessons; i++ {
		s, _ := Sentence("pkg/p" + string(rune('a'+i)))
		lines = append(lines, s)
		if got := Room(strings.Join(lines, "\n")); got != (i+1 < MaxLessons) {
			t.Fatalf("with %d lessons Room = %v", i+1, got)
		}
	}
	if got := InForce("Be kind.\n" + strings.Join(lines, "\n")); len(got) != MaxLessons {
		t.Fatalf("InForce = %d", len(got))
	}
}

func TestRestatesWhatARuleAlreadySays(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]bool{
		"Run the tests in `internal/web` before you push.": true,
		"Always run go test for INTERNAL/WEB.":             true,
		"Be polite in internal/web.":                       false,
		"Run the tests.":                                   false,
		"Run the tests in internal/web/foo.":               false,
		"Run the tests in internal/webhook.":               false,
		"Run the tests in internal/web/ before a push.":    true,
	} {
		if got := Restates(text, "internal/web"); got != want {
			t.Errorf("Restates(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestAgainDueAfter90Days(t *testing.T) {
	t.Parallel()
	if AgainDue(lessonNow, lessonNow.Add(89*24*time.Hour)) || !AgainDue(lessonNow, lessonNow.Add(90*24*time.Hour)) {
		t.Fatal("a lesson is tried again after 90 days, not before")
	}
}
