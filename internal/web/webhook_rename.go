package web

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// RepoRenamer moves what the database keeps for a repository (its
// settings, launchers and access keys, found by code host and ID) to its
// new name (store.DB.RenameRepo). The launcher store implements it; without
// it a rename moves only what this server copy holds in memory.
type RepoRenamer interface {
	RenameRepo(ctx context.Context, host, id, newName string) (int64, error)
}

// RepoRenamerFrom is RepoRenamer for a store that also takes a name the
// repository had (store.DB.RenameRepoFrom, #4268), so it keeps the history
// of a repository that has no other saved rows when the organization it
// left is deleted. The webhook uses it when the store has it.
type RepoRenamerFrom interface {
	RenameRepoFrom(ctx context.Context, host, id, newName, oldName string) (int64, error)
}

// RenameLocker takes a repository's rename lock across server copies
// (store.DB.LockRename), by code host and ID, waiting at most until ctx
// ends; unlock lets go of it. The launcher store implements it; without
// it (no database) only this copy's own lock (renameLocks) holds. An error
// (the lock not taken in time, or no database just now) fails the
// delivery, so it can be redelivered.
type RenameLocker interface {
	LockRename(ctx context.Context, host, id string) (unlock func(), err error)
}

// renameWait caps a rename delivery's answer, counted from when it
// arrived (webhook): the steps before the rename, confirming it with the
// code host, waiting for another delivery of the same repository and
// saving it all fit in it. It is under the 10 seconds GitHub waits for an
// answer, so a slow delivery fails here (and is redelivered) rather than
// being cut off by GitHub while this copy still applies it.
const renameWait = 8 * time.Second

// renameLocks makes deliveries for one repository (by code host and ID)
// confirm and apply their rename one after the other: a redelivery and the
// original, or A→B and B→C, never interleave. Shared by every Server in
// the process, as a repository is. Across server copies, the database's
// lock (RenameLocker) is taken behind it, so one copy waits on the
// database with one connection per repository, not one per delivery.
var renameLocks keyedLocks

// errRenameUnconfirmed: the rename couldn't be checked with the code host
// or saved; the delivery fails, so it can be redelivered.
var errRenameUnconfirmed = errors.New("Mergepace couldn't confirm this repository's new name with GitHub or save it just now. Redeliver this event from the app's Advanced settings on GitHub in a few minutes.")

// renameRepo applies a repository renamed or transferred delivery: the
// repository's settings, launchers and access keys (kept by its code host
// and ID) follow it to its new name, and the old name stops meaning it in
// the ID cache. Only deliveries for an installation count, and only once
// the code host confirms the new name is the repository's name now (its
// answer for the new name has the delivery's ID and that very name: the
// app is installed on it, and it wasn't renamed again since): anything
// else is ignored. A transfer to another owner also pauses the
// repository's own launchers (docs/design/projects/README.md, "Stable
// identities": they were set up for the old owner; someone with write
// access resumes them), before anything moves: a pause that fails leaves
// the rename unapplied. A rename that can't be confirmed or saved returns
// errRenameUnconfirmed; applying it again changes nothing more, so a
// redelivery is safe. Deliveries for one repository are confirmed and
// applied one at a time (renameLocks, then RenameLocker across server
// copies), all within renameWait of the delivery's arrival (arrived, on
// the server's clock).
func (s *Server) renameRepo(ctx context.Context, arrived time.Time, repo *webhookRepo, oldName string, transferred, installed bool) error {
	return s.renameRepoFrom(ctx, arrived, repo, oldName, "", transferred, installed)
}

