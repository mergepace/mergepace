package hostsource

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/integration/oauthclient"
)

// people is who is signed in with the host, by session.
type people struct {
	in  map[string]string // session: token
	err error
}

func (p *people) Token(_ context.Context, session, _ string) (string, error) {
	if p.err != nil {
		return "", p.err
	}
	if tok := p.in[session]; tok != "" {
		return tok, nil
	}
	return "", oauthclient.ErrSignInAgain
}

// codeForge is forge where the token "reads" reads code, "guest" only sees that
// the repository is there, and any other sees nothing.
type codeForge struct{ *forge }

func (f codeForge) Repo(ctx context.Context, path string) (codehost.Repo, error) {
	if tok, err := f.token(ctx); err != nil || tok != "reads" && tok != "guest" {
		return codehost.Repo{}, errors.Join(codehost.ErrNotFound, err)
	}
	return f.forge.Repo(ctx, path)
}

func (f codeForge) BranchHead(ctx context.Context, owner, name, branch string) (string, error) {
	if tok, err := f.token(ctx); err != nil || tok != "reads" {
		return "", errors.Join(codehost.ErrNotFound, err)
	}
	return f.forge.BranchHead(ctx, owner, name, branch)
}

func (f codeForge) MemberRepos(ctx context.Context) ([]string, error) {
	if tok, err := f.token(ctx); err != nil || tok != "reads" {
		return nil, err
	}
	return []string{"r-1"}, nil
}

// emptyForge is codeForge where no repository has a commit yet; with named, it
// still says what the default branch will be, as some hosts do.
type emptyForge struct {
	codeForge
	named, down bool
}

func (f emptyForge) Repo(ctx context.Context, path string) (codehost.Repo, error) {
	r, err := f.codeForge.Repo(ctx, path)
	if !f.named {
		r.DefaultBranch = ""
	}
	return r, err
}

func (f emptyForge) BranchHead(context.Context, string, string, string) (string, error) {
	return "", codehost.ErrNotFound
}

func (f emptyForge) MemberRepos(ctx context.Context) ([]string, error) {
	if f.down {
		return nil, errors.New("no answer")
	}
	return f.codeForge.MemberRepos(ctx)
}

// A repository with no commit yet opens for a member who could read its code,
// and for nobody else.
func TestCanSeeAnEmptyRepository(t *testing.T) {
	t.Parallel()
	for _, named := range []bool{false, true} {
		s, f, _ := newForge(t)
		f.AddRepo("r-1", "acme/apps/web")
		s.People = &people{in: map[string]string{"ana": "reads", "guest": "guest", "stranger": "x"}}
		s.Hosts["forge.example"] = emptyForge{codeForge: codeForge{f}, named: named}
		r := s.Of("forge.example:acme/apps:web")
		for session, want := range map[string]bool{"ana": true, "guest": false, "stranger": false, "nobody": false} {
			if ok, err := r.CanSee(context.Background(), session); ok != want || err != nil {
				t.Errorf("branch named %v: %s opens it: %v, %v; want %v", named, session, ok, err, want)
			}
		}
		s.Hosts["forge.example"] = emptyForge{codeForge: codeForge{f}, named: named, down: true}
		s.People = &people{in: map[string]string{"new": "reads"}}
		if ok, err := r.CanSee(context.Background(), "new"); ok || err == nil {
			t.Errorf("no answer about members: %v, %v", ok, err)
		}
	}
}

func TestCanSee(t *testing.T) {
	t.Parallel()
	const web = "forge.example:acme/apps:web"
	for name, c := range map[string]struct {
		repo, session string
		want          bool
		setup         func(*Sources, *forge, *kept, *people)
		fails         bool
	}{
		"reads its code":                {repo: web, session: "ana", want: true},
		"only sees that it is there":    {repo: web, session: "guest"},
		"can't see it":                  {repo: web, session: "stranger"},
		"isn't signed in with the host": {repo: web, session: "nobody"},
		"has no session":                {repo: web},
		"a repository nobody connected": {repo: "forge.example:acme/other", session: "ana"},
		"a host that isn't listed":      {repo: "gone.example:acme/web", session: "ana"},
		"no way to know people":         {repo: web, session: "ana", setup: func(s *Sources, _ *forge, _ *kept, _ *people) { s.People = nil }},
		"another repository took its path": {repo: web, session: "ana", setup: func(_ *Sources, f *forge, _ *kept, _ *people) {
			f.Rename("r-1", "acme/moved")
			f.AddRepo("r-3", "acme/apps/web")
		}},
		"the person's sign-in can't be read": {repo: web, session: "ana", fails: true, setup: func(_ *Sources, _ *forge, _ *kept, p *people) { p.err = errors.New("away") }},
		"no database":                        {repo: web, session: "ana", fails: true, setup: func(s *Sources, _ *forge, _ *kept, _ *people) { s.Store = func() Store { return nil } }},
	} {
		s, f, k := newForge(t)
		p := &people{in: map[string]string{"ana": "reads", "guest": "guest", "stranger": "other"}}
		s.People, s.Hosts["forge.example"] = p, codeForge{f}
		if c.setup != nil {
			c.setup(s, f, k, p)
		}
		got, err := s.Of(c.repo).CanSee(context.Background(), c.session)
		if got != c.want || (err != nil) != c.fails {
			t.Errorf("%s: %v, %v; want %v", name, got, err, c.want)
		}
	}
}

