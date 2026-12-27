package operator

import (
	"context"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// The People pages (docs/design/operator/README.md, "Screens", "What an
// operator may see"): GET /admin/people lists the accounts a page at a time
// with a search by name or login, and GET /admin/person/{id} shows one.
// Saved data only. No email address, key, secret, repository name or title
// is on either page: a name that looks like an address reads "Account N",
// and a workspace reads by its name, never its repositories.

// PeopleStore is the part of the database the People pages use beyond
// Store; store.DB has it. A server whose store lacks it has no People
// pages ("not found").
type PeopleStore interface {
	OperatorAccounts(ctx context.Context, q string, before int64, limit int) ([]store.OperatorPerson, error)
	OperatorPersonOf(ctx context.Context, id int64) (store.OperatorPersonDetail, bool, error)
}

// WorkspacePeopleStore is what a workspace's People section reads; a store
// without it leaves the section out.
type WorkspacePeopleStore interface {
	OperatorWorkspacePeople(ctx context.Context, owner string, limit int) ([]store.OperatorRole, error)
}

// peoplePage is how many accounts one page of the list holds.
const peoplePage = 25

// workspacePeopleShown is how many roles a workspace's page lists.
const workspacePeopleShown = 25

// PeopleView is the list of accounts.
type PeopleView struct {
	// Q is what was searched for, "" for none.
	Q    string
	Rows []ui.Row
	// Older is the link to the next page; "" at the end of the list.
	Older string
}

// PersonView is one account's page.
type PersonView struct {
	// SignIns is how they sign in.
	SignIns string
	// Workspaces is where Mergepace gave them a role, with their keys and
	// agents there; nil when they have none.
	Workspaces *ui.Table
	// Steps is how far each of their workspaces got; nil with none.
	Steps *ui.Table
	// Note says that roles from the code host aren't saved.
	Note string
	// Acts are what the operator may do here (acts.go).
	Acts *PersonActs
}

// WorkspacePeople is a workspace page's People section.
type WorkspacePeople struct {
	// Rows are the roles given in Mergepace, each linking to the person.
	Rows []ui.Row
	// Unread: the roles couldn't be read.
	Unread bool
	Note   string
}

const codeHostNote = "Roles that come from the code host aren't saved in Mergepace, so they aren't listed."

// personName is what an account reads as: its name, or "Account N" when it
// has none or looks like an email address, which no page here shows.
func personName(name string, id int64) string {
	name = strings.TrimSpace(name)
	if name == "" || strings.Contains(name, "@") {
		return "Account " + strconv.FormatInt(id, 10)
	}
	return name
}

func personLink(id int64) string { return "/admin/person/" + strconv.FormatInt(id, 10) }

func (h *handler) peopleStore(w http.ResponseWriter, r *http.Request) (PeopleStore, bool) {
	if h.notFound(w, r) {
		return nil, false
	}
	if db := h.Store(); db != nil {
		if ps, ok := db.(PeopleStore); ok {
			return ps, true
		}
	}
	http.NotFound(w, r)
	return nil, false
}

// people is GET /admin/people.
func (h *handler) people(w http.ResponseWriter, r *http.Request) {
	ps, ok := h.peopleStore(w, r)
	if !ok {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(q) > 60 {
		q = q[:60]
	}
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	ctx, cancel := h.ctx(r)
	defer cancel()
	v := &View{Page: PagePeople, At: peopleAt, Head: ui.PageHead{Title: "People", Line: "Everyone with an account here, newest first."}, People: &PeopleView{Q: q}}
	if r.URL.Query().Get("done") == "deleted" {
		v.Notice = msgDeleted
	}
	list, err := ps.OperatorAccounts(ctx, q, before, peoplePage+1)
	if err != nil {
		h.Log.Warn("operator page: couldn't read the people", "err", err)
		v.Unread = true
		h.show(w, r, http.StatusOK, v)
		return
	}
	more := len(list) > peoplePage
	list = list[:min(len(list), peoplePage)]
	now := h.Now()
	for _, p := range list {
		v.People.Rows = append(v.People.Rows, ui.Row{
			Title:  personName(p.Name, p.ID),
			Line:   "Joined " + when(p.Created, now),
			Action: look("Look at them", personLink(p.ID)),
			ID:     "person-" + strconv.FormatInt(p.ID, 10),
		})
	}
	if more {
		next := url.Values{"before": {strconv.FormatInt(list[len(list)-1].ID, 10)}}
		if q != "" {
			next.Set("q", q)
		}
		v.People.Older = "/admin/people?" + next.Encode()
	}
	switch {
	case len(list) == 0 && q != "":
		v.Empty = "Nobody's name or login holds that. Try a shorter search."
	case len(list) == 0:
		v.Empty = "Nobody has signed in yet."
	}
	h.show(w, r, http.StatusOK, v)
}

// person is GET /admin/person/{id}.
func (h *handler) person(w http.ResponseWriter, r *http.Request) {
	ps, ok := h.peopleStore(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := h.ctx(r)
	defer cancel()
	d, found, err := ps.OperatorPersonOf(ctx, id)
	if err != nil {
		h.Log.Warn("operator page: couldn't read a person", "err", err)
		h.show(w, r, http.StatusOK, &View{Page: PagePerson, At: personLink(id), Head: ui.PageHead{Title: "Account " + strconv.FormatInt(id, 10)}, Unread: true})
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	v := h.personPage(r, d)
	if r.URL.Query().Get("done") == "signed-out" {
		v.Notice = msgSignedOut
	}
	h.show(w, r, http.StatusOK, v)
}

// step is one thing a person gets through, in order.
type step struct {
	name string
	at   func(store.OperatorPersonWorkspace) time.Time
}

var steps = []step{
	{"a repository", func(w store.OperatorPersonWorkspace) time.Time { return w.Code }},
	{"an agent", func(w store.OperatorPersonWorkspace) time.Time { return w.Agent }},
	{"a first task", func(w store.OperatorPersonWorkspace) time.Time { return w.Taken }},
	{"a first merge", func(w store.OperatorPersonWorkspace) time.Time { return w.Merged }},
}

// stoppedLine says where a person stopped, and for how long: the first
// step the furthest of their workspaces hasn't reached, counted from the
// last thing they did (a step reached, or else their last sign-in, or else
// when they joined).
func stoppedLine(d store.OperatorPersonDetail, now time.Time) string {
	best, bestN := -1, -1
	var from time.Time
	for i, w := range d.Workspaces {
		n := 0
		var last time.Time
		for _, s := range steps {
			at := s.at(w)
			if at.IsZero() {
				break
			}
			n++
			last = at
		}
		if n > bestN {
			best, bestN, from = i, n, last
		}
	}
	if best < 0 {
		bestN = -1
	}
	if from.IsZero() {
		from = d.LastSeen
	}
	if from.IsZero() || from.Before(d.Created) {
		from = d.Created
	}
	for_ := duration(max(now.Sub(from), 0))
	switch {
	case bestN < 0:
		return "Signed in and stopped there: no workspace yet, for " + for_ + "."
	case bestN >= len(steps):
		return "Got as far as a first merge."
	}
	return fmt.Sprintf("Stopped before %s, for %s.", steps[bestN].name, for_)
}

func personView(d store.OperatorPersonDetail, now time.Time) *View {
	name := personName(d.Name, d.ID)
	line := "Joined " + when(d.Created, now) + "."
	if !d.LastSeen.IsZero() {
		line += " Last here " + when(d.LastSeen, now) + "."
	}
	pv := &PersonView{SignIns: strings.Join(d.SignIns, ", "), Note: codeHostNote}
	if pv.SignIns == "" {
		pv.SignIns = "No sign-in is saved."
	}
	v := &View{Page: PagePerson, At: personLink(d.ID), Person: pv, Head: ui.PageHead{Title: name, Line: line + " " + stoppedLine(d, now)}}
	if len(d.Workspaces) == 0 {
		return v
	}
	pv.Workspaces = &ui.Table{Label: "Roles given in Mergepace", Head: []string{"Workspace", "Role", "Keys made", "Agents added"}, RowHead: true, Stack: true, Num: []int{2, 3}}
	pv.Steps = &ui.Table{Label: "How far each workspace got", Head: []string{"Workspace", "Repository", "Agent", "First task", "First merge"}, RowHead: true, Stack: true}
	for _, w := range d.Workspaces {
		link := ui.CellLink(workspaceLink(w.Owner), w.Owner, false)
		pv.Workspaces.Rows = append(pv.Workspaces.Rows, []template.HTML{link, ui.CellText(capital(w.Role)), ui.CellText(strconv.Itoa(w.Keys)), ui.CellText(strconv.Itoa(w.Agents))})
		row := []template.HTML{link}
		for _, s := range steps {
			if at := s.at(w); !at.IsZero() {
				row = append(row, ui.CellText(when(at, now)))
			} else {
				row = append(row, ui.CellText("Not yet"))
			}
		}
		pv.Steps.Rows = append(pv.Steps.Rows, row)
	}
	return v
}

// workspacePeople reads a workspace's People section; nil when the store
// can't (the section is left out).
func (h *handler) workspacePeople(ctx context.Context, db Store, owner string) *WorkspacePeople {
	ps, ok := db.(WorkspacePeopleStore)
	if !ok {
		return nil
	}
	wp := &WorkspacePeople{Note: codeHostNote}
	roles, err := ps.OperatorWorkspacePeople(ctx, owner, workspacePeopleShown)
	if err != nil {
		h.Log.Warn("operator page: couldn't read a workspace's people", "err", err)
		wp.Unread = true
		return wp
	}
	for _, r := range roles {
		wp.Rows = append(wp.Rows, ui.Row{
			Title:  personName(r.Name, r.Account),
			Line:   capital(r.Role),
			Action: look("Look at them", personLink(r.Account)),
			ID:     "role-" + strconv.FormatInt(r.Account, 10),
		})
	}
	return wp
}
