// This file holds removed and suspended repositories.

package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/ghapp"
)

// removedText is what agents are told about a repository Mergepace was
// removed from (the GitHub App uninstalled, suspended, or the repository
// taken out of its list).
const removedText = "Mergepace was removed from this repository on GitHub. Ask an admin to add it back."

// removedKept caps the repositories each server copy remembers as
// removed (bounded memory); the oldest are forgotten first, and are known
// again the next time the app answers "not installed" for them.
const removedKept = 5000

// suspendedRecheck is how often a repository marked suspended is checked
// again by making a token: a suspended installation is still found, so
// only a token says it was unsuspended when this copy missed the delivery.
const suspendedRecheck = time.Minute

// removedRepos is, per server copy, when Mergepace learned that the app
// was removed from each repository (by lower-case name). It is memory
// only: after a restart, or on another copy, a repository is known again
// the first time the app answers "not installed" for it. Nothing about
// the repository is deleted: its rules and history stay. It is kept on
// the Server (Server.removed); its map is made on the first mark.
type removedRepos struct {
	mu sync.Mutex
	at map[string]removedMark
	// taken are the repositories this copy knows hold a place
	// (takeOnRepo), with their own lock.
	taken takenRepos
}

// removedMark is one repository Mergepace was removed from.
type removedMark struct {
	at time.Time
	// suspended: the installation was suspended. GitHub still finds a
	// suspended installation, so finding it doesn't clear the mark; only
	// unsuspend, created or a token made for it does.
	suspended bool
	checked   time.Time // when a token was last tried for it
	// by is the key of the delivery whose removal of repo was confirmed
	// with a read (confirmedBy), at byAt, so its redeliveries needn't
	// read it again (hookConfirmed); empty when none was.
	by   string
	byAt time.Time
}

func (s *Server) removedRepos() *removedRepos { return &s.removed }

// markRemoved remembers that the app was removed from repo (kept from the
// first time it was learned).
func (s *Server) markRemoved(repo string) { s.mark(repo, false) }

// markSuspended remembers that the app's installation on repo was
// suspended.
func (s *Server) markSuspended(repo string) { s.mark(repo, true) }

func (s *Server) mark(repo string, suspended bool) {
	if repo == "" {
		return
	}
	rr, key := s.removedRepos(), strings.ToLower(repo)
	now := s.Now()
	rr.mu.Lock()
	defer rr.mu.Unlock()
	if m, ok := rr.at[key]; ok {
		if suspended && !m.suspended {
			m.suspended, m.checked = true, now
			rr.at[key] = m
		}
		return
	}
	if len(rr.at) >= removedKept {
		oldest, first := "", time.Time{}
		for k, m := range rr.at {
			if oldest == "" || m.at.Before(first) {
				oldest, first = k, m.at
			}
		}
		delete(rr.at, oldest)
	}
	if rr.at == nil {
		rr.at = map[string]removedMark{}
	}
	rr.at[key] = removedMark{at: now, suspended: suspended, checked: now}
}

// confirmedBy notes that the delivery with key confirmed the removal of
// each of repos, already marked removed (markRemoved). A suspended mark,
// or one gone, is left as it is.
func (s *Server) confirmedBy(key string, repos []string) {
	if key == "" {
		return
	}
	rr, now := s.removedRepos(), s.Now()
	rr.mu.Lock()
	defer rr.mu.Unlock()
	for _, repo := range repos {
		k := strings.ToLower(repo)
		if m, ok := rr.at[k]; ok && !m.suspended {
			m.by, m.byAt = key, now
			rr.at[k] = m
		}
	}
}

// clearRemoved forgets that the app was removed from repo: it was added
// back (or unsuspended).
func (s *Server) clearRemoved(repo string) {
	rr, key := s.removedRepos(), strings.ToLower(repo)
	rr.mu.Lock()
	delete(rr.at, key)
	rr.mu.Unlock()
}

// removedAt says whether this copy knows the app was removed from repo,
// and since when.
func (s *Server) removedAt(repo string) (time.Time, bool) {
	rr := s.removedRepos()
	rr.mu.Lock()
	defer rr.mu.Unlock()
	m, ok := rr.at[strings.ToLower(repo)]
	return m.at, ok
}

// stillRemoved is for when the app answered that it is installed on repo:
// it forgets a removal, and says whether repo still counts as removed. A
// suspended installation is still found, so a suspension is kept until a
// token can be made for repo again (tried at most once a minute), or
// until unsuspend or created arrives.
func (s *Server) stillRemoved(ctx context.Context, repo string) bool {
	rr, key := s.removedRepos(), strings.ToLower(repo)
	now := s.Now()
	rr.mu.Lock()
	m, ok := rr.at[key]
	switch {
	case !ok:
		rr.mu.Unlock()
		return false
	case !m.suspended:
		delete(rr.at, key)
		rr.mu.Unlock()
		return false
	case now.Sub(m.checked) < suspendedRecheck:
		rr.mu.Unlock()
		return true
	}
	m.checked = now
	rr.at[key] = m
	rr.mu.Unlock()
	if s.App == nil {
		return true
	}
	owner, name, _ := strings.Cut(repo, "/")
	if _, err := s.App.RepoToken(ctx, owner, name); err != nil {
		return true
	}
	s.clearRemoved(repo)
	return false
}

