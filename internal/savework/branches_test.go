package savework

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

var savedAt = time.Date(2026, 12, 27, 23, 30, 0, 0, time.FixedZone("", -5*3600))

// A claim's saved branch is one the script takes, tells its task, is the
// same each time, and never holds the claim's ID, which gives the claim back.
func TestBranchFor(t *testing.T) {
	t.Parallel()
	id := "44e22d9ceb995a7f"
	seen := map[string]string{}
	for _, task := range []string{"#12", "#123", "LIN-482", "lin.482", "mergepace:docs-web", "issue-12", "é", "..", strings.Repeat("Long name ", 30)} {
		b := BranchFor(task, id, savedAt)
		if !ValidBranch(b) || !Named(b) || b != BranchFor(task, id, savedAt.UTC()) {
			t.Errorf("%q: %q isn't a saved branch", task, b)
		}
		if strings.Contains(b, id[:8]) {
			t.Errorf("%q: %q holds the claim's ID", task, b)
		}
		if b == BranchFor(task, "another", savedAt) {
			t.Errorf("%q: two claims share %q", task, b)
		}
		prefix := taskPrefix(task)
		if other, ok := seen[prefix]; ok {
			t.Errorf("%q and %q share %q", task, other, prefix)
		}
		seen[prefix] = task
	}
	if b := BranchFor("#12", id, savedAt); !strings.HasPrefix(b, "mergepace/saved/issue-12/20261228-") {
		t.Errorf("issue 12's: %q", b)
	}
	if taskPrefix("LIN-482") != taskPrefix("lin-482") {
		t.Error("a ref's case makes another task of it")
	}
	if BranchFor("", id, savedAt) != "" || BranchFor("#12", "", savedAt) != "" {
		t.Error("a branch without a task or a claim")
	}
	for _, b := range []string{"mergepace/saved/mine", "mergepace/saved/issue-12/mine", "mergepace/train/1", "feat/12", "x/" + BranchFor("#12", id, savedAt)} {
		if Named(b) {
			t.Errorf("%q isn't a branch Mergepace names", b)
		}
	}
}

// memPushes is Pushes in memory, and the branches on the host.
type memPushes struct {
	at, host map[string]time.Time // "repo branch"
	refuse   map[string]bool      // repositories whose host deletes nothing
	tried    int
	err      error
}

func newMemPushes() *memPushes {
	return &memPushes{at: map[string]time.Time{}, host: map[string]time.Time{}, refuse: map[string]bool{}}
}

func (m *memPushes) cleaner() Cleaner {
	return Cleaner{Pushes: m, Delete: func(_ context.Context, repo, branch string) error {
		m.tried++
		if m.refuse[repo] {
			return errors.New("refused")
		}
		delete(m.host, repo+" "+branch)
		return nil
	}}
}

// push is a push to a branch of repo at at.
func (m *memPushes) push(repo, branch string, at time.Time) {
	m.at[repo+" "+branch], m.host[repo+" "+branch] = at, at
}

func (m *memPushes) SaveBranchPush(_ context.Context, repo, branch string, at time.Time) error {
	if m.err == nil {
		m.at[repo+" "+branch] = at
	}
	return m.err
}

func (m *memPushes) DropBranchPush(_ context.Context, repo, branch string) error {
	delete(m.at, repo+" "+branch)
	return m.err
}

func (m *memPushes) PushesUnder(_ context.Context, repo, prefix string, before time.Time, most int) ([]Push, error) {
	var out []Push
	for k, at := range m.at {
		r, b, _ := strings.Cut(k, " ")
		if (repo == "" || r == repo) && strings.HasPrefix(b, prefix) && at.Before(before) {
			out = append(out, Push{Repo: r, Branch: b, At: at})
		}
	}
	slices.SortFunc(out, func(a, b Push) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.Branch, b.Branch)) })
	return out[:min(len(out), most)], m.err
}

// wantOnHost fails unless exactly want ("repo branch") are left on the host.
func (m *memPushes) wantOnHost(t *testing.T, what string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := slices.Sorted(maps.Keys(m.host)); !slices.Equal(got, want) {
		t.Errorf("%s: left on the host %q, want %q", what, got, want)
	}
}

// A named branch is remembered before it is used, and one that can't be
// remembered isn't named.
func TestNameRemembers(t *testing.T) {
	t.Parallel()
	m := newMemPushes()
	b, err := m.cleaner().Name(context.Background(), "acme/app", "#12", "l1", savedAt, savedAt)
	if err != nil || b != BranchFor("#12", "l1", savedAt) || !m.at["acme/app "+b].Equal(savedAt) {
		t.Fatalf("named %q, %v, remembered %v", b, err, m.at)
	}
	m.err = errors.New("down")
	if b, err := m.cleaner().Name(context.Background(), "acme/app", "#13", "l2", savedAt, savedAt); err == nil || b != "" {
		t.Errorf("named %q while it can't be remembered", b)
	}
}

