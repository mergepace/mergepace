package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/agentspage"
)

// A launcher from the replaced repository (#56): a repository's own
// launcher saved for an earlier repository of the same name
// (launcher.ErrReplaced). It starts nothing (dispatch.ReplacedWhy) and
// its reviewer runs get no approval key (keyMissingReplaced). Its Team
// page row says so, and its one fix is "Use for this repository": an
// admin, after a confirm step, moves it onto the repository at its name
// now (store.DB.RebindLauncher), with a new token in the same step when
// they have one. It is never done on its own.

// LauncherRebinder is a LauncherStore that moves a launcher of a replaced
// repository onto the repository at its name now (store.DB.RebindLauncher).
// *store.DB is one. Without it, "Use for this repository" is refused.
type LauncherRebinder interface {
	RebindLauncher(ctx context.Context, repo, id string, from launcher.Launcher, to store.LauncherRebind) (bool, error)
}

const (
	// statusReplaced is the row's pill.
	statusReplaced = "From the replaced repository"
	// replacedDetail is the row's line under it.
	replacedDetail = "It starts nothing: it was set up for an earlier repository with this name. Use for this repository makes it start agents here again, with its roles and account as they are."
	// rebindConfirm is the confirm form's value: a Save without it saves
	// nothing.
	rebindConfirm = "use-here"
	// rebindWait is how long "Use for this repository" waits for the
	// repository's ID from the code host.
	rebindWait = 10 * time.Second
	// rebindNotReplaced refuses a launcher that isn't from the replaced
	// repository (any more).
	rebindNotReplaced = "This connection already belongs to this repository, or to no replaced one. Reload the Agents page."
	// rebindDone is the row's notice after the move.
	rebindDone = "It belongs to this repository now: it starts agents here again."
	// rebindDoneToken follows rebindDone when a new token was given.
	rebindDoneToken = " Press Test to check that it connects with the new token."
)

// Replaced says the row is a launcher from the replaced repository: the
// Agents page offers "Use for this repository" instead of Test.
func (r agentRow) Replaced() bool { return r.IsLauncher && r.Status == statusReplaced }

// cachedRepoID is repo's code host and the ID kept for it, without reading
// the code host (github.RepoIDs.Cached): both "" when none is kept, so a
// page never waits for it.
func (s *Server) cachedRepoID(ctx context.Context, repo string) (host, id string) {
	if h, i, elsewhere := identElsewhere(ctx, s.Router, repo); elsewhere {
		return h, i
	}
	if s.RepoIDs == nil || s.GitHub == nil {
		return "", ""
	}
	host = s.GitHub.Host()
	if host == "" {
		return "", ""
	}
	id, err := s.RepoIDs.Cached(repo)
	if err != nil {
		return "", ""
	}
	return host, id
}

// launcherReplaced says l is one of repo's own launchers saved for an
// earlier repository of the same name, by repo's current host and id
// (both "" when not known: then none is).
func launcherReplaced(l launcher.Launcher, repo, host, id string) bool {
	return !l.Shared() && errors.Is(l.UsableFor(repo, host, id), launcher.ErrReplaced)
}

// rebindForm is the confirm step of "Use for this repository"
// ("rebindform" in agents.html).
type rebindForm struct {
	Repo, ID string
	// Name is the connection on the page ("Builder launcher").
	Name string
	// TokenLabel is the label of the new token's field ("Token"), "" for
	// a kind that takes none here.
	TokenLabel string
	Problem    string
}

// rebindRoutes adds "Use for this repository": its confirm step, asked for
// by the row's button, and its Save.
func (s *Server) rebindRoutes(mux *http.ServeMux) {
	mux.Handle("GET /r/{owner}/{name}/agents/launcher-rebind", s.ui(s.launcherRebindForm))
	mux.Handle("POST /r/{owner}/{name}/agents/launcher-rebind", s.ui(s.launcherRebindPage))
}

