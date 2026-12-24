package ui

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// Junction is Today's Right now (docs/design/app, "Screens › Today",
// "Motion", "Accessibility"): a lane per working agent or open pull
// request, a chip on each with its work in words, coloured by its state
// (waiting and stopped chips also carry a shape), every lane running into
// main, and the newest merge on main. It is the live form of the junction
// part (templates/parts.html "mp-junction"), drawn in SVG units with no
// inline style. At most JunctionShown lanes are drawn: the six most recent,
// in the order given; More says how many more there are.
type Junction struct {
	Lanes []JunctionLane
	// Merged is the newest merged pull request's number, 0 for none.
	Merged int
	// Waiting is how many tasks wait for a folder, UpNext how many more
	// are ready: neither has a lane, so the "Not shown" line says them.
	Waiting, UpNext int
}

// JunctionLane is one agent at work or one open pull request.
type JunctionLane struct {
	// Name is the lane's name ("builder-1", "Pull request #168"), Text its
	// chip's words ("tests running"), State its state (StateNow moving,
	// StateHold waiting, StateStop needs a person, StateNext not started).
	Name, Text, State string
	// Pull: the lane is a pull request, not an agent.
	Pull bool
}

// JunctionLaneAt is a lane placed on the picture.
type JunctionLaneAt struct {
	JunctionLane
	// Y is the lane's line; LabelY its name's baseline; the chip's box is
	// ChipX, ChipY, ChipW (JunctionChipH high); its words start at TextX,
	// TextY; its shape (Mark: "circle", "square", "ring" or none) sits at
	// MarkX, MarkY.
	Y, LabelY, ChipX, ChipY, ChipW, TextX, TextY, MarkX, MarkY int
	Mark                                                       string
	// Path is the lane's line, from the left into main.
	Path string
}

// Junction picture sizes, in SVG units (the mockup's: 1140 wide, 70 a lane).
const (
	JunctionShown   = 6
	JunctionWidth   = 1140
	JunctionChipH   = 28
	JunctionLaneEnd = 620 // where a lane starts to bend into main
	JunctionJoin    = 860 // where the lanes meet main
	JunctionMainEnd = 1120
	junctionNames   = 48
)

// junctionLayout is one size of the picture: the desktop's (the mockup
// Main.dc.html) or the phone's (TodayPhone.dc.html, no lane names).
type junctionLayout struct {
	width, top, gap, laneEnd, join, mainEnd, char, chars, nowX, holdX, stopX, start int
	names                                                                           bool
}

var (
	junctionDesk  = junctionLayout{width: JunctionWidth, top: 50, gap: 70, laneEnd: JunctionLaneEnd, join: JunctionJoin, mainEnd: JunctionMainEnd, char: 8, chars: 30, nowX: 380, holdX: 300, stopX: 160, start: 20, names: true}
	junctionPhone = junctionLayout{width: 340, top: 25, gap: 40, laneEnd: 220, join: 290, mainEnd: 335, char: 8, chars: 20, nowX: 60, holdX: 40, stopX: 20, start: 10}
)

// Shown is the lanes drawn, at most JunctionShown, placed one under the
// other. Moving chips sit furthest along, waiting ones before them and
// stopped ones nearest the start, so the picture reads left to right.
func (j Junction) Shown() []JunctionLaneAt { return j.shown(junctionDesk) }

// Phone is the lanes as the phone draws them: smaller, no lane names, a
// pull request's number on its chip.
func (j Junction) Phone() []JunctionLaneAt { return j.shown(junctionPhone) }

func (j Junction) shown(g junctionLayout) []JunctionLaneAt {
	n := min(len(j.Lanes), JunctionShown)
	out := make([]JunctionLaneAt, 0, n)
	mainY := j.mainY(g)
	for i, l := range j.Lanes[:n] {
		y := g.top + i*g.gap
		a := JunctionLaneAt{JunctionLane: l, Y: y, LabelY: y - 24, ChipY: y - JunctionChipH/2, TextY: y + 5, MarkY: y}
		a.Name = cut(l.Name, junctionNames)
		text := l.Text
		if !g.names && l.Pull {
			if _, num, ok := strings.Cut(l.Name, "#"); ok {
				text = "#" + num + " " + text
			}
		}
		a.Text = cut(text, g.chars)
		switch l.State {
		case StateHold:
			a.Mark = "circle"
		case StateStop:
			a.Mark = "square"
		case StateNext:
			a.Mark = "ring"
		}
		pad := 16
		if a.Mark != "" {
			pad = 34
		}
		a.ChipW = pad + utf8.RuneCountInString(a.Text)*g.char + 16
		switch l.State {
		case StateNow, StateDone:
			a.ChipX = g.nowX
		case StateHold:
			a.ChipX = g.holdX + 20*(i%2)
		default:
			a.ChipX = g.stopX
		}
		if a.ChipX+a.ChipW > g.laneEnd {
			a.ChipX = max(g.laneEnd-a.ChipW, 0)
		}
		a.MarkX = a.ChipX + 18
		a.TextX = a.ChipX + pad
		mid := (g.laneEnd + g.join) / 2
		a.Path = "M" + itoa(g.start) + " " + itoa(y) + " H" + itoa(g.laneEnd) + " C" + itoa(mid+(g.join-g.laneEnd)/12) + " " + itoa(y) + " " + itoa(mid) + " " + itoa(mainY) + " " + itoa(g.join) + " " + itoa(mainY)
		out = append(out, a)
	}
	return out
}

