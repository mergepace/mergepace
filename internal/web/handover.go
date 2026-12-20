package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// Set up again (#5314, trust design §9 "A person leaving"): a launcher
// that starts nothing because the person who added it no longer has write
// access (AddersGone) is added anew by an admin, with their own secret and
// everything else it had (kind, address, roles, task size), and the old
// one is removed with its sealed secret. The old secret is never opened,
// shown or handed to anyone: the new launcher only ever has the secret
// the admin gives (or Mergepace makes and shows once, for a kind whose
// secret it makes).

const (
	// setUpAgainNotStopped refuses Set up again on a launcher that isn't
	// stopped for its adder's access (fail closed: nothing is replaced).
	setUpAgainNotStopped = "This connection isn't stopped for its adder's access, so there's nothing to set up again. To change it, open More on its row."
	// setUpAgainOtherKind refuses a form of another kind than the
	// launcher's.
	setUpAgainOtherKind = "This form is for another kind of connection. Press Set up again on the stopped connection's row."
	// setUpAgainKeptOld is what the page and the API say when the new
	// launcher was added but the old one couldn't be removed: it stays
	// stopped until someone presses Remove.
	setUpAgainKeptOld = "The new launcher works. Couldn't remove the old one: press Remove on it."
	// setUpAgainRest ends the Detail of the one launcher_added event Set
	// up again records, before the old adder's login (eventText reads it).
	setUpAgainRest = " · set up again, replacing the one added by "
	// setUpAgainQuery is the Team page's query naming the stopped launcher
	// whose form shows filled in (the row's Set up again).
	setUpAgainQuery = "again"
	// setUpAgainAskRepo is what a person who isn't a repository admin
	// sees on its own stopped launcher's row instead of Set up again.
	setUpAgainAskRepo = "Ask a repository admin to set it up again."
)

// setUpAgainOf is the launcher id in force for repo when Set up again may
// replace it: the repository's own (RepoLaunchers) or, since #6272, one
// set at its organization or project that serves it (LaunchersInForce:
// launcherLevelsReader), when it starts nothing because its adder no
// longer has write access to repo, or that can't be checked now
// (AddersGone), and is of a kind added with a URL and a secret (not a
// waiting worker). gone is the words AddersGone gives for it. Anything
// else is refused (fail closed), with the answer to give. Who may replace
// it is the caller's to check: setUpAgainFor for a person on the pages.
func (s *Server) setUpAgainOf(ctx context.Context, repo, id string) (old launcher.Launcher, gone string, fail *launcherFail) {
	old, _, gone, fail = s.setUpAgainFind(ctx, repo, id)
	return old, gone, fail
}

// setUpAgainFind is setUpAgainOf with, for a launcher at a level, where it
// is set (levelFrom; "" for the repository's own).
func (s *Server) setUpAgainFind(ctx context.Context, repo, id string) (old launcher.Launcher, from, gone string, fail *launcherFail) {
	all, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		return old, "", "", s.storeFail(err, "set up again", launchersCantRead)
	}
	i := slices.IndexFunc(all, func(l launcher.Launcher) bool { return l.ID == id && strings.EqualFold(l.Repo, repo) })
	if i >= 0 {
		old = all[i]
	} else {
		var found bool
		if old, from, found, fail = s.levelLauncherOf(ctx, repo, id); fail != nil {
			return old, "", "", fail
		}
		if !found {
			return old, "", "", &launcherFail{status: http.StatusNotFound, msg: repo + " has no launcher " + id + ". List them with GET /api/v1/launchers?repo=" + repo + "."}
		}
	}
	if old.Kind == launcher.KindWorker {
		return old, from, "", &launcherFail{status: http.StatusConflict, msg: setUpAgainNotStopped}
	}
	gone = s.AddersGone(ctx, repo, []launcher.Launcher{old})[old.ID]
	if gone == "" {
		return old, from, "", &launcherFail{status: http.StatusConflict, msg: setUpAgainNotStopped}
	}
	return old, from, gone, nil
}

// levelLauncherOf is launcher id when it is set at repo's organization or
// project and in force for repo (store.DB.LaunchersInForceHere), with
// where it is set ("organization acme", "project Mobile app"); found is
// false when none is. While which launchers are in force can't be told
// (store.ErrLauncherLevelsUnknown) or read, fail says so: nothing is
// replaced.
func (s *Server) levelLauncherOf(ctx context.Context, repo, id string) (l launcher.Launcher, from string, found bool, fail *launcherFail) {
	rd, ok := s.Launch.Store.(launcherLevelsReader)
	if !ok {
		return l, "", false, nil
	}
	host, rid := s.CurrentRepoID(ctx, repo)
	got, err := rd.LaunchersInForceHere(ctx, store.LauncherRepo{Name: repo, Host: host, RepoID: rid})
	switch {
	case errors.Is(err, store.ErrLauncherLevelsUnknown):
		return l, "", false, &launcherFail{status: http.StatusServiceUnavailable, msg: err.Error() + ".", retry: true}
	case err != nil:
		return l, "", false, s.storeFail(err, "set up again", launchersCantRead)
	}
	i := slices.IndexFunc(got.Launchers, func(o launcher.Launcher) bool { return o.ID == id && o.Shared() })
	if i < 0 {
		return l, "", false, nil
	}
	l = got.Launchers[i]
	return l, levelFrom(l, got.ProjectName), true, nil
}

