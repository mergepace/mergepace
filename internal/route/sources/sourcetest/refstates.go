package sourcetest

import (
	"context"
	"errors"
	"testing"

	"github.com/mergepace/mergepace/internal/route"
)

// RefStateCase is one answer of a source's RefState: for Ref it says Want,
// or the task is Missing (deleted), or it can't tell (Unread: an error that
// isn't route.ErrRefMissing or route.ErrRefNotHere, so nobody takes a key
// that lost its access for a deleted task).
type RefStateCase struct {
	Ref, Want       string
	Missing, Unread bool
}

// RefStates checks s against cases.
func RefStates(t *testing.T, s route.RefStater, cases ...RefStateCase) {
	t.Helper()
	for _, c := range cases {
		got, err := s.RefState(context.Background(), "acme/app", c.Ref)
		missing, notHere := errors.Is(err, route.ErrRefMissing), errors.Is(err, route.ErrRefNotHere)
		switch {
		case c.Missing && !missing, c.Unread && (err == nil || missing || notHere), !c.Missing && !c.Unread && (err != nil || got != c.Want):
			t.Errorf("RefState(%q) = %q, %v; want %+v", c.Ref, got, err, c)
		}
	}
}
