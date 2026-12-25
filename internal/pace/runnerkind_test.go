package pace

import (
	"testing"
	"time"
)

func TestBlockedKinds(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	ago := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	wait := func(kind string, m int) JobWait { return JobWait{Created: ago(m), Kind: kind} }
	ran := func(kind string, created, started int) JobWait {
		return JobWait{Created: ago(created), Started: ago(started), Kind: kind}
	}
	three := []JobWait{wait("self-hosted,gpu", 50), wait("self-hosted,gpu", 40), wait("self-hosted,gpu", 35)}
	cases := []struct {
		name string
		jobs []JobWait
		want []Blocked
	}{
		{"three waiting while another kind runs", append(slicesOf(three), ran("ubuntu-latest", 20, 19)),
			[]Blocked{{Kind: "self-hosted,gpu", Jobs: 3, Since: ago(50)}}},
		{"two jobs are a short line", append(slicesOf(three[:2]), ran("ubuntu-latest", 20, 19)), nil},
		{"one of its kind started: a busy machine, not a block", append(slicesOf(three), ran("self-hosted,gpu", 25, 10), ran("ubuntu-latest", 20, 19)), nil},
		{"it goes away when one starts", append(slicesOf(three), ran("self-hosted,gpu", 50, 1), ran("ubuntu-latest", 20, 19)), nil},
		{"nothing runs at all: not about one kind", slicesOf(three), nil},
		{"jobs not yet 30 minutes old", []JobWait{wait("a", 29), wait("a", 20), wait("a", 10), ran("b", 5, 4)}, nil},
		{"no labels: not known", []JobWait{wait("", 50), wait("", 40), wait("", 35), ran("", 20, 19)}, nil},
	}
	for _, c := range cases {
		got := BlockedKinds(c.jobs, now)
		if len(got) != len(c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s: got %v, want %v", c.name, got, c.want)
			}
		}
	}
}

func slicesOf(j []JobWait) []JobWait { return append([]JobWait(nil), j...) }

func TestBlockedLabels(t *testing.T) {
	t.Parallel()
	if got := (Blocked{Kind: "self-hosted,gpu"}).Labels(); len(got) != 2 || got[1] != "gpu" {
		t.Errorf("Labels = %v", got)
	}
}
