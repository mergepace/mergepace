package operator

import (
	"context"
	"errors"
	"time"
)

const (
	// ErrorJob is the due-work job that closes the cases of errors that
	// stayed away.
	ErrorJob = "operator-error-cases"
	// ErrorLook is how often the job looks again while an error case is
	// open.
	ErrorLook = time.Hour
)

// ErrorCase is an open case of a server error, as the job reads it.
type ErrorCase struct {
	ID       int64
	LastSeen time.Time
	// Version is the server version the error was last seen on.
	Version string
}

// ErrorStore is the saved cases the job needs (store.DB, through a small
// adapter).
type ErrorStore interface {
	OpenErrorCases(ctx context.Context) ([]ErrorCase, error)
	// CloseErrorCase closes case id for Mergepace itself, saying why;
	// closed is false for one that is closed already.
	CloseErrorCase(ctx context.Context, id int64, why string, now time.Time) (closed bool, err error)
}

// CloseQuietErrors closes the open error cases that are over (ErrorOver:
// the error stayed away for QuietFor on a newer version than running). It
// says when to look again: ErrorLook on while an error case stays open,
// zero when none does (a new case wakes the job). A case that can't be
// closed is tried again at the next look; the others are still closed.
func CloseQuietErrors(ctx context.Context, st ErrorStore, running string, now time.Time) (next time.Time, err error) {
	cases, err := st.OpenErrorCases(ctx)
	if err != nil {
		return time.Time{}, err
	}
	var failed error
	left := 0
	for _, c := range cases {
		if !ErrorOver(c.LastSeen, c.Version, running, now) {
			left++
			continue
		}
		if _, err := st.CloseErrorCase(ctx, c.ID, "The error stayed away for 2 days on a newer version.", now); err != nil {
			failed = errors.Join(failed, err)
			left++
		}
	}
	if left == 0 {
		return time.Time{}, failed
	}
	return now.Add(ErrorLook), failed
}
