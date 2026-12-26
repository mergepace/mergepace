package codehosttest

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/integration"
)

// FakeKind is the made-up host's name.
const FakeKind = "fakehost"

// Fake is a made-up code host kept in memory: no events in (the core polls
// it), no approvals, no merging of its own accord (Merge works). It adds and
// checks its own webhooks (codehost.Hooker), keeping each hook's secret
// without showing it, as a real host does. It names no real vendor. Seed it
// with Add before use.
type Fake struct {
	mu      sync.Mutex
	repos   map[string]*fakeRepo // by stable ID
	members map[string]bool      // logins with write access
}

type fakeRepo struct {
	repo    codehost.Repo
	changes map[int]*fakeChange
	runs    []codehost.Run
	checks  map[string]codehost.Check // by commit SHA
	hooks   []fakeHook
	// branches are the branches made with CreateBranch, by name.
	branches map[string]*fakeBranch
	// trees are the tree of each commit a branch call made.
	trees map[string]string
	made  int // commits made by MergeInto
	// ciStarts counts the CI runs started on each branch. CI runs on every
	// branch: each push starts one, except a commit CreateBranch or
	// MergeInto made, which starts none; StartCI starts one on the head.
	ciStarts map[string]int
}

// fakeBranch is a branch made with CreateBranch: its head, and the change
// heads merged into it with the files each brought.
type fakeBranch struct {
	head   string
	merged []string
	files  map[string]bool
}

type fakeChange struct {
	codehost.Change
	files codehost.Files
}

// NewFake makes an empty Fake. members have write access everywhere.
func NewFake(members ...string) *Fake {
	f := &Fake{repos: map[string]*fakeRepo{}, members: map[string]bool{}}
	for _, m := range members {
		f.members[m] = true
	}
	return f
}

// AddRepo adds a repository.
func (f *Fake) AddRepo(id, path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	owner, _, _ := strings.Cut(path, "/")
	f.repos[id] = &fakeRepo{
		repo:     codehost.Repo{ID: id, OwnerID: "o-" + owner, Path: path, DefaultBranch: "main", Visibility: codehost.Private},
		changes:  map[int]*fakeChange{},
		checks:   map[string]codehost.Check{},
		branches: map[string]*fakeBranch{},
		trees:    map[string]string{},
		ciStarts: map[string]int{},
	}
}

// AddChange adds an open change to repository id.
func (f *Fake) AddChange(id string, number int, head string, files codehost.Files) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repos[id].changes[number] = &fakeChange{
		Change: codehost.Change{Number: number, Ref: "~" + itoa(number), Title: "change", Head: "b", HeadSHA: head, Base: "main", State: codehost.ChangeOpen,
			Created: fakeTime, Updated: fakeTime, AuthorID: "a-bot", AuthorLogin: "bot", AuthorIsBot: true},
		files: files,
	}
}

// AddMerged adds a change that was created at created and merged at merged.
func (f *Fake) AddMerged(id string, number int, created, merged time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repos[id].changes[number] = &fakeChange{Change: codehost.Change{Number: number, Ref: itoa(number), Title: "change", Head: "b", HeadSHA: "m" + itoa(number),
		Base: "main", State: codehost.ChangeMerged, Created: created, Updated: merged, Closed: merged, Merged: merged,
		AuthorID: "a-bot", AuthorLogin: "bot", AuthorIsBot: true}}
}

// Put adds change c (replacing one with the same number) to repository id,
// with the files it touches, exactly as given: a test that needs its own
// times, state or merge commit seeds them here.
func (f *Fake) Put(id string, c codehost.Change, files codehost.Files) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repos[id].changes[c.Number] = &fakeChange{Change: c, files: files}
}

// AddRun adds a run to repository id; seed Created, Branch and the rest.
func (f *Fake) AddRun(id string, r codehost.Run) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repos[id].runs = append(f.repos[id].runs, r)
}

// Rename gives repository id a new path; its ID stays.
func (f *Fake) Rename(id, path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repos[id].repo.Path = path
}

