package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/store"
)

// "Delete this organization's data" (#1906; trust design, section 13). It
// belongs on the organization's Settings, which aren't built yet, so until
// then it sits at the bottom of each repository's Stop using Mergepace
// page. It shows only to the owner of a personal account (the signed-in
// login is the repository's owner) and to an admin of an organization
// (#2184: an admin of the repository whom the code host also names as an
// admin of its organization; anything else, a failed read included, keeps
// it hidden: fail closed). Pressing it asks the database to delete
// the organization's data (store.AskOrgDelete); the batches run apart
// from the request (runOrgDeletes), sealed secrets first, on whichever
// server copy gets to each batch first, and the page shows how far they
// got. Nothing on the code host changes.

// OrgDeleteStore deletes an organization's data in batches; store.DB is
// the PostgreSQL one.
type OrgDeleteStore interface {
	AskOrgDelete(ctx context.Context, d store.OrgDelete, now time.Time) (store.OrgDelete, error)
	OrgDeleteOf(ctx context.Context, org string) (store.OrgDelete, bool, error)
	// OrgDeletesOf reads the deletions of up to store.MaxOrgsPage
	// organizations in one read, by organization in lower case.
	OrgDeletesOf(ctx context.Context, orgs []string) (map[string]store.OrgDelete, error)
	DeleteOrgBatch(ctx context.Context, now time.Time, limit int) (store.OrgDelete, bool, error)
	OrgUninstalled(ctx context.Context, org, host, ownerID string, repos []string, at time.Time) error
	OrgInstalled(ctx context.Context, org string) (bool, error)
	OrgUninstallsToCheck(ctx context.Context, now time.Time, limit int) ([]store.OrgDelete, error)
	OrgUninstallChecked(ctx context.Context, org string, now time.Time) error
}

// orgDeleteStore is the database that deletes organizations' data, or nil
// without one.
func (s *Server) orgDeleteStore() OrgDeleteStore {
	if db := s.signIns(); db != nil {
		if o, ok := db.(OrgDeleteStore); ok {
			return o
		}
	}
	if s.Launch.Store != nil {
		if o, ok := s.Launch.Store.(OrgDeleteStore); ok {
			return o
		}
	}
	return nil
}

// orgDeleteView is the page's "Delete this organization's data" part.
type orgDeleteView struct {
	// Owner is the organization (or personal account) as in the
	// repository's name.
	Owner string
	// Deleting: under way, Done rows of about Total (shown once
	// HasTotal: the total is counted).
	Deleting    bool
	Done, Total int64
	HasTotal    bool
	// Confirming: due after an uninstall, waiting for the code host to
	// confirm the app is still uninstalled before it starts.
	Confirming bool
	// Error, when set, is why pressing the button didn't start it, shown
	// next to the button.
	Error string
	// Finished is when the last deletion ended (zero if none).
	Finished time.Time
	// Due is when deleting starts, for one waiting 30 days after the app
	// was uninstalled everywhere (zero if none).
	Due time.Time
	// Unread: how far it got couldn't be read just now.
	Unread bool
	// Pressed: Refused answers a press of the button (shown as an alert),
	// not a plain visit (a grey hint).
	Pressed bool
	// Refused, when set, says why there's no button and what to do
	// instead (errOwnerUnchecked, errOwnerUnrecorded).
	Refused string
	// Uninstall: removing the app is the way left (errOwnerUnrecorded).
	Uninstall bool
	// MembersURL, with Refused, is the installation's page on the code
	// host where the organization's owners accept "Members: read"
	// (errNoMembersRead).
	MembersURL string
	// Retrying: its last batch failed (the database says so, the same on
	// every server copy), so it waits a little and tries again on its own.
	// A batch that waited for its code host (NoHost) didn't fail, so it is
	// said next to NoHost only after a real failure (#2437).
	Retrying bool
	// NoHost: under way without its code host (store.OrgDelete.Host), so
	// its projects and its repositories' settings wait until it is asked
	// again with one (store.AskOrgDelete): its batches end waiting
	// (WaitsForHost), which isn't a failure that goes away on its own.
	// CanFillHost: this server knows its code host, so pressing the
	// button again gives it. ServerAdmin, with NoHost and not
	// CanFillHost: the reader runs this server, so the page tells them
	// what to do rather than to ask whoever runs it.
	NoHost, CanFillHost bool
	ServerAdmin         bool
}

// errOwnerUnchecked is mayDeleteOrg's error when the owner's account
// couldn't be checked just now (the code host is down, slow or limited,
// or what Mergepace recorded couldn't be read).
var errOwnerUnchecked = errors.New("the owner's account couldn't be checked")

