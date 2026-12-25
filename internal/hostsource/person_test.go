package hostsource

import (
	"context"
	"errors"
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
