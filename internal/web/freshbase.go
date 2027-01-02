package web

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/checkmsg"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// Merge only on a fresh base (#3757). A pull request's CI may have run on
// its head alone (CI on push) or on its head merged with the base branch as
// it was then: Mergepace can't tell which, for any CI, so it counts the
// stricter, the head alone (#3807). What the tests saw of the base branch
// is then the merge base of the head and the base branch. When the base
// branch has commits since that the head doesn't, and they change a folder
// the pull request changes too, two pull requests that each passed alone
// can break the branch together. So before an allowed pull request merges
// (can_merge, the merge rules check and Mergepace's own merge):
//
//   - the head has every commit of the base branch: it merges;
//   - it hasn't, and the commits it lacks change none of its folders: it
//     merges;
//   - they change one of its folders, or what they change can't be read
//     in full: it waits for CI on the merged result (the branch updated
//     with the base branch, which makes a new head on the new base);
//   - another pull request changing one of its folders was let through, by
//     any server copy, in the last freshPassFor and hasn't merged yet: it
//     waits for that one, so two pull requests in one folder never merge
//     inside one CI cycle. The passes are saved in the database
//     (Server.FreshPasses) and taken under the repository's lock, so two
//     copies or a restart never let both through; while they can't be
//     read, it waits (fail closed).
//
// "Folder" is the file's directory (a Go package); testdata belongs to
// its package, a file at the top level (go.mod, package.json) counts as
// changing every folder. Markdown files and images count for none, unless a
// folder they sit in holds another kind of file (docsFacts, #4055). A file
// surely added directly in a folder the repository lists as one whose new
// files stand alone counts for none either (standaloneFolders, #498). A
// change in one of the folders the repository lists as belonging together
// counts as a change in all of them (linkedFolders, #920).
// The fix for main isn't held (as for the rest of the brake). Nothing is
// written to the repository: the answer says to update the branch. The
// holds, and notes that a head was let through, are saved with the passes,
// so no copy and no restart reads what changed again to know them (#4006).

const (
	// freshPassFor is how long a pull request let through holds the
	// others in its folders while it hasn't merged: about one CI cycle.
	freshPassFor = 10 * time.Minute
	// freshPerRepoMax bounds the passes kept for one repository.
	freshPerRepoMax = 200
	// freshNamed is how many of the new commits an answer names.
	freshNamed = 5
	// freshReadFor bounds reading what changed on the base branch.
	freshReadFor = 20 * time.Second
	// freshKeptFor is how long a saved pass, hold or note is kept after
	// its last write (Server.FreshPasses); one gone is worked out again
	// with one read.
	freshKeptFor = 24 * time.Hour
	// freshSavedFor bounds reading or saving them in the database.
	freshSavedFor = 5 * time.Second
)

// freshReposMax bounds how many repositories the passes, holds and "next
// to merge" slots kept in memory cover. A variable only so a test can
// lower it; at the cap one repository is dropped, never the whole map.
var freshReposMax = 5000

// freshPass is a pull request the fresh-base rule let through, with its
// folders (all: it changes every folder), and when.
type freshPass struct {
	pr   int
	dirs []string
	all  bool
	at   time.Time
}

// baseMoved is what changed on the base branch since the merge base of a
// pull request's head, as read for the rule.
type baseMoved struct {
	// read: it could be read; nothing else counts otherwise.
	read bool
	// ahead: how many commits the branch has that the head hasn't.
	ahead int
	// commits: those commits (some of them on a long gap), oldest first.
	commits []string
	// files: the paths they change. complete is false when that list may
	// be cut short, or the answer can't be told apart: then any folder may
	// have changed.
	files    []string
	complete bool
	// docs says which Markdown files and images among files count as a
	// change (docsFacts); nil when none of them is a doc.
	docs *docsFacts
	// linked are the folders that belong together (linkedFolders): a
	// change in one counts for all of them.
	linked mergerule.Linked
}

// freshVerdict is freshBase's answer.
type freshVerdict struct {
	// wait: don't merge yet. unknown: because what changed couldn't be
	// told (then commits and dirs may be empty).
	wait, unknown bool
	// commits: the base branch's new commits, named in the answer, of
	// ahead in all.
	commits []string
	ahead   int
	// dirs: the folders both change; nil with all when every one counts
	// (a top-level file, or a list that may be cut short).
	dirs []string
	all  bool
}

// freshBase is the rule: given the pull request's head, what changed on
// the base branch since its merge base (moved) and the folders the pull
// request changes (prDirs; prAll: every folder), may it merge now, or
// must it wait for CI on the merged result? Anything it can't tell
// waits (fail closed).
func freshBase(head string, moved baseMoved, prDirs []string, prAll bool) freshVerdict {
	if head == "" || !moved.read {
		return freshVerdict{wait: true, unknown: true}
	}
	if moved.ahead == 0 && moved.complete {
		return freshVerdict{} // the branch hasn't moved
	}
	v := freshVerdict{commits: moved.commits, ahead: max(moved.ahead, len(moved.commits))}
	if !moved.complete {
		v.wait, v.all = true, true
		return v
	}
	mDirs, mAll := changedDirsWith(moved.files, moved.docs)
	mDirs, mAll = widenLinked(moved.linked, moved.files, mDirs, mAll)
	v.dirs, v.all = overlapDirs(mDirs, mAll, prDirs, prAll)
	v.wait = v.all || len(v.dirs) > 0
	return v
}

// changedDirs is the folders files change, sorted, each once; all is true
// when one of them is at the top level and so counts for every folder.
// Markdown files and images change none.
func changedDirs(files []string) (dirs []string, all bool) {
	return changedDirsWith(files, nil)
}

