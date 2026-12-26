package web

import (
	"context"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/store"
)

// movedPeople is the People store with what moving project roles changed
// in acme's workspace (store.DB.RolesMovedNotice): shown once to each
// account that asks.
type movedPeople struct {
	PeopleStore
	mu   sync.Mutex
	seen map[int64]bool
	keys []string
}

func (m *movedPeople) RolesMovedNotice(_ context.Context, key string, account int64, _ time.Time) (store.RolesMoved, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.keys = append(m.keys, key)
	if m.seen[account] {
		return store.RolesMoved{}, false, nil
	}
	m.seen[account] = true
	return store.RolesMoved{SeesMore: 3, Capped: 1}, true, nil
}

// After roles given on projects moved to the workspace (#808), an Owner
// sees once on People who now sees more and whose role was capped, with
// a link to the list; the next visit doesn't show it, and an Admin never
// sees it.
func TestPeopleRolesMovedNotice(t *testing.T) {
	t.Parallel()
	moved := &movedPeople{seen: map[int64]bool{}}
	ps := newPeopleSite(t, func(s *Server) {
		moved.PeopleStore = s.People
		s.People = moved
	})
	const text = "3 people now see every project here; 1 project Admin or Owner now has a lower role. Roles given on a project are now roles on the workspace, at most Member."
	if c, b := ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"grant"}, "login": {"ana"}, "role": {"admin"}}); c != 200 {
		t.Fatalf("grant: %d %s", c, b)
	}
	moved.mu.Lock()
	moved.seen, moved.keys = map[int64]bool{}, nil // the grant's answer showed it: start again
	moved.mu.Unlock()

	_, body := ps.page("ana", "GET", "/w/acme/people", nil)
	mustNot(t, "an Admin", body, "now see every project here")

	_, body = ps.page("owner", "GET", "/w/acme/people", nil)
	mustHave(t, "the owner, first", body, text, `href="#people-title"`, "Check People")
	_, body = ps.page("owner", "GET", "/w/acme/people", nil)
	mustNot(t, "the owner, again", body, "now see every project here")

	moved.mu.Lock()
	defer moved.mu.Unlock()
	for _, k := range moved.keys {
		if k != "github.com:50" {
			t.Errorf("asked for the notice of %q, want acme's key github.com:50", k)
		}
	}
	if len(moved.keys) != 2 {
		t.Errorf("asked %d times, want 2 (the owner's two visits; an Admin isn't asked)", len(moved.keys))
	}
}

// The notice's words, for each count.
func TestRolesMovedText(t *testing.T) {
	t.Parallel()
	const why = " Roles given on a project are now roles on the workspace, at most Member."
	for _, c := range []struct {
		m    store.RolesMoved
		want string
	}{
		{store.RolesMoved{}, ""},
		{store.RolesMoved{SeesMore: 1}, "1 person now sees every project here." + why},
		{store.RolesMoved{Capped: 2}, "2 project Admins or Owners now have a lower role." + why},
		{store.RolesMoved{SeesMore: 3, Capped: 1}, "3 people now see every project here; 1 project Admin or Owner now has a lower role." + why},
	} {
		if got := rolesMovedText(c.m); got != c.want {
			t.Errorf("%+v: %q, want %q", c.m, got, c.want)
		}
	}
}
