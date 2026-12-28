package web

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// ---- Saved access answers ------------------------------------------------

// AccessFactStore keeps answers about access read from the code host
// (#4009): whether the merge rules check is required, a person's
// permission on a repository and who can approve there, each with when it
// was read, so a restart, a deploy or another server copy doesn't read them
// again while they are younger than their backstop (accessBackstop). A
// webhook saying one changed drops it (dropAccessFacts). *store.DB through
// Launch.Store; without it, answers are kept in memory only, as before.
type AccessFactStore interface {
	AccessFact(ctx context.Context, kind, repo, key string) (store.AccessFact, bool, error)
	SaveAccessFact(ctx context.Context, kind, repo, key, value string, at time.Time) error
	DropAccessFacts(ctx context.Context, kinds []string, scope string, at time.Time) error
}

// The kinds of saved access answers, and factSeen: when each of an
// owner's events that drop them last arrived (accessEventsOn).
const (
	factRequire   = "require"
	factPerm      = "perm"
	factApprovers = "approvers"
	factSeen      = "seen"
)

// AccessFactKinds are the kinds of saved answers no older than
// AccessBackstopMax is ever used: older ones may be deleted.
var AccessFactKinds = []string{factRequire, factPerm, factApprovers}

// AccessSeenKinds are the kinds kept AccessEventsFor.
var AccessSeenKinds = []string{factSeen}

// The groups of events that drop saved answers: the code host's rules for
// required checks (branch protection, rulesets), and who has access
// (collaborators, teams, organization members).
const (
	eventsRules  = "rules"
	eventsAccess = "access"
)

// AccessBackstopMax is the oldest a saved answer is ever used, for a
// repository gone quiet whose owner's events arrive.
const AccessBackstopMax = 6 * time.Hour

// AccessEventsFor is how long after the last event of a group from an
// owner its answers use the long backstop: an owner whose app setting
// stopped sending them falls back to the short one.
const AccessEventsFor = 30 * 24 * time.Hour

// accessFactWait caps one database call for a saved answer, so a slow
// database can't hold a page: the code host is asked instead.
const accessFactWait = 2 * time.Second

// accessFacts is where answers are saved, nil when nowhere.
func (s *Server) accessFacts() AccessFactStore {
	st, _ := s.Launch.Store.(AccessFactStore)
	return st
}

// accessGroup is the group of events that drops answers of kind.
func accessGroup(kind string) string {
	if kind == factRequire {
		return eventsRules
	}
	return eventsAccess
}

// shortBackstop is how old an answer of kind may be when the owner's events
// that would drop it aren't known to arrive: the time it was kept in memory
// before #4009.
func shortBackstop(kind string) time.Duration {
	switch kind {
	case factRequire:
		return requireTTL
	case factApprovers:
		return approversTTL
	}
	return permTTL
}

// ownerOf is repo's owner, in lower case.
func ownerOf(repo string) string {
	owner, _, _ := strings.Cut(strings.ToLower(repo), "/")
	return owner
}

// accessBackstop is how old a saved answer of kind for repo may be and
// still be used. Until the events that drop it arrive from repo's owner
// (accessEventsOn), it is the short backstop, as before #4009. Once they
// do, it follows the repository's pace (accessPace): an hour while busy, up
// to AccessBackstopMax as it goes quiet. Unknown is the short one.
func (s *Server) accessBackstop(ctx context.Context, st AccessFactStore, kind, repo string) time.Duration {
	short := shortBackstop(kind)
	if !s.accessEventsOn(ctx, st, accessGroup(kind), ownerOf(repo)) {
		return short
	}
	return max(short, s.accessPace(repo))
}

// accessGroupEvents are, for each group, the events that must all arrive
// from an owner before its answers use the long backstop: the ones that
// drop them. Each is its own subscription on the app, so one arriving says
// nothing of the others (a ruleset change doesn't tell of classic branch
// protection, a collaborator removed doesn't tell of a team). Other events
// that drop answers (branch_protection_configuration, organization, which
// many apps already send for renames) never count: they don't cover the
// changes these do.
var accessGroupEvents = map[string][]string{
	eventsRules:  {"branch_protection_rule", "repository_ruleset"},
	eventsAccess: {"member", "membership", "team"},
}

// accessEventsOn says whether every event of group (accessGroupEvents)
// arrived from owner within AccessEventsFor (saved by noteAccessEvent),
// so they can be counted on to drop its answers. A read that fails, an
// event not seen and an unknown group say no.
func (s *Server) accessEventsOn(ctx context.Context, st AccessFactStore, group, owner string) bool {
	events := accessGroupEvents[group]
	if st == nil || owner == "" || len(events) == 0 {
		return false
	}
	for _, e := range events {
		if !s.accessEventSeen(ctx, st, e, owner) {
			return false
		}
	}
	return true
}

