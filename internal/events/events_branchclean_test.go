package events

import "testing"

// A deleted branch's event keeps its whole last commit and its name, so
// it can be made again (#1647).
func TestBranchDeletedDetail(t *testing.T) {
	t.Parallel()
	head := "0123456789ABCDEF0123456789abcdef01234567"
	d := BranchDeletedDetail(head, BranchNeverMerged, "feat/12-x-2")
	if h, m, b := ParseBranchDeleted(d); h != "0123456789abcdef0123456789abcdef01234567" || m != BranchNeverMerged || b != "feat/12-x-2" {
		t.Errorf("%q read back as %q %q %q", d, h, m, b)
	}
	if _, m, _ := ParseBranchDeleted(BranchDeletedDetail("abc", "maybe", "b")); m != BranchMergeUnread {
		t.Errorf("an unknown mark is kept as %q", m)
	}
}
