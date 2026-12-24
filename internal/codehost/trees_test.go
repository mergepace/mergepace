package codehost

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// treeHost is a code host for the tree cache that counts its reads.
type treeHost struct {
	mu                     sync.Mutex
	head                   string
	paths                  []string
	cut                    bool              // the host cuts the list short
	fail                   bool              // every read fails
	files                  map[string]string // file contents by path; nil: can't read files
	fileFail               bool
	branches, heads, trees int
	fileReads              []string
	treeAt                 []string
	slow                   chan struct{} // when set, TreePaths waits for it
	headFor                string
	onHead                 func() // when set, BranchHead calls it first
}

func (h *treeHost) DefaultBranch(context.Context, string, string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.branches++
	if h.fail {
		return "", errors.New("down")
	}
	return "main", nil
}

func (h *treeHost) BranchHead(_ context.Context, _, _, branch string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.heads++
	h.headFor = branch
	if h.onHead != nil {
		h.onHead()
	}
	if h.fail {
		return "", errors.New("down")
	}
	return h.head, nil
}

func (h *treeHost) TreePaths(_ context.Context, _, _, commit string) ([]string, bool, error) {
	if h.slow != nil {
		<-h.slow
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.trees++
	h.treeAt = append(h.treeAt, commit)
	if h.fail {
		return nil, false, errors.New("down")
	}
	return slices.Clone(h.paths), !h.cut, nil
}

func (h *treeHost) counts() (branches, heads, trees int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.branches, h.heads, h.trees
}

// fileHost is a treeHost that reads files too.
type fileHost struct{ *treeHost }

func (h fileHost) ReadFile(_ context.Context, _, _, _, path string) ([]byte, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.fileReads = append(h.fileReads, path)
	if h.fileFail {
		return nil, false, errors.New("down")
	}
	body, ok := h.files[path]
	return []byte(body), ok, nil
}

var t0 = time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)

func clocked() (*Trees, *time.Time) {
	now := t0
	return &Trees{Now: func() time.Time { return now }}, &now
}

// The tree is read once per head; the head is trusted for HeadTTL, read
// again after it, and the tree again only when the head moved.
func TestTreesReadOncePerHead(t *testing.T) {
	t.Parallel()

	c, now := clocked()
	h := &treeHost{head: "c1", paths: []string{"a/x.go", "README.md"}}
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		tr, ok := c.Tree(ctx, h, "acme/app", "", time.Time{})
		if !ok || tr.Commit != "c1" || !tr.Whole() || strings.Join(tr.Files, ",") != "README.md,a/x.go" || strings.Join(tr.Folders, ",") != "a" {
			t.Fatalf("tree %+v ok %v", tr, ok)
		}
	}
	if b, hd, tr := h.counts(); b != 1 || hd != 1 || tr != 1 {
		t.Fatalf("%d/%d/%d reads (branch/head/tree), want 1 each", b, hd, tr)
	}
	*now = now.Add(HeadTTL)
	c.Tree(ctx, h, "acme/app", "", time.Time{})
	if _, hd, tr := h.counts(); hd != 2 || tr != 1 {
		t.Fatalf("same head after HeadTTL: %d head, %d tree reads", hd, tr)
	}
	h.head = "c2"
	*now = now.Add(HeadTTL)
	if tr, _ := c.Tree(ctx, h, "Acme/App", "", time.Time{}); tr.Commit != "c2" {
		t.Fatalf("moved head: tree at %s", tr.Commit)
	}
	if _, hd, tr := h.counts(); hd != 3 || tr != 2 {
		t.Fatalf("moved head: %d head, %d tree reads", hd, tr)
	}
}

// A push gives the head without asking; pushes elsewhere change nothing.
func TestTreesPushed(t *testing.T) {
	t.Parallel()

	c, _ := clocked()
	h := &treeHost{head: "c1", paths: []string{"a/x.go"}}
	c.Pushed("acme/app", "refs/heads/main", "main", "c7", t0)
	c.Pushed("acme/app", "refs/heads/other", "main", "c8", t0)
	c.Pushed("acme/app", "refs/heads/main", "main", strings.Repeat("0", 40), t0)
	tr, ok := c.Tree(context.Background(), h, "acme/app", "", time.Time{})
	if !ok || tr.Commit != "c7" {
		t.Fatalf("tree %+v %v", tr, ok)
	}
	if b, hd, _ := h.counts(); b != 0 || hd != 0 {
		t.Fatalf("asked for the head after a push: %d/%d", b, hd)
	}
}