// changedDirsWith is changedDirs where docs says which Markdown files and
// images still change their folder (nil: none does).
func changedDirsWith(files []string, docs *docsFacts) (dirs []string, all bool) {
	for _, f := range files {
		f = strings.TrimPrefix(f, "/")
		if f == "" || (route.DocsOnly(f) && !docs.counts(f)) {
			continue
		}
		d, top := route.FileFolder(f)
		if top {
			all = true
			continue
		}
		if !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	slices.Sort(dirs)
	return dirs, all
}

// docsFacts says when a Markdown file or an image is more than docs (#4055):
// where a folder it sits in holds any other kind of file, the folder may be a
// package that embeds it (or a test reads it), so a change to it can break a
// build or a test. Read from the repository's file list, kept once per head
// of the default branch (the tree cache); no list of languages.
type docsFacts struct {
	// codeDirs are the folders (below the root) that hold a file that
	// isn't a doc.
	codeDirs map[string]bool
	// unknown: the file list couldn't be read in full, so every doc counts
	// (fail closed).
	unknown bool
}

// docsFactsOf is the facts for a repository's files; paths are the files
// kept, whole is false when the list may be cut short.
func docsFactsOf(paths []string, whole bool) *docsFacts {
	d := &docsFacts{codeDirs: map[string]bool{}, unknown: !whole}
	for _, f := range paths {
		if dir := path.Dir(f); dir != "." && !route.DocsOnly(f) {
			d.codeDirs[dir] = true
		}
	}
	return d
}

// counts says whether a change to the doc file changes its folder.
func (d *docsFacts) counts(file string) bool {
	if d == nil {
		return false
	}
	if d.unknown {
		return true
	}
	for dir := path.Dir(file); dir != "."; dir = path.Dir(dir) {
		if d.codeDirs[dir] {
			return true
		}
	}
	return false
}

// overlapDirs is the folders two lists of changed folders share; all when
// one side changes every folder and the other changes any.
func overlapDirs(a []string, aAll bool, b []string, bAll bool) (dirs []string, all bool) {
	if (aAll && (bAll || len(b) > 0)) || (bAll && len(a) > 0) {
		return nil, true
	}
	for _, d := range a {
		if slices.Contains(b, d) {
			dirs = append(dirs, d)
		}
	}
	return dirs, false
}

// readBaseMoved reads what changed on branch in repo since its merge base
// with head (the pull request's head), through the git host's compare of
// head with branch: the commits on branch that head hasn't, and the files
// they change. It never starts from the pull request's base commit, which
// tests on push never saw (#3807).
//
// alone are the folders whose new files stand alone: a file the branch adds
// there is left out.
func (s *Server) readBaseMoved(ctx context.Context, repo, head, branch string, alone []string) baseMoved {
	if head == "" || branch == "" {
		return baseMoved{}
	}
	owner, name, _ := strings.Cut(repo, "/")
	c, err := pullReads(s, repo).CompareCommits(ctx, owner, name, head, branch)
	if err != nil {
		if s.mergeLogLimits().brake.allow(repo, s.Now()) {
			s.Log.Warn("fresh base: couldn't read what changed on the base branch; merges that need it wait", "repo", repo, "head", head12(head), "err", err)
		}
		return baseMoved{}
	}
	m := baseMoved{read: true, ahead: c.AheadBy, commits: c.Commits, files: c.Files, complete: c.FilesComplete}
	switch c.Status {
	case "identical", "behind":
		// The head has every commit of the branch.
		m.ahead, m.commits, m.files = 0, nil, nil
	case "ahead", "diverged":
		// The branch has commits the head hasn't ("diverged": and the
		// head has its own, as a pull request does).
	default:
		m.complete = false // can't be told: any folder may have changed
	}
	if m.complete {
		m.files = mergerule.WithoutStandalone(m.files, c.Added, alone)
		m.docs = s.docsFactsFor(ctx, repo, m.files)
	}
	return m
}

// standaloneFolders are the folders whose new files stand alone in repo now
// (merging.standalone_folders, #498), as the levels above allow
// (mergeHold.standalone): none when the settings can't be read (fail
// closed). With none set, nothing above is read.
func standaloneFolders(ctx context.Context, s *Server, repo string) []string {
	cfg, err := s.repoConfigSaved(ctx, repo)
	if settingsStop(err) || len(cfg.Merging.StandaloneFolders) == 0 {
		return nil
	}
	return s.mergeHoldOf(ctx, repo).standalone(cfg.Merging.StandaloneFolders, serverStandalone(s))
}

// linkedFolders are the folders that belong together in repo now
// (merging.linked_folders, #920), as the levels above allow
// (mergeHold.linked): every folder when the settings or the levels can't be
// read (fail closed). With none set here or on the server, nothing above is
// read.
func linkedFolders(ctx context.Context, s *Server, repo string) mergerule.Linked {
	cfg, err := s.repoConfigSaved(ctx, repo)
	if settingsStop(err) {
		return mergerule.LinkedEvery()
	}
	server := serverLinked(s)
	if len(cfg.Merging.LinkedFolders) == 0 && len(server) == 0 {
		return mergerule.Linked{}
	}
	return s.mergeHoldOf(ctx, repo).linked(cfg.Merging.LinkedFolders, server)
}

// widenLinked is dirs, the folders files change (all: every folder), with
// the folders of every group in linked that one of them changes: only a
// file that counts for its folder (in dirs: not a doc that changes none,
// nor a new file that stands alone) counts for its group.
func widenLinked(linked mergerule.Linked, files, dirs []string, all bool) ([]string, bool) {
	var counted []string
	for _, f := range files {
		if d, top := route.FileFolder(strings.TrimPrefix(f, "/")); !top && slices.Contains(dirs, d) {
			counted = append(counted, f)
		}
	}
	return linked.Widen(counted, dirs, all)
}

// freshMoved is what freshBase needs for ans, read now: what changed on its
// base branch (with the folders that stand alone left out and those that
// belong together joined), and ans's own folders worked out the same way.
func freshMoved(ctx context.Context, s *Server, ans *mergeAnswer) baseMoved {
	alone := standaloneFolders(ctx, s, ans.Repo)
	moved := s.readBaseMoved(ctx, ans.Repo, ans.Head, ans.base, alone)
	leaveOutStandalone(ctx, s, ans, alone)
	moved.linked = linkedFolders(ctx, s, ans.Repo)
	if ans.hasFacts {
		ans.dirs, ans.dirsAll = widenLinked(moved.linked, ans.facts.Files, ans.dirs, ans.dirsAll)
	}
	return moved
}

// leaveOutStandalone works out ans's folders again without the files the
// pull request surely adds in the folders alone. The code host is asked
// which files are new only when one sits in such a folder; when that can't
// be told in full, ans keeps every folder (fail closed).
func leaveOutStandalone(ctx context.Context, s *Server, ans *mergeAnswer, alone []string) {
	f := ans.facts
	if !ans.hasFacts || ans.cut || f.Partial || len(f.Submodules) > 0 || ans.base == "" || !mergerule.AnyInStandalone(f.Files, alone) {
		return
	}
	owner, name, _ := strings.Cut(ans.Repo, "/")
	c, err := pullReads(s, ans.Repo).CompareCommits(ctx, owner, name, ans.base, ans.Head)
	if err != nil {
		if s.mergeLogLimits().brake.allow(ans.Repo, s.Now()) {
			s.Log.Warn("fresh base: couldn't read which files a pull request adds; they count for their folders", "repo", ans.Repo, "pr", ans.PR, "err", err)
		}
		return
	}
	if !c.FilesComplete {
		return
	}
	files := mergerule.WithoutStandalone(f.Files, c.Added, alone)
	ans.dirs, ans.dirsAll = prDirs(files, false, nil, s.docsFactsFor(ctx, ans.Repo, files))
}

// docsFactsFor is the docsFacts for files changed in repo: nil when none
// of them is a doc (nothing is read), else from the file list of the
// default branch (cached per head, not per decision); a list that can't be
// read counts every doc as a change (fail closed).
func (s *Server) docsFactsFor(ctx context.Context, repo string, files []string) *docsFacts {
	if !slices.ContainsFunc(files, route.DocsOnly) {
		return nil
	}
	if t, ok := s.pickerTree(ctx, repo); ok {
		return docsFactsOf(t.Files, t.Whole())
	}
	return &docsFacts{unknown: true}
}

// freshHold holds an allowed answer whose base branch moved under it
// (freshBase), or that another pull request in its folders goes before
// (freshTake). It reports whether it held ans; then ans.brake is the
// check's title. The fix for main isn't held, and without a git host
// nothing is read and nothing held. A repository whose rules in force turn
// it off (merge.fresh_base: false, #3764) isn't held either; rules that
// can't be read keep it on (fail closed).
func (s *Server) freshHold(ans *mergeAnswer, paused bool) (held bool) {
	folderWait := false
	defer func() {
		if !folderWait {
			// Decided again without a folder wait: one going on ended
			// (flowfacts.go, #6464).
			s.noteFolderWaitEnd(ans.Repo, ans.PR)
		}
	}()
	if ans.Head == "" || ans.fixMain || s.GitHub == nil {
		return false
	}
	if !ans.Allowed {
		// Not "may merge" any more: a pass it held frees its folders (#1804).
		freshEnded(s, ans.Repo, ans.PR, s.Now())
		return false
	}
	if s.trainLandingPull(ans.Repo, ans.PR, ans.Head) {
		// In the green merge train this copy lands now, on this head: the
		// train's CI tested it on the base branch, so its check passes and
		// it merges (landPull, #5870).
		s.noteFreshChecked(ans.Repo, ans.PR, ans.Head)
		return false
	}
	ctx, cancel := context.WithTimeout(integration.WithCaller(context.Background(), "merge check"), freshReadFor)
	if !s.freshBaseOn(ctx, ans.Repo) {
		cancel()
		// A hold saved before it was turned off ends with it, so Stuck and
		// the dispatcher no longer act on it.
		s.noteFreshChecked(ans.Repo, ans.PR, ans.Head)
		return false
	}
	moved := freshMoved(ctx, s, ans)
	cancel()
	v := freshBase(ans.Head, moved, ans.dirs, ans.dirsAll)
	if v.wait {
		// It can't merge on this head now: a pass it held frees its
		// folders (#1804).
		freshEnded(s, ans.Repo, ans.PR, s.Now())
		title, why, needs := freshWords(v, ans.base, hostInfo(s.Router, ans.Repo))
		ans.hold = checkmsg.FreshBase(v.unknown, ans.base, foldersText(v.dirs, v.all), len(v.dirs) == 0 && v.all)
		moved := !v.unknown
		if moved {
			// In the running merge train on this head: the train's tests
			// cover the moved base branch, so no branch update (#5870).
			title, why, needs, moved = s.trainHoldWords(ans, title, why, needs)
		}
		ans.brake = title
		holdAnswerBy(ans, why, needs, paused, s.mergesItselfFor(ans))
		s.noteFreshHeld(ans, title, why, needs, moved)
		if v.unknown {
			s.trainNoteHeld(ans.Repo, ans.PR, ans.Head, "") // a train can't settle what can't be read
		} else {
			s.trainNoteHeld(ans.Repo, ans.PR, ans.Head, title)
		}
		if v.unknown {
			// No event says when it can be read again: looked at again
			// soon (brakeRecheck). A moved branch waits for a push.
			s.noteHeld(ans.Repo, ans.PR)
		}
		return true
	}
	other, dirs, all, err := s.freshTake(ans.Repo, ans.PR, ans.dirs, ans.dirsAll)
	if err != nil {
		// Which pull requests went first can't be read: it waits (fail
		// closed), and is looked at again soon.
		if s.mergeLogLimits().brake.allow(ans.Repo, s.Now()) {
			s.Log.Warn("fresh base: couldn't read the pull requests let through lately; merges wait", "repo", ans.Repo, "err", err)
		}
		ans.brake = "Waiting: can't tell yet whether another pull request goes first"
		why := "Mergepace couldn't read which pull requests changing the same folders it let through lately, so it doesn't merge until it can."
		needs := "Nothing to do: Mergepace reads it again within a minute."
		ans.hold = checkmsg.FreshUnread
		if errors.Is(err, store.ErrFreshFull) {
			// Too many let through lately to note one more: it waits
			// rather than going through unnoted (#4511).
			why = fmt.Sprintf("Mergepace let through %d pull requests in this repository in the last %d minutes and keeps track of no more, so this one waits until one of them merges or its turn ends.", store.MaxFreshPerRepo, int(freshPassFor/time.Minute))
			needs = "Nothing to do: Mergepace looks again within a minute."
			ans.hold = checkmsg.FreshFull(store.MaxFreshPerRepo, freshPassFor)
		}
		holdAnswerBy(ans, why, needs, paused, s.mergesItselfFor(ans))
		s.noteFreshHeld(ans, ans.brake, why, needs, false)
		s.noteHeld(ans.Repo, ans.PR)
		return true
	}
	if other > 0 {
		title := fmt.Sprintf("Waiting: #%d merges first", other)
		why := fmt.Sprintf("#%d changes the same %s and may merge now, so this one waits for it: two pull requests in one folder never merge on the same tests.", other, foldersText(dirs, all))
		needs := fmt.Sprintf("Nothing to do yet: once #%d merges, update this branch with %s so CI runs on the result.", other, branchName(ans.base))
		ans.hold = checkmsg.FreshFirst(other, foldersText(dirs, all))
		title, why, needs, _ = s.trainHoldWords(ans, title, why, needs)
		ans.brake = title
		holdAnswerBy(ans, why, needs, paused, s.mergesItselfFor(ans))
		s.noteFreshHeld(ans, ans.brake, why, needs, false)
		s.noteHeld(ans.Repo, ans.PR)
		s.trainNoteHeld(ans.Repo, ans.PR, ans.Head, title)
		folderWait = true
		s.noteFolderWait(ans.Repo, ans.PR, ans.Head, other, dirs, all)
		return true
	}
	s.noteFreshChecked(ans.Repo, ans.PR, ans.Head)
	s.trainNoteHeld(ans.Repo, ans.PR, ans.Head, "")
	return false
}

// freshBaseOn says whether the fresh-base rule applies to repo: off only
// when the rules in force say merge.fresh_base: false; on when they can't
// be read.
func (s *Server) freshBaseOn(ctx context.Context, repo string) bool {
	return freshBaseInForce(s.policyChecked(ctx, repo))
}

// freshBaseInForce is freshBaseOn for policyChecked's answer: an error
// that stops the settings keeps it on, whatever policy says.
func freshBaseInForce(policy mergerule.Policy, err error) bool {
	return settingsStop(err) || policy.FreshBaseOn()
}

// freshHeldRec is a hold by the fresh-base rule: the head it holds, the
// check's title, the hold's why and what it needs, and since when this
// head has been held with this title.
type freshHeldRec struct {
	head, title, why, needs string
	since                   time.Time
	// moved: the base branch moved under the pull request in its folders
	// (not a wait for another pull request, nor for a read): updating its
	// branch is the fix, so the dispatcher starts a builder for it (#3806).
	moved bool
	// behind is the pull request holding the "next to merge" slot while
	// this one waits for it (0: the hold has no holder). Set by
	// freshHeldSeen, never saved: the slot's holder is read from saved
	// facts each time (#5808).
	behind int
	// checked: no hold, only a note that this copy worked the rule out
	// for head (freshHold let it through), so the dispatcher doesn't read
	// the base branch again for it (freshMovedAgain, #4006).
	checked bool
}

// noteFreshHeld remembers that ans is held, with the hold's words, so Stuck
// says the same thing the check does (freshHeldOf) instead of "could be
// merged". The time it began is kept while the same head stays held with
// the same title. It is saved too (Server.FreshPasses), so every copy and
// a restart know it; then since is the saved one.
func (s *Server) noteFreshHeld(ans *mergeAnswer, title, why, needs string, moved bool) {
	saved, ok := s.saveFreshRec(ans.Repo, store.FreshHold{PR: ans.PR, Head: ans.Head, Held: true, Moved: moved, Title: title, Why: why, Needs: needs})
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	prs := q.brakeLocked().freshPRsLocked(ans.Repo)
	old, had := prs[ans.PR]
	if !had && len(prs) >= freshPerRepoMax && !dropFreshChecked(prs) {
		return
	}
	if old.checked {
		had = false // a note, not a hold: the hold starts now
	}
	since := s.Now()
	switch {
	case ok:
		since = saved
	case had && old.head == ans.Head && old.title == title:
		since = old.since
	}
	prs[ans.PR] = freshHeldRec{head: ans.Head, title: title, why: why, needs: needs, since: since, moved: moved}
}

// freshHeldOf is the fresh-base hold on head of pr in repo, if the last
// check held it, on this copy or any other (freshRec), for the dispatcher:
// a saved wait read here is looked at again soon on this copy.
func (s *Server) freshHeldOf(repo string, pr int, head string) (freshHeldRec, bool) {
	r, ok := s.freshRec(repo, pr, head, true)
	return r, ok && !r.checked
}

// freshHeldSeen is freshHeldOf for a page (Stuck): it only reads, so a
// page view never adds a look again at the git host (#4511).
//
// While another pull request holds the repository's "next to merge" slot,
// a hold because the base branch moved says it waits for that one (#5117).
func (s *Server) freshHeldSeen(repo string, pr int, head string) (freshHeldRec, bool) {
	r, ok := s.freshRec(repo, pr, head, false)
	if !ok || r.checked {
		return r, false
	}
	if r.moved {
		if n := s.nextToMergeSeen(repo); n > 0 && n != pr {
			r.behind = n
			r.why, r.needs = nextToMergeWords(n)
			if w := s.nextHolderWaits(repo, n); w != "" {
				r.why, r.needs = nextToMergeStalledWords(n, w)
			} else if s.nextHolderTesting(repo, n) {
				r.why, r.needs = nextToMergeTestingWords(n)
			} else if pastMergeWait(r.since, s.Now(), s.mergeWait(repo)) {
				r.why, r.needs = nextToMergeLateWords(n)
			}
		}
	}
	return r, true
}

// noteFreshChecked forgets any hold of pr and notes that the fresh-base
// rule let head through (freshHeldRec.checked), on this copy and saved.
func (s *Server) noteFreshChecked(repo string, pr int, head string) {
	s.saveFreshRec(repo, store.FreshHold{PR: pr, Head: head})
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	prs := q.brakeLocked().freshPRsLocked(repo)
	if _, had := prs[pr]; !had && len(prs) >= freshPerRepoMax && !dropFreshChecked(prs) {
		delete(prs, pr)
		return
	}
	prs[pr] = freshHeldRec{head: head, checked: true}
}

// freshPRsLocked is repo's fresh-base answers in memory, made on first
// use (at most freshReposMax repositories); the check queue's lock is
// held.
func (b *brakeState) freshPRsLocked(repo string) map[int]freshHeldRec {
	k := strings.ToLower(repo)
	prs, ok := b.freshHeld[k]
	if !ok {
		for len(b.freshHeld) >= freshReposMax {
			if !dropOldest(b.freshHeld, freshHeldNewest) {
				break
			}
		}
		prs = map[int]freshHeldRec{}
		b.freshHeld[k] = prs
	}
	return prs
}

// dropOldest drops the entry of m whose time (at) is oldest, the lowest
// key breaking a tie, so at a cap the others keep what they hold. false
// when m is empty.
func dropOldest[V any](m map[string]V, at func(V) time.Time) bool {
	var oldest string
	var oldestAt time.Time
	found := false
	for k, v := range m {
		t := at(v)
		if !found || t.Before(oldestAt) || (t.Equal(oldestAt) && k < oldest) {
			oldest, oldestAt, found = k, t, true
		}
	}
	if found {
		delete(m, oldest)
	}
	return found
}

// freshHeldNewest is the time of the newest record of one repository's
// fresh-base answers (the zero time when it has none, so it counts oldest).
func freshHeldNewest(prs map[int]freshHeldRec) time.Time {
	var newest time.Time
	for _, r := range prs {
		if r.since.After(newest) {
			newest = r.since
		}
	}
	return newest
}

// freshPassesNewest is the time of the newest pass of one repository (the
// zero time when it has none, so it counts oldest).
func freshPassesNewest(ps []freshPass) time.Time {
	var newest time.Time
	for _, p := range ps {
		if p.at.After(newest) {
			newest = p.at
		}
	}
	return newest
}

// saveFreshRec saves the fresh-base answer h for repo (Server.FreshPasses)
// and returns since when h is held as saved; ok is false without a
// database or when it couldn't be saved (this copy still remembers it).
func (s *Server) saveFreshRec(repo string, h store.FreshHold) (since time.Time, ok bool) {
	if s.FreshPasses == nil {
		return time.Time{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), freshSavedFor)
	defer cancel()
	now := s.Now()
	since, err := s.FreshPasses.NoteFreshHold(ctx, repo, h, now, now.Add(-freshKeptFor))
	if err != nil {
		if s.mergeLogLimits().brake.allow(repo, now) {
			s.Log.Warn("fresh base: couldn't save a pull request's hold; other server copies read what changed again", "repo", repo, "pr", h.PR, "err", err)
		}
		return time.Time{}, false
	}
	return since, true
}

// freshRec is the fresh-base answer for head of pr in repo: this copy's,
// or else the one any copy saved (Server.FreshPasses). ok is false when
// none is known for head, or the saved ones can't be read: then the
// dispatcher works it out again (freshMovedAgain), and a merge always
// does (freshHold). With recheck (the dispatcher), a saved answer is kept
// in memory once read, and a saved hold that only waits (for a read, or
// for another pull request) is looked at again soon on this copy too
// (noteHeld), as on the copy that made it: no event may come to end it,
// and a restart forgot that copy's note. Without (a page) it is only read:
// kept in memory, the dispatcher would find it there and never note it.
func (s *Server) freshRec(repo string, pr int, head string, recheck bool) (freshHeldRec, bool) {
	q := s.queue()
	q.mu.Lock()
	r, ok := q.brakeLocked().freshHeld[strings.ToLower(repo)][pr]
	q.mu.Unlock()
	if ok && r.head == head {
		return r, true
	}
	if s.FreshPasses == nil || head == "" {
		return freshHeldRec{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), freshSavedFor)
	h, found, err := s.FreshPasses.FreshHold(ctx, repo, pr)
	cancel()
	if err != nil || !found || h.Head != head {
		return freshHeldRec{}, false
	}
	r = freshHeldRec{head: h.Head, title: h.Title, why: h.Why, needs: h.Needs, since: h.Since, moved: h.Moved, checked: !h.Held}
	if !recheck {
		return r, true
	}
	if h.Held && !h.Moved {
		s.noteHeld(repo, pr)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	prs := q.brakeLocked().freshPRsLocked(repo)
	if _, had := prs[pr]; had || len(prs) < freshPerRepoMax || dropFreshChecked(prs) {
		prs[pr] = r
	}
	return r, true
}

// dropFreshChecked makes room in a full list by dropping one note that
// isn't a hold; false when every entry is a hold.
func dropFreshChecked(prs map[int]freshHeldRec) bool {
	for pr, r := range prs {
		if r.checked {
			delete(prs, pr)
			return true
		}
	}
	return false
}

// freshKnown reports whether a copy worked the fresh-base rule out for
// head of pr: held or let through (freshRec), for the dispatcher.
func (s *Server) freshKnown(repo string, pr int, head string) bool {
	_, ok := s.freshRec(repo, pr, head, true)
	return ok
}

// freshMovedAgain works the fresh-base rule out again for an allowed
// decision no copy has a fresh-base answer for: without a database (or
// while it can't be read) a hold lives only in the copy that made it, and
// a pull request held for "main moved" gets no new event, so nothing would
// update its branch or start a builder (#4006). One read of what changed
// on the base branch per head (readBaseMoved); the answer, held or not, is
// kept and saved, so later dispatcher runs read nothing. It reports
// whether the base moved under the pull request (freshHeldRec.moved).
func (s *Server) freshMovedAgain(ans mergeAnswer) bool {
	if !ans.Allowed || ans.Head == "" || ans.fixMain || s.GitHub == nil {
		return false
	}
	if s.freshKnown(ans.Repo, ans.PR, ans.Head) {
		r, held := s.freshHeldOf(ans.Repo, ans.PR, ans.Head)
		return held && r.moved
	}
	ctx, cancel := context.WithTimeout(integration.WithCaller(context.Background(), "dispatch"), freshReadFor)
	if !s.freshBaseOn(ctx, ans.Repo) {
		cancel()
		s.noteFreshChecked(ans.Repo, ans.PR, ans.Head)
		return false
	}
	moved := freshMoved(ctx, s, &ans)
	cancel()
	if !moved.read {
		return false // read again on the next run
	}
	v := freshBase(ans.Head, moved, ans.dirs, ans.dirsAll)
	if !v.wait || v.unknown {
		s.noteFreshChecked(ans.Repo, ans.PR, ans.Head)
		return false
	}
	title, why, needs := freshWords(v, ans.base, hostInfo(s.Router, ans.Repo))
	s.noteFreshHeld(&ans, title, why, needs, true)
	// The check posts the hold's words again, as this copy now has them.
	s.recheckHold(ans.Repo, ans.PR)
	return true
}

// freshWords is what a hold by freshBase says: the check's title, why and
// what it needs.
func freshWords(v freshVerdict, branch string, host *codehost.Info) (title, why, needs string) {
	branch = branchName(branch)
	if v.unknown {
		return "Waiting: can't tell yet whether " + branch + " moved under this pull request",
			"Mergepace couldn't read what changed on " + branch + " since this pull request's tests ran, so it doesn't merge until it can.",
			"Nothing to do: Mergepace reads it again within a minute."
	}
	title = "Waiting: " + branch + " moved under this pull request"
	what := "change the same " + foldersText(v.dirs, v.all)
	if len(v.dirs) == 0 && v.all {
		what = "may change any folder"
	}
	why = fmt.Sprintf("%s moved since this pull request's tests ran: %s %s, so its tests haven't run with them.", upperFirst(branch), commitsText(v.commits, v.ahead), what)
	how := "Update branch on GitHub"
	if host != nil {
		how = host.Nouns.UpdateBranch
	}
	if how != "" {
		how += ", or "
	}
	needs = "Update this branch with " + branch + " (" + how + "merge " + branch + " into it and push), so CI runs on the merged result. It can merge once that passes."
	if host != nil {
		needs = inWordsOf(host, needs)
	}
	return title, why, needs
}

// commitsText names commits, of total in all ("commit abc123456789",
// "commits abc123456789, def456789012 and 3 more"); "new commits" when none is known.
func commitsText(commits []string, total int) string {
	if len(commits) == 0 {
		return "new commits"
	}
	var names []string
	for i, c := range commits {
		if i == freshNamed {
			break
		}
		names = append(names, head12(c))
	}
	text := strings.Join(names, ", ")
	if more := max(total, len(commits)) - len(names); more > 0 {
		text += fmt.Sprintf(" and %d more", more)
	} else if len(names) > 1 {
		text = strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
	}
	if max(total, len(commits)) == 1 {
		return "commit " + text
	}
	return "commits " + text
}

// foldersText names folders ("folder internal/web", "folders a and b");
// "folders" when every one counts.
func foldersText(dirs []string, all bool) string {
	switch {
	case all || len(dirs) == 0:
		return "folders (a top-level file changes them all)"
	case len(dirs) == 1:
		return "folder " + dirs[0]
	case len(dirs) <= freshNamed:
		return "folders " + strings.Join(dirs[:len(dirs)-1], ", ") + " and " + dirs[len(dirs)-1]
	default:
		return fmt.Sprintf("folders %s and %d more", strings.Join(dirs[:freshNamed], ", "), len(dirs)-freshNamed)
	}
}

// branchName is branch for an answer: "the base branch" when unknown.
func branchName(branch string) string {
	if branch == "" {
		return "the base branch"
	}
	return branch
}

// freshTake lets pr in repo through, changing dirs (all: every folder),
// unless another pull request let through in the last freshPassFor that
// hasn't merged since changes one of them: then it gives that one, and the
// folders they share. A pull request let through again keeps its place.
// The passes are saved (Server.FreshPasses) and taken under the
// repository's lock, so every server copy and a restart count the same
// ones; err when they can't be read or saved (then it waits, fail
// closed). Without a database this copy's memory keeps them.
func (s *Server) freshTake(repo string, pr int, dirs []string, all bool) (other int, shared []string, sharedAll bool, err error) {
	if s.FreshPasses != nil {
		return s.freshTakeSaved(repo, pr, dirs, all)
	}
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	b := q.brakeLocked()
	k := strings.ToLower(repo)
	now := s.Now()
	merged := s.mergedLocked(b, repo, now)
	kept := b.fresh[k][:0:0]
	for _, p := range b.fresh[k] {
		if now.Sub(p.at) < freshPassFor && !merged[p.pr] && p.pr != pr {
			kept = append(kept, p)
		}
	}
	for _, p := range kept {
		if d, a := overlapDirs(p.dirs, p.all, dirs, all); a || len(d) > 0 {
			b.fresh[k] = kept
			return p.pr, d, a, nil
		}
	}
	if len(kept) < freshPerRepoMax {
		kept = append(kept, freshPass{pr: pr, dirs: slices.Clone(dirs), all: all, at: now})
	}
	if _, ok := b.fresh[k]; !ok {
		// At the cap only the repository whose newest pass is oldest goes,
		// so the others keep the folders they hold.
		for len(b.fresh) >= freshReposMax {
			if !dropOldest(b.fresh, freshPassesNewest) {
				break
			}
		}
	}
	b.fresh[k] = kept
	return 0, nil, false, nil
}

// freshTakeSaved is freshTake on the saved passes. A pull request this
// copy knows merged (mergedLocked) frees its folders; one only another
// copy knows merged holds the others until its pass expires (stricter).
func (s *Server) freshTakeSaved(repo string, pr int, dirs []string, all bool) (other int, shared []string, sharedAll bool, err error) {
	now := s.Now()
	q := s.queue()
	q.mu.Lock()
	gone := slices.Sorted(maps.Keys(s.mergedLocked(q.brakeLocked(), repo, now)))
	q.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), freshSavedFor)
	defer cancel()
	o, taken, err := s.FreshPasses.TakeFreshPass(ctx, repo, store.FreshPass{PR: pr, Dirs: slices.Clone(dirs), All: all, At: now},
		now.Add(-freshPassFor), now.Add(-freshKeptFor), gone, func(p store.FreshPass) bool {
			shared, sharedAll = overlapDirs(p.Dirs, p.All, dirs, all)
			return sharedAll || len(shared) > 0
		})
	if err != nil {
		return 0, nil, false, err
	}
	if taken {
		return 0, nil, false, nil
	}
	if o.PR <= 0 {
		// Not let through, and no pull request named: can't be told.
		return 0, nil, false, errors.New("fresh base: a pass was refused without naming the pull request that holds it")
	}
	return o.PR, shared, sharedAll, nil
}

