package ui

import (
	"html/template"
	"math"
	"strconv"
	"strings"
	"time"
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
	When  string    // "Mon 09:12", "took 26 min"; may be empty
	At    time.Time // draws When in the reader's own time zone; zero: When as it is
	State string
	// Here marks the step the task is at, whatever its state: one that waits
	// in Up next too.
	Here bool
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
	// At draws When in the reader's own time zone; zero: When as it is.
	At    time.Time
	State string
}

// Timeline is what happened to one task, oldest first.
type Timeline struct {
	Events []Event
	// Earlier are the steps before Events, folded above them.
	Earlier []Event
}

// Fold keeps the newest n events open and folds the ones before them. One
// event is never folded alone.
func (t Timeline) Fold(n int) Timeline {
	if cut := len(t.Events) - n; cut > 1 {
		t.Earlier, t.Events = t.Events[:cut:cut], t.Events[cut:]
	}
	return t
}

// TaskCard is one task on the Work board: title, one plain note, and its
// state on the card's edge. Menu is what a person may do to it (Edit, Move
// up, Hand out again, Remove), behind the card's ⋯ button; none when empty.
type TaskCard struct {
	Title, Note, Href string
	State             string
	Menu              []*Action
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

// Bars is a small bar chart; Label says what it shows. Ref, when above
// zero, draws a dashed line across at that value (last week's daily
// average), named in the text by RefLabel.
type Bars struct {
	Label    string
	Items    []Bar
	Ref      float64
	RefLabel string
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
	top := b.top()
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

// top is the tallest of the bars and the reference line.
func (b Bars) top() float64 {
	top := math.Max(b.Ref, 0)
	for _, it := range b.Items {
		top = math.Max(top, it.Value)
	}
	return top
}

// RefY is where the reference line is drawn: the base line without one.
func (b Bars) RefY() float64 {
	top := b.top()
	if b.Ref <= 0 || top <= 0 {
		return BarsHeight
	}
	return BarsHeight - BarsHeight*b.Ref/top
}

// Width is the chart's drawing width.
func (b Bars) Width() int { return max(len(b.Items)*barSlot, barSlot) }

// PixelWidth is the drawn width at the chart's set height (160 px), so a
// short chart stays small rather than stretching across the page.
func (b Bars) PixelWidth() int { return b.Width() * 160 / 124 }

// Zero says there is nothing to draw: no bars, or all zero and no
// reference line.
func (b Bars) Zero() bool {
	if b.Ref > 0 && len(b.Items) > 0 {
		return false
	}
	for _, it := range b.Items {
		if it.Value > 0 {
			return false
		}
	}
	return true
}

// Text is the chart in words: "Merged per day: Mon 5, Tue 10".
func (b Bars) Text() string {
	t := valuesText(b.Label, b.Items, func(it Bar) (string, float64) { return it.Label, it.Value }, "")
	if b.Ref > 0 && b.RefLabel != "" {
		t += ". " + strings.ToUpper(b.RefLabel[:1]) + b.RefLabel[1:] + " " + num(b.Ref)
	}
	return t
}

// valuesText is a chart in words: "<label>: A 5, B 10", one label and value
// per item, each value followed by unit when there is one.
func valuesText[T any](label string, items []T, each func(T) (string, float64), unit string) string {
	if unit != "" {
		unit = " " + unit
	}
	parts := make([]string, 0, len(items))
	for _, it := range items {
		l, v := each(it)
		parts = append(parts, l+" "+num(v)+unit)
	}
	return label + ": " + strings.Join(parts, ", ")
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

// Empty says the sparkline has nothing to draw.
func (s Spark) Empty() bool { return len(s.Values) == 0 }

// Segment is one part of a stacked bar.
type Segment struct {
	Label string
	Value float64
	State string // its colour, by state; "" is the neutral one
}

// Stack is one bar split into parts: where a change spends its time. Unit
// ("min") follows each value in the legend and the text.
type Stack struct {
	Label string
	Unit  string
	Items []Segment
}

// SegmentRect is where one part of a stacked bar is drawn, as percents.
type SegmentRect struct {
	Label, X, Width, State string
}

// Segments places the parts left to right, each as wide as its share.
func (s Stack) Segments() []SegmentRect {
	total := 0.0
	for _, it := range s.Items {
		total += math.Max(it.Value, 0)
	}
	out := make([]SegmentRect, 0, len(s.Items))
	at := 0.0
	for _, it := range s.Items {
		w := 0.0
		if total > 0 {
			w = math.Max(it.Value, 0) / total
		}
		out = append(out, SegmentRect{Label: it.Label, X: pct(at), Width: pct(w), State: it.State})
		at += w
	}
	return out
}

// Text is the stacked bar in words.
func (s Stack) Text() string {
	return valuesText(s.Label, s.Items, func(it Segment) (string, float64) { return it.Label, it.Value }, s.Unit)
}

// StripRow is one row of a strip: one day, a cell per hour.
type StripRow struct {
	Label string
	Green []bool // a cell per hour: true when main was green
}

// Strip is day × hour cells: was main green.
type Strip struct {
	Label string
	Rows  []StripRow
}

// Strip drawing sizes, in SVG units.
const (
	StripCell   = 10
	StripRow0   = 0
	StripRowGap = 14
)

// StripRect is one cell of a strip.
type StripRect struct {
	X, Y   int
	Broken bool
}

// Rects places every cell: a row per day, a cell per hour.
func (s Strip) Rects() []StripRect {
	var out []StripRect
	for r, row := range s.Rows {
		for c, green := range row.Green {
			out = append(out, StripRect{X: c * StripCell, Y: StripRow0 + r*StripRowGap, Broken: !green})
		}
	}
	return out
}

// Width and Height are the strip's drawing size.
func (s Strip) Width() int {
	w := 0
	for _, r := range s.Rows {
		w = max(w, len(r.Green))
	}
	return max(w*StripCell, StripCell)
}

// Height is the strip's drawing height.
func (s Strip) Height() int { return max(len(s.Rows)*StripRowGap, StripRowGap) }

// Text is the strip in words: how many hours each day was broken.
func (s Strip) Text() string {
	parts := make([]string, 0, len(s.Rows))
	for _, r := range s.Rows {
		n := 0
		for _, green := range r.Green {
			if !green {
				n++
			}
		}
		parts = append(parts, r.Label+" broken "+strconv.Itoa(n)+" of "+strconv.Itoa(len(r.Green))+" hours")
	}
	return s.Label + ": " + strings.Join(parts, ", ")
}

// Section is a titled card for one question or one group on a page.
type Section struct {
	ID, Title, Line string
	Body            template.HTML
}

// Dialog asks one thing before an action: what happens, then Confirm or
// Cancel. Body, when set, holds the dialog's own fields under Text (a form
// that Confirm submits by its id, Action.Form).
type Dialog struct {
	ID, Title, Text string
	Body            template.HTML
	Confirm, Cancel *Action
}

// ID is the column's heading id: "col-" and its name in lower case, with
// anything other than letters and digits as "-".
func (c Column) ID() string {
	var b strings.Builder
	b.WriteString("col-")
	for _, r := range strings.ToLower(c.Name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

// Gate is one check a change passes on its way to main: Title, one short
// Line saying how, and Off when this choice skips it (drawn hollow, and
// said in words, so colour is never the only sign).
type Gate struct {
	Title, Line string
	Off         bool
}

// Gates is the picture of the gates each change passes, in order, ending
// at End ("main"). Label names the list for screen readers.
type Gates struct {
	Label string
	Items []Gate
	End   string
}

// Lanes is the lane picture beside "How many agents at once?": one lane per
// agent at once, up to LanesShown. Lanes past Calm show as waiting (amber):
// more agents start waiting on each other's folders. The number beside it
// says the same, so the picture is hidden from screen readers.
type Lanes struct {
	N    int // agents at once
	Calm int // lanes past this many are drawn as waiting
}

// Lane picture sizes, in SVG units.
const (
	LanesShown  = 6
	LanesHeight = 60
	LanesWidth  = LanesShown*laneSlot - laneGap
	laneWidth   = 22
	laneGap     = 6
	laneSlot    = laneWidth + laneGap
)

// Lane is one lane of the picture.
type Lane struct {
	X, Y, Width, Height int
	State               string
}

// Items places the lanes left to right, each taller than the one before,
// standing on the base line: in use (now, or hold past Calm) or not (next).
func (l Lanes) Items() []Lane {
	out := make([]Lane, 0, LanesShown)
	for i := 1; i <= LanesShown; i++ {
		h := 16 + 7*i
		s := StateNext
		switch {
		case i <= l.N && i > l.Calm:
			s = StateHold
		case i <= l.N:
			s = StateNow
		}
		out = append(out, Lane{X: (i - 1) * laneSlot, Y: LanesHeight - h, Width: laneWidth, Height: h, State: s})
	}
	return out
}

// Width and Height are the picture's drawing size.
func (Lanes) Width() int { return LanesWidth }

// Height is the picture's drawing height.
func (Lanes) Height() int { return LanesHeight }

// PickRow is one thing to tick in a list (template "pick-rows"): Value is what
// the box named "pick" sends.
type PickRow struct {
	Value, Title, Line string
	On                 bool
	// Have says why it needs no tick ("Added", "On already"): no box.
	Have string
	// WhenName is the field that asks when agents use it, for a skill.
	WhenName, When string
}