// headAfter makes the head be read again, even on the same clock tick, and
// a known branch skips asking for it.
func TestTreesHeadAfter(t *testing.T) {
	t.Parallel()

	c, now := clocked()
	h := &treeHost{head: "c1", paths: []string{"a/x.go"}}
	ctx := context.Background()
	c.Tree(ctx, h, "acme/app", "main", *now)
	c.Tree(ctx, h, "acme/app", "main", now.Add(-time.Minute))
	if b, hd, _ := h.counts(); b != 0 || hd != 1 || h.headFor != "main" {
		t.Fatalf("%d branch, %d head reads for %q", b, hd, h.headFor)
	}
	c.Tree(ctx, h, "acme/app", "main", *now) // the repository changed
	if _, hd, tr := h.counts(); hd != 2 || tr != 1 {
		t.Fatalf("forced: %d head, %d tree reads", hd, tr)
	}
}

// A failed read isn't tried again for FailTTL; then it is.
func TestTreesFailure(t *testing.T) {
	t.Parallel()

	c, now := clocked()
	h := &treeHost{head: "c1", paths: []string{"a/x.go"}, fail: true}
	ctx := context.Background()
	if _, ok := c.Tree(ctx, h, "acme/app", "", time.Time{}); ok {
		t.Fatal("a failed read answered ok")
	}
	c.Tree(ctx, h, "acme/app", "", time.Time{})
	if b, _, _ := h.counts(); b != 1 {
		t.Fatalf("tried again at once: %d", b)
	}
	h.fail = false
	*now = now.Add(FailTTL)
	if _, ok := c.Tree(ctx, h, "acme/app", "", time.Time{}); !ok {
		t.Fatal("not read after FailTTL")
	}
}

// #1472: a read the caller cut short isn't remembered as a failure, so
// the next reader asks the code host at once.
func TestTreesCallerCutShortNotFailure(t *testing.T) {
	t.Parallel()

	c, _ := clocked()
	h := &treeHost{head: "c1", paths: []string{"a/x.go"}, fail: true}
	ctx, cancel := context.WithCancel(context.Background())
	h.onHead = cancel
	if _, ok := c.Tree(ctx, h, "acme/app", "main", time.Time{}); ok {
		t.Fatal("a cut short read answered ok")
	}
	h.mu.Lock()
	h.fail, h.onHead = false, nil
	h.mu.Unlock()
	if tr, ok := c.Tree(context.Background(), h, "acme/app", "", time.Time{}); !ok || tr.Commit != "c1" {
		t.Fatalf("held back by a read the caller cut short: %+v %v", tr, ok)
	}
}

// #1472: a push recorded while a head read runs wins over that read (it's
// the newer fact); the tree read is kept for its own commit.
func TestTreesPushDuringHeadRead(t *testing.T) {
	t.Parallel()

	c, _ := clocked()
	ctx := context.Background()
	h := &treeHost{head: "c1", paths: []string{"a/x.go"}}
	h.onHead = func() { c.Pushed("acme/app", "refs/heads/main", "main", "c9", t0) }
	if tr, ok := c.Tree(ctx, h, "acme/app", "", time.Time{}); !ok || tr.Commit != "c1" {
		t.Fatalf("tree %+v %v, want the read's own c1", tr, ok)
	}
	h.mu.Lock()
	h.onHead = nil
	h.mu.Unlock()
	if tr, ok := c.Tree(ctx, h, "acme/app", "", time.Time{}); !ok || tr.Commit != "c9" {
		t.Fatalf("tree %+v %v, want the pushed c9", tr, ok)
	}
	if _, hd, tr := h.counts(); hd != 1 || tr != 2 {
		t.Fatalf("%d head, %d tree reads, want 1 and 2", hd, tr)
	}
}