// renameRepoFrom is renameRepo for a delivery that names the account ID
// of the repository's owner before (oldOwnerID, "" when it doesn't): its
// levels follow too (moveHostLevels).
func (s *Server) renameRepoFrom(ctx context.Context, arrived time.Time, repo *webhookRepo, oldName, oldOwnerID string, transferred, installed bool) error {
	ctx, cancel := s.renameContext(ctx, arrived)
	defer cancel()
	// The old name's place moves whenever the delivery names both names,
	// even when the rest can't be confirmed or saved here (not installed,
	// no ID cache or code host client): the old name must not keep it.
	// It gets renamePlaceWait of the deadline at most (moveRepo's own
	// cap, takeOnWait, is longer), so the confirming below keeps the rest.
	if repo != nil && oldName != "" && repo.FullName != "" {
		pctx, cancelPlace := context.WithTimeout(ctx, renamePlaceWait)
		s.moveRenamedPlace(pctx, oldName, repo.FullName, repoOwnerID(repo))
		cancelPlace()
	}
	if !installed || repo == nil || repo.ID <= 0 || repo.FullName == "" || s.RepoIDs == nil || s.GitHub == nil {
		return nil
	}
	owner, name, ok := strings.Cut(repo.FullName, "/")
	if !ok || !github.ValidRepo(owner, name) {
		return nil
	}
	host := s.GitHub.Host()
	if host == "" {
		return nil
	}
	newName, id := repo.FullName, strconv.FormatInt(repo.ID, 10)
	// What is left of renameWait once the place has moved.
	ctx, cancelLeft := s.renameContext(ctx, arrived)
	defer cancelLeft()
	unlock, err := renameLocks.lock(ctx, host+"/"+id)
	if err != nil {
		s.Log.Warn("webhook: a rename of the same repository took too long", "repo", newName)
		return errRenameUnconfirmed
	}
	defer unlock()
	if rl, ok := s.Launch.Store.(RenameLocker); ok {
		unlockCopies, err := rl.LockRename(ctx, host, id)
		if err != nil {
			s.Log.Warn("webhook: a rename of the same repository on another server copy took too long, or the database didn't answer", "repo", newName, "err", err)
			return errRenameUnconfirmed
		}
		defer unlockCopies()
	}
	// Read it fresh: the delivery says what changed, the code host says
	// whether it is so now and whether the app is installed on it. The
	// name in its answer counts too: GitHub still answers for a
	// repository's old names, so a late or redelivered A→B delivery after
	// a B→C rename gets C's answer for B, and must not move anything back.
	got, err := s.GitHub.GetRepo(ctx, owner, name)
	var ge *github.Error
	switch {
	case errors.As(err, &ge) && ge.Status == http.StatusNotFound, errors.Is(err, ghapp.ErrNotInstalled):
		s.Log.Info("webhook: rename ignored, the app isn't installed on the repository", "repo", newName)
		return nil
	case err != nil || got.ID <= 0:
		return errRenameUnconfirmed
	case strconv.FormatInt(got.ID, 10) != id:
		// Another repository has the name now: a later delivery says so.
		s.Log.Info("webhook: rename ignored, the name has another ID now", "repo", newName)
		return nil
	case !strings.EqualFold(got.FullName, newName):
		// Renamed again since: a later delivery moves it there.
		s.Log.Info("webhook: rename ignored, the repository has another name now", "repo", newName)
		return nil
	}
	// A transfer pauses the launchers first, where they are kept now: by
	// code host and ID, under whatever name (an earlier rename never
	// applied, or a transfer that names no old owner), or, with a store
	// that can't find them so, under the old name and the new one (a
	// redelivery). If it fails, nothing has moved yet. Pausing again
	// changes nothing.
	paused := 0
	if transferred {
		if err := s.pauseTransferredLaunchers(ctx, oldName, newName, host, id, &paused); err != nil {
			s.Log.Error("webhook: pausing a transferred repository's launchers", "repo", newName, "err", err)
			return errRenameUnconfirmed
		}
	}
	// The ID cache first: the old name stops meaning this repository. It
	// holds what GitHub just said, so it is right even if saving below
	// fails.
	s.RepoIDs.Set(newName, id)
	var renamed func() error
	if rr, ok := s.Launch.Store.(RepoRenamerFrom); ok {
		renamed = func() error { _, err := rr.RenameRepoFrom(ctx, host, id, newName, oldName); return err }
	} else if rr, ok := s.Launch.Store.(RepoRenamer); ok {
		renamed = func() error { _, err := rr.RenameRepo(ctx, host, id, newName); return err }
	}
	if renamed != nil {
		if err := renamed(); err != nil {
			s.Log.Error("webhook: saving a repository rename", "repo", newName, "err", err)
			return errRenameUnconfirmed
		}
	}
	if s.Settings != nil {
		// As the database does: settings left under the new name without
		// an ID were made for no repository that has it now, so they are
		// marked gone before the repository's own move in, and no later
		// ID fill can hand them to this repository. (Settings of another
		// repository, with its ID, are never used for this one.)
		s.Settings.FillIDs(newName, host, settings.RepoIDGone)
		s.Settings.Rename(host, id, newName)
	}
	s.Issued.Rename(host, id, newName)
	// Once more under the new name: launchers kept under a name this
	// delivery doesn't know (a rename missed before) moved there too.
	if transferred {
		if err := s.pauseMovedLaunchers(ctx, newName, host, id, &paused); err != nil {
			s.Log.Error("webhook: pausing a transferred repository's launchers", "repo", newName, "err", err)
			return errRenameUnconfirmed
		}
	}
	if err := s.moveHostLevels(ctx, got, repo, oldName, oldOwnerID, host, transferred, paused); err != nil {
		s.Log.Error("webhook: saving a repository rename at its levels", "repo", newName, "err", err)
		return errRenameUnconfirmed
	}
	s.Log.Info("repository renamed", "repo", newName, "id", id, "transferred", transferred)
	return nil
}