// rebindTarget is repo's launcher id, read for "Use for this repository"
// by a repository admin (asked fresh), or what to say and its status.
func (s *Server) rebindTarget(ctx context.Context, r *http.Request, repo, id string) (launcher.Launcher, string, int) {
	if id == "" || len(id) > launcher.MaxID || notPlain(id) {
		return launcher.Launcher{}, "Pick the connection from the list on the Agents page.", http.StatusUnprocessableEntity
	}
	switch may, problem := s.mayEdit(ctx, r, repo); {
	case problem != "":
		return launcher.Launcher{}, problem, http.StatusServiceUnavailable
	case !may:
		return launcher.Launcher{}, "Only the admins of " + repo + " can move a connection to it. Ask one of them.", http.StatusForbidden
	}
	if s.Launch.Store == nil {
		return launcher.Launcher{}, launchersNoDBNow, http.StatusServiceUnavailable
	}
	l, found, err := s.findLauncher(ctx, repo, id)
	switch {
	case err != nil:
		f := s.storeFail(err, "rebind", launchersCantRead)
		return launcher.Launcher{}, f.msg, f.status
	case !found || l.Kind == launcher.KindWorker:
		return launcher.Launcher{}, connGone, http.StatusNotFound
	}
	return l, "", 0
}

// launcherRebindForm is GET /r/{owner}/{name}/agents/launcher-rebind, the
// confirm step its row's "Use for this repository" opens: what it does,
// the new token's field when its kind takes one, and the button that does
// it. Without htmx, the Agents page.
func (s *Server) launcherRebindForm(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	if !isHX(r) {
		http.Redirect(w, r, agentsAt(repo, agentspage.Connections), http.StatusSeeOther)
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("launcher"))
	f := rebindForm{Repo: repo, ID: id}
	l, problem, _ := s.rebindTarget(r.Context(), r, repo, id)
	if problem != "" {
		f.Problem = problem
		s.renderHX(w, r, "agents", "rebindform", f)
		return
	}
	s.renderHX(w, r, "agents", "rebindform", s.rebindFormOf(repo, l, ""))
}

// rebindFormOf is the confirm step for l, with problem above it.
func (s *Server) rebindFormOf(repo string, l launcher.Launcher, problem string) rebindForm {
	label, _ := s.connTakesToken(string(l.Kind))
	name := launcherLabel(agentStatus{Name: l.ID, Role: connRoles(l), Tier: launcher.TierOf(l), IsLauncher: true,
		Title: launcherTitle(s.kindTitle(string(l.Kind)), l.URL)})
	return rebindForm{Repo: repo, ID: l.ID, Name: name, TokenLabel: label, Problem: problem}
}

