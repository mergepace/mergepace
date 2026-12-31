package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
	"github.com/mergepace/mergepace/internal/hostconnect"
	"github.com/mergepace/mergepace/internal/hosttoken"
	"github.com/mergepace/mergepace/internal/integration/oauthclient"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

// otherHost is gitlab.com in memory: the group's connection and ana read
// project 70, nobody else does.
type otherHost struct {
	*codehosttest.Fake
	token func(context.Context) (string, error)
}

func (h otherHost) reads(ctx context.Context) error {
	if tok, err := h.token(ctx); err != nil || tok != "the group's" && tok != "ana's" {
		return codehost.ErrNotFound
	}
	return nil
}

func (h otherHost) Repo(ctx context.Context, path string) (codehost.Repo, error) {
	if err := h.reads(ctx); err != nil {
		return codehost.Repo{}, err
	}
	return h.Fake.Repo(ctx, path)
}

func (h otherHost) MemberRepos(ctx context.Context) ([]string, error) {
	if h.reads(ctx) != nil {
		return nil, nil // a member of nothing
	}
	return h.Fake.MemberRepos(ctx)
}

func (h otherHost) DefaultBranch(context.Context, string, string) (string, error) { return "main", nil }

func (h otherHost) BranchHead(ctx context.Context, _, name, _ string) (string, error) {
	if name == "new" { // no commit yet
		return "", codehost.ErrNotFound
	}
	return strings.Repeat("a", 40), h.reads(ctx)
}

func (h otherHost) TreePaths(ctx context.Context, _, _, _ string) ([]string, bool, error) {
	return []string{"main.go"}, true, h.reads(ctx)
}

func (h otherHost) ReadFile(ctx context.Context, _, _, _, _ string) ([]byte, bool, error) {
	return nil, false, h.reads(ctx)
}

// signedIn is a browser signed in with GitHub as user id, and with gitlab.com
// as their account there when they have a token of it.
// With an account there and no token, that account is only linked.
func signedIn(t *testing.T, p *serverParts, id int64, login, there, token string) *http.Cookie {
	t.Helper()
	ctx, db, sealer, now := context.Background(), p.Persister.conn.Load(), p.App.Launch.Sealer, time.Now().UTC()
	sid := strings.Repeat(strconv.FormatInt(id%10, 10), 64)
	sum := sha256.Sum256([]byte(sid))
	hash := hex.EncodeToString(sum[:])
	account, err := db.SaveSignIn(ctx, auth.SavedSession{ID: hash, User: auth.User{ID: id, Login: login}, Token: sealer.Seal("sign-in:"+hash, "fake"),
		Created: now, Expires: now.Add(time.Hour), IdleUntil: now.Add(time.Hour),
		Identity: auth.Identity{Provider: auth.ProviderGitHub, Issuer: "https://github.com", Subject: strconv.FormatInt(id, 10), Display: login}}, 20)
	if err != nil {
		t.Fatal(err)
	}
	if there != "" {
		who := auth.Identity{Provider: "gitlab.com", Issuer: "https://gitlab.com", Subject: there, Display: login}
		if _, err := db.LinkIdentity(ctx, store.LinkRequest{Account: account, Now: now, Identity: who}); err != nil {
			t.Fatal(err)
		}
		if token == "" {
			return &http.Cookie{Name: "__Host-mp_session", Value: sid} // linked, and not signed in with it here
		}
		pair := sealer.Seal(hosttoken.SealID(hosttoken.ID(hash, "gitlab.com")), hosttoken.Encode(oauthclient.Token{Access: token}))
		if ok, err := db.AddHostSignIn(ctx, hash, account, who, access.SignIn{Provider: "gitlab.com", At: now}, pair); !ok || err != nil {
			t.Fatalf("signing in there: %v, %v", ok, err)
		}
	}
	return &http.Cookie{Name: "__Host-mp_session", Value: sid}
}

