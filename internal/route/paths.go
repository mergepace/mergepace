package route

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/match"
)

// Checking a task's Paths against the repository's files, so a path that
// names nothing (a typo, a folder that was renamed) is pointed out when the
// task is handed out, instead of protecting nothing without a word.

// FileLister is the optional part of a Source that reads the repository's
// files at its default branch: the router checks task paths with it, and
// the Rules page's folder picker and risky-files count read it (ui design,
// "Rules and settings without typing", Pickers). A Source without it warns
// about no paths.
type FileLister interface {
	// BranchHead is the commit at the tip of branch.
	BranchHead(ctx context.Context, owner, name, branch string) (string, error)
	// TreePaths lists every path at commit (files and folders); complete is
	// false when the host cut the list short.
	TreePaths(ctx context.Context, owner, name, commit string) (paths []string, complete bool, err error)
}

// Words a person reads when paths need a look.
const (
	noPathsLine   = "This task has no Paths line, so Mergepace can't keep other agents off its files."
	unmatchedText = "%d of this task's paths %s no file yet (listed in unmatched_paths). If the task creates them, that's fine; otherwise ask for the issue to be corrected."
)

// maxTrees bounds how many repositories' generations are kept (repoTree).
const maxTrees = 200

// repoTree is what the router keeps per repository (lower case) for its
// file list: the repository's generation (see Invalidate) when its head was
// last asked for, so a webhook makes the next check read the head again.
// Under the key "" it keeps the tree cache itself (TreeCache).
type repoTree struct {
	at     time.Time // when the head was last asked for
	gen    uint64
	shared *codehost.Trees // only under the key ""
}

// TreeCache is the cache of each repository's default-branch tree the
// router reads, made on first use. The pages read the same one, so the code
// host is asked once per head for both (ShareTrees).
func (r *Router) TreeCache() *codehost.Trees {
	return r.ShareTrees(nil)
}

// ShareTrees makes t the router's tree cache, unless it has one already,
// and returns the one in force: the first cache offered wins. nil only
// asks (and makes one when there is none).
func (r *Router) ShareTrees(t *codehost.Trees) *codehost.Trees {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c := r.trees[""].shared; c != nil {
		return c
	}
	if t == nil {
		t = &codehost.Trees{}
	}
	if t.Now == nil {
		t.Now = r.now
	}
	if r.trees == nil {
		r.trees = map[string]repoTree{}
	}
	r.trees[""] = repoTree{shared: t}
	return t
}

// listerTrees reads trees through a FileLister for the tree cache: the
// router knows the default branch, and files are read when the lister can.
type listerTrees struct {
	FileLister
	branch string
}

func (l listerTrees) DefaultBranch(context.Context, string, string) (string, error) {
	if l.branch == "" {
		return "", errors.New("default branch not known")
	}
	return l.branch, nil
}

func (l listerTrees) ReadFile(ctx context.Context, owner, name, ref, path string) ([]byte, bool, error) {
	if f, ok := l.FileLister.(codehost.FileReader); ok {
		return f.ReadFile(ctx, owner, name, ref, path)
	}
	return nil, false, errors.New("this code host can't read files")
}

// CodeownersPaths passes on where the lister reads CODEOWNERS from, when
// it says (nil: the default places, codehost.Codeowners).
func (l listerTrees) CodeownersPaths() []string {
	if cr, ok := l.FileLister.(codehost.CodeownersReader); ok {
		return cr.CodeownersPaths()
	}
	return nil
}

