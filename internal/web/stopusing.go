package web

// "Stop using Mergepace" (#1022; trust design, section 5): one page, for a
// repository's admins, that lists what Mergepace left on the code host and
// removes what it may remove, in order. Before anything else it pauses
// everything, until someone resumes, so nothing new merges, starts or is
// handed out while it works. Then:
//  1. its required check, first, so pull requests never wait for a check
//     that won't come;
//  2. the status issue (closed; while the pause lasts it isn't reopened);
//  3. the task label, only when Mergepace made it (its name is the task
//     label and its description exactly Mergepace's: a changed one is kept,
//     fail closed) and no open issue or pull request carries it;
//  4. launchers and their sealed secrets;
//  5. the repository's access keys.
// Once every step is done, the repository's place in its organization's
// cap of repositories is freed (org_limits repositories).
// Each step that is done is left as it is when the page is used again, so
// pressing it again after a failure finishes the rest. What it can't remove
// (a task label it kept, workflow files and CI secrets the person added,
// a vendor's own schedule, computers running mergepace work) is listed with
// one link each. Repositories aren't in projects on this server's pages
// yet, so there is nothing to unlink.

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/web/admin"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// leaveView is what the Stop using Mergepace page shows.
type leaveView struct {
	// CanEdit: the person is one of the repository's admins.
	CanEdit bool
	// Done is set once the button was pressed: each step's outcome.
	Done []leaveStep
	// Failed: a step failed, so the ones after it weren't tried.
	Failed bool
	// Plan is what pressing the button does here, only what exists in this
	// repository (set by renderStop before the button is pressed); Keys and
	// Launchers are how many access keys and launchers it removes.
	Plan      []string
	Keys      int
	Launchers int
	// KeysUnread and LaunchersUnread: Mergepace couldn't read them, so
	// there's no count; the press still removes them, so they count as had
	// (fail closed).
	KeysUnread      bool
	LaunchersUnread bool
	// Left is what Mergepace can't remove, one link each.
	Left []leaveLeft
	// Org is "Delete this organization's data", for those who may.
	Org *orgDeleteView
	// Owner is the repository's owner, as in its name; NoApp: the server
	// has no GitHub App, so there's no app to uninstall once stopped;
	// LeaveNext, with NoApp, is the one next action to leave for good;
	// AdminRemove, with NoApp, is Remove for Owner, as on /admin, for
	// whoever runs the server when the page offers no button of its own
	// (renderStop sets all four).
	Owner       string
	NoApp       bool
	LeaveNext   leaveNext
	AdminRemove *adminRemoveView
}

// adminRemoveView is /admin's Remove for one owner, on the Stop using
// page: /admin's list is paged, so the owner's row may not be on its first
// page (#2368).
type adminRemoveView struct {
	Owner string
	// Projects says whether the owner's projects and its repositories'
	// settings go too: projectsGo when Mergepace knows the owner's code
	// host (this server's, or one an earlier removal saved,
	// store.AskOrgDelete), projectsStay when it doesn't, projectsMaybe
	// when what was saved couldn't be read.
	Projects string
	// Removing: the owner's removal is under way (or asked and about to
	// start), as /admin's row says it: Done rows of about Total (shown once
	// HasTotal). NoHost: it started without its code host, so its projects
	// and its repositories' settings stay; CanFillHost: this server knows
	// its code host, so pressing Remove again gives it.
	Removing            bool
	Done, Total         int64
	HasTotal            bool
	NoHost, CanFillHost bool
	// Finished is when the owner's last removal ended (zero if none):
	// pressing Remove again deletes what Mergepace saved since.
	Finished time.Time
	// Unread: whether a removal is under way couldn't be read just now.
	Unread bool
	// Reasons are why Remove is pressed, one to pick (admin.ActReasons).
	Reasons []admin.Reason
}

// adminRemoveView's Projects.
const (
	projectsGo    = "go"
	projectsStay  = "stay"
	projectsMaybe = "maybe"
)

// leaveNext is what "Done" points to on a server without the GitHub App,
// one next action each.
type leaveNext string

const (
	// leaveAsk: ask whoever runs the server, with no server path.
	leaveAsk leaveNext = "ask"
	// leaveAdmin: the reader runs the server, so Remove for the owner, as
	// on /admin, on the page (adminRemoveView).
	leaveAdmin leaveNext = "admin"
	// leaveNoDB: the reader runs the server, which has no database, so
	// there's no Remove: what Mergepace keeps goes when it restarts, and
	// claims kept in a state file (serve -state) when they expire.
	leaveNoDB leaveNext = "nodb"
	// leaveDelete: the page offers "Delete this organization's data".
	leaveDelete leaveNext = "delete"
	// leaveDeleting: that deletion is already under way.
	leaveDeleting leaveNext = "deleting"
)

// leaveNextFor picks leaveNext: the button on the page first, then, for
// whoever runs the server, Remove (with a database, db) or restarting it
// (without), else asking them.
func leaveNextFor(org *orgDeleteView, admin, db bool) leaveNext {
	switch {
	case org != nil && org.Refused == "" && org.Deleting:
		return leaveDeleting
	case org != nil && org.Refused == "" && !org.Unread:
		return leaveDelete
	case admin && db:
		return leaveAdmin
	case admin:
		return leaveNoDB
	}
	return leaveAsk
}