// accessEventSeen says whether event arrived from owner within
// AccessEventsFor. A read that fails says no.
func (s *Server) accessEventSeen(ctx context.Context, st AccessFactStore, event, owner string) bool {
	f, ok, err := st.AccessFact(ctx, factSeen, owner+"/", event)
	return err == nil && ok && s.Now().Sub(f.At) < AccessEventsFor
}

// accessPace is how old a saved answer for repo may be once its owner's
// events arrive, from the merge-check sweep's pace for it (paceEvery): an
// hour while busy (agent pull requests open, or an event in the last
// minutes) or not seen yet, then 2 and 4 hours, and AccessBackstopMax
// after 6 quiet hours. An event, agent call or page visit makes it busy
// again; it never makes the sweep's pace for repo.
func (s *Server) accessPace(repo string) time.Duration {
	q := s.queue()
	now := s.Now()
	q.mu.Lock()
	p := q.paces[strings.ToLower(repo)]
	var idle time.Duration
	busy := p == nil
	if p != nil {
		idle, busy = now.Sub(p.active), p.busy
	}
	q.mu.Unlock()
	switch {
	case busy || idle < sweepBusyFor:
		return time.Hour
	case idle < time.Hour:
		return 2 * time.Hour
	case idle < 6*time.Hour:
		return 4 * time.Hour
	}
	return AccessBackstopMax
}

// savedAccessFact is the saved answer of kind for repo and key while it is
// younger than its backstop, with when it was read and until when it may
// be used. ok is false when there is none, it is too old, or it can't be
// read: the caller asks the code host then, as before.
func (s *Server) savedAccessFact(ctx context.Context, kind, repo, key string) (value string, at, until time.Time, ok bool) {
	st := s.accessFacts()
	if st == nil {
		return "", time.Time{}, time.Time{}, false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), accessFactWait)
	defer cancel()
	f, found, err := st.AccessFact(ctx, kind, repo, key)
	switch {
	case err != nil:
		if !errors.Is(err, ErrNoDatabase) {
			s.Log.Warn("access: couldn't read a saved answer; asking GitHub", "kind", kind, "repo", repo, "err", err)
		}
		return "", time.Time{}, time.Time{}, false
	case !found:
		return "", time.Time{}, time.Time{}, false
	}
	now := s.Now()
	until = f.At.Add(s.accessBackstop(ctx, st, kind, repo))
	// A time ahead of now (another copy's clock) counts from now.
	if f.At.After(now) || !now.Before(until) {
		return "", time.Time{}, time.Time{}, false
	}
	return f.Value, f.At, until, true
}

// saveAccessFact saves an answer of kind for repo and key read at at. A
// failure is logged: the answer is then kept in memory only.
func (s *Server) saveAccessFact(ctx context.Context, kind, repo, key, value string, at time.Time) {
	st := s.accessFacts()
	if st == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), accessFactWait)
	defer cancel()
	if err := st.SaveAccessFact(ctx, kind, strings.ToLower(repo), key, value, at); err != nil && !errors.Is(err, ErrNoDatabase) {
		s.Log.Warn("access: couldn't save an answer; it is kept in memory only", "kind", kind, "repo", repo, "err", err)
	}
}

// dropAccessFacts forgets the answers of kinds for scope, a repository
// ("owner/name") or every repository of an owner ("owner/"), in memory and
// saved, so the next use asks the code host. Other server copies read the
// saved ones again once their memory's short time ends.
func (s *Server) dropAccessFacts(ctx context.Context, kinds []string, scope string) {
	scope = strings.ToLower(scope)
	match := func(repo string) bool {
		repo = strings.ToLower(repo)
		if strings.HasSuffix(scope, "/") {
			return strings.HasPrefix(repo, scope)
		}
		return repo == scope
	}
	// What Rules shows is built from these answers: no kept page may outlive
	// a change to them (#4200).
	for _, k := range kinds {
		switch k {
		case factRequire:
			s.mu.Lock()
			if s.requires != nil {
				s.requires.DeleteFunc(match)
			}
			s.mu.Unlock()
		case factPerm:
			s.permMu.Lock()
			s.dropPermsWhere(func(_ string, e permEntry) bool { return e.repo != "" && match(e.repo) })
			s.permMu.Unlock()
		case factApprovers:
			s.permMu.Lock()
			s.approversCache().DeleteFunc(match)
			s.permMu.Unlock()
		}
	}
	st := s.accessFacts()
	if st == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), accessFactWait)
	defer cancel()
	if err := st.DropAccessFacts(ctx, kinds, scope, s.Now()); err != nil && !errors.Is(err, ErrNoDatabase) {
		// The saved answer then lasts until its backstop, as if the event
		// hadn't arrived.
		s.Log.Warn("access: couldn't drop saved answers; they are read again at their backstop", "scope", scope, "err", err)
	}
}

// noteAccessEvent saves that event arrives from owner, when it is one of a
// group's (accessGroupEvents): once all of a group's have, its answers use
// the long backstop (accessEventsOn). Other events are never noted.
func (s *Server) noteAccessEvent(ctx context.Context, event, owner string) {
	if owner = strings.ToLower(owner); owner == "" {
		return
	}
	for _, events := range accessGroupEvents {
		for _, e := range events {
			if e == event {
				s.saveAccessFact(ctx, factSeen, owner+"/", event, "", s.Now())
				return
			}
		}
	}
}

