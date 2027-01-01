package docconnect_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/scim"
	"github.com/mergepace/mergepace/internal/store"
)

// leaving answers SyncLeaving from a map of people to their code host
// accounts, and records each read.
type leaving struct {
	mu       sync.Mutex
	accounts map[string][]int64
	err      error
	asked    [][]string
}

func (l *leaving) SyncLeaving(_ context.Context, workspace string, people []string) (store.SyncLeaving, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.asked = append(l.asked, slices.Clone(people))
	var out store.SyncLeaving
	if l.err != nil || workspace != "w-1" {
		return out, l.err
	}
	for _, p := range people {
		out.Accounts = append(out.Accounts, l.accounts[p]...)
	}
	if len(out.Accounts) > 0 {
		out.Sources = []store.CodeAccount{{Key: ws, Login: "acme"}, {Key: "host.example:6", Login: "other"}}
	}
	return out, nil
}

// queue runs what Synced starts in the background only when the test says.
type queue struct {
	mu   sync.Mutex
	runs []func()
}

func (q *queue) Go(_ string, f func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.runs = append(q.runs, f)
}

// next runs the first waiting function; false when none waits.
func (q *queue) next() bool {
	q.mu.Lock()
	if len(q.runs) == 0 {
		q.mu.Unlock()
		return false
	}
	f := q.runs[0]
	q.runs = q.runs[1:]
	q.mu.Unlock()
	f()
	return true
}

type syncedSite struct {
	st     *fakeStore
	ls     *leftStore
	r      *roles
	people *leaving
	q      *queue
	logged *bytes.Buffer
	synced *docconnect.Synced
}

func newSyncedSite(r *roles, people *leaving) *syncedSite {
	s := &syncedSite{st: &fakeStore{}, r: r, people: people, q: &queue{}, logged: &bytes.Buffer{}}
	s.st.put(signedIn())
	s.ls = &leftStore{st: s.st}
	s.synced = &docconnect.Synced{Leaver: leaver(r, s.ls), Store: people, Conns: s.ls, Sources: sources.Default.All, Go: s.q.Go,
		Log: slog.New(slog.NewTextHandler(s.logged, nil))}
	return s
}

// A person company sync turned off stops, in the background, the
// connections they signed in for, in each code account of the workspace,
// asking the code host again; one whose role stays, one with no code host
// account known, and a check that can't be read stop nothing. The log
// names no person, email or group.
func TestSyncedLeft(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		r      *roles
		people *leaving
		left   bool
		log    string
	}{
		{name: "left", r: &roles{}, people: &leaving{accounts: map[string][]int64{"p-ana": {ana}}}, left: true, log: "stopped connections"},
		{name: "role stays", r: &roles{granted: map[int64]bool{ana: true}}, people: &leaving{accounts: map[string][]int64{"p-ana": {ana}}}},
		{name: "in a group with a role", r: &roles{groups: map[int64]store.GroupRole{ana: store.InRoleGroup}}, people: &leaving{accounts: map[string][]int64{"p-ana": {ana}}}},
		{name: "no code host account", r: &roles{}, people: &leaving{accounts: map[string][]int64{}}},
		{name: "another account", r: &roles{}, people: &leaving{accounts: map[string][]int64{"p-ana": {99}}}},
		{name: "roles can't be read", r: &roles{err: errors.New("down")}, people: &leaving{accounts: map[string][]int64{"p-ana": {ana}}}, log: "checked again before the next read"},
		{name: "people can't be read", r: &roles{}, people: &leaving{err: errors.New("down")}, log: "checked again before the next read"},
	} {
		s := newSyncedSite(c.r, c.people)
		s.synced.Left("w-1", []string{"p-ana"})
		if len(s.ls.marks) != 0 || len(c.people.asked) != 0 {
			t.Errorf("%s: checked before the background ran", c.name)
		}
		for s.q.next() {
		}
		now, _, _ := s.st.LevelConnection(context.Background(), docconnect.Level, ws, "googledocs")
		if now.Left() != c.left || (c.left && !slices.Equal(s.ls.marks, []string{"c-g ana"})) {
			t.Errorf("%s: left %v, marks %v", c.name, now.Left(), s.ls.marks)
		}
		if c.left && (len(c.r.asked) != 1 || !c.r.asked[0]) {
			t.Errorf("%s: the code host asked %v, want once, fresh", c.name, c.r.asked)
		}
		if c.name == "no code host account" && len(c.r.asked) != 0 {
			t.Errorf("%s: the code host asked %v", c.name, c.r.asked)
		}
		got := s.logged.String()
		if (c.log == "") != (got == "") || !strings.Contains(got, c.log) {
			t.Errorf("%s: log %q, want %q", c.name, got, c.log)
		}
		for _, secret := range []string{"ana@example.com", "p-ana", "g-"} {
			if strings.Contains(got, secret) {
				t.Errorf("%s: the log names %q: %s", c.name, secret, got)
			}
		}
	}
}

