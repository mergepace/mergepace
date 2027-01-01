package codehosttest

import (
	"context"
	"slices"

	"github.com/mergepace/mergepace/internal/codehost"
)

var _ codehost.BranchLister = (*Fake)(nil)

// Branches lists the branches made with CreateBranch, by name; none is
// protected.
func (f *Fake) Branches(_ context.Context, id string, most int) ([]codehost.Branch, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, err := f.get(id)
	if err != nil {
		return nil, false, err
	}
	var out []codehost.Branch
	for name, b := range r.branches {
		out = append(out, codehost.Branch{Name: name, Head: b.head})
	}
	slices.SortFunc(out, func(a, b codehost.Branch) int {
		if a.Name < b.Name {
			return -1
		}
		return 1
	})
	if len(out) > most {
		return out[:most], true, nil
	}
	return out, false, nil
}

// BranchHead is the head of a branch made with CreateBranch;
// codehost.ErrNotFound when there is none.
func (f *Fake) BranchHead(_ context.Context, id, branch string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, err := f.get(id)
	if err != nil {
		return "", err
	}
	b, ok := r.branches[branch]
	if !ok {
		return "", codehost.ErrNotFound
	}
	return b.head, nil
}

// MergedAt reports whether a merged change came from branch at head.
func (f *Fake) MergedAt(_ context.Context, id, branch, head string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, err := f.get(id)
	if err != nil {
		return false, err
	}
	for _, c := range r.changes {
		if c.State == codehost.ChangeMerged && c.Head == branch && c.HeadSHA == head {
			return true, nil
		}
	}
	return false, nil
}