// leaveStep is one step's outcome.
type leaveStep struct {
	Title string
	Text  string
	OK    bool
	// labelGone: the task label step left no task label behind.
	labelGone bool
}

// leaveLeft is one thing a person removes by hand.
type leaveLeft struct {
	What, Link, Href string
	// key names the entry, so a step can remove it without relying on its
	// position.
	key string
}

// leftTaskLabel is the key of the task label's entry in stopLeft.
const leftTaskLabel = "task-label"

// stopIssueBody is the status issue's body when Mergepace stops.
const stopIssueBody = "**Mergepace was stopped on this repository.** This issue is closed and no longer kept up to date.\n\n**Next:** nothing to do. To get it again, start Mergepace on this repository."

// stopPage is GET /r/{owner}/{name}/stop, the old address of a panel of
// Settings.
func (s *Server) stopPage(w http.ResponseWriter, r *http.Request) {
	if repo, ok := s.pathRepo(w, r); ok {
		settingsMovedTo(w, r, settingsAt(repo, "leave"))
	}
}

// leavePage is what that panel shows before anything is pressed.
func leavePage(ctx context.Context, s *Server, r *http.Request, repo string) pageData {
	v := &leaveView{CanEdit: s.canEdit(ctx, r, repo), Left: s.stopLeft(repo)}
	if panelWaits(r) {
		v.Org = s.orgDeleteFor(ctx, r, repo)
	} else {
		ctx = withKeptHost(ctx)
	}
	return stopData(ctx, s, r, repo, v, "")
}

// stopUsing is POST /r/{owner}/{name}/stop: the button. Admins only, asked
// fresh (fail closed).
func (s *Server) stopUsing(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	w.Header().Set("Cache-Control", "no-store")
	if r.PostFormValue("delete") == "org" {
		s.deleteOrgData(w, r, repo)
		return
	}
	v := &leaveView{Left: s.stopLeft(repo), Org: s.orgDeleteFor(r.Context(), r, repo)}
	if ok, problem := s.mayEdit(r.Context(), r, repo); !ok {
		code, msg := http.StatusForbidden, "Only the repository's admins can stop Mergepace here. Ask one of them."
		if problem != "" {
			code, msg = http.StatusServiceUnavailable, problem
		}
		stopStatus(w, r, code)
		s.renderStop(w, r, repo, v, msg)
		return
	}
	v.CanEdit = true
	login, id := s.userID(r)
	who := pagePauseBy(login)
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	for _, step := range []func(context.Context, string, string, int64) leaveStep{s.stopPause, s.stopCheck, s.stopIssue, s.stopLabel, s.stopLaunchers, s.stopKeys} {
		st := step(ctx, repo, who, id)
		v.Done = append(v.Done, st)
		if st.labelGone {
			v.Left = slices.DeleteFunc(v.Left, func(l leaveLeft) bool { return l.key == leftTaskLabel })
		}
		if !st.OK {
			v.Failed = true
			break
		}
	}
	if !v.Failed {
		// Its place on this server is free for another of the
		// organization's repositories (org_limits repositories) until
		// someone uses Mergepace here again.
		if err := s.freeRepo(ctx, repo); err != nil {
			s.Log.Warn("stop using: couldn't free the repository's place", "repo", repo, "err", err)
			v.Done = append(v.Done, leaveStep{Title: "Free its place on this server",
				Text: "Mergepace couldn't give this repository's place back just now. Everything above is done: press Stop using Mergepace again in a minute to finish."})
			v.Failed = true
		}
	}
	s.Log.Info("stop using Mergepace", "repo", repo, "by", who, "finished", !v.Failed)
	if v.Failed {
		stopStatus(w, r, http.StatusUnprocessableEntity)
	}
	s.renderStop(w, r, repo, v, "")
}

// renderStop answers a press: with script the part it was pressed in, else
// Settings with the panel open.
func (s *Server) renderStop(w http.ResponseWriter, r *http.Request, repo string, v *leaveView, problem string) {
	d := stopData(r.Context(), s, r, repo, v, problem)
	if s.renderHX(w, r, "stopusing", "stopblock", d) {
		return
	}
	settingsAgain(s, w, r, repo, "leave", panels.Result{}, drawn(s, &ui.Panel{ID: "leave"}, "stopusing", "stopblock", d))
}

// stopData is v filled for the part's template.
func stopData(ctx context.Context, s *Server, r *http.Request, repo string, v *leaveView, problem string) pageData {
	v.Owner, _, _ = strings.Cut(repo, "/")
	v.NoApp = s.App == nil
	if o := v.Org; o != nil && o.NoHost && !o.CanFillHost {
		o.ServerAdmin = s.serverAdmin(r)
	}
	if v.NoApp {
		admin, db := s.serverAdmin(r), s.orgDeleteStore()
		next := leaveNextFor(v.Org, admin, db != nil)
		if v.Done != nil && !v.Failed {
			v.LeaveNext = next
		}
		if next == leaveAdmin {
			v.AdminRemove = s.adminRemoveFor(ctx, db, v.Owner)
		}
	}
	if v.Done == nil && v.Plan == nil {
		s.planStop(ctx, repo, v)
	}
	return pageData{Repo: repo, Leave: v, Error: problem}
}

