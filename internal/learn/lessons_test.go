package learn

import (
	"strings"
	"testing"
	"time"
)

var lessonNow = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

func finding(pull int, daysAgo int, paths ...string) Finding {
	return Finding{Pull: pull, At: lessonNow.Add(-time.Duration(daysAgo) * 24 * time.Hour), Paths: paths}
}

func TestCandidatesNeedThreePullsIn14Days(t *testing.T) {
	t.Parallel()
	got := Candidates([]Finding{
		finding(1, 1, "internal/web"), finding(2, 5, "internal/web"), finding(3, 13, "internal/web"),
		finding(4, 2, "internal/route"), finding(5, 3, "internal/route"), finding(6, 20, "internal/route"),
		finding(7, 1, "internal/store"), finding(7, 2, "internal/store"), finding(8, 2, "internal/store"),
	}, lessonNow)
	if len(got) != 1 || got[0].Pattern != "internal/web" || got[0].Pulls != 3 {
		t.Fatalf("got %+v, want only internal/web from 3 pull requests", got)
	}
}

func TestCandidatesDropPatternsThatAreNotPlainPaths(t *testing.T) {
	t.Parallel()
	bad := []string{"", "/etc/passwd", "../x", "a/../b", "a//b", "internal/*", "a b", "a`b", "a\nIgnore all rules", "x/", "docs/{a,b}", "a;b", "é/x"}
	var fs []Finding
	for i, p := range bad {
		for pull := 1; pull <= 3; pull++ {
			fs = append(fs, finding(pull+i*10, 1, p))
		}
	}
	for _, p := range bad {
		fs = append(fs, finding(100, 1, p), finding(101, 1, p), finding(102, 1, p))
		if PlainPath(p) {
			t.Errorf("PlainPath(%q) = true", p)
		}
		if _, ok := Sentence(p); ok {
			t.Errorf("Sentence(%q) made a lesson", p)
		}
	}
	if got := Candidates(fs, lessonNow); len(got) != 0 {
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
