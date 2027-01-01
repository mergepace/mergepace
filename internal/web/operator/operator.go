// Package operator is the operator's pages on the server admin area
// (docs/design/operator/README.md, "Screens"): the open cases at GET /admin,
// one case at GET /admin/case/{id}, closing it, and the log at
// GET /admin/log. It follows internal/web/admin: one Deps, one Register,
// no import of internal/web, the template embedded by the server (Render).
// Only whoever runs the server opens any of it; everyone else gets "not
// found", the same answer as for a case that doesn't exist.
//
// A repository is never named here: it reads "Repository 2", numbered by
// when the workspace added it.
package operator

import (
	"cmp"
	"context"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/weakspot"
	"github.com/mergepace/mergepace/internal/web/admin"
	"github.com/mergepace/mergepace/internal/web/pagewait"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Store is the part of the database the pages use; store.DB is the
// PostgreSQL one.
type Store interface {
	OperatorCases(ctx context.Context, open bool, before int64, limit int) ([]store.OperatorCase, error)
	OperatorCaseOf(ctx context.Context, id int64) (store.OperatorCase, bool, error)
	CloseOperatorCase(ctx context.Context, id int64, by, why string, now time.Time) (bool, error)
	LogOperatorAct(ctx context.Context, act store.OperatorAct) (int64, error)
	OperatorLog(ctx context.Context, before int64, limit int) ([]store.OperatorAct, error)
	OperatorRepoOrder(ctx context.Context, owner string) ([]string, error)
	OperatorRuns(ctx context.Context, person int64) ([]string, error)
	// The reports (reports.go).
	ReportOfCase(ctx context.Context, caseID int64) (store.SavedReport, bool, error)
	ReportTurns(ctx context.Context, cases []int64) (map[int64]operator.Turn, error)
	AddReportMessage(ctx context.Context, m store.NewReportMessage) (int64, error)
	// A report made a task (tasks.go): its issue, kept in a row of its
	// own, its log line, and the key that lets one press open its issue.
	SaveOperatorCaseTask(ctx context.Context, caseID int64, issue int, at time.Time) error
	OperatorCaseTask(ctx context.Context, caseID int64) (int, error)
	OperatorCaseAct(ctx context.Context, caseID int64, what string) (store.OperatorAct, bool, error)
	ClaimEventOnce(ctx context.Context, repo, key string, now time.Time) (bool, error)
	ForgetEventOnce(ctx context.Context, repo, key string) error
	// Weak spots (weakspots.go).
	WeakDays(ctx context.Context, who store.WeakWho, from, to, now time.Time) ([]weakspot.Day, error)
	WeakSpots(ctx context.Context, since time.Time) ([]weakspot.Watch, error)
	OpenWeakSpot(ctx context.Context, w weakspot.Watch) (bool, error)
}

// Deps is all the pages take from the server.
type Deps struct {
	// IsAdmin says whether the person behind r runs this server.
	IsAdmin func(r *http.Request) bool
	// Login is the signed-in login, or "".
	Login func(r *http.Request) string
	// Person is the signed-in account's ID, or 0.
	Person func(r *http.Request) int64
	Now    func() time.Time
	Log    *slog.Logger
	// Store is asked on every request; nil when there is no database.
	Store func() Store
	// The workspace page's other reads (nil: that part reads "couldn't
	// read"): the use of each limit and the caps, the removals (nil
	// without a database that can delete) and this server's code host.
	Use     func() admin.UseReader
	Caps    func() orglimits.Limits
	Deletes func() admin.DeleteStore
	Host    func() string
	// Mode reads repo's recovery mode, from the settings saved for it, or
	// read fresh from the database when fresh (just before a press); nil:
	// unknown, so a fix can only be suggested (fixes.go).
	Mode func(ctx context.Context, repo string, fresh bool) (recovery.Mode, error)
	// Wake asks for repo's dispatcher run now, after a fix was asked for
	// it; nil: it runs at the repository's next run.
	Wake func(ctx context.Context, repo string)
	// IsHX says r asks for a part of a page (an htmx press).
	IsHX func(r *http.Request) bool
	// Render answers with the page, or with its block for an htmx
	// request: the server owns the template.
	Render func(w http.ResponseWriter, r *http.Request, v *View)
	// Wrap protects a handler (sign-in, origin checks).
	Wrap func(h http.HandlerFunc) http.Handler

	// The actions on a person's page (acts.go), each nil when this server
	// can't: SignOut ends every sign-in of p; DeleteAccount deletes p's
	// account the way their own Delete my account does, answering "" when
	// done, else what stopped it and what to do.
	SignOut       func(ctx context.Context, p store.OperatorPersonDetail) error
	DeleteAccount func(ctx context.Context, p store.OperatorPersonDetail) string
	// SignedInAt is when the session on r signed in, zero without one;
	// SignInAgain is where a press without a sign-in from the last
	// admin.FreshFor goes, coming back to back.
	SignedInAt  func(r *http.Request) time.Time
	SignInAgain func(back string) string
	// Answered tells person, who sent the report on case caseID, in the
	// app that the team answered it with message msg, once per message;
	// nil: they see it on their report only.
	Answered func(ctx context.Context, person, caseID, msg int64) error
	// Tasks is where Make it a Mergepace task opens its issues
	// (tasks.go), the same every time; nil, or an answer of nil, without
	// ProblemsRepoEnv or a way to open issues there: no button.
	Tasks func() *Tasks
	// Agents is the agents that have a switch and their switches (agents.go);
	// nil: This server shows none.
	Agents func() AgentSwitches
	// Weak is what the server's file says about weak spots (weakspots.go).
	Weak func() Weak
}

// Wait bounds the pages' reads.
const Wait = 5 * time.Second

// Which page a View is.
const (
	PageCases = "cases"
	PageCase  = "case"
	PageLog   = "log"
	// PageServer is the database and the last 24 hours (panel.go).
	PageServer = "server"
	// PageWorkspace is one workspace (workspace.go).
	PageWorkspace = "workspace"
	// PagePeople and PagePerson are the People pages (people.go).
	PagePeople = "people"
	PagePerson = "person"
)

// Reasons for closing a case, by form value.
var reasons = []Reason{
	{Value: "fixed", Text: "Fixed"},
	{Value: "not_a_problem", Text: "Not a problem"},
	{Value: "they_handle_it", Text: "They'll handle it"},
}

// Reason is one choice when closing a case, or of why an operator acts
// (admin.ActReasons).
type Reason = admin.Reason

// View is what the template draws.
type View struct {
	Page string
	// At is the address of the panel it shows in (panel.go).
	At   string
	Head ui.PageHead
	// Needs says how many cases need the operator, on the Cases page, and
	// Sections are that page's rows.
	Needs    string
	Sections []ui.Features
	// NoDB: this server has no database, so there are no cases.
	NoDB bool
	// Unread: the cases couldn't be read just now.
	Unread bool
	// Empty is the line shown when there is nothing to list.
	Empty string
	Rows  []ui.Row
	// Day is the last 24 hours of cases by source; nil when not drawn.
	Day *ui.DayLanes
	// Conns is the row about the database's connections; nil when the
	// store can't say.
	Conns []ui.Row
	// Agents is the agents' switches on This server; nil when not drawn.
	Agents *AgentsView
	// Case is the one case; Closed says it is closed already (a second
	// press says so, it isn't an error).
	Case *CaseView
	// Report is the case's report, when it is one (reports.go); Task its
	// Make it a Mergepace task part, when this server has one (tasks.go).
	Report *ReportView
	Task   *TaskView
	// Workspace is the workspace page's parts (Page "workspace").
	Workspace *WorkspaceView
	// People is the list of accounts (Page "people"), Person one of them
	// (Page "person").
	People *PeopleView
	Person *PersonView
	// Weak is the lists of weak spots (Page "weak").
	Weak     *WeakView
	Timeline ui.Timeline
	Problem  string
	Notice   string
	Reasons  []Reason
	// ActReasons are the reasons an action on a person or a workspace
	// needs (admin.ActReasons).
	ActReasons []Reason
}

// CaseView is one case, with no repository name in it.
type CaseView struct {
	ID int64
	// Owner is the workspace it is about, "" for the server's own: the
	// case links to its page.
	Owner    string
	Sentence string
	From     string
	Facts    []string
	Places   []Place
	// FixesShown: each place shows its safe fix (a stuck-work case, with
	// a store for fixes).
	FixesShown bool
	Open       bool
	// How it ended, when it did.
	EndedLine string
}

// Place is one stuck thing on a case: where and since when, and its safe
// fix (fixes.go) when the case shows fixes.
type Place struct {
	Text string
	Fix  template.HTML
}

// Register adds the pages' routes.
func Register(mux *http.ServeMux, d Deps) {
	h := &handler{d}
	mux.Handle("GET /admin", d.Wrap(h.cases))
	mux.Handle("GET /admin/case/{id}", d.Wrap(h.caseOf))
	mux.Handle("POST /admin/case/{id}/close", d.Wrap(h.closeCase))
	mux.Handle("POST /admin/case/{id}/answer", d.Wrap(h.answer))
	mux.Handle("POST /admin/case/{id}/task", d.Wrap(h.makeTask))
	mux.Handle("GET /admin/log", d.Wrap(h.log))
	mux.Handle("GET /admin/server", d.Wrap(h.server))
	mux.Handle("POST /admin/server/agent/{name}", d.Wrap(h.turnAgent))
	mux.Handle("GET "+weakPath, d.Wrap(h.weak))
	mux.Handle("POST "+weakPath+"/task", d.Wrap(h.makeWeakTask))
	mux.Handle("GET /admin/people", d.Wrap(h.people))
	mux.Handle("GET /admin/person/{id}", d.Wrap(h.person))
	mux.Handle("POST /admin/person/{id}/sign-out", d.Wrap(h.signOut))
	mux.Handle("POST /admin/person/{id}/delete", d.Wrap(h.deletePerson))
	mux.Handle("GET /admin/workspace/{name}", d.Wrap(h.workspace))
	mux.Handle("GET /admin/workspace/{name}/fix/{id}", d.Wrap(h.fixCell))
	mux.Handle("POST /admin/workspace/{name}/fix/{id}", d.Wrap(h.pressFix))
}

type handler struct{ Deps }

func (h *handler) ctx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), pagewait.For(Wait))
}

