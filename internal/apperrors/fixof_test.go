package apperrors

import (
	"context"
	"errors"
	"slices"
	"testing"
)

type fakeMarks struct {
	made  []int
	err   error
	asked []int
}

func (m *fakeMarks) AnyErrorIssue(_ context.Context, _ string, numbers []int) (bool, error) {
	m.asked = numbers
	return m.err == nil && slices.ContainsFunc(numbers, func(n int) bool { return slices.Contains(m.made, n) }), m.err
}

// A pull request fixes an error when a task it closes was made from one: an
// error task of the list, or an issue made from an error. What can't be
// read counts as one only where errors may become tasks.
func TestFixesError(t *testing.T) {
	t.Parallel()
	down := errors.New("no database")
	for name, c := range map[string]struct {
		refs         []string
		marks        *fakeMarks
		offered      bool
		from, unread bool
	}{
		"an issue made from an error": {refs: []string{"#3", "#12"}, marks: &fakeMarks{made: []int{12}}, from: true},
		"a task of the list":          {refs: []string{"err-0123456789ab"}, marks: &fakeMarks{}, from: true},
		"another issue":               {refs: []string{"#3", "LIN-4"}, marks: &fakeMarks{made: []int{12}}},
		"no task":                     {marks: &fakeMarks{err: down}, offered: true},
		"unread, offered":             {refs: []string{"#3"}, marks: &fakeMarks{err: down}, offered: true, unread: true},
		"unread, not offered":         {refs: []string{"#3"}, marks: &fakeMarks{err: down}},
	} {
		from, unread := FixesError(context.Background(), c.marks, "acme/app", c.refs, c.offered)
		if from != c.from || unread != c.unread {
			t.Errorf("%s: %v %v, want %v %v", name, from, unread, c.from, c.unread)
		}
	}
	if from, unread := FixesError(context.Background(), nil, "acme/app", []string{"#3"}, true); from || unread {
		t.Errorf("a server that keeps no errors: %v %v", from, unread)
	}
}
