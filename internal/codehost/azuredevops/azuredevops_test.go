package azuredevops

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

const token = "ado-test-token-7f3c"

// The fake organization "acme": project "Web App" with repositories "api"
// (inherits from the project) and "locked" (doesn't), and a second
// project with "site".
const (
	orgID      = "11111111-1111-1111-1111-111111111111"
	projectID  = "22222222-2222-2222-2222-222222222222"
	project2ID = "44444444-4444-4444-4444-444444444444"
	repoID     = "33333333-3333-3333-3333-333333333333"
	lockedID   = "33333333-3333-3333-3333-00000000000a"
	siteID     = "55555555-5555-5555-5555-555555555555"
	disabledID = "33333333-3333-3333-3333-00000000000d"
	hiddenID   = "33333333-3333-3333-3333-000000000403"
	brokenID   = "33333333-3333-3333-3333-000000000500"
)

// The groups, by descriptor.
const (
	gReaders  = "Microsoft.TeamFoundation.Identity;S-1-9-1-readers"
	gContrib  = "Microsoft.TeamFoundation.Identity;S-1-9-1-contributors"
	gDeny     = "Microsoft.TeamFoundation.Identity;S-1-9-1-no-contribute"
	gPA       = "Microsoft.TeamFoundation.Identity;S-1-9-1-project-admins"
	gPAOther  = "Microsoft.TeamFoundation.Identity;S-1-9-2-project-admins"
	gPCA      = "Microsoft.TeamFoundation.Identity;S-1-9-0-collection-admins"
	gFakePCA  = "Microsoft.TeamFoundation.Identity;S-1-9-1-made-up-collection-admins"
	gInactive = "Microsoft.TeamFoundation.Identity;S-1-9-0-old-collection-admins"
)

type fakeGroup struct{ domain, name string }

var fakeGroups = map[string]fakeGroup{
	gReaders:  {projectDomain + projectID, "Readers"},
	gContrib:  {projectDomain + projectID, "Contributors"},
	gDeny:     {projectDomain + projectID, "No contribute"},
	gPA:       {projectDomain + projectID, projectAdmins},
	gPAOther:  {projectDomain + project2ID, projectAdmins},
	gPCA:      {collectionDomain + orgID, collectionAdmins},
	gFakePCA:  {projectDomain + projectID, collectionAdmins}, // same name, made in a project
	gInactive: {collectionDomain + orgID, collectionAdmins},
}

// fakeUser is an account: whether it is active, a group, and the groups
// it is in.
type fakeUser struct {
	active, group bool
	memberOf      []string
}

func person(groups ...string) fakeUser { return fakeUser{active: true, memberOf: groups} }

func descriptor(login string) string { return "Microsoft.IdentityModel.Claims.ClaimsIdentity;" + login }

var fakeUsers = map[string]fakeUser{
	"reader@acme.example":     person(gReaders),
	"dev@acme.example":        person(gContrib),
	"manager@acme.example":    person(),
	"padmin@acme.example":     person(gPA),
	"otheradmin@acme.example": person(gPAOther, gReaders),
	"pca@acme.example":        person(gPCA),
	"fakepca@acme.example":    person(gFakePCA),
	"oldpca@acme.example":     person(gInactive, gReaders),
	"denied@acme.example":     person(gContrib, gDeny),
	"odd@acme.example":        person(),
	"noread@acme.example":     person(),
	"override@acme.example":   person(gContrib),
	"inherited@acme.example":  person(),
	"stranger@acme.example":   person(),
	"inactive@acme.example":   {active: false, memberOf: []string{gPA}},
	"group@acme.example":      {active: true, group: true, memberOf: []string{gPA}},
	"twice@acme.example":      person(gPA),
	"many@acme.example":       person(many(maxGroups+1, gPA)...),
	"lots@acme.example":       person(many(chunk*2, gPA)...), // the admin group read in a later call
	`ACME\builder`:            person(gContrib),
}

// many is n groups that grant nothing, then last.
func many(n int, last string) []string {
	out := make([]string, 0, n)
	for i := 0; i < n-1; i++ {
		out = append(out, fmt.Sprintf("Microsoft.TeamFoundation.Identity;S-1-9-9-%d", i))
	}
	return append(out, last)
}

// ace is one fake access control entry; ext gives extendedInfo with the
// effective allow.
type ace struct {
	allow, deny int64
	ext         *int64
}

