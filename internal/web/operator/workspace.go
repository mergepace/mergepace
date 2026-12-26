package operator

import (
	"cmp"
	"context"
	"fmt"
	"html/template"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/admin"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// One workspace, GET /admin/workspace/{name} (docs/design/operator/README.md,
// "Screens", "What an operator may see"): what is stuck, its plan and
// limits, its cases before and what operators did there, and Remove. Saved
// data only: nothing here asks the code host. A repository reads
// "Repository 2", as in its cases; no repository name, task title or pull
// request title is on it. A part that can't be read says so and the rest
// still shows.

// WorkspaceStore is the part of the database the workspace page uses
// beyond Store; store.DB has it. A server whose store lacks it has no
// workspace pages ("not found").
type WorkspaceStore interface {
	OperatorWorkspaceOf(ctx context.Context, owner string) (store.OrgRow, bool, error)
	OperatorWorkspaceCases(ctx context.Context, owner string, open bool, limit int) ([]store.OperatorCase, error)
	OperatorWorkspaceLog(ctx context.Context, owner string, limit int) ([]store.OperatorAct, error)
}

// How much of one workspace's history its page lists.
const (
	beforeShown = 20
	logShown    = 30
)

// WorkspaceView is one workspace's page. Each part has its own "couldn't
// read" flag, so one part that fails leaves the others showing.
type WorkspaceView struct {
	Name string
	// Stuck is the table of what is stuck, from the open cases of stuck
	// work; nil when nothing is. StuckUnread: couldn't be read.
	Stuck       *ui.Table
	StuckUnread bool
	// FixLine says what a press on a safe fix does here; "" when none
	// shows.
	FixLine string
	// Plan is the counts against each cap; nil when unread (PlanUnread).
	Plan       *ui.Table
	PlanLine   string
	PlanUnread bool
	// Before are its closed cases, newest first (BeforeUnread: couldn't
	// be read).
	Before       []ui.Row
	BeforeUnread bool
	// Log is what operators did here (LogUnread: couldn't be read).
	Log       ui.Timeline
	LogUnread bool
	// People are the roles given in Mergepace; nil when this server's
	// store can't list them.
	People *WorkspacePeople
	// Remove is the data it can delete; nil without a database for it.
	Remove *RemoveView
}

// RemoveView is Remove on the page.
type RemoveView struct {
	Org string
	// Removing: its removal is under way, so Remove isn't offered.
	Removing bool
	// NoHost: this server can't tell which projects are the workspace's,
	// so the confirmation says they stay (admin.RemoveState).
	NoHost bool
	// NoSignIn: nobody is signed in on the page, so Remove can't be
	// pressed (it needs a sign-in from the last admin.FreshFor).
	NoSignIn bool
}

// workspaceName is the name in the address, in lower case, as the list
// and the cases use it.
func workspaceName(r *http.Request) string {
	return strings.ToLower(strings.TrimSpace(r.PathValue("name")))
}

// workspace is GET /admin/workspace/{name}.
func (h *handler) workspace(w http.ResponseWriter, r *http.Request) {
	if h.notFound(w, r) {
		return
	}
	name := workspaceName(r)
	db := h.Store()
	if name == "" || db == nil {
		http.NotFound(w, r)
		return
	}
	ws, ok := db.(WorkspaceStore)
	if !ok {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := h.ctx(r)
	defer cancel()
	row, found, err := ws.OperatorWorkspaceOf(ctx, name)
	if err != nil {
		h.Log.Warn("operator page: couldn't read a workspace", "err", err)
		h.show(w, r, http.StatusOK, &View{Page: PageWorkspace, At: workspaceLink(name), Head: ui.PageHead{Title: name}, Unread: true})
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	v := h.workspaceView(ctx, db, ws, row)
	if rv := v.Workspace.Remove; rv != nil {
		rv.NoSignIn = h.Login(r) == ""
	}
	h.show(w, r, http.StatusOK, v)
}

// workspaceView reads each part of the page on its own.
func (h *handler) workspaceView(ctx context.Context, db Store, ws WorkspaceStore, row store.OrgRow) *View {
	now := h.Now()
	wv := &WorkspaceView{Name: row.Org}
	v := &View{Page: PageWorkspace, At: workspaceLink(row.Org), Workspace: wv}
	nums := h.numbers(ctx, db, row.Org)

	open, err := ws.OperatorWorkspaceCases(ctx, row.Org, true, 100)
	if err != nil {
		h.Log.Warn("operator page: couldn't read a workspace's open cases", "err", err)
		wv.StuckUnread = true
	}
	stuck := stuckPlaces(open, nums, now)
	var fixes *fixSet
	if !wv.StuckUnread {
		fixes = h.readFixes(ctx, db, row.Org, now)
	}
	wv.Stuck = stuck.table(fixes, nums, now)
	if wv.Stuck != nil {
		wv.FixLine = fixes.modeLine()
	}
	v.Head = ui.PageHead{Title: row.Org, Line: stuck.line(wv.StuckUnread)}

	h.planPart(ctx, wv, row, now)

	closed, err := ws.OperatorWorkspaceCases(ctx, row.Org, false, beforeShown)
	if err != nil {
		h.Log.Warn("operator page: couldn't read a workspace's closed cases", "err", err)
		wv.BeforeUnread = true
	}
	for _, c := range closed {
		wv.Before = append(wv.Before, ui.Row{
			Title:  plainSentence(c),
			Line:   sourceName(c.Source) + ", closed " + when(c.Closed, now),
			Action: look("Look at it", caseLink(c.ID)),
			ID:     "case-" + strconv.FormatInt(c.ID, 10),
		})
	}

	acts, err := ws.OperatorWorkspaceLog(ctx, row.Org, logShown)
	if err != nil {
		h.Log.Warn("operator page: couldn't read a workspace's log", "err", err)
		wv.LogUnread = true
	}
	wv.Log = ui.Timeline{Events: logEvents(acts)}
	wv.People = h.workspacePeople(ctx, db, row.Org)
	wv.Remove = h.removeView(ctx, row.Org, now)
	return v
}

// plainSentence is sentence without a report's title: that is the
// reporter's own text, which the workspace's page never repeats.
func plainSentence(c store.OperatorCase) string {
	if c.Source == operator.Report {
		c.Title = ""
	}
	return sentence(c)
}

// stuckSet is the stuck places of one workspace, the longest first.
type stuckSet []stuckPlace

type stuckPlace struct {
	// repo and ref are the stuck thing, to find its fix; never shown.
	repo, ref   string
	where, what string
	since       time.Time
	for_        time.Duration
}

// stuckPlaces lists the places of the open stuck-work cases: where
// (numbered), what waits (the cause in words) and since when.
func stuckPlaces(cases []store.OperatorCase, nums repoNumbers, now time.Time) stuckSet {
	var out stuckSet
	for _, c := range cases {
		if c.Source != operator.Stuck {
			continue
		}
		for _, p := range c.Places {
			out = append(out, stuckPlace{repo: p.Repo, ref: p.Ref, where: nums.name(p.Repo), what: recovery.Words(c.Cause), since: p.Since, for_: max(now.Sub(p.Since), 0)})
		}
	}
	// The longest first; a stable order for equal ones.
	slices.SortStableFunc(out, func(a, b stuckPlace) int {
		if c := cmp.Compare(b.for_, a.for_); c != 0 {
			return c
		}
		return strings.Compare(a.where, b.where)
	})
	return out
}

// capital is s with its first letter in upper case, for a table cell.
func capital(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// line is the page head's one sentence: running, or what is stuck and for
// how long.
func (s stuckSet) line(unread bool) string {
	switch {
	case unread:
		return "Mergepace couldn't read what is stuck just now. Reload in a minute."
	case len(s) == 0:
		return "Running. Nothing is stuck."
	}
	l := fmt.Sprintf("Stuck: %s in %s, for %s.", s[0].what, s[0].where, duration(s[0].for_))
	if n := len(s) - 1; n > 0 {
		l += fmt.Sprintf(" %d more %s.", n, plural(n, "place", "places"))
	}
	return l
}

// table is what is stuck, with each thing's safe fix when fixes is
// given; a fix on offer that no stuck thing here is for gets its own row.
func (s stuckSet) table(fixes *fixSet, nums repoNumbers, now time.Time) *ui.Table {
	var extra []store.OperatorFix
	if fixes != nil {
		extra = fixes.unplaced(s)
	}
	if len(s) == 0 && len(extra) == 0 {
		return nil
	}
	t := &ui.Table{Label: "What is stuck", Head: []string{"Where", "What waits", "For"}, RowHead: true, Stack: true}
	if fixes != nil {
		t.Head = append(t.Head, "Safe fix")
	}
	for _, p := range s {
		row := []template.HTML{ui.CellBold(p.where), ui.CellText(capital(p.what)), ui.CellText(duration(p.for_))}
		if fixes != nil {
			row = append(row, fixes.cell(p.repo, p.ref, p.where, 0))
		}
		t.Rows = append(t.Rows, row)
	}
	for _, f := range extra {
		where := nums.name(f.Repo)
		t.Rows = append(t.Rows, []template.HTML{ui.CellBold(where), ui.CellText("Stuck work with a safe fix"), ui.CellText(duration(max(now.Sub(f.Offered), 0))),
			fixCellHTML(fixCellOf(f, where, fixes.mayRun[strings.ToLower(f.Repo)], 0, now))})
	}
	return t
}

// duration says how long, in plain words ("4 hours").
func duration(d time.Duration) string {
	n := func(n int, one string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %ss", n, one)
	}
	switch {
	case d < time.Minute:
		return "under a minute"
	case d < time.Hour:
		return n(int(d.Minutes()), "minute")
	case d < 48*time.Hour:
		return n(int(d.Hours()), "hour")
	}
	return n(int(d.Hours()/24), "day")
}

// limitNames are the caps' names as the page words them.
var limitNames = map[orglimits.Kind]string{
	orglimits.Repositories: "Repositories",
	orglimits.Keys:         "Agent keys",
	orglimits.Launchers:    "Launchers",
	orglimits.WaitingSlots: "Waiting worker slots",
}

// planPart fills in the counts against each cap, as /admin/workspaces
// works them out (orglimits.NearKinds, OrgUse).
func (h *handler) planPart(ctx context.Context, wv *WorkspaceView, row store.OrgRow, now time.Time) {
	var rd admin.UseReader
	if h.Use != nil {
		rd = h.Use()
	}
	if rd == nil || h.Caps == nil {
		wv.PlanUnread = true
		return
	}
	use, err := rd.OrgUse(ctx, []string{row.Org}, now)
	if err != nil {
		h.Log.Warn("operator page: couldn't count a workspace's use of the limits", "err", err)
		wv.PlanUnread = true
		return
	}
	caps := h.Caps()
	t := &ui.Table{Label: "Use of each limit", Head: []string{"Limit", "Used", "Allowed", "Near it"}, RowHead: true, Stack: true, Num: []int{1, 2}}
	for _, k := range orglimits.NearKinds {
		limit, used := caps.Cap(row.Org, k), use[row.Org][k]
		allowed, near := "No limit", "No"
		if limit > 0 {
			allowed = orglimits.Thousands(limit)
			if orglimits.AtLeast80(used, limit) {
				near = "Yes"
			}
		}
		t.Rows = append(t.Rows, []template.HTML{ui.CellBold(limitNames[k]), ui.CellText(orglimits.Thousands(used)), ui.CellText(allowed), ui.CellText(near)})
	}
	wv.Plan = t
	wv.PlanLine = fmt.Sprintf("%d %s. Added %s.", row.Repos, plural(row.Repos, "repository", "repositories"), when(row.Added, now))
}

// removeView is Remove: none without a database that can delete, and not
// offered while a removal is under way.
func (h *handler) removeView(ctx context.Context, org string, now time.Time) *RemoveView {
	if h.Deletes == nil {
		return nil
	}
	db := h.Deletes()
	if db == nil {
		return nil
	}
	canFill := h.Host != nil && h.Host() != ""
	d, found, err := db.OrgDeleteOf(ctx, org)
	if err != nil {
		h.Log.Warn("operator page: couldn't read a workspace's removal", "err", err)
	}
	removing, hostKept := admin.RemoveState(d, found, err != nil, canFill, now)
	return &RemoveView{Org: org, Removing: removing, NoHost: !canFill && !hostKept}
}

// workspaceLink is where a workspace's page is.
func workspaceLink(owner string) string { return admin.WorkspaceLink(owner) }
