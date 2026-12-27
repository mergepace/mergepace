package web

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/route"
)

// countedRole is a repository on another host that counts each role read.
type countedRole struct {
	route.Source
	reads *atomic.Int32
}

func (c countedRole) Role(context.Context, int64) (codehost.Role, error) {
	c.reads.Add(1)
	return codehost.RoleMember, nil
}

// A lookup that ended between a caller's cache check and its own lookup has
// kept its answer: the caller uses it and doesn't read the host again. The
// clock reads stale at the check and fresh after it, as when that lookup
// ended in between.
func TestPermissionUsesAnswerKeptWhileWaitingToLook(t *testing.T) {
	t.Parallel()
	app, _ := appCountingHost(t)
	var reads atomic.Int32
	const repo = "forge.example:acme/app"
	app.Router = &route.Router{SourceOf: func(string) route.Source { return countedRole{reads: &reads} }}
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var calls atomic.Int32
	app.Now = func() time.Time {
		if calls.Add(1) == 1 {
			return base.Add(permTTL + time.Second) // the check: the kept answer is old
		}
		return base.Add(time.Second) // the lookup: it was kept just now
	}
	key := permKey("ana", 7, repo, false)
	app.permMu.Lock()
	app.permsCache().Put(key, permEntry{perm: "admin", id: 7, at: base, repo: repo})
	app.permMu.Unlock()

	perm, id, err := app.permissionWithID(context.Background(), "ana", 7, repo, false, false)
	if err != nil || perm != "admin" || id != 7 {
		t.Errorf("got %q, %d, %v; want the kept answer admin, 7", perm, id, err)
	}
	if n := reads.Load(); n != 0 {
		t.Errorf("the host was read %d times; want 0", n)
	}
}