// levelFrom is where launcher l at a level is set, as the Team page says
// it: "organization acme" or "project Mobile app" ("project" when its
// name isn't known).
func levelFrom(l launcher.Launcher, projectName string) string {
	if l.Level == launcher.LevelProject {
		return strings.TrimSpace("project " + projectName)
	}
	return "organization " + l.Repo
}

// setUpAgainAsk is what a person who may not set up again launcher at a
// level sees instead of the button: who to ask.
func setUpAgainAsk(from string) string {
	return "Ask an admin of " + from + " to set it up again."
}

// setUpAgainLevel says whether the person on r is an admin of the level
// launcher l is set at (an organization or a project of repo), as
// canEditLevel answers for that level: fresh (mayEditLevel) for a change,
// a kept answer for showing a page. It fails closed: without sign-in with
// GitHub, when repo's owner can't be read, or when l's level isn't repo's
// organization or project, it is no. A launcher of the repository itself
// is the repository's admins' (the callers check them), so it is yes.
func (s *Server) setUpAgainLevel(ctx context.Context, r *http.Request, repo string, l launcher.Launcher, fresh bool) levelEdit {
	if !l.Shared() {
		return levelEdit{OK: true}
	}
	if s.Auth == nil {
		return levelEdit{Why: levelsNeedSignInText}
	}
	sr, err := s.levelsRepo(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil {
		s.Log.Warn("set up again: couldn't read the repository's owner; refused", "repo", repo, "err", err)
		return levelEdit{Why: accessCheckFailed, Failed: true}
	}
	t := levelTarget{Kind: levels.Org, Owner: sr.OwnerLogin, OwnerID: ownerIDOf(sr), Repo: repo, Host: sr.Host, OwnerKey: sr.OwnerID}
	if !launcherLevelOfRepoOrg(l, sr) {
		return levelEdit{Why: levelUnknownText}
	}
	if l.Level == launcher.LevelProject {
		t.Kind, t.ProjectID = levels.Project, l.LevelKey
	}
	if fresh {
		return s.mayEditLevel(ctx, r, t)
	}
	return s.canEditLevel(ctx, r, t, false)
}

// launcherLevelOfRepoOrg says whether launcher l, set at an organization
// or a project, is set at a level of sr's organization: it keeps that
// organization's login and code host, and an organization's launcher its
// level key too (a project belongs to one organization). Anything else,
// a repository's launcher included, is no (fail closed).
func launcherLevelOfRepoOrg(l launcher.Launcher, sr store.Repository) bool {
	if !l.Shared() || sr.OwnerLogin == "" || !strings.EqualFold(l.Repo, sr.OwnerLogin) || l.Host != sr.Host {
		return false
	}
	if l.Level == launcher.LevelOrg {
		return l.LevelKey == store.OrgKey(sr.Host, sr.OwnerID)
	}
	return l.LevelKey != ""
}

// setUpAgainFor is setUpAgainOf for the person on r, on the pages: a
// launcher set at an organization or project is set up again only by an
// admin of that level (setUpAgainLevel; fresh for a change), anyone else
// is told who to ask (403). The repository's own launcher is checked as
// before by the caller (the repository's admins).
func (s *Server) setUpAgainFor(r *http.Request, repo, id string, fresh bool) (launcher.Launcher, *launcherFail) {
	ctx := r.Context()
	old, from, _, fail := s.setUpAgainFind(ctx, repo, id)
	if fail != nil || !old.Shared() {
		return old, fail
	}
	e := s.setUpAgainLevel(ctx, r, repo, old, fresh)
	switch {
	case e.OK:
		return old, nil
	case e.Failed:
		return old, &launcherFail{status: http.StatusServiceUnavailable, msg: e.Why, retry: true}
	}
	return old, &launcherFail{status: http.StatusForbidden, msg: setUpAgainAsk(from)}
}

// setUpAgainAsks is, for the Team page, the launchers set at repo's
// organization or project among ids (stopped rows offering Set up again)
// that the person on r may not set up again, each with who to ask
// (setUpAgainAsk), or the check's own words when it couldn't be made.
// Their launchers are read once; none is read when ids is empty.
func (s *Server) setUpAgainAsks(r *http.Request, repo string, ids []string) map[string]string {
	if len(ids) == 0 {
		return nil
	}
	ctx := r.Context()
	out := map[string]string{}
	rows := s.inheritedLaunchers(ctx, repo)
	for _, id := range ids {
		i := slices.IndexFunc(rows, func(in inheritedRow) bool { return in.l.ID == id })
		if i < 0 {
			out[id] = setUpAgainAsk("its organization or project")
			continue
		}
		switch e := s.setUpAgainLevel(ctx, r, repo, rows[i].l, false); {
		case e.OK:
		case e.Failed:
			out[id] = e.Why
		default:
			out[id] = setUpAgainAsk(rows[i].info.From)
		}
	}
	return out
}

// stoppedText is a stopped launcher's row line from AddersGone's words:
// "Stopped: bob, who added it, no longer has write access to acme/app".
func stoppedText(gone string) string {
	rest, ok := strings.CutPrefix(gone, "stopped: ")
	if !ok {
		return gone
	}
	return "Stopped: " + rest
}

// handOver ends Set up again in repo once the new launcher is saved: it
// removes old with its sealed secret (dropLauncher), then records the one
// audit entry in repo's log, "Set up again: <launcher>, added by <by>,
// replaces the one <login> added" (for a launcher at an organization or
// project too: repo is where it was set up again). kept is true when old
// couldn't be removed: it stays stopped (its adder still has no access)
// and the answer says to press Remove on it (setUpAgainKeptOld).
func (s *Server) handOver(ctx context.Context, repo string, old, now launcher.Launcher, by string) (kept bool) {
	if _, err := s.dropLauncher(ctx, old); err != nil {
		s.Log.Warn("set up again: couldn't remove the old launcher; it stays stopped", "repo", repo, "launcher", old.ID, "err", err)
		kept = true
	}
	s.launcherAdded(repo, now, by, describe(now)+setUpAgainRest+strings.TrimSpace(old.CreatedBy))
	return kept
}

// setUpAgainText is a launcher_added event's sentence when Set up again
// recorded it (setUpAgainRest), from launcherWords' parts; ok is false
// for any other add.
func setUpAgainText(who, what, rest string) (string, bool) {
	login, ok := strings.CutPrefix(rest, setUpAgainRest)
	if !ok {
		return "", false
	}
	return "Set up again: " + what + ", added by " + who + ", replaces the one " + login + " added", true
}

// setUpAgainRequest is POST /api/v1/launchers/{id}/set-up-again's body:
// the repository, the new secret (for a kind whose secret is pasted), and
// optionally another address, task size or runs_as. Everything else comes
// from the stopped launcher.
type setUpAgainRequest struct {
	Repo   string `json:"repo"`
	Secret string `json:"secret"`
	URL    string `json:"url"`
	Tier   string `json:"tier"`
	RunsAs string `json:"runs_as"`
}

// setUpAgainAnswer is the answer: the new launcher, the one it replaced,
// and, when that one couldn't be removed, what to do.
type setUpAgainAnswer struct {
	launcherView
	Replaced string `json:"replaced"`
	Problem  string `json:"problem,omitempty"`
}

// setUpAgainAPI is POST /api/v1/launchers/{id}/set-up-again: the same
// access checks as adding a launcher (the server-wide access key only:
// whoever runs the server, so an access key of a repository is refused
// for a launcher of its organization or project too), then the stopped
// launcher id in force for the repository (its own, or one set at its
// organization or project, #6272) is added anew at the same level with
// the secret given (or one Mergepace makes, shown once) and everything
// else it had, and removed. runs_as isn't carried over: its old account
// is the one that lost access.
func (s *Server) setUpAgainAPI(w http.ResponseWriter, r *http.Request) {
	if !launcherAdmin(w, r) {
		return
	}
	id, ok := launcherID(w, r)
	if !ok {
		return
	}
	var body setUpAgainRequest
	if !readLauncherReq(w, r, &body, `"repo", "secret", "url", "tier" and "runs_as"`) {
		return
	}
	repo, ok := launcherRepo(w, r, body.Repo)
	if !ok {
		return
	}
	ctx := r.Context()
	old, _, fail := s.setUpAgainOf(ctx, repo, id)
	if fail == nil {
		req := setUpAgainReq(repo, old, &s.Launch)
		req.Secret, req.RunsAs = body.Secret, body.RunsAs
		if u := strings.TrimSpace(body.URL); u != "" {
			req.URL = u
			if req.Workflow != "" {
				req.Workflow, req.URL = u, ""
			}
		}
		if t := strings.TrimSpace(body.Tier); t != "" {
			req.Tier = t
		}
		body.Secret = ""
		// The store adds the new launcher and removes the old one in one
		// step, so two calls at once leave one new launcher: the second
		// finds the old one gone (setUpAgainRaced), as on the page.
		req.checked, req.replaces = true, old.ID
		var now launcher.Launcher
		var made string
		now, made, fail = s.saveNewLauncher(ctx, req, launcherBy)
		req.Secret = ""
		if fail == nil {
			a := setUpAgainAnswer{launcherView: viewOf(now), Replaced: old.ID}
			if s.handOver(ctx, repo, old, now, launcherBy) {
				a.Problem = setUpAgainKeptOld
			}
			if !now.Shared() {
				// One at a level has no Test here (its starts are every
				// repository's): the dispatcher starts it on its next run.
				s.testNewLauncher(now)
			}
			a.SecretShownOnce = made
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusCreated, a)
			return
		}
	}
	if fail.retry {
		w.Header().Set("Retry-After", "60")
	}
	writeErr(w, fail.status, fail.msg)
}

