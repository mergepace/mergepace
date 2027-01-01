package route

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
)

// A task held for an After: line it can't read says "Its After: line", in
// every place a held task is explained.
func TestUnreadAfterLineIsNamedInHeldMessages(t *testing.T) {
	t.Parallel()
	task := Task{Ref: "#8", PathsUnread: taskhelp.AfterUnread("the migration lands"), Paths: []string{"a/x.go"}}
	if got := unreadHead(task.PathsUnread); got != "Its After: line" {
		t.Fatalf("head %q", got)
	}
	if got := needsPersonSkip(task).With; !strings.HasPrefix(got, "Its After: line can't be read: the migration lands") || strings.Contains(got, "Paths") {
		t.Fatalf("skip %q", got)
	}
	p := task
	p.PathsUnread = "and their files"
	if got := unreadHead(p.PathsUnread); got != "Paths line" {
		t.Fatalf("head %q", got)
	}
}
