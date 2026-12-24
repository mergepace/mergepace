// Package runner starts, watches and ends trials of "Mergepace tries
// changes and keeps what helps" (docs/design/learning/README.md, "The
// loop", "Numbers", "When a change is kept"; #553). It is one job on the
// due-work scheduler (internal/duework) that reads saved facts only, never
// the code host, and tries one number today: reviewers at once
// (review_parallel), when the Report's reviewer_wait rule shows that more
// reviewers would help.
//
// A trial's value is laid over the saved setting by Value, where the
// dispatcher fills "Reviewers at once", and never written into it: an
// ended or unreadable trial gives the saved value. A kept value is saved
// through Source.SaveKept, as an ordinary change with its history and Undo.
//
// The package knows no server, page or vendor: what it reads and saves is
// the Source and the learn.Store it is given.
package runner
