package setupcheck

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/repofiles"
	"github.com/mergepace/mergepace/internal/safe"
)

// Host reads facts from a code host. An adapter (internal/github's
// SetupReader for GitHub) implements it, so another code host can fill
// the same rows.
type Host interface {
	// Name is the code host's name in sentences, e.g. "GitHub".
	Name() string
	// Repos lists the repositories Mergepace is installed on.
	Repos(ctx context.Context) ([]string, error)
	// Read fills the code host's facts about repo into f: installed,
	// default branch, recent pull requests, alerts, the task label (f's
	// TaskLabel), the question label (f's QuestionLabel, when set; not
	// read again when it is the task label), webhook health and the
	// required check. f's TaskLabel, QuestionLabel, CheckName and Now are
	// set before it is called. A fact it can't read
	// stays at its zero value (unknown); err says why when nothing could
	// be read at all.
	Read(ctx context.Context, repo string, f *Facts) error
}

// Events is what Mergepace's own events say about a repository.
type Events interface {
	// LastEvent is when the last update from the code host was recorded
	// (zero: none).
	LastEvent(repo string) time.Time
	// LastAgent is the agent that last asked for work, and when (zero:
	// none).
	LastAgent(repo string) (agent string, at time.Time)
}

// CIEvents is what Mergepace's own events say about the repository's CI;
// an Events that knows it implements it too.
type CIEvents interface {
	// CIStuck is since when CI hasn't started on the repository's pull
	// requests, once that has held new work for its 6 hours (zero: it
	// isn't, or CI moved or was said to be fixed since).
	CIStuck(repo string) time.Time
}

// UsageRuns is what Mergepace's stored usage reports say about a
// repository's last runs. Optional on Runner.Usage: without it the usage
// row is unknown.
type UsageRuns interface {
	// UsageRuns gives the repository's last runs (UsageFacts.Read false
	// when they couldn't be read).
	UsageRuns(repo string) UsageFacts
}

// Settings is what Mergepace knows itself about a repository.
type Settings interface {
	// For gives the label that marks tasks and the name of Mergepace's own
	// check for repo.
	For(repo string) (taskLabel, checkName string)
	// CheckPosted says how Mergepace's last post of its check on repo went:
	// Yes when it worked, No when the code host refused it, NotRead when
	// it isn't known. The Runner's own note (Note, Noted.CheckPosted)
	// comes first; this is asked when nothing was noted.
	CheckPosted(repo string) Check
	// Database says how Mergepace keeps its state.
	Database() Database
}

// QuestionSettings tells the runner a repository's question label (the
// label builders add when they ask a question). Optional on
// Runner.Settings: without it, or when it gives "", the question label
// isn't checked.
type QuestionSettings interface {
	QuestionLabel(repo string) string
}

// Saved keeps each repository's latest Result where every server copy
// reads it (store.DB in the database), so the Setup page shows the same
// rows whichever copy serves it. Each call is one short read or write.
type Saved interface {
	// SaveSetup keeps res as its repository's latest result, unless a
	// newer one is kept already. Each fact of res.Noted is kept when it
	// is newer than the kept one, whichever result is newer; with a zero
	// Checked, only those facts are kept and the rows are left.
	SaveSetup(ctx context.Context, res Result) error
	// LoadSetup is repo's latest kept result; false when none is.
	LoadSetup(ctx context.Context, repo string) (Result, bool, error)
	// LoadSetups is the latest kept result of each of repos that has
	// one, by lower-case name, in one read.
	LoadSetups(ctx context.Context, repos []string) (map[string]Result, error)
	// KeepSetup drops the results of every repository not in repos.
	KeepSetup(ctx context.Context, repos []string) error
}

