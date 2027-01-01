package web

import (
	"cmp"
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/store"
)

// "Undo after main breaks" (#5307, part 2 of #1018; docs/design/trust,
// section 2): with merge.auto_revert on, when main's tests start failing
// on a merge Mergepace made, Mergepace asks the code host to revert that
// merge by itself, through the same openRevert as "Undo this merge"
// (undomerge.go). It acts on the main_red event as it is recorded (no
// timer), so the revert opens within a minute of the failing run.
//
// It opens the revert only when every fact says so, and opens nothing when
// one can't be read (fail closed), recording auto_revert_skipped with why:
//   - the failing commit is the merge of a pull request Mergepace merged
//     (its saved merge_recorded entry), and main passed before it (main_red
//     is recorded only when main turns red, and the turn before it is not
//     main_red);
//   - no merge came after it (by Mergepace or anyone else), and main is
//     still red;
//   - it was never undone before (merge_undone or auto_reverted), and the
//     revert of its commit was never taken before (AutoRevertStore, kept
//     per repository and commit, so a repeated webhook, a restart or a
//     second server copy opens one);
//   - the code host has a codehost.Reverter.

// AutoRevertStore keeps the merges Mergepace reverted by itself
// (store.DB's auto_reverts). repoKey is store.RepoKey's.
type AutoRevertStore interface {
	// TakeAutoRevert says whether this call is the first to take the
	// revert of commit (pull request pr): false when it was taken before.
	TakeAutoRevert(ctx context.Context, repoKey, commit string, pr int, at time.Time) (bool, error)
	// SetAutoRevert saves the revert opened for commit.
	SetAutoRevert(ctx context.Context, repoKey, commit string, revert int) error
	// AutoRevertOf is the saved revert of commit: the pull request undone
	// and its revert (0 and 0 when none was taken).
	AutoRevertOf(ctx context.Context, repoKey, commit string) (pr, revert int, err error)
}

// autoRevertedMax bounds the commits kept in memory without an
// AutoRevertStore; past it the oldest of the organization with the most
// go (the auto_reverted events still keep a merge from being undone twice).
const autoRevertedMax = 1000

// autoRevertMem is a key of Server.autoReverted: the owner of the
// repository (the cache's group) and the entry's own key.
type autoRevertMem struct{ owner, key string }

func autoRevertMemOwner(k autoRevertMem) string { return k.owner }

// autoRevertMemory is the cache a copy without saved reverts keeps them
// in (under mu).
func (s *Server) autoRevertMemory() *listcache.LRU[autoRevertMem, bool] {
	if s.autoReverted == nil {
		s.autoReverted = listcache.NewLRU[autoRevertMem, bool](autoRevertedMax, autoRevertedMax, autoRevertMemOwner)
	}
	return s.autoReverted
}

// autoRevertLast is the engineers' line of the revert's body that names the
// setting (undoBody).
const autoRevertLast = "Setting: `merge.auto_revert`."

