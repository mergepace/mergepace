package gitlab

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

const token = "glpat-test-token-7f3c"

// fakeUser is an account on the fake server: its level on project 101
// (top/sub/app, through its group) and on the top-level group "top".
type fakeUser struct {
	id         int
	state      string // the account's
	level      int    // on project 101; -1 when not a member
	memberSt   string // the membership's
	groupLevel int    // on group 11 ("top"); -1 when not a member
}

var fakeUsers = map[string]fakeUser{
	"reporter":   {1, "active", levelReporter, "active", -1},
	"developer":  {2, "active", levelDeveloper, "active", levelDeveloper},
	"maintainer": {3, "active", levelMaintainer, "active", levelMaintainer},
	"owner":      {4, "active", levelOwner, "active", levelOwner},
	"guest":      {5, "active", levelGuest, "active", levelGuest},
	"planner":    {6, "active", levelPlanner, "active", -1},
	"minimal":    {7, "active", levelMinimal, "active", levelMinimal},
	"oddlevel":   {8, "active", 35, "active", 45},
	"blocked":    {9, "blocked", levelOwner, "active", levelOwner},
	"awaiting":   {10, "active", levelDeveloper, "awaiting", levelOwner},
	"stranger":   {11, "active", -1, "", -1},
	"oldserver":  {12, "active", levelDeveloper, "", levelOwner}, // no state on the membership
	// Accounts for personal namespace 20 ("solo"): their own projects are
	// in userProjects.
	"solo":      {13, "active", -1, "", -1},
	"lookalike": {14, "active", -1, "", -1},
	"noproject": {15, "active", -1, "", -1},
	"listfails": {16, "active", -1, "", -1},
	"listhides": {17, "active", -1, "", -1},
	"oddkind":   {18, "active", -1, "", -1},
	"soloblock": {19, "blocked", -1, "", -1},
}

// userProjects is each account's own projects (GET /users/:id/projects):
// the namespace each lives in. An account not here has none.
var userProjects = map[string][]any{
	"/users/13/projects": {map[string]any{"id": 102, "path_with_namespace": "solo/app",
		"namespace": map[string]any{"id": 20, "kind": "user", "path": "solo", "full_path": "solo"}}},
	// Same name as namespace 20, another namespace: only the ID counts.
	"/users/14/projects": {map[string]any{"id": 103, "path_with_namespace": "solo/app",
		"namespace": map[string]any{"id": 21, "kind": "user", "path": "solo", "full_path": "solo"}}},
	"/users/15/projects": {},
	"/users/18/projects": {map[string]any{"id": 104, "namespace": map[string]any{"id": 20, "kind": "group", "path": "solo"}}},
	"/users/19/projects": {map[string]any{"id": 102, "namespace": map[string]any{"id": 20, "kind": "user", "path": "solo"}}},
}

// fakeGitLab is GitLab's REST v4 for the adapter's reads. Every call must
// carry the token. The hits count the calls made.
func fakeGitLab(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	return fakeGitLabWith(t, nil)
}