// setUpAgainReq is the add request that sets old up again in repo: its
// kind, address (or a start event's workflow file), roles, task size and
// level (a launcher at an organization or project is saved there again).
// The secret and runs_as are the caller's to give.
func setUpAgainReq(repo string, old launcher.Launcher, d *launchDeps) addLauncherRequest {
	req := addLauncherRequest{Repo: repo, Kind: old.Kind, Roles: roleNames(old), Tier: launcher.TierOf(old), URL: old.URL, at: atLevelOf(old)}
	if k, ok := d.kindFor(old.Kind); ok {
		if _, onHost := k.(launcher.CodeHostKind); onHost {
			req.Workflow, req.URL = old.URL, ""
		}
	}
	return req
}

// setUpAgainState is the Team page's add form filled in for Set up again
// on launcher id (the row's button, ?again=<id>): its kind's form with the
// launcher's address, task size and roles, never its secret. problem says
// why there is none instead: the person isn't an admin of the repository,
// or, for a launcher at an organization or project, of that level, or the
// launcher isn't one Set up again replaces (setUpAgainFor).
func (s *Server) setUpAgainState(r *http.Request, repo, id string) (st *routineState, problem string) {
	if !s.canEdit(r.Context(), r, repo) {
		return nil, "Only the repository's admins can set a connection up again."
	}
	if s.Launch.Store == nil || s.Launch.Sealer == nil {
		return nil, routineNoStore
	}
	old, fail := s.setUpAgainFor(r, repo, id, false)
	if fail != nil {
		return nil, fail.msg
	}
	k, ok := s.Launch.kindFor(old.Kind)
	fk, form := formKindOf(k)
	if !ok || !form {
		return nil, "This kind of connection is set up again through the API: POST /api/v1/launchers/" + old.ID + "/set-up-again."
	}
	return setUpAgainFilled(old, fk), ""
}