// #1472: a forced head read (HeadTTL, headAfter) doesn't ask for the
// default branch again when it's known.
func TestTreesKnownBranchNotAskedAgain(t *testing.T) {
	t.Parallel()

	c, now := clocked()
	ctx := context.Background()
	h := &treeHost{head: "c1", paths: []string{"a/x.go"}}
	c.Tree(ctx, h, "acme/app", "", time.Time{})
	*now = now.Add(HeadTTL)
	c.Tree(ctx, h, "acme/app", "", time.Time{})
	*now = now.Add(time.Second)
	c.Tree(ctx, h, "acme/app", "", *now)
	if b, hd, _ := h.counts(); b != 1 || hd != 3 || h.headFor != "main" {
		t.Fatalf("%d branch, %d head reads for %q, want 1 and 3 for main", b, hd, h.headFor)
	}
}

// Several callers at once read the code host once.
func TestTreesOneReadAtATime(t *testing.T) {
	t.Parallel()
	// In a synctest bubble: synctest.Wait returns once all 5 callers wait,
	// on the read or on its answer.
	synctest.Test(t, func(t *testing.T) {
		c, _ := clocked()
		h := &treeHost{head: "c1", paths: []string{"a/x.go"}, slow: make(chan struct{})}
		var wg sync.WaitGroup
		for i := 0; i < 5; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, ok := c.Tree(context.Background(), h, "acme/app", "", time.Time{}); !ok {
					t.Error("not read")
				}
			}()
		}
		synctest.Wait() // all 5 wait: one in the read, the others for it
		close(h.slow)
		wg.Wait()
		if _, _, tr := h.counts(); tr != 1 {
			t.Fatalf("%d tree reads, want 1", tr)
		}
	})
}

// At most MaxTreeRepos repositories are kept, the one used longest ago
// dropped first.
func TestTreesCapRepos(t *testing.T) {
	t.Parallel()

	c, _ := clocked()
	h := &treeHost{head: "c1", paths: []string{"a/x.go"}}
	ctx := context.Background()
	for i := 0; i <= MaxTreeRepos; i++ {
		c.Tree(ctx, h, fmt.Sprintf("acme/r%d", i), "", time.Time{})
	}
	if len(c.byKey) != MaxTreeRepos {
		t.Fatalf("%d repositories kept", len(c.byKey))
	}
	_, _, before := h.counts()
	c.Tree(ctx, h, "acme/r0", "", time.Time{}) // dropped: read again
	c.Tree(ctx, h, fmt.Sprintf("acme/r%d", MaxTreeRepos), "", time.Time{})
	if _, _, after := h.counts(); after != before+1 {
		t.Fatalf("%d more tree reads, want 1", after-before)
	}
}

// The trees of a few very large repositories don't add up without end: past
// MaxTreeTotal entries the ones used longest ago go, never the one just read.
func TestTreesCapTotal(t *testing.T) {
	t.Parallel()
	var c Trees
	keep := func(repo string, n int) { c.sized(c.get(repo), n) }
	kept := func() (out []string) {
		for k := range c.byKey {
			out = append(out, k)
		}
		slices.Sort(out)
		return out
	}
	keep("acme/a", MaxTreeTotal/2)
	keep("acme/b", MaxTreeTotal/4)
	c.get("acme/a") // used again: b is now the oldest
	keep("acme/c", MaxTreeTotal/2)
	if got := kept(); !slices.Equal(got, []string{"acme/a", "acme/c"}) || c.total != MaxTreeTotal {
		t.Fatalf("kept %v, %d entries", got, c.total)
	}
	keep("acme/c", 10) // the same repository, read again
	if c.total != MaxTreeTotal/2+10 {
		t.Errorf("%d entries counted after a smaller read", c.total)
	}
	keep("acme/d", 2*MaxTreeTotal)
	if got := kept(); !slices.Equal(got, []string{"acme/d"}) {
		t.Errorf("kept %v, want only the one just read", got)
	}
	gone := &treeRepo{key: "acme/a"} // dropped while its tree was read
	c.sized(gone, 5)
	if c.total != 2*MaxTreeTotal {
		t.Errorf("%d entries counted, a dropped repository's among them", c.total)
	}
}

