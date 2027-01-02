package proposals

// The design kind (#1974, docs/design/designdrafts/README.md, "Who opens
// the pull request"): a planner start sends a design for one issue, and
// Mergepace opens it as a pull request. It is never kept as a waiting
// proposal: nothing here is saved, so Keeper.Propose refuses it and the
// server opens the pull request itself (internal/web). What this file holds
// is the shape of the change and the checks that need no code host; the
// checks of the design's text are in internal/designdraft.

import (
	"errors"

	"github.com/mergepace/mergepace/internal/designdraft"
)

// KindDesign is a design the planner writes, opened as a pull request that
// only a person merges.
const KindDesign Kind = "design"

// hasDesign reports whether any design-only field is set.
func (c Change) hasDesign() bool {
	return c.Issue != 0 || c.Path != "" || len(c.Questions) > 0 || c.BranchHead != ""
}

// Draft is the design change as the checks of internal/designdraft read it.
func (c Change) Draft() designdraft.Draft {
	return designdraft.Draft{Issue: c.Issue, Path: c.Path, Text: c.Text, Questions: c.Questions}
}

// ErrDesignNotKept is the refusal of Keeper.Propose for a design.
var ErrDesignNotKept = errors.New("A design isn't kept to wait for a decision: Mergepace opens it as a pull request for a person to merge.")

// checkDesign says what is wrong with the shape of design change c, or nil.
// The design's own text is checked by designdraft.Check, which needs the
// repository's design paths and files.
func checkDesign(c Change) error {
	if c.Setting != "" || c.Value != nil || c.Role != "" || c.IssueTitle != "" || c.IssueBody != "" || c.hasSplit() || c.hasFiles() {
		return errors.New("A design holds only its issue, the file's path, the whole text and its questions. Send the other changes as their own proposals.")
	}
	if c.Issue < 1 {
		return errors.New("Name the issue the design is for, as its number.")
	}
	if c.Path == "" {
		return errors.New("Name the file's path, such as docs/design/export/README.md.")
	}
	if len(c.BranchHead) > 64 {
		return errors.New("branch_head is the commit ID you were given with the branch's text, at most 64 characters.")
	}
	return text("design", c.Text, designdraft.MaxChars, true)
}