// launcherRebindPage is POST /r/{owner}/{name}/agents/launcher-rebind with
// the form fields "launcher", "confirm" (rebindConfirm) and, optionally,
// "token": a repository admin (asked fresh) moves one of the repository's
// own launchers saved for the replaced repository onto the repository at
// its name now (#56), read fresh from the code host, with the new token
// when one is given. Only a launcher from the replaced repository moves:
// any other is refused, as is a Save without the confirm step. It is
// recorded in What happened (launcher_rebound, never the token), and the
// dispatcher runs again.
func (s *Server) launcherRebindPage(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Move a connection on Agents.", http.StatusForbidden)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	id := strings.TrimSpace(r.PostFormValue("launcher"))
	token := strings.TrimSpace(r.PostFormValue("token"))
	ctx := r.Context()
	match := launcherRow(id)
	l, problem, code := s.rebindTarget(ctx, r, repo, id)
	if problem != "" {
		s.rowFail(w, r, repo, match, problem, code)
		return
	}
	// In the form: what to fix, keeping the confirm step open.
	ask := func(code int, problem string) {
		if isHX(r) {
			w.Header().Set("HX-Retarget", "#rebind-body-"+l.ID)
			w.Header().Set("HX-Reswap", "innerHTML")
			s.renderHX(w, r, "agents", "rebindform", s.rebindFormOf(repo, l, problem))
			return
		}
		http.Error(w, problem, code)
	}
	if r.PostFormValue("confirm") != rebindConfirm {
		ask(http.StatusUnprocessableEntity, "Nothing changed. Press Use for this repository in this form to move it here.")
		return
	}
	rebinder, ok := s.Launch.Store.(LauncherRebinder)
	if !ok {
		ask(http.StatusServiceUnavailable, launchersNoDBNow)
		return
	}
	label, takesToken := s.connTakesToken(string(l.Kind))
	switch {
	case token != "" && !takesToken:
		ask(http.StatusUnprocessableEntity, "This connection takes no token here. Leave it empty.")
		return
	case token != "" && (strings.ContainsFunc(token, func(c rune) bool { return c <= ' ' || c == 0x7f }) || len(token) > launcher.MaxSecret):
		ask(http.StatusUnprocessableEntity, "Paste the "+strings.ToLower(label)+" again, on one line.")
		return
	case token != "" && s.Launch.Sealer == nil:
		ask(http.StatusServiceUnavailable, routineNoStore)
		return
	}
	// The repository at this name now, read fresh: never one kept from
	// before it was replaced. Unknown refuses (fail closed).
	idCtx, cancel := context.WithTimeout(ctx, rebindWait)
	host, rid := s.CurrentRepoID(idCtx, repo)
	cancel()
	if host == "" || rid == "" {
		ask(http.StatusServiceUnavailable, errRepoIDNow)
		return
	}
	if !launcherReplaced(l, repo, host, rid) {
		s.rowFail(w, r, repo, match, rebindNotReplaced, http.StatusConflict)
		return
	}
	login, _ := s.userID(r)
	who := pagePauseBy(login)
	to := store.LauncherRebind{Host: host, RepoID: rid, By: who, At: s.Now().UTC()}
	if token != "" {
		sealed, err := store.SealLauncherSecret(ctx, s.Launch.Sealer, l, token)
		token = ""
		if err != nil {
			f := s.storeFail(err, "rebind", launchersCantSave)
			ask(f.status, f.msg)
			return
		}
		to.Sealed = sealed
	}
	saved, err := rebinder.RebindLauncher(ctx, repo, l.ID, l, to)
	switch {
	case err != nil:
		f := s.storeFail(err, "rebind", launchersCantSave)
		ask(f.status, f.msg)
		return
	case !saved:
		s.rowFail(w, r, repo, match, connChangedMeanwhile+" Reload the Agents page.", http.StatusConflict)
		return
	}
	detail := describe(l)
	if to.Sealed != nil {
		detail += ", with a new token"
	}
	s.Events.Add(events.Event{Repo: repo, Kind: events.LauncherRebound, Agent: who, Launcher: l.ID, Detail: detail})
	s.Log.Info("launchers: a connection of the replaced repository was moved to this one", "repo", repo, "launcher", l.ID, "by", who,
		"from_id", l.RepoID, "to_id", rid, "new_token", to.Sealed != nil)
	s.forgetSameAccount(repo) // its reviewer runs can approve again
	s.Launch.kick(repo)
	note := rebindDone
	if to.Sealed != nil {
		note += rebindDoneToken
	}
	if s.rowDone(w, r, repo, match, note, "") {
		return
	}
	http.Redirect(w, r, agentsAt(repo, agentspage.Connections), http.StatusSeeOther)
}

// replacedRows marks rows (launcherStatuses') of repo's own launchers in
// all that are from the replaced repository, by the ID kept for repo
// (cachedRepoID: the page never waits for the code host).
func (s *Server) replacedRows(ctx context.Context, repo string, all []launcher.Launcher, rows []agentStatus) {
	host, id := s.cachedRepoID(ctx, repo)
	if host == "" || id == "" {
		return
	}
	for i := range rows {
		j := slices.IndexFunc(all, func(l launcher.Launcher) bool { return l.ID == rows[i].Launcher })
		if j < 0 || rows[i].Inherited != nil || !launcherReplaced(all[j], repo, host, id) {
			continue
		}
		rows[i].Status, rows[i].Detail = statusReplaced, replacedDetail
		rows[i].SetUpAgain = ""
	}
}
