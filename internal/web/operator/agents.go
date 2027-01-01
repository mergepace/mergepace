package operator

import (
	"context"
	"net/http"
	"strings"

	"github.com/mergepace/mergepace/internal/agentswitch"
	"github.com/mergepace/mergepace/internal/web/admin"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// The switches on This server (#1721): an agent is turned off or on for
// every workspace. Like an operator's other actions, each asks first, needs
// a reason picked and a person signed in on the page, and writes a line in
// the log.

// AgentSwitches is the agents that have a switch, and the switches.
type AgentSwitches struct {
	List     []agentswitch.Agent
	Switches *agentswitch.Switches
}

// AgentsView is the agents on This server.
type AgentsView struct {
	Rows []AgentRow
	// Press: the switches can be pressed by the person on the page.
	Press bool
	// Unread: whether they are on couldn't be read just now.
	Unread bool
}

// AgentRow is one agent: its row, and what its button asks.
type AgentRow struct {
	Name, Title string
	Off         bool
	Row         []ui.Row // one row, as the "rows" part takes it
	Reasons     []Reason
}

// The reasons for turning an agent off, and on again, by form value.
var (
	offReasons = []Reason{
		{Value: "closed", Text: "It closed, or is about to"},
		{Value: "broken", Text: "It doesn't work with Mergepace now"},
		{Value: "not_here", Text: "We don't want it on this server"},
	}
	onReasons = []Reason{
		{Value: "works", Text: "It works again"},
		{Value: "mistake", Text: "It was turned off by mistake"},
		{Value: "wanted", Text: "We want it on this server"},
	}
)

// agentsView is the agents and their switches, nil where this server has
// none to show.
func (h *handler) agentsView(ctx context.Context, r *http.Request) *AgentsView {
	if h.Agents == nil {
		return nil
	}
	a := h.Agents()
	if a.Switches == nil || len(a.List) == 0 {
		return nil
	}
	v := &AgentsView{Press: h.byPerson(r) != ""}
	off, err := a.Switches.All(ctx)
	if err != nil {
		h.Log.Warn("operator page: couldn't read which agents are off", "err", err)
		v.Unread = true
		return v
	}
	for _, g := range a.List {
		row := AgentRow{Name: g.Name, Title: g.Title, Reasons: offReasons}
		line := ui.Row{ID: "agent-" + g.Name, Title: g.Title, Pill: &ui.Pill{Text: "On", Tone: ui.ToneOK}}
		if o, is := off[g.Name]; is {
			row.Off, row.Reasons = true, onReasons
			line.Line = "Off since " + when(o.Since, h.Now()) + ": " + o.Why + "."
			line.Pill = &ui.Pill{Text: "Off", Tone: ui.ToneWarn}
		}
		row.Row = []ui.Row{line}
		v.Rows = append(v.Rows, row)
	}
	return v
}

// agentNotice is what the page says after a press on agent name: how it is
// now, "" for an agent it doesn't list.
func (v *AgentsView) agentNotice(name string) string {
	for _, a := range v.Rows {
		switch {
		case a.Name != name:
		case a.Off:
			return a.Title + " is off for everyone. Work that already started finishes."
		default:
			return a.Title + " is on for everyone. Its connections and workers start again by themselves."
		}
	}
	return ""
}

// turnAgent is POST /admin/server/agent/{name}: turn it off or on.
func (h *handler) turnAgent(w http.ResponseWriter, r *http.Request) {
	if h.notFound(w, r) {
		return
	}
	var a AgentSwitches
	if h.Agents != nil {
		a = h.Agents()
	}
	var agent agentswitch.Agent
	for _, g := range a.List {
		if g.Name == r.PathValue("name") {
			agent = g
		}
	}
	if agent.Name == "" || a.Switches == nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	to := r.PostFormValue("to")
	reasons, verb := offReasons, "off"
	if to == "on" {
		reasons, verb = onReasons, "on"
	}
	why := admin.ReasonText(reasons, r.PostFormValue("why"))
	fail := func(status int, msg string) {
		if h.IsHX(r) {
			status = http.StatusOK // htmx swaps in only a 2xx answer: the message is in the block
		}
		h.serverPage(w, r, status, msg)
	}
	switch {
	case to != "on" && to != "off":
		fail(http.StatusBadRequest, "Press Turn off or Turn on beside the agent. Nothing changed.")
		return
	case h.byPerson(r) == "":
		fail(http.StatusForbidden, msgActSignIn)
		return
	case why == "":
		fail(http.StatusBadRequest, "Pick why you turn "+agent.Title+" "+verb+", then press it again. Nothing changed.")
		return
	}
	ctx, cancel := h.ctx(r)
	defer cancel()
	if err := a.Switches.Turn(ctx, agent.Name, to == "off", why); err != nil {
		h.Log.Warn("operator page: couldn't save an agent's switch", "agent", agent.Name, "err", err)
		fail(http.StatusServiceUnavailable, "Mergepace couldn't save it just now: it can't reach its database. See below whether "+agent.Title+" is on or off, and press it again in a minute.")
		return
	}
	h.logAct(ctx, r, "Turned "+agent.Title+" "+verb+" for everyone", strings.TrimSpace(why))
	admin.GoTo(w, r, h.IsHX(r), serverAt+"?turned="+agent.Name)
}