// errNoMembersRead is mayDeleteOrg's error when the person is an admin of
// the repository but the app can't tell the organization's admins apart:
// its installation hasn't accepted "Members: read" (github.ErrNoMembersRead).
// Nobody is let through; the page says how to accept it.
var errNoMembersRead = errors.New(`the app's "Members: read" permission isn't accepted`)

// noMembersReadError is errNoMembersRead with the installation's page on
// the code host (url, "" if none), read with the check, so the page
// doesn't read the installation again.
type noMembersReadError struct{ url string }

func (noMembersReadError) Error() string        { return errNoMembersRead.Error() }
func (noMembersReadError) Is(target error) bool { return target == errNoMembersRead }

// noMembersReadText is where the button would be on errNoMembersRead,
// followed by the link to MembersURL: the projects design's words for the
// same missing permission (docs/design/projects, "New app permission").
func noMembersReadText(owner string) string {
	return "Mergepace can't tell who administers " + owner + " yet. An owner of " + owner + ` gives the Mergepace app "Members: read" on ` + hostName + "."
}

// errOwnerUnrecorded is mayDeleteOrg's error when the code host says the
// session's account owns the repository but Mergepace has recorded no ID
// that ties that account to the data it keeps under the owner's name: it
// can't tell the real owner from whoever took a renamed owner's old login
// (and made a repository under the old name), so it refuses. Removing the
// app is the way left: Mergepace deletes the data 30 days later.
var errOwnerUnrecorded = errors.New("the owner's account isn't recorded")

// Where the button would be, when the person may not press it.
var (
	ownerUncheckedText  = "Mergepace couldn't check this account with " + hostName + ". Try again in a minute."
	ownerUnrecordedText = "Mergepace hasn't recorded who owns this data yet, so it can't confirm this account does. The next push or pull request in each of its repositories records it: then come back here. To delete now, remove the Mergepace app from this account and add it again: Mergepace deletes its data 30 days later."
	// On a server without the GitHub App there's no app to remove: a
	// repository it first took on through the API keeps no owner ID (IDs
	// come only from signed deliveries), so whoever runs it removes the
	// owner (#2222): on the page, as on /admin, for them (with a
	// database; without one, a restart forgets it, and claims kept in a
	// state file expire), and with no server
	// path for anyone else (#2368).
	ownerUnrecordedNoAppText      = "Mergepace can't confirm this account owns this data on this server. Ask whoever runs this server to remove it."
	ownerUnrecordedNoAppAdminText = "Mergepace can't confirm this account owns this data on this server. As whoever runs this server, you can remove it below."
	ownerUnrecordedNoAppNoDBText  = "Mergepace can't confirm this account owns this data on this server. This server has no database, so what Mergepace keeps here goes when it restarts, and its agents' claims when they expire."
)

// noMembersReadView is the refusal on errNoMembersRead (err): one line,
// with the link to the installation's page on the code host, where the
// organization's owners accept the permission: the one the check read
// (noMembersReadError), or else the organization's installations, from the
// code host adapter (codehost.PageOwnerInstall).
func (s *Server) noMembersReadView(repo string, err error) *orgDeleteView {
	owner, _, _ := strings.Cut(repo, "/")
	var e noMembersReadError
	link := ""
	if errors.As(err, &e) {
		link = e.url
	}
	if link == "" {
		if l, ok := hostWeb(s.webBase()).PageLink(codehost.PageOwnerInstall, repo); ok {
			link = l.URL
		}
	}
	return &orgDeleteView{Owner: owner, Refused: noMembersReadText(owner), MembersURL: link}
}

// ownerUnrecordedView is the refusal when nothing recorded ties the
// account to the data: remove the app, or, on a server without the
// GitHub App, Remove below for whoever runs it (renderStop), a restart
// without a database, or else ask them.
func (s *Server) ownerUnrecordedView(r *http.Request, owner string) *orgDeleteView {
	if s.App != nil {
		return &orgDeleteView{Owner: owner, Refused: ownerUnrecordedText, Uninstall: true}
	}
	text := ownerUnrecordedNoAppText
	if s.serverAdmin(r) {
		text = ownerUnrecordedNoAppNoDBText
		if s.orgDeleteStore() != nil {
			text = ownerUnrecordedNoAppAdminText
		}
	}
	return &orgDeleteView{Owner: owner, Refused: text}
}