// ---- Access ------------------------------------------------------------

type permEntry struct {
	perm string
	id   int64 // the account ID the answer named (0: none or not known)
	at   time.Time
	// until is set on an answer taken from the saved ones
	// (savedAccessFact): reads use it until then, though at is older
	// than permTTL.
	until time.Time
	repo  string      // the repository the answer is about (dropAccessFacts)
	call  *flightCall // set only on a flightKey entry: a lookup in progress
	// refused is set only on a refusedKey entry: when the person's last
	// fresh lookups came back refused, oldest first, at most
	// refusedLimit, none older than refusedWindow.
	refused []time.Time
}

const permTTL = 5 * time.Minute

// permsMax caps the kept permission answers. When it is reached, the
// organization with the most answers gives up its oldest, never another
// organization's (listcache.LRU).
const permsMax = 10000

// permOwner is the group of a s.perms key: the owner in the key's last
// part ("owner/name" for a permission answer, "owner" for an organization
// one). A person's refusals ("refused|...") have no owner.
func permOwner(key string) string {
	if strings.HasPrefix(key, "refused|") {
		return ""
	}
	i := strings.LastIndexByte(key, '|')
	return ownerOf(key[i+1:])
}

// permsCache is the server's permission answers, made on first use (call
// it with permMu held).
func (s *Server) permsCache() *listcache.LRU[string, permEntry] {
	if s.perms == nil {
		s.perms = listcache.NewLRU[string, permEntry](permsMax, permsMax, permOwner)
	}
	return s.perms
}

// dropPermsWhere forgets every kept answer del says yes to (call it with
// permMu held).
func (s *Server) dropPermsWhere(del func(key string, e permEntry) bool) {
	c := s.permsCache()
	var drop []string
	c.Range(func(k string, e permEntry) bool {
		if del(k, e) {
			drop = append(drop, k)
		}
		return true
	})
	for _, k := range drop {
		c.Delete(k)
	}
}

// A refusal ("none" or "read") GitHub gave less than refusalTTL ago is
// reused even for a write: only refusals, never an allow, so nothing gets
// looser, and naming another organization's repository over and over
// doesn't spend its installation's API limit (#1643).
const refusalTTL = time.Minute

// A person whose fresh lookups were refused refusedLimit times within
// refusedWindow is refused without asking GitHub (on repositories with no
// kept "write" or "admin" answer) until the oldest of those is
// refusedWindow old.
const (
	refusedLimit  = 20
	refusedWindow = 10 * time.Minute
)

// refusedKey is where a person's recent refused lookups are kept in
// s.perms (so they are evicted with it); no permKey or flightKey starts
// with it.
func refusedKey(login string, userID int64) string {
	if userID != 0 {
		return "refused|" + fmt.Sprint(userID)
	}
	return "refused|login|" + strings.ToLower(login)
}

// refusedTooOften is permissionOf's error for a fresh lookup it didn't make
// because the person was refused too often lately.
type refusedTooOften struct {
	login string
	until time.Time
}

func (e *refusedTooOften) Error() string {
	return "too many refused access checks for " + e.login + " until " + e.until.UTC().Format(time.RFC3339)
}

// Msg is what the person is told: the time is rounded up to the minute, so
// trying at that minute works.
func (e *refusedTooOften) Msg() string {
	at := e.until.UTC().Add(time.Minute - time.Nanosecond).Truncate(time.Minute)
	return fmt.Sprintf("Too many changes were refused for %s in the last 10 minutes. Try again after %s UTC.", e.login, at.Format("15:04"))
}

// refusedTooOftenMsg is the message for err when it is a refusedTooOften.
func refusedTooOftenMsg(err error) (string, bool) {
	var e *refusedTooOften
	if errors.As(err, &e) {
		return e.Msg(), true
	}
	return "", false
}

// recentRefusals is the person's refused lookups still inside the window
// (under permMu).
func (s *Server) recentRefusals(rk string, now time.Time) []time.Time {
	e, _ := s.permsCache().Get(rk)
	times := e.refused
	for len(times) > 0 && now.Sub(times[0]) >= refusedWindow {
		times = times[1:]
	}
	return times
}

// accessCheckFailed is the answer to a change when GitHub can't say
// whether the person may make it: the change is refused, never allowed from
// an older answer.
const accessCheckFailed = "Couldn't check your access with GitHub. Try again in a minute."

