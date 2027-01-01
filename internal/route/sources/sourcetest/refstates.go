package sourcetest

import (
	"context"
	"errors"
	"testing"

	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/route/sources"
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

// Places checks that s names its place want, and that once hide ran, so its
// key can't see the place, it says problem.
func Places(t *testing.T, s sources.Placed, want string, hide func(), problem string) {
	t.Helper()
	if got, err := s.Place(context.Background()); err != nil || got != want {
		t.Errorf("the place is %q, %v; want %q", got, err, want)
	}
	hide()
	if got, err := s.Place(context.Background()); err == nil || err.Error() != problem {
		t.Errorf("a place it can't see: %q, %v; want %q", got, err, problem)
	}
}