// HostLevelsStore applies the code host's own events to settings at
// levels (docs/design/projects/README.md, "Stable identities"):
// *store.DB is one.
type HostLevelsStore interface {
	MoveHostRepo(ctx context.Context, m store.HostRepoMove) (store.HostRepoMoved, error)
	RenameHostOrg(ctx context.Context, host, ownerID, from, login string) (bool, error)
	NameHostOwner(ctx context.Context, host, ownerID, login, kind string) (bool, error)
	HostOrgRepoNames(ctx context.Context, host, ownerID string) ([]string, error)
	UninstallHostOrg(ctx context.Context, host, ownerID, login, kind string, at time.Time) error
	InstallHostOrg(ctx context.Context, host, ownerID, login string, repos []store.Repository) (bool, error)
}

// listedRepos is list's repositories with an ID the code host gave (their
// full name and ID), for InstallHostOrg.
func listedRepos(list []repoRef) []store.Repository {
	var out []store.Repository
	for _, rr := range list {
		if rr.ID > 0 && validRepo(rr.FullName) {
			out = append(out, store.Repository{RepoID: strconv.FormatInt(rr.ID, 10), Name: rr.FullName})
		}
	}
	return out
}

// errOrgRenameUnconfirmed: the organization's new name couldn't be
// checked with the code host or saved; the delivery fails, so it can be
// redelivered.
var errOrgRenameUnconfirmed = errors.New("Mergepace couldn't confirm this organization's new name with GitHub or save it just now. Redeliver this event from the app's Advanced settings on GitHub in a few minutes.")

// renameOrg applies an organization renamed delivery at its levels
// (store.RenameHostOrg): its stored name, and its repositories' names in
// its projects and on their own settings, follow, with an audit entry.
// The event names only the organization, and an old delivery sent again
// mustn't name it back, so the new name counts only once the code host
// confirms it: one of the organization's stored repositories
// (store.HostOrgRepoNames) read under the new login answers with the
// organization's ID and that login. A read that fails fails the delivery
// (redelivered); with no repository to read, or none that confirms it,
// nothing changes (installation deliveries carry the name later).
func (s *Server) renameOrg(ctx context.Context, arrived time.Time, p *webhookPayload) error {
	db := s.hostLevels()
	if db == nil || p.Organization == nil || p.Organization.ID <= 0 || s.GitHub == nil {
		return nil
	}
	login := p.Organization.Login
	if !github.ValidRepo(login, "x") {
		return nil
	}
	host := s.GitHub.Host()
	if host == "" {
		return nil
	}
	ctx, cancel := s.renameContext(ctx, arrived)
	defer cancel()
	ownerID := strconv.FormatInt(p.Organization.ID, 10)
	names, err := db.HostOrgRepoNames(ctx, host, ownerID)
	if err != nil {
		s.Log.Error("webhook: reading a renamed organization's repositories", "org", login, "err", err)
		return errOrgRenameUnconfirmed
	}
	for _, n := range names {
		_, name, _ := strings.Cut(n, "/")
		if !github.ValidRepo(login, name) {
			continue
		}
		got, err := s.GitHub.GetRepo(ctx, login, name)
		var ge *github.Error
		switch {
		case errors.As(err, &ge) && ge.Status == http.StatusNotFound, errors.Is(err, ghapp.ErrNotInstalled):
			continue // gone, or renamed since: another may answer
		case err != nil:
			return errOrgRenameUnconfirmed
		case got.Owner.ID != p.Organization.ID || !strings.EqualFold(got.Owner.Login, login):
			// The login is another account's now, or renamed again since:
			// a later delivery says so.
			s.Log.Info("webhook: organization rename ignored, GitHub names another owner for it now", "org", login)
			return nil
		}
		from := ""
		if p.Changes != nil && p.Changes.Login != nil && github.ValidRepo(p.Changes.Login.From, "x") {
			from = p.Changes.Login.From
		}
		if _, err := db.RenameHostOrg(ctx, host, ownerID, from, got.Owner.Login); err != nil {
			s.Log.Error("webhook: saving an organization rename", "org", login, "err", err)
			return errOrgRenameUnconfirmed
		}
		s.Log.Info("organization renamed", "org", got.Owner.Login, "id", ownerID)
		return nil
	}
	s.Log.Info("webhook: organization rename not confirmed: none of its repositories known here answers under the new name", "org", login)
	return nil
}

