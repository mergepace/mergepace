package bitbucket

import (
	"context"
	"net/url"
	"strconv"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

var _ codehost.Windowed = (*Adapter)(nil)

// stamp writes a time as Bitbucket's query language reads it.
func stamp(t time.Time) string { return `"` + t.UTC().Format(time.RFC3339) + `"` }

// ChangesBetween lists the pull requests open at some point in [from, to):
// created before to and not closed before from. Open, merged and declined
// ones all count. Bitbucket tells no closing time, so a closed one counts
// only when it was updated at or after from (its last update is when it
// closed or later: the stricter reading is to keep it, never to drop one).
//
// It reads two filtered lists, so a long history isn't read to answer a
// short window: the open ones created before to, and the closed ones
// created before to and updated since from. A list longer than Mergepace
// reads is an error, never a shorter list.
func (a *Adapter) ChangesBetween(ctx context.Context, repoID string, from, to time.Time) ([]codehost.Change, error) {
	u, err := a.repoURL(repoID, "pullrequests")
	if err != nil {
		return nil, err
	}
	made := "created_on < " + stamp(to)
	// The states are in the query: Bitbucket ignores the state parameter
	// when there is a q.
	queries := []url.Values{
		{"q": {`state = "OPEN" AND ` + made}},
		{"q": {`(state = "MERGED" OR state = "DECLINED" OR state = "SUPERSEDED") AND ` + made + " AND updated_on >= " + stamp(from)}},
	}
	seen := map[int]bool{}
	var out []codehost.Change
	for _, q := range queries {
		q.Set("sort", "-updated_on")
		q.Set("pagelen", strconv.Itoa(pageLen))
		page, err := list[prJSON](ctx, a, withQuery(u, q))
		if err != nil {
			return nil, err
		}
		if page.More {
			return nil, errTooMany
		}
		for _, p := range page.Items {
			c, ok := a.change(p)
			if !ok || seen[c.Number] {
				continue
			}
			if c.Created.IsZero() || (c.State != codehost.ChangeOpen && c.Updated.IsZero()) {
				return nil, errUnreadable // a time it can't read could hide a rule's input
			}
			// The filter is sent and checked again.
			if !c.Created.Before(to) || (c.State != codehost.ChangeOpen && c.Updated.Before(from)) {
				continue
			}
			seen[c.Number] = true
			out = append(out, c)
		}
	}
	return out, nil
}

// RunsBetween lists the pipelines created in [from, to) on branch, or on
// every branch when branch is "", newest first. Bitbucket filters the
// branch but not the time, so it reads the newest first and stops at the
// first page that reaches back before from. A window with more than
// Mergepace reads is an error, never a shorter list.
func (a *Adapter) RunsBetween(ctx context.Context, repoID, branch string, from, to time.Time) ([]codehost.Run, error) {
	u, err := a.repoURL(repoID, "pipelines")
	if err != nil {
		return nil, err
	}
	q := url.Values{"sort": {"-created_on"}, "pagelen": {strconv.Itoa(pageLen)}}
	if branch != "" {
		q.Set("target.ref_name", branch)
	}
	page, err := listUntil(ctx, a, withQuery(u, q), func(ps []pipelineJSON) bool {
		t := when(ps[len(ps)-1].CreatedOn)
		return !t.IsZero() && t.Before(from)
	})
	if err != nil {
		return nil, err
	}
	if page.More {
		return nil, errTooMany
	}
	var out []codehost.Run
	for _, p := range page.Items {
		if p.UUID == "" {
			continue
		}
		r := p.run()
		if r.Started.IsZero() {
			return nil, errUnreadable
		}
		if r.Started.Before(from) || !r.Started.Before(to) || (branch != "" && r.Branch != branch) {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}