// planStop fills v.Plan: the steps that apply to repo, in the order they
// run. A step whose state Mergepace can't read is kept (fail closed: it is
// told, not hidden).
func (s *Server) planStop(ctx context.Context, repo string, v *leaveView) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	plan := []string{"Pauses everything, until someone resumes: nothing merges, starts or is handed out."}
	if s.GitHub != nil && s.App != nil {
		switch s.requireState(ctx, repo) {
		case "no", "plan":
		default:
			plan = append(plan, "Stops requiring Mergepace's check, first, so pull requests never wait for it.")
		}
	}
	if s.statusIssuesOn() {
		owner, name, _ := strings.Cut(repo, "/")
		if keptHost(ctx) { // not asked yet: told, not hidden
			plan = append(plan, "Closes the status issue.")
		} else if num, open, _, err := s.StatusIssues.FindIssue(ctx, owner, name, StatusIssueTitle); err != nil || (num != 0 && open) {
			plan = append(plan, "Closes the status issue.")
		}
	}
	if s.GitHub != nil {
		plan = append(plan, "Removes its task label, if Mergepace made it and no open issue or pull request carries it.")
	}
	if s.Launch.Store != nil {
		if all, err := s.Launch.Store.RepoLaunchers(ctx, repo); err != nil || len(all) > 0 {
			v.Launchers, v.LaunchersUnread = len(all), err != nil
			plan = append(plan, launchersPlan(len(all), err != nil))
		}
	}
	if s.Issued != nil && s.Tokens != nil {
		if n := len(s.Issued.LiveFor(repo, s.Now())); n > 0 {
			v.Keys = n
			plan = append(plan, "Cancels "+keysText(n)+" for this repository.")
		} else if s.Issued.Waiting() {
			// Saved keys aren't read yet after a restart: the press still
			// cancels them, so the step stays, without a count.
			v.KeysUnread = true
			plan = append(plan, "Cancels this repository's agent keys.")
		}
	}
	v.Plan = plan
}

// launchersPlan is the launchers step's line: the count, or "its launchers"
// when they couldn't be counted.
func launchersPlan(n int, unread bool) string {
	switch {
	case unread:
		return "Removes its connections and their secrets."
	case n == 1:
		return "Removes 1 connection and its secret."
	}
	return fmt.Sprintf("Removes %d connections and their secrets.", n)
}

// HasKeys is whether the press cancels keys, counted or not.
func (v *leaveView) HasKeys() bool { return v.Keys > 0 || v.KeysUnread }

// ComeBack is "To come back": what a person makes again, only what this
// repository had (or may have had, when Mergepace couldn't read it).
func (v *leaveView) ComeBack() string {
	hasL := v.Launchers > 0 || v.LaunchersUnread
	switch {
	case v.HasKeys() && hasL:
		return "new keys and connections"
	case v.HasKeys():
		return "new keys"
	case hasL:
		return "new connections"
	}
	return ""
}

// stopStatus sets a press's answer status. An htmx press (the block is
// swapped in) always gets 200, as htmx drops any other answer: what went
// wrong is said inside the block.
func stopStatus(w http.ResponseWriter, r *http.Request, code int) {
	if !isHX(r) {
		w.WriteHeader(code)
	}
}

// adminRemoveFor is Remove for owner on the Stop using page, for whoever
// runs the server: whether its projects and settings go is said as /admin
// says it, with what an earlier removal saved too, and a removal under way
// or finished is said as /admin says it.
func (s *Server) adminRemoveFor(ctx context.Context, db OrgDeleteStore, owner string) *adminRemoveView {
	v := &adminRemoveView{Owner: owner, Projects: projectsGo, Reasons: admin.ActReasons}
	v.CanFillHost = s.GitHub != nil && s.GitHub.Host() != ""
	ctx, cancel := context.WithTimeout(ctx, takeOnWait)
	defer cancel()
	d, found, err := db.OrgDeleteOf(ctx, owner)
	switch {
	case err != nil:
		s.Log.Warn("stop using: couldn't read the owner's saved removal", "org", owner, "err", err)
		v.Unread = true
		if !v.CanFillHost {
			v.Projects = projectsMaybe
		}
		return v
	case !found:
	case admin.Removing(d, s.Now()):
		v.Removing, v.Done, v.Total = true, d.Done, d.Total
		v.HasTotal = !d.Counting && d.Total > 0
		v.NoHost = d.Host == ""
		// One that stopped partway (its copy stopped) goes on, as on
		// /admin.
		s.kickOrgDeletes()
	case !d.Finished.IsZero():
		v.Finished = d.Finished
	}
	if !v.CanFillHost && (!found || d.Host == "") {
		v.Projects = projectsStay
	}
	return v
}
