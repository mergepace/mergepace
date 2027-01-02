package github

import (
	"net/http"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
)

// One repository's share of an installation's hourly limit (#2005).
//
// The repositories of an account share one limit, and merge checks never
// wait for it (integration.Urgent). So a repository with many open pull
// requests could use all of it, and merging stopped on the others too.
// The last part of the limit (integration.ReserveBackground) is therefore
// kept for the others: below it, a repository that made more than half of
// the limit's calls by itself (repoShareMost) makes no more, whatever their
// priority, until the reset. With no other repository asking anything in
// the same window there is nobody to keep it for, and nothing waits.
//
// The counts are this server copy's own, of the answers GitHub counts (not
// 304s), for GitHub's current window.

const (
	// repoShareMost is the share of an installation's hourly limit one
	// repository may use before the rest is kept for the others.
	repoShareMost = 0.50
	// maxRepoShares bounds the repositories counted per installation and
	// window. One past it isn't counted, so it never waits.
	maxRepoShares = 1000
)

// repoShares counts an installation's calls by repository in one window of
// its limit. The zero value is ready.
type repoShares struct {
	reset time.Time      // the window's end, as GitHub sent it
	calls map[string]int // by "owner/name", lower case
	held  map[string]bool
}

// note counts one call of repo in the window that ends at reset; a new
// window starts the counts again.
func (s *repoShares) note(repo string, reset time.Time) {
	if !reset.Equal(s.reset) || s.calls == nil {
		*s = repoShares{reset: reset, calls: map[string]int{}}
	}
	if _, ok := s.calls[repo]; ok || len(s.calls) < maxRepoShares {
		s.calls[repo]++
	}
}

// over reports whether repo made more than repoShareMost of limit's calls
// in the window that ends at reset, while another repository made some.
func (s *repoShares) over(repo string, limit int, reset time.Time) bool {
	return limit > 0 && reset.Equal(s.reset) && len(s.calls) > 1 &&
		float64(s.calls[repo]) > repoShareMost*float64(limit)
}

// hold notes that repo waits, and reports whether that is new in this
// window, so it is logged once.
func (s *repoShares) hold(repo string) bool {
	if s.held[repo] {
		return false
	}
	if s.held == nil {
		s.held = map[string]bool{}
	}
	s.held[repo] = true
	return true
}

// repoOfPath is the repository a request path is about, as "owner/name" in
// lower case; "" when it is about none.
func repoOfPath(path string) string {
	path, _, _ = strings.Cut(path, "?")
	rest, ok := strings.CutPrefix(path, "/repos/")
	if !ok {
		return ""
	}
	parts := strings.SplitN(rest, "/", 3)
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return ""
	}
	return strings.ToLower(parts[0] + "/" + parts[1])
}

// shareHeld is the error a call of repo gets while the rest of the limit is
// kept for the installation's other repositories; nil when it may go on. A
// limit in force isn't told here: it stops everyone. Called with the
// state's mu held.
func (e *keyState) shareHeld(repo, key, scope string, now time.Time) *BudgetError {
	if repo == "" || now.Before(e.until) || !now.Before(e.reset) ||
		!integration.Reserved(integration.Background, e.remaining, e.limit) || !e.shares.over(repo, e.limit, e.reset) {
		return nil
	}
	return &BudgetError{Scope: scope, Key: displayKey(key), Remaining: e.remaining, Limit: e.limit, Until: e.reset, Share: true, now: now}
}

// beforeRepo is called before a request on path, before it is counted: it
// fails at once while path's repository waits for the others (shareHeld).
func (c *Client) beforeRepo(path, key, scope string) error {
	repo := repoOfPath(path)
	now := c.now()
	c.st.mu.Lock()
	e := c.st.keys[key]
	if e == nil {
		c.st.mu.Unlock()
		return nil
	}
	err := e.shareHeld(repo, key, scope, now)
	started := err != nil && e.shares.hold(repo)
	c.st.mu.Unlock()
	if err == nil {
		return nil
	}
	if started {
		c.log().Warn("github: one repository used more than half of the limit; its calls wait, and the rest is kept for the others",
			"repo", repo, "installation", err.Key, "remaining", err.Remaining, "limit", err.Limit, "until", err.Until.UTC().Format(time.RFC3339))
	}
	return err
}

// afterRepo counts an answer for path's repository, once afterKey read its
// numbers: only one GitHub counted, from the current window.
func (c *Client) afterRepo(path, key string, resp *http.Response) {
	repo := repoOfPath(path)
	if repo == "" || resp.StatusCode == http.StatusNotModified || resp.Header.Get("X-RateLimit-Reset") == "" {
		return
	}
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	if e := c.st.keys[key]; e != nil && !e.reset.IsZero() {
		e.shares.note(repo, e.reset)
	}
}