// A finished task's saved branches go, every claim's; other tasks', other
// repositories' and a person's own branches stay. One the host refuses stays
// remembered for the sweep.
func TestCleanDeletesATasksBranches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := newMemPushes()
	one, two := BranchFor("#12", "l1", savedAt), BranchFor("#12", "l2", savedAt)
	other, lin := BranchFor("#123", "l3", savedAt), BranchFor("LIN-4", "l4", savedAt)
	for _, b := range []string{one, two, other, lin, "mergepace/saved/issue-12/mine"} {
		m.push("acme/app", b, savedAt)
	}
	m.push("acme/web", one, savedAt)
	if err := m.cleaner().Clean(ctx, "acme/app", []string{"feat/12-x", "", "#12"}, savedAt); err != nil {
		t.Fatal(err)
	}
	m.wantOnHost(t, "issue 12 closed", "acme/app "+other, "acme/app "+lin, "acme/app mergepace/saved/issue-12/mine", "acme/web "+one)
	if len(m.at) != 3 {
		t.Errorf("still remembered: %v", m.at)
	}
	m.refuse["acme/app"] = true
	if err := m.cleaner().Clean(ctx, "acme/app", []string{"lin-4"}, savedAt); err == nil {
		t.Error("a refused delete wasn't said")
	}
	if _, ok := m.at["acme/app "+lin]; !ok {
		t.Error("a branch the host refused to delete was forgotten")
	}
}

// Seven days after its last push a saved branch goes, never sooner.
func TestSweepDeletesAfterSevenDays(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := newMemPushes()
	old, fresh := BranchFor("#1", "l1", savedAt), BranchFor("#2", "l2", savedAt)
	m.push("acme/app", old, savedAt)
	m.push("acme/app", fresh, savedAt.Add(time.Hour))
	m.push("acme/app", "feat/1", savedAt)
	sweep := func(at time.Time) bool {
		t.Helper()
		more, err := m.cleaner().Sweep(ctx, at)
		if err != nil {
			t.Fatal(err)
		}
		return more
	}
	sweep(savedAt.Add(7 * 24 * time.Hour))
	m.wantOnHost(t, "seven days to the second", "acme/app "+old, "acme/app "+fresh, "acme/app feat/1")
	if sweep(savedAt.Add(7*24*time.Hour + time.Second)) {
		t.Error("said there were more")
	}
	m.wantOnHost(t, "just past seven days", "acme/app "+fresh, "acme/app feat/1")
}

// A sweep deletes a bounded number and says there are more; a repository
// whose host refuses is tried once a sweep, holds no other back, and is
// forgotten in the end.
func TestSweepIsBounded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := newMemPushes()
	m.refuse["acme/gone"] = true
	for i := range deleteMost + 5 {
		m.push("acme/gone", BranchFor(fmt.Sprintf("#%d", i+1), "l", savedAt), savedAt)
		m.push("acme/app", BranchFor(fmt.Sprintf("#%d", i+1), "l", savedAt), savedAt.Add(time.Minute))
	}
	now := savedAt.Add(8 * 24 * time.Hour)
	more, err := m.cleaner().Sweep(ctx, now)
	if !more || err == nil || m.tried != deleteMost {
		t.Errorf("first sweep: more %v, %d tried, %v", more, m.tried, err)
	}
	if more, _ = m.cleaner().Sweep(ctx, now); more {
		t.Error("second sweep: said there were more")
	}
	for k := range m.host {
		if strings.HasPrefix(k, "acme/app ") {
			t.Errorf("%s was held back", k)
		}
	}
	for range 2 {
		_, _ = m.cleaner().Sweep(ctx, savedAt.Add(15*24*time.Hour))
	}
	if len(m.at) != 0 {
		t.Errorf("%d branches of a repository that deletes nothing are still tried", len(m.at))
	}
}

// SavedFor lists one task's saved branches, the newest first, without the
// one just named, and nothing of another task or repository (#1473).
func TestSavedFor(t *testing.T) {
	t.Parallel()
	m := newMemPushes()
	ctx := context.Background()
	first, second, next := BranchFor("#12", "one", savedAt), BranchFor("#12", "two", savedAt), BranchFor("#12", "three", savedAt)
	for i, b := range []string{first, second, next, BranchFor("#123", "four", savedAt), taskPrefix("#12") + "mine"} {
		if err := m.SaveBranchPush(ctx, "acme/app", b, savedAt.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.SaveBranchPush(ctx, "acme/other", BranchFor("#12", "five", savedAt), savedAt); err != nil {
		t.Fatal(err)
	}
	got, err := SavedFor(ctx, m, "acme/app", "#12", next, savedAt.Add(time.Hour))
	if err != nil || !slices.Equal(got, []string{second, first}) {
		t.Fatalf("%q %v, want %q", got, err, []string{second, first})
	}
	if got, err := SavedFor(ctx, m, "acme/app", "", "", savedAt.Add(time.Hour)); err != nil || got != nil {
		t.Errorf("without a task: %q %v", got, err)
	}
	m.err = errors.New("down")
	if _, err := SavedFor(ctx, m, "acme/app", "#12", next, savedAt.Add(time.Hour)); err == nil {
		t.Error("a read that failed gave no error")
	}
}

// Only the branch named for that very claim on that task is its own.
func TestIsFor(t *testing.T) {
	t.Parallel()
	b := BranchFor("#12", "l1", time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC))
	for _, c := range []struct {
		branch, task, id string
		want             bool
	}{
		{b, "#12", "l1", true},
		{b, "#12", "l2", false},
		{b, "#1", "l1", false},
		{b, "", "l1", false},
		{b, "#12", "", false},
		{b + "x", "#12", "l1", false},
		{"feat/12", "#12", "l1", false},
	} {
		if got := IsFor(c.branch, c.task, c.id); got != c.want {
			t.Errorf("IsFor(%q, %q, %q) = %v", c.branch, c.task, c.id, got)
		}
	}
}