// permission is the person's access to repo ("admin", "write", "read",
// "none"), counting only repositories the app is installed on.
//
// Pages and reads use an answer up to permTTL old. Writes pass fresh, so
// GitHub is asked again and its answer replaces the kept one (access
// removed a minute ago counts at once); if GitHub can't answer, the error
// comes back and the caller refuses the write. Only a refusal ("none" or
// "read") less than refusalTTL old is reused for a write, and a person
// refused too often lately gets a *refusedTooOften error without a lookup
// (see refusedLimit).
//
// It goes through the one access check (internal/access), whose source of
// roles is codeHostRoles below.
func (s *Server) permission(ctx context.Context, login string, userID int64, repo string, fresh bool) (string, error) {
	role, err := s.accessCheck().Role(ctx, access.Who{Login: login, AccountID: userID}, access.Repo(repo), fresh)
	if err != nil {
		return "", err
	}
	return role.CodeHost(), nil
}

// accessCheck is the one access check (internal/access), with the code host's
// roles as its only source today.
func (s *Server) accessCheck() access.Checker {
	return access.Checker{Roles: codeHostRoles{s: s}}
}

// codeHostRoles is the access check's source of code host roles, for the
// account who names: at a repository, permissionWithID's answer (kept up
// to permTTL for reads, asked again for writes, with its refusal limits);
// at an organization (the check asks there for its projects too),
// orgOwnerRole's. Any other level is no role.
type codeHostRoles struct {
	s *Server
	// only, when set, narrows the answers to one person at one
	// organization, asked through a repository the call already knows
	// (People's calls): any other person or level is no role.
	only *roleScope
}

// roleScope is the one person (by account ID) and organization (by its
// key) a codeHostRoles answers for, with the organization's owner account
// ID and a repository of it to ask the code host through, both as the
// call already resolved them from the stored repository.
type roleScope struct {
	accountID int64
	orgID     string
	ownerID   int64
	repo      string
}

func (c codeHostRoles) Role(ctx context.Context, who access.Who, level access.Level, fresh bool) (access.Role, error) {
	if keptHost(ctx) && !fresh && c.only == nil {
		// Built from kept state alone: never a call to the code host.
		return keptRoles{c.s}.Role(ctx, who, level, false)
	}
	if o := c.only; o != nil {
		if who.AccountID <= 0 || who.AccountID != o.accountID || level.Kind != access.Organization || level.ID == "" || level.ID != o.orgID {
			return access.None, nil
		}
		return c.s.ownerRole(ctx, who, o.ownerID, o.repo, fresh)
	}
	switch level.Kind {
	case access.Repository:
		perm, _, err := c.s.permissionWithID(ctx, who.Login, who.AccountID, level.Name, fresh, false)
		if err != nil {
			return access.None, err
		}
		return access.FromCodeHost(perm), nil
	case access.Organization:
		return c.s.orgOwnerRole(ctx, who, level, fresh)
	}
	return access.None, nil
}

// orgOwnerRole is who's code host role at the organization level: Owner
// for an owner of the organization on the code host (isOwnerAdmin, by
// account ID: kept up to permTTL for pages, asked again for writes), and
// for a person's own account; none for anyone else, members included
// (docs/design/access, "code host organization owner"). Code host roles
// on repositories are checked per repository, never here. It is the one
// place that turns "organization owner on the code host" into Owner, for
// the MCP tools and People alike (ownerRole).
//
// The level is named by its key (store.OrgKey: this server's code host
// and the owner's account ID), never by its login alone, which can be
// renamed and taken. It fails closed: a key that isn't one of this code
// host's, an account it can't name, or no repository of the organization
// the GitHub App is installed on to ask through is no role; a read that
// fails (or "Members: read" not accepted) is its error.
func (s *Server) orgOwnerRole(ctx context.Context, who access.Who, level access.Level, fresh bool) (access.Role, error) {
	if s.GitHub == nil || who.AccountID <= 0 {
		return access.None, nil
	}
	host, idText, _ := strings.Cut(level.ID, ":")
	ownerID, err := strconv.ParseInt(idText, 10, 64)
	if err != nil || ownerID <= 0 || host == "" || host != s.GitHub.Host() {
		return access.None, nil
	}
	if who.AccountID == ownerID {
		// A person's own account is its owner; answering here skips
		// reading the App's repository list to find one to ask through.
		return access.Owner, nil
	}
	repo, err := s.orgRepoOf(ctx, level.Name)
	if err != nil || repo == "" {
		return access.None, err
	}
	return s.ownerRole(ctx, who, ownerID, repo, fresh)
}

// ownerRole is Owner when who owns the code host account ownerID
// (isOwnerAdmin, by account ID, asked through repo, one of its
// repositories; a person's own account is its owner, as account IDs are
// unique across people and organizations), and no role otherwise. A
// missing account, owner or repository is no role; a failed read is its
// error.
func (s *Server) ownerRole(ctx context.Context, who access.Who, ownerID int64, repo string, fresh bool) (access.Role, error) {
	if s.GitHub == nil || who.AccountID <= 0 || ownerID <= 0 || repo == "" {
		return access.None, nil
	}
	yes, err := s.isOwnerAdmin(ctx, who.AccountID, who.Login, ownerID, repo, fresh)
	switch {
	case err != nil:
		return access.None, err
	case yes:
		return access.Owner, nil
	}
	return access.None, nil
}

