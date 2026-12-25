package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/hostconnect"
)

// Git access for machine builders (#6510). POST /api/v1/work/git answers a
// builder on a person's own machine (`mergepace work`, through its worker
// key or one of its start keys) with the repository's clone address and,
// when Mergepace runs as a GitHub App, a token for that repository alone,
// narrowed to what a builder needs (ghapp.AgentToken). The worker checks
// with it that it can reach the repository before it waits for work, and
// its git credential helper asks it for a fresh token while a run goes on,
// so nobody makes, pastes or renews a token by hand. Without an App only
// the address comes back: the machine's own git sign-in is used, as
// before.
//
// Only builders get a token: a reviewer, planner or other role never needs
// to push. The token is never logged, and the answer is never cached.
//
// The token can push and nothing else (owner, 2026-12-13): the worker key
// and the run's start key are both within the agent's reach, so no token
// from here can open a pull request. A builder that pushed hands its branch
// back (release_claim with pushed_branch), and Mergepace opens the pull
// request itself (handoff_open.go).

// gitAccess is the answer of POST /api/v1/work/git.
type gitAccess struct {
	// URL is the repository's address to clone and push.
	URL string `json:"url"`
	// Token and Expires: a token for URL, and when it ends; empty when
	// the machine's own git sign-in is to be used.
	Token   string     `json:"token,omitempty"`
	Expires *time.Time `json:"expires_at,omitempty"`
	// OpensPullRequests: with a token, whether Mergepace opens the pull
	// request a builder hands back (handoff.open_pull_request); when not,
	// the pushed branch waits for a person to open it.
	OpensPullRequests bool `json:"opens_pull_requests,omitempty"`
	// Note says, in plain words, which access is used.
	Note string `json:"note"`
}

const (
	gitAccessApp = "Mergepace gives this run its GitHub access for this repository; nothing to set up on this computer."
	gitAccessOwn = "This server gives no GitHub access, so the run uses this computer's own git sign-in."
	// gitAccessElsewhere: a repository on another host than the main one.
	gitAccessElsewhere = "Mergepace gives no git access to this repository's code host, so the run uses this computer's own git sign-in there, and opens its pull request itself."
	// gitAccessNoHandoff: the token can't open a pull request, and nothing
	// opens the one a builder hands back.
	gitAccessNoRead    = "Mergepace couldn't read this repository's handoff.open_pull_request setting just now, so it can't say whether it opens a builder's pull request. Push the branch and give the claim back: if the setting is on, the pull request is opened once Mergepace can read it."
	gitAccessNoHandoff = "This access can push but not open pull requests, and handoff.open_pull_request is off, so a person opens each builder's pull request. Turn it on in .mergepace.yml to have Mergepace open them."
)

