package web

import (
	"fmt"
	"testing"
	"time"
)

// #5584: when one organization fills a usage cache, only its own entries
// go; another organization's stay, and the freshness rules are as before.
func TestSetupUsageCachesEvictPerOrganization(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	t.Run("seen", func(t *testing.T) {
		t.Parallel()
		var c usageSeenCache
		c.put("small/app", nil, nil, now)
		for i := range usageSeenMax + 5 {
			c.put(fmt.Sprintf("big/r-%d", i), nil, nil, now)
		}
		if _, _, ok := c.get("small/app", now); !ok {
			t.Fatal("a big organization pushed out another's read")
		}
		if _, _, ok := c.get("small/app", now.Add(usageSeenFor)); ok {
			t.Fatal("kept past usageSeenFor")
		}
		if n := c.lru().Len(); n > usageSeenMax {
			t.Fatalf("%d kept, want at most %d", n, usageSeenMax)
		}
	})

	t.Run("merged and hook", func(t *testing.T) {
		t.Parallel()
		var c usageMergedCache
		merged := now.Add(-time.Hour)
		c.put("Small/App", merged, now)
		c.putHook("small/app", true, now)
		for i := range usageMergedMax + 5 {
			c.put(fmt.Sprintf("big/r-%d", i), merged, now)
			c.putHook(fmt.Sprintf("big/r-%d", i), true, now)
		}
		if !c.fresh("small/app", now) || !c.at("small/app").Equal(merged) {
			t.Fatal("a big organization pushed out another's merged read")
		}
		if on, _, fresh := c.hookOn("small/app", now); !on || !fresh {
			t.Fatal("a big organization pushed out another's hook read")
		}
		if c.fresh("small/app", now.Add(usageMergedFor)) {
			t.Fatal("merged read kept past usageMergedFor")
		}
		if on, known, fresh := c.hookOn("small/app", now.Add(usageMergedFor)); !on || !known || fresh {
			t.Fatal("past usageMergedFor the hook read is known, but not fresh")
		}
		if c.reads().Len() > usageMergedMax || c.hooks().Len() > usageMergedMax {
			t.Fatal("a cache grew past usageMergedMax")
		}
	})

	t.Run("last answers", func(t *testing.T) {
		t.Parallel()
		ps := &setupParts{last: newSetupLast()}
		small := "small/app\nocto\n1"
		ps.keep(small, setupLive{At: now})
		for i := range setupLastMax + 5 {
			ps.keep(fmt.Sprintf("big/r-%d\nocto\n1", i), setupLive{At: now})
		}
		if _, ok := ps.lastOf(small, now); !ok {
			t.Fatal("a big organization pushed out another's last answer")
		}
		if _, ok := ps.lastOf(small, now.Add(setupLastFor+time.Second)); ok {
			t.Fatal("last answer kept past setupLastFor")
		}
		if n := ps.last.Len(); n > setupLastMax {
			t.Fatalf("%d kept, want at most %d", n, setupLastMax)
		}
	})
}
