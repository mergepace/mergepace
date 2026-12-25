package web

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/listcache"
)

// approversTTL is how long a repository's count of people who can approve
// is kept in memory, and how old a saved one may be until the repository's
// owner sends the events that drop it (accessBackstop).
const approversTTL = 15 * time.Minute

// approversMax caps the kept counts, so many repositories can't grow it
// without bound. When it is reached, the busiest organization gives up its
// oldest count, never another organization's (listcache.LRU).
const approversMax = 1000

// newApproversCache is an empty cache of the counts, grouped by the
// repository's owner.
func newApproversCache() *listcache.LRU[string, approversEntry] {
	return listcache.NewLRU[string, approversEntry](approversMax, approversMax, ownerOf)
}

type approversEntry struct {
	logins []string
	// reviewers is the trusted reviewer accounts left out of logins: a
	// change re-reads, as they don't count towards the cap.
	reviewers []string
	// unknown: GitHub's list was too long to count (the page limit was
	// reached), kept for the TTL like a count so a big repository isn't
	// read again on every page view.
	unknown bool
	at      time.Time
	// until is set on a count taken from the saved ones (#4009): kept
	// until then, though at is older than approversTTL.
	until time.Time
}

// savedApprovers is approversEntry as saved (access_facts).
type savedApprovers struct {
	Logins    []string `json:"logins"`
	Reviewers []string `json:"reviewers"`
	Unknown   bool     `json:"unknown,omitempty"`
}

// approverLogins is the people who can approve pull requests in repo (write
// access or more, bots and the trusted reviewer accounts left out), cached
// 15 minutes in memory and saved (#4009), so a restart or another copy uses
// the saved count while it is younger than its backstop; a member, team,
// membership or organization webhook drops it (dropAccessFacts). At most github.MaxApprovers are kept, counted after leaving
// out the reviewer accounts. ok is false when the count isn't known (the
// read failed or there is no GitHub client): callers show no warning then,
// and treat the count as unknown, never as 0. A failed read is not
// cached, except a list too long to count (github.ErrApproversUnknown),
// which reading again soon wouldn't change.
func (s *Server) approverLogins(ctx context.Context, repo string, reviewers []string) (logins []string, ok bool) {
	owner, name, found := strings.Cut(repo, "/")
	if !found || (s.GitHub == nil && s.approversFn == nil) {
		return nil, false
	}
	key := strings.ToLower(repo)
	now := s.now()
	s.permMu.Lock()
	cache := s.approversCache()
	s.permMu.Unlock()
	e, hit := cache.Get(key)
	fresh := func(e approversEntry) bool {
		return (now.Sub(e.at) < approversTTL || now.Before(e.until)) && sameFold(e.reviewers, reviewers)
	}
	if !hit || !fresh(e) {
		if saved, ok := s.savedApprovers(ctx, repo, now); ok && fresh(saved) {
			hit, e = true, saved
			s.keepApprovers(key, e)
		}
	}
	if (!hit || !fresh(e)) && keptHost(ctx) {
		return nil, false // a page drawn from kept state: never the code host (#5658)
	}
	if !hit || !fresh(e) {
		list, err := s.approversRead(ctx, owner, name, reviewers)
		if err != nil && !errors.Is(err, github.ErrApproversUnknown) {
			return nil, false
		}
		e = approversEntry{reviewers: slices.Clone(reviewers), unknown: err != nil, at: now}
		for _, l := range list {
			if !containsFold(reviewers, l) && len(e.logins) < github.MaxApprovers {
				e.logins = append(e.logins, l)
			}
		}
		s.keepApprovers(key, e)
		if b, err := json.Marshal(savedApprovers{Logins: e.logins, Reviewers: e.reviewers, Unknown: e.unknown}); err == nil {
			s.saveAccessFact(ctx, factApprovers, repo, "", string(b), now)
		}
	}
	if e.unknown {
		return nil, false
	}
	return e.logins, true
}

// keepApprovers keeps e for key (repo in lower case) in memory.
func (s *Server) keepApprovers(key string, e approversEntry) {
	s.permMu.Lock()
	cache := s.approversCache()
	s.permMu.Unlock()
	cache.Put(key, e)
}

// approversCache is the server's cache of the counts, made on first use
// (under permMu).
func (s *Server) approversCache() *listcache.LRU[string, approversEntry] {
	if s.approvers == nil {
		s.approvers = newApproversCache()
	}
	return s.approvers
}

// savedApprovers is repo's saved count while it is younger than its
// backstop (savedAccessFact). One that can't be read is no count.
func (s *Server) savedApprovers(ctx context.Context, repo string, now time.Time) (approversEntry, bool) {
	v, at, until, ok := s.savedAccessFact(ctx, factApprovers, repo, "")
	if !ok {
		return approversEntry{}, false
	}
	var sa savedApprovers
	if err := json.Unmarshal([]byte(v), &sa); err != nil || len(sa.Logins) > github.MaxApprovers {
		return approversEntry{}, false
	}
	return approversEntry{logins: sa.Logins, reviewers: sa.Reviewers, unknown: sa.Unknown, at: at, until: minTime(until, now.Add(approversTTL))}, true
}

func (s *Server) approversRead(ctx context.Context, owner, name string, reviewers []string) ([]string, error) {
	if s.approversFn != nil {
		return s.approversFn(ctx, owner, name)
	}
	return pullReads(s, owner+"/"+name).Approvers(ctx, owner, name, reviewers...)
}

// sameFold reports whether a and b hold the same accounts, in any order
// and case.
func sameFold(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !containsFold(b, a[i]) || !containsFold(a, b[i]) {
			return false
		}
	}
	return true
}

func containsFold(list []string, x string) bool {
	for _, l := range list {
		if strings.EqualFold(l, x) {
			return true
		}
	}
	return false
}

// approversBesides is how many people can approve a pull request opened by
// opener: the people who can approve, without opener when they're one of
// them. ok is false when not known. Trusted reviewer accounts (reviewers)
// don't count as people; the warning's advice says one counts for "A
// reviewer agent".
func (s *Server) approversBesides(ctx context.Context, repo, opener string, reviewers []string) (n int, ok bool) {
	logins, ok := s.approverLogins(ctx, repo, reviewers)
	if !ok {
		return 0, false
	}
	for _, l := range logins {
		if !strings.EqualFold(l, opener) {
			n++
		}
	}
	return n, true
}

// approversForRules is the number for Rules, which has no single pull
// request: people who can approve, minus one ("besides whoever opened
// them"), never below 0. ok is false when not known.
func (s *Server) approversForRules(ctx context.Context, repo string, reviewers []string) (n int, ok bool) {
	logins, ok := s.approverLogins(ctx, repo, reviewers)
	if !ok {
		return 0, false
	}
	return max(len(logins)-1, 0), true
}