// FreshPassDropper ends a saved pass (store.DB.DropFreshPass, #1804):
// Server.FreshPasses has it once the database is up. Without it a saved
// pass ends only when it expires or its pull request merges (stricter).
type FreshPassDropper interface {
	// DropFreshPass ends pr's pass in repo taken at or before upTo; with
	// ended, the pull requests held that may wait for it.
	DropFreshPass(ctx context.Context, repo string, pr int, upTo time.Time) (ended bool, waiting []int, err error)
}

// freshEnded ends pr's pass in repo taken at or before at (#1804): it was
// closed without merging, got a new commit at at, or its answer isn't
// "may merge" any more. The pull requests held that may wait for it are
// checked again right then, once each, one a second. A pass taken after
// at (on the new commit, after a reopen) is kept. A merge never comes
// here: it frees its folders only as mergedLocked says, so nothing merges
// on a base without it. When the saved pass can't be ended it holds the
// others until it expires (fail closed).
func freshEnded(s *Server, repo string, pr int, at time.Time) {
	if repo == "" || pr <= 0 {
		return
	}
	q := s.queue()
	q.mu.Lock()
	ended := s.FreshPasses == nil && q.brakeLocked().endFreshLocked(repo, pr, at)
	q.mu.Unlock()
	var waiting []int
	if d, ok := s.FreshPasses.(FreshPassDropper); ok {
		ctx, cancel := context.WithTimeout(context.Background(), freshSavedFor)
		e, w, err := d.DropFreshPass(ctx, repo, pr, at)
		cancel()
		if err != nil && s.mergeLogLimits().brake.allow(repo, s.Now()) {
			s.Log.Warn("fresh base: couldn't end a pull request's pass; the others in its folders wait until it expires", "repo", repo, "pr", pr, "err", err)
		}
		ended, waiting = ended || e, w
	}
	if !ended || !s.checksOn() || !validRepo(repo) {
		return
	}
	q.mu.Lock()
	waiting = append(waiting, q.brakeLocked().freshWaitingLocked(repo)...)
	q.mu.Unlock()
	slices.Sort(waiting)
	now, i := s.Now(), 0
	for _, n := range slices.Compact(waiting) {
		if n == pr || n <= 0 {
			continue
		}
		s.forgetPR(repo, n)
		s.schedule(checkJob{repo: repo, pr: n, at: now.Add(time.Duration(i) * time.Second)})
		i++
	}
}

