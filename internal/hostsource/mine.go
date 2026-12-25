package hostsource

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/mergepace/mergepace/internal/hostconnect"
	"github.com/mergepace/mergepace/internal/integration/oauthclient"
)

const (
	mineFor  = 5 * time.Minute // how long a person's list is reused, as the main host's is
	mineMost = 2000            // people whose list is kept
)

// theirs is the connected repositories a person could read.
type theirs struct {
	names []string
	at    time.Time
}

// Mine lists, by name (hostconnect.RepoName) and sorted, the connected
// repositories whose code the person whose web session has this hash can read as
// a member, on every host they are signed in with there. Each host is asked with
// their own sign-in. One that can't answer is left out and named in the error,
// which comes with the others' repositories.
func (s *Sources) Mine(ctx context.Context, session string) ([]string, error) {
	if session == "" || s.People == nil {
		return nil, nil
	}
	now := s.now()
	if m, ok := s.mine.Get(session); ok && now.Sub(m.at) < mineFor {
		return slices.Clone(m.names), nil
	}
	var names []string
	var failed []error
	for host, h := range s.Hosts {
		paths, err := s.member(ctx, session, host, h)
		if err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", host, err))
			continue
		}
		for _, p := range paths {
			names = append(names, hostconnect.RepoName(host, p))
		}
	}
	slices.Sort(names)
	if len(failed) > 0 {
		return names, errors.Join(failed...) // not kept: asked again next time
	}
	s.mine.Put(session, theirs{names, now})
	return slices.Clone(names), nil
}

// member is the paths of host's connected repositories that session's person
// can read; none when they aren't signed in with it.
func (s *Sources) member(ctx context.Context, session, host string, h Reader) ([]string, error) {
	if _, err := s.People.Token(ctx, session, host); errors.Is(err, oauthclient.ErrSignInAgain) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	ids, err := h.MemberRepos(context.WithValue(ctx, personKey{}, session))
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	store := s.Store()
	if store == nil {
		return nil, errNoDatabase
	}
	return store.ConnectedPaths(ctx, host, ids)
}
