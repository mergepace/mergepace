// Package admin is the server admin page, /admin (#1907, decided on #1212):
// the organizations using this server, a page at a time, each with its
// repositories, agents with a claim now, when it was added and the limits it
// is near, and today's new organizations against the daily cap. Each row has
// "Remove", which asks first and deletes the organization's data the way
// "Delete this organization's data" does (#1906). Only whoever runs the
// server opens it; everyone else gets 404.
//
// It is the first area moved out of internal/web (#6369, docs/web-packages.md
// "How an area moves"): it takes one Deps instead of the whole Server, never
// imports internal/web, and the page's template stays embedded by the server,
// which passes in the function that renders it.
package admin

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/pagewait"
)

// ListStore lists the organizations using this server; store.DB is the
// PostgreSQL one.
type ListStore interface {
	OrgsPage(ctx context.Context, after string, limit int) ([]store.OrgRow, bool, error)
	NewOrgsOn(ctx context.Context, now time.Time) (int, error)
	// AgentsByOrg counts the agents holding a claim at now in each of
	// orgs (lower case): one read bounded by the page, never every claim
	// on the server.
	AgentsByOrg(ctx context.Context, orgs []string, now time.Time) (map[string]int, error)
}

// SearchStore is the part of the database that finds organizations by a
// piece of their name (store.DB has it). A server whose store lacks it
// shows the list without the search.
type SearchStore interface {
	OrgsSearch(ctx context.Context, q string, limit int) ([]store.OrgRow, error)
}

// DeleteStore is the part of the deletions' database the page uses.
type DeleteStore interface {
	AskOrgDelete(ctx context.Context, d store.OrgDelete, now time.Time) (store.OrgDelete, error)
	OrgDeleteOf(ctx context.Context, org string) (store.OrgDelete, bool, error)
	// OrgDeletesOf reads the deletions of up to store.MaxOrgsPage
	// organizations in one read, by organization in lower case.
	OrgDeletesOf(ctx context.Context, orgs []string) (map[string]store.OrgDelete, error)
}

// UseReader counts what organizations hold of their caps (orglimits).
type UseReader interface {
	OrgUse(ctx context.Context, orgs []string, now time.Time) (map[string]orglimits.Counts, error)
}

// OwnerReader reads the owner account IDs recorded for an organization's
// repositories.
type OwnerReader interface {
	OwnerIDOf(ctx context.Context, org string) (store.RepoOwners, error)
}

// Off is a feature that is off on this server, with why.
type Off struct{ Name, Why string }

// Deps is all the page takes from the server. Each store is a function,
// asked on every request, so one that is set later is seen, and it returns
// nil when there is none.
type Deps struct {
	// IsAdmin says whether the person behind r runs this server.
	IsAdmin func(r *http.Request) bool
	// Login is the signed-in login, or "".
	Login func(r *http.Request) string
	Now   func() time.Time
	Log   *slog.Logger

	List    func() ListStore
	Deletes func() DeleteStore
	Use     func() UseReader
	Owners  func() OwnerReader
	// Caps are the caps per organization.
	Caps func() orglimits.Limits
	// Off lists the features that are off on this server.
	Off func() []Off
	// Host is the code host this server is connected to, "" when none.
	Host func() string
	// KickDeletes starts the removal runner (cheap and safe to repeat).
	KickDeletes func()
	// SignedInAt is when the session on r signed in, zero without one:
	// Remove needs it within FreshFor. SignInAgain is where a press
	// without it goes, a new sign-in coming back to back.
	SignedInAt  func(r *http.Request) time.Time
	SignInAgain func(back string) string
	// Acts is the operator's log, which Remove writes a line in; nil
	// without one.
	Acts func() ActLog

	// IsHX says r asks for a part of a page (an htmx press).
	IsHX func(r *http.Request) bool
	// Render answers with the page, or with its block for an htmx
	// request: the server owns the template.
	Render func(w http.ResponseWriter, r *http.Request, v *View)
	// Wrap protects a handler (sign-in, password, origin checks).
	Wrap func(h http.HandlerFunc) http.Handler
}

