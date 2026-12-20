package web

import (
	"context"

	"github.com/mergepace/mergepace/internal/notify"
)

// recoveryToldUsedUp tells repo's admins, once for the month, that the
// month's model checks are used up (#138; docs/design/recovery, "A monthly
// limit"): recovery then uses Mergepace's rules alone until the month
// ends. It uses notify's once-only delivery: the notice's key holds the
// month, so the store keeps one per admin and repository however many
// checks are refused, server copies run, or restarts happen. heldSent only
// spares the access lookups of a refusal that comes again within the hour.
// Nothing here waits on the helper or reads another service.
func (s *Server) recoveryToldUsedUp(ctx context.Context, repo string, hosted bool) {
	if s.Notify == nil {
		return
	}
	now := s.Now()
	d, ok := notify.ModelChecksUsedUp(repo, hosted, now, s.notifyLinks())
	key := repo + "|" + d.Key
	if !ok || s.heldSent.recent(key, now) {
		return
	}
	if _, err := notify.Deliver(ctx, s.Notify, d, s.notifyRecipients(), now); err != nil {
		s.notifyErr("delivering", err)
		return
	}
	s.heldSent.note(key, now)
}