// Defaults for a Runner.
const (
	DefaultEvery    = 15 * time.Minute
	DefaultTimeout  = 2 * time.Minute // for one repository's check
	DefaultParallel = 4               // repositories checked at once
	maxStretch      = 4               // a round lengthens to at most this many times Every
	retryRepos      = time.Minute     // after the repository list couldn't be read
	// savedFresh is how long Latest uses a result read from (or written to)
	// Saved before reading it again, so a page's several reads cost one.
	savedFresh   = 15 * time.Second
	savedTimeout = 5 * time.Second // for one Saved call
	// savedOff is how long Latest doesn't read Saved after a read failed
	// (the database is down), so a page listing many repositories doesn't
	// wait savedTimeout for each one: memory's results are shown meanwhile.
	savedOff = 30 * time.Second
	maxRead  = 10000 // read times kept (repositories viewed on a copy not running Run)
	// prefetchMax is the most repositories one Prefetch reads.
	prefetchMax = 1000
	// eventSettle is how long a change waits before its check, so the
	// events of one burst (a label made, a rule saved) make one check.
	eventSettle = 5 * time.Second
	// eventGap is the least time between two checks of one repository that
	// events ask for: ten events in a minute make one check.
	eventGap = time.Minute
	// visitStale is how old rows must be for opening Setup to check again.
	visitStale = 5 * time.Minute
	// pendingMax is the most repositories waiting for an event's check;
	// past it an event is left to the next round (a missed event fails
	// safe).
	pendingMax = 1000
)

// ErrNotListed is Refresh's error for a repository Mergepace isn't
// installed on.
var ErrNotListed = errors.New("Mergepace isn't installed on this repository; install it there, then check again")

// Result is the latest check of one repository.
type Result struct {
	Repo    string
	Rows    []Row
	Checked time.Time // zero: not checked yet (only Noted is kept)
	// Noted is what Mergepace noted itself about the repository. Saved
	// with a zero Checked, it holds only the facts to save, and the rows
	// kept are left as they are.
	Noted Noted
}

// Runner keeps every installed repository's Setup rows fresh: it checks
// each one every Every, with the starts spread evenly over that time (one
// repository, then a pause, so there is no burst on start or on each
// round), and at most Parallel repositories at once. When a round's checks
// need longer than Every, the next round lengthens to what they needed (at
// most 4 × Every), and goes back to Every once they fit again. It keeps only
// the latest result per installed repository. Without Saved, that is in
// memory: after a restart the rows are rebuilt from the code host. With
// Saved, each result is saved there too and Latest reads it, so several
// server copies show the same rows while one of them runs Run (the
// due-work scheduler's job, which calls Refresh); a Refresh on any copy saves its result as well. A
// repository is checked by one caller at a time on each copy.
//
// Set the fields, then call Run. Latest and Refresh are safe to call at
// any time, from any goroutine.
type Runner struct {
	Host     Host
	Events   Events    // optional: without it the event and agent rows are unknown
	Usage    UsageRuns // optional: without it the usage report row is unknown
	Settings Settings  // optional: without it the label is "agent-ready" and the check "Mergepace"
	// Hosted: the people who read the rows don't run this server.
	Hosted bool
	// Saved, optional, keeps the results where every server copy reads
	// them. When it can't be read or written, memory's results are used.
	Saved Saved
	// RepoFiles, optional, checks the files the repository should have
	// (RepoFilesReader.RepoFiles) from what Mergepace keeps already. It is
	// called once per check with that check's round number, and must read
	// nothing the checker doesn't already have. Without it there is no
	// Repository files row.
	RepoFiles func(ctx context.Context, repo string, round uint64) []repofiles.Result
	// DeployWorkflow, optional, gives deploy.workflow as saved ("": none
	// named) and whether the repository has that file (NotRead: not
	// known). It must read nothing from the code host: it answers from
	// what Mergepace keeps (the deploy fact and the file list), so a check
	// makes no new call. Without it there is no deploy workflow row.
	DeployWorkflow func(ctx context.Context, repo string) (file string, has Check)
	Every          time.Duration
	// Pace, optional, gives each repository's own pace (the merge-check
	// sweep's): how often to check it, or stopped true when it has been
	// quiet so long that it isn't checked until something happens there
	// again. A pace shorter than Every counts as Every. Without it every
	// repository is checked every Every, as before.
	Pace func(repo string) (every time.Duration, stopped bool)
	// Wake, optional (where the due-work scheduler runs the checks),
	// brings repo's Setup checks job forward, so it checks repo
	// at the next tick or request and goes on at its pace. Woken calls it.
	Wake    func(repo string)
	Timeout time.Duration
	// Parallel is how many repositories are checked at once
	// (DefaultParallel when 0 or less).
	Parallel int
	Now      func() time.Time
	// After waits; time.After when nil (tests replace it).
	After func(time.Duration) <-chan time.Time
	// Start gives how long to wait before the first round after Run
	// starts, for a round of the given length: a random point within it
	// when nil (tests replace it), so copies that restart together don't
	// read at once.
	Start func(round time.Duration) time.Duration
	Log   *slog.Logger

	mu      sync.Mutex
	results map[string]Result      // lower-case repo → latest
	locks   map[string]*sync.Mutex // lower-case repo → held while it is checked
	// onLockWait, when set (tests only), is called when a check finds its
	// repository's lock held, just before it waits.
	onLockWait func(repo string)
	listed     map[string]bool                  // lower-case repos from the last listing; nil before one
	docs       *listcache.LRU[string, docsRead] // lower-case repo → its kept docs.watch suggestion; the oldest of the fullest organization goes first when full (#3508)
	read       map[string]time.Time             // lower-case repo → when Saved last gave or took its result
	offTill    time.Time                        // no Saved reads before this: the last one failed (savedOff)
	// unsaved holds, per lower-case repo, the notes Saved refused: they
	// count as new for the next Note and go with the next check's save,
	// so a failed write is tried again rather than lost.
	unsaved *listcache.LRU[string, Noted]
	// pending: lower-case repos with a check an event asked for, not yet
	// started (Changed).
	pending map[string]bool
	// round counts checks, so RepoFiles reads once per check.
	round atomic.Uint64
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Runner) every() time.Duration {
	if r.Every > 0 {
		return r.Every
	}
	return DefaultEvery
}