// ActLog is the operator's log (store.DB has it).
type ActLog interface {
	LogOperatorAct(ctx context.Context, act store.OperatorAct) (int64, error)
}

// Reason is one choice of why an operator acts.
type Reason struct{ Value, Text string }

// ActReasons are the reasons an operator picks from for Remove, Sign out
// everywhere and Delete account (docs/design/operator/README.md, "What an
// operator may do": every action needs a reason). None is picked first,
// and the log keeps the reason's words, never text typed in.
var ActReasons = []Reason{
	{Value: "they_asked", Text: "They asked for it"},
	{Value: "not_safe", Text: "Their sign-in may not be safe"},
	{Value: "misuse", Text: "Misuse of this server"},
	{Value: "unused", Text: "Nobody uses it any more"},
}

// ReasonText is the words of the reason value names in list, "" for none.
func ReasonText(list []Reason, value string) string {
	for _, x := range list {
		if x.Value == value {
			return x.Text
		}
	}
	return ""
}

// FreshFor is how recent a sign-in must be, in this browser, to remove a
// workspace's data or delete an account (docs/design/operator/README.md).
const FreshFor = 15 * time.Minute

// Fresh says a sign-in at at is recent enough at now.
func Fresh(at, now time.Time) bool {
	return !at.IsZero() && now.Sub(at) < FreshFor
}

// GoTo sends the browser to path: a redirect, or for an htmx press (hx)
// HX-Redirect with 200, so the whole page changes.
func GoTo(w http.ResponseWriter, r *http.Request, hx bool, path string) {
	w.Header().Set("Cache-Control", "no-store")
	if hx {
		w.Header().Set("HX-Redirect", path)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, path, http.StatusSeeOther)
}

// ListLink is where v's list is: its page, search or removal kept.
func ListLink(v *View) string {
	q := url.Values{}
	if v.Query != "" {
		q.Set("q", v.Query)
	}
	if v.After != "" {
		q.Set("after", v.After)
	}
	if v.Removing != nil {
		q.Set("removed", v.Removing.Org)
	}
	if len(q) == 0 {
		return "/admin/workspaces"
	}
	return "/admin/workspaces?" + q.Encode()
}

// WorkspaceLink is where a workspace's page is.
func WorkspaceLink(owner string) string { return "/admin/workspace/" + url.PathEscape(owner) }

// PageSize is how many organizations one page lists.
const PageSize = store.MaxOrgsPage

// Wait bounds the page's reads.
const Wait = 5 * time.Second

// View is the server admin page.
type View struct {
	// NoDB: this server has no database, so there is no list.
	NoDB bool
	// Unread: the list couldn't be read just now.
	Unread bool
	Rows   []Org
	// AgentsUnread, UseUnread: the agents with a claim, or the use of the
	// limits, couldn't be read just now, so the rows don't show them.
	AgentsUnread, UseUnread bool
	// Query is what the list was searched for ("" when it wasn't): the
	// matches come on one page, with no next one. CanSearch: the store
	// can search by name.
	Query     string
	CanSearch bool
	// After is this page's start ("" on the first page); Next the next
	// page's, when more follow.
	After, Next string
	// NewToday is today's new organizations (NewUnread: couldn't be
	// read), against NewCap a day (0: no cap).
	NewToday  int
	NewCap    int
	NewUnread bool
	// Removing is the organization whose data was just asked to be
	// deleted, with how far it got.
	Removing *store.OrgDelete
	// RemovingLater: Removing waits for its day (Due is ahead), so the
	// page says when it starts, not that it starts in a moment.
	// RemovingCheck: it follows an uninstall, so it starts only once the
	// code host confirms the App is still gone, and installing it again
	// calls it off (#2169).
	RemovingLater, RemovingCheck bool
	// RemovingNoHost: Removing doesn't know the organization's code host,
	// so its projects and its repositories' settings stay
	// (store.DeleteOrgBatch); CanFillHost: this server knows its code
	// host, so pressing Remove again gives it and they go too
	// (store.AskOrgDelete), and the row shows Remove again for that.
	RemovingNoHost, CanFillHost bool
	// Off lists the features that are off on this server, with why.
	Off []Off
	// Problem says what went wrong with a removal, and what to do.
	Problem string
}

