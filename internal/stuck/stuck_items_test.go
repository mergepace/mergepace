package stuck

import (
	"strings"
	"testing"
	"time"
)

// A task whose After: line can't be read says so, not that the Paths line is wrong.
func TestPathsUnreadItemNamesTheAfterLine(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	got := unreadItems(Facts{Now: now, Unread: []UnreadPaths{{Ref: "#8", Entry: "the migration lands", After: true, Since: now}}})
	if len(got) != 1 || !strings.Contains(got[0].Why, "its After: line can't be read (the migration lands)") || strings.Contains(got[0].Why+got[0].Fix, "Paths") {
		t.Fatalf("items %+v, want the After: line named", got)
	}
}