// At most MaxTreeEntries are kept, folders first, the rest counted.
func TestNewTreeCap(t *testing.T) {
	t.Parallel()

	var paths []string
	for i := 0; i < MaxTreeEntries+20; i++ {
		paths = append(paths, fmt.Sprintf("d%05d/f.go", i))
	}
	tr := NewTree(paths, true)
	if len(tr.Folders) != MaxTreeEntries || len(tr.Files) != 0 || tr.MoreFolders() != 20 || tr.AllFiles != MaxTreeEntries+20 || tr.Whole() {
		t.Fatalf("kept %d folders, %d files, %d more", len(tr.Folders), len(tr.Files), tr.MoreFolders())
	}
	paths = []string{"z.go", "a/b.go", "a/c/d.go", "a", "/z.go"}
	for i := 0; i < MaxTreeEntries; i++ {
		paths = append(paths, fmt.Sprintf("f%05d.go", i))
	}
	tr = NewTree(paths, true)
	// Top-level files first: the deeper a/b.go and a/c/d.go are cut.
	if strings.Join(tr.Folders, ",") != "a,a/c" || len(tr.Files) != MaxTreeEntries-2 || tr.Files[0] != "f00000.go" || tr.MoreFolders() != 0 || tr.AllFiles != MaxTreeEntries+3 {
		t.Fatalf("folders %v, %d files of %d, first %q", tr.Folders, len(tr.Files), tr.AllFiles, tr.Files[0])
	}
	if tr := NewTree([]string{"a/x.go"}, false); tr.Whole() {
		t.Error("a list cut short counts as whole")
	}
}

// #2275: a tree over the cut keeps every top-level folder (shallower
// folders first), the kept ones still sorted by name.
func TestNewTreeCutKeepsTopFolders(t *testing.T) {
	t.Parallel()

	var paths []string
	for i := 0; i < MaxTreeEntries; i++ {
		paths = append(paths, fmt.Sprintf("a/d%05d/f.go", i))
	}
	paths = append(paths, "m/x.go", "z/y/w.go", "zz.go")
	tr := NewTree(paths, true)
	if len(tr.Folders) != MaxTreeEntries || tr.MoreFolders() != 4 {
		t.Fatalf("kept %d folders, %d more", len(tr.Folders), tr.MoreFolders())
	}
	for _, top := range []string{"a", "m", "z"} {
		if _, ok := slices.BinarySearch(tr.Folders, top); !ok {
			t.Errorf("top-level folder %q dropped", top)
		}
	}
	// The deepest, last by name, are dropped first: z/y sorts after every a/d….
	if _, ok := slices.BinarySearch(tr.Folders, "z/y"); ok {
		t.Error("z/y kept over a shallower or earlier folder")
	}
	if !slices.IsSorted(tr.Folders) || !slices.IsSorted(tr.Paths()) {
		t.Error("kept folders aren't sorted by name")
	}
}

// #2299: a tree over the cut keeps the shallower files first, so a
// top-level file that sorts last by name stays over deeper ones.
func TestNewTreeCutKeepsTopFiles(t *testing.T) {
	t.Parallel()

	var paths []string
	for i := 0; i < MaxTreeEntries; i++ {
		paths = append(paths, fmt.Sprintf("a/f%05d.go", i))
	}
	paths = append(paths, "zz.go")
	tr := NewTree(paths, true)
	if strings.Join(tr.Folders, ",") != "a" || len(tr.Files) != MaxTreeEntries-1 || tr.AllFiles != MaxTreeEntries+1 {
		t.Fatalf("folders %v, %d files of %d", tr.Folders, len(tr.Files), tr.AllFiles)
	}
	if _, ok := slices.BinarySearch(tr.Files, "zz.go"); !ok {
		t.Error("top-level file zz.go cut for a deeper one")
	}
	if _, ok := slices.BinarySearch(tr.Files, fmt.Sprintf("a/f%05d.go", MaxTreeEntries-1)); ok {
		t.Error("the last deeper file by name kept over a shallower one")
	}
	if !slices.IsSorted(tr.Files) || !slices.IsSorted(tr.Paths()) {
		t.Error("kept files aren't sorted by name")
	}
}