func (s *Server) apiWorkGit(w http.ResponseWriter, r *http.Request) {
	c, ok := keyClaims(r)
	worker := ok && c.Kind == agenttoken.KindWorker
	// A start key of a worker on someone's computer: not a CI job's or a
	// launcher's, which have their own git access.
	start := ok && c.Kind == agenttoken.KindStart && c.Parent != "" &&
		!strings.HasPrefix(c.Parent, agenttoken.CIParentPrefix) && !strings.HasPrefix(c.Parent, agenttoken.LauncherParentPrefix)
	if !worker && !start {
		writeErr(w, http.StatusForbidden, "Only a builder on your own computer (mergepace work) asks for git access here.")
		return
	}
	if c.Role != agenttoken.RoleBuilder {
		writeErr(w, http.StatusForbidden, "Only a builder gets git access: a "+c.Role+" never pushes.")
		return
	}
	var req struct {
		Repo string `json:"repo"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !validRepo(req.Repo) {
		writeErr(w, http.StatusUnprocessableEntity, `Send "repo" (owner/name).`)
		return
	}
	// 403, not 404: a worker tells "no such address" (an older server) from
	// a refusal by the status alone.
	if (worker && !c.Serves(req.Repo)) || (start && !strings.EqualFold(c.Repo, req.Repo)) {
		writeErr(w, http.StatusForbidden, "This key isn't for that repository.")
		return
	}
	// The same repository checks as a start key (removed from Mergepace,
	// over the organization's limit, App uninstalled), then the maker's
	// write access.
	if !s.repoStillServed(w, r, req.Repo) || !s.makerStillWrites(w, r, c, req.Repo) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if sourceElsewhere(s.Router, req.Repo) != nil { // the app gives access to the main host only
		out := gitAccess{Note: gitAccessElsewhere}
		if host, path, ok := hostconnect.SplitRepo(req.Repo); ok {
			out.URL = "https://" + host + "/" + path + ".git"
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	out := gitAccess{URL: s.repoURL(req.Repo) + ".git", Note: gitAccessOwn}
	mint := s.agentTokenMint
	if mint == nil && s.App != nil {
		mint = s.App.AgentToken
	}
	if mint == nil {
		writeJSON(w, http.StatusOK, out)
		return
	}
	owner, name, _ := strings.Cut(req.Repo, "/")
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	tok, exp, err := mint(ctx, owner, name)
	switch {
	case errors.Is(err, ghapp.ErrNotInstalled):
		s.markRemoved(req.Repo)
		writeErr(w, http.StatusForbidden, removedKeyText(r, req.Repo))
		return
	case errors.Is(err, ghapp.ErrNoAgentAccess):
		writeErr(w, http.StatusForbidden, "The GitHub App can't write "+req.Repo+"'s code, so it can't give a builder push access. Accept the App's Contents: read and write permission on GitHub, then run mergepace work again.")
		return
	case err != nil:
		s.Log.Warn("work git: couldn't make a token", "repo", req.Repo, "err", err)
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, "Couldn't get git access for "+req.Repo+" from GitHub just now. Try again in a minute.")
		return
	}
	s.Log.Info("work git: access given", "repo", req.Repo, "kind", c.Kind, "start", c.Start)
	out.Token, out.Expires, out.Note = tok, &exp, gitAccessApp
	on, cfgErr := s.handoffOpenSetting(req.Repo)
	switch {
	case cfgErr != nil:
		s.Log.Warn("work git: couldn't read handoff.open_pull_request", "repo", req.Repo, "err", cfgErr)
		out.Note += " " + gitAccessNoRead
	case !on:
		out.Note += " " + gitAccessNoHandoff
	default:
		out.OpensPullRequests = true
	}
	writeJSON(w, http.StatusOK, out)
}

// makerStillWrites answers 503 or 403 and reports false when c's maker must
// still have write access to repo (makerChecked) and can't be confirmed to:
// GitHub can't say just now, or they no longer have it. Shared by the
// worker's start key, peek and git access requests.
func (s *Server) makerStillWrites(w http.ResponseWriter, r *http.Request, c agenttoken.Claims, repo string) bool {
	if !s.makerChecked(c.By, c.ID) {
		return true
	}
	ok, err := s.makerMayWrite(r.Context(), c.By, c.ID, repo)
	if err != nil {
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, hostWords(repo, "Couldn't check with GitHub whether "+c.By+" still has write access to "+repo+". Try again in a minute."))
		return false
	}
	if !ok {
		writeErr(w, http.StatusForbidden, "Stopped: "+c.By+" made this access key and no longer has write access to "+repo+".")
		return false
	}
	return true
}

// repoStillServed answers and reports false when repo can't be worked on
// now: its organization refuses it, the App isn't installed on it (any
// more) or it was removed from Mergepace, or it is over the organization's
// limit. Shared by the worker's start key and git access requests.
func (s *Server) repoStillServed(w http.ResponseWriter, r *http.Request, repo string) bool {
	if code, msg := s.checkOrgRepo(r.Context(), repo); !apiOrgRefuse(w, code, msg) {
		return false
	}
	if s.App != nil && sourceElsewhere(s.Router, repo) == nil { // the app is installed on the main host only
		owner, name, _ := strings.Cut(repo, "/")
		if _, err := s.App.Installation(r.Context(), owner, name); err != nil {
			if errors.Is(err, ghapp.ErrNotInstalled) {
				s.markRemoved(repo)
				writeErr(w, http.StatusForbidden, removedKeyText(r, repo))
				return false
			}
			writeErr(w, http.StatusBadGateway, "Couldn't check the repository with GitHub. Try again in a minute.")
			return false
		}
		if s.stillRemoved(r.Context(), repo) {
			writeErr(w, http.StatusForbidden, removedKeyText(r, repo))
			return false
		}
	}
	code, msg := s.takeOnRepo(r.Context(), repo)
	return apiOrgRefuse(w, code, msg)
}
