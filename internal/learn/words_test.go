package learn_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/learn/runner"
)

var wordsNow = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func row(state string, why learn.Why) learn.Row {
	return learn.Row{
		Trial: learn.Trial{ID: 7, Setting: "review_parallel", State: state, Old: json.RawMessage("2"), New: json.RawMessage("3"),
			Started: wordsNow.AddDate(0, 0, -4), Ends: wordsNow.AddDate(0, 0, 10)},
		Why: why, Finished: wordsNow.AddDate(0, 0, -1),
	}
}

func TestWordsEachState(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		r    learn.Row
		want []string
		stop bool
		undo bool
	}{
		{"trying", row("trying", learn.Why{}), []string{"Reviewers at once: 2 or 3.", "Day 5 of 14."}, true, false},
		{"kept", row("kept", learn.Why{NewValue: 18 * 60, OldValue: 41 * 60}), []string{"3 reviewers at once instead of 2.", "Reviews waited 18 min on the days it was on, 41 min on the others."}, false, true},
		{"dropped few days", row("dropped", learn.Why{Code: "not_enough_days", Pairs: 4}), []string{"4 of 7 pairs", "needed 2 more", "Not tried again before 9 March."}, false, false},
		{"dropped few tasks", row("dropped", learn.Why{Code: "waiting_tasks", NewTasks: 200, OldTasks: 180}), []string{"needed 30 more with it and 50 more without"}, false, false},
		{"stopped", row("stopped", learn.Why{Code: "stopped_by_person"}), []string{"Stopped by a person", "Not tried again"}, false, false},
		{"undone", row("undone", learn.Why{}), []string{"undone, back to 2 (it was 3)", "Not tried again"}, false, false},
	} {
		l := learn.Words(c.r, wordsNow)
		for _, w := range c.want {
			if !strings.Contains(l.Text+" "+l.Detail, w) {
				t.Errorf("%s: %q lacks %q", c.name, l.Text+" "+l.Detail, w)
			}
		}
		if l.Stop != c.stop || l.Undo != c.undo {
			t.Errorf("%s: stop %v undo %v", c.name, l.Stop, l.Undo)
		}
	}
}

func TestWordsUnreadableFailsPlain(t *testing.T) {
	t.Parallel()
	r := row("dropped", learn.Why{Code: "nonsense"})
	r.Old = json.RawMessage("not a number")
	l := learn.Words(r, wordsNow)
	if !strings.Contains(l.Text, "couldn't be read") || l.Undo || l.Stop {
		t.Errorf("got %+v", l)
	}
}

func TestWordsEmptySaysWhatToDo(t *testing.T) {
	t.Parallel()
	if s := learn.Empty("auto"); !strings.Contains(s, "Try changes and keep what helps") {
		t.Error(s)
	}
	if s := learn.Empty("try"); !strings.Contains(s, "Nothing learned yet") {
		t.Error(s)
	}
}

func TestNotAgainForMatchesRunner(t *testing.T) {
	t.Parallel()
	if learn.NotAgainFor != runner.NotAgainFor {
		t.Errorf("learn %v, runner %v", learn.NotAgainFor, runner.NotAgainFor)
	}
}
