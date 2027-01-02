package web

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Home on the shared page snapshot (#6053, #6045): each repository's row
// on All repositories (its numbers and "Needs you" lines) is saved per
// repository as page "home" (page_snaps), so a copy with nothing in memory
// (a deploy, another copy) shows the saved rows at once, "updated 3
// minutes ago", and reads them again behind them. What decides where a
// person goes (the first run, Set up) is never taken from here: it keeps
// using its own facts. Nothing here reads the git host: a row is built
// from what the router already holds (orgSnapshotRow).
const (
	homeFresh    = 5 * time.Minute
	homeMaxAge   = 10 * time.Minute
	homeTimeout  = 30 * time.Second
	homeCoalesce = 10 * time.Second
)

// homeRowData is one repository's saved row. Only what orgSnapshotRow
// works out: what depends on who looks (alerts, conflicts, usage, looser
// changes) and the 7-day report are added on every visit and never saved.
type homeRowData struct {
	Name, Link, Going, Tone, Agents, Needs, Setup, SetupLink string
	Red, HasData                                             bool
	NeedsN, AgentsN, SetupTodo                               int
	SetupUnread                                              bool
	Lines                                                    []homeNeed
}

// homeNeed is one saved "Needs you" line.
type homeNeed struct {
	Text, Link string
	Red        bool
}

// homeSnap is Home's page snapshot.
var homeSnap = &snapPage[homeRowData]{
	page:     "home",
	job:      "home-rows",
	fresh:    homeFresh,
	maxAge:   homeMaxAge,
	timeout:  homeTimeout,
	coalesce: homeCoalesce,
	cache:    func(s *Server) *snapCache[homeRowData] { return &s.orgLast.snap },
	read: func(s *Server, ctx context.Context, repo string) (homeRowData, bool) {
		row, needs, _ := s.orgRowFor(ctx, repo)
		return homeDataOf(row, needs), false
	},
	// A row with no numbers (nothing held yet) would replace a good one.
	keep:   func(d homeRowData) bool { return d.HasData },
	encode: encodeHome,
	decode: decodeHome,
}

func homeDataOf(row orgRow, needs []orgNeed) homeRowData {
	d := homeRowData{Name: row.Name, Link: row.Link, Going: row.Going, Tone: row.Tone, Agents: row.Agents,
		Needs: row.Needs, Setup: row.Setup, SetupLink: row.SetupLink, Red: row.red, HasData: row.hasData,
		NeedsN: row.needs, AgentsN: row.agents, SetupTodo: row.setupTodo, SetupUnread: row.setupUnread}
	for _, n := range needs {
		d.Lines = append(d.Lines, homeNeed{n.Text, n.Link, n.red})
	}
	return d
}

// rowAndNeeds is d as orgRowFor's answer for repo.
func (d homeRowData) rowAndNeeds(repo string) (orgRow, []orgNeed) {
	row := orgBlankRow(repo)
	row.Going, row.Tone, row.Agents, row.Needs, row.Setup, row.SetupLink = d.Going, d.Tone, d.Agents, d.Needs, d.Setup, d.SetupLink
	row.red, row.hasData, row.needs, row.agents, row.setupTodo = d.Red, d.HasData, d.NeedsN, d.AgentsN, d.SetupTodo
	row.setupUnread = d.SetupUnread
	var needs []orgNeed
	for _, n := range d.Lines {
		needs = append(needs, orgNeed{Text: n.Text, Link: n.Link, red: n.Red})
	}
	return row, needs
}

// homeGob encodes and decodes the saved data (snapGob).
var homeGob = newSnapGob[homeRowData]()

var (
	encodeHome = homeGob.encode
	decodeHome = homeGob.decode
)

// homeRows builds each repository's row for the visit on r: the router's
// held numbers as ever (orgRowFor). Where this copy has no row for a
// repository yet (a new copy), the saved one stands in for it until the
// read behind it ends, and says so (seeded). Without a saved store it is
// orgRowFor and nothing more.
type homeRows struct {
	s *Server
	r *http.Request
	// updating counts the rows shown from saved data with a read running
	// behind them: the page asks again by itself.
	updating atomic.Int32
}

func (s *Server) homeRowsFor(r *http.Request) *homeRows {
	return &homeRows{s: s, r: r}
}

// visitKey keeps when a visit to All repositories began (oneVisit).
type visitKey struct{}

// oneVisit marks r as one visit that began at now: its "N need you" pill
// and its list both need every repository's row, and the second to ask uses
// the row the first one built (homeRows.build).
func oneVisit(r *http.Request, now time.Time) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), visitKey{}, now))
}

