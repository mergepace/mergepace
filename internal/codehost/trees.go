package codehost

import (
	"container/list"
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// One cache of each repository's default-branch tree, shared by the pages
// (the Rules pickers and "Set for you") and by routing (checking a task's
// Paths), so the code host is asked once per head for both (ui design,
// "Lists found in each repository", build step 2). The head comes from push
// events (Pushed), or is read again at most every HeadTTL; a caller that
// knows the repository changed asks for a newer head (headAfter). Each tree
// read in full or cut short also works out the repository's found entries
// (found.go).

const (
	// HeadTTL is how long the default branch's head, once read, is trusted
	// without a push event.
	HeadTTL = 10 * time.Minute
	// FailTTL is how long a failed read is remembered, so a broken code
	// host isn't asked again on every page view or task.
	FailTTL = 5 * time.Second
	// ReadTimeout bounds one read of the head and tree.
	ReadTimeout = 10 * time.Second
	// MaxTreeEntries caps the entries of one repository's tree kept. A tree
	// over it isn't Whole, and a task's Paths can't be checked against it,
	// so it is as long as the longest list a code host gives in one answer
	// (GitHub: 100,000 entries), about 7 MB.
	MaxTreeEntries = 100_000
	// MaxTreeTotal caps the entries of all the trees kept: past it the trees
	// used longest ago are dropped, so a few large repositories don't add up.
	MaxTreeTotal = 1_000_000
	// MaxTreeRepos caps the repositories whose trees are kept; past it the
	// one used longest ago is dropped.
	MaxTreeRepos = 200
	// FileRetryWait is how long after a .gitattributes or CODEOWNERS read
	// failed the tree and its files are read again, for the same head.
	FileRetryWait = time.Minute
	// maxFileReads caps the reads of one head's files that fail before
	// they are left alone until the head moves.
	maxFileReads = 3
)

// TreeReader reads a repository's default branch and its files. Each code
// host's client is one (through a small adapter where its names differ).
type TreeReader interface {
	// DefaultBranch is the repository's default branch.
	DefaultBranch(ctx context.Context, owner, name string) (string, error)
	// BranchHead is the commit at the tip of branch.
	BranchHead(ctx context.Context, owner, name, branch string) (string, error)
	// TreePaths lists every path at commit (files and folders); complete
	// is false when the host cut the list short.
	TreePaths(ctx context.Context, owner, name, commit string) (paths []string, complete bool, err error)
}

// FileReader is the optional part of a TreeReader that reads one file, for
// the .gitattributes and CODEOWNERS the found entries read. Without it a
// tree only ever adds found entries, as if it were cut short.
type FileReader interface {
	// ReadFile reads path at ref; found is false when there is no such
	// file (not an error).
	ReadFile(ctx context.Context, owner, name, ref, path string) (body []byte, found bool, err error)
}

// Tree is one repository's files at one commit of its default branch, as
// kept: never changed once made, so callers may share it.
type Tree struct {
	// Commit is the commit it was read at.
	Commit string
	// Folders and Files are sorted; together at most MaxTreeEntries,
	// folders first, shallower ones before deeper ones.
	Folders, Files []string
	// AllFolders and AllFiles are how many the code host listed.
	AllFolders, AllFiles int
	// Complete is false when the code host cut its list short.
	Complete bool

	paths []string // Folders and Files, sorted together (Paths)
}

// NewTree keeps paths (files and folders, as the code host lists them) as
// a Tree. Any path that holds another is a folder, even when the code host
// didn't list it on its own.
func NewTree(paths []string, complete bool) *Tree {
	t, _ := newTree(paths, complete)
	return t
}

// newTree is NewTree, also giving every file listed (before the cap), for
// working out the found entries.
func newTree(paths []string, complete bool) (*Tree, []string) {
	folders := map[string]bool{}
	for _, p := range paths {
		p = strings.Trim(p, "/")
		for i := strings.LastIndexByte(p, '/'); i > 0; i = strings.LastIndexByte(p[:i], '/') {
			if folders[p[:i]] {
				break // its parents are in already
			}
			folders[p[:i]] = true
		}
	}
	t := &Tree{Complete: complete}
	seen := map[string]bool{}
	var files []string
	for _, p := range paths {
		p = strings.Trim(p, "/")
		if p == "" || folders[p] || seen[p] {
			continue
		}
		seen[p] = true
		files = append(files, p)
	}
	for f := range folders {
		t.Folders = append(t.Folders, f)
	}
	slices.Sort(t.Folders)
	slices.Sort(files)
	t.AllFolders, t.AllFiles = len(t.Folders), len(files)
	// Over the cap, the shallower folders, then files, are kept first, so
	// every top-level folder stays (the pickers open from the top) and
	// "Set for you" counts files from the whole repository, not only the
	// first ones by name.
	t.Folders = shallowestFirst(t.Folders, MaxTreeEntries)
	t.Files = shallowestFirst(slices.Clone(files), MaxTreeEntries-len(t.Folders))
	t.Folders, t.Files = slices.Clip(t.Folders), slices.Clip(t.Files)
	t.paths = t.sortedPaths()
	return t, files
}

// shallowestFirst cuts paths, sorted by name, to at most n, keeping the
// shallower ones first (then the first by name), and gives the kept ones
// sorted by name again, for the binary searches. It may reorder paths.
func shallowestFirst(paths []string, n int) []string {
	if len(paths) <= n {
		return paths
	}
	slices.SortFunc(paths, func(a, b string) int {
		if d := strings.Count(a, "/") - strings.Count(b, "/"); d != 0 {
			return d
		}
		return strings.Compare(a, b)
	})
	paths = paths[:max(n, 0)]
	slices.Sort(paths)
	return paths
}

// Paths is the folders and files kept, sorted together, worked out once per
// tree. Callers must not change it.
func (t *Tree) Paths() []string {
	if t.paths != nil {
		return t.paths
	}
	return t.sortedPaths() // a Tree made without NewTree
}

func (t *Tree) sortedPaths() []string {
	out := make([]string, 0, len(t.Folders)+len(t.Files))
	out = append(append(out, t.Folders...), t.Files...)
	slices.Sort(out)
	return out
}

// MoreFolders is how many folders were listed but not kept ("and N more").
func (t *Tree) MoreFolders() int { return t.AllFolders - len(t.Folders) }

// CutFolders is t with at most n folders, the shallower ones kept first:
// for a list a person reads. Its files stay as they are.
func (t *Tree) CutFolders(n int) *Tree {
	if len(t.Folders) <= n {
		return t
	}
	cut := *t
	cut.Folders, cut.paths = shallowestFirst(slices.Clone(t.Folders), n), nil
	return &cut
}

// Whole reports whether every folder and file the repository has is kept.
func (t *Tree) Whole() bool {
	return t.Complete && len(t.Folders) == t.AllFolders && len(t.Files) == t.AllFiles
}

// Trees is the shared cache. The zero value is ready to use.
type Trees struct {
	// Now is the clock; nil uses time.Now.
	Now func() time.Time
	// Saved, when set, is where found entries are kept, so a restart and
	// every server copy use the same ones; it may return nil while the
	// database is off (found entries then count as not loaded: CantLoad).
	// Without it they live in this cache only. Set it before the cache is
	// first used: it isn't guarded.
	Saved func() FoundStore

	// codeowners is where the code host reads CODEOWNERS from
	// (SetCodeowners).
	codeowners atomic.Pointer[[]string]

	mu    sync.Mutex
	byKey map[string]*list.Element // of *treeRepo
	order list.List                // used last in front
	total int                      // entries kept, of every repository
}

// treeRepo is one repository's cached head, tree, failure and found
// entries.
type treeRepo struct {
	key  string // repository, lower case
	size int    // its tree's entries, as counted in Trees.total (Trees.mu)
	// sem lets one read run at a time, so two pages or a page and a task
	// read the code host once; a caller waits only while its ctx allows.
	sem chan struct{}

	mu     sync.Mutex
	branch string    // the default branch, as last read or pushed
	head   string    // its head commit
	headAt time.Time // when head was read or pushed
	// pushed is true when head came from a push, false when it was read.
	pushed bool
	// pushes counts the pushes recorded, so a head read that began before
	// one keeps the pushed head (the newer fact).
	pushes uint64
	// stale counts the pushes ignored as older than a head that was read
	// but naming another head: that read may have come from a lagging
	// answer, so the head is read again. checked is stale as of the last
	// head read; they differ until the head is read again.
	stale, checked uint64
	tree           *Tree // read at tree.Commit
	failAt         time.Time
	// fileFails is how many reads of the tree at fileHead found a
	// .gitattributes or CODEOWNERS that couldn't be read (an error, not a
	// missing or too big file), the last at fileFailAt: they are read
	// again after FileRetryWait, up to maxFileReads. A read the caller
	// cut short isn't counted (fileFails 0: read again at once).
	fileHead   string
	fileFails  int
	fileFailAt time.Time

	found foundState // found.go
}

func (c *Trees) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// get is repo's entry, made on first use.
func (c *Trees) get(repo string) *treeRepo {
	k := strings.ToLower(repo)
	c.mu.Lock()
	defer c.mu.Unlock()
	if el := c.byKey[k]; el != nil {
		c.order.MoveToFront(el)
		return el.Value.(*treeRepo)
	}
	if c.byKey == nil {
		c.byKey = map[string]*list.Element{}
	}
	if len(c.byKey) >= MaxTreeRepos {
		if el := c.order.Back(); el != nil {
			c.dropLocked(el)
		}
	}
	e := &treeRepo{key: k, sem: make(chan struct{}, 1)}
	c.byKey[k] = c.order.PushFront(e)
	return e
}

// dropLocked forgets the repository at el. The caller holds c.mu.
func (c *Trees) dropLocked(el *list.Element) {
	e := el.Value.(*treeRepo)
	c.order.Remove(el)
	delete(c.byKey, e.key)
	c.total -= e.size
}

// sized counts e's new tree of n entries, and drops the repositories used
// longest ago while all the trees hold more than MaxTreeTotal; never e.
func (c *Trees) sized(e *treeRepo, n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el := c.byKey[e.key]; el == nil || el.Value != e {
		return // dropped while its tree was read
	}
	c.total += n - e.size
	e.size = n
	for c.total > MaxTreeTotal {
		el := c.order.Back()
		if el == nil || el.Value == e {
			return
		}
		c.dropLocked(el)
	}
}

// SetCodeowners sets where the code host reads CODEOWNERS from, first
// match wins, for readers that don't say (CodeownersReader); nil goes back
// to the default places (Codeowners). Safe to call while the cache is used.
func (c *Trees) SetCodeowners(places []string) {
	if places == nil {
		c.codeowners.Store(nil)
		return
	}
	p := slices.Clone(places)
	c.codeowners.Store(&p)
}

// Pushed records a push to repo's default branch, at now: its head is now
// head, so the next read takes the tree at it without asking for the head
// first. Pushes to other branches, deleted branches, and a push older than
// the head already held (a late or redelivered one) change nothing, except
// that a push older than a head that was read, naming another head, has
// the head read again: the read may have come from an answer that lagged
// behind that push.
func (c *Trees) Pushed(repo, ref, defaultBranch, head string, now time.Time) {
	if defaultBranch == "" || ref != "refs/heads/"+defaultBranch || head == "" || strings.Trim(head, "0") == "" {
		return
	}
	e := c.get(repo)
	e.mu.Lock()
	defer e.mu.Unlock()
	if now.Before(e.headAt) {
		if !e.pushed && head != e.head {
			e.stale++
		}
		return
	}
	e.branch, e.head, e.headAt, e.pushed, e.failAt = defaultBranch, head, now, true, time.Time{}
	e.pushes++
	e.checked = e.stale
}

// filesDue reports whether the tree at e.head is to be read again because
// its files couldn't be read. The caller holds e.mu.
func (e *treeRepo) filesDue(now time.Time) bool {
	return e.fileHead != "" && e.fileHead == e.head && e.fileFails < maxFileReads && now.Sub(e.fileFailAt) >= FileRetryWait
}

// cached is the tree kept for the current head, while the head is fresh
// and was read after headAfter, on branch when one is given.
func (e *treeRepo) cached(now, headAfter time.Time, branch string) (*Tree, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.tree != nil && e.head != "" && e.tree.Commit == e.head && now.Sub(e.headAt) < HeadTTL &&
		e.headAt.After(headAfter) && (branch == "" || branch == e.branch) && e.stale == e.checked && !e.filesDue(now) {
		return e.tree, true
	}
	return nil, false
}

// Tree is repo's tree at the head of its default branch, read when the
// head moved or nothing is kept. branch, when known to the caller, is the
// default branch (otherwise rd says it); headAfter asks for a head read
// after then, so a caller that knows the repository changed passes now
// (zero: HeadTTL alone decides). ok is false when it can't be
// read now (a read failed in the last FailTTL, or ctx ended first): never
// a guess.
func (c *Trees) Tree(ctx context.Context, rd TreeReader, repo, branch string, headAfter time.Time) (*Tree, bool) {
	t, _, ok := c.read(ctx, rd, repo, branch, headAfter)
	return t, ok
}

// Cached is repo's tree when one is kept for the current head, read
// recently enough to trust: it never reads the code host, waits for no
// read and records no failure. ok is false when nothing usable is kept
// (the caller goes without, rather than make a read for it).
func (c *Trees) Cached(repo string) (*Tree, bool) {
	if repo == "" {
		return nil, false
	}
	c.mu.Lock()
	el := c.byKey[strings.ToLower(repo)]
	c.mu.Unlock()
	if el == nil {
		return nil, false // no entry: make none, move none, drop none
	}
	return el.Value.(*treeRepo).cached(c.now(), time.Time{}, "")
}

// read is Tree, also saying whether this call read the tree.
func (c *Trees) read(ctx context.Context, rd TreeReader, repo, branch string, headAfter time.Time) (t *Tree, fresh, ok bool) {
	if rd == nil || repo == "" {
		return nil, false, false
	}
	e := c.get(repo)
	if t, ok := e.cached(c.now(), headAfter, branch); ok {
		return t, false, true
	}
	select {
	case e.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, false, false
	}
	defer func() { <-e.sem }()
	now := c.now()
	// Someone else may have read it while this waited.
	if t, ok := e.cached(now, headAfter, branch); ok {
		return t, false, true
	}
	e.mu.Lock()
	failed := !e.failAt.IsZero() && now.Sub(e.failAt) < FailTTL
	knownBranch, head, headAt := e.branch, e.head, e.headAt
	stale, recheck := e.stale, e.stale != e.checked
	pushes := e.pushes
	e.mu.Unlock()
	if failed {
		return nil, false, false
	}
	caller := ctx
	ctx, cancel := context.WithTimeout(ctx, ReadTimeout)
	defer cancel()
	// The name is the last part: some hosts nest owners ("group/sub/app").
	owner, name := "", repo
	if i := strings.LastIndexByte(repo, '/'); i >= 0 {
		owner, name = repo[:i], repo[i+1:]
	}
	// fail remembers a failure for FailTTL only when the code host failed
	// or ReadTimeout ran out: a read the caller cut short says nothing
	// about the code host, so other readers aren't held back by it.
	fail := func() (*Tree, bool, bool) {
		if caller.Err() == nil {
			e.mu.Lock()
			e.failAt = c.now()
			e.mu.Unlock()
		}
		return nil, false, false
	}
	if head == "" || recheck || now.Sub(headAt) >= HeadTTL || !headAt.After(headAfter) || (branch != "" && branch != knownBranch) {
		if branch == "" {
			branch = knownBranch // known already: no need to ask again
		}
		if branch == "" {
			b, err := rd.DefaultBranch(ctx, owner, name)
			if err != nil || b == "" {
				return fail()
			}
			branch = b
		}
		h, err := rd.BranchHead(ctx, owner, name, branch)
		if err != nil || h == "" {
			return fail()
		}
		head, headAt = h, now
		e.mu.Lock()
		// A push recorded while this read ran is newer: keep its head (the
		// tree is still read, and kept, for this read's own commit).
		if e.pushes == pushes {
			e.branch, e.head, e.headAt, e.pushed = branch, head, headAt, false
			// Pushes ignored while this read ran have it read once more.
			e.checked = max(e.checked, stale)
		}
		e.mu.Unlock()
	}
	e.mu.Lock()
	if e.tree != nil && e.tree.Commit == head && !e.filesDue(now) {
		t := e.tree
		e.mu.Unlock()
		return t, false, true
	}
	e.mu.Unlock()
	paths, complete, err := rd.TreePaths(ctx, owner, name, head)
	if err != nil {
		return fail()
	}
	t, files := newTree(paths, complete)
	t.Commit = head
	read, fileFailed := c.find(ctx, rd, owner, name, head, files, complete, headAt)
	e.mu.Lock()
	// A push may have moved the head while this read: keep the tree for
	// the commit it was read at, and read again next time.
	e.tree, e.failAt = t, time.Time{}
	switch {
	case fileFailed && caller.Err() != nil:
		// The caller cut the file reads short: that says nothing about
		// the code host, so it doesn't use up a retry. The files are
		// read again by the next caller (a retry already waiting keeps
		// its wait).
		if e.fileHead != head {
			e.fileHead, e.fileFails, e.fileFailAt = head, 0, time.Time{}
		}
	case fileFailed && e.fileHead == head:
		e.fileFails, e.fileFailAt = e.fileFails+1, c.now()
	case fileFailed:
		e.fileHead, e.fileFails, e.fileFailAt = head, 1, c.now()
	case e.fileHead == head:
		e.fileHead, e.fileFails = "", 0
	}
	e.mu.Unlock()
	c.sized(e, len(t.Folders)+len(t.Files))
	c.settle(ctx, e, &read)
	return t, true, true
}

// ReadFound reads repo's found entries once through rd, without keeping
// them: for the command line, which has no cache. places is where the
// code host reads CODEOWNERS from (CodeownersPaths; nil for the default
// places). A tree that can't be read gives none.
func ReadFound(ctx context.Context, rd TreeReader, places []string, repo string) FoundNow {
	t := &Trees{}
	t.SetCodeowners(places)
	return t.Found(ctx, rd, repo, "", time.Time{})
}