// An answer is kept for its own session, five minutes, while the group is
// connected; someone who isn't signed in with the host is asked about again.
func TestCanSeeIsKept(t *testing.T) {
	t.Parallel()
	s, f, k := newForge(t)
	at := now
	s.Now = func() time.Time { return at }
	p := &people{in: map[string]string{"ana": "reads", "ben": "other"}}
	s.People, s.Hosts["forge.example"] = p, codeForge{f}
	see := func(when, session string, want bool) {
		t.Helper()
		if got, err := s.Of("forge.example:acme/apps:web").CanSee(context.Background(), session); err != nil || got != want {
			t.Errorf("%s: %s can see it: %v, %v; want %v", when, session, got, err, want)
		}
	}
	see("first", "ana", true)
	see("first", "ben", false)
	p.in = map[string]string{"cat": "reads"}
	see("four minutes later", "ana", true)
	see("four minutes later", "ben", false)
	see("before she signs in", "dee", false)
	p.in["dee"] = "reads"
	see("once she did", "dee", true)
	at = at.Add(seenFor)
	see("five minutes later", "ana", false)
	see("five minutes later", "dee", true)
	delete(k.repos, "forge.example:acme/apps/web")
	at = at.Add(keptFor)
	see("disconnected", "dee", false)
}

// roleForge is forge where each account ID has a role.
type roleForge struct {
	*forge
	roles map[string]codehost.Role
}

func (f roleForge) AccountRole(ctx context.Context, repo, account string) (codehost.Role, error) {
	if account == "broken" {
		return codehost.RoleNone, errors.New("no answer")
	}
	if tok, err := f.token(ctx); err != nil || repo != "r-1" || !strings.HasPrefix(tok, "token of 5 ") {
		return codehost.RoleNone, errors.New("asked with another group's connection")
	}
	return f.roles[account], nil
}

// What a person may do is the role of the sign-in there that they linked, never
// of the account there that has their number on the main host.
func TestRole(t *testing.T) {
	t.Parallel()
	const web = "forge.example:acme/apps:web"
	for name, c := range map[string]struct {
		repo  string
		user  int64
		want  codehost.Role
		setup func(*Sources, *kept)
		fails bool
	}{
		"writes there":                  {repo: web, user: 1, want: codehost.RoleMember},
		"the higher of two":             {repo: web, user: 2, want: codehost.RoleAdmin},
		"linked, and no role":           {repo: web, user: 3, want: codehost.RoleNone},
		"linked nothing":                {repo: web, user: 77, want: codehost.RoleNone},
		"nobody":                        {repo: web, user: 0, want: codehost.RoleNone},
		"a repository nobody connected": {repo: "forge.example:acme/other", user: 1, want: codehost.RoleNone},
		"a host that isn't listed":      {repo: "gone.example:acme/web", user: 1, want: codehost.RoleNone},
		"no answer about one":           {repo: web, user: 4, want: codehost.RoleNone, fails: true},
		"the links can't be read":       {repo: web, user: 1, want: codehost.RoleNone, fails: true, setup: func(_ *Sources, k *kept) { k.away = true }},
		"the connection is lost":        {repo: web, user: 1, want: codehost.RoleNone, fails: true, setup: func(_ *Sources, k *kept) { k.lost = true }},
	} {
		s, f, k := newForge(t)
		k.linked = map[string][]string{"1 on forge.example": {"500"}, "2 on forge.example": {"500", "501"}, "3 on forge.example": {"502"}, "4 on forge.example": {"501", "broken"}}
		s.Hosts["forge.example"] = roleForge{f, map[string]codehost.Role{"500": codehost.RoleMember, "501": codehost.RoleAdmin, "77": codehost.RoleOwner, "1": codehost.RoleOwner}}
		if c.setup != nil {
			c.setup(s, k)
		}
		if got, err := s.Of(c.repo).Role(context.Background(), c.user); (err != nil) != c.fails || rank(got) != rank(c.want) {
			t.Errorf("%s: %q, %v; want %q", name, got, err, c.want)
		}
	}
}

// Whether someone is signed in with the host, and linked an account there, is
// the same for every repository name.
func TestSignInsThere(t *testing.T) {
	t.Parallel()
	s, _, k := newForge(t)
	who := &people{in: map[string]string{"ana": "reads"}}
	s.People = who
	k.linked = map[string][]string{"1 on forge.example": {"500"}, "2 on far.example": {"500"}}
	ctx := context.Background()
	for _, repo := range []string{"forge.example:acme/apps:web", "forge.example:acme/nobody-connected"} {
		r := s.Of(repo)
		for session, want := range map[string]bool{"ana": true, "ben": false, "": false} {
			if in, err := r.SignedIn(ctx, session); in != want || err != nil {
				t.Errorf("%s: %q is signed in: %v, %v", repo, session, in, err)
			}
		}
		for user, want := range map[int64]bool{1: true, 2: false, 0: false} {
			if linked, err := r.Linked(ctx, user); linked != want || err != nil {
				t.Errorf("%s: user %d linked one: %v, %v", repo, user, linked, err)
			}
		}
	}
	r := s.Of("forge.example:acme/apps:web")
	who.err, k.away = errors.New("away"), true
	if in, err := r.SignedIn(ctx, "ana"); in || err == nil {
		t.Errorf("no answer: signed in %v, %v", in, err)
	}
	if linked, err := r.Linked(ctx, 1); linked || err == nil {
		t.Errorf("no answer: linked %v, %v", linked, err)
	}
}
