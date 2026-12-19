package ui

import (
	"math"
	"strconv"
	"strings"
)

// Parts the app design adds (docs/design/app/README.md, "Shared parts"):
// step track, timeline, task card and board column, charts (bars,
// sparkline, range bar) and the page head. Templates in
// templates/parts.html; styles in static/app.css under "Parts". Every
// chart is an SVG drawn from these numbers, with a text equivalent, and no
// inline style: sizes are SVG attributes.

// States a step, card or event can be in. They pick the signal colour, and
// each also has a shape or word, so colour is never the only sign.
const (
	StateDone = "done" // green, a tick
	StateNow  = "now"  // green ring: moving now
	StateHold = "hold" // amber: waiting on tests or a review
	StateStop = "stop" // red square with "!": needs a person
	StateNext = "next" // hollow: not started
)

// Step is one stop on a step track.
type Step struct {
	Label string
	When  string // "Mon 09:12", "took 26 min"; may be empty
	State string
}

// StepTrack is a task's way to main, one step after another.
type StepTrack struct {
	Label string // what it shows, for screen readers
	Steps []Step
}

// NewStepTrack marks the steps before current done, current now (or stop
// when stopped) and the rest next. A current past the end marks all done.
func NewStepTrack(labels []string, current int, stopped bool) StepTrack {
	t := StepTrack{}
	for i, l := range labels {
		s := Step{Label: l, State: StateNext}
		switch {
		case i < current:
			s.State = StateDone
		case i == current && stopped:
			s.State = StateStop
		case i == current:
			s.State = StateNow
		}
		t.Steps = append(t.Steps, s)
	}
	return t
}

// Event is one line of a timeline: when, what, and why in plain words.
type Event struct {
	When, What, Why string
	State           string
}

// Timeline is what happened to one task, oldest first.
type Timeline struct {
	Events []Event
}

// TaskCard is one task on the Work board: title, one plain note, and its
// state on the card's edge.
type TaskCard struct {
	Title, Note, Href string
	State             string
}

// Column is one column of the Work board.
type Column struct {
	Name  string
	Count int
	Help  string
	Cards []TaskCard
	More  *Action // "19 more", "See this week"
}

// Bar is one bar of a bar chart.
type Bar struct {
	Label string
	Value float64
	Muted bool // today, or a partial period
}

// Bars is a small bar chart; Label says what it shows.
type Bars struct {
	Label string
	Items []Bar
}

// BarsHeight is the drawing height of a bar chart, in SVG units.
const BarsHeight = 100

// BarRect is where one bar is drawn.
type BarRect struct {
	Label  string
	X, Y   float64
	Width  float64
	Height float64
	LabelX float64 // the middle of the bar, for its label under it
	Muted  bool
}

// barSlot is the width each bar takes, with its gap.
const barSlot = 40

// Rects places the bars: each as tall as its value is of the tallest,
// standing on the base line. All zero draws nothing.
func (b Bars) Rects() []BarRect {
	top := 0.0
	for _, it := range b.Items {
		top = math.Max(top, it.Value)
	}
	out := make([]BarRect, 0, len(b.Items))
	for i, it := range b.Items {
		h := 0.0
		if top > 0 && it.Value > 0 {
			h = BarsHeight * it.Value / top
		}
		out = append(out, BarRect{Label: it.Label, X: float64(i*barSlot) + 4, Y: BarsHeight - h, Width: barSlot - 8, Height: h, LabelX: float64(i*barSlot) + barSlot/2, Muted: it.Muted})
	}
	return out
}

// Width is the chart's drawing width.
func (b Bars) Width() int { return max(len(b.Items)*barSlot, barSlot) }

// PixelWidth is the drawn width at the chart's set height (160 px), so a
// short chart stays small rather than stretching across the page.
func (b Bars) PixelWidth() int { return b.Width() * 160 / 124 }

// Zero says there is nothing to draw: no bars, or all zero.
func (b Bars) Zero() bool {
	for _, it := range b.Items {
		if it.Value > 0 {
			return false
		}
	}
	return true
}

// Text is the chart in words: "Merged per day: Mon 5, Tue 10".
func (b Bars) Text() string {
	parts := make([]string, 0, len(b.Items))
	for _, it := range b.Items {
		parts = append(parts, it.Label+" "+num(it.Value))
	}
	return b.Label + ": " + strings.Join(parts, ", ")
}

// Spark is a small line of values over time, as on a repository card.
type Spark struct {
	Label  string
	Values []float64
}

// Spark drawing size, in SVG units.
const (
	SparkWidth  = 280
	SparkHeight = 40
)

// Points is the polyline's points: the lowest value on the bottom, the
// highest at the top. One value (or all equal) draws a flat line.
func (s Spark) Points() string {
	if len(s.Values) == 0 {
		return ""
	}
	if len(s.Values) == 1 {
		return "0," + num(SparkHeight/2) + " " + num(SparkWidth) + "," + num(SparkHeight/2)
	}
	lo, hi := s.Values[0], s.Values[0]
	for _, v := range s.Values {
		lo, hi = math.Min(lo, v), math.Max(hi, v)
	}
	pts := make([]string, 0, len(s.Values))
	for i, v := range s.Values {
		x := float64(SparkWidth) * float64(i) / float64(len(s.Values)-1)
		y := float64(SparkHeight) / 2
		if hi > lo {
			y = SparkHeight * (hi - v) / (hi - lo)
		}
		pts = append(pts, num(x)+","+num(y))
	}
	return strings.Join(pts, " ")
}

// RangeBar is a span on a scale: working hours on a day, a budget used.
type RangeBar struct {
	Label    string
	From, To float64
	Max      float64
	Text     string // "08:00 to 22:00", "3.1M of 5M"
}

func (r RangeBar) clamp(v float64) float64 { return math.Min(math.Max(v, 0), r.Max) }

// Left is where the span starts, as a percent of the scale.
func (r RangeBar) Left() string {
	if r.Max <= 0 {
		return "0%"
	}
	return pct(r.clamp(r.From) / r.Max)
}

// Width is how wide the span is, as a percent of the scale.
func (r RangeBar) Width() string {
	if r.Max <= 0 {
		return "0%"
	}
	return pct((r.clamp(r.To) - r.clamp(r.From)) / r.Max)
}

// StateWord is a state in words, for screen readers beside its colour.
func StateWord(state string) string {
	switch state {
	case StateDone:
		return "done"
	case StateNow:
		return "happening now"
	case StateHold:
		return "waiting"
	case StateStop:
		return "needs you"
	case StateNext:
		return "not started"
	}
	return ""
}

// PageHead opens every page: one h1, one help line, at most one filled
// button.
type PageHead struct {
	Title, Line string
	Action      *Action
}

func num(v float64) string { return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64) }

func pct(f float64) string {
	if f <= 0 {
		return "0%"
	}
	return strconv.FormatFloat(math.Round(f*10000)/100, 'f', -1, 64) + "%"
}
