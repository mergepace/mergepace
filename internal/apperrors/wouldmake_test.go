package apperrors

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/faults"
)

func TestWouldMake(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	day := func(back int) string { return now.AddDate(0, 0, -back).Format(time.DateOnly) }
	crash := Seen{Fatal: true, Days: map[string]int64{day(2): 1, day(1): 4}}
	often := Seen{Days: map[string]int64{day(3): faults.Often}}
	rare := Seen{Days: map[string]int64{day(3): faults.Often - 1, day(1): 1}}
	old := Seen{Fatal: true, Days: map[string]int64{day(WouldMakeDays): 9}}
	if got := WouldMake([]Seen{crash, often, rare, old}, now); got != 2 {
		t.Fatalf("a crash and an often-seen kind make a task each, a rare one and one outside the window none: got %d, want 2", got)
	}
	if got := WouldMake(nil, now); got != 0 {
		t.Fatalf("no kinds: got %d", got)
	}
	// A kind makes one task only, however many days it is seen.
	if got := WouldMake([]Seen{crash}, now); got != 1 {
		t.Fatalf("one kind seen on two days: got %d, want 1", got)
	}
	// Past the daily limit a kind waits for a later day it is seen on.
	var many []Seen
	for range faults.MaxNewADay + 3 {
		many = append(many, Seen{Fatal: true, Days: map[string]int64{day(2): 1, day(0): 1}})
	}
	if got := WouldMake(many, now); got != len(many) {
		t.Fatalf("kinds past the day's limit make their task a later day: got %d, want %d", got, len(many))
	}
	onlyOneDay := make([]Seen, faults.MaxNewADay+3)
	for i := range onlyOneDay {
		onlyOneDay[i] = Seen{Fatal: true, Days: map[string]int64{day(2): 1}}
	}
	if got := WouldMake(onlyOneDay, now); got != faults.MaxNewADay {
		t.Fatalf("a day makes at most %d: got %d", faults.MaxNewADay, got)
	}
}

func TestWouldMakeText(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		n, kinds int
		want     string
	}{
		{0, 0, "nothing to base an estimate on"},
		{0, 3, "no tasks"},
		{1, 3, "1 task."},
		{4, 6, "4 tasks"},
	} {
		if got := WouldMakeText(c.n, c.kinds); !strings.Contains(got, c.want) {
			t.Errorf("WouldMakeText(%d, %d) = %q, want it to say %q", c.n, c.kinds, got, c.want)
		}
	}
}
