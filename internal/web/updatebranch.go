package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/newdefaults"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// branchTriedMax bounds Server.branchTried. When full, the busiest
// organization's least recently used entry goes (listcache.LRU, #3508), so
// one organization's pull requests never make another's tried heads be
// tried again.
const branchTriedMax = 2000

// newBranchTried makes the cache of tries, kept per organization.
func newBranchTried() *listcache.LRU[string, branchTry] {
	return listcache.NewLRU[string, branchTry](branchTriedMax, branchTriedMax, ownerOf)
}

// branchTriedCache returns s.branchTried, made on first use. s.mu held.
func (s *Server) branchTriedCache() *listcache.LRU[string, branchTry] {
	if s.branchTried == nil {
		s.branchTried = newBranchTried()
	}
	return s.branchTried
}

// A failure that isn't a refusal (API limit, 5xx, timeout) is tried again
// after branchRetryBase, then twice as long each time, at most
// branchTriesMax tries per head (#4006). A refusal is one try.
const (
	branchRetryBase = time.Minute
	branchTriesMax  = 5
)

// How long reading or saving the saved tries may take (#4706), and how
// soon a read that failed is made again.
const (
	branchTriesReadFor   = 2 * time.Second
	branchTriesSaveFor   = 5 * time.Second
	branchTriesReadAgain = time.Minute
)

// branchTry is what Mergepace knows of its tries on one head. Each try is
// saved when the BranchPushes store keeps tries (BranchTryStore, #4706),
// and a repository's saved tries are read back the first time this copy
// needs them (loadBranchTries), so after a restart, or on another server
// copy, a branch given up on stays given up and the first try's time is
// kept. A saved try is one head's: the next push makes it moot.
//
// Besides "repo#pr@head", Server.branchTried holds one entry per
// repository under its lower-case name (no "#"): done once its saved tries
// were read, or with next set when the read failed (no read before then).
type branchTry struct {
	n    int       // tries so far
	next time.Time // no try before this
	done bool      // refused, or updated: no more tries
	// gaveUp is set only when the update was refused or every try failed:
	// not when it worked or the head had already moved (#4285).
	gaveUp bool
	// noPerm is set when GitHub answered 403: the App lacks Contents: Read
	// and write (#4497). Kept in this copy's memory only: after a restart
	// the hold says the generic words until the head is tried again.
	noPerm bool
	// first is when this head was first tried (#4285): the time Stuck and
	// the dispatcher date a head that is still behind from.
	first time.Time
}

// branchRefusal reports whether err is GitHub refusing this update (a 422
// conflict or moved head, or another 4xx other than a timeout or limit),
// which another call won't change.
func branchRefusal(err error) bool {
	var rl *github.RateLimitError
	if errors.As(err, &rl) {
		return false
	}
	var ge *github.Error
	if errors.As(err, &ge) {
		return ge.Status >= 400 && ge.Status < 500 && ge.Status != http.StatusRequestTimeout && ge.Status != http.StatusTooManyRequests
	}
	return false
}

// branchNoPermission reports whether err is GitHub's 403 on Update branch
// that isn't a rate limit: the GitHub App lacks Contents: Read and write.
func branchNoPermission(err error) bool {
	var rl *github.RateLimitError
	if errors.As(err, &rl) {
		return false
	}
	var ge *github.Error
	return errors.As(err, &ge) && ge.Status == http.StatusForbidden
}

// BranchTryStore keeps Mergepace's tries to update each pull request's
// branch (store.DB's SaveBranchTry and BranchTries, #4706). The
// BranchPushes store keeps them too when it has these methods, as the
// database's does (cmd/mergepace); without them they are kept in this
// copy's memory only.
type BranchTryStore interface {
	SaveBranchTry(ctx context.Context, repo string, t store.BranchTry, at time.Time) error
	BranchTries(ctx context.Context, repo string) ([]store.BranchTry, error)
}

// branchTries is where tries are saved, nil when nowhere.
func (s *Server) branchTries() BranchTryStore {
	bt, _ := s.BranchPushes.(BranchTryStore)
	return bt
}

// branchTryKey is a head's key in Server.branchTried.
func branchTryKey(repo string, pr int, head string) string {
	return fmt.Sprintf("%s#%d@%s", strings.ToLower(repo), pr, head)
}

