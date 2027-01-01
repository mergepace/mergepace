package branchclean

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

const week = 7 * 24 * time.Hour

var errDown = errors.New("down")

// fakeHost is a code host with branches, in memory.
type fakeHost struct {
	mu       sync.Mutex
	branches []codehost.Branch
	merged   map[string]bool   // branch@head that merged
	moveOn   map[string]string // branch → the head BranchHead answers (a push in between)
	listErr  error
	deleted  []string
	headErr  error
	reads    int
}

func (h *fakeHost) Branches(_ context.Context, _ string, most int) ([]codehost.Branch, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.listErr != nil {
		return nil, false, h.listErr
	}
	if len(h.branches) > most {
		return slices.Clone(h.branches[:most]), true, nil
	}
	return slices.Clone(h.branches), false, nil
}

func (h *fakeHost) BranchHead(_ context.Context, _, branch string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.headErr != nil {
		return "", h.headErr
	}
	if moved, ok := h.moveOn[branch]; ok {
		return moved, nil
	}
	for _, b := range h.branches {
		if b.Name == branch {
			return b.Head, nil
		}
	}
	return "", codehost.ErrNotFound
}

func (h *fakeHost) MergedAt(_ context.Context, _, branch, head string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reads++
	return h.merged[branch+"@"+head], nil
}

func (h *fakeHost) DeleteBranch(_ context.Context, _, branch string) error {
	h.mu.Lock()
	h.deleted = append(h.deleted, branch)
	if i := slices.IndexFunc(h.branches, func(b codehost.Branch) bool { return b.Name == branch }); i >= 0 {
		h.branches = slices.Delete(h.branches, i, i+1)
	}
	h.mu.Unlock()
	return nil
}

// fakeReader holds the other facts.
type fakeReader struct {
	def       string
	defErr    error
	open      []codehost.Change
	openErr   error
	issues    map[int]string
	issueErr  map[int]bool
	claims    map[string]bool // "#12" or a branch
	claimErr  bool
	pushes    map[string]time.Time
	pushErr   bool
	issueRead int
}

func (r *fakeReader) DefaultBranch(context.Context, string) (string, error) { return r.def, r.defErr }
func (r *fakeReader) OpenChanges(context.Context, string) ([]codehost.Change, error) {
	return r.open, r.openErr
}

func (r *fakeReader) IssueState(_ context.Context, _ string, n int) (string, error) {
	r.issueRead++
	if r.issueErr[n] {
		return "", errDown
	}
	return r.issues[n], nil
}

func (r *fakeReader) Claimed(_ context.Context, _, task, branch string) (bool, error) {
	if r.claimErr {
		return false, errDown
	}
	return r.claims[task] || r.claims[branch], nil
}

func (r *fakeReader) LastPush(_ context.Context, _, branch string) (time.Time, bool, error) {
	if r.pushErr {
		return time.Time{}, false, errDown
	}
	at, ok := r.pushes[branch]
	return at, ok, nil
}

// fakeStore is the saved heads and looks.
type fakeStore struct {
	seen    map[string]seenHead
	looks   []Look
	seenErr bool
}

type seenHead struct {
	head  string
	since time.Time
}

func (s *fakeStore) SeenHead(_ context.Context, _, branch, head string, now time.Time) (time.Time, bool, error) {
	if s.seenErr {
		return time.Time{}, false, errDown
	}
	if s.seen == nil {
		s.seen = map[string]seenHead{}
	}
	was, ok := s.seen[branch]
	if ok && was.head == head {
		return was.since, false, nil
	}
	s.seen[branch] = seenHead{head, now}
	return now, ok, nil
}

func (s *fakeStore) ForgetBranches(_ context.Context, _ string, keep []string) error {
	for b := range s.seen {
		if !slices.Contains(keep, b) {
			delete(s.seen, b)
		}
	}
	return nil
}

func (s *fakeStore) SaveLook(_ context.Context, _ string, l Look) error {
	s.looks = append(s.looks, l)
	return nil
}