// fakeTime is when every made-up change was made.
var fakeTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func itoa(n int) string { return codehost.Nouns{}.ChangeRef(n) }

var (
	_ codehost.Host          = (*Fake)(nil)
	_ codehost.Windowed      = (*Fake)(nil)
	_ codehost.CheckReporter = (*Fake)(nil)
	_ codehost.Hooker        = (*Fake)(nil)
)

func (*Fake) Name() string { return FakeKind }

func (*Fake) Spec() integration.Spec {
	return integration.Spec{Name: FakeKind, Title: "Fake host", Area: integration.AreaCodeHost, Docs: "docs/integrations.md"}
}

func (*Fake) Info() codehost.Info {
	return codehost.Info{
		ID: "fake", Kind: FakeKind, BaseURL: "https://fake.invalid", Title: "Fake host",
		Nouns: codehost.Nouns{Change: "proposal", ChangeShort: "prop", ChangePrefix: "~", Organization: "team", CI: "checks"},
	}
}

// Caps: the made-up host can merge, keep webhooks and build a train's
// branch, and nothing else.
func (*Fake) Caps() codehost.Caps {
	return codehost.Caps{codehost.CapMerge: true, codehost.CapWebhooks: true, codehost.CapTrain: true}
}

func (f *Fake) byPath(path string) (*fakeRepo, bool) {
	for _, r := range f.repos {
		if r.repo.Path == path {
			return r, true
		}
	}
	return nil, false
}

func (f *Fake) Repo(_ context.Context, path string) (codehost.Repo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.byPath(path); ok {
		return r.repo, nil
	}
	return codehost.Repo{}, codehost.ErrNotFound
}

func (f *Fake) Owner(_ context.Context, path string) (codehost.Owner, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.repos {
		if o, _, _ := strings.Cut(r.repo.Path, "/"); o == path {
			return codehost.Owner{ID: r.repo.OwnerID, Path: path, Kind: codehost.OwnerGroup}, nil
		}
	}
	return codehost.Owner{}, codehost.ErrNotFound
}

func (f *Fake) get(id string) (*fakeRepo, error) {
	r, ok := f.repos[id]
	if !ok {
		return nil, codehost.ErrNotFound
	}
	return r, nil
}

func (f *Fake) OpenChanges(_ context.Context, id string) ([]codehost.Change, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, err := f.get(id)
	if err != nil {
		return nil, err
	}
	var out []codehost.Change
	for _, c := range r.changes {
		if c.State == codehost.ChangeOpen {
			out = append(out, c.Change)
		}
	}
	return out, nil
}

func (f *Fake) ChangeFiles(_ context.Context, id string, number int) (codehost.Files, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, err := f.get(id)
	if err != nil {
		return codehost.Files{}, err
	}
	c, ok := r.changes[number]
	if !ok {
		return codehost.Files{}, codehost.ErrNotFound
	}
	return c.files, nil
}

// BranchRuns is the newest n runs added to branch, newest first.
func (f *Fake) BranchRuns(_ context.Context, id, branch string, n int) ([]codehost.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, err := f.get(id)
	if err != nil {
		return nil, err
	}
	var out []codehost.Run
	for _, run := range slices.Backward(r.runs) {
		if run.Branch == branch && len(out) < n {
			out = append(out, run)
		}
	}
	return out, nil
}

func (f *Fake) QueuedRuns(context.Context, string) (int, error) { return 0, nil }

func (f *Fake) ChangeForCommit(_ context.Context, id, sha string) (codehost.Change, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, err := f.get(id)
	if err != nil {
		return codehost.Change{}, err
	}
	for _, c := range r.changes {
		if c.HeadSHA == sha || c.MergeSHA == sha {
			return c.Change, nil
		}
	}
	return codehost.Change{}, codehost.ErrNotFound
}

func (f *Fake) Role(_ context.Context, id, login string) (codehost.Role, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.get(id); err != nil {
		return codehost.RoleNone, nil
	}
	if f.members[login] {
		return codehost.RoleMember, nil
	}
	return codehost.RoleNone, nil
}

