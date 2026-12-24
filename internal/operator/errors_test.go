package operator

import (
	"context"
	"errors"
	"testing"
	"time"
)

type fakeErrors struct {
	open   []ErrorCase
	closed []int64
	fail   map[int64]bool
	err    error
}

func (f *fakeErrors) OpenErrorCases(context.Context) ([]ErrorCase, error) { return f.open, f.err }
func (f *fakeErrors) CloseErrorCase(_ context.Context, id int64, _ string, _ time.Time) (bool, error) {
	if f.fail[id] {
		return false, errors.New("write failed")
	}
	f.closed = append(f.closed, id)
	return true, nil
}

func TestCloseQuietErrors(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	old, recent := now.Add(-QuietFor-time.Hour), now.Add(-time.Hour)
	for _, c := range []struct {
		name   string
		st     *fakeErrors
		closed []int64
		again  bool
		fails  bool
	}{
		{"none open: the job rests", &fakeErrors{}, nil, false, false},
		{"over: closed, nothing left", &fakeErrors{open: []ErrorCase{{1, old, "v1"}}}, []int64{1}, false, false},
		{"seen lately: stays, looks in an hour", &fakeErrors{open: []ErrorCase{{1, recent, "v1"}}}, nil, true, false},
		{"same version: stays", &fakeErrors{open: []ErrorCase{{1, old, "v2"}}}, nil, true, false},
		{"one over, one not", &fakeErrors{open: []ErrorCase{{1, old, "v1"}, {2, recent, "v1"}}}, []int64{1}, true, false},
		{"a failed close doesn't stop the others", &fakeErrors{open: []ErrorCase{{1, old, "v1"}, {2, old, "v1"}}, fail: map[int64]bool{1: true}}, []int64{2}, true, true},
		{"unreadable: nothing closed", &fakeErrors{err: errors.New("down"), open: []ErrorCase{{1, old, "v1"}}}, nil, false, true},
	} {
		next, err := CloseQuietErrors(context.Background(), c.st, "v2", now)
		if (err != nil) != c.fails {
			t.Errorf("%s: err %v", c.name, err)
		}
		if got := !next.IsZero(); got != c.again || (got && !next.Equal(now.Add(ErrorLook))) {
			t.Errorf("%s: next %v", c.name, next)
		}
		if len(c.st.closed) != len(c.closed) || (len(c.closed) > 0 && c.st.closed[0] != c.closed[0]) {
			t.Errorf("%s: closed %v, want %v", c.name, c.st.closed, c.closed)
		}
	}
}
