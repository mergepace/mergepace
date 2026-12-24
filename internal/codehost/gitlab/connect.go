package gitlab

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/integration"
)

// This file is what "Connect a GitLab group" lists (docs/design/hosts,
// section 1): the groups a signed-in person is Maintainer or Owner of, and
// a group's repositories. Both read with the person's own sign-in token,
// as Identity does, never the connection's. Nothing is saved here.

// Group is a GitLab group a person can connect.
type Group struct {
	// ID is GitLab's stable group ID: it survives a rename or a move.
	ID string
	// Path is the full path, "top/sub".
	Path string
	// Name is the group's display name.
	Name string
	// ParentID is the parent group's ID; "" for a top-level group.
	ParentID string
	// TopID and TopPath are the top-level group it belongs to: the
	// organization (a top-level group is its own).
	TopID   string
	TopPath string
}

// connectError is a failure in plain words; it never holds the token or
// GitLab's own text.
type connectError struct {
	msg string
	err error
}

func (e *connectError) Error() string { return e.msg }
func (e *connectError) Unwrap() error { return e.err }

var (
	errConnectNoToken = &connectError{msg: "There is no GitLab sign-in to read your groups with; sign in with GitLab again."}
	errConnectDenied  = &connectError{msg: "GitLab didn't let this sign-in read the groups; sign in with GitLab again, or ask a Maintainer of the group."}
	errConnectGone    = &connectError{msg: "GitLab says that group isn't there or isn't one you can read; pick another group or ask its Owner.", err: codehost.ErrNotFound}
	errConnectOdd     = &connectError{msg: "GitLab answered with something Mergepace can't read; try again later."}
	errConnectTooMany = &connectError{msg: "There are more than 3000 to list, too many to show them all; connect a smaller group or ask for a subgroup."}
)

type groupAnswer struct {
	ID          json64 `json:"id"`
	FullPath    string `json:"full_path"`
	Name        string `json:"name"`
	ParentID    json64 `json:"parent_id"`
	Permissions *struct {
		GroupAccess *struct {
			AccessLevel int `json:"access_level"`
		} `json:"group_access"`
	} `json:"permissions"`
}

// connectGet reads one answer or all pages of a list (when many) with the
// person's token, mapping failures to plain words.
func connectGet[T any](ctx context.Context, a *Adapter, accessToken, path string) (integration.Page[T], error) {
	first := integration.Request{
		URL:    a.api + path,
		Header: http.Header{"Authorization": {"Bearer " + accessToken}},
	}
	page, err := integration.Pages(ctx, a.http, first, func(r *integration.Response) ([]T, string, error) {
		var items []T
		if err := json.Unmarshal(r.Body, &items); err != nil {
			var one T
			if json.Unmarshal(r.Body, &one) != nil || len(r.Body) == 0 || r.Body[0] != '{' {
				return nil, "", errConnectOdd
			}
			items = []T{one}
		}
		return items, integration.NextLink(r.Header), nil
	})
	return page, connectFail(err)
}

func connectFail(err error) error {
	var e *integration.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &e) && e.Status == http.StatusNotFound:
		return errConnectGone
	case errors.As(err, &e) && (e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden):
		return errConnectDenied
	}
	return err // the client's errors hold no secret
}

// ConnectableGroups lists the groups where the person who signed in with
// accessToken is Maintainer or Owner (GitLab filters them; a group whose
// answer carries another level is left out), each with its top-level
// group, so a page can show subgroups as folders. Anything it can't read
// is an error, and so is a list over the cap.
func (a *Adapter) ConnectableGroups(ctx context.Context, accessToken string) ([]Group, error) {
	return a.groupsFrom(ctx, accessToken, levelMaintainer)
}

// OwnsGroup is whether the person who signed in with accessToken is Owner of
// the group with GitLab's ID groupID, asked of GitLab now. An answer it can't
// read is an error, never yes.
func (a *Adapter) OwnsGroup(ctx context.Context, accessToken, groupID string) (bool, error) {
	list, err := a.groupsFrom(ctx, accessToken, levelOwner)
	if err != nil {
		return false, err
	}
	return groupID != "" && slices.ContainsFunc(list, func(g Group) bool { return g.ID == groupID }), nil
}