// Org is one organization on the page.
type Org struct {
	Org    string
	Repos  int
	Agents int
	Added  time.Time
	// Near is a line per limit it uses 80% or more of (orglimits).
	Near []string
	// Removing: its removal is under way (or asked for and due to start),
	// so the row says so. Remove itself is on the workspace's own page
	// (internal/web/operator), which asks RemoveState.
	Removing bool
}

// Register adds the page's two routes: GET /admin/workspaces and POST
// /admin/remove. The cases take /admin (internal/web/operator), which sends
// the old list's links here.
func Register(mux *http.ServeMux, d Deps) {
	h := &handler{d}
	mux.Handle("GET /admin/workspaces", d.Wrap(h.page))
	mux.Handle("POST /admin/remove", d.Wrap(h.remove))
}

type handler struct{ Deps }

// page is GET /admin.
func (h *handler) page(w http.ResponseWriter, r *http.Request) {
	if !h.IsAdmin(r) {
		http.NotFound(w, r)
		return
	}
	h.Render(w, r, h.viewFor(r, r.URL.Query().Get("removed"), r.URL.Query().Get("after"), queryOf(r)))
}

// queryMax bounds what the list is searched for, in characters.
const queryMax = 100

// queryOf is the name searched for on r, trimmed and cut short.
func queryOf(r *http.Request) string {
	q := []rune(strings.TrimSpace(r.URL.Query().Get("q")))
	return string(q[:min(len(q), queryMax)])
}

// viewFor reads the page of organizations after after, with how far the
// removal of removed (the one just asked for, if any) got.
func (h *handler) viewFor(r *http.Request, removed, after, query string) *View {
	// How far the removal just asked for got, read before the list
	// starts any removal under way again (so the line shows where it
	// stood when the page was asked for).
	var asked *store.OrgDelete
	if org := removed; org != "" {
		if db := h.Deletes(); db != nil {
			ctx, cancel := context.WithTimeout(r.Context(), Wait)
			if d, found, err := db.OrgDeleteOf(ctx, org); err == nil && found {
				asked = &d
				// A deletion that is due, or stopped partway (its copy
				// stopped), goes on, as on the repository's page.
				if DueNow(d, h.Now()) {
					h.KickDeletes()
				}
			}
			cancel()
		}
	}
	v := h.list(r.Context(), after, query)
	if asked != nil {
		v.Removing = asked
		v.RemovingLater = asked.Finished.IsZero() && asked.Due.After(h.Now())
		v.RemovingCheck = asked.Reason == store.OrgDeleteUninstalled
		v.RemovingNoHost = asked.Host == "" && asked.Finished.IsZero()
	}
	return v
}