// treeFor is repo's file list at the head of branch, read again only when
// the head moves. The head itself is read at most once per task-list
// lifetime (taskTTL) unless a webhook says the repository changed. ok is
// false when the list can't be used (no lister, a read failed, or the host
// or the cache's cap cut it short): then nothing should be warned about.
// paths are the folders and files, sorted, shared with the cache: callers
// must not change them.
func (r *Router) treeFor(ctx context.Context, repo, branch string) (paths []string, ok bool) {
	lister, _ := r.SrcOf(repo).(FileLister)
	if lister == nil || branch == "" {
		return nil, false
	}
	key := strings.ToLower(repo)
	now := r.now()
	r.mu.Lock()
	c, seen := r.trees[key]
	gen := r.gen[key]
	r.mu.Unlock()
	headAfter := now.Add(-r.taskTTL())
	if !seen || c.gen != gen {
		headAfter = now // a webhook since: ask for the head again
	}
	// The file tree only checks task paths: it pauses first when the
	// git host's budget runs low (#573), and tasks are listed without it.
	ctx = integration.WithPriority(ctx, integration.Background)
	t, ok := r.TreeCache().Tree(ctx, listerTrees{FileLister: lister, branch: branch}, repo, branch, headAfter)
	if !ok {
		return nil, false
	}
	r.mu.Lock()
	if r.trees == nil {
		r.trees = map[string]repoTree{}
	}
	if _, ok := r.trees[key]; !ok && len(r.trees) > maxTrees { // "" holds the cache
		oldest := ""
		for k, v := range r.trees {
			if k != "" && (oldest == "" || v.at.Before(r.trees[oldest].at)) {
				oldest = k
			}
		}
		delete(r.trees, oldest)
	}
	if !seen || c.gen != gen || !c.at.After(headAfter) {
		r.trees[key] = repoTree{at: now, gen: gen}
	}
	r.mu.Unlock()
	if !t.Whole() {
		return nil, false
	}
	return t.Paths(), true // sorted once per tree, shared: read only
}

// unmatched returns the entries of paths that match no file or folder in
// files (sorted). A plain entry matches a path with that name ("docs/" and
// "docs" both match the folder docs); a glob matches when it matches at
// least one path.
func unmatched(paths, files []string) []string {
	var out []string
	for _, p := range paths {
		if !matchesSome(p, files) {
			out = append(out, p)
		}
	}
	return out
}

func matchesSome(entry string, files []string) bool {
	entry = strings.TrimSuffix(entry, "/")
	if entry == "" {
		return true
	}
	if !strings.ContainsAny(entry, "*?[") {
		i := sort.SearchStrings(files, entry)
		return i < len(files) && files[i] == entry
	}
	// Only paths that start with the glob's fixed folders can match it.
	prefix := ""
	if segs := strings.Split(entry, "/"); len(segs) > 1 {
		var fixed []string
		for _, s := range segs[:len(segs)-1] {
			if strings.ContainsAny(s, "*?[") {
				break
			}
			fixed = append(fixed, s)
		}
		if len(fixed) > 0 {
			prefix = strings.Join(fixed, "/") + "/"
		}
	}
	for i := sort.SearchStrings(files, prefix); i < len(files) && strings.HasPrefix(files[i], prefix); i++ {
		if match.Glob(entry, files[i]) {
			return true
		}
	}
	return false
}

// pathsNote is what to add to the answer for a task handed out with paths:
// the no-Paths sentence when there are none, the entries that match no
// file when some don't, or nothing. unmatchedOut lists those entries.
func (r *Router) pathsNote(ctx context.Context, repo string, snap *snapshot, paths []string) (note string, unmatchedOut []string) {
	if len(paths) == 0 {
		return noPathsLine, nil
	}
	files, ok := r.treeFor(ctx, repo, snap.branch)
	if !ok {
		return "", nil
	}
	missing := unmatched(paths, files)
	if len(missing) == 0 {
		return "", nil
	}
	verb := "match"
	if len(missing) == 1 {
		verb = "matches"
	}
	return fmt.Sprintf(unmatchedText, len(missing), verb), missing
}

// withPathsNote adds pathsNote to a granted task's answer, unless the
// answer says it already.
func (r *Router) withPathsNote(ctx context.Context, repo string, snap *snapshot, res Result) Result {
	if res.Status != Assigned || res.Task == nil || res.Lease == nil || res.Task.Ref == FixMainRef {
		return res // the fix-main task holds no files on purpose
	}
	note, missing := r.pathsNote(ctx, repo, snap, res.Task.Paths)
	if note == "" || strings.Contains(res.Reason, note) {
		return res
	}
	res.Reason = strings.TrimSpace(res.Reason + " " + note)
	res.Unmatched = missing
	return res
}