// orgRepoOf is one repository of the organization login that the GitHub
// App is installed on (the App's list, kept a few minutes), to ask the
// code host through: "" when there's no App or none.
func (s *Server) orgRepoOf(ctx context.Context, login string) (string, error) {
	if s.App == nil || login == "" {
		return "", nil
	}
	all, err := s.App.InstalledRepos(ctx)
	if err != nil {
		return "", err
	}
	for _, repo := range all {
		if owner, _, _ := strings.Cut(repo, "/"); strings.EqualFold(owner, login) {
			return repo, nil
		}
	}
	return "", nil
}

// permKey is the cache key of a permission answer. By-login answers have
// their own keys: a sign-in with no account ID must never read one (it
// would skip the account check), nor an old key read a sign-in's answer.
func permKey(login string, userID int64, repo string, byLogin bool) string {
	k := strings.ToLower(fmt.Sprint(userID) + "|" + login + "|" + repo)
	if byLogin {
		k = "login|" + k
	}
	return k
}

// permissionOf is permission; byLogin (only with userID 0) takes the
// answer for whichever account holds login now, for keys made before the
// maker's account ID was stored (#388).
func (s *Server) permissionOf(ctx context.Context, login string, userID int64, repo string, fresh, byLogin bool) (string, error) {
	perm, _, err := s.permissionWithID(ctx, login, userID, repo, fresh, byLogin)
	return perm, err
}

// permissionWithID is permissionOf with the account ID GitHub's answer
// named, the one login belongs to now (0: none, or no account was asked
// about, as when the app isn't installed), from the same lookup and
// cache, so a caller that also needs the ID doesn't look it up again.
func (s *Server) permissionWithID(ctx context.Context, login string, userID int64, repo string, fresh, byLogin bool) (string, int64, error) {
	byLogin = byLogin && userID == 0
	key := permKey(login, userID, repo, byLogin)
	now := s.Now()
	rk := refusedKey(login, userID)
	s.permMu.Lock()
	e, kept := s.permsCache().Get(key)
	switch {
	case !fresh && kept && (now.Sub(e.at) < permTTL || now.Before(e.until)):
		s.permMu.Unlock()
		return e.perm, e.id, nil
	case fresh && kept && (e.perm == "none" || e.perm == "read") && !now.Before(e.at) && now.Sub(e.at) < refusalTTL:
		s.permMu.Unlock()
		return e.perm, e.id, nil
	case fresh && !(kept && (e.perm == "write" || e.perm == "admin")):
		if times := s.recentRefusals(rk, now); len(times) >= refusedLimit {
			s.permMu.Unlock()
			return "", 0, &refusedTooOften{login: login, until: times[0].Add(refusedWindow)}
		}
	}
	s.permMu.Unlock()
	// A read may use the answer saved by any copy, before a restart too,
	// while it is younger than its backstop. A write never does.
	elsewhere := sourceElsewhere(s.Router, repo) != nil // its answers are never saved
	if !fresh && !byLogin && !elsewhere {
		if perm, id, ok := s.savedPermission(ctx, key, repo, now); ok {
			return perm, id, nil
		}
	}
	// Lookups for the same person and repository that run at the same time
	// share one GitHub call, so a burst of connector writes doesn't spend
	// the installation's request limit. The shared answer carries both. A
	// write joins only another write's: a page's own lookup may have been
	// answered before the access was removed (#1608).
	flight := key
	if fresh {
		flight = "fresh|" + key
	}
	out, err := s.sharedAccountCtx(ctx, flight, func() (accountAnswer, error) {
		// A lookup that ended between the check above and this call has
		// kept its answer: use it, so the burst makes one read, not two.
		if !fresh {
			s.permMu.Lock()
			e, kept := s.permsCache().Get(key)
			s.permMu.Unlock()
			if kept && (s.Now().Sub(e.at) < permTTL || s.Now().Before(e.until)) {
				return accountAnswer{perm: e.perm, id: e.id}, nil
			}
		}
		perm, id, err := s.lookupPermission(ctx, login, userID, repo, byLogin)
		if err != nil {
			return accountAnswer{}, err
		}
		s.permMu.Lock()
		// Keep only an answer newer than the kept one, so a slower lookup
		// that started earlier can't overwrite a fresher answer.
		if e, ok := s.permsCache().Get(key); !ok || !now.Before(e.at) {
			s.permsCache().Put(key, permEntry{perm: perm, id: id, at: now, repo: repo})
		}
		// A fresh refusal counts against the person; a lookup error never
		// does (it returned above).
		if fresh && (perm == "none" || perm == "read") {
			times := append(s.recentRefusals(rk, now), now)
			if len(times) > refusedLimit {
				times = times[len(times)-refusedLimit:]
			}
			s.permsCache().Put(rk, permEntry{refused: slices.Clone(times)})
		}
		s.permMu.Unlock()
		// Saved only when GitHub answered about an account (not for a
		// repository the app isn't installed on or is suspended from), and
		// never by login alone: a login can change hands.
		if id != 0 && !byLogin && !elsewhere {
			s.saveAccessFact(ctx, factPerm, repo, key, perm+"|"+strconv.FormatInt(id, 10), now)
		}
		return accountAnswer{perm: perm, id: id}, nil
	})
	if err != nil {
		return "", 0, err
	}
	return out.perm, out.id, nil
}

