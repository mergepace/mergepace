package operator

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/recovery"
)

var t0 = time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

func TestStuckDueAfterRecoveryTurn(t *testing.T) {
	t.Parallel()
	items := []recovery.Item{{Kind: "ci_red", Ref: "#1", Since: t0}}
	rec := RecoverAfterOff

	now := t0.Add(2*time.Hour + 29*time.Minute)
	due, next := StuckDue(items, rec, now)
	if len(due) != 0 || !next.Equal(now.Add(time.Minute)) {
		t.Fatalf("2h29: due=%v next=%v", due, next)
	}
	due, next = StuckDue(items, rec, t0.Add(2*time.Hour+30*time.Minute))
	if len(due) != 1 || due[0].Ref != "#1" || !due[0].Since.Equal(t0) || !next.IsZero() {
		t.Fatalf("2h30: due=%v next=%v", due, next)
	}
}

func TestStuckDueSkipsPersonOnlyAndNoSince(t *testing.T) {
	t.Parallel()
	items := []recovery.Item{
		{Kind: "needs_answer", Ref: "#2", Since: t0},
		{Kind: "ci_red", Ref: "#3"},
	}
	due, next := StuckDue(items, 0, t0.Add(100*time.Hour))
	if len(due) != 0 || !next.IsZero() {
		t.Fatalf("due=%v next=%v", due, next)
	}
}

func TestStuckDueSortedAndEarliestNext(t *testing.T) {
	t.Parallel()
	items := []recovery.Item{
		{Kind: "b", Ref: "2", Since: t0},
		{Kind: "b", Ref: "1", Since: t0},
		{Kind: "a", Ref: "9", Since: t0},
		{Kind: "c", Ref: "x", Since: t0.Add(3 * time.Hour)},
		{Kind: "c", Ref: "y", Since: t0.Add(2 * time.Hour)},
	}
	now := t0.Add(2 * time.Hour)
	due, next := StuckDue(items, 0, now)
	want := []string{"a9", "b1", "b2"}
	if len(due) != len(want) {
		t.Fatalf("due=%v", due)
	}
	for i, d := range due {
		if d.Kind+d.Ref != want[i] {
			t.Fatalf("order %v", due)
		}
	}
	if !next.Equal(t0.Add(4 * time.Hour)) {
		t.Fatalf("next=%v", next)
	}
}

func TestErrorOver(t *testing.T) {
	t.Parallel()
	now := t0.Add(QuietFor)
	cases := []struct {
		name            string
		last            time.Time
		seenOn, running string
		want            bool
	}{
		{"48h, newer version", t0, "v1", "v2", true},
		{"just under 48h", t0.Add(time.Second), "v1", "v2", false},
		{"same version", t0, "v1", "v1", false},
		{"unknown running version", t0, "v1", "", false},
		{"never seen time", time.Time{}, "v1", "v2", false},
	}
	for _, c := range cases {
		if got := ErrorOver(c.last, c.seenOn, c.running, now); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}

// Nothing for an operator to do about a flaky test or a wait Mergepace
// chose: neither is ever due, and the ones that matter still are.
func TestStuckDueSkipsWhatNeedsNoOperator(t *testing.T) {
	t.Parallel()
	items := []recovery.Item{
		{Kind: "flaky_test", Ref: "ci", Since: t0},
		{Kind: "held", Ref: "acme/app", Since: t0},
		{Kind: "start_blocked", Ref: "acme/app", Since: t0},
		{Kind: "changes_not_fixed", Ref: "#7", Since: t0},
	}
	due, next := StuckDue(items, 0, t0.Add(100*time.Hour))
	if len(due) != 2 || due[0].Kind != "changes_not_fixed" || due[1].Kind != "start_blocked" || !next.IsZero() {
		t.Fatalf("due=%v next=%v", due, next)
	}
}
