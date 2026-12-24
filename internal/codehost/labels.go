package codehost

import "context"

// Labeler is the optional label on a change. It sits beside Host, not on it;
// ask with a type assertion and treat a host without it as having no labels.
// A label on an issue is the task source's, never this.
type Labeler interface {
	// AddChangeLabel adds label to change number and keeps the labels it
	// has. Adding one it already has is no error. A host that may not or
	// can't add it answers with an error, and changes nothing.
	AddChangeLabel(ctx context.Context, repoID string, number int, label string) error
}
