package bitbucket

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
)

const (
	wsUUID   = "{11111111-1111-1111-1111-111111111111}"
	repoUUID = "{22222222-2222-2222-2222-222222222222}"
	alice    = "{aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa}"
	bob      = "{bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb}"
	carolID  = "557058:cccccccc-cccc-cccc-cccc-cccccccccccc"
	token    = "tok-secret-7f3c01a9"
)

// entry is one permission the fake lists.
type entry struct{ uuid, accountID, perm string }

// fake is Bitbucket Cloud as these tests play it: one workspace "acme"
// with one repository, its permission lists, and what it was asked.
type fake struct {
	mu        sync.Mutex
	repoPath  string // "acme/app"
	private   bool
	repoPerms []entry
	wsPerms   []entry
	// status answers a path (as decoded) with a status instead.
	status map[string]int
	// pageLen splits lists into pages of this many (0: one page).
	pageLen int
	calls   []string
	auth    []string
	queries []string
	// maxItems is the most items the adapter's client reads (0: its default).
	maxItems int
	// posts are the build statuses posted: method, path and body.
	posts []string
	// noPush: no pipeline is known for the head commit.
	noPush bool
	// extra answers a request first, under mu, when it returns true (a
	// test's own paths).
	extra func(w http.ResponseWriter, r *http.Request) bool
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.URL.Path)
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	f.queries = append(f.queries, r.URL.RawQuery)
	if st, ok := f.status[r.URL.Path]; ok {
		w.WriteHeader(st)
		fmt.Fprintf(w, `{"error":{"message":"no %s"}}`, r.Header.Get("Authorization"))
		return
	}
	ws, name, _ := strings.Cut(f.repoPath, "/")
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/2.0/repositories/" + f.repoPath:
		json.NewEncoder(w).Encode(map[string]any{
			"uuid": repoUUID, "full_name": f.repoPath, "is_private": f.private,
			"workspace": map[string]any{"uuid": wsUUID, "slug": ws}, "mainbranch": map[string]any{"name": "main"},
			"slug": name,
		})
	case "/2.0/workspaces/" + ws:
		json.NewEncoder(w).Encode(map[string]any{"uuid": wsUUID, "slug": ws})
	case "/2.0/workspaces/" + wsUUID + "/permissions/repositories/" + repoUUID:
		f.list(w, r, f.repoPerms)
	case "/2.0/workspaces/" + wsUUID + "/permissions":
		f.list(w, r, f.wsPerms)
	case "/2.0/repositories/" + wsUUID + "/" + repoUUID + "/commit/" + full7 + "/statuses/build":
		b, _ := io.ReadAll(r.Body)
		f.posts = append(f.posts, r.Method+" "+r.URL.Path+" "+string(b))
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"key":"mergepace"}`))
	default:
		if f.extra != nil && f.extra(w, r) {
			return
		}
		if !f.reads(w, r) {
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

// list answers a permissions list, ignoring the filter (the adapter must
// check each entry itself), in pages of pageLen.
func (f *fake) list(w http.ResponseWriter, r *http.Request, all []entry) {
	var vals []map[string]any
	for _, e := range all {
		vals = append(vals, map[string]any{"permission": e.perm, "user": map[string]any{"uuid": e.uuid, "account_id": e.accountID}})
	}
	f.page(w, r, vals)
}

// page answers one page of vals, in pages of pageLen, with the address of
// the next.
func (f *fake) page(w http.ResponseWriter, r *http.Request, all []map[string]any) {
	start := 0
	fmt.Sscan(r.URL.Query().Get("page"), &start)
	end := len(all)
	next := ""
	if f.pageLen > 0 && start+f.pageLen < end {
		end = start + f.pageLen
		q := r.URL.Query()
		q.Set("page", fmt.Sprint(end))
		next = "https://" + r.Host + r.URL.EscapedPath() + "?" + q.Encode()
	}
	out := map[string]any{"values": all[start:end]}
	if next != "" {
		out["next"] = next
	}
	json.NewEncoder(w).Encode(out)
}

func (f *fake) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// syncBuffer is a log buffer safe for concurrent writes.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// setup starts f and an Adapter pointed at it, and returns the log the
// adapter's client writes.
func setup(t *testing.T, f *fake) (*Adapter, *syncBuffer) {
	t.Helper()
	if f.repoPath == "" {
		f.repoPath = "acme/app"
	}
	ts := httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(ts.Close)
	pool := x509.NewCertPool()
	pool.AddCert(ts.Certificate())
	logs := &syncBuffer{}
	c := &integration.Client{
		Name: Name, Title: "Bitbucket", Retries: -1, MaxItems: f.maxItems,
		Log: slog.New(slog.NewTextHandler(logs, nil)),
		HTTP: &safehttp.Client{TLS: &tls.Config{RootCAs: pool},
			AllowAddr: func(a netip.Addr) bool { return a.IsLoopback() }},
	}
	a := New(Config{ID: "bb", API: ts.URL + "/2.0/", Client: c,
		Token: func(context.Context) (string, error) { return token, nil }})
	return a, logs
}

// noSecret fails when the token shows in an error or the log.
func noSecret(t *testing.T, logs *syncBuffer, err error) {
	t.Helper()
	seen := logs.String()
	if err != nil {
		seen += err.Error()
	}
	if strings.Contains(seen, token) {
		t.Errorf("the token shows in an error or the log: %q", seen)
	}
}

func TestConformance(t *testing.T) {
	t.Parallel()
	integrationtest.Run(t, Spec(), func(t *testing.T, f *integrationtest.Fake) integrationtest.Call {
		f.Answer = func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"uuid":%q,"slug":"acme"}`, wsUUID)
		}
		a := New(Config{ID: "bb", API: f.URL + "/2.0", Client: f.Client,
			Token: func(context.Context) (string, error) { return f.Secret, nil }})
		return func(ctx context.Context) (string, error) {
			o, err := a.Owner(ctx, "acme")
			return o.Path, err
		}
	})
}