// The whole server, as it starts, shows a connected repository to those who can
// read it on its own host, and to nobody else. An event of it reads it again.
func TestAConnectedRepositoryOnTheWholeServer(t *testing.T) {
	t.Parallel()
	p := hostServer(t, freshDB(t))
	repos := p.App.MoreSignIns.Repos
	if repos == nil || repos.Hosts["gitlab.com"] == nil {
		t.Fatal("nothing reads gitlab.com's repositories")
	}
	fake := codehosttest.NewFake("77", "79")
	fake.AddRepo("70", "acme/web")
	fake.AddRepo("71", "acme/new")
	fake.AddChange("70", 5, strings.Repeat("b", 40), codehost.Files{Paths: []string{"main.go"}})
	repos.Hosts["gitlab.com"] = otherHost{fake, repos.Token("gitlab.com")}
	key := connectAcme(t, p)
	// Rules at organizations and projects are read, as on the hosted server: they
	// need to know whose each repository is.
	p.App.UseLevels(func(context.Context) bool { return true }, func() web.LevelsStore { return p.Persister.conn.Load() })

	get := func(path string, c *http.Cookie) (int, string) {
		r := httptest.NewRequest(http.MethodGet, "https://mergepace.example"+path, http.NoBody)
		if c != nil {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		p.Handler.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	ana := signedIn(t, p, 1, "ana", "79", "ana's")
	ben := signedIn(t, p, 2, "ben", "78", "ben's") // signed in there, and not a member
	cleo := signedIn(t, p, 77, "cleo", "", "")     // not signed in there; has the number here of a member there
	const page = "/r/gitlab.com:acme/web/today"
	// A page can come before the answer of the code host, and is read again.
	eventually(t, "Today of who can read it there", func() bool {
		code, body := get(page, ana)
		return code == http.StatusOK && strings.Contains(body, "gitlab.com:acme/web")
	})
	eventually(t, "its open change on its page", func() bool {
		code, body := get("/r/gitlab.com:acme/web/tasks", ana)
		return code == http.StatusOK && strings.Contains(body, "~5")
	})
	// It is in the list of who is a member there, and in nobody else's.
	eventually(t, "it is in ana's list", func() bool {
		_, body := get("/", ana)
		return strings.Contains(body, "gitlab.com:acme/web")
	})
	for name, c := range map[string]*http.Cookie{"not a member there": ben, "not signed in there": cleo} {
		for _, at := range []string{"/", "/settings", "/find?q=acme"} {
			if _, body := get(at, c); strings.Contains(body, "gitlab.com:acme") {
				t.Errorf("%s: %s names it", name, at)
			}
		}
	}
	refused := func(name, path string, c *http.Cookie) {
		t.Helper()
		eventually(t, name+" is refused", func() bool {
			code, body := get(path, c)
			if strings.Contains(body, "on the way to main") {
				t.Errorf("%s: gets the page", name)
			}
			return code == http.StatusNotFound
		})
	}
	eventually(t, "the page of one with no commit yet", func() bool {
		code, body := get("/r/gitlab.com:acme/new/today", ana)
		return code == http.StatusOK && !strings.Contains(body, "checking") && strings.Contains(body, "gitlab.com:acme/new")
	})
	for _, repo := range []string{"gitlab.com:acme/web", "gitlab.com:acme/new"} {
		if _, err := p.App.Router.Queue(t.Context(), repo); err != nil {
			t.Errorf("%s: its tasks can't be read: %v", repo, err)
		}
	}
	refused("someone who isn't a member of the empty one", "/r/gitlab.com:acme/new/today", ben)
	const other = "/r/gitlab.com:acme/other/today" // nobody connected it
	refused("someone who isn't a member there", page, ben)
	refused("someone not signed in there", page, cleo)
	refused("a repository nobody connected", other, ana)

	// The refusal says what to do, in the same words for one nobody connected.
	// Dan linked his account there, and signed in with GitHub again since.
	dan := signedIn(t, p, 4, "dan", "80", "")
	for _, path := range []string{page, other} {
		for name, c := range map[string]struct {
			who  *http.Cookie
			want string
		}{
			"dan":  {dan, `You aren&#39;t signed in with GitLab in this browser. <a href="/login/host/gitlab.com?next=` + url.QueryEscape(path)},
			"cleo": {cleo, `link your GitLab account first. <a href="/settings?open=signin"`},
			"ben":  {ben, "on GitLab, or its group isn&#39;t connected to Mergepace."},
		} {
			eventually(t, name+" is told what to do on "+path, func() bool {
				_, body := get(path, c.who)
				if strings.Contains(body, "on GitHub, or the Mergepace app") {
					t.Errorf("%s, %s: told about GitHub", name, path)
				}
				return strings.Contains(body, c.want)
			})
		}
	}

	// What a person may do there, by their number on GitHub.
	src := p.App.Router.SourceOf("gitlab.com:acme/web")
	role, ok := src.(interface {
		Role(context.Context, int64) (codehost.Role, error)
	})
	if !ok {
		t.Fatal("its reader knows nobody's role")
	}
	for user, want := range map[int64]codehost.Role{1: codehost.RoleMember, 2: codehost.RoleNone, 77: codehost.RoleNone} {
		if got, err := role.Role(t.Context(), user); err != nil || got != want {
			t.Errorf("user %d is %q there, %v; want %q", user, got, err, want)
		}
	}
	if p.App.Router.SourceOf("acme/web") != nil {
		t.Error("GitHub's acme/web is read from another host")
	}

	// A new change is seen once its event arrives.
	changes := func() int {
		list, err := src.OpenChanges(t.Context(), "", "")
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	if n := changes(); n != 1 {
		t.Errorf("%d open changes, want 1", n)
	}
	if code, text := hostEvent(p, string(hostconnect.HookSecret(key, "70"))); code != http.StatusNoContent {
		t.Errorf("an event: %d %s", code, text)
	}
	if p.App.MoreSignIns.Hooks.Arrived == nil {
		t.Error("an event wakes nothing")
	}
}
