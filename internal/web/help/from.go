package help

// Help from Mergepace (docs/design/operator/README.md, "Screens", "What an
// operator may do"; mockup Customer.dc.html; #865): GET
// /help-from-mergepace lists, for each workspace the signed-in person is an
// admin of, what the operator did there: when, what and why, from the
// operator log. Who is an admin is asked on every open (AdminOf), and
// anyone else sees no sign that there is anything: a workspace they aren't
// an admin of is left out as one that doesn't exist. A line never names
// the operator, and a line about a report says only that a report was
// answered (or closed), never whose it is or what it says. It works with
// reports off too; with them on, it also links to the person's reports.

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// PageFrom is Help from Mergepace (View.From).
const PageFrom = "from"

// FromPath is the page's address.
const FromPath = "/help-from-mergepace"

// ActStore reads what operators did in one workspace; store.DB is the
// PostgreSQL one.
type ActStore interface {
	WorkspaceActs(ctx context.Context, owner string, before int64, limit int) ([]store.WorkspaceAct, error)
}

var _ ActStore = (*store.DB)(nil)

// Admins is the answer of Deps.AdminOf: the workspaces (owners, lower
// case) the person is an admin of now, by name, at most WorkspacesMax.
// Unchecked says some couldn't be checked just now: they are left out
// (fail closed), and the page says to reload.
type Admins struct {
	Owners    []string
	Unchecked bool
}

// WorkspacesMax is the most workspaces the page checks and lists.
const WorkspacesMax = 20

// actsPage is how many lines a workspace shows at once.
const actsPage = 20

// FromView is the page: the person's workspaces with what was done there.
type FromView struct {
	Workspaces []FromWorkspace
	// None says the person is an admin of no workspace (that could be
	// checked); Unchecked that some couldn't be checked just now.
	None      bool
	Unchecked bool
	// Reports is the link to the person's reports ("" while reports are
	// off).
	Reports string
}

// FromWorkspace is one workspace's lines, newest first.
type FromWorkspace struct {
	Name     string
	Title    string
	Timeline ui.Timeline
	// Empty is the one line said when nothing was done; Unread that the
	// lines couldn't be read just now.
	Empty  string
	Unread bool
	// Older is the link to the lines before these; Newer back to the
	// newest (on an older page). "" for none.
	Older, Newer string
}

// fromPage is GET /help-from-mergepace. ?workspace= and ?before= page one
// workspace's older lines; a workspace the person isn't an admin of is
// ignored, as one that doesn't exist.
func (h *handler) fromPage(w http.ResponseWriter, r *http.Request) {
	head := ui.PageHead{Title: "Help from Mergepace", Line: "Everything " + h.actor() + " did in the workspaces you're an admin of, and why."}
	if _, id := h.person(r); id <= 0 {
		if h.SignIn == nil {
			h.NotFound(w, r)
			return
		}
		head.Line = "Sign in to see what " + h.actor() + " did in the workspaces you're an admin of."
		h.render(w, r, &View{Page: PageSignIn, Head: head, SignIn: h.SignIn(FromPath)})
		return
	}
	ctx, cancel := h.ctx(r)
	defer cancel()
	v := &FromView{}
	if h.store() != nil {
		v.Reports = "/support"
	}
	admins := Admins{}
	if h.AdminOf != nil {
		admins = h.AdminOf(ctx, r)
	}
	v.Unchecked = admins.Unchecked
	owners := admins.Owners[:min(len(admins.Owners), WorkspacesMax)]
	v.None = len(owners) == 0 && !v.Unchecked
	only := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("workspace")))
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	for _, owner := range owners {
		if only != "" && owner != only {
			continue
		}
		b := int64(0)
		if owner == only {
			b = before
		}
		v.Workspaces = append(v.Workspaces, h.workspaceActs(ctx, owner, b))
	}
	if only != "" && len(v.Workspaces) == 0 {
		// Not one of theirs: the page as it is for them.
		http.Redirect(w, r, FromPath, http.StatusSeeOther)
		return
	}
	h.render(w, r, &View{Page: PageFrom, Head: head, From: v})
}