func TestDescribesItself(t *testing.T) {
	t.Parallel()
	a := New(Config{ID: "bb"})
	if err := a.Spec().Check(); err != nil {
		t.Fatal(err)
	}
	if a.Name() != a.Spec().Name || a.Spec().Area != integration.AreaCodeHost {
		t.Errorf("Name %q, Spec %+v", a.Name(), a.Spec())
	}
	in := a.Info()
	if in.BaseURL != DefaultWeb || in.Kind != Name || in.Nouns.ChangeRef(4) != "#4" {
		t.Errorf("Info = %+v", in)
	}
	if a.api != DefaultAPI || !a.client.HTTP.ConfiguredHost {
		t.Errorf("default client: api %q, configured host %v", a.api, a.client.HTTP.ConfiguredHost)
	}
	if a.Caps().Has(codehost.CapMerge) {
		t.Error("claims merge before it can merge")
	}
	if !a.Caps().Has(codehost.CapWebhooks) {
		t.Error("Caps lacks CapWebhooks")
	}
	// Adding a webhook needs the token's webhooks permission: its help names it.
	var help string
	for _, s := range a.Spec().Secrets {
		if s.Key == "token" {
			help = s.Help
		}
	}
	if !strings.Contains(help, "Webhooks: Read and write") {
		t.Errorf("the access token's help doesn't name the webhooks permission: %q", help)
	}
}

func TestRepo(t *testing.T) {
	t.Parallel()
	f := &fake{private: true}
	a, logs := setup(t, f)
	ctx := context.Background()
	r, err := a.Repo(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	want := codehost.Repo{ID: repoUUID, OwnerID: wsUUID, Path: "acme/app", DefaultBranch: "main",
		Visibility: codehost.Private, WebURL: DefaultWeb + "/acme/app"}
	if r != want {
		t.Errorf("Repo = %+v, want %+v", r, want)
	}
	if f.auth[0] != "Bearer "+token {
		t.Errorf("Authorization = %q", f.auth[0])
	}

	// A rename keeps the IDs.
	f.mu.Lock()
	f.repoPath, f.private = "acme/app-renamed", false
	f.mu.Unlock()
	r2, err := a.Repo(ctx, "acme/app-renamed")
	if err != nil || r2.ID != r.ID || r2.OwnerID != r.OwnerID || r2.Visibility != codehost.Public {
		t.Errorf("after a rename: %+v, %v", r2, err)
	}

	// Missing, unreadable, or a path that isn't one: ErrNotFound.
	f.mu.Lock()
	f.status = map[string]int{"/2.0/repositories/acme/secret": http.StatusForbidden}
	f.mu.Unlock()
	for _, p := range []string{"acme/nope", "acme/secret"} {
		_, err := a.Repo(ctx, p)
		if !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("Repo(%q) = %v, want ErrNotFound", p, err)
		}
		noSecret(t, logs, err)
	}
	n := f.callCount()
	for _, p := range []string{"", "acme", "acme/app/x", "../app", "acme/..", "acme/.git", "acme/a%2Fb"} {
		if _, err := a.Repo(ctx, p); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("Repo(%q) = %v, want ErrNotFound", p, err)
		}
	}
	if f.callCount() != n {
		t.Errorf("a path that isn't one was sent to Bitbucket")
	}
}

