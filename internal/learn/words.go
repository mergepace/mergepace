package learn

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// NotAgainFor is how long a change that was dropped, stopped or undone isn't
// tried again in the same repository (docs/design/learning/README.md, "The
// loop"). The runner uses the same number.
const NotAgainFor = 90 * 24 * time.Hour

// The two codes a person's own press saves as a trial's reason.
const (
	CodeStoppedByPerson = "stopped_by_person"
	CodeUndone          = "undone"
)

// Row is one saved trial with how it ended, as the Report's "What Mergepace
// learned" reads it. It is a plain copy of what the database keeps.
type Row struct {
	Trial
	Why      Why
	Finished time.Time // zero while open
	Undone   time.Time // zero unless a kept change was undone
}

// Line is one sentence of "What Mergepace learned": the words, a second line
// with the numbers (may be empty) and which buttons fit.
type Line struct {
	ID     int64
	State  string // the trial's state, for the pill
	Text   string
	Detail string
	Stop   bool // a trial that is still running can be stopped
	Undo   bool // a kept change can be undone
}

// setting is how a setting reads in a sentence.
type setting struct {
	Title string                   // "Reviewers at once"
	Kept  func(nv, old int) string // "3 reviewers at once instead of 2"
	Goal  string                   // what is measured, "Reviews waited"
}

var settings = map[string]setting{
	"review_parallel": {"Reviewers at once", func(n, o int) string {
		return fmt.Sprintf("%d %s at once instead of %d", n, plural(n, "reviewer", "reviewers"), o)
	}, "Reviews waited"},
	"agents": {"Most agents at once", func(n, o int) string {
		return fmt.Sprintf("At most %d %s at once instead of %d", n, plural(n, "agent", "agents"), o)
	}, "Tasks took"},
	"max_open_per_folder": {"Most open pull requests per folder", func(n, o int) string {
		return fmt.Sprintf("At most %d open pull %s per folder instead of %d", n, plural(n, "request", "requests"), o)
	}, "Tasks took"},
	// The two changes Mergepace already makes, measured day by day.
	"routing.folders_first": {"Folders with nothing open first", nil, "Tasks took"},
	"routing.one_at_a_time": {"One pull request at a time", nil, "Tasks took"},
}

// lookAgain is the source of the one more comparison of a kept number
// (runner.SourceLookAgain).
const lookAgain = "look_again"

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// what names the change in a few words, from the trial alone: "Reviewers at
// once: 2 or 3", or "New text for builders".
func (r Row) what() (title string, ok bool) {
	if s, found := settings[r.Setting]; found {
		if r.Setting == "routing.one_at_a_time" {
			var p string
			if json.Unmarshal(r.New, &p) == nil && p != "" {
				return s.Title + " for " + p, true
			}
		}
		return s.Title, true
	}
	if r.Setting == "" && r.Role != "" {
		return "New text for " + r.Role + "s", true
	}
	return "A change", false
}

func intOf(v json.RawMessage) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(string(v)))
	return n, err == nil
}

// Words is the sentence for r at now. The numbers come from the saved row,
// never from a model; a code it doesn't know says only that the trial ended.
func Words(r Row, now time.Time) Line {
	l := Line{ID: r.ID, State: r.State}
	title, _ := r.what()
	old, okOld := intOf(r.Old)
	nv, okNew := intOf(r.New)
	set, known := settings[r.Setting]
	if known && set.Kept == nil {
		// A change Mergepace already makes: on or off, no numbers.
		okOld, okNew = false, false
	}
	switch r.State {
	case "trying":
		l.Stop = true
		l.Text = fmt.Sprintf("%s.", title)
		if known && okOld && okNew {
			l.Text = fmt.Sprintf("%s: %d or %d.", title, old, nv)
		}
		l.Text += " " + dayOf(r, now)
	case "watching":
		l.Stop = true
		l.Text = title + ". The trial days are over: watching merges for up to 7 more days before it is decided."
	case "kept":
		l.Undo = r.Undone.IsZero() && r.Source != lookAgain
		l.Text = keptText(set, known && okOld && okNew, old, nv, title)
		if r.Source == lookAgain {
			l.Text += " It still helped when looked at again."
		}
		l.Detail = numbers(r, set)
	case "undone":
		l.Text = undoneText(title, old, nv, known && okOld && okNew) + again(r.Undone, r.Finished)
	case "dropped":
		l.Text = title + ". " + droppedWhy(r.Why) + again(r.Finished, r.Undone)
		if r.Source == lookAgain && known && okOld && okNew {
			l.Text = fmt.Sprintf("%s: looked at again. %s %d is back instead of %d.", title, droppedWhy(r.Why), old, nv)
		}
		l.Detail = numbers(r, set)
	case "stopped":
		l.Text = title + ". " + stoppedWhy(r.Why.Code) + again(r.Finished, r.Undone)
	default:
		l.Text = title + "."
	}
	return l
}

func keptText(s setting, known bool, old, nv int, title string) string {
	if s.Title != "" && s.Kept == nil {
		return title + ": on, and kept."
	}
	if !known {
		if strings.HasPrefix(title, "New text for ") {
			return title + ": added, and kept."
		}
		return title + " changed and kept."
	}
	return s.Kept(nv, old) + "."
}

func undoneText(title string, old, nv int, known bool) string {
	if !known {
		return title + ": undone, the old value is back. "
	}
	return fmt.Sprintf("%s: undone, back to %d (it was %d). ", title, old, nv)
}

// textDays is how many days an instruction trial may take (the runner's
// TextFor).
const textDays = 60

