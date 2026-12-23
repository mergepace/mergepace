package web

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
)

// panicOnce is a launcher store whose first MarkCalledInBy panics.
type panicOnce struct {
	*fakeLaunchers
	done atomic.Bool
}

func (p *panicOnce) MarkCalledInBy(ctx context.Context, repo, startID string, at time.Time, login string, id int64) (bool, error) {
	if p.done.CompareAndSwap(false, true) {
		panic("bad row")
	}
	return p.fakeLaunchers.MarkCalledInBy(ctx, repo, startID, at, login, id)
}

// A call-in whose save panics doesn't stop the server: the run's next call
// saves it (#424).
func TestCallInThatPanicsIsSavedOnTheNextCall(t *testing.T) {
	t.Parallel()
	app, _, db := launcherServer(t)
	db.saved["l-1"] = sealedLauncher(t, app, "l-1", "acme/app")
	db.starts = []launcher.Start{sentStart("acme/app", "s-aaaa111111", "l-1", time.Now().Add(-time.Minute))}
	app.Launch.Store = &panicOnce{fakeLaunchers: db}
	ch := handledCallIns(app)

	app.noteCallIn("acme/app", "builder-s-aaaa111111")
	waitCallIn(t, ch, "acme/app s-aaaa111111")
	if !db.start("acme/app", "s-aaaa111111").CalledIn.IsZero() {
		t.Fatal("the save that panicked marked the start")
	}
	app.noteCallIn("acme/app", "builder-s-aaaa111111")
	waitCallIn(t, ch, "acme/app s-aaaa111111")
	if db.start("acme/app", "s-aaaa111111").CalledIn.IsZero() {
		t.Fatal("the next call didn't mark the start")
	}
}