func (r *Runner) parallel() int {
	if r.Parallel > 0 {
		return r.Parallel
	}
	return DefaultParallel
}

func (r *Runner) log() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.New(slog.DiscardHandler)
}

// wait pauses for d, or until ctx ends (false).
func (r *Runner) wait(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	after := r.After
	if after == nil {
		after = time.After
	}
	select {
	case <-after(d):
		return true
	case <-ctx.Done():
		return false
	}
}

// Run checks every installed repository once per round until ctx ends. A
// round is Every long, or longer when the last one's checks didn't fit
// (see nextRound). Run returns once every check it started has stopped.
func (r *Runner) Run(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	round, stretched := r.every(), false
	first := true
	for ctx.Err() == nil {
		repos, err := r.Host.Repos(ctx)
		if err != nil {
			r.log().Warn("setup check: couldn't list the repositories; trying again in a minute", "err", err)
			if !r.wait(ctx, retryRepos) {
				return
			}
			continue
		}
		r.keepOnly(repos)
		r.keepSaved(ctx, repos)
		if len(repos) == 0 {
			if !r.wait(ctx, r.every()) {
				return
			}
			continue
		}
		var fresh map[string]bool
		if first {
			first = false
			if !r.wait(ctx, r.start(round)) {
				return
			}
			fresh = r.freshSaved(ctx, repos)
		}
		fresh = r.paced(repos, round, fresh)
		needed, ok := r.runRoundSkip(ctx, &wg, repos, round, fresh)
		if !ok {
			return
		}
		round, stretched = r.nextRound(needed, stretched, len(repos))
	}
}

// start is how long the first round waits: a random point within round.
func (r *Runner) start(round time.Duration) time.Duration {
	if r.Start != nil {
		return max(r.Start(round), 0)
	}
	if round <= 0 {
		return 0
	}
	return rand.N(round)
}

// paceOf is how often repo is checked: Every, or its own pace when Pace is
// set and gives a longer one. stopped is true when Pace says to leave it.
func (r *Runner) paceOf(repo string) (every time.Duration, stopped bool) {
	every = r.every()
	if r.Pace == nil {
		return every, false
	}
	p, stopped := r.Pace(repo)
	return max(p, every), stopped
}