// world is a repository with one leftover agent branch (feat/12-x, its
// issue closed, last pushed 8 days ago) and branches that must stay.
func world() (*fakeHost, *fakeReader, *fakeStore) {
	old := now.Add(-8 * 24 * time.Hour)
	h := &fakeHost{branches: []codehost.Branch{
		{Name: "main", Head: "m"},
		{Name: "release", Head: "r", Protected: true},
		{Name: "feat/12-x", Head: "a12"},
		{Name: "someone/notes", Head: "p"},
		{Name: "feat/13-open-issue", Head: "a13"},
	}, merged: map[string]bool{}}
	r := &fakeReader{def: "main", issues: map[int]string{12: "closed", 13: "open"},
		pushes: map[string]time.Time{"feat/12-x": old, "feat/13-open-issue": old, "someone/notes": old}}
	st := &fakeStore{}
	seenSince(st, h, old)
	return h, r, st
}

// seenSince saves every branch of h not yet saved in st as seen at its
// current head since at.
func seenSince(st *fakeStore, h *fakeHost, at time.Time) {
	if st.seen == nil {
		st.seen = map[string]seenHead{}
	}
	for _, b := range h.branches {
		if _, ok := st.seen[b.Name]; !ok {
			st.seen[b.Name] = seenHead{b.Head, at}
		}
	}
}

func sweep(h *fakeHost, r *fakeReader, st *fakeStore, rec *[]Deleted) Sweeper {
	return Sweeper{Host: h, Reader: r, Store: st, Record: func(d Deleted) { *rec = append(*rec, d) }}
}