// suspended says whether repo is marked suspended and still is (see
// stillRemoved), for callers that don't ask the app first.
func (s *Server) suspended(ctx context.Context, repo string) bool {
	rr := s.removedRepos()
	rr.mu.Lock()
	m, ok := rr.at[strings.ToLower(repo)]
	rr.mu.Unlock()
	return ok && m.suspended && s.stillRemoved(ctx, repo)
}

// removedPage shows "Mergepace was removed from this repository" in
// place of a repository page canSee refused, and reports whether it did:
// only to a signed-in person who can still open the repository on GitHub
// (with their own sign-in), when the app answers "not installed" for it
// and Mergepace knew the repository (it was removed, not never added).
// Anyone else gets the usual 404.
func (s *Server) removedPage(w http.ResponseWriter, r *http.Request, repo string) bool {
	if s.App == nil || s.Auth == nil {
		return false
	}
	if sourceElsewhere(s.Router, repo) != nil {
		return false // the app is never on another code host
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if ok, err := s.Auth.CanSee(ctx, r, repo); err != nil || !ok {
		return false
	}
	_, err := s.App.Installation(ctx, r.PathValue("owner"), r.PathValue("name"))
	if !errors.Is(err, ghapp.ErrNotInstalled) {
		return false
	}
	if _, known := s.removedAt(repo); !known {
		// After a restart, or a delivery another copy got: a repository
		// Mergepace has recorded anything for was removed.
		if !s.recordedBefore(ctx, repo) {
			return false
		}
		s.markRemoved(repo)
	}
	s.renderRemoved(w, r, repo)
	return true
}

// recordedBefore says whether Mergepace has definitely recorded something
// for repo: an event in memory, an agent asking, or an event or claim in
// the saved log. Unlike noEvents it fails closed: when that can't be told
// (a read that errs or runs out of time), the answer is no, so a
// repository that never had the app gets the usual 404 and no mark.
func (s *Server) recordedBefore(ctx context.Context, repo string) bool {
	if s.Events == nil {
		return false
	}
	if len(s.Events.Recent(repo, 1)) > 0 || len(s.Events.KeptLonger(repo)) > 0 {
		return true
	}
	if _, asked := s.Events.LastAsked(repo); asked {
		return true
	}
	for _, saved := range []func(context.Context, string) (bool, error){s.RepoHasEvents, s.RepoClaimed} {
		if saved == nil {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		yes, err := saved(cctx, repo)
		cancel()
		if err == nil && yes {
			return true
		}
	}
	return false
}

// renderRemoved writes the repository's header and the "Mergepace was
// removed" card (templates/removed.html), whatever page was asked for.
// Only a page load gets 200: a form or a part of a page gets 403, so
// nothing is changed or swapped in.
func (s *Server) renderRemoved(w http.ResponseWriter, r *http.Request, repo string) {
	d := s.page(r, pageData{Title: repo, Repo: repo, Tab: removedTab(r.URL.Path, repo)})
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Method == http.MethodGet && r.Header.Get("HX-Request") != "" && r.URL.Path == repoPath(repo)+"/live" {
		// The Overview open while Mergepace was removed: its live part
		// becomes the status card saying so, and stops refreshing (htmx
		// stops on 286), as nothing changes until it's added back.
		top := removedStatus(d.Head.InstallURL)
		w.WriteHeader(286)
		if err := s.pageTemplates("repo").ExecuteTemplate(w, "live", liveData{Repo: repo, Removed: true, Top: &top}); err != nil {
			s.Log.Error("render", "page", "repo live", "err", err)
		}
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead || r.Header.Get("HX-Request") != "" {
		w.WriteHeader(http.StatusForbidden)
	}
	if err := s.pageTemplates(removedPageName).ExecuteTemplate(w, "layout.html", d); err != nil {
		s.Log.Error("render", "page", removedPageName, "err", err)
	}
}

// removedPageName is the removed page in s.pages (built by New, like
// every page).
const removedPageName = "removed"

// removedTab is the tab path is under, so the header shows it as current.
func removedTab(path, repo string) string {
	rest := strings.TrimPrefix(strings.TrimPrefix(path, repoPath(repo)), "/")
	tab, _, _ := strings.Cut(rest, "/")
	switch tab {
	case "", tabToday:
		return tabToday
	case "merging":
		return tabRules
	case tabRules, tabAgents, tabSetup, tabKnowledge, tabTasks:
		return tab
	case "team": // the Agents page is the tab whose Tab value is still tabAgents
		return tabAgents
	}
	return ""
}