// paced adds to skip (may be nil) the repositories not due this round on
// their own pace: those stopped, and those checked more recently than
// their pace allows (a round early at most, as the sweep does, so a busy
// repository is checked every round). Without Pace it returns skip as it
// is.
func (r *Runner) paced(repos []string, round time.Duration, skip map[string]bool) map[string]bool {
	if r.Pace == nil {
		return skip
	}
	now := r.now()
	out := map[string]bool{}
	for repo := range skip {
		out[repo] = true
	}
	for _, repo := range repos {
		every, stopped := r.paceOf(repo)
		if stopped {
			out[repo] = true
			continue
		}
		r.mu.Lock()
		res, ok := r.results[strings.ToLower(repo)]
		r.mu.Unlock()
		if ok && !res.Checked.IsZero() && now.Before(res.Checked.Add(every-round/2)) {
			out[repo] = true
		}
	}
	return out
}

// freshSaved reads the saved results of repos in one call and gives the
// repositories (as listed) whose saved check is newer than one round: the
// first round leaves them alone. That round lasts at least one round, so
// each of them is a round old by the next round and is checked there, at
// its own place in the spread, once. A repository with no saved check, or
// when Saved can't be read, isn't in the answer: it is checked at once, as
// without Saved.
func (r *Runner) freshSaved(ctx context.Context, repos []string) map[string]bool {
	if r.Saved == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, savedTimeout)
	defer cancel()
	got, err := r.Saved.LoadSetups(ctx, repos)
	if err != nil {
		if ctx.Err() == nil {
			r.log().Warn("setup check: couldn't read the saved rows, so every repository is checked now", "err", err)
		}
		return nil
	}
	now := r.now()
	fresh := map[string]bool{}
	for _, repo := range repos {
		res, ok := got[strings.ToLower(repo)]
		every, _ := r.paceOf(repo)
		if !ok || res.Checked.IsZero() || len(res.Rows) == 0 || !now.Before(res.Checked.Add(every)) {
			continue
		}
		fresh[repo] = true
	}
	return fresh
}

// runRound starts one check per repository, spread evenly over round, with
// at most Parallel running at once, and waits for them all. needed is how
// long the checks would take with Parallel at once: their total time shared
// over the Parallel slots, and never less than the longest one. A check's
// time includes any wait on the repository's lock (a "Check again" for the
// same repository holds it), so a slow wait lengthens the round too. ok is
// false when ctx ended.
func (r *Runner) runRound(ctx context.Context, wg *sync.WaitGroup, repos []string, round time.Duration) (needed time.Duration, ok bool) {
	return r.runRoundSkip(ctx, wg, repos, round, nil)
}

// runRoundSkip is runRound that leaves the repositories in skip unchecked
// (their saved check is still fresh), keeping their places in the spread,
// so the round still lasts round.
func (r *Runner) runRoundSkip(ctx context.Context, wg *sync.WaitGroup, repos []string, round time.Duration, skip map[string]bool) (needed time.Duration, ok bool) {
	parallel := r.parallel()
	slots := make(chan struct{}, parallel)
	var mu sync.Mutex
	var total, longest time.Duration
	var done sync.WaitGroup
	gap := round / time.Duration(len(repos))
	start := r.now()
	for i, repo := range repos {
		next := start.Add(time.Duration(i+1) * gap)
		if skip[repo] {
			if !r.wait(ctx, next.Sub(r.now())) {
				return 0, false
			}
			continue
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return 0, false
		}
		wg.Add(1)
		done.Add(1)
		go func() {
			defer wg.Done()
			defer done.Done()
			defer func() { <-slots }()
			began := r.now()
			safe.Step(ctx, "setup checks", func() {
				if _, err := r.check(ctx, repo); err != nil && ctx.Err() == nil {
					r.log().Warn("setup check: some facts couldn't be read", "repo", repo, "err", err)
				}
			})
			took := r.now().Sub(began)
			mu.Lock()
			total += took
			longest = max(longest, took)
			mu.Unlock()
		}()
		if !r.wait(ctx, next.Sub(r.now())) {
			return 0, false
		}
	}
	// With repositories skipped, the round lasts all of round (gap is
	// rounded down), so each of them is a round old when the next starts.
	if len(skip) > 0 && !r.wait(ctx, start.Add(round).Sub(r.now())) {
		return 0, false
	}
	done.Wait()
	if ctx.Err() != nil {
		return 0, false
	}
	mu.Lock()
	defer mu.Unlock()
	return max(total/time.Duration(parallel), longest), true
}

