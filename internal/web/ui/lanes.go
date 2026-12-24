package ui

import (
	"slices"
	"strconv"
	"strings"
	"time"
)

// DayLanes is the last-24-hours picture on the operator's Cases page
// (docs/design/operator, "Screens"; mockup Main.dc.html): one lane per
// source of cases, a mark on it for each case, left to right from the
// start of the window to now. The shape says the state, so colour is never
// the only sign: a square needs a person (StateStop), a diamond is being
// worked on (StateNow), a circle is closed (StateDone). The label says in
// words how many cases each source has. (ui.Lanes is the older "how many
// agents at once" picture, so this one has its own names.)
type DayLanes struct {
	From, To time.Time
	Lanes    []DayLane
}

// DayMark is one case: when it opened and its state.
type DayMark struct {
	At    time.Time
	State string
}

// DayLane is one source and its cases.
type DayLane struct {
	Name  string
	Marks []DayMark
}

// DayLaneAt is a lane placed on the picture.
type DayLaneAt struct {
	Name string
	// Y is the lane's line, LabelY its name's baseline.
	Y, LabelY int
	Marks     []DayMarkAt
	// Count is how many cases the lane has in the window, Shown how many
	// are drawn (at most DayLaneMax).
	Count, Shown int
}

// DayMarkAt is a mark placed on the picture: X in SVG units, Pct the same
// place as a percentage of the window (0 at its start, 100 at its end).
type DayMarkAt struct {
	X, Y int
	// SquareX and SquareY are a square's top left corner.
	SquareX, SquareY int
	Pct              float64
	State            string
	// Shape is "square", "diamond" or "circle".
	Shape string
	// Path draws a diamond.
	Path string
}

// Day picture sizes, in SVG units (the mockup's).
const (
	DayLaneMax   = 40
	DayLaneLeft  = 190
	DayLaneRight = 1060
	DayWidth     = 1070
	dayLaneGap   = 40
)

// NewDayLanes keeps the marks inside [from, to] (a mark outside is left
// out; one exactly at the start is at 0% and one at the end at 100%) and
// the first DayLaneMax of each lane, the newest.
func NewDayLanes(from, to time.Time, lanes []DayLane) DayLanes {
	return DayLanes{From: from, To: to, Lanes: lanes}
}

// Items places the lanes one under the other.
func (d DayLanes) Items() []DayLaneAt {
	out := make([]DayLaneAt, 0, len(d.Lanes))
	span := d.To.Sub(d.From)
	for i, l := range d.Lanes {
		y := 20 + i*dayLaneGap
		at := DayLaneAt{Name: l.Name, Y: y, LabelY: y + 5}
		var in []DayMark
		for _, m := range l.Marks {
			if span > 0 && (m.At.Before(d.From) || m.At.After(d.To)) {
				continue
			}
			if span <= 0 && !m.At.Equal(d.From) {
				continue
			}
			in = append(in, m)
		}
		at.Count = len(in)
		if len(in) > DayLaneMax { // the newest
			sortMarks(in)
			in = in[len(in)-DayLaneMax:]
		}
		at.Shown = len(in)
		for _, m := range in {
			pct := 0.0
			if span > 0 {
				pct = float64(m.At.Sub(d.From)) / float64(span) * 100
			}
			x := DayLaneLeft + int(pct/100*float64(DayLaneRight-DayLaneLeft)+0.5)
			p := DayMarkAt{X: x, Y: y, SquareX: x - 9, SquareY: y - 9, Pct: pct, State: m.State}
			switch m.State {
			case StateStop:
				p.Shape = "square"
			case StateNow:
				p.Shape = "diamond"
				p.Path = "M" + strconv.Itoa(x) + " " + strconv.Itoa(y-11) + " L" + strconv.Itoa(x+11) + " " + strconv.Itoa(y) + " L" + strconv.Itoa(x) + " " + strconv.Itoa(y+11) + " L" + strconv.Itoa(x-11) + " " + strconv.Itoa(y) + " Z"
			default:
				p.Shape = "circle"
			}
			at.Marks = append(at.Marks, p)
		}
		out = append(out, at)
	}
	return out
}

func sortMarks(m []DayMark) {
	slices.SortStableFunc(m, func(a, b DayMark) int { return a.At.Compare(b.At) })
}

// Height is the picture's drawing height: the lanes and the time line.
func (d DayLanes) Height() int { return 20 + len(d.Lanes)*dayLaneGap + 16 }

// AxisY is the baseline of the time line's words.
func (d DayLanes) AxisY() int { return d.Height() - 4 }

// Width is the picture's drawing width.
func (DayLanes) Width() int { return DayWidth }

// Right and Left are where the lines start and end.
func (DayLanes) Left() int  { return DayLaneLeft }
func (DayLanes) Right() int { return DayLaneRight }

// Label says in words how many cases each source has, for screen readers.
func (d DayLanes) Label() string {
	var parts []string
	for _, l := range d.Items() {
		s := l.Name + ": " + strconv.Itoa(l.Count)
		if l.Count > l.Shown {
			s += " (the newest " + strconv.Itoa(l.Shown) + " are drawn)"
		}
		parts = append(parts, s)
	}
	if len(parts) == 0 {
		return "No cases in the last 24 hours."
	}
	return "Cases opened in the last 24 hours. " + strings.Join(parts, ". ") + "."
}

// StartText, MiddleText and EndText word the time line.
func (d DayLanes) StartText() string { return "24 hours ago" }

// MiddleText is the time line's middle word.
func (d DayLanes) MiddleText() string { return "12 hours ago" }

// EndText is the time line's last word.
func (d DayLanes) EndText() string { return "Now" }