// loadBranchTries reads repo's saved tries into this copy's memory, once
// (#4706): a restart or another copy's tries count as this copy's own.
// A try this copy already holds is newer and stays. A read that fails is
// made again after branchTriesReadAgain; until then the heads count as
// never tried, as before tries were saved.
func (s *Server) loadBranchTries(ctx context.Context, repo string) {
	bt := s.branchTries()
	if bt == nil {
		return
	}
	mark := strings.ToLower(repo)
	now := s.Now()
	s.mu.Lock()
	m, ok := s.branchTriedCache().Get(mark)
	s.mu.Unlock()
	if ok && (m.done || now.Before(m.next)) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, branchTriesReadFor)
	defer cancel()
	saved, err := bt.BranchTries(ctx, repo)
	if err != nil {
		s.Log.Warn("couldn't read Mergepace's saved tries to update pull requests' branches; will read them again", "repo", repo, "err", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.branchTriedCache()
	if err != nil {
		c.Put(mark, branchTry{next: now.Add(branchTriesReadAgain)})
		return
	}
	for _, t := range saved {
		key := branchTryKey(repo, t.PR, t.Head)
		if _, ok := c.Get(key); ok {
			continue
		}
		c.Put(key, branchTry{n: t.Tries, next: t.Next, done: t.Done, gaveUp: t.GaveUp, first: t.First})
	}
	c.Put(mark, branchTry{done: true})
}

// saveBranchTry saves t, the tries on head of pull request pr, when tries
// are saved. A save that fails is logged: a restart may then try the head
// again, as before tries were saved.
func (s *Server) saveBranchTry(ctx context.Context, repo string, pr int, head string, t branchTry) {
	bt := s.branchTries()
	if bt == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), branchTriesSaveFor)
	defer cancel()
	saved := store.BranchTry{PR: pr, Head: head, Tries: t.n, Next: t.next, Done: t.done, GaveUp: t.gaveUp, First: t.first}
	if err := bt.SaveBranchTry(ctx, repo, saved, s.Now()); err != nil {
		s.Log.Warn("couldn't save Mergepace's tries to update a pull request's branch; a restart may try it again", "repo", repo, "pr", pr, "err", err)
	}
}

// branchUpdatesAllowed reports whether Mergepace may update a pull
// request's branch itself in repo (#3856): only while agents may start
// there. Not in Watch only, which acts on nothing; not while starts are
// paused (Pause everything, a pause, starting agents paused); and not while
// the mode or the pause can't be read (fail closed), as agentsMerge holds.
func (s *Server) branchUpdatesAllowed(repo string) bool {
	if why, code := s.StartsHold(repo); why != "" || code != "" {
		return false
	}
	mode, known := s.modeOf(repo)
	return known && mode != settings.ModeWatch
}

// updateMovedBranch merges the base branch into an agent's pull request
// held only because that branch moved under it (#3856), with the GitHub
// App's token: no builder, claim, file check or CI try is needed. It tries
// only that head (GitHub refuses with 422 when the head moved or the merge
// conflicts: one try). A failure that isn't a refusal is tried again on a
// later run, with a growing wait and a cap (branchTriesMax). It reports whether the branch was
// updated; false leaves the pull request to a builder, as before. The new
// head runs CI as usual.
func (s *Server) updateMovedBranch(ctx context.Context, repo, owner, name string, pr int, head string) bool {
	if s.GitHub == nil {
		return false
	}
	// On only by default: nothing is written before the repository was
	// told (#1916).
	if !branchUpdatesTold(ctx, s, repo) {
		return false
	}
	s.loadBranchTries(ctx, repo)
	key := branchTryKey(repo, pr, head)
	now := s.Now()
	s.mu.Lock()
	c := s.branchTriedCache()
	t, _ := c.Get(key)
	if t.done || t.n >= branchTriesMax || now.Before(t.next) {
		s.mu.Unlock()
		return false
	}
	if t.first.IsZero() {
		t.first = now
	}
	t.n++
	tries := t.n
	t.next = now.Add(branchRetryBase << (t.n - 1))
	c.Put(key, t)
	s.mu.Unlock()
	finish := func(done, failed, noPerm bool, limited time.Time) {
		s.mu.Lock()
		c := s.branchTriedCache()
		t, _ := c.Get(key)
		if t.first.IsZero() {
			// The entry was evicted during the call: this try is the first known.
			t.n, t.first = tries, now
		}
		if done {
			t.done = true
		}
		if failed {
			t.gaveUp = true
		}
		if noPerm {
			t.noPerm = true
		}
		if limited.After(t.next) {
			t.next = limited
		}
		c.Put(key, t)
		s.mu.Unlock()
		s.saveBranchTry(ctx, repo, pr, head, t)
	}
	err := s.GitHub.UpdatePullBranch(integration.WithPriority(integration.WithCaller(ctx, "update branch"), integration.Urgent), owner, name, pr, head)
	if err != nil {
		// With more than one server copy (or an old snapshot after a
		// restart), the head may have moved already: another copy updated
		// the branch, or someone pushed. One read, only after a failure.
		// If the head moved, there is nothing for a builder: the next look
		// sees the new head. No event: this copy didn't update it (#3908).
		if cur, gerr := s.GitHub.GetPull(integration.WithPriority(integration.WithCaller(ctx, "update branch"), integration.Urgent), owner, name, pr); gerr == nil && cur.Head.SHA != "" && !strings.EqualFold(cur.Head.SHA, head) {
			s.Log.Info("A pull request's branch had already moved; nothing to update", "repo", repo, "pr", pr, "head", head, "now", cur.Head.SHA)
			finish(true, false, false, time.Time{})
			return true
		}
		var rl *github.RateLimitError
		var limited time.Time
		if errors.As(err, &rl) {
			limited = rl.LimitedUntil()
		}
		refused := branchRefusal(err)
		noPerm := branchNoPermission(err)
		finish(refused, refused || tries >= branchTriesMax, noPerm, limited)
		if noPerm {
			s.warnNoBranchPermission(repo)
		}
		s.Log.Info("Mergepace couldn't merge the base branch into a pull request; a builder does it", "repo", repo, "pr", pr, "head", head, "err", err)
		return false
	}
	finish(true, false, false, time.Time{})
	s.Log.Info("Mergepace merged the base branch into a pull request", "repo", repo, "pr", pr, "head", head)
	if s.Events != nil {
		h := head
		if len(h) > 12 {
			h = h[:12]
		}
		s.Events.Add(events.Event{At: s.Now(), Repo: repo, Kind: events.BranchUpdated, PR: pr, Detail: h})
	}
	return true
}