func TestOwner(t *testing.T) {
	t.Parallel()
	a, _ := setup(t, &fake{})
	o, err := a.Owner(context.Background(), "acme")
	if err != nil || o != (codehost.Owner{ID: wsUUID, Path: "acme", Kind: codehost.OwnerGroup}) {
		t.Errorf("Owner = %+v, %v", o, err)
	}
	for _, p := range []string{"nope", "", "a/b", ".."} {
		if _, err := a.Owner(context.Background(), p); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("Owner(%q) = %v, want ErrNotFound", p, err)
		}
	}
}

func TestRole(t *testing.T) {
	t.Parallel()
	ws := "/2.0/workspaces/" + wsUUID + "/permissions"
	repo := ws + "/repositories/" + repoUUID
	for _, tc := range []struct {
		name     string
		repo, ws []entry
		status   map[string]int
		login    string
		pageLen  int
		want     codehost.Role
		wantErr  bool
	}{
		{name: "read is viewer", repo: []entry{{uuid: alice, perm: "read"}}, login: alice, want: codehost.RoleViewer},
		{name: "write is member", repo: []entry{{uuid: alice, perm: "write"}}, login: alice, want: codehost.RoleMember},
		{name: "admin is admin", repo: []entry{{uuid: alice, perm: "admin"}}, ws: []entry{{uuid: alice, perm: "member"}}, login: alice, want: codehost.RoleAdmin},
		{name: "admin, not in the workspace list", repo: []entry{{uuid: alice, perm: "admin"}}, login: alice, want: codehost.RoleAdmin},
		{name: "workspace owner is owner", repo: []entry{{uuid: alice, perm: "admin"}}, ws: []entry{{uuid: alice, perm: "owner"}}, login: alice, want: codehost.RoleOwner},
		{name: "workspace admin is owner", repo: []entry{{uuid: alice, perm: "admin"}}, ws: []entry{{uuid: alice, perm: "admin"}}, login: alice, want: codehost.RoleOwner},
		{name: "workspace owner needs repository admin", repo: []entry{{uuid: alice, perm: "write"}}, ws: []entry{{uuid: alice, perm: "owner"}}, login: alice, want: codehost.RoleMember},
		{name: "by account ID", repo: []entry{{accountID: carolID, perm: "write"}}, login: carolID, want: codehost.RoleMember},
		{name: "an unknown level", repo: []entry{{uuid: alice, perm: "triage"}}, login: alice, want: codehost.RoleNone},
		{name: "an empty level", repo: []entry{{uuid: alice, perm: ""}}, login: alice, want: codehost.RoleNone},
		{name: "an unknown workspace level", repo: []entry{{uuid: alice, perm: "admin"}}, ws: []entry{{uuid: alice, perm: "superuser"}}, login: alice, want: codehost.RoleNone},
		{name: "not listed", repo: []entry{{uuid: bob, perm: "admin"}}, login: alice, want: codehost.RoleNone},
		{name: "someone else's entry never counts", repo: []entry{{uuid: bob, perm: "admin"}, {uuid: alice, perm: "read"}}, login: alice, want: codehost.RoleViewer},
		{name: "the lowest of several", repo: []entry{{uuid: alice, perm: "admin"}, {uuid: alice, perm: "read"}}, login: alice, want: codehost.RoleViewer},
		{name: "an unknown one among several", repo: []entry{{uuid: alice, perm: "write"}, {uuid: alice, perm: "boss"}}, login: alice, want: codehost.RoleNone},
		{name: "over pages", repo: []entry{{uuid: bob, perm: "read"}, {uuid: bob, perm: "read"}, {uuid: alice, perm: "write"}}, pageLen: 1, login: alice, want: codehost.RoleMember},
		{name: "a nickname names no one", repo: []entry{{uuid: alice, perm: "admin"}}, login: "alice", want: codehost.RoleNone},
		{name: "a filter that breaks out", repo: []entry{{uuid: alice, perm: "admin"}}, login: alice + `" OR "x"="x`, want: codehost.RoleNone},
		{name: "the repository's list can't be read", status: map[string]int{repo: http.StatusForbidden}, login: alice, want: codehost.RoleNone, wantErr: true},
		{name: "the repository's list fails", status: map[string]int{repo: http.StatusInternalServerError}, login: alice, want: codehost.RoleNone, wantErr: true},
		{name: "the workspace's list can't be read", repo: []entry{{uuid: alice, perm: "admin"}}, status: map[string]int{ws: http.StatusForbidden}, login: alice, want: codehost.RoleNone, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fake{repoPerms: tc.repo, wsPerms: tc.ws, status: tc.status, pageLen: tc.pageLen}
			a, logs := setup(t, f)
			ctx := context.Background()
			r, err := a.Repo(ctx, "acme/app")
			if err != nil {
				t.Fatal(err)
			}
			got, err := a.Role(ctx, r.ID, tc.login)
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Errorf("Role = %q, %v; want %q (error %v)", got, err, tc.want, tc.wantErr)
			}
			noSecret(t, logs, err)
		})
	}
}