// list reads the page of organizations after after.
func (h *handler) list(ctx context.Context, after, query string) *View {
	v := &View{Off: h.Off(), After: after, Query: query, NewCap: h.Caps().NewOrgsPerDay(), CanFillHost: h.Host() != ""}
	db := h.List()
	if db == nil {
		v.NoDB = true
		return v
	}
	ctx, cancel := context.WithTimeout(ctx, pagewait.For(Wait))
	defer cancel()
	now := h.Now()
	if n, err := db.NewOrgsOn(ctx, now); err != nil {
		h.Log.Warn("admin page: couldn't count today's new organizations", "err", err)
		v.NewUnread = true
	} else {
		v.NewToday = n
	}
	rows, more, err := h.rowsFor(ctx, db, v, after)
	if err != nil {
		h.Log.Warn("admin page: couldn't list the organizations", "err", err)
		v.Unread = true
		return v
	}
	if more && len(rows) > 0 {
		v.Next = rows[len(rows)-1].Org
	}
	names := make([]string, len(rows))
	for i, o := range rows {
		names[i] = o.Org
	}
	var use map[string]orglimits.Counts
	if rd := h.Use(); rd != nil && len(names) > 0 {
		if use, err = rd.OrgUse(ctx, names, now); err != nil {
			h.Log.Warn("admin page: couldn't count the organizations' use of the limits; left out", "err", err)
			v.UseUnread = true
		}
	}
	agents, err := db.AgentsByOrg(ctx, names, now)
	if err != nil {
		h.Log.Warn("admin page: couldn't count the agents with a claim; left out", "err", err)
		v.AgentsUnread = true
	}
	// Removals under way, in one read for the page; one that can't be
	// read leaves Remove showing (pressing it again changes nothing).
	var dels map[string]store.OrgDelete
	if od := h.Deletes(); od != nil && len(names) > 0 {
		if dels, err = od.OrgDeletesOf(ctx, names); err != nil {
			h.Log.Warn("admin page: couldn't read the removals under way; left out", "err", err)
		}
	}
	caps := h.Caps()
	kick := false
	for _, o := range rows {
		row := Org{Org: o.Org, Repos: o.Repos, Agents: agents[o.Org], Added: o.Added}
		if d, ok := dels[o.Org]; ok {
			row.Removing, _ = RemoveState(d, true, false, v.CanFillHost, now)
			kick = kick || DueNow(d, now)
		}
		for _, n := range orglimits.NearOf(caps, o.Org, use[o.Org]) {
			row.Near = append(row.Near, n.Text())
		}
		v.Rows = append(v.Rows, row)
	}
	if kick {
		// Intended on every load while one is due or under way: one that
		// stopped partway (its copy stopped) goes on, and one due after an
		// uninstall gets its check with the code host. It's cheap: the
		// runner's compare-and-swap lets only one run at a time, and a
		// load while it runs does nothing more.
		h.KickDeletes()
	}
	return v
}

// rowsFor reads the page of organizations after after, or, for a search
// (v.Query), the ones whose name holds it. A store that can't search
// lists the page as if nothing was searched for.
func (h *handler) rowsFor(ctx context.Context, db ListStore, v *View, after string) ([]store.OrgRow, bool, error) {
	if sdb, ok := db.(SearchStore); ok {
		v.CanSearch = true
		if v.Query != "" {
			rows, err := sdb.OrgsSearch(ctx, v.Query, PageSize)
			return rows, false, err
		}
	}
	return db.OrgsPage(ctx, after, PageSize)
}

// RemoveState says how the Remove of an organization stands, from its saved
// deletion d (found says there is one; unread says the saved deletions
// couldn't be read): removing, its removal is under way or about to start,
// so Remove isn't offered; hostKept, a deletion saved for it knows its code
// host, and Remove keeps that host (store.AskOrgDelete), so its projects
// and its repositories' settings go too, even on a server not connected to
// its code host. Unread sets hostKept: the confirmation then never says
// they stay when they may go. canFillHost: this server knows its code host,
// so a removal without it keeps Remove (pressing it finishes the removal).
func RemoveState(d store.OrgDelete, found, unread, canFillHost bool, now time.Time) (removing, hostKept bool) {
	if unread {
		return false, true
	}
	if !found {
		return false, false
	}
	return Removing(d, now) && !(d.Host == "" && canFillHost), d.Host != ""
}

// Removing says d is under way, or asked for and about to start. One
// after an uninstall shows as removing only once it started: until the
// code host confirms again that the App reaches none of its repositories,
// it may still be called off, so its row shows it as waiting, with Remove,
// as before its day. One finished isn't either.
func Removing(d store.OrgDelete, now time.Time) bool {
	return d.Deleting() || (d.Reason != store.OrgDeleteUninstalled && DueNow(d, now))
}

// DueNow says d is due and not finished: the runner should be started for
// it (to go on, to start, or to check with the code host first).
func DueNow(d store.OrgDelete, now time.Time) bool {
	return d.Finished.IsZero() && !d.Due.After(now)
}

