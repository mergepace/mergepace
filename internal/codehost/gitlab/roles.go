package gitlab

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/codehost"
)

// GitLab's access levels (REST v4 "access_level").
const (
	levelNoAccess   = 0
	levelMinimal    = 5
	levelGuest      = 10
	levelPlanner    = 15
	levelReporter   = 20
	levelDeveloper  = 30
	levelMaintainer = 40
	levelOwner      = 50
)

// repoRole maps an access level on a repository (inherited ones
// included): Reporter is a viewer, Developer a member (write), Maintainer
// and Owner admins. Guest, Planner, Minimal access, no access and any
// level it doesn't know are no access (fail closed).
func repoRole(level int) codehost.Role {
	switch level {
	case levelReporter:
		return codehost.RoleViewer
	case levelDeveloper:
		return codehost.RoleMember
	case levelMaintainer, levelOwner:
		return codehost.RoleAdmin
	}
	return codehost.RoleNone
}

// ownerRole maps an access level on the organization (the top-level
// group): only its Owners own it. A Maintainer of the group is admin of
// its repositories (repoRole), not of the organization.
func ownerRole(level int) codehost.Role {
	if level == levelOwner {
		return codehost.RoleOwner
	}
	return codehost.RoleNone
}

// Role is login's role in the repository with stable ID repoID, read from
// its membership there, inherited from groups included. Anything it can't
// read is RoleNone: an ID or login that isn't one, an account that isn't
// active, a repository the connection can't see, a membership that isn't
// active. A failed call is RoleNone with its error. So is a bot, and one GitLab
// doesn't say it isn't: a service account can have write access and a name like
// anyone's (GitLab Duo's reviewer has), and it is no person who approves.
func (a *Adapter) Role(ctx context.Context, repoID, login string) (codehost.Role, error) {
	if !numeric(repoID) {
		return codehost.RoleNone, nil
	}
	uid, err := a.userID(ctx, login)
	if err != nil || uid == 0 {
		return codehost.RoleNone, err
	}
	level, err := a.memberLevel(ctx, "/projects/"+repoID, uid)
	if err != nil || repoRole(level) == codehost.RoleNone {
		return codehost.RoleNone, err
	}
	u, err := a.account(ctx, strconv.FormatInt(uid, 10))
	if err != nil || u.Bot == nil || *u.Bot {
		return codehost.RoleNone, err
	}
	return repoRole(level), nil
}

// account reads the account with this ID.
func (a *Adapter) account(ctx context.Context, id string) (mrUser, error) {
	var u mrUser
	if !numeric(id) {
		return u, codehost.ErrNotFound
	}
	if err := a.get(ctx, "/users/"+id, &u); err != nil {
		return u, fail(err)
	}
	if strconv.FormatInt(u.ID, 10) != id || u.Username == "" {
		return u, codehost.ErrNotFound
	}
	return u, nil
}

// AccountLogin is the name now of the account with this ID.
func (a *Adapter) AccountLogin(ctx context.Context, id string) (string, error) {
	u, err := a.account(ctx, id)
	return u.Username, err
}

// AccountRole is Role for the active account with this stable ID.
func (a *Adapter) AccountRole(ctx context.Context, repoID, accountID string) (codehost.Role, error) {
	if !numeric(repoID) || !numeric(accountID) {
		return codehost.RoleNone, nil
	}
	uid, _ := strconv.ParseInt(accountID, 10, 64)
	var u user
	if err := a.get(ctx, "/users/"+accountID, &u); err != nil {
		if err = fail(err); errors.Is(err, codehost.ErrNotFound) {
			return codehost.RoleNone, nil
		}
		return codehost.RoleNone, err
	}
	if u.ID != uid || u.State != "active" {
		return codehost.RoleNone, nil
	}
	level, err := a.memberLevel(ctx, "/projects/"+repoID, uid)
	if err != nil {
		return codehost.RoleNone, err
	}
	return repoRole(level), nil
}

var _ codehost.AccountRoles = (*Adapter)(nil)