// Many changes in a burst make one check: while a workspace's check runs,
// later people wait and are checked together, once.
func TestSyncedBurst(t *testing.T) {
	t.Parallel()
	people := &leaving{accounts: map[string][]int64{"p-ana": {ana}}}
	s := newSyncedSite(&roles{granted: map[int64]bool{ana: true}}, people)
	for range 5 {
		s.synced.Left("w-1", []string{"p-ana"})
	}
	s.synced.Left("w-1", []string{"p-bo", "p-ana"})
	if len(s.q.runs) != 1 {
		t.Fatalf("%d checks started, want 1", len(s.q.runs))
	}
	for s.q.next() {
	}
	if !slices.EqualFunc(people.asked, [][]string{{"p-ana", "p-bo"}}, slices.Equal) {
		t.Errorf("read %v, want the two people once", people.asked)
	}
	s.synced.Left("", []string{"p-ana"})
	s.synced.Left("w-1", nil)
	var none *docconnect.Synced
	none.Left("w-1", []string{"p-ana"})
	if len(s.q.runs) != 0 {
		t.Errorf("%d checks started for nothing", len(s.q.runs))
	}
	s.synced.Left("w-1", []string{"p-ana"})
	if len(s.q.runs) != 1 {
		t.Errorf("after the check ended, a new change starts %d, want 1", len(s.q.runs))
	}
}

// Leaver.Accounts checks each account of a set, listing the connections once.
func TestLeaverAccounts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := &fakeStore{}
	st.put(signedIn())
	ls := &leftStore{st: st}
	r := &roles{}
	n, err := leaver(r, ls).Accounts(ctx, ls, sources.Default.All(), ws, "acme", map[int64]bool{99: true, ana: true})
	if n != 1 || err != nil || !slices.Equal(ls.marks, []string{"c-g ana"}) {
		t.Errorf("left: %d %v %v", n, err, ls.marks)
	}
	if n, err := leaver(r, ls).Accounts(ctx, ls, sources.Default.All(), ws, "acme", nil); n != 0 || err != nil {
		t.Errorf("nobody: %d %v", n, err)
	}
}

// A person the company gave another externalId is told as FormerID of the
// old one (#1749): the connection its account signed in for stops, unless
// the signer still has a role another way; one that can't be read stops
// nothing. The log names neither ID.
func TestSyncedFormerID(t *testing.T) {
	t.Parallel()
	old := scim.FormerID("old-ana")
	for _, c := range []struct {
		name   string
		r      *roles
		people *leaving
		left   bool
	}{
		{name: "left", r: &roles{}, people: &leaving{accounts: map[string][]int64{old: {ana}}}, left: true},
		{name: "role stays", r: &roles{granted: map[int64]bool{ana: true}}, people: &leaving{accounts: map[string][]int64{old: {ana}}}},
		{name: "can't be read", r: &roles{}, people: &leaving{err: errors.New("down")}},
	} {
		s := newSyncedSite(c.r, c.people)
		s.synced.Left("w-1", []string{"p-ana", old})
		for s.q.next() {
		}
		if !slices.EqualFunc(c.people.asked, [][]string{{old, "p-ana"}}, slices.Equal) {
			t.Errorf("%s: read %v, want the old ID and the person", c.name, c.people.asked)
		}
		now, _, _ := s.st.LevelConnection(context.Background(), docconnect.Level, ws, "googledocs")
		if now.Left() != c.left {
			t.Errorf("%s: left %v, want %v", c.name, now.Left(), c.left)
		}
		for _, secret := range []string{"old-ana", "p-ana", "ana@example.com"} {
			if got := s.logged.String(); strings.Contains(got, secret) {
				t.Errorf("%s: the log names %q: %s", c.name, secret, got)
			}
		}
	}
}