// workspaceActs reads one page of owner's lines below before (0: the
// newest) and words them.
func (h *handler) workspaceActs(ctx context.Context, owner string, before int64) FromWorkspace {
	ws := FromWorkspace{Name: owner, Title: "What " + h.actor() + " did in " + owner}
	if before > 0 {
		ws.Newer = FromPath + "?workspace=" + url.QueryEscape(owner)
	}
	var db ActStore
	if h.Acts != nil {
		db = h.Acts()
	}
	if db == nil {
		ws.Empty = h.nothingDone(owner)
		return ws
	}
	acts, err := db.WorkspaceActs(ctx, owner, before, actsPage+1)
	if err != nil {
		h.Log.Warn("help from mergepace: reading a workspace's lines", "err", err)
		ws.Unread = true
		return ws
	}
	if len(acts) > actsPage {
		acts = acts[:actsPage]
		ws.Older = FromPath + "?workspace=" + url.QueryEscape(owner) + "&before=" + strconv.FormatInt(acts[len(acts)-1].ID, 10)
	}
	for _, a := range acts {
		ws.Timeline.Events = append(ws.Timeline.Events, h.actEvent(a))
	}
	if len(acts) == 0 {
		ws.Empty = h.nothingDone(owner)
	}
	return ws
}

func (h *handler) nothingDone(owner string) string {
	return h.actorStart() + " hasn't done anything in " + owner + "."
}

// reportWhat is what a line about a report says, by what the log wrote:
// never whose report it is or what it says.
var reportWhat = map[string]string{
	"Answered a report": "answered a report",
	"Closed a case":     "closed a report",
	operator.TaskAct:    "made a report a Mergepace task",
}

// actEvent words one line: who did it is always the team, never a login;
// a line about a report keeps only that a report was answered or closed.
func (h *handler) actEvent(a store.WorkspaceAct) ui.Event {
	what, why := strings.TrimSpace(a.What), strings.TrimSpace(a.Why)
	if a.Report {
		what, why = reportWhat[what], ""
		if what == "" {
			what = "worked on a report"
		}
	}
	// The log's words start a sentence ("Asked Mergepace to ..."): here
	// they follow who did it.
	if c, n := utf8.DecodeRuneInString(what); n > 0 && !strings.HasPrefix(what, "Mergepace") {
		what = string(unicode.ToLower(c)) + what[n:]
	}
	e := ui.Event{At: a.At, What: h.actorStart() + " " + strings.TrimSuffix(what, ".") + ".", State: ui.StateDone}
	if why != "" {
		e.Why = "“" + why + "”"
	}
	return e
}

// actor is who did what the lines say, inside a sentence: Mergepace's
// team on the hosted service, else whoever runs the server.
func (h *handler) actor() string {
	if h.Hosted != nil && h.Hosted() {
		return teamName
	}
	return "whoever runs this server"
}

// actorStart is actor at the start of a sentence.
func (h *handler) actorStart() string {
	a := h.actor()
	return strings.ToUpper(a[:1]) + a[1:]
}

// Workspace is one workspace to check: its owner (lower case) and one of
// the person's repositories in it, through which the code host is asked.
type Workspace struct {
	Owner, Repo string
}

// WorkspacesOf groups repos ("owner/name") by owner, by name, with the
// first repository of each (by name): at most WorkspacesMax. A name that
// isn't "owner/name" is left out.
func WorkspacesOf(repos []string) []Workspace {
	first := map[string]string{}
	for _, repo := range repos {
		owner, name, ok := strings.Cut(strings.TrimSpace(repo), "/")
		if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
			continue
		}
		key := strings.ToLower(owner)
		if cur, seen := first[key]; !seen || strings.ToLower(repo) < strings.ToLower(cur) {
			first[key] = repo
		}
	}
	out := make([]Workspace, 0, len(first))
	for owner, repo := range first {
		out = append(out, Workspace{Owner: owner, Repo: repo})
	}
	slices.SortFunc(out, func(a, b Workspace) int { return strings.Compare(a.Owner, b.Owner) })
	return out[:min(len(out), WorkspacesMax)]
}
