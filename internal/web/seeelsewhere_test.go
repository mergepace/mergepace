package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/hostsource"
	"github.com/mergepace/mergepace/internal/route"
)

var _ repoSeer = (*hostsource.Repo)(nil)

// seenRepo is a reader on another host whose repository its session can open.
type seenRepo struct {
	route.Source
	session *string // set to the one it was asked for
	ok      bool
	err     error
}

func (r seenRepo) CanSee(_ context.Context, session string) (bool, error) {
	*r.session = session
	return r.ok, r.err
}

// Who can open a repository on another code host is asked there, with their own
// sign-in; the main host is never asked, whatever it would say.
func TestWhoCanOpenARepositoryElsewhere(t *testing.T) {
	t.Parallel()
	var asked string
	site, _, app := signinAppWith(t, fakeOAuth(t), nil)
	app.Log = slog.New(slog.DiscardHandler)
	c, _ := signIn(t, site, "good")
	app.canSeeFn = func(_ context.Context, _ *http.Request, repo string) (bool, error) {
		if repo != "acme/app" {
			t.Errorf("the main host was asked about %s", repo)
		}
		return true, nil
	}
	app.Router.SourceOf = func(repo string) route.Source {
		switch repo {
		case "forge.example:acme/mine":
			return seenRepo{session: &asked, ok: true}
		case "forge.example:acme/theirs":
			return seenRepo{session: &asked}
		case "forge.example:acme/away":
			return seenRepo{session: &asked, ok: true, err: errors.New("away")}
		case "forge.example:acme/plain":
			return onlyReads{}
		}
		return nil
	}
	req := func(client *http.Client) *http.Request {
		r := httptest.NewRequest(http.MethodGet, site.URL+"/", nil)
		for _, k := range client.Jar.Cookies(r.URL) {
			r.AddCookie(k)
		}
		return r
	}
	for repo, want := range map[string]bool{
		"acme/app": true, "forge.example:acme/mine": true, "forge.example:acme/theirs": false,
		"forge.example:acme/away": false, "forge.example:acme/plain": false,
	} {
		if got := app.canSee(req(c), repo); got != want {
			t.Errorf("%s: %v, want %v", repo, got, want)
		}
		if app.removedPage(httptest.NewRecorder(), req(c), repo) {
			t.Errorf("%s: answered as one the app was removed from", repo)
		}
	}
	asked = ""
	app.canSee(req(c), "forge.example:acme/mine")
	if asked != app.Auth.SessionHash(req(c)) || asked == "" {
		t.Errorf("asked for session %q", asked)
	}
	asked = ""
	if app.canSee(req(noFollowT(t)), "forge.example:acme/mine") || asked != "" {
		t.Errorf("signed out, it was opened or asked about (%q)", asked)
	}
}

var _ roleReader = (*hostsource.Repo)(nil)

// roleRepo is a reader on another host that gives one person a role.
type roleRepo struct {
	route.Source
	user int64
	role codehost.Role
	err  error
}

func (r roleRepo) Role(_ context.Context, user int64) (codehost.Role, error) {
	if user != r.user {
		return codehost.RoleNone, nil
	}
	return r.role, r.err
}

// What a person may do in a repository on another host is their role there. The
// main host is never asked, and someone known only by a login has none.
func TestWhoMayChangeARepositoryElsewhere(t *testing.T) {
	t.Parallel()
	app, hits := appCountingHost(t)
	roles := map[string]codehost.Role{"none": codehost.RoleNone, "read": codehost.RoleViewer, "write": codehost.RoleMember, "admin": codehost.RoleAdmin, "owner": codehost.RoleOwner, "odd": "chief"}
	app.Router = &route.Router{SourceOf: func(repo string) route.Source {
		name := strings.TrimPrefix(repo, "forge.example:acme/")
		if name == "away" {
			return roleRepo{user: 7, role: codehost.RoleOwner, err: errors.New("away")}
		}
		if role, ok := roles[name]; ok {
			return roleRepo{user: 7, role: role}
		}
		return onlyReads{}
	}}
	ctx := context.Background()
	for name, want := range map[string]string{"none": "none", "read": "read", "write": "write", "admin": "admin", "owner": "admin", "odd": "none", "plain": "none"} {
		repo := "forge.example:acme/" + name
		for _, fresh := range []bool{false, true} {
			if got, id, err := app.permissionWithID(ctx, "ana", 7, repo, fresh, false); err != nil || got != want || id != 7 {
				t.Errorf("%s, fresh %v: %s of %d, %v; want %s", name, fresh, got, id, err, want)
			}
		}
		if got, err := app.permission(ctx, "ben", 8, repo, true); err != nil || got != "none" {
			t.Errorf("%s: somebody else has %s, %v", name, got, err)
		}
		if got, err := app.permissionOf(ctx, "ana", 0, repo, true, true); err != nil || got != "none" {
			t.Errorf("%s: a login alone has %s, %v", name, got, err)
		}
	}
	if got, err := app.permission(ctx, "ana", 7, "forge.example:acme/away", true); err == nil || got != "" {
		t.Errorf("no answer: %q, %v", got, err)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("the main host was asked %d times", n)
	}
}

// appCountingHost is an app whose main host counts what it is asked.
func appCountingHost(t *testing.T) (*Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(host.Close)
	app, err := New(&github.Client{BaseURL: host.URL, HTTP: host.Client()}, config.Default(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return app, &hits
}
