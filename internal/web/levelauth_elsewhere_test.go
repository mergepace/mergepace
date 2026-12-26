package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/groupconnect"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// everySession gives every web session one sign-in with the other host.
type everySession struct{}

func (everySession) Token(context.Context, string, string) (string, error) { return "tok", nil }

// An account's owner is read on its own host: octo is account 1 on GitHub,
// and the GitLab group with ID 1 is someone else's until GitLab itself says
// octo owns it.
func TestAccountOwnerOnItsOwnHost(t *testing.T) {
	t.Parallel()
	app, _, signedIn := levelSite(t)
	owns := false
	app.MoreSignIns.Groups = &groupconnect.Handler{Tokens: everySession{}, Now: app.Now, Hosts: []groupconnect.Host{{ID: "gitlab.example",
		Owns: func(_ context.Context, _, id string) (bool, error) { return owns && id == "1", nil }}}}
	r := signedIn(httptest.NewRequest(http.MethodGet, "/", nil))
	u := app.Auth.Current(r)
	if u == nil || u.ID != 1 {
		t.Fatalf("octo isn't account 1: %+v", u)
	}
	group := workspaces.Account{Host: "gitlab.example", OwnerID: "1", Login: "acme"}
	sr := store.Repository{Host: group.Host, OwnerID: group.OwnerID, OwnerLogin: group.Login}
	target := levelTarget{Kind: levels.Org, Owner: "acme", OwnerID: ownerIDOf(app, sr), Repo: "acme/app", Host: group.Host, OwnerKey: group.OwnerID}
	role := func() codehost.Role {
		t.Helper()
		h := webHostRoles{s: app, r: r, u: u, via: map[workspaces.Account]string{accountKey(group): "acme/app"}, known: map[workspaces.Account]bool{}}
		got, err := h.AccountRole(t.Context(), group, orgPerson(u), true)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	if ownerIDOf(app, sr) != 0 || ownerIDOf(app, store.Repository{Host: "github.com", OwnerID: "50"}) != 50 {
		t.Error("only an owner on the main host has an ID to ask it about")
	}
	if got := role(); got != codehost.RoleNone {
		t.Errorf("the same number on another host gives %q", got)
	}
	if e := app.canEditLevel(t.Context(), r, target, true); e.OK {
		t.Error("the same number on another host may change the workspace's settings")
	}
	owns = true
	if got := role(); got != codehost.RoleOwner {
		t.Errorf("the group's Owner there gets %q, want owner", got)
	}
	if e := app.canEditLevel(t.Context(), r, target, true); !e.OK {
		t.Errorf("the group's Owner there can't change the settings: %s", e.Why)
	}

	app.MoreSignIns.Groups = nil
	if got := role(); got != codehost.RoleNone {
		t.Errorf("a host this server no longer lists gives %q", got)
	}
	if e := app.canEditLevel(t.Context(), r, target, true); e.OK || strings.TrimSpace(e.Why) == "" {
		t.Errorf("a host this server no longer lists: %+v", e)
	}
}
