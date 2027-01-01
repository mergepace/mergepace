package github

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

// ListedBranch is one branch as GET /repos/{owner}/{repo}/branches lists
// it.
type ListedBranch struct {
	Name   string `json:"name"`
	Commit struct {
		SHA string `json:"sha"`
	} `json:"commit"`
	Protected bool `json:"protected"`
}

// branchesPages is how many pages of 100 Branches reads at most.
const branchesPages = 10

// Branches lists the repository's branches, at most most (and at most
// branchesPages pages of 100): more is true when there were others it
// didn't read. Each page is asked with its ETag, so an unchanged one costs
// no rate limit.
func (c *Client) Branches(ctx context.Context, owner, name string, most int) (list []ListedBranch, more bool, err error) {
	if most <= 0 {
		return nil, true, nil
	}
	for page := 1; ; page++ {
		var got []ListedBranch
		if err := c.get(ctx, fmt.Sprintf("%s/branches?per_page=100&page=%d", repoPath(owner, name), page), &got); err != nil {
			return nil, false, err
		}
		for _, b := range got {
			if len(list) == most {
				return list, true, nil
			}
			list = append(list, b)
		}
		if len(got) < 100 {
			return list, false, nil
		}
		if page == branchesPages {
			return list, true, nil
		}
	}
}

// mergedPullsPages is how many pages of 100 closed pull requests
// MergedFromBranch reads at most.
const mergedPullsPages = 3

// MergedFromBranch reports whether a pull request from the repository's own
// branch merged with exactly head as its head. A list longer than it reads
// is an error, never a "no": a merged one may be among those left out.
func (c *Client) MergedFromBranch(ctx context.Context, owner, name, branch, head string) (bool, error) {
	q := url.Values{"head": {owner + ":" + branch}, "state": {"closed"}, "per_page": {"100"}}
	for page := 1; page <= mergedPullsPages; page++ {
		q.Set("page", fmt.Sprint(page))
		var got []struct {
			MergedAt *string `json:"merged_at"`
			Head     struct {
				SHA string `json:"sha"`
			} `json:"head"`
		}
		if err := c.get(ctx, repoPath(owner, name)+"/pulls?"+q.Encode(), &got); err != nil {
			return false, err
		}
		for _, p := range got {
			if p.MergedAt != nil && *p.MergedAt != "" && strings.EqualFold(p.Head.SHA, head) {
				return true, nil
			}
		}
		if len(got) < 100 {
			return false, nil
		}
	}
	return false, fmt.Errorf("github: more than %d closed pull requests come from %s, so Mergepace can't tell whether its head merged", mergedPullsPages*100, branch)
}