// nextRound is the next round's length: Every when the last round's checks
// needed no longer than that, otherwise what they needed (rounded up to a
// second), at most 4 × Every. It logs once when rounds start taking longer
// and once when they fit again; stretched says whether they take longer
// now.
func (r *Runner) nextRound(needed time.Duration, stretched bool, repos int) (time.Duration, bool) {
	every := r.every()
	if needed <= every {
		if stretched {
			r.log().Info("setup check: the checks fit in a round again, so every repository is checked every "+every.String()+" again",
				"round", every, "repos", repos)
		}
		return every, false
	}
	round := min((needed + time.Second - 1).Truncate(time.Second), maxStretch*every)
	if !stretched {
		r.log().Warn("setup check: checking every repository takes longer than "+every.String()+
			", so each round now takes "+round.String()+" and the Setup rows can be that old; it goes back to "+every.String()+" when the checks fit again",
			"round", round, "needed", needed, "repos", repos, "parallel", r.parallel())
	}
	return round, true
}

// keepOnly drops the results of repositories that are no longer listed
// (the app was uninstalled), and remembers the list.
func (r *Runner) keepOnly(repos []string) {
	keep := make(map[string]bool, len(repos))
	for _, repo := range repos {
		keep[strings.ToLower(repo)] = true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.listed = keep
	for k := range r.results {
		if !keep[k] {
			delete(r.results, k)
		}
	}
	for k := range r.locks {
		if !keep[k] {
			delete(r.locks, k)
		}
	}
	if r.docs != nil {
		r.docs.DeleteFunc(func(k string) bool { return !keep[k] })
	}
	for k := range r.read {
		if !keep[k] {
			delete(r.read, k)
		}
	}
	if r.unsaved != nil {
		r.unsaved.DeleteFunc(func(k string) bool { return !keep[k] })
	}
}

// keepSaved drops Saved's results of the repositories no longer listed.
func (r *Runner) keepSaved(ctx context.Context, repos []string) {
	if r.Saved == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, savedTimeout)
	defer cancel()
	if err := r.Saved.KeepSetup(ctx, repos); err != nil && ctx.Err() == nil {
		r.log().Warn("setup check: couldn't drop the saved rows of uninstalled repositories; trying again next round", "err", err)
	}
}

// Latest returns repo's newest rows and when they were checked; ok is
// false when it hasn't been checked yet. With Saved, it is the newer of
// memory's result and the saved one (read again once savedFresh has
// passed); when Saved can't be read, memory's, without trying Saved again
// for savedOff.
func (r *Runner) Latest(repo string) (rows []Row, checked time.Time, ok bool) {
	key := strings.ToLower(repo)
	r.mu.Lock()
	res, ok := r.results[key]
	now := r.now()
	fresh := r.Saved == nil || now.Sub(r.read[key]) < savedFresh || now.Before(r.offTill)
	r.mu.Unlock()
	if !fresh {
		if saved, found := r.loadSaved(repo); found && (!ok || saved.Checked.After(res.Checked)) {
			res, ok = saved, true
		}
	}
	if !ok || res.Checked.IsZero() {
		return nil, time.Time{}, false // only notes kept: not checked yet
	}
	return append([]Row(nil), res.Rows...), res.Checked, true
}