// endFreshLocked is freshEnded on this copy's passes (no database): it
// reports whether one ended. The check queue's lock is held.
func (b *brakeState) endFreshLocked(repo string, pr int, at time.Time) bool {
	k := strings.ToLower(repo)
	list, ended := b.fresh[k], false
	kept := list[:0:0]
	for _, p := range list {
		if p.pr == pr && !p.at.After(at) {
			ended = true
			continue
		}
		kept = append(kept, p)
	}
	if ended {
		b.fresh[k] = kept
	}
	return ended
}

// freshWaitingLocked is the pull requests of repo this copy holds for
// something other than a moved base branch: they may wait for a pass. The
// check queue's lock is held.
func (b *brakeState) freshWaitingLocked(repo string) []int {
	var prs []int
	for n, r := range b.freshHeld[strings.ToLower(repo)] {
		if !r.checked && !r.moved {
			prs = append(prs, n)
		}
	}
	return prs
}

// mergedLocked is the pull requests merged in repo in the last
// freshPassFor: Mergepace's own merges the code host confirmed
// (ownMerge.merged) and pr_merged events. A merge Mergepace is still making,
// or put in the code host's merge queue, isn't one yet: its pull request
// keeps its folders (#1887). The check queue's lock is held (b is its
// brakeLocked).
func (s *Server) mergedLocked(b *brakeState, repo string, now time.Time) map[int]bool {
	out := map[int]bool{}
	for _, m := range b.own[strings.ToLower(repo)] {
		if m.merged {
			out[m.pr] = true
		}
	}
	for _, list := range [][]events.Event{s.Events.KeptLonger(repo), s.Events.Recent(repo, events.KeepPerRepo)} {
		for _, e := range list {
			if e.Kind == events.PRMerged && e.PR > 0 && now.Sub(e.At) < freshPassFor {
				out[e.PR] = true
			}
		}
	}
	return out
}

