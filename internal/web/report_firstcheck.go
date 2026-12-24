package web

import (
	"context"
	"strconv"
	"time"

	"github.com/mergepace/mergepace/internal/stats"
)

// FirstCheckCounter is what the Report may also ask its usage store for:
// how many of repo's new tasks of [from, to) passed the task check when
// first listed (store.DB.FirstCheckCounts). It reads saved events only.
// Without one the line is left out.
type FirstCheckCounter interface {
	FirstCheckCounts(ctx context.Context, repo string, from, to time.Time) (stats.FirstChecks, error)
}

// firstCheckOf fills FirstCheck for the period [from, to] (UTC dates) and
// the same number of days before it. A read that fails leaves the line
// out, with a line in the log and no error on the page.
func (v *reportStatsView) firstCheckOf(ctx context.Context, s *Server, repo string, from, to time.Time, days int) {
	c, _ := s.Usage.(FirstCheckCounter)
	if c == nil {
		return
	}
	end := to.AddDate(0, 0, 1)
	cur, err := c.FirstCheckCounts(ctx, repo, from, end)
	if err == nil {
		var before stats.FirstChecks
		if before, err = c.FirstCheckCounts(ctx, repo, from.AddDate(0, 0, -days), from); err == nil {
			v.FirstCheck = stats.FirstCheckLine(cur, before, "the "+strconv.Itoa(days)+" days before")
			return
		}
	}
	s.Log.Warn("report first check", "repo", repo, "err", err)
}
