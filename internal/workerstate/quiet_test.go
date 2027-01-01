package workerstate

import (
	"testing"
	"time"
)

func TestJudge(t *testing.T) {
	t.Parallel()
	base := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	eps := time.Nanosecond
	task := Seen{LastSign: base, HoldsTask: true}
	restarted := Seen{LastSign: base, HoldsTask: true, HeardSince: base.Add(20 * time.Minute)}
	left := Seen{LastSign: base}
	cases := []struct {
		name string
		s    Seen
		at   time.Duration
		want Presence
	}{
		{"just before quiet", task, QuietAfter - eps, Working},
		{"quiet at limit", task, QuietAfter, Quiet},
		{"just before give back", task, QuietAfter + QuietGrace - eps, Quiet},
		{"give back at limit", task, QuietAfter + QuietGrace, GiveBack},
		{"never signed with task", Seen{HoldsTask: true}, 10 * time.Hour, Working},
		{"restart restarts the 5 minutes", restarted, 20*time.Minute + QuietAfter - eps, Working},
		{"restart, quiet after", restarted, 20*time.Minute + QuietAfter, Quiet},
		{"waiting without task", Seen{LastSign: base, Waiting: true}, 10 * time.Hour, Working},
		{"left", left, time.Minute, Left},
		{"left just before 24h", left, LeftListed - eps, Left},
		{"gone at 24h", left, LeftListed, Gone},
		{"never signed and left", Seen{}, time.Minute, Gone},
	}
	for _, c := range cases {
		if got := Judge(c.s, base.Add(c.at)).Presence; got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

func TestJudgeQuietTimes(t *testing.T) {
	t.Parallel()
	base := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	v := Judge(Seen{LastSign: base, HoldsTask: true}, base.Add(6*time.Minute))
	if !v.WentQuiet.Equal(base.Add(5*time.Minute)) || !v.GiveBackAt.Equal(base.Add(15*time.Minute)) {
		t.Fatalf("times: %+v", v)
	}
}

func TestQuietWords(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 1, 12, 5, 0, 0, time.UTC)
	if got, want := QuietLine("The laptop", at, at.Add(10*time.Minute)),
		"The laptop went quiet at 12:05. Its task is given to the next agent at 12:15."; got != want {
		t.Errorf("got %q", got)
	}
	if got, want := LeftLine("The laptop", at), "The laptop, last here 12:05."; got != want {
		t.Errorf("got %q", got)
	}
}
