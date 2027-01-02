// Package newdefaults is the list of settings that became on by default
// (defaults design, docs/design/defaults/README.md, #1915) and what a
// repository was told about them: the one notice in Needs you that says
// what is on now, 24 hours before the first write there, with a Turn off
// for each and one Keep them on.
//
// It holds no state: the saved answers (Told) come from the store, and
// every function here works them out from those and the time.
package newdefaults

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// The settings that became on by default. Each later build task of the
// design adds its own here and to List.
const (
	// BranchUpdates is branch_updates: Mergepace merges main into an
	// agent's pull request when only main moved (#1916).
	BranchUpdates = "branch_updates"
	// HandoffOpen is handoff.open_pull_request: Mergepace opens the pull
	// request for a branch a builder handed over when it couldn't (#1917).
	HandoffOpen = "handoff.open_pull_request"
	// Reruns is the three re-runs, ci.rerun_failed_on_main,
	// ci.rerun_stopped_on_pulls and ci.rerun_reported_flaky_on_pulls:
	// Mergepace runs failed or stopped tests once more (#1918). They are
	// one line with one Turn off on the notice (design, section 3), so
	// they are told and answered together under this one name.
	Reruns = "ci.reruns"
)

// Wait is how long a notice starts nothing for, counted from when it was
// saved (design, section 3: "It starts nothing for 24 hours").
const Wait = 24 * time.Hour

// Shown is how long a notice nobody answered stays in Needs you.
const Shown = 14 * 24 * time.Hour

// Def is one setting that became on by default.
type Def struct {
	// Key is the setting's key, as the panels and the settings file name
	// it.
	Key string
	// Line is what the notice and the list of changes call it, in plain
	// words.
	Line string
	// Panel is where it is turned off later: the panel's id on its page,
	// under the repository ("/merging?open=conflict").
	Panel string
	// Changes is what the repository's list of changes ("What changed
	// here") calls it, when that isn't Line.
	Changes string
}

// changeName is what the list of changes calls d.
func (d Def) changeName() string {
	if d.Changes != "" {
		return d.Changes
	}
	return d.Line
}

// List is every setting that became on by default, in the notice's order.
func List() []Def {
	return []Def{
		{Key: BranchUpdates, Line: "Bring a pull request up to date with main", Panel: "/merging?open=conflict"},
		{Key: HandoffOpen, Line: "Open the pull request when an agent can't", Panel: "/merging?open=cantopen",
			Changes: "Open an agent's pull request for it"},
		{Key: Reruns, Line: "Run failed or stopped tests once more", Panel: "/merging?open=flaky"},
	}
}

// Lookup is the Def of key.
func Lookup(key string) (Def, bool) {
	return first(List(), func(d Def) bool { return d.Key == key })
}

// first is the first of list that is ok.
func first[T any](list []T, ok func(T) bool) (T, bool) {
	for _, x := range list {
		if ok(x) {
			return x, true
		}
	}
	var none T
	return none, false
}

// Answers a person gave on the notice. "" is none yet.
const (
	AnswerKept = "kept" // Keep them on: it starts at once
	AnswerOff  = "off"  // Turn off: it never starts (the setting is saved off too)
)

// Told is what one repository was told about one setting: when the notice
// line was saved, and the answer, if any.
type Told struct {
	Setting string
	At      time.Time
	Answer  string
	// AnsweredAt is when the answer was given; zero without one.
	AnsweredAt time.Time
}

// StartsAt is when the setting starts doing anything on its own.
func (t Told) StartsAt() time.Time { return t.At.Add(Wait) }

// Ready reports whether the setting, on by default in a repository, may
// act at now: it was told (ok), nobody turned it off on the notice, and
// either Keep them on was pressed or Wait has passed. An answer Mergepace
// doesn't know counts as off (fail closed).
func Ready(t Told, ok bool, now time.Time) bool {
	if !ok || t.At.IsZero() {
		return false
	}
	switch t.Answer {
	case AnswerKept:
		return true
	case "":
		return !now.Before(t.StartsAt())
	}
	return false
}

// Find is told's entry for setting.
func Find(told []Told, setting string) (Told, bool) {
	return first(told, func(t Told) bool { return t.Setting == setting })
}

// Open is what the notice lists at now: each told setting of List nobody
// answered, told less than Shown ago, in List's order. None: no notice.
func Open(told []Told, now time.Time) []Told {
	var out []Told
	for _, d := range List() {
		t, ok := Find(told, d.Key)
		if ok && t.Answer == "" && now.Sub(t.At) < Shown {
			out = append(out, t)
		}
	}
	return out
}

// Notice is the words of the notice for repo listing open (Open), each
// line the setting's Line. It is empty without lines.
type Notice struct {
	Title string
	// Lead comes before the start time; Rest after it.
	Lead, Rest string
	// Starts is the earliest start among the lines still waiting; zero when
	// all have started.
	Starts time.Time
	Lines  []Def
	Keep   string
}

