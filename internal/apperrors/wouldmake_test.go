package apperrors

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/faults"
)

func TestWouldMake(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	day := func(back int) string { return now.AddDate(0, 0, -back).Format(time.DateOnly) }
	many := func(n int, k KindDays) []KindDays {
		out := make([]KindDays, n)
		for i := range out {
			out[i] = k
		}
		return out
	}
	for _, c := range []struct {
		name  string
		kinds []KindDays
		want  int
	}{
		{"nothing saved", nil, 0},
		{"a crash once is a task", []KindDays{{Fatal: true, Days: map[string]int64{day(2): 1}}}, 1},
		{"an ordinary error seen twice is not", []KindDays{{Days: map[string]int64{day(1): 2}}}, 0},
		{"an ordinary error seen 3 times, over days, is one task", []KindDays{{Days: map[string]int64{day(3): 1, day(2): 1, day(0): 4}}}, 1},
		{"more days make no second task for a kind", []KindDays{{Fatal: true, Days: map[string]int64{day(3): 1, day(1): 5}}}, 1},
		{"older than 7 days is not counted", []KindDays{{Fatal: true, Days: map[string]int64{day(WouldDays): 9}}}, 0},
		{"tomorrow is not counted", []KindDays{{Fatal: true, Days: map[string]int64{now.AddDate(0, 0, 1).Format(time.DateOnly): 9}}}, 0},
		{"a zero count is nothing", []KindDays{{Fatal: true, Days: map[string]int64{day(1): 0}}}, 0},
		{"kinds on one day, under the limit, make one each", many(faults.Together-1, KindDays{Fatal: true, Days: map[string]int64{day(1): 1}}), faults.Together - 1},
		{"5 kinds on one day make one task for all", many(faults.Together, KindDays{Fatal: true, Days: map[string]int64{day(1): 1}}), 1},
		{"5 kinds on two days make one each day", append(many(faults.Together, KindDays{Fatal: true, Days: map[string]int64{day(1): 1}}),
			many(faults.Together, KindDays{Fatal: true, Days: map[string]int64{day(2): 1}})...), 2},
	} {
		if got := WouldMake(c.kinds, now); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
	// The same kinds on a later day fall out of the window.
	k := []KindDays{{Fatal: true, Days: map[string]int64{day(0): 1}}}
	if got := WouldMake(k, now.AddDate(0, 0, WouldDays)); got != 0 {
		t.Errorf("a week later: %d, want 0", got)
	}
}