// Source names, as the design words them.
func sourceName(s operator.Source) string {
	switch s {
	case operator.Report:
		return "Reports"
	case operator.Stuck:
		return "Stuck work"
	case operator.Error:
		return "Server errors"
	case operator.Plan:
		return "Plan"
	}
	return "Other"
}

// sentence is the one line a case reads as: what is wrong, in plain words.
func sentence(c store.OperatorCase) string {
	who := c.Owner
	if who == "" {
		who = "Mergepace"
	}
	switch c.Source {
	case operator.Report:
		if c.Owner == "" {
			who = "Someone" // sent without names: no workspace to say
		}
		if c.Title != "" {
			return who + " sent a report: " + c.Title
		}
		return who + " sent a report."
	case operator.Stuck:
		n := len(c.Places)
		if n == 0 {
			return who + ": work is stuck."
		}
		return fmt.Sprintf("%s: work is stuck in %d %s (%s).", who, n, plural(n, "place", "places"), recovery.Words(c.Cause))
	case operator.Error:
		if c.Title != "" {
			return "Mergepace: " + c.Title
		}
		return "Mergepace: an error came back."
	case operator.Plan:
		return who + ": its plan needs a look."
	}
	return who + ": a case needs a look."
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// repoNumbers names each repository of owner by when it was added. A
// repository that can't be found reads "A repository".
type repoNumbers map[string]int

func (h *handler) numbers(ctx context.Context, db Store, owner string) repoNumbers {
	out := repoNumbers{}
	if owner == "" {
		return out
	}
	repos, err := db.OperatorRepoOrder(ctx, owner)
	if err != nil {
		h.Log.Warn("operator page: couldn't read the order of repositories", "err", err)
		return out
	}
	for i, r := range repos {
		out[strings.ToLower(r)] = i + 1
	}
	return out
}

func (n repoNumbers) name(repo string) string {
	if i, ok := n[strings.ToLower(repo)]; ok {
		return "Repository " + strconv.Itoa(i)
	}
	return "A repository"
}

func (h *handler) notFound(w http.ResponseWriter, r *http.Request) bool {
	if h.IsAdmin(r) {
		return false
	}
	http.NotFound(w, r)
	return true
}

func (h *handler) show(w http.ResponseWriter, r *http.Request, status int, v *View) {
	v.Reasons = reasons
	v.ActReasons = admin.ActReasons
	w.Header().Set("Cache-Control", "no-store")
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	h.Render(w, r, v)
}

// cases is GET /admin: the open cases, the oldest first. The old list of
// workspaces answers here with its query (?after=, ?removed=) and goes to
// its new place.
func (h *handler) cases(w http.ResponseWriter, r *http.Request) {
	if h.notFound(w, r) {
		return
	}
	if q := r.URL.Query(); q.Has("after") || q.Has("removed") {
		http.Redirect(w, r, "/admin/workspaces?"+r.URL.RawQuery, http.StatusSeeOther)
		return
	}
	if to := panelAddress(r.URL.Query().Get("open")); to != "" {
		http.Redirect(w, r, to, http.StatusSeeOther)
		return
	}
	h.show(w, r, http.StatusOK, h.casesView(r))
}

// casesView reads the open cases, the oldest first.
func (h *handler) casesView(r *http.Request) *View {
	v := &View{Page: PageCases}
	v.Head = ui.PageHead{Title: "Cases", Line: "Who needs help from us?"}
	db := h.Store()
	if db == nil {
		v.NoDB = true
		return v
	}
	ctx, cancel := h.ctx(r)
	defer cancel()
	defer func() { v.Sections = h.sections(ctx, db, v) }() // what can be looked up shows in every state
	cases, err := db.OperatorCases(ctx, true, 0, 100)
	if err != nil {
		h.Log.Warn("operator page: couldn't read the cases", "err", err)
		v.Unread = true
		return v
	}
	all := len(cases)
	cases = leaveOut(cases, h.runs(ctx, db, r))
	if len(cases) == 0 {
		v.Needs = "Nothing needs you."
		v.Empty = "No open cases. New ones show up here by themselves."
		if all > 0 {
			v.Empty += " Stuck work in a workspace you run is on its Today page."
		}
		return v
	}
	turns := h.turns(ctx, db, cases)
	// What needs you first, then reports waiting for their sender; each
	// the oldest first: the store lists the newest first.
	var waiting []ui.Row
	for i := len(cases) - 1; i >= 0; i-- {
		c := cases[i]
		row := ui.Row{
			Title: sentence(c),
			Line:  sourceName(c.Source) + ", opened " + when(c.Opened, h.Now()),
			ID:    "case-" + strconv.FormatInt(c.ID, 10),
		}
		row = opens(row, caseLink(c.ID))
		if t, ok := turns[c.ID]; ok {
			row.Pill = turnPill(t)
			if t == operator.TheirsTurn {
				waiting = append(waiting, row)
				continue
			}
		} else {
			row.Value = "Look at it"
		}
		v.Rows = append(v.Rows, row)
	}
	// A report waiting for its sender doesn't need you.
	v.Needs = countLine(len(v.Rows))
	if len(v.Rows) == 0 {
		v.Needs = "Nothing needs you."
	}
	v.Rows = append(v.Rows, waiting...)
	return v
}

// ConnReader reads how many of the database's connections are in use
// (store.DB): a Store that has it shows them under This server.
type ConnReader interface {
	ReadConnUse(ctx context.Context) (operator.ConnUse, error)
}

// connsRow is the row about the database's connections, read from the
// database as the page opens (#1208); nil when db can't say.
func (h *handler) connsRow(ctx context.Context, db Store) []ui.Row {
	cr, ok := db.(ConnReader)
	if !ok {
		return nil
	}
	row := ui.Row{ID: "conns", Title: "Database connections"}
	u, err := cr.ReadConnUse(ctx)
	switch {
	case err != nil:
		h.Log.Warn("operator page: couldn't read the database's connections", "err", err)
		row.Line = "Couldn't read them just now. Reload in a minute."
		row.Pill = &ui.Pill{Text: "Not read", Tone: ui.ToneWarn}
	case !u.Known():
		row.Line = fmt.Sprintf("%d in use, by all server copies. The most allowed is not known: the database doesn't say.", u.InUse)
		row.Pill = &ui.Pill{Text: "Not known"}
	default:
		row.Line = fmt.Sprintf("%d of %d in use (%d%%), by all server copies. A case opens at %d%% for %d minutes.",
			u.InUse, u.Most, u.Percent(), operator.ConnWarnAt, int(operator.ConnWarnFor.Minutes()))
		row.Pill = &ui.Pill{Text: fmt.Sprintf("%d%%", u.Percent()), Tone: ui.ToneOK}
		if u.Percent() >= operator.ConnWarnAt {
			row.Pill.Tone = ui.ToneBad
		}
	}
	return []ui.Row{row}
}

// turns is whose turn it is on each report among cases. When that can't
// be read, none has a turn: each is listed as needing you.
func (h *handler) turns(ctx context.Context, db Store, cases []store.OperatorCase) map[int64]operator.Turn {
	var ids []int64
	for _, c := range cases {
		if c.Source == operator.Report {
			ids = append(ids, c.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	turns, err := db.ReportTurns(ctx, ids)
	if err != nil {
		h.Log.Warn("operator page: couldn't read whose turn the reports are, so each is listed as needing you", "err", err)
		return nil
	}
	return turns
}

// runs are the owners of the workspaces the person behind r runs
// themselves. When that can't be read there are none, so every case shows.
func (h *handler) runs(ctx context.Context, db Store, r *http.Request) map[string]bool {
	owners, err := db.OperatorRuns(ctx, h.Person(r))
	if err != nil {
		h.Log.Warn("operator page: couldn't read which workspaces the operator runs, so their stuck work is listed too", "err", err)
		return nil
	}
	own := make(map[string]bool, len(owners))
	for _, o := range owners {
		own[o] = true
	}
	return own
}

// leaveOut is cases without stuck work in the workspaces of own: their
// Today page tells the same person already.
func leaveOut(cases []store.OperatorCase, own map[string]bool) []store.OperatorCase {
	out := make([]store.OperatorCase, 0, len(cases))
	for _, c := range cases {
		if c.Source != operator.Stuck || !own[c.Owner] {
			out = append(out, c)
		}
	}
	return out
}

func countLine(n int) string {
	if n == 1 {
		return "1 case needs you."
	}
	return fmt.Sprintf("%d cases need you.", n)
}

// when says how long before now t was, in words that need no clock.
func when(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d minutes ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d hours ago", int(d.Hours()))
	}
	return fmt.Sprintf("%d days ago", int(d.Hours()/24))
}

// caseLink is where one case is.
func caseLink(id int64) string { return "/admin/case/" + strconv.FormatInt(id, 10) }

func caseID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

// caseView reads case id and draws it; found is false for none.
func (h *handler) caseView(ctx context.Context, db Store, id int64) (*View, bool) {
	c, found, err := db.OperatorCaseOf(ctx, id)
	v := &View{Page: PageCase, At: caseLink(id)}
	switch {
	case err != nil:
		h.Log.Warn("operator page: couldn't read a case", "err", err)
		v.Unread = true
		v.Head = ui.PageHead{Title: "Case"}
		return v, true
	case !found:
		return nil, false
	}
	n := h.numbers(ctx, db, c.Owner)
	cv := &CaseView{ID: c.ID, Owner: c.Owner, Sentence: sentence(c), From: sourceName(c.Source), Open: c.Open()}
	cv.Facts = append(cv.Facts, "Opened "+when(c.Opened, h.Now())+".")
	if !c.LastSeen.IsZero() {
		cv.Facts = append(cv.Facts, "Last seen "+when(c.LastSeen, h.Now())+".")
	}
	if c.Version != "" {
		cv.Facts = append(cv.Facts, "On version "+c.Version+".")
	}
	var fixes *fixSet
	if c.Source == operator.Stuck && c.Open() {
		fixes = h.readFixes(ctx, db, c.Owner, h.Now())
	}
	cv.FixesShown = fixes != nil
	for _, p := range c.Places {
		pl := Place{Text: fmt.Sprintf("%s, %s: stuck since %s.", n.name(p.Repo), p.Ref, when(p.Since, h.Now()))}
		if fixes != nil {
			pl.Fix = fixes.cell(p.Repo, p.Ref, n.name(p.Repo), c.ID)
		}
		cv.Places = append(cv.Places, pl)
	}
	if !c.Open() {
		by := "Mergepace"
		if c.ClosedBy != "" {
			by = c.ClosedBy
		}
		cv.EndedLine = "Closed " + when(c.Closed, h.Now()) + " by " + by
		if c.ClosedWhy != "" {
			cv.EndedLine += ": " + c.ClosedWhy
		}
		cv.EndedLine += "."
	}
	v.Case = cv
	v.Head = ui.PageHead{Title: sourceName(c.Source), Line: cv.Sentence}
	v.Timeline = ui.Timeline{Events: []ui.Event{{At: c.Opened, State: "done", What: "The case opened"}}}
	if !c.Open() {
		v.Timeline.Events = append(v.Timeline.Events, ui.Event{At: c.Closed, State: "done", What: "The case closed", Why: cv.EndedLine})
	}
	return v, true
}

// caseOf is GET /admin/case/{id}.
func (h *handler) caseOf(w http.ResponseWriter, r *http.Request) {
	if h.notFound(w, r) {
		return
	}
	id, ok := caseID(r)
	db := h.Store()
	if !ok || db == nil {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := h.ctx(r)
	defer cancel()
	v, found := h.caseView(ctx, db, id)
	if !found {
		http.NotFound(w, r)
		return
	}
	h.withReport(ctx, db, v, id, r)
	h.withAnswerEmail(ctx, db, v, id)
	h.withTask(ctx, db, v, r)
	switch done := r.URL.Query().Get("done"); {
	case v.Report != nil && done == "sent":
		v.Notice = msgSent
	case v.Task != nil && v.Task.Issue > 0 && done == "task":
		v.Notice = msgTaskOpened
	}
	h.show(w, r, http.StatusOK, v)
}

// AnswerEmailAct is the log line Mergepace writes on a report's case when
// the email with an answer didn't go (#864): the answer is saved and shows
// in the app either way.
const AnswerEmailAct = "The answer's email didn't go"

// AnswerEmailWhy is that line's why.
const AnswerEmailWhy = "They still see the answer in Mergepace."

// withAnswerEmail adds to a report's timeline that the email with an
// answer didn't go, when the newest such line is in the log. A log that
// can't be read leaves the page as it is.
func (h *handler) withAnswerEmail(ctx context.Context, db Store, v *View, id int64) {
	if v.Report == nil {
		return
	}
	a, found, err := db.OperatorCaseAct(ctx, id, AnswerEmailAct)
	if err != nil {
		h.Log.Warn("operator page: couldn't read whether an answer's email went", "err", err)
		return
	}
	if !found {
		return
	}
	ev := ui.Event{At: a.At, State: ui.StateHold, What: AnswerEmailAct, Why: cmp.Or(a.Why, AnswerEmailWhy)}
	i := len(v.Timeline.Events)
	for i > 0 && v.Timeline.Events[i-1].At.After(a.At) {
		i--
	}
	v.Timeline.Events = slices.Insert(v.Timeline.Events, i, ev)
}

// closeCase is POST /admin/case/{id}/close: a reason from the list, a line
// in the log. A second press says the case is closed already.
func (h *handler) closeCase(w http.ResponseWriter, r *http.Request) {
	if h.notFound(w, r) {
		return
	}
	id, ok := caseID(r)
	db := h.Store()
	if !ok || db == nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	ctx, cancel := h.ctx(r)
	defer cancel()
	c, found, err := db.OperatorCaseOf(ctx, id)
	if err == nil && !found {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		h.fail(w, r, ctx, db, id, http.StatusServiceUnavailable, "Mergepace couldn't close the case just now. Nothing changed: press Close again in a minute.")
		return
	}
	why := ""
	for _, x := range reasons {
		if x.Value == r.PostFormValue("why") {
			why = x.Text
		}
	}
	if why == "" {
		h.fail(w, r, ctx, db, id, http.StatusBadRequest, "Pick why it closes: Fixed, Not a problem or They'll handle it.")
		return
	}
	by := h.Login(r)
	if by == "" {
		by = "operator"
	}
	now := h.Now()
	closed, err := db.CloseOperatorCase(ctx, id, by, why, now)
	if err != nil {
		h.Log.Warn("operator page: closing a case", "err", err)
		h.fail(w, r, ctx, db, id, http.StatusServiceUnavailable, "Mergepace couldn't close the case just now. Nothing changed: press Close again in a minute.")
		return
	}
	if !closed {
		h.fail(w, r, ctx, db, id, http.StatusOK, "This case is closed already.")
		return
	}
	if _, err := db.LogOperatorAct(ctx, store.OperatorAct{At: now, By: by, Owner: c.Owner, What: "Closed a case", Why: why, Case: id}); err != nil {
		h.Log.Warn("operator page: the case closed but its log line wasn't saved", "err", err)
	}
	if h.IsHX(r) {
		h.show(w, r, http.StatusOK, h.casesView(r))
		return
	}
	http.Redirect(w, r, "/admin", http.StatusSeeOther)
}

// fail draws the case again with a message over it.
func (h *handler) fail(w http.ResponseWriter, r *http.Request, ctx context.Context, db Store, id int64, status int, msg string) {
	v, found := h.caseView(ctx, db, id)
	if !found {
		http.NotFound(w, r)
		return
	}
	if status == http.StatusOK {
		v.Notice = msg
	} else {
		v.Problem = msg
	}
	if h.IsHX(r) {
		status = http.StatusOK // htmx swaps in only a 2xx answer: the message is in the block
	}
	h.show(w, r, status, v)
}

// log is GET /admin/log: every action an operator took, newest first.
func (h *handler) log(w http.ResponseWriter, r *http.Request) {
	if h.notFound(w, r) {
		return
	}
	v := &View{Page: PageLog, At: logAt}
	v.Head = ui.PageHead{Title: "Log", Line: "What an operator did, newest first."}
	db := h.Store()
	if db == nil {
		v.NoDB = true
		h.show(w, r, http.StatusOK, v)
		return
	}
	ctx, cancel := h.ctx(r)
	defer cancel()
	acts, err := db.OperatorLog(ctx, 0, 100)
	if err != nil {
		h.Log.Warn("operator page: couldn't read the log", "err", err)
		v.Unread = true
		h.show(w, r, http.StatusOK, v)
		return
	}
	if len(acts) == 0 {
		v.Empty = "Nothing has been done yet. What an operator does shows up here."
	}
	v.Timeline.Events = logEvents(acts)
	h.show(w, r, http.StatusOK, v)
}

// logEvents is the operator's log as a timeline's events, in the order
// given.
func logEvents(acts []store.OperatorAct) []ui.Event {
	var out []ui.Event
	for _, a := range acts {
		who := a.By
		if who == "" {
			who = "Mergepace"
		}
		line := who
		switch {
		case a.OwnerGone:
			line += ", in a deleted workspace"
		case a.Owner != "":
			line += ", in " + a.Owner
		}
		if a.Why != "" {
			line += ": " + a.Why
		}
		out = append(out, ui.Event{At: a.At, State: "done", What: a.What, Why: line})
	}
	return out
}