// AccountRole is Role: an account's ID is its login here.
func (f *Fake) AccountRole(ctx context.Context, id, account string) (codehost.Role, error) {
	return f.Role(ctx, id, account)
}

// MemberRepos lists every repository; a test that needs fewer wraps it.
func (f *Fake) MemberRepos(context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(maps.Keys(f.repos)), nil
}

// Reviews: the made-up host has no approvals.
func (f *Fake) Reviews(context.Context, string, int) ([]codehost.Review, error) { return nil, nil }
func (f *Fake) Notes(context.Context, string, int) ([]codehost.Note, error)     { return nil, nil }

// change is change number of repository id; f.mu must be held.
func (f *Fake) change(id string, number int) (*fakeChange, error) {
	r, err := f.get(id)
	if err != nil {
		return nil, err
	}
	if c, ok := r.changes[number]; ok {
		return c, nil
	}
	return nil, codehost.ErrNotFound
}

// ChangeDetail is the change as it was put, with no description.
func (f *Fake) ChangeDetail(_ context.Context, id string, number int) (codehost.ChangeDetail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.change(id, number)
	if err != nil {
		return codehost.ChangeDetail{}, err
	}
	return codehost.ChangeDetail{Change: c.Change}, nil
}

// ChangePatches adds one line to each of the change's files.
func (f *Fake) ChangePatches(_ context.Context, id string, number int) (codehost.Patches, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.change(id, number)
	if err != nil {
		return codehost.Patches{}, err
	}
	out := codehost.Patches{Complete: !c.files.TooMany}
	for _, p := range c.files.Paths {
		out.Files = append(out.Files, codehost.FilePatch{Path: p, Additions: 1, Added: []codehost.AddedLine{{Line: 1, Text: "new"}}})
	}
	return out, nil
}

// ChangeRuns are the runs added for sha.
func (f *Fake) ChangeRuns(_ context.Context, id string, _ int, sha string) ([]codehost.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, err := f.get(id)
	if err != nil {
		return nil, err
	}
	var out []codehost.Run
	for _, run := range r.runs {
		if run.SHA == sha {
			out = append(out, run)
		}
	}
	return out, nil
}

// BaseChanges: nobody points a made-up change at another branch.
func (f *Fake) BaseChanges(context.Context, string, int) ([]time.Time, error) { return nil, nil }

// AheadOf: a made-up base branch never moves.
func (f *Fake) AheadOf(context.Context, string, string, string) (codehost.Ahead, error) {
	return codehost.Ahead{Complete: true}, nil
}

// Writers are the members.
func (f *Fake) Writers(context.Context, string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(maps.Keys(f.members)), nil
}

func (f *Fake) Merge(_ context.Context, id string, number int, sha string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, err := f.get(id)
	if err != nil {
		return err
	}
	c, ok := r.changes[number]
	if !ok || c.State != codehost.ChangeOpen {
		return codehost.ErrNotFound
	}
	if c.HeadSHA != sha {
		return codehost.ErrStale
	}
	c.State = codehost.ChangeMerged
	return nil
}

