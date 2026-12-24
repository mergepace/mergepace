package apperrors

import (
	"context"
	"strconv"
	"strings"
)

// IssueMarks knows the issues that were made from errors.
type IssueMarks interface {
	AnyErrorIssue(ctx context.Context, repo string, numbers []int) (bool, error)
}

// FixesError says whether a pull request of repo that closes or belongs to
// the tasks refs fixes an error of the team's app: one of them is an error
// task of the list (RefPrefix) or an issue made from an error. The merge
// rules then ask for an approval (docs/design/errors, "An error message can
// be an attack"). unread: it can't be told just now, which counts as yes
// where the server offers tasks from errors (offered); elsewhere none were
// made, so it doesn't. marks nil keeps no issues.
func FixesError(ctx context.Context, marks IssueMarks, repo string, refs []string, offered bool) (from, unread bool) {
	var numbers []int
	for _, ref := range refs {
		if len(ref) > len(RefPrefix) && strings.EqualFold(ref[:len(RefPrefix)], RefPrefix) {
			return true, false
		}
		if n, err := strconv.Atoi(strings.TrimPrefix(ref, "#")); err == nil && strings.HasPrefix(ref, "#") && n > 0 {
			numbers = append(numbers, n)
		}
	}
	if marks == nil || len(numbers) == 0 {
		return false, false
	}
	from, err := marks.AnyErrorIssue(ctx, repo, numbers)
	if err != nil {
		return false, offered
	}
	return from, false
}
