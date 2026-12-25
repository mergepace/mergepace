package hostsource

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// memberForge is forge where each token's person is a member of some.
type memberForge struct {
	*forge
	of   map[string][]string // token: repository IDs
	down bool
	n    int
}

func (f *memberForge) MemberRepos(ctx context.Context) ([]string, error) {
	f.n++
	if f.down {
		return nil, errors.New("no answer")
	}
	tok, err := f.token(ctx)
	return f.of[tok], err
}

// A person's list has the connected repositories they are a member of, asked
// with their own sign-in; others' and those nobody connected are never in it.
func TestMine(t *testing.T) {
	t.Parallel()
	s, f, _ := newForge(t)
	s.People = &people{in: map[string]string{"ana": "a", "ben": "b", "cleo": "c"}}
	far := &memberForge{forge: &forge{Fake: f.Fake, token: s.Token("far.example")}}
	here := &memberForge{forge: f, of: map[string][]string{"a": {"r-1", "r-9"}, "b": {"r-2", "r-1"}}}
	s.Hosts["forge.example"], s.Hosts["far.example"] = here, far
	clock := now
	s.Now = func() time.Time { return clock }
	ctx := context.Background()
	want := func(session string, names ...string) {
		t.Helper()
		if got, err := s.Mine(ctx, session); err != nil || !slices.Equal(got, names) {
			t.Errorf("%q has %q, %v; want %q", session, got, err, names)
		}
	}
	want("ana", "forge.example:acme/apps:web")
	want("ben", "forge.example:acme/apps:web", "forge.example:other/web")
	want("cleo")   // a member of none
	want("nobody") // not signed in with either host
	want("")
	n := here.n
	want("ana", "forge.example:acme/apps:web")
	if here.n != n {
		t.Error("asked again within five minutes")
	}

	// A host that can't answer leaves out its own only, and is asked again.
	clock = clock.Add(mineFor)
	far.down = true
	for range 2 {
		if got, err := s.Mine(ctx, "ana"); err == nil || !slices.Equal(got, []string{"forge.example:acme/apps:web"}) {
			t.Errorf("one host down: %q, %v", got, err)
		}
	}
	far.down, here.of["a"] = false, nil
	want("ana") // no longer a member
	s.Store = func() Store { return nil }
	if got, err := s.Mine(ctx, "ben"); err == nil || len(got) != 0 {
		t.Errorf("without the database: %q, %v", got, err)
	}
	s.People = nil
	want("ben")
}
