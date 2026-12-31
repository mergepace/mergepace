package stats

import (
	"testing"
	"time"
)

func TestFirstMergeLine(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	tests := []struct {
		name              string
		code, taken, done time.Time
		want              string
	}{
		{"minutes", at, at.Add(time.Minute), at.Add(40 * time.Minute), "First agent pull request merged 40 min after Mergepace was set up."},
		{"hours", at, at.Add(time.Minute), at.Add(130 * time.Minute), "First agent pull request merged 2 h 10 min after Mergepace was set up."},
		{"no first run step", time.Time{}, at, at, ""},
		{"no merge yet", at, at, time.Time{}, ""},
		{"merge before the first run", at.Add(time.Hour), at.Add(time.Hour), at, ""},
		{"same moment", at, at, at, ""},
		{"no task taken: code recorded by a visit to a repository already running", at, time.Time{}, at.Add(40 * time.Minute), ""},
		{"task taken before the code step", at.Add(time.Minute), at, at.Add(time.Hour), ""},
		{"task taken after the merge", at, at.Add(2 * time.Hour), at.Add(time.Hour), ""},
	}
	for _, tt := range tests {
		if got := FirstMergeLine(tt.code, tt.taken, tt.done); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}
}
