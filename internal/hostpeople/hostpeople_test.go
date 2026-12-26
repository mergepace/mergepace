package hostpeople

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var (
	acme = Account{Host: "main.example", OwnerID: "50", Login: "acme"}
	beta = Account{Host: "forge.example", OwnerID: "50", Login: "forge.example:beta"}
)

// fakeHost is acme with two repositories and beta with one, on another host
// where the same number is someone else.
type fakeHost struct {
	repos   map[string][]string // by login
	owners  map[string][]Access
	writers map[string][]Access
	unread  bool
	err     error
	asked   atomic.Int32
}

func newHost() *fakeHost {
	return &fakeHost{
		repos:  map[string][]string{"acme": {"acme/app", "acme/web"}, beta.Login: {"forge.example:beta/api"}},
		owners: map[string][]Access{"acme": {{ID: "1", Login: "ana"}}, beta.Login: {{ID: "9", Login: "zoe"}}},
		writers: map[string][]Access{
			"acme/app":               {{ID: "1", Login: "ana", Admin: true}, {ID: "2", Login: "sam", Admin: true}, {ID: "3", Login: "lee"}},
			"acme/web":               {{ID: "1", Login: "ana", Admin: true}, {ID: "2", Login: "sam"}},
			"forge.example:beta/api": {{ID: "1", Login: "someone-else"}},
		}}
}

func (h *fakeHost) Repos(_ context.Context, a Account) ([]string, error) {
	return h.repos[a.Login], nil
}
func (h *fakeHost) Owners(_ context.Context, a Account, _ string) ([]Access, error) {
	if h.unread {
		return nil, ErrOwnersUnread
	}
	return h.owners[a.Login], nil
}
func (h *fakeHost) Writers(_ context.Context, repo string) ([]Access, error) {
	h.asked.Add(1)
	if h.err != nil && repo == "acme/web" {
		return nil, h.err
	}
	return h.writers[repo], nil
}

func lines(l List) string {
	var out []string
	for _, p := range l.People {
		out = append(out, p.Login+": "+p.Line("Host"))
	}
	return strings.Join(out, "\n")
}

// One row for each person on each host, the owners first, with where their
// access comes from.
func TestRead(t *testing.T) {
	t.Parallel()
	h := newHost()
	l, err := Read(t.Context(), h, []Account{acme, beta})
	if err != nil {
		t.Fatal(err)
	}
	want := `ana: owner of acme on Host
zoe: owner of forge.example:beta on Host
sam: can write to 2 repositories on Host, admin of 1
lee: can write to 1 repository on Host
someone-else: can write to 1 repository on Host`
	if got := lines(l); got != want || l.Repos != 3 || l.Of != 3 {
		t.Errorf("%d of %d repositories:\n%s\nwant\n%s", l.Repos, l.Of, got, want)
	}

	// A host that won't say who the owners are is named, not hidden.
	h.unread = true
	if l, err = Read(t.Context(), h, []Account{acme}); err != nil || strings.Join(l.Unread, ",") != "acme" || !strings.HasPrefix(lines(l), "ana: admin of 2 repositories") {
		t.Errorf("owners unread: %+v, %v", l, err)
	}
	// One repository that can't be read fails the read.
	h.err = errors.New("down")
	if _, err := Read(t.Context(), h, []Account{acme}); !errors.Is(err, h.err) {
		t.Errorf("a repository down: %v", err)
	}
}

// A read asks about at most MaxRepos repositories, and says of how many.
func TestReadAtMost(t *testing.T) {
	t.Parallel()
	h := newHost()
	h.repos["acme"] = nil
	for i := range MaxRepos + 5 {
		h.repos["acme"] = append(h.repos["acme"], fmt.Sprintf("acme/r%d", i))
	}
	l, err := Read(t.Context(), h, []Account{acme})
	if err != nil || l.Repos != MaxRepos || l.Of != MaxRepos+5 || int(h.asked.Load()) != MaxRepos {
		t.Errorf("read %d of %d, asked %d times, %v", l.Repos, l.Of, h.asked.Load(), err)
	}
}

type fakeStore struct {
	list    List
	claimed time.Time
}

func (s *fakeStore) HostPeople(context.Context, string) (List, error) { return s.list, nil }
func (s *fakeStore) ClaimHostPeople(_ context.Context, _ string, now, until time.Time) (bool, error) {
	if now.Before(s.claimed) {
		return false, nil
	}
	s.claimed = until
	return true, nil
}
func (s *fakeStore) SaveHostPeople(_ context.Context, _ string, l List, started time.Time) error {
	l.Read = started
	s.list = l
	return nil
}

// The page gets the saved list at once; it is read again behind it only when
// it was never read, was marked, or is old, and by one reader at a time.
func TestListerReadsBehind(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	st, h := &fakeStore{}, newHost()
	var behind []func()
	var failed error
	l := Lister{Store: st, Host: h, Now: func() time.Time { return now }, Behind: func(f func()) { behind = append(behind, f) }, Failed: func(err error) { failed = err }}
	visit := func(what string, people int, reading bool, reads int) {
		t.Helper()
		behind = nil
		list, again, err := l.Of(t.Context(), "w", []Account{acme})
		if err != nil || len(list.People) != people || again != reading || len(behind) != reads {
			t.Errorf("%s: %d people, reading %v, %d reads, %v; want %d, %v, %d", what, len(list.People), again, len(behind), err, people, reading, reads)
		}
	}
	visit("never read", 0, true, 1)
	first := behind[0]
	visit("being read", 0, true, 0)
	first()
	visit("just read", 3, false, 0)
	now = now.Add(ClaimFor)
	st.list.Stale = true
	visit("marked", 3, true, 1)
	h.err = errors.New("down")
	behind[0]()
	if failed == nil || len(st.list.People) != 3 {
		t.Errorf("a failed read: %v, %d people kept", failed, len(st.list.People))
	}
	h.err, st.list.Stale = nil, false
	now = now.Add(MaxAge)
	visit("old", 3, true, 1)

	// Read from no repository: asked again, not kept for a day.
	st.claimed, st.list = time.Time{}, List{Accounts: accountsOf([]Account{acme}), Read: now}
	visit("read from nothing", 0, true, 1)

	// Another account since: nobody of the old list shows.
	st.claimed = time.Time{}
	if list, again, err := l.Of(t.Context(), "w", []Account{beta}); err != nil || len(list.People) != 0 || !again {
		t.Errorf("other accounts: %d people, reading %v, %v", len(list.People), again, err)
	}
}
