package github

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"time"
)

// maxMergedPages caps the pages of 100 MergedSince reads.
const maxMergedPages = 10

// errNoUpdateTime is MergedAll's error for an entry with no updated_at.
var errNoUpdateTime = errors.New("github: a closed pull request has no update time")

// MergedSince lists the pull requests merged at or after since, oldest
// merge first, with Closes, PartOf and Fixes read from their descriptions
// (as OpenPulls does; the description itself isn't kept). It reads closed pull
// requests by last update, newest first, and stops at the first one
// updated before since, or after maxMergedPages pages.
func (c *Client) MergedSince(ctx context.Context, owner, name string, since time.Time) ([]PullRequest, error) {
	out, _, err := c.mergedSince(ctx, owner, name, since, false)
	return out, err
}

// MergedAll is MergedSince for a caller that must miss none: complete is
// false when the list may lack a merge, because it ran out of pages before
// it reached since. An entry with no update time is an error. A pull request updated
// while the pages are read moves to the top, past the page being read, so
// after more than one page the first is read again.
func (c *Client) MergedAll(ctx context.Context, owner, name string, since time.Time) (merged []PullRequest, complete bool, err error) {
	return c.mergedSince(ctx, owner, name, since, true)
}

// mergedSince is MergedSince and, with again, MergedAll.
func (c *Client) mergedSince(ctx context.Context, owner, name string, since time.Time, again bool) (out []PullRequest, complete bool, err error) {
	seen := map[int]bool{} // the list moves while we page; a PR can show twice
	var top, oldest time.Time
	// read adds page's merges; reached says it was the last page to read.
	read := func(page int) (reached bool, err error) {
		var batch []struct {
			PullRequest
			Body string `json:"body"`
		}
		path := fmt.Sprintf("%s/pulls?state=closed&sort=updated&direction=desc&per_page=100&page=%d", repoPath(owner, name), page)
		if err := c.get(ctx, path, &batch); err != nil {
			return false, err
		}
		for i, b := range batch {
			p := b.PullRequest
			if again && p.UpdatedAt.IsZero() {
				return false, errNoUpdateTime
			}
			if top.IsZero() && i == 0 {
				top = p.UpdatedAt
			}
			oldest = p.UpdatedAt
			if p.UpdatedAt.Before(since) {
				return true, nil
			}
			if seen[p.Number] || p.MergedAt == nil || p.MergedAt.Before(since) {
				continue
			}
			seen[p.Number] = true
			p.Closes = ClosedBy(b.Body)
			p.PartOf = PartOf(b.Body)
			p.Fixes = FixedTasks(b.Body)
			out = append(out, p)
		}
		return len(batch) < 100, nil
	}
	pages := 0
	for !complete && pages < maxMergedPages {
		pages++
		if complete, err = read(pages); err != nil {
			return nil, false, err
		}
	}
	if again && complete && pages > 1 {
		short, err := read(1)
		if err != nil {
			return nil, false, err
		}
		// Reaching the first read's top, it holds everything that moved.
		complete = short || !oldest.After(top)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].MergedAt.Before(*out[j].MergedAt) })
	return out, complete, nil
}

// LastChange is when the newest commit on the default branch that changed
// path was made (its committer date), and found false when no commit did
// (GET /repos/{o}/{r}/commits?path=…&per_page=1). Release-notes tasks read
// it to know since when the notes are due.
func (c *Client) LastChange(ctx context.Context, owner, name, path string) (at time.Time, found bool, err error) {
	var commits []struct {
		Commit struct {
			Committer struct {
				Date time.Time `json:"date"`
			} `json:"committer"`
		} `json:"commit"`
	}
	if err := c.get(ctx, repoPath(owner, name)+"/commits?path="+url.QueryEscape(path)+"&per_page=1", &commits); err != nil {
		return time.Time{}, false, err
	}
	if len(commits) == 0 || commits[0].Commit.Committer.Date.IsZero() {
		return time.Time{}, false, nil
	}
	return commits[0].Commit.Committer.Date, true, nil
}