func TestRoleUnreadRepository(t *testing.T) {
	t.Parallel()
	f := &fake{repoPerms: []entry{{uuid: alice, perm: "admin"}}}
	a, _ := setup(t, f)
	// Never read with Repo: its workspace isn't known.
	if got, err := a.Role(context.Background(), repoUUID, alice); got != codehost.RoleNone || err != nil {
		t.Errorf("Role = %q, %v; want none", got, err)
	}
	if got, _ := a.Role(context.Background(), "no-such-repo", alice); got != codehost.RoleNone {
		t.Errorf("Role = %q; want none", got)
	}
	if f.callCount() != 0 {
		t.Errorf("asked Bitbucket %d times about a repository it never read", f.callCount())
	}
}

func TestRoleLargeList(t *testing.T) {
	t.Parallel()
	// More entries than one read takes: the lowest could be left out.
	var many []entry
	for range integration.DefaultMaxItems + 1 {
		many = append(many, entry{uuid: alice, perm: "admin"})
	}
	a, _ := setup(t, &fake{repoPerms: many, pageLen: 100})
	r, err := a.Repo(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := a.Role(context.Background(), r.ID, alice); got != codehost.RoleNone || err == nil {
		t.Errorf("Role = %q, %v; want none with an error", got, err)
	}
}

func TestTokenNeverShown(t *testing.T) {
	t.Parallel()
	f := &fake{status: map[string]int{"/2.0/repositories/acme/app": http.StatusUnauthorized, "/2.0/workspaces/acme": http.StatusBadRequest}}
	a, logs := setup(t, f)
	_, err := a.Repo(context.Background(), "acme/app")
	if !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("a refused token: %v, want ErrNotFound", err)
	}
	noSecret(t, logs, err)
	_, err = a.Owner(context.Background(), "acme")
	if err == nil {
		t.Error("a 400 read as success")
	}
	noSecret(t, logs, err)

	// A token that can't be opened: no call, and its error isn't shown.
	b := New(Config{API: a.api, Client: a.client, Token: func(context.Context) (string, error) {
		return "", errors.New("sealed " + token + " won't open")
	}})
	n := f.callCount()
	_, err = b.Repo(context.Background(), "acme/app")
	if err == nil || f.callCount() != n {
		t.Errorf("a token that won't open: %v after %d calls", err, f.callCount()-n)
	}
	noSecret(t, logs, err)
}

// Bitbucket's merge can't be told which commit to merge, so Merge fails
// closed: even for the pull request's head it sends nothing and claims
// nothing (#4774).
func TestMergeSendsNothing(t *testing.T) {
	t.Parallel()
	f := &fake{}
	a, _ := setup(t, f)
	for _, sha := range []string{full7, strings.Repeat("0", 40)} {
		if err := a.Merge(context.Background(), repoUUID, 7, sha); !errors.Is(err, codehost.ErrUnsupported) {
			t.Errorf("Merge(%s) = %v: want codehost.ErrUnsupported", sha, err)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) != 0 {
		t.Errorf("Merge called Bitbucket: %v", f.calls)
	}
	if a.Caps().Has(codehost.CapMerge) {
		t.Error("claims CapMerge though Bitbucket can't merge an exact commit")
	}
}
