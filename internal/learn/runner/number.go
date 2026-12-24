package runner

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/stats"
)

// What a trial can change besides the numbers of config.TrialNumbers: the
// two changes Mergepace already makes itself that can be switched by day
// (learning design, "Numbers": turning on folders with nothing open first,
// and "One pull request at a time" for a file). A task handed out first
// can't be switched by day: it isn't tried, and says "not measured".
const (
	SettingFoldersFirst = stats.TargetFoldersFirst
	SettingOneAtATime   = stats.TargetOneAtATime
)

// The goals a trial is decided on.
const (
	// GoalReviewerWait is the average wait for the reviewer agent.
	GoalReviewerWait = "reviewer_wait"
	// GoalTaskTime is the time from a task's start to merged, per merged
	// pull request (the day's time in every part over its merges).
	GoalTaskTime = "task_time"
)

// Where a trial comes from: the Report's rule that named the problem, or
// the look again at a kept number.
const (
	SourceReviewerWait = "report:" + stats.SuggestReviewerWait
	SourceRoomForMore  = "report:" + stats.SuggestRoomForMore
	SourceFolderQueue  = "report:" + stats.SuggestFolderQueue
	SourceFileClash    = "report:" + stats.SuggestFileClash
	// SourceLookAgain is the one more comparison of a kept number, 30 days
	// after it was kept: its new side is the kept value, in force, and its
	// old side the value before it.
	SourceLookAgain = "look_again"
)

// Target is one thing a trial changes: a number, or one of the two
// changes Mergepace already makes (Path: the file of "One pull request at a
// time").
type Target struct {
	Setting string
	Path    string
}

// Problem is a problem the Report names that a trial may help: what to
// change, the rule that named it and the time it involved (the problem
// with the most waiting goes first).
type Problem struct {
	Target
	Source string
	Waited time.Duration
}

// spec is what the runner knows about each number.
type spec struct {
	goal string
	// up is true when the trial tries one more, false when one fewer.
	up bool
	// lo and hi are the setting's own limits.
	lo, hi int
}

var specs = map[string]spec{
	config.TrialReviewParallel:   {goal: GoalReviewerWait, up: true, lo: 1, hi: config.MaxTrialReviewParallel},
	config.TrialAgents:           {goal: GoalTaskTime, up: true, lo: 1, hi: config.MaxTrialAgents},
	config.TrialMaxOpenPerFolder: {goal: GoalTaskTime, up: false, lo: config.MinMaxOpenPerFolder, hi: config.MaxMaxOpenPerFolder},
}

// IsNumber reports whether setting is one of the numbers a trial changes.
func IsNumber(setting string) bool { _, ok := specs[setting]; return ok }

// isAuto reports whether setting is one of the two changes Mergepace
// already makes that a trial measures.
func isAuto(setting string) bool {
	return setting == SettingFoldersFirst || setting == SettingOneAtATime
}

// goalOf is the goal a trial of setting is decided on.
func goalOf(setting string) string {
	if sp, ok := specs[setting]; ok {
		return sp.goal
	}
	return GoalTaskTime
}

// NewValue is the value a trial of number tries from saved: one more (one
// fewer for the most open pull requests per folder), moved inside the
// range, within the design's "half to double the value in force" (1 to 4
// per folder, which the range already holds) and the setting's own limits.
// ok is false when there is no such value (no usable range, an unknown
// number, or saved isn't a whole number from the setting's least).
func NewValue(number string, saved int, rg config.TrialRange, rangeOK bool) (int, bool) {
	sp, known := specs[number]
	if !known || !rangeOK || saved < max(sp.lo, 1) {
		return 0, false
	}
	var v int
	if sp.up {
		v = max(saved+1, rg.Fewest)
		if v > rg.Most || v > 2*saved || v > sp.hi {
			return 0, false
		}
		return v, true
	}
	v = min(saved-1, rg.Most)
	if v < rg.Fewest || v < sp.lo || (number != config.TrialMaxOpenPerFolder && 2*v < saved) {
		return 0, false
	}
	return v, true
}

// inLimits reports whether v may be used for number.
func inLimits(number string, v int) bool {
	sp, ok := specs[number]
	return ok && v >= sp.lo && v <= sp.hi
}

// ChangeKey names the change of tg from old to nv, so the same change isn't
// tried again for NotAgainFor.
func ChangeKey(tg Target, old, nv int) string {
	if tg.Setting == SettingOneAtATime {
		return tg.Setting + ":" + strings.ToLower(tg.Path)
	}
	if isAuto(tg.Setting) {
		return tg.Setting + ":on"
	}
	return fmt.Sprintf("%s:%d->%d", tg.Setting, old, nv)
}

// againKey is the change key of the look again at kept.
func againKey(kept learn.Trial) string { return "again:" + kept.ChangeKey }

// raw is v as a saved value.
func raw(v int) json.RawMessage { return json.RawMessage(strconv.Itoa(v)) }

// targetOf is what t changes.
func targetOf(t learn.Trial) Target {
	tg := Target{Setting: t.Setting}
	if t.Setting == SettingOneAtATime {
		var p string
		if json.Unmarshal(t.New, &p) == nil {
			tg.Path = p
		}
	}
	return tg
}

// lookAgain reports whether t is the look again at a kept number.
func lookAgain(t learn.Trial) bool { return t.Source == SourceLookAgain }

// KeptBecause is why a kept value was saved, in words, for the setting's
// history.
func KeptBecause(t learn.Trial, why learn.Why) string {
	old, _ := intOf(t.Old)
	nv, _ := intOf(t.New)
	switch t.Setting {
	case config.TrialReviewParallel:
		return fmt.Sprintf("kept after a trial: %d reviewers at once instead of %d. Reviews waited %s on the days it was on, %s on the others.",
			nv, old, minutes(why.NewValue), minutes(why.OldValue))
	case config.TrialAgents:
		return fmt.Sprintf("kept after a trial: at most %d agents at once instead of %d. Tasks took %s on the days it was on, %s on the others.",
			nv, old, minutes(why.NewValue), minutes(why.OldValue))
	case config.TrialMaxOpenPerFolder:
		return fmt.Sprintf("kept after a trial: at most %d open pull requests per folder instead of %d. Tasks took %s on the days it was on, %s on the others.",
			nv, old, minutes(why.NewValue), minutes(why.OldValue))
	}
	return fmt.Sprintf("kept after a trial. Tasks took %s on the days it was on, %s on the others.", minutes(why.NewValue), minutes(why.OldValue))
}

// PutBackBecause is why a kept number was put back after its look again,
// in words, for the setting's history.
func PutBackBecause(t learn.Trial) string {
	old, _ := intOf(t.Old)
	nv, _ := intOf(t.New)
	return fmt.Sprintf("put back after a second trial: %d no longer clearly helped over %d, so %d is back.", nv, old, old)
}

// minutes is a time in seconds as whole minutes, or hours and minutes
// from an hour.
func minutes(sec float64) string {
	m := int(sec/60 + 0.5)
	switch {
	case m == 1:
		return "1 min"
	case m >= 60:
		return stats.Duration(time.Duration(m) * time.Minute)
	}
	return strconv.Itoa(m) + " min"
}
