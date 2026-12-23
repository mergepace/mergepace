package usage

import (
	"testing"
	"time"
)

func silentRuns(conn string, reported ...bool) []FinishedRun {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var out []FinishedRun // reported is oldest first
	for i, r := range reported {
		out = append(out, FinishedRun{Connection: conn, At: t0.Add(time.Duration(i) * time.Hour), Reported: r})
	}
	return out
}

func repeat(v bool, n int) []bool {
	out := make([]bool, n)
	for i := range out {
		out[i] = v
	}
	return out
}

func TestSilentConnections(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		runs []bool
		want int // runs silent; 0 = none
	}{
		{"9 silent after a report", append([]bool{true}, repeat(false, 9)...), 0},
		{"10 silent after a report", append([]bool{true}, repeat(false, 10)...), 10},
		{"12 silent after reports", append([]bool{true, true}, repeat(false, 12)...), 12},
		{"never reported", repeat(false, 15), 0},
		{"a report closes it", append(append([]bool{true}, repeat(false, 10)...), true), 0},
	} {
		got := SilentConnections(silentRuns("c1", c.runs...))
		if c.want == 0 {
			if len(got) != 0 {
				t.Errorf("%s: got %v, want none", c.name, got)
			}
			continue
		}
		if len(got) != 1 || got[0].Runs != c.want || got[0].Connection != "c1" {
			t.Errorf("%s: got %v, want %d runs", c.name, got, c.want)
		}
	}
	// Since is the first run after the last report; connections are separate.
	runs := append(silentRuns("a", append([]bool{true}, repeat(false, 10)...)...), silentRuns("b", repeat(true, 12)...)...)
	got := SilentConnections(runs)
	if len(got) != 1 || got[0].Connection != "a" || !got[0].Since.Equal(time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)) {
		t.Errorf("got %+v", got)
	}
}
