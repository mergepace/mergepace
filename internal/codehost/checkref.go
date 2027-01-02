package codehost

import "context"

// CheckRef is the check Mergepace made on a commit, as it was saved after
// its last post: the host's ID for it (the adapter's own words; "" when
// none is known) and what it said then. The next post on that commit
// updates it without looking for it first (#2011).
type CheckRef struct {
	ID    string
	State CheckState
}

// CheckByRef is a CheckPrevious that posts with the check it made on the
// commit already known, so a post is one write, no read. The core uses it
// when the host has it and saves what it answers.
type CheckByRef interface {
	CheckPrevious
	// ReportCheckRef posts c on sha. With known.ID set it updates that
	// check, nothing read first, and says known.State was there before;
	// when the host says that check is gone, or known.ID isn't one this
	// adapter can use, it looks as ReportCheckPrevious does. It returns
	// what the check said before ("" when not known) and the ID of the
	// check it posted ("" when the host didn't say).
	ReportCheckRef(ctx context.Context, repoID, sha string, c Check, known CheckRef) (prev CheckState, posted string, err error)
}
