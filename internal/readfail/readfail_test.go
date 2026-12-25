package readfail

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestText(t *testing.T) {
	t.Parallel()
	until := time.Date(2026, 12, 25, 13, 0, 0, 0, time.UTC)
	expired, cancel := context.WithDeadline(context.Background(), time.Unix(1, 0))
	defer cancel()
	for _, c := range []struct {
		name string
		ctx  context.Context
		err  error
		want []string
		not  []string
	}{
		{"hourly limit", context.Background(), fmt.Errorf("read: %w", fakeLimit{until: until}),
			[]string{"Forge's hourly limit", "13:00 UTC", "Try again then."}, nil},
		{"short-term limit", context.Background(), fakeLimit{until: until, short: true},
			[]string{"Forge asked Mergepace to slow down", "Try again in a few minutes."}, []string{"hourly"}},
		{"time-out", expired, errors.New("context done"),
			[]string{"took longer than 10 minutes", "Try again"}, []string{"hourly", "Forge"}},
		{"time-out in the error", context.Background(), fmt.Errorf("read: %w", context.DeadlineExceeded),
			[]string{"took longer than 10 minutes"}, []string{"hourly"}},
		{"unknown", context.Background(), errors.New("boom"),
			[]string{"doesn't know why", "Try again"}, []string{"hourly", "boom"}},
	} {
		got := Text(c.ctx, c.err, "Forge")
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: no %q in %q", c.name, w, got)
			}
		}
		for _, n := range c.not {
			if strings.Contains(got, n) {
				t.Errorf("%s: %q in %q", c.name, n, got)
			}
		}
	}
}

// fakeLimit is a host's limit error: the test needs no vendor type.
type fakeLimit struct {
	until time.Time
	short bool
}

func (f fakeLimit) Error() string              { return "limited" }
func (f fakeLimit) LimitedUntil() time.Time    { return f.until }
func (f fakeLimit) LimitText(time.Time) string { return "limited" }
func (f fakeLimit) ShortTerm() bool            { return f.short }
