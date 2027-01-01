package web

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// AccountWritesHeld says until when the agents that run as the code host
// account login should start no new work (held true), because that
// account's pull requests, issues, comments and reviews, as webhooks
// reported them, reached github.WriteHoldShare of GitHub's secondary limits
// on content creation (#573). Those limits are per account, and a webhook
// names only the account, so the count is per account; the dispatcher
// holds the launchers whose starts called in as it, and the waiting
// workers the keys whose starts did (readAccountHeld). It never calls the
// code host.
func (s *Server) AccountWritesHeld(login string) (until time.Time, held bool) {
	return s.hub.writes.HeldUntil(login, s.Now())
}

// CountAccountWritesIn keeps the accounts' writes from webhooks
// (AccountWritesHeld) in st from now on, so every server copy counts the
// writes any copy got and a restart keeps them (#3377). Call it before
// serving. A write st can't save is counted on this copy, and a read it
// fails holds the account (fail closed); its errors are logged, except
// while the database isn't connected yet (ErrNoDatabase).
func (s *Server) CountAccountWritesIn(st github.WriteStore) {
	s.hub.writes.UseStore(st, func(err error) {
		if !errors.Is(err, ErrNoDatabase) {
			s.Log.Warn("counting the accounts' new pull requests and comments in the database; an account it can't read waits", "err", err)
		}
	})
}

// noteInstallation remembers which repositories the app was removed from
// (uninstalled or suspended, or taken out of its list) and forgets it for
// those it was added back to, so their pages and next_task say so. It
// returns the repositories the app was removed from (not those suspended).
func (s *Server) noteInstallation(event, action string, repos, added, removed []repoRef) (off []string) {
	if event == "installation" && action == "suspend" {
		// A suspended installation is still found: the mark says so.
		for _, rr := range repos {
			if validRepo(rr.FullName) {
				s.markSuspended(rr.FullName)
			}
		}
	}
	gone, back := installationChange(event, action, repos, added, removed)
	for _, rr := range gone {
		if validRepo(rr.FullName) {
			s.markRemoved(rr.FullName)
			off = append(off, rr.FullName)
		}
	}
	for _, rr := range back {
		if validRepo(rr.FullName) {
			s.clearRemoved(rr.FullName)
		}
	}
	switch {
	case event == "installation" && action == "created":
		s.startNewRepos(repos)
	case event == "installation_repositories" && action == "added":
		s.startNewRepos(added)
	}
	return off
}