// remove is POST /admin/remove: "Remove" on a workspace's page, after it
// asked. It needs the person signed in on the page, a sign-in from the
// last FreshFor (else a new sign-in, coming back to the workspace's page,
// with nothing done) and a reason, and writes a line in the operator's
// log. It starts deleting the organization's data as "Delete this
// organization's data" does (#1906): sealed secrets first, in batches,
// apart from the request. Nothing on the code host changes.
func (h *handler) remove(w http.ResponseWriter, r *http.Request) {
	if !h.IsAdmin(r) {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	org := strings.ToLower(strings.TrimSpace(r.PostFormValue("org")))
	db := h.Deletes()
	fail := func(status int, problem string) {
		v := h.list(r.Context(), "", "")
		v.Problem = problem
		w.Header().Set("Cache-Control", "no-store") // before WriteHeader, or it is lost
		if !h.IsHX(r) {
			// htmx swaps in only a 2xx answer: the problem is said in the block.
			w.WriteHeader(status)
		}
		h.Render(w, r, v)
	}
	login := h.Login(r)
	switch {
	case login == "":
		fail(http.StatusForbidden, "Removing a workspace's data needs you signed in on this page. Sign in, then press Remove again.")
		return
	case db == nil:
		fail(http.StatusServiceUnavailable, "Removing an organization needs Mergepace's database, and this server has none.")
		return
	case org == "" || strings.ContainsAny(org, "/ \t\r\n"):
		fail(http.StatusBadRequest, "Pick an organization from the list, then press Remove.")
		return
	case !Fresh(h.SignedInAt(r), h.Now()):
		// Nothing is done: the press goes to a new sign-in, which comes
		// back to the workspace's page to press Remove again.
		GoTo(w, r, h.IsHX(r), h.SignInAgain(WorkspaceLink(org)))
		return
	}
	why := ReasonText(ActReasons, r.PostFormValue("why"))
	if why == "" {
		fail(http.StatusBadRequest, "Pick why you remove "+org+", then press Remove again. Nothing was deleted.")
		return
	}
	host := h.Host()
	ctx, cancel := context.WithTimeout(r.Context(), Wait)
	defer cancel()
	// Its account ID, so its projects go too: the one recorded when its
	// repositories were taken on (#2052), when every one of them records
	// the same. Else one recorded before (an uninstall, the owner's own
	// deletion) is kept, or its projects stay.
	ask := store.OrgDelete{Org: org, Host: host, By: login}
	if ow := h.Owners(); ow != nil && host != "" {
		got, err := ow.OwnerIDOf(ctx, org)
		if err != nil {
			h.Log.Warn("admin page: reading an organization's account ID", "org", org, "err", err)
			fail(http.StatusServiceUnavailable, "Mergepace couldn't start removing "+org+" just now. Nothing was deleted: press Remove again in a minute.")
			return
		}
		if id, ok := got.Owner(); ok {
			ask.OwnerID = strconv.FormatInt(id, 10)
		}
	}
	d, err := db.AskOrgDelete(ctx, ask, h.Now())
	if err != nil {
		h.Log.Warn("admin page: asking to delete an organization's data", "org", org, "err", err)
		fail(http.StatusServiceUnavailable, "Mergepace couldn't start removing "+org+" just now. Nothing was deleted: press Remove again in a minute.")
		return
	}
	h.Log.Info("admin page: organization removal asked", "org", d.Org, "by", login)
	h.logAct(ctx, store.OperatorAct{At: h.Now(), By: login, Owner: d.Org, What: "Removed the workspace's data", Why: why})
	h.KickDeletes()
	if h.IsHX(r) {
		h.Render(w, r, h.viewFor(r, d.Org, "", ""))
		return
	}
	http.Redirect(w, r, "/admin/workspaces?removed="+url.QueryEscape(d.Org), http.StatusSeeOther)
}

// logAct writes act in the operator's log; the removal goes on when it
// can't (a log line is never a reason to stop a deletion halfway).
func (h *handler) logAct(ctx context.Context, act store.OperatorAct) {
	var acts ActLog
	if h.Acts != nil {
		acts = h.Acts()
	}
	if acts == nil {
		h.Log.Warn("admin page: no operator log on this server, so the removal has no line in it", "org", act.Owner)
		return
	}
	if _, err := acts.LogOperatorAct(ctx, act); err != nil {
		h.Log.Warn("admin page: the removal started but its log line wasn't saved", "org", act.Owner, "err", err)
	}
}