// loadSaved reads repo's saved result and keeps it in memory when it is
// newer than memory's; found is false when none is saved or Saved can't be
// read. A failed read stops every repository's reads for savedOff.
func (r *Runner) loadSaved(repo string) (Result, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), savedTimeout)
	defer cancel()
	saved, found, err := r.Saved.LoadSetup(ctx, repo)
	if err != nil {
		r.savedFailed(repo, err)
		return Result{}, false
	}
	key := strings.ToLower(repo)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.offTill = time.Time{}
	r.noteReadLocked(1)
	r.read[key] = r.now()
	if !found {
		return Result{}, false
	}
	r.keepSavedLocked(key, saved)
	return saved, true
}

// Prefetch reads the saved results of those of repos not read within
// savedFresh (at most prefetchMax), in one Saved call, so a page listing
// many repositories (All repositories) then calls Latest for each without
// a read per repository. Without Saved, or while its reads are off after a
// failure (savedOff), it reads nothing; a failed read turns them off as
// loadSaved's does.
func (r *Runner) Prefetch(repos []string) {
	if r.Saved == nil || len(repos) == 0 {
		return
	}
	r.mu.Lock()
	now := r.now()
	if now.Before(r.offTill) {
		r.mu.Unlock()
		return
	}
	seen := map[string]bool{}
	var stale []string
	for _, repo := range repos {
		k := strings.ToLower(repo)
		if seen[k] || now.Sub(r.read[k]) < savedFresh {
			continue
		}
		seen[k] = true
		stale = append(stale, repo)
		if len(stale) == prefetchMax {
			break
		}
	}
	r.mu.Unlock()
	if len(stale) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), savedTimeout)
	defer cancel()
	got, err := r.Saved.LoadSetups(ctx, stale)
	if err != nil {
		r.savedFailed(stale[0], err)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.offTill = time.Time{}
	r.noteReadLocked(len(stale))
	now = r.now()
	for _, repo := range stale {
		k := strings.ToLower(repo)
		r.read[k] = now
		if saved, ok := got[k]; ok {
			r.keepSavedLocked(k, saved)
		}
	}
}

// savedFailed turns Saved's reads off for savedOff after a read failed,
// saying so once.
func (r *Runner) savedFailed(repo string, err error) {
	r.mu.Lock()
	first := !r.now().Before(r.offTill)
	r.offTill = r.now().Add(savedOff)
	r.mu.Unlock()
	if first {
		r.log().Warn("setup check: couldn't read the saved rows; showing this copy's for a while", "repo", repo, "err", err)
	}
}

// noteReadLocked makes room in r.read for n more read times: past maxRead
// it starts again (it is only a cache of read times).
func (r *Runner) noteReadLocked(n int) {
	if r.read == nil || len(r.read)+n > maxRead {
		r.read = map[string]time.Time{}
	}
}

// keepSavedLocked keeps saved, read from Saved for key (a lower-case
// repository), as memory's result when it is newer and the repository is
// still listed as far as this copy knows. Its notes are merged with
// memory's either way (the newer of each fact wins).
func (r *Runner) keepSavedLocked(key string, saved Result) {
	if r.listed != nil && !r.listed[key] {
		return // not installed any more as far as this copy knows: not kept
	}
	if r.results == nil {
		r.results = map[string]Result{}
	}
	cur, ok := r.results[key]
	if !ok || saved.Checked.After(cur.Checked) {
		saved.Noted = cur.Noted.Merge(saved.Noted)
		r.results[key] = saved
		return
	}
	cur.Noted = cur.Noted.Merge(saved.Noted)
	r.results[key] = cur
}

// Changed says something that Setup shows changed in repo (a label, a rule,
// the app's installation or hook, a saved setting): the repository is
// checked again soon. The events of a burst make one check, and a
// repository is checked this way at most once every eventGap. It returns
// at once. A repository Mergepace isn't installed on is left alone.
func (r *Runner) Changed(repo string) { r.ask(repo, eventSettle) }

