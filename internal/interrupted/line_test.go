package interrupted

import (
	"testing"
	"time"
)

func TestLine(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	stop := func(task, acct string, ago time.Duration, inARow int) Stop {
		return Stop{Task: task, Account: acct, At: now.Add(-ago), InARow: inARow}
	}
	stops := []Stop{stop("#1", "Bot", time.Hour, 1), stop("#2", "bot", time.Hour, 1), stop("#2", "bot", 2*time.Hour, 1),
		stop("#3", "bot", time.Hour, Most),   // set aside for a person: not waiting for an agent
		stop("#4", "bot", 8*24*time.Hour, 1), // older than a week
		stop("#5", "other", 3*time.Hour, 1)}
	hold := func(acct string, resets time.Time) AccountHold {
		return AccountHold{Account: acct, Since: now.Add(-time.Hour), ResetsAt: resets}
	}
	freed := hold("other", time.Time{})
	freed.FreedAt = now

	cases := []struct {
		name  string
		holds []AccountHold
		want  string
	}{
		{"reset ahead", []AccountHold{hold("bot", now.Add(3*time.Hour+45*time.Minute))},
			"Out of credits. The work on 3 tasks is saved. Agents start again about 15:45 UTC."},
		{"reset days ahead", []AccountHold{hold("bot", now.Add(50*time.Hour))},
			"Out of credits. The work on 3 tasks is saved. Agents start again about Tue Dec 29, 14:00 UTC."},
		{"no reset time", []AccountHold{hold("bot", time.Time{})},
			"Out of credits. The work on 3 tasks is saved. Mergepace tries every hour."},
		{"reset passed", []AccountHold{hold("bot", now.Add(-time.Minute))},
			"Out of credits. The work on 3 tasks is saved. Mergepace tries every hour."},
		{"earliest reset", []AccountHold{hold("bot", now.Add(5*time.Hour)), hold("other", now.Add(time.Hour))},
			"Out of credits. The work on 3 tasks is saved. Agents start again about 13:00 UTC."},
		{"freed hold is ignored", []AccountHold{freed},
			"Agents stopped before they finished. The work on 3 tasks is saved. The next agent continues it."},
		{"no hold", nil,
			"Agents stopped before they finished. The work on 3 tasks is saved. The next agent continues it."},
	}
	for _, c := range cases {
		if got := FactsOf(stops, c.holds, now).Line(now); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
	if got := FactsOf(stops[:1], nil, now).Line(now); got != "Agents stopped before they finished. The work on 1 task is saved. The next agent continues it." {
		t.Errorf("one task: %q", got)
	}
	if got := FactsOf(stops[3:5], nil, now).Line(now); got != "" {
		t.Errorf("only set-aside and old stops should say nothing: %q", got)
	}
	if got := Accounts(stops); len(got) != 2 || got[0] != "bot" || got[1] != "other" {
		t.Errorf("accounts: %v", got)
	}
}