// branchGivenUp reports whether Mergepace tried to merge the base branch
// into head of pull request pr and stopped trying (the code host refused,
// or every try failed), and since when. Then only a builder can bring the
// branch up to date (#4285). Nothing is read from the code host: it is
// the memory of updateMovedBranch, read back from the saved tries once per
// repository after a restart (loadBranchTries, #4706), so a head never
// tried says false.
func (s *Server) branchGivenUp(repo string, pr int, head string) (time.Time, bool) {
	s.loadBranchTries(context.Background(), repo)
	key := branchTryKey(repo, pr, head)
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.branchTriedCache().Get(key)
	if !ok || !t.gaveUp {
		return time.Time{}, false
	}
	return t.first, true
}

// warnNoBranchPermission logs the fix once per repository (#4497), as long
// as this copy runs (the marker lives in branchTried, so evicting it can log
// it again); the error text isn't repeated, so no secret can be in it.
func (s *Server) warnNoBranchPermission(repo string) {
	key := strings.ToLower(repo) + "!perm"
	s.mu.Lock()
	c := s.branchTriedCache()
	_, seen := c.Get(key)
	if !seen {
		c.Put(key, branchTry{done: true})
	}
	s.mu.Unlock()
	if seen {
		return
	}
	s.Log.Warn("The GitHub App can't update branches in " + repo + ": give it Contents: Read and write")
}

// branchNoPermissionFor reports whether Mergepace's update of this head was
// refused with 403 (the App lacks Contents: Read and write).
func (s *Server) branchNoPermissionFor(repo string, pr int, head string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, _ := s.branchTriedCache().Get(branchTryKey(repo, pr, head))
	return t.noPerm
}

// Settings that became on by default (defaults design, section 3; #1916)
// write nothing in a repository before its people were told: the first
// time one would write there, the notice line is saved and nothing is
// written; Needs you shows it (newDefaultsNeedFor), and the setting acts
// newdefaults.Wait later, or at once on Keep them on. What can't be read
// or saved counts as not told (fail closed).

// newDefaultsWait bounds one read or save of what a repository was told.
const newDefaultsWait = 2 * time.Second

// newDefaultsOf is where what each repository was told is kept: the
// BranchPushes store, when it keeps that too (the database's does); nil
// when nowhere, and then nothing on only by default writes.
func newDefaultsOf(s *Server) newdefaults.Store {
	nd, _ := s.BranchPushes.(newdefaults.Store)
	return nd
}

// branchUpdatesTold reports whether Mergepace may update a branch in repo
// as far as being told goes: always when a person set branch_updates (for
// the repository or in the server's file), else only once the repository
// was told (newdefaults.Gate). Callers have checked that the setting is on
// and that agents may take tasks there (branchUpdatesAllowed).
func branchUpdatesTold(ctx context.Context, s *Server, repo string) bool {
	base := s.Config
	var st settings.Settings
	if s.Settings != nil {
		base, st = s.Settings.Base, s.Settings.For(repo)
	}
	if !st.Apply(base).BranchUpdatesDefault() {
		return true
	}
	return newDefaultTold(ctx, s, repo, newdefaults.BranchUpdates)
}

// newDefaultTold reports whether setting, on in repo only by default, may
// write there now as far as being told goes (newdefaults.Gate): the first
// ask saves the notice line and answers no. What can't be read or saved
// answers no (fail closed).
func newDefaultTold(ctx context.Context, s *Server, repo, setting string) bool {
	ctx, cancel := context.WithTimeout(ctx, newDefaultsWait)
	defer cancel()
	ready, told, err := newdefaults.Gate(ctx, newDefaultsOf(s), repo, setting, s.Now(),
		func() []string { return settingChangeLines(s.Events, repo) })
	switch {
	case err != nil:
		s.Log.Warn("new defaults: couldn't read or save what the repository was told; it writes nothing yet", "repo", repo, "setting", setting, "err", err)
	case told:
		s.Log.Info("new defaults: the repository is told before the first write", "repo", repo, "setting", setting)
	}
	return ready
}
