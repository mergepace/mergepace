package route

import (
	"fmt"
	"github.com/mergepace/mergepace/internal/taskform"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/events"
)

func TestFlakyUnitsAndText(t *testing.T) {
	t.Parallel()
	d := events.FlakyDetail("0123456789abcdef", "test (ubuntu)", []string{"TestA", "TestB", "TestC"})
	names, jobOnly := FlakyUnits(d, 2)
	if jobOnly || strings.Join(names, ",") != "TestA,TestB" {
		t.Fatalf("units = %v, jobOnly %v", names, jobOnly)
	}
	body := FlakyIssueBody("TestA", false, d, "https://h/runs/9", "")
	for _, want := range []string{"`TestA`", "test (ubuntu)", "0123456", "Done when:\n- [ ] The test passes 50 times in a row", "https://h/runs/9"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q:\n%s", want, body)
		}
	}
	if FlakyIssueTitle("TestA") != "Flaky test: TestA" {
		t.Error("title")
	}

	jd := events.FlakyDetail("0123456789abcdef", "lint", nil)
	names, jobOnly = FlakyUnits(jd, 5)
	if !jobOnly || len(names) != 1 || names[0] != "lint" {
		t.Fatalf("job only: %v %v", names, jobOnly)
	}
	if !strings.Contains(FlakyIssueBody("lint", true, jd, "", ""), "matched by job only") {
		t.Error("a job-only issue doesn't say so")
	}
	if c := FlakyIssueComment("lint", true, jd, "https://h/runs/9"); !strings.Contains(c, "test job `lint`") || !strings.Contains(c, "one comment a day") || !strings.Contains(c, "https://h/runs/9") || !strings.Contains(c, "matched by job only") {
		t.Errorf("comment = %q", c)
	}
}

func TestSafeFlakyName(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"TestA/sub_case-1": "TestA/sub_case-1",
		"x`@acme/everyone": "x__acme/everyone",
		"a\r\nb  c":        "a b c",
		"<b>#12</b>":       "_b__12_/b_",
		"":                 "",
	} {
		if got := SafeFlakyName(in); got != want {
			t.Errorf("SafeFlakyName(%q) = %q, want %q", in, got, want)
		}
	}
	if n := len(SafeFlakyName(strings.Repeat("a", 500))); n > 100 {
		t.Errorf("name of %d characters", n)
	}
}

func TestFlakyIssuePathsLine(t *testing.T) {
	t.Parallel()
	d := events.FlakyDetailFiles("0123456789abcdef", "test", []string{"TestA", "TestB"}, []string{"pkg/a_test.go", "/etc/passwd"})
	names, files, jobOnly := FlakyUnitFiles(d, 5)
	if jobOnly || strings.Join(names, ",") != "TestA,TestB" || strings.Join(files, ",") != "pkg/a_test.go," {
		t.Fatalf("units = %v, files %q, jobOnly %v", names, files, jobOnly)
	}
	if b := FlakyIssueBody("TestA", false, d, "", "pkg/a_test.go"); !strings.Contains(b, "\nPaths: pkg/a_test.go\n") {
		t.Errorf("body lacks the Paths line:\n%s", b)
	}
	for _, bad := range []string{"", "/etc/passwd", "../x.go", "a/../b.go", "a b.go", "https://x/y.go", "a/b/", "x`y.go"} {
		if b := FlakyIssueBody("TestA", false, d, "", bad); strings.Contains(b, "Paths:") {
			t.Errorf("file %q gave a Paths line:\n%s", bad, b)
		}
	}
}

func TestFlakyGroupBodyListsTwentyAndIsSafe(t *testing.T) {
	t.Parallel()
	var names []string
	for i := 0; i < 30; i++ {
		names = append(names, fmt.Sprintf("T%02d", i))
	}
	detail := events.FlakyDetail("abc123", "unit", names)
	b := FlakyGroupBody("un`it@", names, 30, detail, "")
	if !strings.Contains(b, "`T19`") || strings.Contains(b, "`T20`") || !strings.Contains(b, "and 10 more") || strings.ContainsAny(strings.SplitN(b, "\n", 2)[0], "@") {
		t.Errorf("body:\n%s", b)
	}
	if FlakyTogether != 3 {
		t.Errorf("FlakyTogether = %d", FlakyTogether)
	}
}

// The flaky test issue follows the design: the lines the task list reads
// stay on their own line, the setting is under the fold, and the last line
// says who wrote it.
func TestFlakyIssueBodyFormat(t *testing.T) {
	t.Parallel()
	d := events.FlakyDetailFiles("0123456789abcdef", "test", []string{"TestA"}, []string{"pkg/a_test.go"})
	b := FlakyIssueBody("TestA", false, d, "https://h/runs/9", "pkg/a_test.go")
	for _, want := range []string{"`TestA` failed and then passed on the same commit, `0123456`.", "[See the run that passed](https://h/runs/9)", "**Next:** find why it fails at random", "\n\nDone when:\n- [ ] The test passes 50 times in a row", "\n\nPaths: pkg/a_test.go\n\n", "<summary>For engineers</summary>", "`flaky.issues`", "<sub>Opened by Mergepace</sub>"} {
		if !strings.Contains(b, want) {
			t.Errorf("body lacks %q:\n%s", want, b)
		}
	}
}

// Both kinds of flaky issue are tasks in the one layout: the reader finds
// their Done when and Paths, the proof comes before Next, and the small line
// is last.
func TestFlakyIssuesAreTasksInTheOneLayout(t *testing.T) {
	t.Parallel()
	d := events.FlakyDetailFiles("0123456789abcdef", "test", []string{"TestA"}, []string{"pkg/a_test.go"})
	for name, b := range map[string]string{
		"one":   FlakyIssueBody("TestA", false, d, "https://h/runs/9", "pkg/a_test.go"),
		"group": FlakyGroupBody("test", []string{"TestA", "TestB"}, 2, d, "https://h/runs/9"),
	} {
		form := taskform.Read(b)
		if len(form.DoneWhen) != 1 || !strings.Contains(form.DoneWhen[0], "50 times in a row") {
			t.Errorf("%s: Done when read as %q:\n%s", name, form.DoneWhen, b)
		}
		if name == "one" && strings.Join(form.PathNames(), ",") != "pkg/a_test.go" {
			t.Errorf("%s: Paths read as %q", name, form.PathNames())
		}
		if strings.Index(b, "[See the run") > strings.Index(b, "**Next:**") {
			t.Errorf("%s: the proof link comes after Next:\n%s", name, b)
		}
		if !strings.HasSuffix(b, "</sub>") {
			t.Errorf("%s: the small line is not last:\n%s", name, b)
		}
	}
}
