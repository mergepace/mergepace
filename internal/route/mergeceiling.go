package route

import (
	"context"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/pace"
	"github.com/mergepace/mergepace/internal/stats"
)

// UpToDateReader is the optional part of a Source that tells whether the
// code host makes pull requests be up to date with the default branch
// before they merge (GitHub: "Require branches to be up to date"). known is
// false when it can't be told. A Source without it leaves the merge
// ceiling unknown, and today's pace applies.
type UpToDateReader interface {
	RequiresUpToDate(ctx context.Context, owner, name, branch string) (required, known bool, err error)
}

const (
	// ceilingEvery is how long one reading of the merge ceiling is reused:
	// it reads stats rows and one protection rule, so it is spread over
	// time instead of repeating with every snapshot.
	ceilingEvery = 10 * time.Minute
	// ceilingStale is how long a reading is kept when a new read fails;
	// older, the ceiling is unknown (fail open: today's pace).
	ceilingStale = time.Hour
	// maxCeilingsKept caps the repositories whose ceiling a Router
	// remembers.
	maxCeilingsKept = 500
)

// ceilingRead is one repository's merge ceiling as last read; c is nil
// when there is none. at is when c was read, tried when a read was last
// attempted (a failed attempt moves only tried).
type ceilingRead struct {
	at, tried time.Time
	c         *pace.MergeCeiling
	// merges is how many agent pull requests merged in the last 7 days
	// (the open pull request limit reads it, pace.OpenLimit).
	merges int
}

// mergeCeiling is repo's merge ceiling (pace.Ceiling over the merges of the
// last 7 days and the up-to-date rule of branch), or nil when it isn't
// known. Attempts, failed ones too, are spaced ceilingEvery apart, so a
// rule the code host refuses isn't asked again with every snapshot.
func (r *Router) mergeCeiling(ctx context.Context, repo, branch string, now time.Time) *pace.MergeCeiling {
	c, _ := r.mergeRead(ctx, repo, branch, now)
	return c
}

// mergeRead is mergeCeiling and the agent merges of the last 7 days from
// the same read (0 when unknown): one source for the merge ceiling and the
// open pull request limit, so the merges aren't counted twice. A Source
// that can't tell the up-to-date rule has no ceiling but still has merges.
func (r *Router) mergeRead(ctx context.Context, repo, branch string, now time.Time) (*pace.MergeCeiling, int) {
	rd, hasRule := r.SrcOf(repo).(UpToDateReader)
	if r.MergedPulls == nil {
		return nil, 0
	}
	key := strings.ToLower(repo)
	r.mu.Lock()
	var last ceilingRead
	have := false
	if r.ceilings != nil {
		last, have = r.ceilings.Get(key)
	}
	r.mu.Unlock()
	if have && now.Sub(last.tried) < ceilingEvery {
		return last.valid(now), last.mergesAt(now)
	}
	save := func(n ceilingRead) {
		r.mu.Lock()
		if r.ceilings == nil {
			r.ceilings = listcache.NewLRU[string, ceilingRead](maxCeilingsKept, maxCeilingsKept, repoOwner)
		}
		r.ceilings.Put(key, n)
		r.mu.Unlock()
	}
	// A failed or unknown read keeps the last ceiling until it is
	// ceilingStale old.
	failed := func() (*pace.MergeCeiling, int) {
		last.tried = now
		save(last)
		return last.valid(now), last.mergesAt(now)
	}
	rows, err := r.MergedPulls(ctx, repo, now.Add(-pace.MergeWindow), now)
	if err != nil {
		return failed()
	}
	flow := stats.MergeFlow(rows, now)
	// With the merge train on, the ceiling follows the train's CI and size,
	// and the code host's up-to-date rule isn't read.
	if r.Trains != nil {
		if size, mins := r.Trains(ctx, repo); size > 0 {
			if got, ok := pace.TrainCeiling(flow, size, mins); ok {
				save(ceilingRead{at: now, tried: now, c: &got, merges: flow.Merges})
				return &got, flow.Merges
			}
		}
	}
	required := false
	if hasRule {
		owner, name, _ := strings.Cut(repo, "/")
		req, known, err := rd.RequiresUpToDate(ctx, owner, name, branch)
		if err != nil || !known {
			return failed()
		}
		required = req
	}
	var c *pace.MergeCeiling
	if got, ok := pace.Ceiling(flow, required); ok {
		c = &got
	}
	save(ceilingRead{at: now, tried: now, c: c, merges: flow.Merges})
	return c, flow.Merges
}

// valid is the ceiling read, or nil once it is older than ceilingStale.
func (c ceilingRead) valid(now time.Time) *pace.MergeCeiling {
	if c.c == nil || now.Sub(c.at) >= ceilingStale {
		return nil
	}
	return c.c
}

// mergesAt is the merges counted in the read, or 0 once it is older than
// ceilingStale.
func (c ceilingRead) mergesAt(now time.Time) int {
	if now.Sub(c.at) >= ceilingStale {
		return 0
	}
	return c.merges
}