// noteOrgInstall schedules deleting an organization's data 30 days after
// the app was uninstalled from it (the installation deleted: every
// repository at once), and calls that off when the app is installed there
// again (created, unsuspended or repositories added). Scheduling needs the
// removal confirmed for every distinct valid repository the delivery
// named (p.Repositories: repos, after hookConfirmed, must hold each of
// them, since a repository the code host says the App still reaches is
// dropped there without failing) and all of them the organization's:
// otherwise nothing is scheduled (fail closed: data is kept). It changes
// nothing on the code host.
func (s *Server) noteOrgInstall(ctx context.Context, event string, p webhookPayload, repos, added []repoRef, partly bool) error {
	db := s.orgDeleteStore()
	if db == nil || p.Installation == nil {
		return nil
	}
	org, id := "", int64(0)
	if a := p.Installation.Account; a != nil {
		org, id = a.Login, a.ID
	}
	ctx, cancel := context.WithTimeout(ctx, takeOnWait)
	defer cancel()
	switch {
	case event == "installation" && p.Action == "deleted":
		if partly || len(repos) == 0 || org == "" || id <= 0 {
			return nil
		}
		named := map[string]bool{}
		for _, rr := range p.Repositories {
			if validRepo(rr.FullName) {
				named[strings.ToLower(rr.FullName)] = true
			}
		}
		names := make([]string, 0, len(repos))
		for _, rr := range repos {
			if owner, _, _ := strings.Cut(rr.FullName, "/"); !strings.EqualFold(owner, org) {
				return nil
			}
			if named[strings.ToLower(rr.FullName)] {
				delete(named, strings.ToLower(rr.FullName))
				names = append(names, rr.FullName)
			}
		}
		if len(named) > 0 {
			// The code host says the App still reaches some of them (a
			// late or redelivered uninstall after installing again).
			return nil
		}
		host := ""
		if s.GitHub != nil {
			host = s.GitHub.Host()
		}
		if err := db.OrgUninstalled(ctx, org, host, strconv.FormatInt(id, 10), names, s.Now()); err != nil {
			return err
		}
		// Its own settings at its level are kept 30 days too, then
		// deleted once its data is (store.DeleteUninstalledOrgs).
		if lv := s.hostLevels(); lv != nil && host != "" {
			if err := lv.UninstallHostOrg(ctx, host, strconv.FormatInt(id, 10), org, store.OrgKind(p.Installation.Account.Type), s.Now()); err != nil {
				return err
			}
		}
		// Then the code account leaves its organization (docs/design/orgs,
		// "On a shared server"): its repositories stop being served and
		// leave the organization's projects, and the organization keeps
		// its other code accounts and everything else. After the
		// uninstall, which keeps what the organization's other code
		// accounts still use only while this one is linked.
		if u := s.orgUnlinks(); u != nil && host != "" {
			a := workspaces.Account{Host: host, OwnerID: strconv.FormatInt(id, 10), Login: org}
			o, unlinked, err := u.UnlinkAccountGone(ctx, a, installedAccountWords(org, p.Installation.Account.Type), "the app was removed", s.Now())
			if err != nil {
				return err
			}
			if unlinked {
				s.Log.Info("app uninstalled: the code account was unlinked from its organization", "org", org, "organization", o.ID)
			}
		}
		s.Log.Info("app uninstalled everywhere: the organization's data is deleted in 30 days unless it is installed again", "org", org)
	case event == "installation" && (p.Action == "created" || p.Action == "unsuspend"),
		event == "installation_repositories" && len(added) > 0:
		if org == "" {
			return nil
		}
		kept, err := db.OrgInstalled(ctx, org)
		if err != nil {
			return err
		}
		// Its settings at its level are its own again, under the name the
		// installation has now.
		if lv := s.hostLevels(); lv != nil && id > 0 && s.GitHub != nil && s.GitHub.Host() != "" {
			// The repositories the code host confirmed it reaches, with
			// their IDs: the server file's projects take those they name
			// (#5630).
			listed := added
			if event == "installation" {
				listed = repos
			}
			back, err := lv.InstallHostOrg(ctx, s.GitHub.Host(), strconv.FormatInt(id, 10), org, listedRepos(listed))
			if err != nil {
				return err
			}
			kept = kept || back
		}
		if kept {
			s.Log.Info("app installed again: the organization's data is kept", "org", org)
		}
	}
	return nil
}

// OrgUnlinkStore unlinks a code account from its organization when the
// code host says Mergepace can't reach it any more (store.DB).
type OrgUnlinkStore interface {
	UnlinkAccountGone(ctx context.Context, a workspaces.Account, name, why string, now time.Time) (workspaces.Workspace, bool, error)
}

// orgUnlinks is the levels database as an OrgUnlinkStore, or nil without
// one (or while it isn't connected).
func (s *Server) orgUnlinks() OrgUnlinkStore {
	if s.LevelsDB == nil {
		return nil
	}
	db := s.LevelsDB()
	if v := reflect.ValueOf(db); db == nil || v.Kind() == reflect.Pointer && v.IsNil() {
		return nil
	}
	u, _ := db.(OrgUnlinkStore)
	return u
}

// installedAccountWords names an installation's account as the
// organization's page reads it (docs/design/orgs, "Words on screen"):
// "GitHub organization mergepace", or "GitHub account octo-owner" for a
// person's.
func installedAccountWords(login, accountType string) string {
	if store.OrgKind(accountType) == "account" {
		return hostName + " account " + login
	}
	return hostName + " " + hostOrgNoun + " " + login
}

// noteRepoOwners records the installation's account ID as the owner of
// those of back (the repositories the app was just added to, confirmed)
// that belong to that account by name (#2052), so one taken on later from
// a page or a call has it. Failing only leaves them without one ("Delete
// this organization's data" then refuses, fail closed), so it is logged
// and the delivery goes on.
func (s *Server) noteRepoOwners(ctx context.Context, p webhookPayload, back []repoRef) {
	st := s.repoOwners()
	if st == nil || p.Installation == nil || p.Installation.Account == nil || p.Installation.Account.ID <= 0 {
		return
	}
	a := p.Installation.Account
	var repos []string
	for _, rr := range back {
		if owner, _, _ := strings.Cut(rr.FullName, "/"); owner != "" && strings.EqualFold(owner, a.Login) && validRepo(rr.FullName) {
			repos = append(repos, rr.FullName)
		}
	}
	if len(repos) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, takeOnWait)
	defer cancel()
	if err := st.NoteRepoOwners(ctx, repos, a.ID); err != nil {
		s.Log.Warn("webhook: couldn't record the owner of repositories the app was added to", "repos", len(repos), "err", err)
	}
}