func effective(v int64) *int64 { return &v }

// fakeACLs are the Git Repositories entries by token, then descriptor.
var fakeACLs = map[string]map[string]ace{
	"repoV2/" + projectID: {
		gReaders:                          {allow: permRead},
		gContrib:                          {allow: permRead | permContribute},
		descriptor("noread@acme.example"): {allow: permContribute},
	},
	"repoV2/" + projectID + "/" + repoID: {
		descriptor("manager@acme.example"):   {allow: permRead | permManagePermissions},
		gDeny:                                {deny: permContribute},
		descriptor("odd@acme.example"):       {allow: 8 | 16}, // force push, create branch: no Read
		descriptor("override@acme.example"):  {deny: permRead},
		descriptor("inherited@acme.example"): {ext: effective(permRead | permContribute)},
	},
	"repoV2/" + projectID + "/" + lockedID: {
		descriptor("manager@acme.example"): {allow: permRead},
	},
}

// noInherit are the tokens whose list doesn't inherit from the project.
var noInherit = map[string]bool{"repoV2/" + projectID + "/" + lockedID: true}

type counters struct {
	hits, acl, groups atomic.Int32
	renamed           atomic.Bool
	merges            atomic.Int32 // completions asked for (merge_test.go)
	mergeBody         atomic.Value // the last completion's body, as []byte
}