// hostLevels is the levels database as a HostLevelsStore, or nil without
// one (or while it isn't connected).
func (s *Server) hostLevels() HostLevelsStore {
	if s.LevelsDB == nil {
		return nil
	}
	db := s.LevelsDB()
	if v := reflect.ValueOf(db); db == nil || v.Kind() == reflect.Pointer && v.IsNil() {
		return nil
	}
	h, _ := db.(HostLevelsStore)
	return h
}

// moveHostLevels applies a confirmed rename or transfer at the
// repository's levels (store.MoveHostRepo): its names follow, and a
// transfer leaves its project and its old organization's values and
// locks, with an audit entry listing what got looser and the launchers
// paused (paused), and its open pull requests queued for a recheck. got
// is the code host's answer for the new name; its owner wins over the
// delivery's. Without a levels database, or an owner ID from either, it
// changes nothing.
func (s *Server) moveHostLevels(ctx context.Context, got github.Repo, repo *webhookRepo, oldName, oldOwnerID, host string, transferred bool, paused int) error {
	db := s.hostLevels()
	if db == nil {
		return nil
	}
	ownerID, login := got.Owner.ID, got.Owner.Login
	if ownerID <= 0 {
		ownerID, login = repoOwnerID(repo), ""
	}
	if ownerID <= 0 {
		s.Log.Warn("webhook: a renamed repository's owner isn't known, so its levels keep their names", "repo", got.FullName)
		return nil
	}
	if login == "" {
		login, _, _ = strings.Cut(got.FullName, "/")
	}
	server, _ := s.serverLevel()
	moved, err := db.MoveHostRepo(ctx, store.HostRepoMove{
		Repo: store.Repository{Host: host, OwnerID: strconv.FormatInt(ownerID, 10), RepoID: strconv.FormatInt(got.ID, 10),
			OwnerLogin: login, Name: got.FullName},
		OldName: oldName, OldOwnerID: oldOwnerID, Transferred: transferred, Paused: paused, Server: &server,
	})
	if err != nil {
		return err
	}
	if moved.Transferred {
		s.Log.Info("repository moved to another organization: it follows the new organization's settings", "repo", got.FullName,
			"left_project", moved.LeftProject.Name, "looser", moved.Looser)
	}
	return nil
}

// renamePlaceWait bounds moving a renamed repository's place (an earlier
// step of renameRepo): at most a quarter of renameWait, so confirming and
// saving the rename keep the rest.
const renamePlaceWait = renameWait / 4

// renameContext is ctx, not cut off when GitHub hangs up, ending
// renameWait after arrived (on the server's clock) or at ctx's own
// deadline, whichever comes first.
//
// The time already taken comes from s.Now and the deadline is set on
// time.Now: right because s.Now is time.Now in production. Tests that
// move s.Now ahead make earlier steps look slower, which only shortens
// the deadline.
func (s *Server) renameContext(ctx context.Context, arrived time.Time) (context.Context, context.CancelFunc) {
	deadline := time.Now().Add(renameWait - s.Now().Sub(arrived))
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	return context.WithDeadline(context.WithoutCancel(ctx), deadline)
}

// pauseTransferredLaunchers pauses, before a transfer moves anything, the
// launchers of the repository with code host and ID host and id. A store
// that finds launchers by ID (RepoLaunchersByIDReader) finds those not
// paused under any name, a page at a time: they are paused and read
// again until none is left, so no launcher moves to the new name
// unpaused; a read that fails, or launchers still left after
// pauseByIDPasses reads, fail (the delivery is redelivered). Otherwise,
// or when the store can't tell the ID, they are looked for under oldName
// and newName.
func (s *Server) pauseTransferredLaunchers(ctx context.Context, oldName, newName, host, id string, n *int) error {
	if rd, ok := s.Launch.Store.(RepoLaunchersByIDReader); ok {
		err := s.pauseByIDCount(ctx, rd, host, id, n)
		if !errors.Is(err, launcher.ErrRepoIDUnknown) {
			return err
		}
	}
	for _, name := range []string{oldName, newName} {
		if !validRepo(name) {
			continue
		}
		if err := s.pauseMovedLaunchers(ctx, name, host, id, n); err != nil {
			return err
		}
	}
	return nil
}