// #1385: a push older than the head already held (late, or delivered
// again) doesn't set the head back.
func TestTreesLatePushIgnored(t *testing.T) {
	t.Parallel()

	c, _ := clocked()
	h := &treeHost{head: "c1", paths: []string{"a/x.go"}}
	c.Pushed("acme/app", "refs/heads/main", "main", "c8", t0.Add(time.Minute))
	c.Pushed("acme/app", "refs/heads/main", "main", "c7", t0) // late
	if tr, ok := c.Tree(context.Background(), h, "acme/app", "", time.Time{}); !ok || tr.Commit != "c8" {
		t.Fatalf("tree %+v %v, want c8", tr, ok)
	}
	// A head read after the push wins over the push, too.
	c2, now := clocked()
	*now = t0.Add(time.Minute)
	c2.Tree(context.Background(), h, "acme/app", "", time.Time{}) // reads c1 now
	c2.Pushed("acme/app", "refs/heads/main", "main", "c0", t0)
	if tr, _ := c2.Tree(context.Background(), h, "acme/app", "", time.Time{}); tr.Commit != "c1" {
		t.Fatalf("an older push replaced the head read: %s", tr.Commit)
	}
}

// #1431: a head read just after a push, from an answer that lagged behind
// it, doesn't win until HeadTTL: the push, ignored as older than that read,
// names another head, so the head is read again once. A late push naming
// the head held, or older than a pushed head, isn't read again.
func TestTreesLaggingReadReadAgain(t *testing.T) {
	t.Parallel()

	c, now := clocked()
	ctx := context.Background()
	h := &treeHost{head: "c1", paths: []string{"a/x.go"}}
	*now = t0.Add(time.Minute)
	c.Tree(ctx, h, "acme/app", "", time.Time{}) // lagging: c1, pushed c2 at t0
	h.head = "c2"
	c.Pushed("acme/app", "refs/heads/main", "main", "c2", t0)
	if tr, ok := c.Tree(ctx, h, "acme/app", "", time.Time{}); !ok || tr.Commit != "c2" {
		t.Fatalf("tree %+v %v, want c2 read again", tr, ok)
	}
	c.Tree(ctx, h, "acme/app", "", time.Time{})
	if _, hd, tr := h.counts(); hd != 2 || tr != 2 {
		t.Fatalf("%d head, %d tree reads, want 2 each", hd, tr)
	}
	// The same head again, late: nothing to read.
	c.Pushed("acme/app", "refs/heads/main", "main", "c2", t0)
	c.Tree(ctx, h, "acme/app", "", time.Time{})
	if _, hd, _ := h.counts(); hd != 2 {
		t.Fatalf("late push of the head held: %d head reads", hd)
	}
	// A pushed head isn't read again for an older push.
	c.Pushed("acme/app", "refs/heads/main", "main", "c3", t0.Add(2*time.Minute))
	c.Pushed("acme/app", "refs/heads/main", "main", "c9", t0.Add(90*time.Second))
	if tr, _ := c.Tree(ctx, h, "acme/app", "", time.Time{}); tr.Commit != "c3" {
		t.Fatalf("tree at %s, want the pushed c3", tr.Commit)
	}
	if _, hd, _ := h.counts(); hd != 2 {
		t.Fatalf("older push than a pushed head: %d head reads", hd)
	}
}