// fakeAzureDevOps is Azure DevOps's REST API for the adapter's reads: the
// organization at /acme, identities at /vssps/acme. Every call must carry
// the token and api-version 7.0.
func fakeAzureDevOps(t *testing.T) (*httptest.Server, *counters) {
	t.Helper()
	var n counters
	write := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	repo := func(w http.ResponseWriter, r *http.Request, id, proj, projName, name string, extra map[string]any) {
		v := map[string]any{"id": id, "name": name, "defaultBranch": "refs/heads/main",
			"webUrl":  "https://" + r.Host + "/acme/" + strings.ReplaceAll(projName, " ", "%20") + "/_git/" + name,
			"project": map[string]any{"id": proj, "name": projName, "visibility": "private"}}
		for k, x := range extra {
			v[k] = x
		}
		write(w, v)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.hits.Add(1)
		basic := "Basic " + base64.StdEncoding.EncodeToString([]byte(":"+token))
		if a := r.Header.Get("Authorization"); a != "Bearer "+token && a != basic {
			// Azure DevOps answers a token it doesn't take with its
			// sign-in page.
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusNonAuthoritativeInfo)
			_, _ = w.Write([]byte("<html>Sign in</html>"))
			return
		}
		if r.URL.Query().Get("api-version") != "7.0" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Method == http.MethodPatch {
			mergeFake(w, r, &n)
			return
		}
		q := r.URL.Query()
		switch p := r.URL.EscapedPath(); p {
		case "/acme/_apis/connectionData":
			write(w, map[string]any{"instanceId": strings.ToUpper(orgID)})
		case "/acme/Web%20App/_apis/git/repositories/api", "/acme/_apis/git/repositories/" + repoID:
			repo(w, r, strings.ToUpper(repoID), projectID, "Web App", "api", nil)
		case "/acme/_apis/git/repositories/" + lockedID:
			repo(w, r, lockedID, projectID, "Web App", "locked", nil)
		case "/acme/Site/_apis/git/repositories/site":
			repo(w, r, siteID, project2ID, "Site", "site", map[string]any{
				"defaultBranch": "refs/heads/trunk", "webUrl": "https://elsewhere.example/site",
				"project": map[string]any{"id": project2ID, "name": "Site", "visibility": "organization"}})
		case "/acme/Web%20App/_apis/git/repositories/old", "/acme/_apis/git/repositories/" + disabledID:
			repo(w, r, disabledID, projectID, "Web App", "old", map[string]any{"isDisabled": true})
		case "/acme/Web%20App/_apis/git/repositories/hidden", "/acme/_apis/git/repositories/" + hiddenID:
			w.WriteHeader(http.StatusForbidden)
		case "/acme/Web%20App/_apis/git/repositories/broken", "/acme/_apis/git/repositories/" + brokenID:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"boom ` + token + `"}`))
		case "/vssps/acme/_apis/identities":
			if ds := q.Get("descriptors"); ds != "" {
				n.groups.Add(1)
				var out []any
				for _, d := range strings.Split(ds, ",") {
					g, ok := fakeGroups[d]
					if !ok {
						out = append(out, nil)
						continue
					}
					out = append(out, map[string]any{"descriptor": d, "isActive": d != gInactive, "isContainer": true,
						"properties": map[string]any{"Domain": map[string]any{"$value": g.domain}, "Account": map[string]any{"$value": g.name}}})
				}
				write(w, map[string]any{"count": len(out), "value": out})
				return
			}
			login := q.Get("filterValue")
			if login == "boom@acme.example" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			u, ok := fakeUsers[login]
			if !ok || q.Get("queryMembership") != "Expanded" {
				write(w, map[string]any{"count": 0, "value": []any{}})
				return
			}
			id := map[string]any{"descriptor": descriptor(login), "isActive": u.active, "isContainer": u.group,
				"memberOf": u.memberOf, "properties": map[string]any{"Account": map[string]any{"$value": strings.ToUpper(login)}}}
			out := []any{id}
			if login == "twice@acme.example" {
				out = append(out, id)
			}
			write(w, map[string]any{"count": len(out), "value": out})
		case "/acme/_apis/accesscontrollists/" + gitNamespace:
			n.acl.Add(1)
			tok, ds := q.Get("token"), strings.Split(q.Get("descriptors"), ",")
			if len(ds) > chunk || q.Get("includeExtendedInfo") != "true" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			aces := map[string]any{}
			for _, d := range ds {
				e, ok := fakeACLs[tok][d]
				if !ok {
					continue
				}
				v := map[string]any{"descriptor": d, "allow": e.allow, "deny": e.deny}
				if e.ext != nil {
					v["extendedInfo"] = map[string]any{"effectiveAllow": *e.ext}
				}
				aces[d] = v
			}
			var lists []any
			if _, ok := fakeACLs[tok]; ok {
				lists = append(lists, map[string]any{"token": tok, "inheritPermissions": !noInherit[tok], "acesDictionary": aces})
				// An entry for another token never counts.
				lists = append(lists, map[string]any{"token": tok + "/other", "inheritPermissions": true,
					"acesDictionary": map[string]any{gReaders: map[string]any{"descriptor": gReaders, "allow": 0xffff}}})
			}
			write(w, map[string]any{"count": len(lists), "value": lists})
		default:
			if !readsFake(w, r, &n) {
				w.WriteHeader(http.StatusNotFound)
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

// newAdapter is an adapter on srv: a private address, as an Azure DevOps
// Server on a private network is (a configured host).
func newAdapter(t *testing.T, srv *httptest.Server) *Adapter {
	t.Helper()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	a, err := New(Config{
		ID: "ado-1", BaseURL: srv.URL + "/acme/", IdentityURL: srv.URL + "/vssps/acme",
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
	srv, _ := fakeAzureDevOps(t)
	a := newAdapter(t, srv)
	ctx := context.Background()
	for login, want := range map[string]codehost.Role{
		"reader@acme.example":     codehost.RoleViewer, // Read, from the project
		"dev@acme.example":        codehost.RoleMember, // Contribute
		`ACME\builder`:            codehost.RoleMember, // a server account
		"manager@acme.example":    codehost.RoleAdmin,  // Manage permissions
		"padmin@acme.example":     codehost.RoleAdmin,  // Project Administrators
		"pca@acme.example":        codehost.RoleAdmin,  // Project Collection Administrators
		"lots@acme.example":       codehost.RoleAdmin,  // the group read in a later call
		"inherited@acme.example":  codehost.RoleMember, // effective, from the answer's extended info
		"otheradmin@acme.example": codehost.RoleViewer, // admin of another project only
		"fakepca@acme.example":    codehost.RoleNone,   // a project's group with the collection admins' name
		"oldpca@acme.example":     codehost.RoleViewer, // a group that isn't active
		"denied@acme.example":     codehost.RoleViewer, // a deny in one group wins
		"override@acme.example":   codehost.RoleNone,   // Read denied on the repository
		"odd@acme.example":        codehost.RoleNone,   // permissions it doesn't map, no Read
		"noread@acme.example":     codehost.RoleNone,   // Contribute without Read
		"stranger@acme.example":   codehost.RoleNone,   // nothing allowed
		"inactive@acme.example":   codehost.RoleNone,   // the account isn't active
		"group@acme.example":      codehost.RoleNone,   // a group, not a person
		"twice@acme.example":      codehost.RoleNone,   // two answers
		"many@acme.example":       codehost.RoleNone,   // more groups than it reads
		"nobody@acme.example":     codehost.RoleNone,   // no such account
		"bad,login":               codehost.RoleNone,
		"bad login":               codehost.RoleNone,
		"":                        codehost.RoleNone,
	} {
		got, err := a.Role(ctx, repoID, login)
		if err != nil || got != want {
			t.Errorf("Role(%q) = %q, %v; want %q", login, got, err, want)
		}
	}
}

func TestRoleOnARepositoryThatDoesntInherit(t *testing.T) {
	t.Parallel()
	srv, _ := fakeAzureDevOps(t)
	a := newAdapter(t, srv)
	ctx := context.Background()
	for login, want := range map[string]codehost.Role{
		"dev@acme.example":     codehost.RoleNone, // the project's Contribute doesn't reach it
		"manager@acme.example": codehost.RoleViewer,
		"padmin@acme.example":  codehost.RoleAdmin,
	} {
		if got, err := a.Role(ctx, lockedID, login); err != nil || got != want {
			t.Errorf("Role(locked, %q) = %q, %v; want %q", login, got, err, want)
		}
	}
}

func TestPermRole(t *testing.T) {
	t.Parallel()
	for perms, want := range map[int64]codehost.Role{
		0: codehost.RoleNone, permRead: codehost.RoleViewer, permRead | permContribute: codehost.RoleMember,
		permRead | permManagePermissions: codehost.RoleAdmin, permContribute: codehost.RoleNone,
		permManagePermissions: codehost.RoleNone, 8 | 16 | 1: codehost.RoleNone, permRead | 8: codehost.RoleViewer,
	} {
		if got := permRole(perms); got != want {
			t.Errorf("permRole(%d) = %q; want %q", perms, got, want)
		}
	}
}

func TestRoleInARepositoryItCantReadIsNone(t *testing.T) {
	t.Parallel()
	srv, n := fakeAzureDevOps(t)
	a := newAdapter(t, srv)
	ctx := context.Background()
	for _, id := range []string{disabledID, hiddenID, "99999999-9999-9999-9999-999999999999"} {
		if got, err := a.Role(ctx, id, "pca@acme.example"); err != nil || got != codehost.RoleNone {
			t.Errorf("Role in repository %s = %q, %v; want none", id, got, err)
		}
	}
	before := n.hits.Load()
	for _, id := range []string{"", "api", "101", repoID + "/..", "../" + repoID, repoID + "%2F"} {
		if got, err := a.Role(ctx, id, "pca@acme.example"); err != nil || got != codehost.RoleNone {
			t.Errorf("Role in repository %q = %q, %v; want none", id, got, err)
		}
	}
	if n.hits.Load() != before {
		t.Errorf("an ID that isn't one was sent to Azure DevOps")
	}
	// A failed call is no access, with its error, and the error holds no
	// token or answer.
	for name, got := range map[string]func() (codehost.Role, error){
		"repository": func() (codehost.Role, error) { return a.Role(ctx, brokenID, "dev@acme.example") },
		"identity":   func() (codehost.Role, error) { return a.Role(ctx, repoID, "boom@acme.example") },
	} {
		role, err := got()
		if role != codehost.RoleNone || err == nil {
			t.Fatalf("%s: Role on a server error = %q, %v; want none and an error", name, role, err)
		}
		if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "boom") {
			t.Errorf("%s: the error holds the token or the answer: %q", name, err)
		}
	}
}

func TestRoleWithoutAWorkingTokenIsNone(t *testing.T) {
	t.Parallel()
	srv, n := fakeAzureDevOps(t)
	a := newAdapter(t, srv)
	a.token = func(context.Context) (string, error) { return "", errors.New("refresh failed for " + token) }
	got, err := a.Role(context.Background(), repoID, "pca@acme.example")
	if got != codehost.RoleNone || !errors.Is(err, errToken) || strings.Contains(err.Error(), token) {
		t.Fatalf("Role without a token = %q, %v; want none and errToken without the token", got, err)
	}
	if n.hits.Load() != 0 {
		t.Errorf("a call was sent without a token")
	}
	// A token Azure DevOps doesn't take answers its sign-in page: no
	// access, never read as an empty answer.
	a = newAdapter(t, srv)
	a.token = func(context.Context) (string, error) { return "wrong-token", nil }
	got, err = a.Role(context.Background(), repoID, "pca@acme.example")
	if got != codehost.RoleNone || err == nil || strings.Contains(err.Error(), "wrong-token") {
		t.Fatalf("Role with a refused token = %q, %v; want none and an error without the token", got, err)
	}
	if o, err := a.OwnerRole(context.Background(), orgID, "pca@acme.example"); o != codehost.RoleNone || err == nil {
		t.Fatalf("OwnerRole with a refused token = %q, %v; want none and an error", o, err)
	}
}

func TestPersonalAccessTokenIsSentAsBasic(t *testing.T) {
	t.Parallel()
	srv, _ := fakeAzureDevOps(t)
	a := newAdapter(t, srv)
	a.pat = true
	if got, err := a.Role(context.Background(), repoID, "dev@acme.example"); err != nil || got != codehost.RoleMember {
		t.Fatalf("Role with a personal access token = %q, %v; want member", got, err)
	}
}

func TestOwnerRoleOnlyCollectionAdminsOwn(t *testing.T) {
	t.Parallel()
	srv, _ := fakeAzureDevOps(t)
	a := newAdapter(t, srv)
	ctx := context.Background()
	for login, want := range map[string]codehost.Role{
		"pca@acme.example":      codehost.RoleOwner,
		"lots@acme.example":     codehost.RoleNone, // a project's admins: admin of its repositories only
		"padmin@acme.example":   codehost.RoleNone,
		"manager@acme.example":  codehost.RoleNone,
		"dev@acme.example":      codehost.RoleNone,
		"fakepca@acme.example":  codehost.RoleNone,
		"oldpca@acme.example":   codehost.RoleNone,
		"inactive@acme.example": codehost.RoleNone,
		"nobody@acme.example":   codehost.RoleNone,
	} {
		if got, err := a.OwnerRole(ctx, orgID, login); err != nil || got != want {
			t.Errorf("OwnerRole(acme, %q) = %q, %v; want %q", login, got, err, want)
		}
	}
	if got, err := a.OwnerRole(ctx, strings.ToUpper(orgID), "pca@acme.example"); err != nil || got != codehost.RoleOwner {
		t.Errorf("OwnerRole with the ID in capitals = %q, %v; want owner", got, err)
	}
	for _, id := range []string{projectID, "99999999-9999-9999-9999-999999999999", "acme", ""} {
		if got, err := a.OwnerRole(ctx, id, "pca@acme.example"); err != nil || got != codehost.RoleNone {
			t.Errorf("OwnerRole(%q, pca) = %q, %v; want none", id, got, err)
		}
	}
}

func TestRepo(t *testing.T) {
	t.Parallel()
	srv, _ := fakeAzureDevOps(t)
	a := newAdapter(t, srv)
	ctx := context.Background()
	r, err := a.Repo(ctx, "acme/Web App/api")
	if err != nil {
		t.Fatal(err)
	}
	want := codehost.Repo{ID: repoID, OwnerID: orgID, Path: "acme/Web App/api", DefaultBranch: "main",
		Visibility: codehost.Private, WebURL: srv.URL + "/acme/Web%20App/_git/api"}
	if r != want {
		t.Errorf("Repo = %+v\nwant %+v", r, want)
	}
	r, err = a.Repo(ctx, "ACME/Site/site")
	if err != nil {
		t.Fatal(err)
	}
	if r.ID != siteID || r.Path != "acme/Site/site" || r.DefaultBranch != "trunk" ||
		r.Visibility != codehost.Public || r.WebURL != srv.URL+"/acme/Site/_git/site" {
		t.Errorf("Repo(Site/site) = %+v; want a visibility it doesn't know read as public, a link only to the organization", r)
	}
}

func TestRepoItCantReadFailsClosed(t *testing.T) {
	t.Parallel()
	srv, n := fakeAzureDevOps(t)
	a := newAdapter(t, srv)
	ctx := context.Background()
	for _, p := range []string{"acme/Web App/missing", "acme/Web App/hidden", "acme/Web App/old"} {
		if _, err := a.Repo(ctx, p); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("Repo(%q) = %v; want ErrNotFound", p, err)
		}
	}
	before := n.hits.Load()
	for _, p := range []string{"", "acme", "acme/Web App", "other/Web App/api", "acme//api", "acme/../api",
		"/acme/Web App/api", "acme/Web App/api/", "acme/Web App/api/more", "acme/Web\\App/api", "acme/Web\nApp/api"} {
		if _, err := a.Repo(ctx, p); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("Repo(%q) = %v; want ErrNotFound", p, err)
		}
	}
	if n.hits.Load() != before {
		t.Errorf("a path that isn't one was sent to Azure DevOps")
	}
	_, err := a.Repo(ctx, "acme/Web App/broken")
	if err == nil || errors.Is(err, codehost.ErrNotFound) || strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "boom") {
		t.Errorf("Repo on a server error = %v; want an error without the token or the answer", err)
	}
}

func TestOwner(t *testing.T) {
	t.Parallel()
	srv, n := fakeAzureDevOps(t)
	a := newAdapter(t, srv)
	ctx := context.Background()
	for _, p := range []string{"acme", "Acme"} {
		if o, err := a.Owner(ctx, p); err != nil || o != (codehost.Owner{ID: orgID, Path: "acme", Kind: codehost.OwnerGroup}) {
			t.Errorf("Owner(%q) = %+v, %v", p, o, err)
		}
	}
	if n.hits.Load() != 1 {
		t.Errorf("the organization's ID was read %d times; it never changes, so once", n.hits.Load())
	}
	for _, p := range []string{"other", "acme/Web App", "", ".."} { // a project is no owner
		if _, err := a.Owner(ctx, p); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("Owner(%q) = %v; want ErrNotFound", p, err)
		}
	}
}

func TestNewChecksItsConfig(t *testing.T) {
	t.Parallel()
	tok := func(context.Context) (string, error) { return token, nil }
	for name, c := range map[string]Config{
		"http":          {BaseURL: "http://dev.azure.example/acme", Token: tok},
		"empty":         {BaseURL: "", Token: tok},
		"no host":       {BaseURL: "https:///acme", Token: tok},
		"no org":        {BaseURL: "https://dev.azure.example/", Token: tok},
		"query":         {BaseURL: "https://dev.azure.example/acme?x=1", Token: tok},
		"dot":           {BaseURL: "https://dev.azure.example/acme/..", Token: tok},
		"userinfo":      {BaseURL: "https://me:" + token + "@dev.azure.example/acme", Token: tok},
		"identity http": {BaseURL: "https://dev.azure.example/acme", IdentityURL: "http://vssps.example/acme", Token: tok},
		"no token":      {BaseURL: "https://dev.azure.example/acme"},
	} {
		_, err := New(c)
		if err == nil {
			t.Errorf("%s: no error", name)
		} else if strings.Contains(err.Error(), token) {
			t.Errorf("%s: the error holds the token: %q", name, err)
		}
	}
	a, err := New(Config{ID: "ado", BaseURL: "https://devops.example/tfs/DefaultCollection/", Token: tok})
	if err != nil {
		t.Fatal(err)
	}
	if a.org != "DefaultCollection" || a.identity != a.base {
		t.Errorf("a server's collection: org %q, identities at %q", a.org, a.identity)
	}
	if in := a.Info(); in.BaseURL != "https://devops.example/tfs/DefaultCollection" || in.Kind != Name || in.ID != "ado" || in.Nouns.ChangeRef(7) != "!7" {
		t.Errorf("Info = %+v", in)
	}
}

func TestDescribesItselfAndClaimsOnlyWhatIsBuilt(t *testing.T) {
	t.Parallel()
	a, err := New(Config{BaseURL: "https://dev.azure.example/acme", Token: func(context.Context) (string, error) { return token, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Spec().Check(); err != nil {
		t.Fatalf("Spec: %v", err)
	}
	if a.Name() != a.Spec().Name || a.Spec().Area != "code_host" || a.Spec().Docs != "docs/hosts/azuredevops.md" {
		t.Errorf("Name %q, Spec %+v", a.Name(), a.Spec())
	}
	if want := (codehost.Caps{codehost.CapMerge: true, codehost.CapCheck: true, codehost.CapWebhooks: true}); fmt.Sprint(a.Caps()) != fmt.Sprint(want) {
		t.Errorf("Caps = %v; want %v: nothing before it is built", a.Caps(), want)
	}
}
