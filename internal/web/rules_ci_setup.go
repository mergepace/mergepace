package web

// The Setup row for trusted CI statuses (#5884, #5964; design
// docs/design/projects/README.md, "Trusted CI statuses"). When a merge
// decision's CI read left out a green status only because its poster also
// made commits in the pull request (saved by merge_reads.go, #5963), Setup
// names the status and the account and offers one button: it opens the
// Rules page's fold with the pair filled in. The fold's Add asks the
// "Looser:" question before anything is saved, so the button never saves.
// Drawn from saved facts only: no call to the code host.

import (
	"context"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
)

// droppedStatusLister is what the row needs of Server.DroppedStatuses
// (store.DB has it): the pairs saved for a repository, newest first.
type droppedStatusLister interface {
	DroppedStatuses(ctx context.Context, repo string) ([]store.DroppedStatus, error)
}

// ciPrefillName and ciPrefillBy are the Rules page's query fields that
// fill the fold's Add form (and open the fold).
const (
	ciPrefillName = "ci_name"
	ciPrefillBy   = "ci_by"
)

// droppedStatusRow is Setup's row for the newest saved pair that repo
// doesn't trust yet; false when none was saved, the saved list can't be
// read, or the settings can't be read (the row is only an offer: nothing
// is decided on it, and the fold can't be used then either).
func (s *Server) droppedStatusRow(ctx context.Context, repo string) (setupcheck.Row, bool) {
	l, ok := s.DroppedStatuses.(droppedStatusLister)
	if !ok || l == nil {
		return setupcheck.Row{}, false
	}
	list, err := l.DroppedStatuses(ctx, repo)
	if err != nil || len(list) == 0 {
		return setupcheck.Row{}, false
	}
	c := s.undoCall(ctx, nil, repo)
	if c == nil {
		return setupcheck.Row{}, false
	}
	eff, err := s.resolveCall(c)
	if err != nil {
		return setupcheck.Row{}, false
	}
	trusted := ciStatusesOf(eff.Get(levels.TrustedStatuses).Value)
	for _, d := range list {
		if slices.ContainsFunc(trusted, func(t config.TrustedStatus) bool {
			return t.Name == d.Name && strings.EqualFold(t.By, d.Login)
		}) {
			continue // trusted since it was saved
		}
		return setupcheck.DroppedStatusRow(d.Name, d.Login)
	}
	return setupcheck.Row{}, false
}