func TestLookDeletesOnlyLeftovers(t *testing.T) {
	t.Parallel()
	h, r, st := world()
	var rec []Deleted
	look, err := sweep(h, r, st, &rec).Look(context.Background(), Round{Repo: "acme/app", RepoID: "1", Wait: week, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.deleted, []string{"feat/12-x"}) {
		t.Fatalf("deleted %v, want only the leftover", h.deleted)
	}
	if look.Count != 1 || look.Deleted != 1 || !look.On || len(look.Branches) != 1 || !look.Branches[0].Deleted || look.Branches[0].NeverMerged != Yes {
		t.Errorf("look: %+v", look)
	}
	if len(rec) != 1 || rec[0] != (Deleted{Repo: "acme/app", Branch: "feat/12-x", Head: "a12", Task: 12, NeverMerged: Yes, At: now}) {
		t.Errorf("history: %+v, want the branch and its last commit", rec)
	}
	if len(st.looks) != 1 {
		t.Errorf("the look wasn't saved: %d", len(st.looks))
	}
}

// Off, nothing is deleted, and the look says what turning it on would
// delete, marking commits that never merged.
func TestLookOffOnlyShows(t *testing.T) {
	t.Parallel()
	h, r, st := world()
	h.branches = append(h.branches, codehost.Branch{Name: "fix/14-y-2", Head: "a14"})
	h.merged["fix/14-y-2@a14"] = true
	r.issues[14] = "closed"
	r.pushes["fix/14-y-2"] = now.Add(-30 * 24 * time.Hour)
	seenSince(st, h, now.Add(-30*24*time.Hour))
	var rec []Deleted
	look, err := sweep(h, r, st, &rec).Look(context.Background(), Round{Repo: "acme/app", RepoID: "1", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if len(h.deleted) != 0 || len(rec) != 0 || look.On || look.Deleted != 0 {
		t.Fatalf("off deleted %v (%+v)", h.deleted, look)
	}
	if look.Count != 2 || look.Wait != DefaultWait || look.Branches[0].Branch != "feat/12-x" || look.Branches[0].NeverMerged != Yes ||
		look.Branches[1].Branch != "fix/14-y-2" || look.Branches[1].NeverMerged != No {
		t.Errorf("preview: %+v", look)
	}
}

// Each fact that can't be read keeps the branch.
func TestLookUnreadKeeps(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(*fakeHost, *fakeReader, *fakeStore){
		"issue unread":       func(_ *fakeHost, r *fakeReader, _ *fakeStore) { r.issueErr = map[int]bool{12: true} },
		"claims unread":      func(_ *fakeHost, r *fakeReader, _ *fakeStore) { r.claimErr = true },
		"pushes unread":      func(_ *fakeHost, r *fakeReader, _ *fakeStore) { r.pushErr = true },
		"saved heads unread": func(_ *fakeHost, _ *fakeReader, s *fakeStore) { s.seenErr = true },
		"head unread":        func(h *fakeHost, _ *fakeReader, _ *fakeStore) { h.headErr = errDown },
		"open pulls unread":  func(_ *fakeHost, r *fakeReader, _ *fakeStore) { r.openErr = errDown },
		"default unread":     func(_ *fakeHost, r *fakeReader, _ *fakeStore) { r.defErr = errDown },
		"branches unread":    func(h *fakeHost, _ *fakeReader, _ *fakeStore) { h.listErr = errDown },
		"no default":         func(_ *fakeHost, r *fakeReader, _ *fakeStore) { r.def = "" },
		"a live claim":       func(_ *fakeHost, r *fakeReader, _ *fakeStore) { r.claims = map[string]bool{"#12": true} },
		"a claim on it":      func(_ *fakeHost, r *fakeReader, _ *fakeStore) { r.claims = map[string]bool{"feat/12-x": true} },
		"an open pull from it": func(_ *fakeHost, r *fakeReader, _ *fakeStore) {
			r.open = []codehost.Change{{Head: "feat/12-x", Base: "main"}}
		},
		"an open pull into it": func(_ *fakeHost, r *fakeReader, _ *fakeStore) {
			r.open = []codehost.Change{{Head: "other", Base: "feat/12-x"}}
		},
		"a fork's pull of that name": func(_ *fakeHost, r *fakeReader, _ *fakeStore) {
			r.open = []codehost.Change{{Head: "feat/12-x", Base: "main", FromFork: true}}
		},
		"pushed within the wait": func(_ *fakeHost, r *fakeReader, _ *fakeStore) { r.pushes["feat/12-x"] = now.Add(-time.Hour) },
		"the issue reopened":     func(_ *fakeHost, r *fakeReader, _ *fakeStore) { r.issues[12] = "open" },
		"protected now":          func(h *fakeHost, _ *fakeReader, _ *fakeStore) { h.branches[2].Protected = true },
		"it is the default":      func(_ *fakeHost, r *fakeReader, _ *fakeStore) { r.def = "feat/12-x" },
	} {
		h, r, st := world()
		spoil(h, r, st)
		var rec []Deleted
		_, _ = sweep(h, r, st, &rec).Look(context.Background(), Round{Repo: "acme/app", RepoID: "1", Wait: week, Now: now})
		if len(h.deleted) != 0 || len(rec) != 0 {
			t.Errorf("%s: deleted %v", name, h.deleted)
		}
	}
}

// A push between the look and the delete keeps the branch: its head is
// read again right before.
func TestLookPushInBetweenKeeps(t *testing.T) {
	t.Parallel()
	h, r, st := world()
	h.moveOn = map[string]string{"feat/12-x": "newer"}
	var rec []Deleted
	look, err := sweep(h, r, st, &rec).Look(context.Background(), Round{Repo: "acme/app", RepoID: "1", Wait: week, Now: now})
	if err != nil || len(h.deleted) != 0 || len(rec) != 0 || look.Deleted != 0 {
		t.Errorf("a branch pushed in between was deleted: %v %+v %v", h.deleted, look, err)
	}
}

// A branch Mergepace never heard a push of waits from when it first saw
// its head; one whose head moved since waits again from now.
func TestLookFirstSeenWaits(t *testing.T) {
	t.Parallel()
	h, r, st := world()
	delete(r.pushes, "feat/12-x")
	delete(st.seen, "feat/12-x")
	var rec []Deleted
	s := sweep(h, r, st, &rec)
	ctx := context.Background()
	round := Round{Repo: "acme/app", RepoID: "1", Wait: week, Now: now}
	if _, err := s.Look(ctx, round); err != nil || len(h.deleted) != 0 {
		t.Fatalf("a branch first seen now was deleted: %v %v", h.deleted, err)
	}
	h.branches[2].Head = "moved"
	round.Now = now.Add(6 * 24 * time.Hour)
	if _, err := s.Look(ctx, round); err != nil || len(h.deleted) != 0 {
		t.Fatalf("a branch whose head moved was deleted: %v %v", h.deleted, err)
	}
	round.Now = now.Add(12 * 24 * time.Hour)
	if _, err := s.Look(ctx, round); err != nil || len(h.deleted) != 0 {
		t.Fatalf("deleted before a week since its head moved: %v %v", h.deleted, err)
	}
	round.Now = now.Add(14 * 24 * time.Hour)
	if _, err := s.Look(ctx, round); err != nil || !slices.Equal(h.deleted, []string{"feat/12-x"}) {
		t.Fatalf("a week after its head was last seen to move: %v %v", h.deleted, err)
	}
}

// A push heard long ago doesn't make a head Mergepace sees for the first
// time old: the branch was forgotten (gone from the host, a first look, lost
// saved heads) and pushed again with that push's webhook missed. It waits
// the full wait from when its head was first seen.
func TestLookHeardPushNewHeadWaits(t *testing.T) {
	t.Parallel()
	h, r, st := world()
	r.pushes["feat/12-x"] = now.Add(-10 * 24 * time.Hour)
	delete(st.seen, "feat/12-x")
	var rec []Deleted
	s := sweep(h, r, st, &rec)
	ctx := context.Background()
	round := Round{Repo: "acme/app", RepoID: "1", Wait: week, Now: now}
	if _, err := s.Look(ctx, round); err != nil || len(h.deleted) != 0 || len(rec) != 0 {
		t.Fatalf("a head first seen now was deleted for an old heard push: %v %v", h.deleted, err)
	}
	round.Now = now.Add(6 * 24 * time.Hour)
	if _, err := s.Look(ctx, round); err != nil || len(h.deleted) != 0 {
		t.Fatalf("deleted before a week since its head was first seen: %v %v", h.deleted, err)
	}
	round.Now = now.Add(8 * 24 * time.Hour)
	if _, err := s.Look(ctx, round); err != nil || !slices.Equal(h.deleted, []string{"feat/12-x"}) {
		t.Fatalf("a week after its head was first seen: %v %v", h.deleted, err)
	}
}

// One look deletes at most DeleteMost and reads at most IssueReadsMost
// issues; the rest wait for the next round, and the look says there are
// more.
func TestLookLimits(t *testing.T) {
	t.Parallel()
	h, r, st := world()
	old := now.Add(-30 * 24 * time.Hour)
	for i := range IssueReadsMost + 10 {
		n := 100 + i
		name := fmt.Sprintf("feat/%d-x", n)
		h.branches = append(h.branches, codehost.Branch{Name: name, Head: "h"})
		r.issues[n], r.pushes[name] = "closed", old
	}
	seenSince(st, h, old)
	var rec []Deleted
	look, err := sweep(h, r, st, &rec).Look(context.Background(), Round{Repo: "acme/app", RepoID: "1", Wait: week, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if len(h.deleted) != DeleteMost || look.Deleted != DeleteMost || !look.More {
		t.Errorf("deleted %d (%+v), want %d and more", len(h.deleted), look.Deleted, DeleteMost)
	}
	if r.issueRead > IssueReadsMost || h.reads > MergedReadsMost {
		t.Errorf("read %d issues and %d merges, want at most %d and %d", r.issueRead, h.reads, IssueReadsMost, MergedReadsMost)
	}
}

// Without a host that lists branches, nothing happens and it says why.
func TestLookNoHost(t *testing.T) {
	t.Parallel()
	if _, err := (Sweeper{}).Look(context.Background(), Round{Repo: "acme/app", Wait: week, Now: now}); !errors.Is(err, ErrNoHost) {
		t.Errorf("no host: %v", err)
	}
	st := &fakeStore{}
	look, err := (Sweeper{Store: st}).Look(context.Background(), Round{Repo: "acme/app", Wait: week, Now: now})
	if !errors.Is(err, ErrNoHost) || !look.NoHost || len(st.looks) != 1 || !st.looks[0].NoHost {
		t.Errorf("a host that can't list branches isn't saved as such: %+v %v", st.looks, err)
	}
}