// build is orgForView's build for one repository. A row built since the
// visit began (oneVisit) is used again; without one it is built.
func (h *homeRows) build(ctx context.Context, repo string) (orgRow, []orgNeed, time.Time) {
	s := h.s
	if began, ok := ctx.Value(visitKey{}).(time.Time); ok {
		if k, ok := s.orgLast.get(repo, s.Now()); ok && k.at.After(began) {
			return s.withReport(k.row), k.needs, k.at
		}
	}
	if s.orgLast.snap.Store == nil {
		return s.orgRowFor(ctx, repo)
	}
	res, has := homeSnap.entryFor(s, h.r, repo)
	if has && res.saved && res.d.HasData {
		at := s.Now().Add(-res.age)
		if k, ok := s.orgLast.get(repo, s.Now()); !ok || k.at.Before(at) {
			row, needs := res.d.rowAndNeeds(repo)
			s.orgLast.put(repo, row, needs, at)
		}
		if res.updating {
			h.updating.Add(1)
		}
	}
	return s.orgRowFor(ctx, repo)
}

// orgFor is the whole page's data for the person on r, for the view the
// address asks for (orgViewOf): rows from what is held or saved, never a
// wait for the git host.
func (s *Server) orgFor(ctx context.Context, r *http.Request, repos []string) orgData {
	h := s.homeRowsFor(r)
	o := s.orgForView(ctx, r, repos, orgViewOf(r.URL.Query()), h.build)
	if h.updating.Load() > 0 && o.Refresh == 0 {
		o.Refresh = orgRefreshAfter // swaps the new rows in when the read ends
	}
	return o
}

// WaitHomeReads waits for the reads of Home's rows in flight (tests).
func (s *Server) WaitHomeReads() { s.orgLast.snap.WG.Wait() }

// homeRepos is the repositories Home lists: the person's last list, this
// copy's or the saved one (myRepos: it never makes a page wait for the git
// host, and the repository menu already shows it), read again behind it.
// With none at all it waits no longer than the page frame and answers
// reading (#6276). Opening a repository, and every save, still check
// access themselves.
//
// The page's own second ask (homePartPath) is held until the read of a list
// not confirmed yet ends, at most accessHold (#1650): the names are on screen
// already, and the workspaces follow as soon as the list is read.
func (s *Server) homeRepos(r *http.Request) repoList {
	list := s.repoListOf(r, true)
	if s.Auth == nil || !list.saved || !list.rereading {
		return list
	}
	return repoListRead(s, r, list, homeReadWait(r.URL.Path))
}

// homeReadWait is how long Home waits for the read that confirms the list:
// the page's own second ask keeps accessHold; the first answer waits so
// that, with the frameWait repoListOf has spent, it is homeFirstWait in
// all, so a read that ends in time comes as the full page and nothing
// jumps (#1982).
func homeReadWait(path string) time.Duration {
	if path == homePartPath {
		return accessHold
	}
	return homeFirstWait - frameWait
}

// homeFirstWait is the longest Home's first answer waits in all for the
// read of a saved list (#1982), the frameWait already spent included.
const homeFirstWait = time.Second

// homePartPath is where the page asks for its numbers again (homePart).
const homePartPath = "/home/part"

// homeListAfter is how many seconds Home waits before it asks again while
// the person's list is being read (with nothing shown, or the saved list
// shown): the read takes a few seconds at most.
const homeListAfter = 3

// homeOrg is the page's data for list: orgFor, asking again by itself
// soon while the list shown is the saved one being read again, so a
// repository the read drops leaves the page as soon as it ends.
//
// With sign-in, the saved list may hold repositories the person can no
// longer open, so until this copy's own read of the list ends it shows
// their names only (homeChecking): no row, number or "Needs you" line of
// any of them (fail closed). Without sign-in everyone sees every
// repository the App is installed on, so the rows show as ever.
func (s *Server) homeOrg(ctx context.Context, r *http.Request, list repoList) orgData {
	if list.saved && s.Auth != nil {
		return homeChecking(orgViewOf(r.URL.Query()), list, func(repo string) (crumb, bool) {
			return workspaceKeptIn(ctx, s, repo)
		})
	}
	o := s.orgFor(ctx, r, list.repos)
	if keepOrderAsked(r) {
		keepOrder(&o, list.repos)
	}
	if list.rereading && (o.Refresh == 0 || o.Refresh > homeListAfter) {
		o.Refresh = homeListAfter
	}
	return o
}

// Ask is when the page asks for its numbers again by itself: at once while
// it has only names, since that request is held until the list is read
// (homeRepos), else after Refresh seconds.
func (o orgData) Ask() string {
	if len(o.Checking) > 0 {
		return "load"
	}
	return "load delay:" + strconv.Itoa(o.Refresh) + "s"
}