// dayOf is "Day 5 of 14." for a trial that is trying now; an instruction
// trial counts its 60 days from its start, and says it ends sooner once it
// has enough tasks.
func dayOf(r Row, now time.Time) string {
	if r.Setting == "" && r.Role != "" {
		d := int(now.UTC().Sub(r.Started.UTC()) / (24 * time.Hour))
		if d >= textDays {
			return "Its 60 days are over: watching the last tasks for up to 7 more days before it is decided."
		}
		return fmt.Sprintf("Day %d of at most %d: it is decided once %d tasks with it and %d without are done.", max(d, 0)+1, textDays, MinTasks, MinTasks)
	}
	first := r.Ends.UTC().Add(-TrialDays * 24 * time.Hour)
	d := int(now.UTC().Sub(first) / (24 * time.Hour))
	switch {
	case now.UTC().Before(first):
		return "It starts on " + first.Format("2 January") + "."
	case d >= TrialDays:
		return "Last day."
	}
	return fmt.Sprintf("Day %d of %d.", d+1, TrialDays)
}

// again says when a change can be tried again: the 90 days from when it ended.
func again(ended, other time.Time) string {
	if ended.IsZero() {
		ended = other
	}
	if ended.IsZero() {
		return ""
	}
	return " Not tried again before " + ended.UTC().Add(NotAgainFor).Format("2 January") + "."
}

// numbers is the line with the two sides' numbers, or "" when there are none.
func numbers(r Row, s setting) string {
	w := r.Why
	if w.NewValue <= 0 && w.OldValue <= 0 {
		return ""
	}
	goal := s.Goal
	if goal == "" {
		goal = "The goal was"
	}
	if w.NewTasks > 0 || w.OldTasks > 0 {
		label := "Tasks given back"
		if r.Goal == "changes_asked" {
			label = "Tasks with changes asked"
		}
		return fmt.Sprintf("%s: %s of %d tasks with it, %s of %d without.", label, pct(w.NewValue), w.NewTasks, pct(w.OldValue), w.OldTasks)
	}
	return fmt.Sprintf("%s %s on the days it was on, %s on the others.", goal, span(w.NewValue), span(w.OldValue))
}

func pct(share float64) string { return strconv.Itoa(int(share*100+0.5)) + "%" }

// span is a number of seconds in whole minutes, or in hours from 2 hours.
func span(sec float64) string {
	m := int(sec/60 + 0.5)
	switch {
	case m >= 120:
		return fmt.Sprintf("%.1f h", sec/3600)
	case m == 1:
		return "1 min"
	}
	return strconv.Itoa(m) + " min"
}

// droppedWhy is why a change wasn't kept, with what is missing when the
// trial had too little work.
func droppedWhy(w Why) string {
	switch w.Code {
	case "not_enough_days":
		return fmt.Sprintf("Not enough work to tell: %d of %d pairs of days had work on both days. It needed %d more.", w.Pairs, TrialPairs, max(MinPairs-w.Pairs, 0))
	case "not_enough_tasks":
		return fmt.Sprintf("Not enough work to tell in %d days: %d tasks with it and %d without. It needed %d more with it and %d more without.", textDays, w.NewTasks, w.OldTasks, max(MinTasks-w.NewTasks, 0), max(MinTasks-w.OldTasks, 0))
	case "waiting_tasks":
		return fmt.Sprintf("Not enough work to tell: %d tasks with it and %d without. It needed %d more with it and %d more without.", w.NewTasks, w.OldTasks, max(MinTasks-w.NewTasks, 0), max(MinTasks-w.OldTasks, 0))
	case "not_better_enough":
		if w.NewTasks > 0 || w.OldTasks > 0 {
			return fmt.Sprintf("No clear difference after %d tasks.", w.NewTasks+w.OldTasks)
		}
		return "No clear difference: it wasn't 20% better."
	case "luck":
		return "It looked better, but that could be luck."
	case "broke_main":
		return "More merges broke main with it on."
	case "undone":
		return "More merges were undone with it on."
	case "asked_up":
		return "Reviews asked for more changes with it on."
	case "tokens_up":
		return "It used 20% or more tokens per merged pull request."
	}
	return "The numbers couldn't be read, so it was dropped."
}

// stoppedWhy is why a trial was stopped before it ended.
func stoppedWhy(code string) string {
	switch code {
	case CodeStoppedByPerson:
		return "Stopped by a person. The old value is in force."
	case "stopped_broke_main":
		return "Stopped: two merges made with it broke main."
	case "not_try":
		return "Stopped: Apply suggestions is no longer set to try changes."
	case "not_offered":
		return "Stopped: this server no longer offers trying changes."
	case "locked_above":
		return "Stopped: a setting above this repository now locks it."
	case "paused":
		return "Stopped: Mergepace was paused."
	case "setting_changed":
		return "Stopped: someone changed the setting themselves."
	case "role_refused":
		return "Stopped: only the text for builders is ever tried. Nothing was changed."
	case "text_changed":
		return "Stopped: someone changed the rules for agents themselves."
	case "out_of_range":
		return "Stopped: the allowed range no longer holds the new value."
	}
	return "Stopped. The old value is in force."
}

// Empty is the one sentence when there is nothing to show: try isn't picked,
// or nothing was learned yet. Both say what to do next.
func Empty(apply string) string {
	if apply != "try" {
		return "Mergepace isn't trying changes. To let it, pick \"Try changes and keep what helps\" under Rules › Apply suggestions."
	}
	return "Nothing learned yet. Mergepace starts a trial when a Report suggestion shows a change that would help."
}
