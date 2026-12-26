package web

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/learn"
)

// silentLineDB is a team database that never answers a Check line's save
// or drop: it waits until it is given up on.
type silentLineDB struct {
	*teamDB
	gaveUp chan error
}

func (d *silentLineDB) SaveCheckLine(ctx context.Context, _ string, _ int, _ learn.Check, _ time.Time) error {
	<-ctx.Done()
	d.gaveUp <- ctx.Err()
	return ctx.Err()
}

func (d *silentLineDB) ForgetCheckLine(ctx context.Context, _ string, _ int) error {
	return d.SaveCheckLine(ctx, "", 0, learn.Check{}, time.Time{})
}

// A database that never answers holds an issue delivery for no longer
// than eventOnceWait: the Check line's save is given up on, and the
// delivery goes on (#1093).
func TestIssueDeliveryCheckLineSilentDatabase(t *testing.T) {
	t.Parallel()
	db := &silentLineDB{teamDB: &teamDB{}, gaveUp: make(chan error, 1)}
	wt := newWebTest(t, withServer(func(s *Server) { s.Usage = db }))
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		wt.App.recordIssueEvents("issues", "acme/app", &webhookPayload{Action: "opened",
			Issue: &webhookIssue{Number: 7, State: "open", Labels: []webhookLabel{{Name: "agent-found"}},
				Body: "Check: reviewer wait should go down\n", UpdatedAt: []byte(`"2026-12-25T07:00:00Z"`)}})
		if waited := time.Since(start); waited != eventOnceWait {
			t.Fatalf("the delivery waited %v on the database, want %v", waited, eventOnceWait)
		}
		if err := <-db.gaveUp; err != context.DeadlineExceeded {
			t.Fatalf("the save ended with %v, want its time limit", err)
		}
	})
}