// installationChange is what an installation or installation_repositories
// delivery says: the repositories the app was removed from (gone) and
// those it was added to (back). Suspending changes neither.
func installationChange(event, action string, repos, added, removed []repoRef) (gone, back []repoRef) {
	switch {
	case event == "installation" && action == "deleted":
		gone = repos
	case event == "installation" && (action == "created" || action == "unsuspend"):
		back = repos
	case event == "installation_repositories":
		gone, back = removed, added
	}
	return gone, back
}

// repoNames is list's full names.
func repoNames(list []repoRef) []string {
	names := make([]string, 0, len(list))
	for _, rr := range list {
		names = append(names, rr.FullName)
	}
	return names
}

// dropPage is how many places one DropRepos statement frees.
const dropPage = 1000

// newReposMax bounds the repositories one delivery starts on Small.
const newReposMax = 1000

// startNewRepos starts the repositories the app was just installed on in
// Watch only (#1771) and on the Small usage preset (settings.NewRepoUsage,
// #1448), every one of them and in one save each (startNewRepo), apart from the
// delivery: saving reads each repository's ID from the code host. Only a
// repository with no saved settings of its own changes (a redelivery, or
// one installed again, keeps what it has), and only when Small is no
// looser than the defaults in force. A save that fails is logged and the
// repository keeps the defaults; nothing else in the delivery depends on
// it.
func (s *Server) startNewRepos(list []repoRef) {
	if s.Settings == nil || len(list) == 0 {
		return
	}
	var repos []string
	for _, rr := range list {
		if validRepo(rr.FullName) && len(repos) < newReposMax {
			repos = append(repos, rr.FullName)
		}
	}
	if len(repos) == 0 {
		return
	}
	at := s.Now()
	start := func() {
		if !s.settingsReady() {
			s.Log.Warn("new repositories: saved settings are still loading, so they keep the defaults", "repos", len(repos))
			return
		}
		for _, repo := range repos {
			// Over its organization's cap: nothing is saved for a
			// repository that may never be taken on.
			ctx, cancel := context.WithTimeout(context.Background(), takeOnWait)
			code, _ := s.checkOrgRepo(ctx, repo)
			cancel()
			if code != 0 {
				s.Log.Info("new repository: not started on Small, its organization is at its cap of repositories or can't be counted just now", "repo", repo)
				continue
			}
			ctx, cancel = context.WithTimeout(context.Background(), newRepoWait)
			startInstalled(ctx, s, repo, at)
			cancel()
		}
	}
	s.goBackground("new repositories", start)
}

// newRepoWait bounds starting one repository of an installation event: what
// its code host and the levels above it say is read, then it is saved.
const newRepoWait = 30 * time.Second

// startInstalled starts repo, which the app was just installed on
// (startNewRepos). One that was worked in before (it has events or claims)
// keeps its mode (newRepoMode): Watch only is never saved on a guess.
func startInstalled(ctx context.Context, s *Server, repo string, at time.Time) {
	if _, saved := s.Settings.Get(repo); saved {
		return
	}
	mode := newRepoMode(ctx, s, repo)
	if mode != settings.ModeWatch {
		s.Log.Info("new repository: it doesn't start in Watch only, as it was used before, a mode is set above it, its check is required or one of these can't be read", "repo", repo, "mode", mode)
	}
	if !startNewRepo(ctx, s, repo, at, mode) && mode == settings.ModeWatch {
		s.startWatching(ctx, repo)
	}
}

// keyedLocks is a lock per key, held only while someone holds or waits for
// it: bounded by the deliveries running now, not by every repository ever
// seen.
type keyedLocks struct {
	mu sync.Mutex
	m  map[string]*keyedLock
}

type keyedLock struct {
	held  chan struct{} // holds one value while locked
	users int           // holding or waiting, under keyedLocks.mu
}

// lock takes key's lock, waiting at most until ctx ends, and returns its
// unlock.
func (k *keyedLocks) lock(ctx context.Context, key string) (func(), error) {
	k.mu.Lock()
	if k.m == nil {
		k.m = map[string]*keyedLock{}
	}
	l := k.m[key]
	if l == nil {
		l = &keyedLock{held: make(chan struct{}, 1)}
		k.m[key] = l
	}
	l.users++
	k.mu.Unlock()
	done := func() {
		k.mu.Lock()
		if l.users--; l.users == 0 {
			delete(k.m, key)
		}
		k.mu.Unlock()
	}
	select {
	case l.held <- struct{}{}:
		return func() { <-l.held; done() }, nil
	case <-ctx.Done():
		done()
		return nil, ctx.Err()
	}
}

