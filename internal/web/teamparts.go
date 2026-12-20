package web

import (
	"cmp"
	"fmt"
	"html/template"
	"net/http"
	"slices"

	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Folds that start closed on the Team page fill when they are opened
// (#6055). The page carries a placeholder (the "lazyfold" template in
// layout.html); opening the fold asks teamFoldPart for the body, built
// from the same data and block the page would have used. A save or the
// address (?open=<id>) names a fold open, and then its body is in the
// page. To make another fold lazy, add its id here, put its body in a
// block of its own, and wrap it in "lazyfold" with lazyBody.
type teamFold struct {
	block string                                        // the block that is the fold's body, in the agents templates
	fill  func(s *Server, r *http.Request, d *pageData) // reads what the body shows
}

var teamFolds = map[string]teamFold{
	"paused-agents": {"pausedbody", (*Server).fillTeamRows},
	"older-agents":  {"olderbody", (*Server).fillTeamRows},
}

// fillTeamRows fills the agents' rows: what the Paused and Older folds show.
func (s *Server) fillTeamRows(r *http.Request, d *pageData) { s.agentsListData(r, d) }

// lazyBody is a fold's body when it is open, and nothing while it is
// closed, so a closed fold costs no rendering. page is the template page
// the block is in ("agents", "rules").
func (s *Server) lazyBody(page string, open bool, block string, data any) (template.HTML, error) {
	if !open {
		return "", nil
	}
	return s.partial(page, block, data)
}

// teamFoldPart is GET /r/{owner}/{name}/team/fold?part=<id>: the body of one
// closed fold, asked for when it is opened. Whoever may open the page may
// open it (pathRepo); without htmx it goes to the page with the fold open.
func (s *Server) teamFoldPart(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	id := r.URL.Query().Get("part")
	f, known := teamFolds[id]
	if !known {
		http.Error(w, "No such part of the Team page. Open it from the page.", http.StatusNotFound)
		return
	}
	if !isHX(r) {
		http.Redirect(w, r, teamPath(repo)+"?open="+id+"#"+id, http.StatusSeeOther)
		return
	}
	d := pageData{Repo: repo, Tab: tabAgents}
	f.fill(s, r, &d)
	s.renderHX(w, r, "agents", f.block, d)
}

// The Team page as the app design draws it (docs/design/app, "Screens ›
// Team"; mockup Team.dc.html; #194): the page head, the agents right now
// as cards, Add an agent's four pictured choices, How many at once with its
// lane picture, the working hours, the budget bar, People and the Advanced
// fold. Each is read from what the page already has (no new reads): the
// agents' rows, the waiting workers, the usage card and the budget block.

// teamCardsShown is how many agent cards the page shows; the rest are in
// the rows under "Each agent".
const teamCardsShown = 12

// teamCalmLanes is how many agents at once the lane picture draws as
// moving freely; past it, lanes are drawn waiting on folders.
const teamCalmLanes = 3

// TeamHead is the Team page's head: one h1 and its help line.
func (d pageData) TeamHead() ui.PageHead {
	return ui.PageHead{Title: "Team", Line: "Who works here, how many at once, when, and how much they may use."}
}

// AgentCards are "Your agents right now": the waiting workers first (one
// that must be updated says so), then each agent that isn't a launcher's
// row or older, with its state on the card's edge. At most teamCardsShown.
func (d pageData) AgentCards() []ui.TaskCard {
	var out []ui.TaskCard
	for _, w := range d.Workers {
		c := ui.TaskCard{Title: w.By + "'s " + w.Role + " worker", Note: "Waiting for work", State: ui.StateHold}
		switch {
		case w.Update && w.UpdateLine != "":
			c.Note, c.State = "Update this worker: it is too old for this server and gets no work. On its machine, run "+w.UpdateLine+", then start it again.", ui.StateStop
		case w.Update:
			c.Note, c.State = "Update this worker: it is too old for this server and gets no work. Install the newest mergepace on its machine, then start it again.", ui.StateStop
		case w.Agent != "":
			c.Note, c.State = w.Agent, ui.StateStop
		}
		out = append(out, c)
	}
	for _, r := range d.AgentRows {
		if r.IsLauncher || r.Older {
			continue
		}
		c := ui.TaskCard{Title: cmp.Or(r.Label, r.Name), Note: r.Status, State: agentCardState(r)}
		if r.Paused {
			c.Note, c.State = "Paused", ui.StateNext
		}
		out = append(out, c)
	}
	if len(out) > teamCardsShown {
		out = out[:teamCardsShown]
	}
	return out
}

// agentCardState is a row's state as a card's: working ones moving,
// warnings waiting, problems needing a person, the rest not started.
func agentCardState(r agentRow) string {
	switch r.StatusClass() {
	case "ok":
		return ui.StateNow
	case "warn":
		return ui.StateHold
	case "bad":
		return ui.StateStop
	}
	return ui.StateNext
}

// mostRow is the usage card's Most agents at once row, false when it has
// none.
func (u usageView) mostRow() (usageRow, bool) {
	for _, r := range u.Rows {
		if r.Key == settings.UsageMost {
			return r, true
		}
	}
	return usageRow{}, false
}

// Most is the most agents at once in force.
func (u usageView) Most() int {
	r, _ := u.mostRow()
	return r.Value
}

// MostRowUI is How many agents at once's control: the Most row, with its
// stepper (it saves at once, and lowering it lowers Fewest with it), where
// its value comes from and its own buttons; its value as text when the
// person can't change it (not an admin, or locked from above).
func (u usageView) MostRowUI() []uiRow {
	return slices.DeleteFunc(u.RowsUI(), func(r uiRow) bool { return r.ID != "usage-row-"+settings.UsageMost })
}

// Lanes is the lane picture beside the number.
func (u usageView) Lanes() ui.Lanes { return ui.Lanes{N: u.Most(), Calm: teamCalmLanes} }

// LanesHint is the plain line beside the lane picture.
func (u usageView) LanesHint() string {
	switch n := u.Most(); {
	case n <= 1:
		return "One at a time: slow, but never in each other's way."
	case n <= teamCalmLanes:
		return "Good for a small repository."
	case n <= 5:
		return "Some may wait on shared folders."
	default:
		return "Many will wait on each other's folders. Work split into separate folders gains the most."
	}
}

// OtherRowsUI are the usage rows but Most (which How many shows above
// them): fewest agents, reviewers and starts a day.
func (u usageView) OtherRowsUI() []uiRow {
	return slices.DeleteFunc(u.RowsUI(), func(r uiRow) bool { return r.ID == "usage-row-"+settings.UsageMost })
}

// teamRanges are the normal view's ranges (#23): most agents 1–50,
// reviewers 1–5, agent starts a day 1–1,000, and fewest never past most.
// A value already set above a range keeps it in reach. Server admins (wide)
// keep the full ranges. Only the controls change: what a save accepts is as
// before.
var teamRanges = map[string]int{settings.UsageMost: 50, settings.UsageFewest: 50, settings.UsageReviewers: 5, settings.UsageStarts: 1000}

// narrowRanges applies teamRanges to v's rows, unless wide.
func narrowRanges(v *usageView, wide bool) {
	most, _ := v.mostRow()
	for i := range v.Rows {
		r := &v.Rows[i]
		if top, ok := teamRanges[r.Key]; ok && !wide && r.Max > top {
			r.Max = max(top, r.Value)
		}
		if r.Key == settings.UsageFewest && most.Value > 0 {
			r.Max = min(r.Max, max(most.Value, r.Value))
		}
	}
}

// WorkHours is "When do they work?" as hours bars: a bar per group of
// days with the same hours (Mon–Fri, Sat–Sun, or Every day), green where
// agents may start new tasks (outside the quiet hours). nil while the
// hours can't be read or aren't kept on this server.
func (u usageView) WorkHours() []ui.RangeBar {
	if u.LimitsForm == nil {
		return nil
	}
	for _, r := range u.LimitsForm.Rows {
		if r.Key == limitQuiet && r.Note == "" && r.Text != "not known just now" {
			return workHours(r.Hours)
		}
	}
	return nil
}

// WorkHoursNote says why there are no hours bars: the quiet hours' own
// note (not kept on this server, or can't be read just now).
func (u usageView) WorkHoursNote() string {
	if u.LimitsForm == nil {
		return ""
	}
	for _, r := range u.LimitsForm.Rows {
		if r.Key == limitQuiet {
			return r.Note
		}
	}
	return ""
}

// workHours is q as hours bars, a bar per span of working hours in each
// group of following days with the same hours.
func workHours(q settings.QuietHours) []ui.RangeBar {
	days := settings.Weekdays
	key := func(d string) string { return fmt.Sprint(q[d]) }
	var out []ui.RangeBar
	for i := 0; i < len(days); {
		j := i
		for j+1 < len(days) && key(days[j+1]) == key(days[i]) {
			j++
		}
		label := dayLabels[days[i]]
		switch {
		case i == 0 && j == len(days)-1:
			label = "Every day"
		case j > i:
			label += "–" + dayLabels[days[j]]
		}
		spans := workSpans(q, days[i])
		if len(spans) == 0 {
			out = append(out, ui.RangeBar{Label: label, Max: 24, Text: "no new starts"})
		}
		for n, s := range spans {
			b := ui.RangeBar{Label: label, From: float64(s[0]), To: float64(s[1]), Max: 24, Text: fmt.Sprintf("%02d:00 to %02d:00", s[0], s[1])}
			if s[0] == 0 && s[1] == 24 {
				b.Text = "any hour"
			}
			if n > 0 {
				b.Label = ""
			}
			out = append(out, b)
		}
		i = j + 1
	}
	return out
}

// workSpans are day's working hours (not quiet) as [from, to) spans.
func workSpans(q settings.QuietHours, day string) [][2]int {
	var out [][2]int
	for h := 0; h < 24; h++ {
		if q.Quiet(day, h) {
			continue
		}
		if n := len(out); n > 0 && out[n-1][1] == h {
			out[n-1][1] = h + 1
			continue
		}
		out = append(out, [2]int{h, h + 1})
	}
	return out
}

// TeamBudgetBar is "How much may agents use?" as a budget bar: this
// repository's budget, how much of it is used. nil when there is none or
// the person may not see its amounts.
func (d pageData) TeamBudgetBar() *ui.RangeBar {
	b := d.Budget()
	if b == nil || b.Hidden || b.Err != "" || b.None {
		return nil
	}
	for _, l := range b.Lines {
		if l.Mine && l.Shown && l.Amount > 0 {
			return &ui.RangeBar{Label: "Used", To: float64(max(l.Used, 0)), Max: float64(l.Amount), Text: l.Text}
		}
	}
	return nil
}

// onlyKnownOn is Advanced's "Only known agents": only agents someone
// accepted may take work.
func (s *Server) onlyKnownOn(repo string) bool {
	return s.Settings != nil && repo != "" && s.Settings.For(repo).OnlyKnownAgents
}

// TeamAdvancedOpen says the Advanced fold shows open: a key was just
// made, the team's list before saving is open, or the address names one of
// its folds.
func (d pageData) TeamAdvancedOpen() bool {
	return d.NewToken != "" || d.KeyGone || d.HXProblem != "" || d.HXNotice != "" || d.FoldOpen != "" ||
		(d.Usage != nil && d.Usage.Team != nil && (d.Usage.Team.Preview != nil || d.Usage.Team.Saved || d.Usage.Team.Problem != "" || d.Usage.Team.Stale))
}