// OwnerRole is login's role in the owner with stable ID ownerID: in a
// top-level group, owner for its Owners; in a person's own namespace,
// owner for that namespace's user (personalOwner); no access for everyone
// else. Anything it can't read is RoleNone, as for Role.
func (a *Adapter) OwnerRole(ctx context.Context, ownerID, login string) (codehost.Role, error) {
	if !numeric(ownerID) {
		return codehost.RoleNone, nil
	}
	ns, err := a.namespace(ctx, ownerID)
	if err != nil {
		if errors.Is(err, codehost.ErrNotFound) {
			return codehost.RoleNone, nil
		}
		return codehost.RoleNone, err
	}
	if ns.Kind == "user" {
		return a.personalOwner(ctx, ns.ID, login)
	}
	if ns.Kind != "group" {
		return codehost.RoleNone, nil
	}
	level, err := a.level(ctx, "/groups/"+ownerID, login)
	if err != nil {
		return codehost.RoleNone, err
	}
	return ownerRole(level), nil
}

// personalOwner is owner when login is the user of the personal namespace
// nsID, none otherwise. GitLab doesn't say a namespace's user, so it reads
// login's account (by its ID, active only) and one of that account's own
// projects, which all live in its personal namespace, and compares that
// namespace's ID, never its name. An account with no project the
// connection can see, or any answer it can't read, is none (fail closed).
func (a *Adapter) personalOwner(ctx context.Context, nsID int64, login string) (codehost.Role, error) {
	uid, err := a.userID(ctx, login)
	if err != nil || uid == 0 {
		return codehost.RoleNone, err
	}
	var ps []project
	if err := a.get(ctx, "/users/"+strconv.FormatInt(uid, 10)+"/projects?simple=true&per_page=1", &ps); err != nil {
		if err = fail(err); errors.Is(err, codehost.ErrNotFound) {
			return codehost.RoleNone, nil
		}
		return codehost.RoleNone, err
	}
	for _, p := range ps {
		if p.Namespace.Kind == "user" && p.Namespace.ID > 0 && p.Namespace.ID == nsID {
			return codehost.RoleOwner, nil
		}
	}
	return codehost.RoleNone, nil
}

type user struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	State    string `json:"state"`
}

type member struct {
	ID          int64  `json:"id"`
	AccessLevel *int   `json:"access_level"`
	State       string `json:"state"`
}

// level reads login's access level in a project or group (base, an API
// path with a numeric ID), inherited levels included. What it can't read
// is levelNoAccess with no error; a failed call is its error.
func (a *Adapter) level(ctx context.Context, base, login string) (int, error) {
	uid, err := a.userID(ctx, login)
	if err != nil || uid == 0 {
		return levelNoAccess, err
	}
	return a.memberLevel(ctx, base, uid)
}

// memberLevel is level for the account with this ID.
func (a *Adapter) memberLevel(ctx context.Context, base string, uid int64) (int, error) {
	var m member
	if err := a.get(ctx, base+"/members/all/"+strconv.FormatInt(uid, 10), &m); err != nil {
		if err = fail(err); errors.Is(err, codehost.ErrNotFound) {
			return levelNoAccess, nil // not a member, or the connection can't see it
		}
		return levelNoAccess, err
	}
	// The membership must be the account asked about and active. An older
	// server that doesn't say the state lists only active members.
	if m.ID != uid || m.AccessLevel == nil || (m.State != "" && m.State != "active") {
		return levelNoAccess, nil
	}
	return *m.AccessLevel, nil
}

// userID finds login's numeric ID; 0 for a login that isn't one, isn't
// found, or whose account isn't active.
func (a *Adapter) userID(ctx context.Context, login string) (int64, error) {
	if !validLogin(login) {
		return 0, nil
	}
	var us []user
	if err := a.get(ctx, "/users?username="+url.QueryEscape(login), &us); err != nil {
		if err = fail(err); errors.Is(err, codehost.ErrNotFound) {
			return 0, nil
		}
		return 0, err
	}
	var found int64
	for _, u := range us {
		if u.ID <= 0 || !strings.EqualFold(u.Username, login) {
			continue
		}
		if found != 0 || u.State != "active" {
			return 0, nil // two answers, or a blocked or pending account
		}
		found = u.ID
	}
	return found, nil
}

// validLogin says whether login can be a GitLab username: letters,
// digits, "_", "-" and ".", at most 255 characters.
func validLogin(login string) bool {
	if login == "" || len(login) > 255 {
		return false
	}
	for _, r := range login {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-', r == '.':
		default:
			return false
		}
	}
	return true
}