// Opened says someone opened repo's Setup page: when its rows are older
// than visitStale (or there are none), the repository is checked again
// once. Fresh rows cost nothing.
func (r *Runner) Opened(repo string) {
	if _, checked, ok := r.Latest(repo); ok && r.now().Sub(checked) < visitStale {
		return
	}
	r.ask(repo, 0)
}

// Woken says an event arrived for repo while its pace had stopped (Pace,
// after a long quiet), and the event started the pace again: repo is
// checked again at once, as when someone opens its Setup page (Opened).
// With Wake, its job is woken instead and checks it,
// so the check is made once, by the job, which then goes on at its pace.
// The caller calls it once per wake (the first event after the quiet),
// so a burst of events makes one wake.
func (r *Runner) Woken(repo string) {
	if r.Wake != nil {
		r.Wake(repo)
		return
	}
	r.Opened(repo)
}

// ask checks repo again after settle (and not within eventGap of its last
// check), once for any number of asks before it starts.
func (r *Runner) ask(repo string, settle time.Duration) {
	key := strings.ToLower(repo)
	r.mu.Lock()
	if r.pending[key] || len(r.pending) >= pendingMax || (r.listed != nil && !r.listed[key]) {
		r.mu.Unlock()
		return
	}
	delay := settle
	if last := r.results[key].Checked; !last.IsZero() {
		delay = max(delay, last.Add(eventGap).Sub(r.now()))
	}
	if r.pending == nil {
		r.pending = map[string]bool{}
	}
	r.pending[key] = true
	r.mu.Unlock()
	go safe.Step(context.Background(), "setup checks", func() {
		ok := r.wait(context.Background(), delay)
		r.mu.Lock()
		delete(r.pending, key) // an event during the check asks again
		r.mu.Unlock()
		if !ok {
			return
		}
		if _, err := r.Refresh(integration.WithPriority(integration.WithCaller(context.Background(), "setup checks"), integration.Background), repo); err != nil && !errors.Is(err, ErrNotListed) {
			r.log().Warn("setup check: some facts couldn't be read", "repo", repo, "err", err)
		}
	})
}

// Refresh checks repo now (for a "Check again" button) and returns its
// rows. It answers ErrNotListed, and forgets repo, when the code host
// doesn't list it among the installed repositories.
func (r *Runner) Refresh(ctx context.Context, repo string) ([]Row, error) {
	repos, err := r.Host.Repos(ctx)
	if err != nil {
		return nil, err
	}
	found := false
	for _, x := range repos {
		if strings.EqualFold(x, repo) {
			found, repo = true, x
			break
		}
	}
	r.keepOnly(repos)
	if !found {
		return nil, ErrNotListed
	}
	return r.check(ctx, repo)
}

// lock returns repo's lock, or nil when repo isn't listed (any more).
func (r *Runner) lock(key string) *sync.Mutex {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.listed != nil && !r.listed[key] {
		return nil
	}
	if r.locks == nil {
		r.locks = map[string]*sync.Mutex{}
	}
	l := r.locks[key]
	if l == nil {
		l = &sync.Mutex{}
		r.locks[key] = l
	}
	return l
}

