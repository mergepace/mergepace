package route

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
)

// The answer that says every free task needs a person names both lines
// that can be unreadable, so a person fixes the right one.
func TestNeedsPersonReasonNamesBothUnreadableLines(t *testing.T) {
	t.Parallel()
	const reason = "one whose Paths or After: line can't be read must have that line corrected"
	if !strings.Contains(needsPeopleReason, reason) {
		t.Fatalf("reason %q must name both lines", needsPeopleReason)
	}
}

// claim_task's answer names the line that can't be read: After: or Paths.
func TestClaimReasonNamesTheUnreadLine(t *testing.T) {
	t.Parallel()
	after := needsPersonReason(Task{Ref: "#8", PathsUnread: taskhelp.AfterUnread("the migration lands")})
	if !strings.Contains(after, "its After: line can't be read") || strings.Contains(after, "Paths line") {
		t.Fatalf("after: %q", after)
	}
	paths := needsPersonReason(Task{Ref: "#8", PathsUnread: "and their files"})
	if !strings.Contains(paths, "its Paths line can't be read") || strings.Contains(paths, "After:") {
		t.Fatalf("paths: %q", paths)
	}
}

// With both lines unreadable the message names both, and the held-task
// answer of next_task does too.
func TestBothUnreadLinesAreNamed(t *testing.T) {
	t.Parallel()
	u := taskhelp.AlsoAfterUnread("and their files", "the migration lands")
	got := needsPersonReason(Task{Ref: "#8", PathsUnread: u})
	if !strings.Contains(got, "its Paths line and After: line can't be read") {
		t.Fatalf("reason: %q", got)
	}
	if h := unreadHead(u); h != "Its Paths line and After: line" {
		t.Fatalf("head: %q", h)
	}
	sk := needsPersonSkip(Task{Ref: "#8", PathsUnread: u})
	if !strings.HasPrefix(sk.With, "Its Paths line and After: line can't be read") || !strings.Contains(sk.With, "the migration lands") {
		t.Fatalf("skip: %q", sk.With)
	}
}