// prDirs is the folders a pull request's changed files change, for
// freshBase and freshTake: every folder when the list is cut short
// (partial) or it moves a submodule pointer, which can bring in any code.
// docs says which of its Markdown files and images still change their
// folder, as for the base branch's (changedDirsWith; nil: none does).
func prDirs(files []string, partial bool, submodules []string, docs *docsFacts) (dirs []string, all bool) {
	dirs, all = changedDirsWith(files, docs)
	return dirs, all || partial || len(submodules) > 0
}

// ---- One at a time: the "next to merge" slot (#5116, #5117) -----------------
//
// Bringing an approved pull request up to date with its base branch starts
// its CI again. When every approved pull request that is behind is brought
// up to date at once, the first to go green merges, the base branch moves
// again and every other catch-up was wasted. So per repository one of them
// holds the "next to merge" slot: only it is brought up to date; the others
// wait, "Next to merge after #N". Nothing gets looser: the merge rules and
// the fresh-base rule above are the same, only the order of catch-ups is.
//
//   - The holder is chosen from saved facts only (no read of the git host):
//     among the approved pull requests behind their base branch with no
//     conflict (the caller's wants), the one more free tasks wait for
//     first (#4632), then the one waiting longest, then the lowest number.
//   - The slot frees on an event about the holder since it took it: it
//     merged, closed, failed CI or got a change request; or, while it
//     wasn't brought up to date (no push), it stopped wanting it (no
//     longer approved, a conflict). It is then given to the next one.
//   - No timer: it is worked out when the dispatcher asks (on events). A
//     holder with no event about it for freshPassFor (the folder pass's
//     time, no new setting) loses its turn to the next one.
//   - It is saved per repository (store.DB.TakeNextToMerge, under the
//     repository's lock), so a restart or another copy sees the same
//     holder; without a database this copy's memory keeps it. While the
//     saved one can't be read, nobody is brought up to date (fail closed).