// mayDeleteOrg says whether the person may delete the data of repo's
// owner, and if so answers the owner's account ID (0: no). Only the owner
// of a personal account, or an admin of an organization (orgAdminOf), may,
// signed in. Both must hold (#2043):
//   - the code host's answer for repo names the owner by its account ID,
//     not only its login (for a personal account, the session's own ID):
//     after a rename, a session that still carries the old login must not
//     reach whoever took that login since;
//   - the owner's account ID Mergepace recorded matches. A login alone
//     proves nothing, since whoever takes a renamed owner's old login can
//     make a repository under the old name. A repository's ID in its saved
//     settings proves nothing either: that person can install the app on
//     their own repository under the old login and save its settings,
//     which records that repository's ID.
//
// What is recorded, and what it guarantees (#2052, #2184):
//   - the ID recorded when the owner's repositories were taken on
//     (RepoOwnerStore): written once per repository and never from another
//     account, so whoever takes the old login can't change it. But the rows
//     of repositories the app was removed from go after 7 days, so between
//     then and the deletion 30 days after the uninstall, that person can
//     install on their own repository and be the only ID recorded;
//   - the ID recorded for a deletion on the same code host (OrgDeleteOf:
//     the uninstall's, or an earlier deletion's), kept until it is done.
//
// So: a deletion on this code host that records another ID refuses, at
// any time (whoever took the old login never matches the real owner's
// uninstall). Otherwise, once any repository records an ID, it must be
// the owner's and the only one; a repository taken on without an ID
// (before migration 0068) is passed over only when the deletion's record
// matches too. With no repository recording an ID, the deletion's record
// must match, as before.
//
// Otherwise the answer is no (fail closed): with errOwnerUnchecked when
// something couldn't be read, so the owner is told to try again; with
// errOwnerUnrecorded when the code host names the owner but nothing
// recorded matches; with errNoMembersRead when a repository admin of an
// organization can't be told apart from its admins (orgAdminOf); with no
// error for no code host, no such repository,
// another owner or not an admin of the organization. fresh asks the code
// host for the person's access afresh (for the button), not from the
// last few minutes' answers (for the page).
func (s *Server) mayDeleteOrg(r *http.Request, repo string, fresh bool) (int64, error) {
	owner, name, _ := strings.Cut(repo, "/")
	login, id := s.userID(r)
	if s.Auth == nil || id <= 0 || owner == "" || s.GitHub == nil {
		return 0, nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), takeOnWait)
	defer cancel()
	personal := strings.EqualFold(login, owner)
	if !personal {
		switch admin, err := s.orgAdminOf(ctx, login, id, repo, fresh); {
		case err != nil:
			return 0, err
		case !admin:
			return 0, nil
		}
	}
	info, err := s.GitHub.GetRepo(ctx, owner, name)
	if err != nil {
		var ge *github.Error
		if errors.As(err, &ge) && (ge.Status == http.StatusNotFound || ge.Status == http.StatusGone) {
			return 0, nil
		}
		s.Log.Warn("delete organization data: couldn't read the repository's owner; refused", "repo", repo, "err", err)
		return 0, errOwnerUnchecked
	}
	if info.ID <= 0 || info.Owner.ID <= 0 || !strings.EqualFold(info.Owner.Login, owner) || personal && info.Owner.ID != id {
		return 0, nil
	}
	ownerID := info.Owner.ID
	want := strconv.FormatInt(ownerID, 10)
	// What a deletion on this code host recorded.
	deletion := false
	if host := s.GitHub.Host(); host != "" {
		if db := s.orgDeleteStore(); db != nil {
			d, found, err := db.OrgDeleteOf(ctx, owner)
			if err != nil {
				s.Log.Warn("delete organization data: couldn't read the owner's recorded account ID; refused", "org", owner, "err", err)
				return 0, errOwnerUnchecked
			}
			if found && d.Host == host && d.OwnerID != "" {
				if d.OwnerID != want {
					return 0, errOwnerUnrecorded
				}
				deletion = true
			}
		}
	}
	if ow := s.repoOwners(); ow != nil {
		got, err := ow.OwnerIDOf(ctx, owner)
		if err != nil {
			s.Log.Warn("delete organization data: couldn't read the owner's recorded account ID; refused", "org", owner, "err", err)
			return 0, errOwnerUnchecked
		}
		if len(got.IDs) > 0 {
			if len(got.IDs) != 1 || got.IDs[0] != ownerID || got.Unrecorded && !deletion {
				return 0, errOwnerUnrecorded
			}
			return ownerID, nil
		}
	}
	if deletion {
		return ownerID, nil
	}
	return 0, errOwnerUnrecorded
}

