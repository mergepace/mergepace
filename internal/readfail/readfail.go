// Package readfail says why a Report's read stopped, in words for the page.
package readfail

import (
	"context"
	"errors"

	"github.com/mergepace/mergepace/internal/integration"
)

// Unknown is the Report's line when a read stopped and nothing
// says why (an old saved read, or an error Mergepace has no name for).
const Unknown = "The read stopped, and Mergepace doesn't know why. Try again in a few minutes. If it stops again, ask whoever runs this server to look at its log."

// shortTerm is a limit that says it is the short-term kind (too many calls
// at once), not the hourly budget. An adapter's limit error may have it.
type shortTerm interface{ ShortTerm() bool }

// Text says why a Report's read stopped and what happens next, from
// the error it stopped on. host is the code host's name on screen (its
// adapter's Title); readCtx is the read's own context, whose deadline is the
// time-out. The hourly limit is named only when the host said it was reached.
func Text(readCtx context.Context, err error, host string) string {
	if l, ok := integration.AsLimit(err); ok {
		var st shortTerm
		if errors.As(err, &st) && st.ShortTerm() {
			return host + " asked Mergepace to slow down for a few minutes, because too many calls came at once. Try again in a few minutes."
		}
		return host + "'s hourly limit on what one app can read was reached. It resets at " + l.LimitedUntil().UTC().Format("15:04") + " UTC. Try again then."
	}
	if errors.Is(err, context.DeadlineExceeded) || readCtx != nil && errors.Is(readCtx.Err(), context.DeadlineExceeded) {
		return "The read took longer than 10 minutes, so Mergepace stopped it. Try again: a quieter moment is faster."
	}
	return Unknown
}