// pauseByIDPasses bounds the reads of pauseByID: each pauses up to a
// page of launchers (the store's cap, 100), far more than a repository
// has.
const pauseByIDPasses = 20

// errLaunchersLeft is pauseByID's when launchers not paused are still
// left after pauseByIDPasses reads.
var errLaunchersLeft = errors.New("launchers not paused are still left after pausing them")

// errNothingToPause is pauseByID's when a read by ID gives launchers but
// none of them is one to pause (each already paused, or of another
// repository): the store broke its contract, so the transfer fails closed
// rather than move launchers that may not be paused.
var errNothingToPause = errors.New("the launchers read by repository ID were none to pause")

// pauseByID pauses the launchers not paused of the repository with code
// host and ID host and id, reading them from rd until it gives none. A
// launcher moved by another server copy while being paused is found again
// under its new name on the next read. A read that gives launchers, none
// of them to pause, fails with errNothingToPause.
func (s *Server) pauseByID(ctx context.Context, rd RepoLaunchersByIDReader, host, id string) error {
	var n int
	return s.pauseByIDCount(ctx, rd, host, id, &n)
}

// pauseByIDCount is pauseByID, adding the launchers it paused to n.
func (s *Server) pauseByIDCount(ctx context.Context, rd RepoLaunchersByIDReader, host, id string, n *int) error {
	for range pauseByIDPasses {
		list, err := rd.RepoLaunchersByID(ctx, host, id)
		if err != nil {
			return err
		}
		todo := 0
		for _, l := range list {
			if l.Paused || l.Host != host || l.RepoID != id {
				continue
			}
			todo++
			if err := s.pauseMovedLauncher(ctx, l, host, id, n); err != nil {
				return err
			}
		}
		if len(list) == 0 {
			return nil
		}
		if todo == 0 {
			return errNothingToPause
		}
	}
	return errLaunchersLeft
}

// moveRenamedPlace moves a renamed repository's place in its
// organization's cap of repositories to its new name, with its owner's
// recorded account ID when ownerID (the delivery's owner) is that ID; a
// failure is logged.
func (s *Server) moveRenamedPlace(ctx context.Context, oldName, newName string, ownerID int64) {
	if err := s.moveRepo(ctx, oldName, newName, ownerID); err != nil {
		s.Log.Warn("webhook: moving a renamed repository's place", "repo", newName, "err", err)
	}
}

// pauseMovedLaunchers pauses the launchers of the repository with code
// host and ID host and id, now under repo, after a transfer to another
// owner, adding those it paused to n. Launchers already paused are left
// as they are.
func (s *Server) pauseMovedLaunchers(ctx context.Context, repo, host, id string, n *int) error {
	if s.Launch.Store == nil {
		return nil
	}
	list, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		return err
	}
	for _, l := range list {
		if err := s.pauseMovedLauncher(ctx, l, host, id, n); err != nil {
			return err
		}
	}
	return nil
}

// pauseMovedLauncher pauses l, where it is kept now, when it belongs to
// the repository with code host and ID host and id and isn't paused yet,
// counting it in n.
func (s *Server) pauseMovedLauncher(ctx context.Context, l launcher.Launcher, host, id string, n *int) error {
	if l.Paused || l.Host != host || l.RepoID != id {
		return nil
	}
	ok, err := s.Launch.Store.SetLauncherPaused(ctx, l.Repo, l.ID, true)
	if err != nil {
		return err
	}
	if !ok {
		// Removed, or moved to another name by another server copy, since
		// it was read. Removed starts nothing. Moved is found again: by
		// ID, pauseByID reads again until none is left unpaused; by name,
		// renameRepo pauses under the new name once more after the move.
		s.Log.Info("launcher gone from its name while pausing it, looked for again", "repo", l.Repo, "launcher", l.ID)
		return nil
	}
	*n++
	s.Log.Info("launcher paused: its repository moved to another owner", "repo", l.Repo, "launcher", l.ID)
	return nil
}