// savedPermission is the saved answer under key for repo while it is
// younger than its backstop (savedAccessFact), kept in memory with it. An
// answer that doesn't read as one GitHub gives is no answer.
func (s *Server) savedPermission(ctx context.Context, key, repo string, now time.Time) (string, int64, bool) {
	// Only while the app is still installed there and not suspended, as
	// lookupPermission asks: otherwise GitHub is asked, as before.
	owner, name, _ := strings.Cut(repo, "/")
	if s.App == nil {
		return "", 0, false
	}
	if _, err := s.App.Installation(ctx, owner, name); err != nil || s.stillRemoved(ctx, repo) {
		return "", 0, false
	}
	v, at, until, ok := s.savedAccessFact(ctx, factPerm, repo, key)
	if !ok {
		return "", 0, false
	}
	perm, idText, _ := strings.Cut(v, "|")
	id, err := strconv.ParseInt(idText, 10, 64)
	switch {
	case err != nil || id == 0:
		return "", 0, false
	case perm != "admin" && perm != "write" && perm != "read" && perm != "none":
		return "", 0, false
	}
	s.permMu.Lock()
	// Kept in memory as long as an answer from GitHub, never past its
	// backstop; a newer answer kept meanwhile stays.
	if e, kept := s.permsCache().Get(key); !kept || !at.Before(e.at) {
		s.permsCache().Put(key, permEntry{perm: perm, id: id, at: at, until: minTime(until, now.Add(permTTL)), repo: repo})
	}
	s.permMu.Unlock()
	return perm, id, true
}

// roleReader is a reader that knows what a person of the main host, by user ID,
// may do in its repository (hostsource.Repo).
type roleReader interface {
	Role(ctx context.Context, user int64) (codehost.Role, error)
}

// roleElsewhere is the access, in the common names, that the person with this
// GitHub user ID has to repo when it isn't on the main host; elsewhere is false
// for one that is. Someone known only by a login (user 0) has none there: a
// login of one host says nothing on another.
func roleElsewhere(ctx context.Context, rt *route.Router, repo string, user int64) (perm string, elsewhere bool, err error) {
	src := sourceElsewhere(rt, repo)
	if src == nil {
		return "", false, nil
	}
	r, ok := src.(roleReader)
	if !ok || user <= 0 {
		return "none", true, nil
	}
	role, err := r.Role(ctx, user)
	if err != nil {
		return "", true, err
	}
	return github.RoleWord(role), true, nil
}

// lookupPermission asks GitHub for the person's access to repo, with the
// account ID its answer named (0 when no account was asked about).
func (s *Server) lookupPermission(ctx context.Context, login string, userID int64, repo string, byLogin bool) (string, int64, error) {
	if role, elsewhere, err := roleElsewhere(ctx, s.Router, repo, userID); elsewhere {
		// The person asked about, not an account of the other host: the two
		// hosts give the same numbers to different people.
		return role, userID, err
	}
	owner, name, _ := strings.Cut(repo, "/")
	perm, id := "none", int64(0)
	_, err := s.App.Installation(ctx, owner, name)
	switch {
	case errors.Is(err, ghapp.ErrNotInstalled):
	case err != nil:
		return "", 0, err
	case s.stillRemoved(ctx, repo):
		// Suspended: found, but nothing works there until unsuspended.
	default:
		if perm, id, err = s.GitHub.Permission(ctx, owner, name, login); err != nil {
			return "", 0, err
		}
		// Logins can be renamed and taken by someone else: the answer must be
		// about the same GitHub account that signed in.
		if id != userID && !byLogin {
			perm = "none"
		}
	}
	return perm, id, nil
}

// flightCall is a permission lookup in progress. It is kept in s.perms
// under flightKey (under permMu), so it needs no field of its own.
type flightCall struct {
	done chan struct{}
	ans  accountAnswer
	err  error
	// cancelled is true when the running caller's own context had ended
	// by the time fn returned: its error is then that caller's, not
	// GitHub's answer.
	cancelled bool
}

// flightKey is where a lookup in progress for key is kept; no permKey
// starts with it.
func flightKey(key string) string { return "flight|" + key }

// lookupWaiting, when set (tests only), is called with the key each time a
// caller starts waiting for a lookup in progress. It is shared by the whole
// package, so tests that set it must not run in parallel (no t.Parallel).
var lookupWaiting atomic.Pointer[func(key string)]

// accountAnswer is a shared lookup's answer: an access and, for lookups
// that name one, the account ID the answer named (0: none).
type accountAnswer struct {
	perm string
	id   int64
}

