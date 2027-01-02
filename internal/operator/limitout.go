package operator

import (
	"context"
	"errors"
	"strings"
	"time"
)

// The code host's hourly limit running out (#2007): one server case for each time
// an installation's limit runs out, opened by the copy that saw the host
// refuse (the database lets one copy open it, and only that one tells
// people), and closed by itself once the limit is back. It has the rules
// only, like the rest of this package.
const (
	// LimitOutPrefix starts the cause of a limit-out case; the
	// installation's account follows it.
	LimitOutPrefix = "host-limit-out:"
	// LimitOutJob is the due-work job that closes these cases, woken when
	// one opens and run again when the limit is due to end.
	LimitOutJob = "operator-limit-out"
	// LimitOutMostFor is the longest an hourly limit lasts: a case this old
	// whose installation this copy doesn't know is closed, so none stays
	// open for good.
	LimitOutMostFor = 70 * time.Minute
	// LimitOutClosedWhy is why Mergepace closes the case.
	LimitOutClosedWhy = "The limit is back, and Mergepace went on by itself."
)

// LimitOutCause is the cause of the case for installation (its account).
func LimitOutCause(installation string) string {
	return LimitOutPrefix + strings.ToLower(strings.TrimSpace(installation))
}

// LimitOutInstallation is the installation a limit-out case's cause names;
// ok is false for any other cause.
func LimitOutInstallation(cause string) (string, bool) {
	inst, ok := strings.CutPrefix(cause, LimitOutPrefix)
	return inst, ok && inst != ""
}

// LimitOutTitle is the case's title: what stopped and when it goes on. host
// is the code host's name, from its adapter.
func LimitOutTitle(host, installation string, until time.Time) string {
	if host = strings.TrimSpace(host); host == "" {
		host = "The code host"
	}
	return host + "'s hourly limit for " + installation + " ran out. Mergepace makes no calls with it and goes on by itself at " +
		until.UTC().Format("2 Jan 15:04 UTC") + "."
}

// LimitOutCase is an open case about a limit that ran out.
type LimitOutCase struct {
	ID           int64
	Installation string
	Opened       time.Time
}

// LimitOutStore is the saved cases the job needs (store.DB, through a small
// adapter).
type LimitOutStore interface {
	OpenLimitOutCases(ctx context.Context) ([]LimitOutCase, error)
	// CloseLimitOutCase closes case id for Mergepace itself, saying why;
	// closed is false for one that is closed already.
	CloseLimitOutCase(ctx context.Context, id int64, why string, now time.Time) (closed bool, err error)
}

// LimitEnd says until when installation's limit is in force on this server
// copy. known is false when the copy has no memory of the installation (it
// restarted since); until is zero (or past) when no limit is in force.
type LimitEnd func(installation string) (until time.Time, known bool)

// CloseLimitOut closes the open cases whose limit is over: this copy knows
// the installation and no limit is in force, or it doesn't know it and
// LimitOutMostFor has passed since the case opened. It says when to look
// again: when the first limit still in force ends, and zero when no case
// stays open (a new case wakes the job). It reads no other service. A
// case that can't be closed is tried again at the next look; the others
// are still closed.
func CloseLimitOut(ctx context.Context, st LimitOutStore, end LimitEnd, now time.Time) (next time.Time, err error) {
	cases, err := st.OpenLimitOutCases(ctx)
	if err != nil {
		return time.Time{}, err
	}
	later := func(t time.Time) {
		if next.IsZero() || t.Before(next) {
			next = t
		}
	}
	var failed error
	for _, c := range cases {
		until, known := end(c.Installation)
		over := false
		switch {
		case known && !until.After(now):
			over = true
		case known:
			later(until)
		case !now.Before(c.Opened.Add(LimitOutMostFor)):
			over = true
		default:
			later(c.Opened.Add(LimitOutMostFor))
		}
		if !over {
			continue
		}
		if _, cerr := st.CloseLimitOutCase(ctx, c.ID, LimitOutClosedWhy, now); cerr != nil {
			failed = errors.Join(failed, cerr)
			later(now.Add(time.Minute))
		}
	}
	return next, failed
}
