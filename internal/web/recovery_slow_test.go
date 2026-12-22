package web

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/recovery/savedfacts"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/watchdog"
)

// silentAsker is a helper that never answers: it waits until it is given
// up on.
type silentAsker struct{ fakeAsker }

func (*silentAsker) Ask(ctx context.Context, _, _, _, _ string) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

// strictStore closes a check as the database does: never once the call's
// time is up.
type strictStore struct{ *fakeRecoveryStore }

func (s strictStore) CloseRecoveryCheck(ctx context.Context, id int64, end store.RecoveryEnd, now time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.fakeRecoveryStore.CloseRecoveryCheck(ctx, id, end, now)
}

// A helper that never answers is given up on while the check still has
// time to decide, tell and close.
func TestRecoverySilentHelperStillClosesTheCheck(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
		s, db := recoveryServer(t, &now, &silentAsker{})
		s.Recovery.Store = strictStore{db}
		cfg := config.Config{Recovery: config.Recovery{Helper: string(recovery.HelperHosted)}}
		findings := []watchdog.Finding{{Invariant: watchdog.IdleTeam, Since: now.Add(-time.Hour), NeedsYou: "x"}}
		ctx, cancel := context.WithTimeout(t.Context(), recoveryTimeout) // as recoveryNote runs it
		defer cancel()
		if err := s.recoveryCheckFor(ctx, "acme/app", cfg, savedfacts.From(dispatch.RepoFacts{}, findings, now)); err != nil {
			t.Fatalf("the check couldn't finish: %v", err)
		}
		c, found, _ := db.LastRecoveryCheck(t.Context(), "acme/app")
		if !found || c.Open() || c.Action != string(recovery.AskPerson) || c.Decision != "tell" {
			t.Fatalf("saved check: %+v (found %v)", c, found)
		}
	})
}