// NextToMergeStore keeps each repository's "next to merge" slot (#5117):
// *store.DB once the database is up. Server.FreshPasses has it when it
// keeps the slot too (nextStore); otherwise this copy's memory does.
type NextToMergeStore interface {
	// NextToMerge is repo's saved slot, if a pull request holds it.
	NextToMerge(ctx context.Context, repo string) (store.NextToMerge, bool, error)
	// TakeNextToMerge works repo's slot out with pick under repo's lock
	// and saves its answer (store.DB.TakeNextToMerge).
	TakeNextToMerge(ctx context.Context, repo string, pick func(store.NextToMerge, bool) (store.NextToMerge, bool)) (store.NextToMerge, bool, error)
}

// nextSlot is a repository's "next to merge" slot, as saved.
type nextSlot = store.NextToMerge

// catchUpPull is an approved pull request behind its base branch that
// wants bringing up to date: allowed by the merge rules, its review in,
// held because the base branch moved under it (freshHeldRec.moved) and
// with no merge conflict. A pull request still waiting for its review or
// with a real conflict is never one.
type catchUpPull struct {
	pr   int
	head string
	// blocks is how many tasks it unblocks, After: chains counted
	// (Queue.PullChains, #1166): more goes first.
	blocks int
	// since is since when it has waited, approved and behind (its moved
	// hold's since); zero when unknown, which counts as longest.
	since time.Time
	// fixMain: the fix for a red main; security: its task carries the
	// security label. Both go first (mergequeue.Before).
	fixMain, security bool
}