// groupsFrom lists the groups where the person has the access level least
// (levelMaintainer or levelOwner) or more.
func (a *Adapter) groupsFrom(ctx context.Context, accessToken string, least int) ([]Group, error) {
	if accessToken == "" {
		return nil, errConnectNoToken
	}
	page, err := connectGet[groupAnswer](ctx, a, accessToken,
		"/groups"+query("min_access_level", strconv.Itoa(least), "per_page", pageSize))
	if err != nil {
		return nil, err
	}
	if page.More {
		return nil, errConnectTooMany
	}
	known := map[string]string{} // full path -> ID, from the list itself
	for _, g := range page.Items {
		known[g.FullPath] = string(g.ID)
	}
	tops := map[string]string{} // top path -> ID, looked up once
	var out []Group
	for _, g := range page.Items {
		if g.ID == "" || g.FullPath == "" {
			return nil, errConnectOdd
		}
		if p := g.Permissions; p != nil && p.GroupAccess != nil {
			if l := p.GroupAccess.AccessLevel; l < least || l != levelMaintainer && l != levelOwner {
				continue // a level it doesn't know never counts as Maintainer
			}
		}
		top, _, nested := strings.Cut(g.FullPath, "/")
		if nested != (g.ParentID != "") {
			return nil, errConnectOdd
		}
		topID := string(g.ID)
		if nested {
			if topID = known[top]; topID == "" {
				if topID = tops[top]; topID == "" {
					if topID, err = a.topGroupID(ctx, accessToken, top); err != nil {
						return nil, err
					}
					tops[top] = topID
				}
			}
		}
		out = append(out, Group{ID: string(g.ID), Path: g.FullPath, Name: g.Name, ParentID: string(g.ParentID), TopID: topID, TopPath: top})
	}
	return out, nil
}

// topGroupID reads a top-level group's ID by its path.
func (a *Adapter) topGroupID(ctx context.Context, accessToken, top string) (string, error) {
	page, err := connectGet[groupAnswer](ctx, a, accessToken, "/groups/"+url.PathEscape(top))
	if err != nil {
		return "", err
	}
	if len(page.Items) != 1 || page.Items[0].ID == "" || page.Items[0].ParentID != "" {
		return "", errConnectOdd
	}
	return string(page.Items[0].ID), nil
}

type connectProject struct {
	project
	Archived bool `json:"archived"`
}

// GroupRepos lists the repositories of the group with GitLab's ID groupID,
// subgroups' included, and those archived or only shared with it by another
// group left out, read with the person's
// own accessToken. Every repository's owner is the group's top-level group
// (a subgroup's repositories belong to it). Anything it can't read is an
// error, and so is a list over the cap.
func (a *Adapter) GroupRepos(ctx context.Context, accessToken, groupID string) ([]codehost.Repo, error) {
	if accessToken == "" {
		return nil, errConnectNoToken
	}
	if !numeric(groupID) {
		return nil, errConnectGone
	}
	one, err := connectGet[groupAnswer](ctx, a, accessToken, "/groups/"+groupID)
	if err != nil {
		return nil, err
	}
	if len(one.Items) != 1 || one.Items[0].ID == "" || one.Items[0].FullPath == "" {
		return nil, errConnectOdd
	}
	g := one.Items[0]
	topID := string(g.ID)
	if top, _, nested := strings.Cut(g.FullPath, "/"); nested {
		if topID, err = a.topGroupID(ctx, accessToken, top); err != nil {
			return nil, err
		}
	}
	owner, _ := strconv.ParseInt(topID, 10, 64)
	page, err := connectGet[connectProject](ctx, a, accessToken,
		"/groups/"+groupID+"/projects"+query("include_subgroups", "true", "with_shared", "false", "archived", "false", "per_page", pageSize))
	if err != nil {
		return nil, err
	}
	if page.More {
		return nil, errConnectTooMany
	}
	out := make([]codehost.Repo, 0, len(page.Items))
	for _, p := range page.Items {
		if p.ID <= 0 || p.PathWithNamespace == "" {
			return nil, errConnectOdd
		}
		if p.Archived {
			continue
		}
		out = append(out, p.repo(a.base, p.PathWithNamespace, owner))
	}
	return out, nil
}