// autoRevert opens the revert of the merge red (a main_red event just
// recorded) names, when merge.auto_revert is on for repo and every fact
// allows it; otherwise it opens nothing and, while the setting is on (or
// can't be read), records why.
func (s *Server) autoRevert(ctx context.Context, repo string, red events.Event) {
	if red.Kind != events.MainRed {
		return
	}
	policy, err := s.policyChecked(ctx, repo)
	if settingsStop(err) {
		s.autoRevertSkipped(repo, red, "Mergepace couldn't read this repository's settings, so it didn't undo the merge that broke main. Undo it by hand if needed.")
		return
	}
	if !policy.AutoRevertOn() {
		return
	}
	commit := autoRevertCommit(red.Detail)
	n := red.PR
	if n <= 0 || commit == "" {
		s.autoRevertSkipped(repo, red, "Mergepace couldn't tell which "+s.wordsOf(repo).Nouns.Change+"'s merge broke main, so it undid nothing.")
		return
	}
	words := s.wordsOf(repo).Nouns
	ref := words.ChangeRef(n)
	if why := s.autoRevertTurns(repo, red); why != "" {
		s.autoRevertSkipped(repo, red, why)
		return
	}
	s.Events.SharedKnown(repo) // what another server copy recorded counts
	v := s.undoFacts(repo, n)
	switch {
	case v.Revert != 0:
		return // undone already: #M reverts it
	case v.Refused != "":
		s.autoRevertSkipped(repo, red, "Mergepace didn't merge "+ref+" (or has no record of it), so it didn't undo it.")
		return
	}
	if later := s.mergedAfterMerge(repo, n, v.Merged); later > 0 {
		s.autoRevertSkipped(repo, red, words.ChangeRef(later)+" merged after "+ref+", so Mergepace didn't undo "+ref+" by itself.")
		return
	}
	host := s.hostFor(repo)
	rv, can := host.(codehost.Reverter)
	if !can {
		s.autoRevertSkipped(repo, red, undoUnsupported(v.Host))
		return
	}
	ctx, cancel := context.WithTimeout(ctx, undoWait)
	defer cancel()
	info, err := host.Repo(ctx, repo)
	if err != nil || info.ID == "" {
		s.Log.Warn("undo after main breaks: couldn't read the repository on the code host", "repo", repo, "pr", n, "err", err)
		s.autoRevertSkipped(repo, red, "Mergepace couldn't reach "+v.Host+", so it didn't undo "+ref+". Undo it by hand if needed.")
		return
	}
	key := autoRevertKey(host, info.ID)

	// One at a time with a press of Undo this merge on this copy.
	busy := strings.ToLower(repo) + "#" + strconv.Itoa(n)
	s.mu.Lock()
	if s.undoing[busy] {
		s.mu.Unlock()
		return // a person is undoing it right now
	}
	if s.undoing == nil {
		s.undoing = map[string]bool{}
	}
	s.undoing[busy] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.undoing, busy)
		s.mu.Unlock()
	}()

	first, err := s.takeAutoRevert(ctx, repo, key, commit, n)
	if err != nil {
		s.Log.Warn("undo after main breaks: couldn't check whether the merge was undone before", "repo", repo, "pr", n, "err", err)
		s.autoRevertSkipped(repo, red, "Mergepace couldn't check whether "+ref+" was undone before, so it didn't undo it. Undo it by hand if needed.")
		return
	}
	if !first {
		return // this or another server copy took it already
	}
	v.MergesItself = mergesHere(ctx, s, repo)
	revert, err := s.openRevert(ctx, host, rv, info.ID, repo, n, undoBody(n, v, ""))
	if err != nil {
		// The commit stays taken: an answer that was lost may still have
		// opened the revert, so it is never tried again by itself.
		s.Log.Warn("undo after main breaks: the code host didn't open the revert", "repo", repo, "pr", n, "err", err)
		s.autoRevertSkipped(repo, red, v.Host+" didn't open the revert of "+ref+", so nothing was undone. Undo it by hand on "+v.Host+".")
		return
	}
	if s.AutoReverts != nil {
		if err := s.AutoReverts.SetAutoRevert(ctx, key, commit, revert); err != nil {
			s.Log.Warn("undo after main breaks: couldn't save the revert's number; its event still names it", "repo", repo, "pr", n, "revert", revert, "err", err)
		}
	} else {
		s.mu.Lock()
		s.autoRevertMemory().Put(ownRevertMemKey(repo, key, commit, revert), true)
		s.mu.Unlock()
	}
	if s.labelsOn(ctx, repo) {
		s.labelRevert(ctx, host, repo, revert)
	}
	s.Events.Add(events.Event{At: s.Now(), Repo: repo, Kind: events.AutoReverted, PR: n, Detail: strconv.Itoa(revert)})
	s.Log.Info("undo after main breaks", "repo", repo, "pr", n, "revert", revert)
}

// autoRevertCommit is the form of a commit both paths take the revert
// under: lower case, the first 12 characters, as main_red's Detail has it
// (events.go), though a code host answers with all 40.
func autoRevertCommit(sha string) string {
	sha = strings.ToLower(strings.TrimSpace(sha))
	if len(sha) > 12 {
		sha = sha[:12]
	}
	return sha
}

// autoRevertKey is the key the saved reverts (AutoRevertStore) keep a
// repository under: the same for the automatic revert and the button.
func autoRevertKey(host codehost.Host, repoID string) string {
	hi := host.Info()
	return store.RepoKey(cmp.Or(hi.ID, hi.Kind, hostName), repoID)
}

// autoRevertTurns says why red can't be undone from main's turns ("" when
// it can): main was already failing before it (the turn before red is a
// main_red too), main passes again (a newer turn), or red isn't among the
// turns (fail closed).
func (s *Server) autoRevertTurns(repo string, red events.Event) string {
	ref := s.wordsOf(repo).Nouns.ChangeRef(red.PR)
	turns := mainTurns(s.Events, repo) // newest first
	for i, e := range turns {
		if e.Kind != red.Kind || !e.At.Equal(red.At) || e.Detail != red.Detail || e.PR != red.PR {
			continue
		}
		switch {
		case i > 0:
			return "Tests pass on main again, so Mergepace didn't undo " + ref + "."
		case i+1 < len(turns) && turns[i+1].Kind == events.MainRed:
			return "Tests were already failing on main before " + ref + " merged, so Mergepace didn't undo it."
		}
		return ""
	}
	return "Mergepace couldn't tell whether tests passed on main before " + ref + " merged, so it didn't undo it."
}