// #1385: a .gitattributes or CODEOWNERS that couldn't be read is read again
// after FileRetryWait, for the same head, up to maxFileReads in all; a
// missing file isn't.
func TestTreesFilesReadAgain(t *testing.T) {
	t.Parallel()

	db := &memStore{}
	now := t0
	c := withStore(db, &now)
	h := fileHost{&treeHost{head: "c1", paths: []string{"CODEOWNERS", "web/app.ts"},
		files: map[string]string{"CODEOWNERS": "/web/ @acme/web\n"}, fileFail: true}}
	ctx := context.Background()
	if got := c.Found(ctx, h, "acme/app", "", time.Time{}); got.Complete {
		t.Fatal("complete with CODEOWNERS unread")
	}
	now = now.Add(FileRetryWait / 2)
	c.Found(ctx, h, "acme/app", "", time.Time{})
	if _, _, tr := h.counts(); tr != 1 {
		t.Fatalf("read again before FileRetryWait: %d tree reads", tr)
	}
	h.mu.Lock()
	h.fileFail = false
	h.mu.Unlock()
	now = now.Add(FileRetryWait)
	if got := c.Found(ctx, h, "acme/app", "", time.Time{}); !got.Complete || got.CutShort {
		t.Fatalf("not read again: %+v", got.Found)
	}
	now = now.Add(FileRetryWait)
	c.Found(ctx, h, "acme/app", "", time.Time{})
	if _, _, tr := h.counts(); tr != 2 {
		t.Fatalf("%d tree reads, want 2 (read again once, then cached)", tr)
	}

	// Failing every time: maxFileReads in all for the head.
	now = t0
	c = withStore(&memStore{}, &now)
	h = fileHost{&treeHost{head: "c1", paths: []string{"CODEOWNERS"}, files: map[string]string{}, fileFail: true}}
	for i := 0; i < 2*maxFileReads; i++ {
		c.Found(ctx, h, "acme/app", "", time.Time{})
		now = now.Add(FileRetryWait)
	}
	if _, _, tr := h.counts(); tr != maxFileReads {
		t.Fatalf("%d tree reads, want %d", tr, maxFileReads)
	}
}

// #1385: a tree's paths are sorted once and shared.
func TestTreePaths(t *testing.T) {
	t.Parallel()

	tr := NewTree([]string{"b.go", "a/x.go", "a/b/y.go"}, true)
	want := []string{"a", "a/b", "a/b/y.go", "a/x.go", "b.go"}
	if got := tr.Paths(); !slices.Equal(got, want) {
		t.Fatalf("Paths = %v, want %v", got, want)
	}
	if first, second := tr.Paths(), tr.Paths(); &first[0] != &second[0] {
		t.Error("worked out again on every call")
	}
	lit := &Tree{Folders: []string{"z"}, Files: []string{"a.go"}}
	if got := lit.Paths(); !slices.Equal(got, []string{"a.go", "z"}) {
		t.Fatalf("a Tree made by hand: %v", got)
	}
}

// cutFileHost is a fileHost whose file reads end the caller's ctx (cancel)
// while cut is set, as an impatient caller does.
type cutFileHost struct {
	fileHost
	cut    *bool
	cancel *context.CancelFunc
}

func (h cutFileHost) ReadFile(ctx context.Context, owner, name, ref, path string) ([]byte, bool, error) {
	if *h.cut {
		(*h.cancel)()
		<-ctx.Done()
		return nil, false, ctx.Err()
	}
	return h.fileHost.ReadFile(ctx, owner, name, ref, path)
}

// #1583 item 1: a CODEOWNERS read the caller cut short doesn't use up the
// retries for the head: however many callers give up, the next one with
// time reads the files again, at once, and in full.
func TestTreesFilesCutByCallerNotCounted(t *testing.T) {
	t.Parallel()

	db := &memStore{}
	now := t0
	c := withStore(db, &now)
	cut := true
	var cancel context.CancelFunc
	h := cutFileHost{fileHost{&treeHost{head: "c1", paths: []string{"CODEOWNERS", "web/app.ts"},
		files: map[string]string{"CODEOWNERS": "/web/ @acme/web\n"}}}, &cut, &cancel}
	for i := 0; i < 2*maxFileReads; i++ {
		var ctx context.Context
		ctx, cancel = context.WithCancel(context.Background())
		if got := c.Found(ctx, h, "acme/app", "", time.Time{}); got.Complete {
			t.Fatalf("complete with CODEOWNERS cut short: %+v", got.Found)
		}
		cancel()
	}
	cut = false
	got := c.Found(context.Background(), h, "acme/app", "", time.Time{})
	if !got.Complete || got.CutShort || !has(got.Lists.Risky, "web/**", "CODEOWNERS") {
		t.Fatalf("not read again after callers gave up: %+v", got.Found)
	}
	if _, _, tr := h.counts(); tr != 2*maxFileReads+1 {
		t.Fatalf("%d tree reads, want %d", tr, 2*maxFileReads+1)
	}
	// Read in full: cached again.
	c.Found(context.Background(), h, "acme/app", "", time.Time{})
	if _, _, tr := h.counts(); tr != 2*maxFileReads+1 {
		t.Fatalf("read again after a read in full: %d tree reads", tr)
	}
}