// atLevelOf is the level a launcher Set up again replacing old is saved
// at (addLauncherRequest.at): old itself when it is set at an
// organization or project, else none (the repository's).
func atLevelOf(old launcher.Launcher) launcher.Launcher {
	if !old.Shared() {
		return launcher.Launcher{}
	}
	return launcher.Launcher{Repo: old.Repo, Host: old.Host, Level: old.Level, LevelKey: old.LevelKey}
}

// setUpAgainFilled is old's values as kind k's form takes them.
func setUpAgainFilled(old launcher.Launcher, k formKind) *routineState {
	st := &routineState{Kind: k.Name(), Replaces: old.ID, Roles: roleNames(old), AtLevel: old.Shared(), Values: map[string]string{"tier": launcher.TierOf(old)}}
	for _, o := range k.Spec().Options {
		if o.Kind == integration.OptionURL {
			st.Values[o.Key] = old.URL
			break
		}
	}
	return st
}

// setUpAgainHref is where a stopped launcher's Set up again goes: the
// Team page with its kind's form filled in.
func (s *Server) setUpAgainHref(repo string, l launcher.Launcher) string {
	k, ok := s.Launch.kindFor(l.Kind)
	if !ok {
		return ""
	}
	fk, ok := formKindOf(k)
	if !ok {
		return ""
	}
	return teamPath(repo) + "?" + setUpAgainQuery + "=" + url.QueryEscape(l.ID) + "#" + formID(fk)
}

// keptOldKey (on the answer that shows a made secret) and keptOldQuery
// (on the redirect after Save) tell the Team page that Set up again kept
// the old launcher: it says setUpAgainKeptOld.
type keptOldKey struct{}

const keptOldQuery = "keptold"