// ChangesBetween lists the changes open at some point in [from, to), by
// number.
func (f *Fake) ChangesBetween(_ context.Context, id string, from, to time.Time) ([]codehost.Change, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, err := f.get(id)
	if err != nil {
		return nil, err
	}
	var out []codehost.Change
	for _, c := range r.changes {
		if c.Created.Before(to) && (c.Closed.IsZero() || !c.Closed.Before(from)) {
			out = append(out, c.Change)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out, nil
}

// RunsBetween lists the seeded runs created in [from, to) on branch ("" for
// every branch), in the order they were added.
func (f *Fake) RunsBetween(_ context.Context, id, branch string, from, to time.Time) ([]codehost.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, err := f.get(id)
	if err != nil {
		return nil, err
	}
	var out []codehost.Run
	for _, run := range r.runs {
		if (branch == "" || run.Branch == branch) && !run.Created.Before(from) && run.Created.Before(to) {
			out = append(out, run)
		}
	}
	return out, nil
}

// ReportCheck keeps the last check on commit sha: a second report replaces
// the first. An unknown State is kept as CheckFail.
func (f *Fake) ReportCheck(_ context.Context, id, sha string, c codehost.Check) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, err := f.get(id)
	if err != nil {
		return err
	}
	r.checks[sha] = c.Valid()
	return nil
}

// Checks returns the check last reported on commit sha of repository id.
func (f *Fake) Checks(id, sha string) (codehost.Check, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.repos[id]
	if !ok {
		return codehost.Check{}, false
	}
	c, ok := r.checks[sha]
	return c, ok
}

// CreateBranch makes branch at sha, starting no CI; an error when it
// exists.
func (f *Fake) CreateBranch(_ context.Context, id, branch, sha string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, err := f.get(id)
	if err != nil {
		return err
	}
	if _, ok := r.branches[branch]; ok || branch == "" || sha == "" {
		return errors.New("the branch exists already")
	}
	r.branches[branch] = &fakeBranch{head: sha, files: map[string]bool{}}
	return nil
}

// MergeInto merges the open change whose head is head into branch. Two
// changes that touch the same file conflict (codehost.ErrConflict); a head
// no open change has is codehost.ErrNotFound.
func (f *Fake) MergeInto(_ context.Context, id, branch, head string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, err := f.get(id)
	if err != nil {
		return "", err
	}
	b, ok := r.branches[branch]
	if !ok {
		return "", codehost.ErrNotFound
	}
	if slices.Contains(b.merged, head) {
		return b.head, nil
	}
	var c *fakeChange
	for _, x := range r.changes {
		if x.State == codehost.ChangeOpen && x.HeadSHA == head {
			c = x
		}
	}
	if c == nil {
		return "", codehost.ErrNotFound
	}
	for _, p := range c.files.Paths {
		if b.files[p] {
			return "", codehost.ErrConflict
		}
	}
	for _, p := range c.files.Paths {
		b.files[p] = true
	}
	b.merged = append(b.merged, head)
	r.made++
	b.head = "merge-" + strconv.Itoa(r.made)
	r.trees[b.head] = strings.Join(b.merged, "+")
	return b.head, nil
}

// StartCI starts CI once on branch at its head, head: this host starts a
// run on a commit it has, so the commit CI tests is head itself. A branch
// that isn't there is codehost.ErrNotFound; one whose head moved is an
// error, and starts nothing.
func (f *Fake) StartCI(_ context.Context, id, branch, head string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, err := f.get(id)
	if err != nil {
		return "", err
	}
	b, ok := r.branches[branch]
	if !ok {
		return "", codehost.ErrNotFound
	}
	if b.head != head {
		return "", errors.New("the branch moved")
	}
	r.ciStarts[branch]++
	return head, nil
}

// CIStarts counts the CI runs started on branch of repository id, deleted
// or not.
func (f *Fake) CIStarts(id, branch string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.repos[id]
	if !ok {
		return 0
	}
	return r.ciStarts[branch]
}

// SameTree compares two commits' trees: a commit MergeInto made holds the
// heads merged so far; any other holds its own.
func (f *Fake) SameTree(_ context.Context, id, a, b string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, err := f.get(id)
	if err != nil {
		return false, err
	}
	tree := func(sha string) string {
		if t, ok := r.trees[sha]; ok {
			return t
		}
		return sha
	}
	return tree(a) == tree(b), nil
}

// DeleteBranch deletes branch; one already gone is no error.
func (f *Fake) DeleteBranch(_ context.Context, id, branch string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, err := f.get(id)
	if err != nil {
		return err
	}
	delete(r.branches, branch)
	return nil
}

// Branch returns the head of branch of repository id and the change heads
// merged into it, oldest first; ok is false when there is no such branch.
func (f *Fake) Branch(id, branch string) (head string, merged []string, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, found := f.repos[id]
	if !found {
		return "", nil, false
	}
	b, found := r.branches[branch]
	if !found {
		return "", nil, false
	}
	return b.head, slices.Clone(b.merged), true
}
