package operator

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// The database's connections (#1208): how many of them all server copies
// use, out of the most the database allows, and the server case when that
// stays high.
const (
	// ConnCause is the cause of the server case about connections.
	ConnCause = "database-connections"
	// ConnWarnAt is the use, in percent, that opens a case once it has
	// lasted ConnWarnFor; ConnClearUnder is the use under which it closes.
	ConnWarnAt     = 80
	ConnClearUnder = 70
	ConnWarnFor    = 5 * time.Minute
	// ConnLook is how often the job reads the use; ConnLookOver how often
	// while it is at ConnWarnAt or more and no case is open yet.
	ConnLook     = 5 * time.Minute
	ConnLookOver = time.Minute
	// ConnClosedWhy is why Mergepace closes the case.
	ConnClosedWhy = "Fewer than 70% of the database's connections are in use again."
)

// ConnUse is how many connections to the database are in use, by every
// server copy and anything else connected, out of Most, the most it allows
// them. Most is 0 when the database doesn't say.
type ConnUse struct {
	InUse, Most int
}

// Known reports whether the database said how many it allows.
func (u ConnUse) Known() bool { return u.Most > 0 }

// Percent is the use in percent, rounded down; 0 when the most isn't known.
func (u ConnUse) Percent() int {
	if !u.Known() || u.InUse <= 0 {
		return 0
	}
	return u.InUse * 100 / u.Most
}

// Title is the case's title for u.
func (u ConnUse) Title() string {
	return fmt.Sprintf("%d%% of the database's connections are in use (%d of %d).", u.Percent(), u.InUse, u.Most)
}

// ConnStore is what the job needs from the database (store.DB, through a
// small adapter that names the running version).
type ConnStore interface {
	// ReadConnUse reads the use from the database's own numbers.
	ReadConnUse(ctx context.Context) (ConnUse, error)
	// MarkConnOver saves now as when the use went to ConnWarnAt or more,
	// unless a time is saved already, and answers the saved time.
	MarkConnOver(ctx context.Context, now time.Time) (since time.Time, err error)
	// ClearConnOver forgets that time.
	ClearConnOver(ctx context.Context) error
	// OpenConnCase opens the server case about connections, or joins the
	// open one; opened says this call opened it.
	OpenConnCase(ctx context.Context, title string, now time.Time) (id int64, opened bool, err error)
	// CloseConnCase closes the open case about connections, saying why;
	// closed is false when none is open.
	CloseConnCase(ctx context.Context, why string, now time.Time) (closed bool, err error)
}

// WatchConns reads the use and keeps the case in step with it: at
// ConnWarnAt or more for ConnWarnFor (the time it went over is saved, so a
// restart or another copy doesn't start the count again) it opens one case,
// and under ConnClearUnder it closes it. In between, the case stays as it
// is and the count starts again. A use that can't be read, or a database
// that doesn't say its most, changes nothing. It says when to look again.
func WatchConns(ctx context.Context, st ConnStore, now time.Time) (next time.Time, err error) {
	next = now.Add(ConnLook)
	u, err := st.ReadConnUse(ctx)
	if err != nil || !u.Known() {
		return next, err
	}
	p := u.Percent()
	if p < ConnWarnAt {
		err = st.ClearConnOver(ctx)
		if p < ConnClearUnder {
			_, cerr := st.CloseConnCase(ctx, ConnClosedWhy, now)
			err = errors.Join(err, cerr)
		}
		return next, err
	}
	since, err := st.MarkConnOver(ctx, now)
	if err != nil {
		return next, err
	}
	if now.Sub(since) < ConnWarnFor {
		if due := since.Add(ConnWarnFor); due.Before(now.Add(ConnLookOver)) {
			return due, nil
		}
		return now.Add(ConnLookOver), nil
	}
	_, _, err = st.OpenConnCase(ctx, u.Title(), now)
	return next, err
}