// waiting is how many hold or wait for key's lock (for tests).
func (k *keyedLocks) waiting(key string) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	if l := k.m[key]; l != nil {
		return l.users
	}
	return 0
}

// forgetInstallation drops the app's cached tokens for the installation
// and repositories a delivery names.
func (s *Server) forgetInstallation(p *webhookPayload) {
	if s.App == nil {
		return
	}
	if p.Installation != nil {
		s.App.Forget(p.Installation.ID)
		if a := p.Installation.Account; a != nil {
			// Its permissions may have changed (new_permissions_accepted).
			s.forgetNoMembersRead(a.Login)
		}
	}
	for _, list := range [][]repoRef{p.Repositories, p.RepositoriesAdded, p.RepositoriesRemoved} {
		for _, rr := range list {
			if owner, name, ok := strings.Cut(rr.FullName, "/"); ok {
				s.App.ForgetRepo(owner, name)
			}
		}
	}
}

// forgetRepoIDs drops the kept repository IDs (RepoIDs) a delivery says
// may be wrong now, on this server copy and, through RepoIDs.Drop, on the
// others: a repository deleted, renamed or transferred (its old name, its
// new name and every name kept with its ID), or the app removed from it
// (the installation deleted, or repositories taken out of it). One the app
// was added to is dropped too, unless its ID is kept here: "no such repository" is kept for a minute
// (github.NoRepoTTL), and its settings couldn't be read that long after it was
// installed again (#1771). Like
// forgetInstallation it acts on any signed delivery, even a repeated or
// too-old one: dropping a kept ID only makes the next use read it from
// GitHub again (fail closed). A confirmed rename keeps the new name again
// (renameRepo). The error says the other copies couldn't be told.
func (s *Server) forgetRepoIDs(ctx context.Context, event string, p *webhookPayload) error {
	if s.RepoIDs == nil {
		return nil
	}
	var gone []repoRef
	switch {
	case event == "repository" && (p.Action == "deleted" || p.Action == "renamed" || p.Action == "transferred"):
		if p.Repository == nil {
			return nil
		}
		gone = append(gone, repoRef{FullName: p.Repository.FullName, ID: p.Repository.ID})
		if old := p.Changes.oldName(p.Repository); old != "" {
			gone = append(gone, repoRef{FullName: old})
		}
	case event == "installation" && p.Action == "deleted":
		gone = p.Repositories
	case event == "installation_repositories" && p.Action == "removed":
		gone = p.RepositoriesRemoved
	case event == "installation" && (p.Action == "created" || p.Action == "unsuspend"):
		gone = withoutID(s.RepoIDs, p.Repositories)
	case event == "installation_repositories" && p.Action == "added":
		gone = withoutID(s.RepoIDs, p.RepositoriesAdded)
	}
	if len(gone) == 0 {
		return nil
	}
	var names, ids []string
	for _, rr := range gone {
		if validRepo(rr.FullName) {
			names = append(names, rr.FullName)
		}
		if rr.ID > 0 {
			ids = append(ids, strconv.FormatInt(rr.ID, 10))
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return s.RepoIDs.Drop(ctx, names, ids)
}

// withoutID is those of list whose ID this copy doesn't keep, by name only.
func withoutID(ids *github.RepoIDs, list []repoRef) (out []repoRef) {
	for _, rr := range list {
		if _, err := ids.Cached(rr.FullName); err != nil {
			out = append(out, repoRef{FullName: rr.FullName})
		}
	}
	return out
}

// hookConfirmWait caps the reads that confirm one delivery's change (patient
// in tests through pageWait, #6004), and
// hookConfirmAtOnce is how many of them run at once.
const (
	hookConfirmWait   = 15 * time.Second
	hookConfirmAtOnce = 8
)

// hookConfirmed checks with the code host, in one read per valid
// repository in list, which of them the app reaches (reached) or no longer
// reaches (not reached), as the delivery says (#1808: each one, not only
// the first, so an old body with a mixed list changes only what is still
// true). It returns those confirmed; failed is true when a read failed or
// didn't finish in time, and that repository changes nothing. The list is
// as long as one delivery's body allows. A removal (not reached) of a
// repository this copy already marked removed (not suspended) counts as
// confirmed without a read, so each redelivery of a removal too long to
// read in time makes progress (#1819). Which removals count is the
// database's to say, in one read for the list (#1850): a repository it
// marks dropped (DroppedRepoStore), on any copy, as the app is cleared of
// that mark when added back; one it doesn't is read, even if this copy
// marked it. Without that store, or when the read fails, a repository
// counts only when this same delivery (key) confirmed it with a read
// before, within hookRecentFor (confirmedBy): a mark another delivery made
// may be older than the app being added back on another server copy, so
// it is read again (#1830).
func (s *Server) hookConfirmed(ctx context.Context, key string, list []repoRef, reached bool) (confirmed []repoRef, failed bool) {
	var dropped map[string]bool
	known := false // the database said which are dropped
	if !reached {
		var names []string
		for _, rr := range list {
			if validRepo(rr.FullName) {
				names = append(names, rr.FullName)
			}
		}
		dropped, known = s.reposDropped(ctx, names)
	}
	var todo []string
	dup := map[string]bool{}
	for _, rr := range list {
		name := strings.ToLower(rr.FullName)
		switch {
		case !validRepo(rr.FullName) || dup[name]:
			continue
		case !reached && known && dropped[name],
			!reached && !known && s.removedBy(rr.FullName, key):
			confirmed = append(confirmed, repoRef{FullName: rr.FullName})
		default:
			todo = append(todo, rr.FullName)
		}
		dup[name] = true
	}
	if len(todo) == 0 {
		return confirmed, false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pageWait(hookConfirmWait))
	defer cancel()
	const (
		unsure = iota
		yes
		no
	)
	got, errs, ids := make([]int, len(todo)), make([]error, len(todo)), make([]int64, len(todo))
	slots := make(chan struct{}, hookConfirmAtOnce)
	var wg sync.WaitGroup
	for i, repo := range todo {
		slots <- struct{}{}
		wg.Add(1)
		safe.Go("webhook: confirm install", func() { // a panic leaves it unsure: counted as unread
			defer func() { <-slots; wg.Done() }()
			owner, name, _ := strings.Cut(repo, "/")
			r, err := s.GitHub.GetRepo(ctx, owner, name)
			var ge *github.Error
			switch {
			case errors.As(err, &ge) && ge.Status == http.StatusNotFound, errors.Is(err, ghapp.ErrNotInstalled):
				got[i] = no
			case err != nil || r.ID <= 0:
				errs[i] = err
			default:
				got[i], ids[i] = yes, r.ID
			}
		})
	}
	wg.Wait()
	refused, unread := 0, 0
	var firstErr error
	for i, repo := range todo {
		switch {
		case got[i] == unsure:
			failed = true
			unread++
			if firstErr == nil {
				firstErr = errs[i]
			}
		case (got[i] == yes) == reached:
			// Reached: with the ID the code host just read (0 otherwise).
			confirmed = append(confirmed, repoRef{FullName: repo, ID: ids[i]})
		default:
			refused++
		}
	}
	if unread > 0 {
		s.Log.Warn("webhook: couldn't confirm a repository change with GitHub; nothing changed for those", "repos", unread, "err", firstErr)
	}
	if refused > 0 {
		s.Log.Info("webhook: GitHub doesn't confirm a repository change; nothing changed for those", "repos", refused, "reached", reached)
	}
	return confirmed, failed
}

// removedBy says whether this copy marked repo removed (the app
// uninstalled or taken off it, not only suspended) as the delivery with
// key confirmed, within hookRecentFor.
func (s *Server) removedBy(repo, key string) bool {
	if key == "" {
		return false
	}
	now := s.Now()
	rr := s.removedRepos()
	rr.mu.Lock()
	defer rr.mu.Unlock()
	m, ok := rr.at[strings.ToLower(repo)]
	return ok && !m.suspended && m.by == key && !now.Before(m.byAt) && now.Sub(m.byAt) < hookRecentFor
}

// hookUnconfirmed answers a delivery none of whose changes GitHub
// confirmed: 503 when a read failed, so it can be redelivered, or 200
// saying nothing changed.
func hookUnconfirmed(w http.ResponseWriter, failed bool) {
	if failed {
		w.Header().Set("Retry-After", "60")
		http.Error(w, errHookRetry.Error(), http.StatusServiceUnavailable)
		return
	}
	hookReply(w, "GitHub doesn't confirm this change; nothing changed.")
}
