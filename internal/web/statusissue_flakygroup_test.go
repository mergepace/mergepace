package web

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/route"
)

func manyTests(n int) []string {
	var t []string
	for i := 0; i < n; i++ {
		t = append(t, fmt.Sprintf("T%02d", i))
	}
	return t
}

func TestFlakyGroupOneIssueForManyTests(t *testing.T) {
	t.Parallel()
	host := newFakeFlakyHost()
	s := flakyServer(config.FlakyIssuesLines, host)
	ctx := context.Background()
	s.writeFlakyIssues(ctx, "acme/app", flakyWrite(manyTests(25)...), flakyRun)
	if got := host.took(); got != "open Flaky tests: test" {
		t.Fatalf("wrote %q, want one grouped issue", got)
	}
	body := host.bodies[0]
	if !strings.Contains(body, "T19") || strings.Contains(body, "T20") || !strings.Contains(body, "and 5 more") || !strings.Contains(body, "one cause") {
		t.Errorf("body:\n%s", body)
	}
	// Same job again the same day: nothing; a day later: one comment, no second issue.
	s.writeFlakyIssues(ctx, "acme/app", flakyWrite(manyTests(4)...), flakyRun)
	if got := host.took(); got != "" {
		t.Fatalf("same day wrote %q", got)
	}
	host.active = map[int]bool{}
	s.writeFlakyIssues(ctx, "acme/app", flakyWrite(manyTests(4)...), flakyRun)
	if got := host.took(); got != "comment 1" {
		t.Fatalf("a day later wrote %q", got)
	}
}

func TestFlakyGroupBelowThresholdKeepsOwnIssues(t *testing.T) {
	t.Parallel()
	host := newFakeFlakyHost()
	s := flakyServer(config.FlakyIssuesLines, host)
	s.writeFlakyIssues(context.Background(), "acme/app", flakyWrite("TestA", "TestB"), flakyRun)
	if got := host.took(); got != "open Flaky test: TestA,open Flaky test: TestB" {
		t.Fatalf("wrote %q", got)
	}
}

func TestFlakyGroupLeavesOutTestsWithOwnIssue(t *testing.T) {
	t.Parallel()
	host := newFakeFlakyHost()
	host.issues["Flaky test: TestA"], host.open[7] = 7, true
	s := flakyServer(config.FlakyIssuesLines, host)
	s.writeFlakyIssues(context.Background(), "acme/app", flakyWrite("TestA", "TestB", "TestC", "TestD"), flakyRun)
	if got := host.took(); got != "open Flaky tests: test" {
		t.Fatalf("wrote %q", got)
	}
	if b := host.bodies[0]; strings.Contains(b, "`TestA`") || !strings.Contains(b, "`TestB`") {
		t.Errorf("body:\n%s", b)
	}
}

func TestFlakyGroupNamesAreSafeAndOffWritesNothing(t *testing.T) {
	t.Parallel()
	host := newFakeFlakyHost()
	s := flakyServer(config.FlakyIssuesLines, host)
	s.writeFlakyIssues(context.Background(), "acme/app", flakyWrite("Test`@a", "Test<b>", "Test#c"), flakyRun)
	for _, c := range []string{"`@", "<b>", "#c"} {
		if strings.Contains(host.bodies[0], c) {
			t.Errorf("unsafe %q in body:\n%s", c, host.bodies[0])
		}
	}
	off := newFakeFlakyHost()
	flakyServer("", off).writeFlakyIssues(context.Background(), "acme/app", flakyWrite(manyTests(5)...), flakyRun)
	if got := off.took(); got != "" {
		t.Errorf("off wrote %q", got)
	}
}

func TestFlakyGroupTitleStaysTheSame(t *testing.T) {
	t.Parallel()
	a := route.FlakyGroupTitle("unit tests", []string{"A", "B", "C"})
	b := route.FlakyGroupTitle("unit tests", []string{"D", "E", "F"})
	if a != b || a != "Flaky tests: unit tests" {
		t.Errorf("%q %q", a, b)
	}
}

// countingFlakyHost counts the searches a flaky write makes on the code host.
type countingFlakyHost struct {
	*fakeFlakyHost
	finds atomic.Int32
}

func (c *countingFlakyHost) FindTitledIssue(ctx context.Context, owner, name, title string) (int, bool, error) {
	c.finds.Add(1)
	return c.fakeFlakyHost.FindTitledIssue(ctx, owner, name, title)
}

// One event of many tests searches the code host a few times, never once
// per test: the grouped issue still opens, and a later comment lists only
// tests without their own issue (among those looked up).
func TestFlakyGroupLooksUpOnlyAFewTests(t *testing.T) {
	t.Parallel()
	host := newFakeFlakyHost()
	host.issues["Flaky test: T00"], host.open[7] = 7, true
	counted := &countingFlakyHost{fakeFlakyHost: host}
	s := flakyServer(config.FlakyIssuesLines, host)
	s.StatusIssues = counted
	ctx := context.Background()
	s.writeFlakyIssues(ctx, "acme/app", flakyWrite(manyTests(40)...), flakyRun)
	if got := host.took(); got != "open Flaky tests: test" {
		t.Fatalf("wrote %q, want one grouped issue", got)
	}
	// The job's own title, then at most flakyUnitsPerEvent tests.
	if n := int(counted.finds.Load()); n > 1+flakyUnitsPerEvent {
		t.Errorf("%d searches for one event of 40 tests, want at most %d", n, 1+flakyUnitsPerEvent)
	}
	if b := host.bodies[0]; strings.Contains(b, "`T00`") || !strings.Contains(b, "`T01`") {
		t.Errorf("body:\n%s", b)
	}
	// A day later the comment leaves out the test with its own issue too.
	host.active = map[int]bool{}
	counted.finds.Store(0)
	s.writeFlakyIssues(ctx, "acme/app", flakyWrite(manyTests(40)...), flakyRun)
	if got := host.took(); got != "comment 1" {
		t.Fatalf("a day later wrote %q", got)
	}
	if n := int(counted.finds.Load()); n > 1+flakyUnitsPerEvent {
		t.Errorf("%d searches for the comment, want at most %d", n, 1+flakyUnitsPerEvent)
	}
	if b := host.bodies[len(host.bodies)-1]; strings.Contains(b, "`T00`") {
		t.Errorf("comment lists a test with its own issue:\n%s", b)
	}
}