// place is w's place in the merge line.
func (w catchUpPull) place() mergequeue.Place {
	return mergequeue.Place{Number: w.pr, FixMain: w.fixMain, Security: w.security, Waiting: w.blocks, Since: w.since}
}

// catchUpOf is ans's pull request as one that wants bringing up to date
// (catchUpPull), with blocks free tasks waiting for its files, when it is
// one: allowed by the merge rules (approved: a pull request still waiting
// for its review isn't), not a draft, no merge conflict, and held on its
// head because the base branch moved under it (r, ok: its fresh-base
// hold, freshHeldOf). Saved facts only.
func catchUpOf(ans mergeAnswer, r freshHeldRec, ok bool, blocks int) (catchUpPull, bool) {
	if !ans.Allowed || ans.Draft || ans.conflict || ans.PR <= 0 || ans.Head == "" || !reviewIsIn(ans) || mergeNotByMergepace(ans) {
		return catchUpPull{}, false
	}
	if !ok || r.checked || !r.moved || r.head != ans.Head {
		return catchUpPull{}, false
	}
	return catchUpPull{pr: ans.PR, head: ans.Head, blocks: blocks, since: r.since, fixMain: ans.fixMain}, true
}

// mergeNotByMergepace says whether ans's pull request is one Mergepace
// won't merge itself because it names no task an agent claimed
// (unclaimedWhy, #5277): a person merges it, so it isn't brought up to date
// (CI runs wasted on it) and never holds the "next to merge" slot. Saved
// facts only; once its description names a claimed task the next merge
// check replaces the hold and it wants a catch-up again.
func mergeNotByMergepace(ans mergeAnswer) bool {
	return isUnclaimedWhy(ans.mergeHeld)
}

// nextToMergeAfter is the reason a pull request isn't brought up to date
// now: holder goes first.
func nextToMergeAfter(holder int) string {
	return fmt.Sprintf("Next to merge after #%d", holder)
}

// nextToMergeWords is what a hold says while holder goes first: why, and
// what it needs.
func nextToMergeWords(holder int) (why, needs string) {
	why = fmt.Sprintf("%s. The base branch moved under it, and Mergepace brings approved pull requests up to date one at a time, so #%d goes first and its tests aren't wasted.", nextToMergeAfter(holder), holder)
	needs = fmt.Sprintf("Nothing to do: once #%d merges or stops being ready, this one is brought up to date.", holder)
	return why, needs
}

// nextToMergeLateWords is nextToMergeWords for a pull request that has
// waited longer than the repository's merge wait (#5534): it goes before
// any that hasn't, so it is next as soon as holder's turn is over.
func nextToMergeLateWords(holder int) (why, needs string) {
	why = fmt.Sprintf("%s. It has waited longer than this repository's merge wait, so it is next in line: #%d only finishes the turn it has.", nextToMergeAfter(holder), holder)
	needs = fmt.Sprintf("Nothing to do: it is brought up to date as soon as #%d merges or its turn ends (after %d minutes with no news from it).", holder, int(freshPassFor/time.Minute))
	return why, needs
}

// nextToMergeStalledWords is what a hold says while holder has the slot
// but can't merge soon: waits is what it waits for ("its review", "its
// tests to pass"). Mergepace skips it for the slot, so the others go on
// (#5515).
func nextToMergeStalledWords(holder int, waits string) (why, needs string) {
	why = fmt.Sprintf("%s, but #%d waits for %s, so it can't merge soon. Mergepace skips it for the slot and brings the next approved pull request up to date.", nextToMergeAfter(holder), holder, waits)
	needs = fmt.Sprintf("Nothing to do for this one: Mergepace moves on within a minute. #%d needs %s: that is where a person or an agent is needed.", holder, waits)
	return why, needs
}

// nextToMergeTestingWords is what a hold says while holder has the slot, its
// review is in and only its tests are still running (#5805): it is not
// stalled, and nobody needs to look for a review.
func nextToMergeTestingWords(holder int) (why, needs string) {
	why = fmt.Sprintf("%s. #%d is approved and waits for its tests to finish, so it goes first.", nextToMergeAfter(holder), holder)
	needs = fmt.Sprintf("Nothing to do: #%d needs its tests to finish, and this one is brought up to date as soon as it merges or its turn ends.", holder)
	return why, needs
}

// nextHolderTesting says whether holder (the slot's holder in repo) has the
// review its rules ask for and waits only for its tests to finish, from its
// kept decision (#5805). Failing tests aren't this: nextHolderWaits.
func (s *Server) nextHolderTesting(repo string, holder int) bool {
	ans, _, ok := s.keptDecision(repo, holder)
	return ok && testsRunReviewIn(ans)
}

// nextHolderWaits is what holder (the slot's holder in repo) waits for
// when it can't merge soon, from its kept decision: "its review", "its
// tests to pass" or "" when it is fine or nothing is kept for it.
func (s *Server) nextHolderWaits(repo string, holder int) string {
	ans, _, ok := s.keptDecision(repo, holder)
	switch {
	case !ok:
		return ""
	case ans.CI == "failing":
		return "its tests to pass"
	case reviewIsIn(ans), testsRunReviewIn(ans):
		// Its review is in (and its tests are running: nextHolderTesting).
		return ""
	}
	return "its review"
}

// mergeWait is repo's merge wait (its target_merge_hours, saved
// settings; mergequeue.DefaultMergeWait when unset or unreadable): a pull
// request that waited longer goes before any that hasn't, in trains and
// for the "next to merge" slot (mergequeue.Before).
func (s *Server) mergeWait(repo string) time.Duration {
	ctx, cancel := context.WithTimeout(context.Background(), freshSavedFor)
	defer cancel()
	if cfg, err := s.repoConfigSaved(ctx, repo); err == nil && cfg.Pace.TargetMergeHours > 0 {
		return time.Duration(cfg.Pace.TargetMergeHours * float64(time.Hour))
	}
	return mergequeue.DefaultMergeWait
}

// pastMergeWait says whether a pull request waiting since (zero: unknown,
// which never counts) has waited longer than wait at now.
func pastMergeWait(since, now time.Time, wait time.Duration) bool {
	return wait > 0 && !since.IsZero() && now.Sub(since) > wait
}

// mayCatchUp says whether pr in repo may be brought up to date with its
// base branch now, for the dispatcher: never while it is in the running
// merge train, nor while it is one of two or more ready for the next one,
// or ready while the train after a stop is being gathered (trainForming,
// #6452, #1043: they are tested together in one train, not updated one by
// one). wants is every pull request of repo
// that wants it now (catchUpPull), pr among them or not; the slot is worked
// out from them and saved (nextToMerge). When pr may not, why says what it
// waits for: "Next to merge after #N", or that the slot can't be read (it
// waits: fail closed); "" when nobody wants it.
func (s *Server) mayCatchUp(repo string, pr int, wants []catchUpPull) (ok bool, why string) {
	// Pull requests in the running merge train get no branch update, and
	// don't take the slot: the train tests them on the base branch
	// (#5870). Outside a train, nothing changes.
	if n, in := s.trainHeldPull(repo, pr); in {
		return false, fmt.Sprintf("Being tested together with others (group #%d)", n)
	}
	forming := s.trainForming(repo)
	if forming[pr] {
		return false, trainFormingWhy
	}
	wants = slices.DeleteFunc(slices.Clone(wants), func(w catchUpPull) bool {
		_, in := s.trainHeldPull(repo, w.pr)
		return in || forming[w.pr]
	})
	holder, err := s.nextToMerge(repo, wants)
	switch {
	case err != nil:
		return false, "Waiting: can't tell yet which pull request is next to merge"
	case holder == pr && pr > 0:
		return true, ""
	case holder > 0:
		return false, nextToMergeAfter(holder)
	}
	return false, ""
}