// Cached gives the kept tree and never reads the code host or records a
// failure (#4092).
func TestTreesCached(t *testing.T) {
	t.Parallel()

	c, now := clocked()
	h := &treeHost{head: "c1", paths: []string{"a/x.go"}}
	if _, ok := c.Cached("acme/app"); ok {
		t.Fatal("a tree from nothing")
	}
	if b, hd, tr := h.counts(); b+hd+tr != 0 {
		t.Fatalf("Cached read the host: %d/%d/%d", b, hd, tr)
	}
	if _, ok := c.Tree(context.Background(), h, "acme/app", "", time.Time{}); !ok {
		t.Fatal("tree not read")
	}
	if tr, ok := c.Cached("Acme/App"); !ok || tr.Commit != "c1" {
		t.Fatalf("cached tree %+v ok %v", tr, ok)
	}
	*now = now.Add(HeadTTL)
	if _, ok := c.Cached("acme/app"); ok {
		t.Fatal("a tree kept past HeadTTL")
	}
	if b, hd, tr := h.counts(); b != 1 || hd != 1 || tr != 1 {
		t.Fatalf("%d/%d/%d reads, want 1 each", b, hd, tr)
	}
}

// Cached for a repository with no entry makes none and drops no other
// repository's tree, even with the cache full.
func TestTreesCachedMakesNoEntry(t *testing.T) {
	t.Parallel()

	c, _ := clocked()
	h := &treeHost{head: "c1", paths: []string{"a/x.go"}}
	ctx := context.Background()
	for i := 0; i < MaxTreeRepos; i++ {
		c.Tree(ctx, h, fmt.Sprintf("acme/r%d", i), "", time.Time{})
	}
	if _, ok := c.Cached("acme/new"); ok {
		t.Fatal("a tree from nothing")
	}
	if len(c.byKey) != MaxTreeRepos {
		t.Fatalf("%d repositories kept, want %d", len(c.byKey), MaxTreeRepos)
	}
	if _, ok := c.byKey["acme/new"]; ok {
		t.Fatal("Cached made an entry")
	}
	for i := 0; i < MaxTreeRepos; i++ {
		if tr, ok := c.Cached(fmt.Sprintf("acme/r%d", i)); !ok || tr.Commit != "c1" {
			t.Fatalf("acme/r%d lost its tree", i)
		}
	}
}

// ReadFound reads once through any TreeReader, at the places the host
// names for CODEOWNERS, and keeps nothing: a tree that can't be read gives
// none.
func TestReadFoundThroughAnyReader(t *testing.T) {
	t.Parallel()
	h := fileHost{&treeHost{head: "c1",
		paths: []string{"web/app.ts", "docs/OWNERS-FILE", "api/gen.go", ".gitattributes"},
		files: map[string]string{".gitattributes": "api/gen.go linguist-generated\n"}}}
	got := ReadFound(context.Background(), h, []string{"docs/OWNERS-FILE"}, "group/sub/app")
	if !got.Saved || got.CantRead || !has(got.Lists.Generated, "api/gen.go", ".gitattributes") {
		t.Fatalf("found %+v", got)
	}
	if !slices.Contains(h.fileReads, "docs/OWNERS-FILE") || slices.Contains(h.fileReads, "CODEOWNERS") {
		t.Errorf("read %v; want only the host's CODEOWNERS place", h.fileReads)
	}
	down := ReadFound(context.Background(), &treeHost{fail: true}, nil, "group/app")
	if !down.CantRead || len(down.Lists.Generated)+len(down.Lists.Risky) != 0 {
		t.Errorf("an unreadable tree gave %+v; want none", down)
	}
}