// NoticeFor is the notice for repo at now.
func NoticeFor(repo string, open []Told, now time.Time) Notice {
	if len(open) == 0 {
		return Notice{}
	}
	n := Notice{Keep: "Keep them on"}
	for _, t := range open {
		d, _ := Lookup(t.Setting)
		n.Lines = append(n.Lines, d)
		if s := t.StartsAt(); s.After(now) && (n.Starts.IsZero() || s.Before(n.Starts)) {
			n.Starts = s
		}
	}
	one := len(n.Lines) == 1
	n.Title = fmt.Sprintf("Mergepace now does %s more %s by itself in %s", countWord(len(n.Lines)), plural(one, "thing", "things"), repo)
	n.Keep = plural(one, "Keep it on", "Keep them on")
	save := plural(one, "It saves your agents' work and tokens. Turn it off if you don't want it.",
		"They save your agents' work and tokens. Turn off any you don't want.")
	if n.Starts.IsZero() {
		n.Rest = plural(one, "It has started. ", "They have started. ") + save
	} else {
		n.Lead, n.Rest = plural(one, "It starts ", "They start "), ". "+save
	}
	return n
}

// countWord is n in words up to ten, as the notice's title says it.
func countWord(n int) string {
	words := []string{"no", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten"}
	if n >= 0 && n < len(words) {
		return words[n]
	}
	return fmt.Sprint(n)
}

func plural(one bool, single, many string) string {
	if one {
		return single
	}
	return many
}

// TurnedOffIn reports whether the newest entry for d in a repository's
// list of changes (change lines, newest first, as "What changed here"
// keeps them: "Name: was → now; Other: …") turned it off. An entry that
// doesn't name d says nothing about it. This is how an "off" that was saved
// as nothing, before "off" was always saved, is still told from "never
// chosen" (design, section 2).
func TurnedOffIn(lines []string, d Def) bool {
	for _, line := range lines {
		for _, part := range strings.Split(line, "; ") {
			rest, ok := strings.CutPrefix(strings.TrimSpace(part), d.changeName()+": ")
			if !ok {
				continue
			}
			_, now, ok := strings.Cut(rest, "→")
			if !ok {
				continue
			}
			return strings.TrimSpace(now) != "on"
		}
	}
	return false
}

// Store keeps what each repository was told (store.DB's methods of the
// same names).
type Store interface {
	NewDefaultsTold(ctx context.Context, repo string) ([]Told, error)
	TellNewDefault(ctx context.Context, repo, setting string, at time.Time) (Told, error)
	AnswerNewDefaults(ctx context.Context, repo string, settings []string, answer string, at time.Time) (int, error)
}

// Gate reports whether setting, on in repo only because nobody set it,
// may act at now. The first time it is asked for a repository it saves the
// notice line, so the Wait counts from then, and answers no. Where the
// repository's list of changes (changes, newest first) shows that a person
// turned it off last, the line is saved answered off and it never acts.
// What can't be read or saved answers no, with the error (fail closed);
// told reports that the line was saved just now.
func Gate(ctx context.Context, db Store, repo, setting string, now time.Time, changes func() []string) (ready, told bool, err error) {
	d, ok := Lookup(setting)
	if !ok || db == nil {
		return false, false, nil
	}
	saved, err := db.NewDefaultsTold(ctx, repo)
	if err != nil {
		return false, false, err
	}
	if t, ok := Find(saved, setting); ok {
		return Ready(t, true, now), false, nil
	}
	offBefore := changes != nil && TurnedOffIn(changes(), d)
	if _, err := db.TellNewDefault(ctx, repo, setting, now); err != nil {
		return false, false, err
	}
	if offBefore {
		_, err = db.AnswerNewDefaults(ctx, repo, []string{setting}, AnswerOff, now)
		return false, false, err
	}
	return false, true, nil
}

// ToldOn reports, reading only what is saved, whether repo was told about
// setting and nobody answered it off: it acts, or will once Wait passes.
// Unlike Coming, nothing told yet is no, for a setting that is told only
// once the code host allows it (Reruns). What can't be read is no.
func ToldOn(ctx context.Context, db Store, repo, setting string) bool {
	if db == nil {
		return false
	}
	saved, err := db.NewDefaultsTold(ctx, repo)
	if err != nil {
		return false
	}
	t, ok := Find(saved, setting)
	return ok && !t.At.IsZero() && (t.Answer == "" || t.Answer == AnswerKept)
}

// Coming reports, reading only what is saved, whether setting, on in repo
// only by default, will act: with nothing told yet, its first try tells
// the repository and it acts after Wait; not once the notice was answered
// off, nor while what was told can't be read or is kept nowhere.
func Coming(ctx context.Context, db Store, repo, setting string) bool {
	if db == nil {
		return false
	}
	saved, err := db.NewDefaultsTold(ctx, repo)
	if err != nil {
		return false
	}
	t, ok := Find(saved, setting)
	return !ok || t.Answer == "" || t.Answer == AnswerKept
}