// orgAdminOf says whether the signed-in person (login, account ID id) is an
// admin of repo's organization: an admin of repo, whom the code host also
// names as an admin of the organization, both asked by the session's
// account ID (so a renamed login taken by someone else since doesn't
// count). A repository admin who isn't the organization's admin, a member,
// an answer for another account, an answer it doesn't know or any error is
// no (fail closed); a repository admin whom the code host can't place in
// the organization because the app hasn't accepted "Members: read" is no
// with errNoMembersRead, so the page can say how to accept it.
func (s *Server) orgAdminOf(ctx context.Context, login string, id int64, repo string, fresh bool) (bool, error) {
	if s.App == nil || login == "" || id <= 0 {
		return false, nil
	}
	perm, err := s.permission(ctx, login, id, repo, fresh)
	if errors.Is(err, errNoKeptRole) { // a kept-only page: not asked, not refused
		return false, nil
	}
	if err != nil {
		s.Log.Warn("delete organization data: couldn't check the person's access; refused", "repo", repo, "err", err)
		return false, nil
	}
	if perm != "admin" {
		return false, nil
	}
	owner, name, _ := strings.Cut(repo, "/")
	role, err := s.orgRole(ctx, owner, name, login, id, fresh)
	if errors.Is(err, errNoKeptRole) || keptHost(ctx) && errors.Is(err, github.ErrNoMembersRead) {
		return false, nil // a kept-only page never reads the code host
	}
	if errors.Is(err, github.ErrNoMembersRead) {
		// The installation is read once per request: its page goes with
		// the error, for the page's link.
		if accepted, link := s.membersRead(ctx, owner, name); !accepted {
			return false, noMembersReadError{url: link}
		}
	}
	if err != nil {
		s.Log.Warn("delete organization data: couldn't check who is an admin of the organization; refused", "org", owner, "err", err)
		return false, nil
	}
	return role == github.OrgAdmin, nil
}

// membersRead says whether the installation on owner/name says it has
// "Members: read" accepted: then a refusal of the membership read has
// another cause, and the page doesn't send people to accept it. Unread is
// false (the hint shows; nobody is let through either way). link is the
// installation's page on the code host ("" if unread or none).
func (s *Server) membersRead(ctx context.Context, owner, name string) (accepted bool, link string) {
	a, err := s.App.Access(ctx, owner, name)
	if err != nil {
		return false, ""
	}
	return a.Permissions["members"] != "", a.URL
}

// forgetNoMembersRead drops the kept "Members: read" refusals (orgRole)
// for owner's organization, on any installation delivery for it (GitHub
// sends one when its owners accept new permissions): the page then asks
// again at once, rather than showing neither the hint nor the button for
// up to permTTL. Dropping them never lets anyone through.
func (s *Server) forgetNoMembersRead(owner string) {
	if owner == "" {
		return
	}
	suffix := "|" + strings.ToLower(owner)
	s.permMu.Lock()
	defer s.permMu.Unlock()
	s.dropPermsWhere(func(k string, e permEntry) bool {
		return e.perm == orgRoleNoMembers && strings.HasPrefix(k, "orgrole|") && strings.HasSuffix(k, suffix)
	})
}

// orgRoleNoMembers is what orgRole keeps for an answer of
// github.ErrNoMembersRead: never an admin.
const orgRoleNoMembers = "no-members-read"

// orgRoleKey is where orgRole keeps an answer in s.perms; no permKey,
// flightKey or refusedKey starts with it.
func orgRoleKey(owner, login string, id int64) string {
	return strings.ToLower("orgrole|" + strconv.FormatInt(id, 10) + "|" + login + "|" + owner)
}

// orgRole is the code host's answer for whether login, the session's
// account id, is an admin of owner's organization (github.OrgAdmin): an
// answer for another account (a renamed login taken since) is
// github.OrgNone. Pages use an answer up to permTTL old, kept with the
// permission answers in s.perms (so it is capped and evicted with them);
// fresh (the button) asks again and replaces it. A read that fails is
// never kept.
func (s *Server) orgRole(ctx context.Context, owner, name, login string, id int64, fresh bool) (string, error) {
	key := orgRoleKey(owner, login, id)
	now := s.Now()
	if !fresh {
		s.permMu.Lock()
		e, ok := s.permsCache().Get(key)
		s.permMu.Unlock()
		if ok && !now.Before(e.at) && now.Sub(e.at) < permTTL {
			if e.perm == orgRoleNoMembers {
				return github.OrgNone, github.ErrNoMembersRead
			}
			return e.perm, nil
		}
		if keptHost(ctx) { // a page drawn from kept state: no read of the code host
			return github.OrgNone, errNoKeptRole
		}
	}
	role, got, err := s.GitHub.OrgRole(ctx, owner, name, login)
	keep := role
	switch {
	case errors.Is(err, github.ErrNoMembersRead):
		keep = orgRoleNoMembers
	case err != nil:
		return github.OrgNone, err
	case got != id:
		role, keep = github.OrgNone, github.OrgNone
	}
	s.permMu.Lock()
	// Keep only an answer newer than the kept one.
	if e, ok := s.permsCache().Get(key); !ok || !now.Before(e.at) {
		s.permsCache().Put(key, permEntry{perm: keep, at: now})
	}
	s.permMu.Unlock()
	return role, err
}