// sharedLookupCtx is sharedAccountCtx for lookups whose answer is only an
// access.
func (s *Server) sharedLookupCtx(ctx context.Context, key string, fn func() (string, error)) (string, error) {
	out, err := s.sharedAccountCtx(ctx, key, func() (accountAnswer, error) {
		perm, err := fn()
		return accountAnswer{perm: perm}, err
	})
	return out.perm, err
}

// sharedAccountCtx runs fn once for callers with the same key that arrive
// while it runs (the standard library has no singleflight); the others wait
// for its answer, or until their own ctx ends (they then get ctx's error,
// so a write is refused, never allowed). fn runs with the first caller's
// ctx. The answer is the first caller's, so if that caller's own context
// was cancelled or timed out while fn ran, a waiter tries once more
// (joining a newer lookup or running its own fn, which uses its own
// context) rather than failing for someone else's reason. A slow GitHub
// whose own time limit ran out is GitHub's answer, shared as it is.
func (s *Server) sharedAccountCtx(ctx context.Context, key string, fn func() (accountAnswer, error)) (accountAnswer, error) {
	fk := flightKey(key)
	for retried := false; ; retried = true {
		s.permMu.Lock()
		e, ok := s.permsCache().Get(fk)
		if !ok || e.call == nil {
			break // no lookup in progress: run fn below (permMu still held)
		}
		s.permMu.Unlock()
		if h := lookupWaiting.Load(); h != nil {
			(*h)(key)
		}
		select {
		case <-e.call.done:
		case <-ctx.Done():
			return accountAnswer{}, ctx.Err()
		}
		if retried || e.call.err == nil || !e.call.cancelled {
			return e.call.ans, e.call.err
		}
	}
	c := &flightCall{done: make(chan struct{})}
	s.permsCache().Put(fk, permEntry{call: c})
	s.permMu.Unlock()
	c.ans, c.err = fn()
	// If ctx ends just after fn returned a real GitHub error, that error
	// counts as cancelled too and a waiter asks once more than needed. That
	// is harmless: the waiter still gets an answer or an error (a write is
	// refused, never allowed).
	c.cancelled = ctx.Err() != nil
	s.permMu.Lock()
	s.permsCache().Delete(fk)
	s.permMu.Unlock()
	close(c.done)
	return c.ans, c.err
}

// keptWrite is whether the caller has write access to repo by an answer up
// to permTTL old: only for what no change depends on. A read-only answer, or
// one that can't be had, is false.
func (s *Server) keptWrite(ctx context.Context, repo string) bool {
	u := mcpUser(ctx)
	perm, err := s.permission(ctx, u.Login, u.ID, repo, false)
	return err == nil && (perm == "write" || perm == "admin")
}

// keptPerm is the permission answer kept under key when it is less than
// maxAge old.
func (s *Server) keptPerm(key string, maxAge time.Duration) (string, bool) {
	s.permMu.Lock()
	e, ok := s.permsCache().Get(key)
	s.permMu.Unlock()
	if !ok || e.perm == "" || s.Now().Sub(e.at) >= maxAge {
		return "", false
	}
	return e.perm, true
}

// need checks the caller may act on repo: write access to take or change
// work (asked fresh from GitHub), read access to look. A read uses an
// answer up to permTTL old and, while GitHub can't answer, a kept one up to
// makerOutage old, as access keys do (#1677); a write never falls back.
func (s *Server) need(ctx context.Context, repo string, write bool) error {
	if !validRepo(repo) {
		return &mcp.UserError{Msg: `"repo" must be owner/name, for example acme/app.`}
	}
	u := mcpUser(ctx)
	action := access.See
	if write {
		action = access.Work
	}
	ok, why := s.accessCheck().Can(ctx, access.Who{Login: u.Login, AccountID: u.ID}, action, access.Repo(repo))
	perm, err := why.Role.CodeHost(), why.Err
	if why.Reason == access.Unknown {
		// A repository the check doesn't know is one nobody can see.
		err = nil
	}
	// Any lookup error falls back for reads, a rate limit included, as
	// makerPerm does: a read is better served by the kept answer.
	if err != nil && !write {
		if kept, found := s.keptPerm(permKey(u.Login, u.ID, repo, false), makerOutage); found {
			perm, err = kept, nil
			ok = access.FromCodeHost(kept) >= access.Viewer
		}
	}
	if err != nil {
		if msg, ok := refusedTooOftenMsg(err); ok {
			return &mcp.UserError{Msg: msg}
		}
		if msg, _, ok := limitText(err, s.Now()); ok {
			return &mcp.UserError{Msg: msg}
		}
		if write {
			s.Log.Warn("connector: access check", "repo", repo, "err", err)
			return &mcp.UserError{Msg: accessCheckFailed}
		}
		return fmt.Errorf("checking access to %s: %w", repo, err)
	}
	if !ok && perm == "none" && s.usedRemoved(ctx, u.ID, repo) {
		return &mcp.UserError{Msg: removedText}
	}
	if !ok {
		what := "can't see"
		if perm == "read" {
			what = "can only read"
		}
		msg := fmt.Sprintf("%s %s %s on GitHub, or the Mergepace app isn't installed there. Taking work needs write access. Call my_repos to see the repositories you can use", u.Login, what, repo)
		if link := s.installURLCached(); link != "" {
			msg += ", or install the Mergepace app on " + repo + ": " + link
		}
		return &mcp.UserError{Msg: msg + "."}
	}
	// Served from here on: taken on against its organization's cap of
	// repositories, only once the person's access is known, so naming
	// another organization's repositories takes no place there, and a
	// cap refusal never tells someone without access which names hold a
	// place in a full organization.
	if code, msg := s.takeOnRepo(ctx, repo); code != 0 {
		return &mcp.UserError{Msg: msg}
	}
	return nil
}

