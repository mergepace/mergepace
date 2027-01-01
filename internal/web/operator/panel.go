package operator

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// The operator's area is one page, Cases (docs/design/lean/README.md): the
// open cases as rows, then what can be looked up. Everything else is a side
// panel with an address of its own, which without script is Cases with that
// panel in it.

// CasesPath is the page.
const CasesPath = "/admin"

// The panels that aren't one of many.
const (
	workspacesAt = "/admin/workspaces"
	peopleAt     = "/admin/people"
	logAt        = "/admin/log"
	serverAt     = "/admin/server"
)

// panelID is the panel at address as the page's own address names it (?open=):
// "case-5" for /admin/case/5, "log" for /admin/log.
func panelID(address string) string {
	path, _, _ := strings.Cut(address, "?")
	return strings.Replace(strings.TrimPrefix(path, CasesPath+"/"), "/", "-", 1)
}

// panelAddress is the address of the panel id names, "" for none.
func panelAddress(id string) string {
	switch id {
	case "workspaces", "people", "log", "server", "weak-spots":
		return CasesPath + "/" + id
	}
	kind, which, _ := strings.Cut(id, "-")
	if which == "" || strings.ContainsAny(which, "/?#") || (kind != "case" && kind != "person" && kind != "workspace") {
		return ""
	}
	return CasesPath + "/" + kind + "/" + url.PathEscape(which)
}

// NewPanel is the panel at address, titled title.
func NewPanel(address, title, about string) *ui.Panel {
	id := panelID(address)
	return &ui.Panel{ID: domID(id), At: id, Title: title, About: about, Self: address, Close: &ui.Action{Label: "Close", Href: CasesPath}}
}

// domID is id as an element's id: a workspace's name can hold a dot, which a
// selector would read as a class.
func domID(id string) string { return strings.NewReplacer(".", "_", "%", "_").Replace(id) }

// opens makes row open the panel at address.
func opens(row ui.Row, address string) ui.Row {
	row.Href, row.Panel = address, address
	return row
}

// look is a list's button that opens the panel at address in place of the
// panel the list is in.
func look(label, address string) *ui.Action {
	return &ui.Action{Label: label, Href: address, Get: address, Target: "#panel"}
}

// Panel is the panel v shows in, without its body; nil for the page itself.
func (v *View) Panel() *ui.Panel {
	if v.Page == PageCases {
		return nil
	}
	title, about := v.Head.Title, v.Head.Line
	if v.Case != nil { // the row's own words, as its panel's name
		title, about = v.Case.Sentence, v.Case.From+"."
	}
	p := NewPanel(v.At, title, about)
	p.Problem, p.Note = v.Problem, v.Notice
	back := map[string]string{PageWorkspace: workspacesAt, PagePerson: peopleAt}[v.Page]
	if back != "" {
		p.Back = &ui.Action{Label: "Back", Href: back, Get: back}
	}
	return p
}

// Cases is the page itself, for whoever draws a panel over it.
func Cases(d Deps, r *http.Request) *View { return (&handler{d}).casesView(r) }

// sections are the page's two cards: the cases, and what can be looked up.
func (h *handler) sections(ctx context.Context, db Store, v *View) []ui.Features {
	var out []ui.Features
	for _, sec := range featurelist.Sections(featurelist.Cases) {
		s := ui.Features{ID: "section-" + strings.ReplaceAll(strings.ToLower(sec.Name), " ", "-"), Title: sec.Name}
		for _, f := range sec.Features {
			switch f.ID {
			case "o1":
				s.Rows, s.Line = v.Rows, v.Empty
			case "o2":
				s.Rows = append(s.Rows, opens(ui.Row{ID: "look-workspaces", Title: f.Name, Line: f.Line, Value: "Open"}, workspacesAt))
			case "o4":
				if _, ok := db.(PeopleStore); ok {
					s.Rows = append(s.Rows, opens(ui.Row{ID: "look-people", Title: f.Name, Line: f.Line, Value: "Open"}, peopleAt))
				}
			case "o3":
				s.Rows = append(s.Rows, opens(ui.Row{ID: "look-log", Title: f.Name, Line: f.Line, Value: "Open"}, logAt))
			case "o5":
				s.Rows = append(s.Rows, opens(ui.Row{ID: "look-weak", Title: f.Name, Line: f.Line, Value: "Open"}, weakPath))
			case "o6":
				row := ui.Row{ID: "look-server", Title: f.Name, Line: f.Line, Value: "Open"}
				if conns := h.connsRow(ctx, db); len(conns) > 0 { // how full the database is, at a glance
					row.Value, row.Tone = conns[0].Pill.Text, conns[0].Pill.Tone
					if row.Tone == ui.ToneBad {
						row.Tone = ui.ToneWarn
					}
				}
				s.Rows = append(s.Rows, opens(row, serverAt))
			}
		}
		out = append(out, s)
	}
	return out
}

// server is GET /admin/server: the agents' switches, the database's
// connections and the last 24 hours of cases.
func (h *handler) server(w http.ResponseWriter, r *http.Request) {
	if h.notFound(w, r) {
		return
	}
	h.serverPage(w, r, http.StatusOK, "")
}

// serverPage draws This server, with problem over it when a press on it
// didn't go through.
func (h *handler) serverPage(w http.ResponseWriter, r *http.Request, status int, problem string) {
	v := &View{Page: PageServer, At: serverAt, Problem: problem, Head: ui.PageHead{Title: "This server", Line: "Which agents it supports, how full its database is, and when cases came."}}
	db := h.Store()
	if db == nil {
		v.NoDB = true
		h.show(w, r, http.StatusOK, v)
		return
	}
	ctx, cancel := h.ctx(r)
	defer cancel()
	if v.Agents = h.agentsView(ctx, r); v.Agents != nil && problem == "" {
		v.Notice = v.Agents.agentNotice(r.URL.Query().Get("turned"))
	}
	v.Conns = h.connsRow(ctx, db)
	cases, err := db.OperatorCases(ctx, true, 0, 100)
	if err != nil {
		h.Log.Warn("operator page: couldn't read the cases", "err", err)
	} else {
		own := h.runs(ctx, db, r)
		v.Day = h.dayLanes(ctx, db, leaveOut(cases, own), own)
	}
	h.show(w, r, status, v)
}
