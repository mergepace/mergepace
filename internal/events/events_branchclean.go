package events

import "strings"

// BranchDeleted: Mergepace deleted an agent's branch that was left over
// once its task ended (#1647, internal/branchclean). Agent is "Mergepace";
// Task is the task's issue ("#12"); Detail is BranchDeletedDetail: the
// branch's last commit in full, a space, a mark (merged, never_merged or
// unknown) and the branch's name, so the branch can be made again at that
// commit.
const BranchDeleted = "branch_deleted"

// The marks of a BranchDeleted event: whether the branch's last commit
// merged.
const (
	BranchMerged      = "merged"
	BranchNeverMerged = "never_merged"
	BranchMergeUnread = "unknown"
)

// BranchDeletedDetail is the Detail of a BranchDeleted event. A mark that
// isn't one of the three is BranchMergeUnread.
func BranchDeletedDetail(head, mark, branch string) string {
	switch mark {
	case BranchMerged, BranchNeverMerged:
	default:
		mark = BranchMergeUnread
	}
	return strings.ToLower(head) + " " + mark + " " + branch
}

// ParseBranchDeleted splits a BranchDeleted event's Detail into the
// branch's last commit, its mark and its name.
func ParseBranchDeleted(detail string) (head, mark, branch string) {
	head, rest, _ := strings.Cut(detail, " ")
	mark, branch, _ = strings.Cut(rest, " ")
	return head, mark, branch
}
