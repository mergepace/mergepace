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

// The two changes Mergepace already makes, and a look again at a kept
// number, read as plain sentences.
func TestWordsMeasuredChangesAndLookAgain(t *testing.T) {
	t.Parallel()
	r := row("trying", learn.Why{})
	r.Setting, r.Old, r.New = "routing.one_at_a_time", json.RawMessage(`""`), json.RawMessage(`"go.mod"`)
	if l := learn.Words(r, wordsNow); l.Text != "One pull request at a time for go.mod. Day 5 of 14." || !l.Stop {
		t.Errorf("trying: %+v", l)
	}
	r = row("kept", learn.Why{NewValue: 3600, OldValue: 7200})
	r.Setting, r.Old, r.New = "routing.folders_first", json.RawMessage("false"), json.RawMessage("true")
	if l := learn.Words(r, wordsNow); l.Text != "Folders with nothing open first: on, and kept." || !strings.Contains(l.Detail, "Tasks took 60 min") {
		t.Errorf("kept: %+v", l)
	}
	r = row("dropped", learn.Why{Code: "not_better_enough", NewValue: 60, OldValue: 60})
	r.Source = "look_again"
	if l := learn.Words(r, wordsNow); !strings.HasPrefix(l.Text, "Reviewers at once: looked at again. No clear difference") || !strings.Contains(l.Text, "2 is back instead of 3.") {
		t.Errorf("put back: %+v", l)
	}
	r = row("kept", learn.Why{NewValue: 60, OldValue: 120})
	r.Source = "look_again"
	if l := learn.Words(r, wordsNow); !strings.Contains(l.Text, "It still helped when looked at again.") || l.Undo {
		t.Errorf("kept again: %+v", l)
	}
	if runner.SourceLookAgain != "look_again" || runner.SettingFoldersFirst != "routing.folders_first" || runner.SettingOneAtATime != "routing.one_at_a_time" {
		t.Fatal("the runner's names differ from the words'")
	}
}

// An instruction trial counts its 60 days, says when it ended for lack of
// tasks, and reads its shares by its goal (#557).
func TestWordsInstructionTrial(t *testing.T) {
	t.Parallel()
	r := learn.Row{Trial: learn.Trial{ID: 3, Role: "builder", State: "trying", Goal: "given_back",
		Started: wordsNow.AddDate(0, 0, -4), Ends: wordsNow.AddDate(0, 0, 56)}}
	if l := learn.Words(r, wordsNow); !strings.HasPrefix(l.Text, "New text for builders. Day 5 of at most 60") || !l.Stop {
		t.Errorf("trying: %+v", l)
	}
	if l := learn.Words(r, wordsNow.AddDate(0, 0, 57)); !strings.Contains(l.Text, "60 days are over") {
		t.Errorf("watching the last tasks: %+v", l)
	}
	r.State, r.Finished = "dropped", wordsNow
	r.Why = learn.Why{Code: runner.EndNotEnoughTasks, NewTasks: 100, OldTasks: 120}
	if l := learn.Words(r, wordsNow); !strings.Contains(l.Text, "Not enough work to tell in 60 days: 100 tasks with it and 120 without. It needed 130 more with it and 110 more without.") {
		t.Errorf("not enough: %+v", l)
	}
	r.State, r.Goal = "kept", "changes_asked"
	r.Why = learn.Why{Code: "kept", NewTasks: 240, OldTasks: 250, NewValue: 0.2, OldValue: 0.4}
	if l := learn.Words(r, wordsNow); l.Text != "New text for builders: added, and kept." || l.Detail != "Tasks with changes asked: 20% of 240 tasks with it, 40% of 250 without." {
		t.Errorf("kept: %+v", l)
	}
	for code, want := range map[string]string{runner.EndRoleRefused: "only the text for builders", runner.EndTextChanged: "changed the rules for agents"} {
		r.State, r.Why = "stopped", learn.Why{Code: code}
		if l := learn.Words(r, wordsNow); !strings.Contains(l.Text, want) {
			t.Errorf("%s: %+v", code, l)
		}
	}
}