// check gathers repo's facts, turns them into rows and stores them. The
// rows are stored even when some facts couldn't be read: those rows say
// "unknown". err says what couldn't be read.
func (r *Runner) check(ctx context.Context, repo string) ([]Row, error) {
	key := strings.ToLower(repo)
	l := r.lock(key)
	if l == nil {
		return nil, ErrNotListed
	}
	if !l.TryLock() {
		if r.onLockWait != nil {
			r.onLockWait(repo)
		}
		l.Lock()
	}
	defer l.Unlock()

	timeout := r.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	f := Facts{Host: r.Host.Name(), Now: r.now(), TaskLabel: "agent-ready", CheckName: "Mergepace", Hosted: r.Hosted}
	if r.Settings != nil {
		label, check := r.Settings.For(repo)
		if strings.TrimSpace(label) != "" {
			f.TaskLabel = label
		}
		if strings.TrimSpace(check) != "" {
			f.CheckName = check
		}
		f.CanPostCheck = r.Settings.CheckPosted(repo)
		f.Database = r.Settings.Database()
		if qs, ok := r.Settings.(QuestionSettings); ok {
			f.QuestionLabel = strings.TrimSpace(qs.QuestionLabel(repo))
		}
	}
	// What Mergepace noted itself when it last posted its check comes
	// first; never noted, Settings' answer (NotRead) stands.
	if posted := r.Noted(repo).Posted(); posted != NotRead {
		f.CanPostCheck = posted
	}
	if r.Events != nil {
		f.LastEvent = r.Events.LastEvent(repo)
		f.LastAgent, f.LastAgentAt = r.Events.LastAgent(repo)
		if c, ok := r.Events.(interface{ StartedAt(repo string) time.Time }); ok {
			f.StartedAt = c.StartedAt(repo)
		}
		if c, ok := r.Events.(CIEvents); ok {
			f.CIStuckSince = c.CIStuck(repo)
		}
		f.AgentsRead = true
	}
	if r.Usage != nil {
		f.Usage = r.Usage.UsageRuns(repo)
	}
	err := r.Host.Read(ctx, repo, &f)
	if r.RepoFiles != nil {
		f.RepoFiles, f.RepoFilesRead = r.RepoFiles(ctx, repo, r.round.Add(1)), true
	}
	if r.DeployWorkflow != nil {
		f.DeployWorkflow, f.DeployWorkflowFile = r.DeployWorkflow(ctx, repo)
	}
	r.suggestDocs(ctx, repo, &f)
	rows := Rows(f)

	res := Result{Repo: repo, Rows: rows, Checked: f.Now}
	r.mu.Lock()
	if r.listed != nil && !r.listed[key] {
		r.mu.Unlock()
		return rows, err // uninstalled while it was checked: don't keep it
	}
	if r.results == nil {
		r.results = map[string]Result{}
	}
	res.Noted = r.results[key].Noted // the notes are saved by Note, not here
	r.results[key] = res
	pending := r.takeUnsavedLocked(key) // except those Saved refused: tried again now
	r.mu.Unlock()
	r.save(ctx, res, pending)
	return append([]Row(nil), rows...), err
}

// save writes res to Saved, when set, so every server copy shows it,
// with pending: notes an earlier save couldn't write (res's own notes are
// saved by Note). When it fails, pending is kept for the next try.
func (r *Runner) save(ctx context.Context, res Result, pending Noted) {
	if r.Saved == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), savedTimeout)
	defer cancel()
	if err := r.Saved.SaveSetup(ctx, Result{Repo: res.Repo, Rows: append([]Row(nil), res.Rows...), Checked: res.Checked, Noted: pending}); err != nil {
		r.keepUnsaved(res.Repo, pending)
		r.log().Warn("setup check: couldn't save the rows; other server copies show older ones until the next check", "repo", res.Repo, "err", err)
		return
	}
	r.mu.Lock()
	if r.read == nil {
		r.read = map[string]time.Time{}
	}
	r.read[strings.ToLower(res.Repo)] = r.now()
	r.mu.Unlock()
}

// AlertsCountMax is the most open security alerts a Host counts (one page
// of the code host's list, as internal/github's SetupReader reads it): a
// count that reaches it may be more.
const AlertsCountMax = 100

// AlertsState is what a repository's latest rows say of its security
// alerts.
type AlertsState uint8

const (
	AlertsNotKnown AlertsState = iota // not checked yet, or couldn't be read
	AlertsOn                          // on and read: the count holds
	AlertsOff                         // off, or not given to Mergepace's app
)

// AlertsOf reads the security alerts row of rows (Latest's): its state
// and, when on, the open count it keeps (Row.Count). It is the one copy
// of the count; nothing else keeps it.
func AlertsOf(rows []Row) (AlertsState, int) {
	for _, r := range rows {
		if r.Key != KeyAlerts {
			continue
		}
		switch r.State {
		case Done:
			return AlertsOn, r.Count
		case Optional:
			return AlertsOff, 0
		}
		return AlertsNotKnown, 0
	}
	return AlertsNotKnown, 0
}