// fakeGitLabWith is fakeGitLab with extra, which answers first: it says
// whether it handled the request (its path is the API path).
func fakeGitLabWith(t *testing.T, extra func(w http.ResponseWriter, r *http.Request, path string) bool) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	write := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		p := strings.TrimPrefix(r.URL.EscapedPath(), "/api/v4") // GraphQL is at /api/graphql
		if strings.HasPrefix(p, "/projects/403/") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if extra != nil && extra(w, r, p) {
			return
		}
		if merges(t, w, r, p) {
			return
		}
		switch p {
		case "/projects/top%2Fsub%2Fapp", "/projects/top%2Fsub%2Fapp-renamed":
			write(w, map[string]any{"id": 101, "path_with_namespace": "top/sub/app", "default_branch": "main",
				"visibility": "private", "web_url": "https://elsewhere.example/top/sub/app",
				"namespace": map[string]any{"id": 12, "kind": "group", "path": "sub", "full_path": "top/sub", "parent_id": 11}})
			return
		case "/projects/solo%2Fapp":
			write(w, map[string]any{"id": 102, "path_with_namespace": "solo/app", "default_branch": "trunk",
				"visibility": "internal", "web_url": srvURL(r) + "/solo/app",
				"namespace": map[string]any{"id": 20, "kind": "user", "path": "solo", "full_path": "solo"}})
			return
		case "/projects/hidden%2Fapp", "/projects/403", "/users/17/projects":
			w.WriteHeader(http.StatusForbidden)
			return
		case "/projects/broken%2Fapp", "/projects/500/members/all/2", "/users/16/projects":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"boom ` + token + `"}`))
			return
		case "/namespaces/top", "/namespaces/11":
			write(w, map[string]any{"id": 11, "kind": "group", "path": "top", "full_path": "top", "parent_id": nil})
			return
		case "/namespaces/solo", "/namespaces/20":
			write(w, map[string]any{"id": 20, "kind": "user", "path": "solo", "full_path": "solo", "parent_id": nil})
			return
		case "/namespaces/top%2Fsub", "/namespaces/12":
			write(w, map[string]any{"id": 12, "kind": "group", "path": "sub", "full_path": "top/sub", "parent_id": 11})
			return
		case "/users/13/projects", "/users/14/projects", "/users/15/projects", "/users/18/projects", "/users/19/projects":
			if r.URL.Query().Get("per_page") == "" {
				t.Errorf("%s read without per_page", p)
			}
			write(w, userProjects[p])
			return
		case "/users":
			name := r.URL.Query().Get("username")
			u, ok := fakeUsers[name]
			if !ok {
				write(w, []any{})
				return
			}
			write(w, []any{map[string]any{"id": u.id, "username": name, "state": u.state}})
			return
		}
		for name, u := range fakeUsers {
			if p == "/users/"+itoa(u.id) {
				write(w, map[string]any{"id": u.id, "username": name, "state": u.state, "bot": false})
				return
			}
		}
		for _, scope := range []struct {
			prefix string
			level  func(fakeUser) int
		}{
			{"/projects/101/members/all/", func(u fakeUser) int { return u.level }},
			{"/groups/11/members/all/", func(u fakeUser) int { return u.groupLevel }},
		} {
			id, ok := strings.CutPrefix(p, scope.prefix)
			if !ok {
				continue
			}
			for _, u := range fakeUsers {
				if l := scope.level(u); id == itoa(u.id) && l >= 0 {
					m := map[string]any{"id": u.id, "access_level": l}
					if u.memberSt != "" {
						m["state"] = u.memberSt
					}
					write(w, m)
					return
				}
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func srvURL(r *http.Request) string { return "https://" + r.Host }

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// newAdapter is an adapter on srv: a private address, as a self-managed
// server on a private network is (a configured host).
func newAdapter(t *testing.T, srv *httptest.Server) *Adapter {
	t.Helper()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	a, err := New(Config{
		ID: "gl-1", BaseURL: srv.URL + "/",
		Token: func(context.Context) (string, error) { return token, nil },
		TLS:   &tls.Config{RootCAs: pool},
	})
	if err != nil {
		t.Fatal(err)
	}
	a.http.Retries = -1 // a failed read answers at once in these tests
	return a
}

func TestRoleLevelByLevel(t *testing.T) {
	t.Parallel()
	srv, _ := fakeGitLab(t)
	a := newAdapter(t, srv)
	ctx := context.Background()
	for login, want := range map[string]codehost.Role{
		"reporter":   codehost.RoleViewer,
		"developer":  codehost.RoleMember,
		"maintainer": codehost.RoleAdmin,
		"owner":      codehost.RoleAdmin,
		"guest":      codehost.RoleNone,
		"planner":    codehost.RoleNone,
		"minimal":    codehost.RoleNone,
		"oddlevel":   codehost.RoleNone, // a level it doesn't know
		"blocked":    codehost.RoleNone, // the account isn't active
		"awaiting":   codehost.RoleNone, // the membership isn't active
		"stranger":   codehost.RoleNone, // not a member
		"nobody":     codehost.RoleNone, // no such account
		"oldserver":  codehost.RoleMember,
		"bad/login":  codehost.RoleNone,
		"":           codehost.RoleNone,
	} {
		got, err := a.Role(ctx, "101", login)
		if err != nil || got != want {
			t.Errorf("Role(%q) = %q, %v; want %q", login, got, err, want)
		}
		u, ok := fakeUsers[login]
		if !ok {
			continue
		}
		// The same by the account's ID.
		if got, err := a.AccountRole(ctx, "101", itoa(u.id)); err != nil || got != want {
			t.Errorf("AccountRole(%s) = %q, %v; want %q", login, got, err, want)
		}
	}
	for _, id := range []string{"", "0", "-1", "01", "99999", "2/../3", "developer"} {
		if got, err := a.AccountRole(ctx, "101", id); err != nil || got != codehost.RoleNone {
			t.Errorf("AccountRole(%q) = %q, %v; want none", id, got, err)
		}
	}
	if got, err := a.AccountRole(ctx, "500", "2"); err == nil || got != codehost.RoleNone {
		t.Errorf("AccountRole on a server error = %q, %v; want none and an error", got, err)
	}
}

func TestRoleInARepositoryItCantReadIsNone(t *testing.T) {
	t.Parallel()
	srv, hits := fakeGitLab(t)
	a := newAdapter(t, srv)
	ctx := context.Background()
	for _, id := range []string{"999", "403"} {
		if got, err := a.Role(ctx, id, "owner"); err != nil || got != codehost.RoleNone {
			t.Errorf("Role in repository %s = %q, %v; want none", id, got, err)
		}
	}
	before := hits.Load()
	for _, id := range []string{"", "abc", "0", "-1", "01", "101/../102", "101%2F"} {
		if got, err := a.Role(ctx, id, "owner"); err != nil || got != codehost.RoleNone {
			t.Errorf("Role in repository %q = %q, %v; want none", id, got, err)
		}
	}
	if hits.Load() != before {
		t.Errorf("an ID that isn't one was sent to GitLab")
	}
	// A failed call is no access, with its error, and the error holds no
	// token.
	got, err := a.Role(ctx, "500", "developer")
	if got != codehost.RoleNone || err == nil {
		t.Fatalf("Role on a server error = %q, %v; want none and an error", got, err)
	}
	if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "boom") {
		t.Errorf("the error holds the token or the answer: %q", err)
	}
}

func TestRoleWithoutAWorkingTokenIsNone(t *testing.T) {
	t.Parallel()
	srv, hits := fakeGitLab(t)
	a := newAdapter(t, srv)
	a.token = func(context.Context) (string, error) { return "", errors.New("refresh failed for " + token) }
	got, err := a.Role(context.Background(), "101", "owner")
	if got != codehost.RoleNone || !errors.Is(err, errToken) || strings.Contains(err.Error(), token) {
		t.Fatalf("Role without a token = %q, %v; want none and errToken without the token", got, err)
	}
	if hits.Load() != 0 {
		t.Errorf("a call was sent without a token")
	}
	// A token GitLab refuses: whatever it can't read is no access.
	a = newAdapter(t, srv)
	a.token = func(context.Context) (string, error) { return "glpat-wrong", nil }
	if got, err := a.Role(context.Background(), "101", "owner"); got != codehost.RoleNone {
		t.Fatalf("Role with a refused token = %q, %v; want none", got, err)
	}
}

func TestOwnerRoleOnlyOwnersOwn(t *testing.T) {
	t.Parallel()
	srv, _ := fakeGitLab(t)
	a := newAdapter(t, srv)
	ctx := context.Background()
	for login, want := range map[string]codehost.Role{
		"owner":      codehost.RoleOwner,
		"maintainer": codehost.RoleNone, // admin of the repositories only
		"developer":  codehost.RoleNone,
		"guest":      codehost.RoleNone,
		"minimal":    codehost.RoleNone,
		"oddlevel":   codehost.RoleNone,
		"blocked":    codehost.RoleNone,
		"awaiting":   codehost.RoleNone,
		"reporter":   codehost.RoleNone, // not a member
		"oldserver":  codehost.RoleOwner,
	} {
		if got, err := a.OwnerRole(ctx, "11", login); err != nil || got != want {
			t.Errorf("OwnerRole(top, %q) = %q, %v; want %q", login, got, err, want)
		}
	}
	// A subgroup, another person's namespace, missing, not IDs.
	for _, id := range []string{"12", "20", "999", "abc", ""} {
		if got, err := a.OwnerRole(ctx, id, "owner"); err != nil || got != codehost.RoleNone {
			t.Errorf("OwnerRole(%q, owner) = %q, %v; want none", id, got, err)
		}
	}
}

func TestOwnerRolePersonalNamespaceOwnedByItsUser(t *testing.T) {
	t.Parallel()
	srv, _ := fakeGitLab(t)
	a := newAdapter(t, srv)
	ctx := context.Background()
	for login, want := range map[string]codehost.Role{
		"solo":      codehost.RoleOwner, // its user
		"lookalike": codehost.RoleNone,  // a namespace with the same name, another ID
		"noproject": codehost.RoleNone,  // nothing to read it from: fail closed
		"listhides": codehost.RoleNone,  // its projects can't be read
		"oddkind":   codehost.RoleNone,  // its project isn't in a personal namespace
		"soloblock": codehost.RoleNone,  // the account isn't active
		"owner":     codehost.RoleNone,  // Owner of a group, not of this namespace
		"nobody":    codehost.RoleNone,
		"bad/login": codehost.RoleNone,
		"":          codehost.RoleNone,
	} {
		if got, err := a.OwnerRole(ctx, "20", login); err != nil || got != want {
			t.Errorf("OwnerRole(solo, %q) = %q, %v; want %q", login, got, err, want)
		}
	}
	// Unreadable namespaces are none, even for the user.
	for _, id := range []string{"999", "21", "0", "abc"} {
		if got, err := a.OwnerRole(ctx, id, "solo"); err != nil || got != codehost.RoleNone {
			t.Errorf("OwnerRole(%q, solo) = %q, %v; want none", id, got, err)
		}
	}
	// A failed read is none, with an error that holds no token.
	got, err := a.OwnerRole(ctx, "20", "listfails")
	if got != codehost.RoleNone || err == nil {
		t.Fatalf("OwnerRole on a server error = %q, %v; want none and an error", got, err)
	}
	if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "boom") {
		t.Errorf("the error holds the token or the answer: %q", err)
	}
}

func TestRepoBelongsToTheTopLevelGroup(t *testing.T) {
	t.Parallel()
	srv, _ := fakeGitLab(t)
	a := newAdapter(t, srv)
	ctx := context.Background()
	r, err := a.Repo(ctx, "top/sub/app")
	if err != nil {
		t.Fatal(err)
	}
	want := codehost.Repo{ID: "101", OwnerID: "11", Path: "top/sub/app", DefaultBranch: "main",
		Visibility: codehost.Private, WebURL: srv.URL + "/top/sub/app"} // never a link off the server
	if r != want {
		t.Errorf("Repo = %+v\nwant %+v", r, want)
	}
	r, err = a.Repo(ctx, "solo/app")
	if err != nil {
		t.Fatal(err)
	}
	if r.ID != "102" || r.OwnerID != "20" || r.Visibility != codehost.Public || r.WebURL != srv.URL+"/solo/app" {
		t.Errorf("a person's repository = %+v; want owner 20, internal read as public", r)
	}
}

func TestRepoItCantReadFailsClosed(t *testing.T) {
	t.Parallel()
	srv, hits := fakeGitLab(t)
	a := newAdapter(t, srv)
	ctx := context.Background()
	for _, p := range []string{"top/missing", "hidden/app"} {
		if _, err := a.Repo(ctx, p); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("Repo(%q) = %v; want ErrNotFound", p, err)
		}
	}
	before := hits.Load()
	for _, p := range []string{"", "app", "top//app", "top/../app", "/top/app", "top/app/"} {
		if _, err := a.Repo(ctx, p); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("Repo(%q) = %v; want ErrNotFound", p, err)
		}
	}
	if hits.Load() != before {
		t.Errorf("a path that isn't one was sent to GitLab")
	}
	_, err := a.Repo(ctx, "broken/app")
	if err == nil || errors.Is(err, codehost.ErrNotFound) || strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "boom") {
		t.Errorf("Repo on a server error = %v; want an error without the token or the answer", err)
	}
}

func TestOwner(t *testing.T) {
	t.Parallel()
	srv, _ := fakeGitLab(t)
	a := newAdapter(t, srv)
	ctx := context.Background()
	if o, err := a.Owner(ctx, "top"); err != nil || o != (codehost.Owner{ID: "11", Path: "top", Kind: codehost.OwnerGroup}) {
		t.Errorf("Owner(top) = %+v, %v", o, err)
	}
	if o, err := a.Owner(ctx, "solo"); err != nil || o != (codehost.Owner{ID: "20", Path: "solo", Kind: codehost.OwnerPerson}) {
		t.Errorf("Owner(solo) = %+v, %v", o, err)
	}
	for _, p := range []string{"top/sub", "missing", "", ".."} { // a subgroup is no owner
		if _, err := a.Owner(ctx, p); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("Owner(%q) = %v; want ErrNotFound", p, err)
		}
	}
}

func TestNewChecksItsConfig(t *testing.T) {
	t.Parallel()
	tok := func(context.Context) (string, error) { return token, nil }
	for name, c := range map[string]Config{
		"http":     {BaseURL: "http://gitlab.example", Token: tok},
		"empty":    {BaseURL: "", Token: tok},
		"no host":  {BaseURL: "https://", Token: tok},
		"query":    {BaseURL: "https://gitlab.example?x=1", Token: tok},
		"userinfo": {BaseURL: "https://me:" + token + "@gitlab.example", Token: tok},
		"no token": {BaseURL: "https://gitlab.example"},
	} {
		_, err := New(c)
		if err == nil {
			t.Errorf("%s: no error", name)
		} else if strings.Contains(err.Error(), token) {
			t.Errorf("%s: the error holds the token: %q", name, err)
		}
	}
	a, err := New(Config{ID: "gl", BaseURL: "https://gitlab.example/", Token: tok})
	if err != nil {
		t.Fatal(err)
	}
	if in := a.Info(); in.BaseURL != "https://gitlab.example" || in.Kind != Name || in.ID != "gl" || in.Nouns.ChangeRef(7) != "!7" {
		t.Errorf("Info = %+v", in)
	}
}

func TestDescribesItselfAndClaimsOnlyWhatIsBuilt(t *testing.T) {
	t.Parallel()
	a, err := New(Config{BaseURL: "https://gitlab.example", Token: func(context.Context) (string, error) { return token, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Spec().Check(); err != nil {
		t.Fatalf("Spec: %v", err)
	}
	if a.Name() != a.Spec().Name || a.Spec().Area != "code_host" {
		t.Errorf("Name %q, Spec %+v", a.Name(), a.Spec())
	}
	// Only what is built and tested (merge_test.go, check_test.go and the kit).
	if want := (codehost.Caps{codehost.CapMerge: true, codehost.CapCheck: true, codehost.CapWebhooks: true}); !maps.Equal(a.Caps(), want) {
		t.Errorf("Caps = %v; want %v", a.Caps(), want)
	}
}

func TestLevelMaps(t *testing.T) {
	t.Parallel()
	for level, want := range map[int]codehost.Role{
		levelNoAccess: codehost.RoleNone, levelMinimal: codehost.RoleNone, levelGuest: codehost.RoleNone,
		levelPlanner: codehost.RoleNone, levelReporter: codehost.RoleViewer, levelDeveloper: codehost.RoleMember,
		levelMaintainer: codehost.RoleAdmin, levelOwner: codehost.RoleAdmin, -1: codehost.RoleNone,
		25: codehost.RoleNone, 60: codehost.RoleNone,
	} {
		if got := repoRole(level); got != want {
			t.Errorf("repoRole(%d) = %q; want %q", level, got, want)
		}
		wantOwner := codehost.RoleNone
		if level == levelOwner {
			wantOwner = codehost.RoleOwner
		}
		if got := ownerRole(level); got != wantOwner {
			t.Errorf("ownerRole(%d) = %q; want %q", level, got, wantOwner)
		}
	}
}
