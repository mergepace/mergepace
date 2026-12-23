package learn

import (
	"math"
)

// Verdict is what the arithmetic says about a trial.
type Verdict string

// The four answers.
const (
	Waiting Verdict = "waiting" // not enough days or tasks yet
	Kept    Verdict = "kept"
	Dropped Verdict = "dropped"
	Stopped Verdict = "stopped" // two merges on the new side broke main
)

// The limits, as the design sets them.
const (
	MinPairs   = 6    // pairs of days with work on both days
	MinTasks   = 230  // tasks on each side
	MinImprove = 0.20 // the goal is better by 20% or more
	MaxLuck    = 0.05 // less than a 5% chance with no real effect
	MaxExtra   = 2    // extra breaks or undone merges that drop a change
	MaxWorse   = 0.20 // asked or tokens up by 20% or more drop a change
	StopBreaks = 2    // merges on the new side that break main end a trial
)

// Why is the fixed answer's reason: a code and the numbers, never a sentence.
// Pages and messages turn the code into words.
type Why struct {
	Code        string  `json:"code"`
	Pairs       int     `json:"pairs,omitempty"`      // pairs with work on both days
	NewTasks    int     `json:"new_tasks,omitempty"`  // shares only
	OldTasks    int     `json:"old_tasks,omitempty"`  // shares only
	NewValue    float64 `json:"new_value"`            // mean (days) or share (shares), new side
	OldValue    float64 `json:"old_value"`            // the same on the old side
	ChangePct   float64 `json:"change_pct"`           // how much better the goal is, in percent
	P           float64 `json:"p"`                    // chance of this by luck
	TokensKnown bool    `json:"tokens_known"`         // false: tokens weren't compared
	NewBreaks   int     `json:"new_breaks,omitempty"` // merges that broke main, new side
	OldBreaks   int     `json:"old_breaks,omitempty"` // the same on the old side
	NewUndone   int     `json:"new_undone,omitempty"` // merges undone within 7 days, new side
	OldUndone   int     `json:"old_undone,omitempty"` // the same on the old side
}

// Day is one pair of days: the goal's value on the new day and on the old
// day, and whether each day had work.
type Day struct {
	New, Old       float64
	HasNew, HasOld bool
}

// Shares is a trial judged by two shares (hits out of tasks) a side. A hit is
// the bad thing the goal wants fewer of.
type Shares struct{ NewHits, NewTasks, OldHits, OldTasks int }

// Guards are the "nothing got worse" numbers, new side against old side.
type Guards struct {
	NewBreaks, OldBreaks int     // merges that broke main
	NewUndone, OldUndone int     // merges undone within 7 days
	NewAsked, OldAsked   float64 // changes asked per pull request
	NewTokens, OldTokens float64 // tokens per merged pull request
	TokensKnown          bool    // at least 70% of runs report tokens
}

func ok(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 }

// stopOrDrop applies the guards. A Stopped verdict beats everything else.
func (g Guards) check(w Why) (Verdict, Why, bool) {
	w.NewBreaks, w.OldBreaks, w.NewUndone, w.OldUndone = g.NewBreaks, g.OldBreaks, g.NewUndone, g.OldUndone
	w.TokensKnown = g.TokensKnown
	if g.NewBreaks >= StopBreaks {
		w.Code = "stopped_broke_main"
		return Stopped, w, true
	}
	if g.NewBreaks < 0 || g.OldBreaks < 0 || g.NewUndone < 0 || g.OldUndone < 0 ||
		!ok(g.NewAsked) || !ok(g.OldAsked) || (g.TokensKnown && (!ok(g.NewTokens) || !ok(g.OldTokens))) {
		w.Code = "bad_numbers"
		return Dropped, w, true
	}
	switch {
	case g.NewBreaks-g.OldBreaks >= MaxExtra:
		w.Code = "broke_main"
	case g.NewUndone-g.OldUndone >= MaxExtra:
		w.Code = "undone"
	case worse(g.NewAsked, g.OldAsked):
		w.Code = "asked_up"
	case g.TokensKnown && worse(g.NewTokens, g.OldTokens):
		w.Code = "tokens_up"
	default:
		return "", w, false
	}
	return Dropped, w, true
}

// worse is "up by 20% or more". From nothing to something counts as up.
func worse(n, o float64) bool {
	if o == 0 {
		return n > 0
	}
	return n >= o*(1+MaxWorse)
}

// improvement is how much better the goal is on the new side, as a fraction
// of the old value. Negative means worse. It needs a positive old value.
func improvement(n, o float64, lowerIsBetter bool) float64 {
	if lowerIsBetter {
		return (o - n) / o
	}
	return (n - o) / o
}