// nextToMerge works out repo's "next to merge" slot at now from wants and
// what happened since it was taken (pickNext), saves it, and returns its
// holder (0: nobody wants it). err when the saved slot can't be read or
// saved.
func (s *Server) nextToMerge(repo string, wants []catchUpPull) (int, error) {
	now := s.Now()
	h := s.nextHistory(repo)
	h.wait = s.mergeWait(repo)
	pick := func(cur nextSlot, held bool) (nextSlot, bool) {
		return pickNext(cur, held, wants, now, h)
	}
	if st, ok := s.nextStore(); ok {
		ctx, cancel := context.WithTimeout(context.Background(), freshSavedFor)
		defer cancel()
		n, kept, err := st.TakeNextToMerge(ctx, repo, pick)
		if err != nil {
			if s.mergeLogLimits().brake.allow(repo, now) {
				s.Log.Warn("next to merge: couldn't read or save which pull request is next; no branch is brought up to date until it can", "repo", repo, "err", err)
			}
			return 0, err
		}
		if !kept {
			return 0, nil
		}
		return n.PR, nil
	}
	k := strings.ToLower(repo)
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	b := q.brakeLocked()
	cur, held := b.nextToMerge[k]
	n, keep := pick(cur, held)
	if !keep {
		delete(b.nextToMerge, k)
		return 0, nil
	}
	for !held && len(b.nextToMerge) >= freshReposMax {
		if !dropOldest(b.nextToMerge, func(n nextSlot) time.Time { return n.Progress }) {
			break
		}
	}
	b.nextToMerge[k] = n
	return n.PR, nil
}

// nextToMergeSeen is repo's slot holder for a page (Stuck): only read,
// never worked out again or saved; 0 when nobody holds it, its turn ended
// (merged, closed, failed CI, changes asked or no news for freshPassFor) or
// it can't be read.
func (s *Server) nextToMergeSeen(repo string) int {
	var cur nextSlot
	held := false
	if st, ok := s.nextStore(); ok {
		ctx, cancel := context.WithTimeout(context.Background(), freshSavedFor)
		n, found, err := st.NextToMerge(ctx, repo)
		cancel()
		if err != nil {
			return 0
		}
		cur, held = n, found
	} else {
		q := s.queue()
		q.mu.Lock()
		cur, held = q.brakeLocked().nextToMerge[strings.ToLower(repo)]
		q.mu.Unlock()
	}
	if !held || cur.PR <= 0 {
		return 0
	}
	ended, _, progress := s.nextHistory(repo).since(cur)
	if ended || s.Now().Sub(progress) >= freshPassFor {
		return 0
	}
	return cur.PR
}

// nextStore is where the slot is saved: Server.FreshPasses when it keeps
// it too; ok false keeps it in this copy's memory.
func (s *Server) nextStore() (NextToMergeStore, bool) {
	st, ok := s.FreshPasses.(NextToMergeStore)
	return st, ok
}

// nextFacts is what happened in a repository that ends or moves a slot:
// its kept events and Mergepace's own merges.
type nextFacts struct {
	evs []events.Event
	own []ownMerge
	// wait is the repository's merge wait (mergeWait); zero: none, so no
	// pull request counts as past it.
	wait time.Duration
}

// nextHistory is repo's nextFacts, as this copy keeps them (no read of the
// git host).
func (s *Server) nextHistory(repo string) nextFacts {
	q := s.queue()
	q.mu.Lock()
	own := slices.Clone(q.brakeLocked().own[strings.ToLower(repo)])
	q.mu.Unlock()
	evs := append(s.Events.KeptLonger(repo), s.Events.Recent(repo, events.KeepPerRepo)...)
	return nextFacts{evs: evs, own: own}
}

// since is what happened to cur's pull request after it took the slot:
// ended (merged, closed, failed CI or a change request), pushed (its head
// changed: brought up to date, or pushed to), and its latest progress (the
// newest event about it, at least cur.Progress).
func (h nextFacts) since(cur nextSlot) (ended, pushed bool, progress time.Time) {
	progress = cur.Progress
	if progress.Before(cur.Since) {
		progress = cur.Since
	}
	for _, e := range h.evs {
		if e.PR != cur.PR || !e.At.After(cur.Since) {
			continue
		}
		switch e.Kind {
		case events.PRMerged, events.PRClosed, events.CIFailed:
			ended = true
		case events.Review:
			ended = ended || strings.HasPrefix(e.Detail, "changes_asked")
		case events.PRPushed:
			pushed = true
		}
		if e.At.After(progress) {
			progress = e.At
		}
	}
	for _, m := range h.own {
		if m.pr == cur.PR && m.at.After(cur.Since) {
			ended = true
		}
	}
	return ended, pushed, progress
}

// pickNext is the slot after cur (held false: nobody held it) at now, given
// wants (catchUpPull) and what happened since (h); keep false when nobody
// wants it. The holder keeps it while its turn lasts (with its progress
// moved on); else the first of wants in the merge line (mergequeue.Before)
// takes it at now, a
// holder whose turn ended only when nobody else wants it.
func pickNext(cur nextSlot, held bool, wants []catchUpPull, now time.Time, h nextFacts) (nextSlot, bool) {
	lapsed := 0 // a holder whose turn ended goes after the others
	if held && cur.PR > 0 {
		ended, pushed, progress := h.since(cur)
		i := slices.IndexFunc(wants, func(w catchUpPull) bool { return w.pr == cur.PR })
		switch {
		case ended:
			lapsed = cur.PR
		case i < 0 && !pushed:
			// No longer wants it without being brought up to date: no
			// longer approved, a conflict, or another reason.
		case i < 0 && now.Sub(cur.Since) >= freshPassFor:
			// Brought up to date, but still not wanting it a CI cycle
			// later (its review or tests aren't in): news about it (a
			// comment, a CI run) never keeps the others waiting (#5515).
		case h.wait > 0 && now.Sub(cur.Since) >= h.wait:
			// Held longer than the merge wait: the others go first.
			lapsed = cur.PR
		case now.Sub(progress) >= freshPassFor:
			lapsed = cur.PR
		default:
			cur.Progress = progress
			if i >= 0 {
				cur.Head = wants[i].head
			}
			return cur, true
		}
	}
	var first *catchUpPull
	for i := range wants {
		w := &wants[i]
		if w.pr <= 0 || w.pr == lapsed {
			continue
		}
		if first == nil || mergequeue.Before(w.place(), first.place(), now, h.wait) < 0 {
			first = w
		}
	}
	if first == nil {
		if i := slices.IndexFunc(wants, func(w catchUpPull) bool { return w.pr == lapsed && lapsed > 0 }); i >= 0 {
			first = &wants[i]
		}
	}
	if first == nil {
		return nextSlot{}, false
	}
	return nextSlot{PR: first.pr, Head: first.head, Since: now, Progress: now}, true
}