// AccountClaimer is a LauncherStore that says whether the GitHub account
// accountID ever took a claim in repo (the saved event log; *store.DB is
// one), so usedRemoved still knows after a restart, or on another server
// copy, that the account worked there (#1382).
type AccountClaimer interface {
	AccountClaimed(ctx context.Context, repo string, accountID int64) (bool, error)
}

// accountClaimedWait caps the database read usedRemoved makes, so a slow
// database can't hold a refusal.
const accountClaimedWait = 2 * time.Second

// recentClaimsRead is how many of a repository's recent events in memory
// usedRemoved looks through for the account's claims before it reads the
// saved event log.
const recentClaimsRead = 2000

// claimsReadWarnEvery is how often, at most, usedRemoved logs that it
// couldn't read the saved claims, so a database that is down doesn't fill
// the log with one line per refusal.
const claimsReadWarnEvery = time.Minute

// notClaimedMax bounds the saved event log's "no" answers usedRemoved
// keeps (Server.notClaimed).
const notClaimedMax = 10000

// usedRemoved says whether Mergepace was removed from repo and the
// account userID worked there before (so it could see it): only then is it
// told the repository was removed, not that it can't see it. It asks
// memory first (the repository this account last used through the
// connector, then recent claims), then a "no" the saved event log gave up
// to permTTL ago, then the saved event log. A claim in memory wins over a
// kept "no", so one made since that "no" counts at once. If the saved event
// log can't be read, the answer is "no": the plainer refusal, as before
// #1382.
func (s *Server) usedRemoved(ctx context.Context, userID int64, repo string) bool {
	if _, removed := s.removedAt(repo); !removed {
		return false
	}
	prefix := fmt.Sprintf("%d/", userID)
	noKey := strings.ToLower(fmt.Sprintf("%d|%s", userID, repo))
	now := s.Now()
	s.permMu.Lock()
	for k, v := range s.lastMCP {
		if strings.HasPrefix(k, prefix) && strings.EqualFold(v, repo) {
			s.permMu.Unlock()
			return true
		}
	}
	s.permMu.Unlock()
	if userID <= 0 {
		return false
	}
	for _, e := range s.Events.Recent(repo, recentClaimsRead) {
		if e.Kind == events.ClaimGranted && e.MakerID == userID {
			return true
		}
	}
	s.permMu.Lock()
	at, kept := s.notClaimed[noKey]
	s.permMu.Unlock()
	if kept && now.Sub(at) < permTTL {
		return false
	}
	c, ok := s.Launch.Store.(AccountClaimer)
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, accountClaimedWait)
	defer cancel()
	yes, err := c.AccountClaimed(ctx, repo, userID)
	if err != nil {
		if s.claimsWarnDue(now) {
			s.Log.Warn("connector: reading saved claims", "repo", repo, "err", err)
		}
		return false
	}
	if !yes {
		s.keepNotClaimed(noKey, now)
	}
	return yes
}

// keepNotClaimed keeps the saved event log's "no" for key at now, first
// forgetting old ones when full (and all of them if none is old: they only
// save a read).
func (s *Server) keepNotClaimed(key string, now time.Time) {
	s.permMu.Lock()
	defer s.permMu.Unlock()
	if s.notClaimed == nil {
		s.notClaimed = map[string]time.Time{}
	}
	if len(s.notClaimed) >= notClaimedMax {
		for k, at := range s.notClaimed {
			if now.Sub(at) >= permTTL {
				delete(s.notClaimed, k)
			}
		}
		if len(s.notClaimed) >= notClaimedMax {
			clear(s.notClaimed)
		}
	}
	s.notClaimed[key] = now
}

// claimsWarnDue says whether the "reading saved claims" warning may be
// logged now (at most once per claimsReadWarnEvery), and if so notes it.
func (s *Server) claimsWarnDue(now time.Time) bool {
	s.permMu.Lock()
	defer s.permMu.Unlock()
	if at := s.claimsWarned; !at.IsZero() && now.Sub(at) < claimsReadWarnEvery && !now.Before(at) {
		return false
	}
	s.claimsWarned = now
	return true
}