// More is how many lanes aren't drawn.
func (j Junction) More() int { return max(len(j.Lanes)-JunctionShown, 0) }

// MainY is main's line: halfway between the first and the last lane.
func (j Junction) MainY() int { return j.mainY(junctionDesk) }

// PhoneMainY is main's line on the phone.
func (j Junction) PhoneMainY() int { return j.mainY(junctionPhone) }

func (j Junction) mainY(g junctionLayout) int {
	n := max(min(len(j.Lanes), JunctionShown), 1)
	return g.top + (n-1)*g.gap/2
}

// Height is the picture's drawing height.
func (j Junction) Height() int { return j.height(junctionDesk) }

// PhoneHeight is the phone picture's drawing height.
func (j Junction) PhoneHeight() int { return j.height(junctionPhone) }

func (j Junction) height(g junctionLayout) int {
	n := max(min(len(j.Lanes), JunctionShown), 1)
	return g.top + (n-1)*g.gap + g.top
}

// MainPath is main's line, from where the lanes meet to the right edge.
func (j Junction) MainPath() string {
	return "M" + itoa(JunctionJoin) + " " + itoa(j.MainY()) + " H" + itoa(JunctionMainEnd)
}

// PhoneMainPath is main's line on the phone.
func (j Junction) PhoneMainPath() string {
	return "M" + itoa(junctionPhone.join) + " " + itoa(j.PhoneMainY()) + " H" + itoa(junctionPhone.mainEnd)
}

// PhoneWidth is the phone picture's drawing width.
func (Junction) PhoneWidth() int { return junctionPhone.width }

// MergedText is the newest merge's chip on main ("#172 merged"), "" for none.
func (j Junction) MergedText() string {
	if j.Merged <= 0 {
		return ""
	}
	return "#" + itoa(j.Merged) + " merged"
}

// MergedW is the merge chip's width.
func (j Junction) MergedW() int { return 32 + utf8.RuneCountInString(j.MergedText())*junctionDesk.char }

// Label is the picture's aria-label: what each drawn lane shows, how many
// more there are, and the newest merge.
func (j Junction) Label() string {
	if len(j.Lanes) == 0 {
		if j.Merged > 0 {
			return "Live view: nothing is moving right now. " + j.MergedText() + " most recently."
		}
		return "Live view: nothing is moving right now."
	}
	var parts []string
	for _, l := range j.Shown() {
		parts = append(parts, l.Name+", "+l.Text)
	}
	s := "Live view: " + strings.Join(parts, "; ")
	if m := j.More(); m > 0 {
		s += "; and " + itoa(m) + " more"
	}
	s += "."
	if j.Merged > 0 {
		s += " " + j.MergedText() + " most recently."
	}
	return s
}

// Said is the short summary read out politely when the junction changes:
// counts, not every lane.
func (j Junction) Said() string {
	var agents, pulls, stopped int
	for _, l := range j.Lanes {
		if l.Pull {
			pulls++
		} else {
			agents++
		}
		if l.State == StateStop {
			stopped++
		}
	}
	if agents+pulls == 0 {
		return "Right now: nothing is moving."
	}
	var parts []string
	if agents > 0 {
		parts = append(parts, count(agents, "agent", "agents")+" working")
	}
	if pulls > 0 {
		parts = append(parts, count(pulls, "pull request", "pull requests")+" open")
	}
	if stopped > 0 {
		parts = append(parts, itoa(stopped)+" need"+map[bool]string{true: "s", false: ""}[stopped == 1]+" you")
	}
	return "Right now: " + strings.Join(parts, ", ") + "."
}

// NotShown is the line under the picture for what has no lane: lanes past
// the six, tasks that wait (for a folder, another task or a person: Work
// says which) and the rest up next; "" for none.
func (j Junction) NotShown() string {
	var parts []string
	if m := j.More(); m > 0 {
		parts = append(parts, itoa(m)+" more agents or pull requests")
	}
	if j.Waiting > 0 {
		parts = append(parts, count(j.Waiting, "task", "tasks")+" waiting")
	}
	if j.UpNext > 0 {
		parts = append(parts, itoa(j.UpNext)+" more up next")
	}
	if len(parts) == 0 {
		return ""
	}
	return "Not shown: " + strings.Join(parts, " · ")
}

// cut shortens s to n characters, ending in "…" when it was longer.
func cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return itoa(n) + " " + many
}

func itoa(n int) string { return strconv.Itoa(n) }

// JunctionWidthOf is the picture's drawing width (for the template).
func (Junction) JunctionWidthOf() int { return JunctionWidth }

// MainLabelY is the baseline of the word "main", above main's line.
func (j Junction) MainLabelY() int { return j.MainY() - 16 }

// MergedChipY and MergedTextY place the merge chip on main.
func (j Junction) MergedChipY() int { return j.MainY() - JunctionChipH/2 }

// MergedTextY is the merge chip's text baseline.
func (j Junction) MergedTextY() int { return j.MainY() + 5 }

// MarkSquareX and MarkSquareY place a stopped chip's square on its mark.
func (l JunctionLaneAt) MarkSquareX() int { return l.MarkX - 5 }

// MarkSquareY is the square's top.
func (l JunctionLaneAt) MarkSquareY() int { return l.MarkY - 5 }