// mergedAfterMerge is a pull request other than n merged in repo after at (n's
// merge), by anyone, or 0 when none is recorded.
func (s *Server) mergedAfterMerge(repo string, n int, at time.Time) int {
	for _, list := range [][]events.Event{s.Events.KeptLonger(repo), s.Events.Recent(repo, events.KeepPerRepo)} {
		for _, e := range list {
			if (e.Kind == events.PRMerged || e.Kind == events.MergeRecorded) && e.PR > 0 && e.PR != n && e.At.After(at) {
				return e.PR
			}
		}
	}
	return 0
}

// takeAutoRevert takes the revert of commit (pull request n) in the
// repository keyed key: in AutoReverts, or without one in this copy's
// memory. An AutoReverts that can't answer is an error (fail closed:
// another copy may have taken it).
func (s *Server) takeAutoRevert(ctx context.Context, repo, key, commit string, n int) (bool, error) {
	if s.AutoReverts != nil {
		first, err := s.AutoReverts.TakeAutoRevert(ctx, key, commit, n, s.Now())
		if err != nil {
			return false, err
		}
		return first, nil
	}
	k := autoRevertMem{ownerOf(repo), key + "|" + commit}
	s.mu.Lock()
	defer s.mu.Unlock()
	mem := s.autoRevertMemory()
	if _, ok := mem.Get(k); ok {
		return false, nil
	}
	mem.Put(k, true)
	return true, nil
}

// autoRevertSkipped records that no revert was opened for red, with why
// (Mergepace's own words), once per commit across server copies.
func (s *Server) autoRevertSkipped(repo string, red events.Event, why string) {
	s.Log.Info("undo after main breaks: nothing undone", "repo", repo, "pr", red.PR, "why", why)
	key := "auto_revert_skipped:" + strings.ToLower(cmp.Or(red.Detail, red.At.UTC().Format(time.RFC3339Nano)))
	if !s.firstEventOnce(repo, key) {
		return
	}
	s.Events.AddOnce(events.Event{At: s.Now(), Repo: repo, Kind: events.AutoRevertSkipped, PR: red.PR, Detail: why}, key, time.Time{})
}

// ownRevertMemKey is the key in the memory of a copy without saved reverts
// (Server.autoReverted) that says revert is the pull request autoRevert
// opened for commit in the repository keyed key.
func ownRevertMemKey(repo, key, commit string, revert int) autoRevertMem {
	return autoRevertMem{ownerOf(repo), key + "|" + commit + "|revert " + strconv.Itoa(revert)}
}

// ownRevertFixesMain reports whether pr is the revert Mergepace opened by
// itself (autoRevert) for main's current break in repo, so the merge
// brake lets it merge as the fix for main (#5308; trust design, sections
// 2 and 3). It is recognised only from Mergepace's own records, never
// from the pull request's title, body or labels, and only when all of
// them agree (fail closed):
//   - main's newest turn is the main_red the revert was opened for (its
//     pull request and commit): a break after main passed again is another
//     break;
//   - an auto_reverted event, recorded at or after that main_red, names pr
//     as the revert of that pull request (Undo this merge records
//     merge_undone instead, so a person's revert is never recognised this
//     way);
//   - the saved revert of that commit (AutoRevertStore, or this copy's
//     memory without one) is pr, for that pull request.
//
// Main's turns and the events are read first, so only the revert's own
// decisions read the repository's ID from the code host.
func (s *Server) ownRevertFixesMain(ctx context.Context, repo string, pr int) bool {
	if pr <= 0 || s.Events == nil {
		return false
	}
	turns := mainTurns(s.Events, repo)
	if len(turns) == 0 || turns[0].Kind != events.MainRed {
		return false
	}
	red := turns[0]
	commit := autoRevertCommit(red.Detail)
	if red.PR <= 0 || commit == "" || !s.autoRevertedAs(repo, red, pr) {
		return false
	}
	host := s.hostFor(repo)
	if host == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, undoWait)
	defer cancel()
	info, err := host.Repo(ctx, repo)
	if err != nil || info.ID == "" {
		return false
	}
	key := autoRevertKey(host, info.ID)
	if s.AutoReverts == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		_, ok := s.autoRevertMemory().Get(ownRevertMemKey(repo, key, commit, pr))
		return ok
	}
	n, revert, err := s.AutoReverts.AutoRevertOf(ctx, key, commit)
	if err != nil {
		s.Log.Warn("undo after main breaks: couldn't read the saved revert; it waits like any other pull request", "repo", repo, "pr", pr, "err", err)
		return false
	}
	return n == red.PR && revert == pr
}

// autoRevertedAs reports whether an auto_reverted event recorded at or
// after red names pr as the revert of red's pull request.
func (s *Server) autoRevertedAs(repo string, red events.Event, pr int) bool {
	want := strconv.Itoa(pr)
	for _, list := range [][]events.Event{s.Events.KeptLonger(repo), s.Events.Recent(repo, events.KeepPerRepo)} {
		for _, e := range list {
			if e.Kind == events.AutoReverted && e.PR == red.PR && e.Detail == want && !e.At.Before(red.At) {
				return true
			}
		}
	}
	return false
}
