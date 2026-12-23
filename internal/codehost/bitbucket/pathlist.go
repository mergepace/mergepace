package bitbucket

import (
	"context"
	"net/url"
	"strconv"

	"github.com/mergepace/mergepace/internal/codehost"
)

var _ codehost.PathLister = (*Adapter)(nil)

// ChangedPaths lists the paths a pull request changes from one read: the
// first page of its diffstat at the largest page size, both names of a
// renamed file, after the redirect that leads to it (follow). History replay reads every pull request, so it never asks
// for more pages: a list Bitbucket cuts short at that page is returned as
// it is, as the contract says. An answer Mergepace can't read (a missing
// or broken list) is an error, never an empty list.
func (a *Adapter) ChangedPaths(ctx context.Context, repoID string, number int) ([]string, error) {
	if number <= 0 {
		return nil, codehost.ErrNotFound
	}
	u, err := a.repoURL(repoID, "pullrequests", strconv.Itoa(number), "diffstat")
	if err != nil {
		return nil, err
	}
	var body struct {
		Values *[]diffstatJSON `json:"values"`
	}
	err = a.follow(withQuery(u, url.Values{"pagelen": {strconv.Itoa(diffPageLen)}}), func(u string) error {
		return a.get(ctx, u, &body)
	})
	if err != nil {
		return nil, err
	}
	if body.Values == nil {
		return nil, errUnreadable
	}
	return diffPaths(*body.Values), nil
}
