// Package told tells the server's operators that cases opened
// (docs/design/operator/README.md, "What becomes a case": "An operator is
// notified only when a case needs a person"). One notification for each
// case, or one "N new cases need you" for a burst, to the operators who
// have signed in. Stuck work opens quietly, so it is never part of a
// burst. It takes the database and the operators' logins as arguments: no
// state, no clock of its own.
package told

import (
	"context"
	"time"

	"github.com/mergepace/mergepace/internal/faults"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/store"
)

// Store is what telling reads; store.DB is the PostgreSQL one.
type Store interface {
	OperatorPeople(ctx context.Context, logins []string, now time.Time) ([]int64, error)
	OperatorCaseTimes(ctx context.Context, from time.Time) ([]store.OperatorCaseTime, error)
}

var _ Store = (*store.DB)(nil)

// Operators gives the operators with one of admins (their logins) who have
// signed in a notification for each case in ids, kept in notes, dated now,
// linking to base ("" for a link with no address). Telling the same case again adds
// nothing (each notification has its case's key). With no case, no
// operator or no one signed in, nothing is told.
func Operators(ctx context.Context, db Store, notes notify.Store, admins []string, ids []int64, now time.Time, base string) error {
	if db == nil || notes == nil || len(ids) == 0 {
		return nil
	}
	people, err := db.OperatorPeople(ctx, admins, now)
	if err != nil || len(people) == 0 {
		return err
	}
	times, err := db.OperatorCaseTimes(ctx, now.Add(-faults.Gather))
	if err != nil {
		return err
	}
	told := 0 // stuck work opens quietly, so it is no part of a burst
	for _, c := range times {
		if c.Source != operator.Stuck {
			told++
		}
	}
	var first error
	for _, d := range notify.OperatorCaseDrafts(ids, told, now, base) {
		if _, err := notify.DeliverToOperators(ctx, notes, d, people, 0, now); err != nil && first == nil {
			first = err
		}
	}
	return first
}