// homeReading is the page while the person's list is still being read and
// none is saved (a new account): the frame and "Reading your
// repositories…", asking again by itself.
func homeReading(v orgView) orgData {
	return orgData{Reading: true, Refresh: homeListAfter, View: v}
}

// homeChecking is the page while the person's saved list is read again:
// the frame, the saved names (at most orgPageSize, then how many more) and
// how old the list is, asking again by itself. Nothing of a repository but
// its name and link is shown until the read confirms the list.
func homeChecking(v orgView, list repoList, place func(repo string) (crumb, bool)) orgData {
	o := orgData{Updated: list.at, View: v, CheckFailed: !list.rereading, All: len(list.repos)}
	if list.rereading {
		o.Refresh = homeListAfter // a read that failed asks no more: the person may try again
	}
	at := map[string]int{} // a workspace's link: its card
	for i, repo := range list.repos {
		if i == orgPageSize {
			o.Checking = append(o.Checking, orgGroup{Held: true, heldRows: []uiRow{{Title: strconv.Itoa(len(list.repos)-i) + " more"}}})
			break
		}
		ws, known := place(repo)
		if !known {
			// Its workspace isn't known without asking the code host: its row, in a card of its own.
			o.Checking = append(o.Checking, orgGroup{Held: true, heldRows: []uiRow{checkRow(repo, repo, !o.CheckFailed)}})
			continue
		}
		n, ok := at[ws.Link]
		if !ok {
			n = len(o.Checking)
			at[ws.Link] = n
			o.Checking = append(o.Checking, orgGroup{Held: true, Name: ws.Text, Link: ws.Link, failed: o.CheckFailed})
		}
		short := repo[strings.IndexByte(repo, '/')+1:] // as the full card names it (Short)
		o.Checking[n].heldRows = append(o.Checking[n].heldRows, checkRow(repo, short, !o.CheckFailed))
	}
	return o
}

// keepOrder puts o's workspaces and their repositories in the order of
// repos, the saved list a waiting page showed (homeChecking), so the full
// page that takes its place moves nothing (#1982). The next visit sorts
// as ever: needs you most first.
func keepOrder(o *orgData, repos []string) {
	at := make(map[string]int, len(repos))
	for i, repo := range repos {
		at[strings.ToLower(repo)] = i
	}
	first := func(g orgGroup) int {
		n := len(repos)
		for _, r := range g.Rows {
			if i, ok := at[strings.ToLower(r.Name)]; ok {
				n = min(n, i)
			}
		}
		return n
	}
	slices.SortStableFunc(o.Groups, func(a, b orgGroup) int { return first(a) - first(b) })
	for i := range o.Groups {
		o.Groups[i].order = at
	}
	o.Kept = true
}

// keepOrderAsked says whether r is the ask of a page that showed the saved
// list while it was checked (AskHref), whose answer keeps that order.
func keepOrderAsked(r *http.Request) bool {
	return r.URL.Path == homePartPath && r.URL.Query().Get(keepOrderParam) == keepOrderValue
}

// keepOrderParam=keepOrderValue is how a waiting page's ask says to keep its order.
const keepOrderParam, keepOrderValue = "order", "saved"

// AskHref is where the page asks for its numbers again: PartHref, keeping
// the order of the saved list while it is checked or was (keepOrder).
func (o orgData) AskHref() string {
	h := o.View.PartHref()
	if len(o.Checking) == 0 && !o.Kept {
		return h
	}
	sep := "?"
	if strings.Contains(h, "?") {
		sep = "&"
	}
	return h + sep + keepOrderParam + "=" + keepOrderValue
}

// homeStale marks repo's saved row out of date when an event changed it (a
// merge, a claim, a setting saved), so it is read again from what the router
// holds with no visit needed first. Many events in a burst make one read
// (coalesce), and nothing here reads the git host. Without a saved store
// there is nothing to refresh.
func (s *Server) homeStale(repo string) {
	if s.orgLast.snap.Store == nil {
		return
	}
	homeSnap.stale(s, repo)
}

// checkRow is a repository's row while the list is checked: its name (title)
// as a link, and short shapes (hidden from screen readers) where its agents
// and its state come. A failed read has no shapes: nothing is coming.
func checkRow(repo, title string, waiting bool) uiRow {
	r := uiRow{Title: title, Href: repoPath(repo)}
	if waiting {
		// Each shape holds one blank letter, so it is as tall as the text
		// that takes its place and nothing moves when it comes (#1982).
		r.LineHTML = `<span class="skel skel-line short" aria-hidden="true">&nbsp;</span>`
		r.Pill = &uiPill{Text: "\u00a0", Tone: "skel"}
	}
	return r
}
