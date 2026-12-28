package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/safe"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/githubhost"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/readfail"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/savework"
	"github.com/mergepace/mergepace/internal/store"
)

func (s *Server) startReplay(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	repo := strings.TrimSpace(r.FormValue("repo"))
	repo = strings.TrimPrefix(strings.TrimPrefix(repo, "https://github.com/"), "github.com/")
	repo = strings.TrimSuffix(strings.TrimSuffix(repo, "/"), ".git")
	days := 7
	fmt.Sscan(r.FormValue("days"), &days)
	if days < 1 || days > 30 {
		days = 7
	}
	if !validRepo(repo) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		s.render(w, "home", "layout.html", s.page(r, pageData{Title: "Replay", Nav: "replay", Repos: s.myRepos(r), Repo: repo, Days: days,
			Error: "Type the repository as owner/name, for example acme/app."}))
		return
	}
	if !s.canSee(r, repo) {
		w.WriteHeader(http.StatusForbidden)
		s.render(w, "home", "layout.html", s.page(r, pageData{Title: "Replay", Nav: "replay", Repos: s.myRepos(r), Repo: repo, Days: days,
			Error: "You can't open this repository on GitHub, or the Mergepace app isn't installed on it. Install the app, then try again."}))
		return
	}
	s.rememberRepo(w, r, repo)
	j := &job{ID: newID(), Repo: repo, Days: days, Started: s.Now(), Progress: "Starting"}
	if !s.addJob(j) {
		w.WriteHeader(http.StatusTooManyRequests)
		s.render(w, "home", "layout.html", s.page(r, pageData{Title: "Replay", Nav: "replay", Repos: s.myRepos(r), Repo: repo, Days: days,
			Error: "Other replays are still running. Try again in a minute."}))
		return
	}
	safe.Go("replay run", func() { s.run(j) })
	http.Redirect(w, r, "/replay/"+j.ID, http.StatusSeeOther)
}

// addJob registers a job unless too many are running, and forgets the
// oldest finished jobs beyond MaxKept.
func (s *Server) addJob(j *job) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addJobLocked(j)
}

func (s *Server) addJobLocked(j *job) bool { return s.addJobLeavingLocked(j, 0) }

// addJobLeavingLocked is addJobLocked that also refuses j unless free
// replay slots (of MaxRunning) stay free after it: background reads nobody
// asked for (All repositories' 7-day reports, the refresh of stored
// reports) leave one for people's own replays (#2047, #2056), so a
// person's Replay isn't refused with "Other replays are still running"
// because of them. Call with s.mu held.
func (s *Server) addJobLeavingLocked(j *job, free int) bool {
	if s.runningJobsLocked()+free >= s.maxRunning() {
		return false
	}
	s.jobs[j.ID] = j
	s.evictLocked()
	return true
}

// evictLocked forgets the oldest finished jobs beyond MaxKept. Call with
// s.mu held.
func (s *Server) evictLocked() {
	maxKept := s.MaxKept
	if maxKept <= 0 {
		maxKept = 60
	}
	for len(s.jobs) > maxKept {
		var oldest *job
		for _, o := range s.jobs {
			if o.Done && !o.files && (oldest == nil || o.Started.Before(oldest.Started)) {
				oldest = o
			}
		}
		if oldest == nil {
			break
		}
		delete(s.jobs, oldest.ID)
	}
}

// maxRunning is the most replay jobs running at once: MaxRunning, or 2.
func (s *Server) maxRunning() int {
	if s.MaxRunning <= 0 {
		return 2
	}
	return s.MaxRunning
}

// runningJobsLocked counts the replay jobs still running here (not those
// other copies run), those reading changed files after their numbers are
// shown included. Call with s.mu held.
func (s *Server) runningJobsLocked() int {
	n := 0
	for _, o := range s.jobs {
		if (!o.Done || o.files) && !o.remote {
			n++
		}
	}
	return n
}

// backgroundSlots is how many replay slots reads nobody asked for leave
// free for people (addJobLeavingLocked).
const backgroundSlots = 1

func (s *Server) run(j *job) {
	// With a database, one copy reads and the others show it: another
	// copy's read of the same repository and period keeps its place.
	if !s.claimShared(j) {
		return
	}
	defer s.beat(j)()
	// Report history is background work: it waits while the git host's
	// budget is kept for merge checks (#573).
	base := integration.WithPriority(integration.WithCaller(context.Background(), "report"), integration.Background)
	ctx, cancel := context.WithTimeout(base, 10*time.Minute)
	defer cancel()
	owner, name, _ := strings.Cut(j.Repo, "/")
	to := s.Now().UTC()
	from := to.Add(-time.Duration(j.Days) * 24 * time.Hour)
	// set changes j and writes it to the shared row; a progress line alone
	// is written at most every replayProgressEvery.
	set := func(f func()) { s.mu.Lock(); f(); s.mu.Unlock(); s.share(j, true) }
	// Which pull requests are agents' follows the settings of the
	// repository with its current ID; while that can't be checked there is
	// no report (no lists may be used), and nothing is read. Only the
	// agent lists are read: no found entries (repoConfigSaved).
	cfg, err := s.repoConfigSaved(ctx, j.Repo)
	if settingsStop(err) {
		set(func() { j.Err, j.Done, j.Ended = err.Error(), true, s.Now() })
		return
	}
	cache := s.replays.For(j.Repo)
	s.loadReplayList(ctx, j.Repo, cache)
	// One adapter for both reads: it remembers the repository's ID, which
	// the changed-files reads ask by.
	var host replay.Host = githubhost.NewAdapter(s.GitHub, "github", s.webBase(), "")
	title := s.wordsOf(j.Repo).Title
	if sourceElsewhere(s.Router, j.Repo) != nil {
		own, ok := s.hostFor(j.Repo).(replay.Host)
		if !ok {
			set(func() { j.Err, j.Done, j.Ended = readfail.Unknown, true, s.Now() })
			return
		}
		host = own
	}
	data, err := cache.Basics(ctx, host, owner, name, from, to, func(msg string) { s.mu.Lock(); j.Progress = msg; s.mu.Unlock(); s.share(j, false) })
	if err != nil {
		s.Log.Error("replay", "repo", j.Repo, "err", err)
		msg := readfail.Text(ctx, err, title)
		if errors.Is(err, codehost.ErrNotFound) {
			msg = "Repository not found, or Mergepace has no access to it."
		}
		var refused *codehost.RefusedError
		if errors.As(err, &refused) {
			msg = title + " refused to read this repository: " + strings.TrimRight(refused.Message, ". ") + ". Ask an organization owner to allow Mergepace."
		}
		set(func() { j.Err, j.Done, j.Ended = msg, true, s.Now() })
		return
	}
	// The numbers need no changed files: show them now, then fill in the
	// files table when the files have been read. Which pull requests are
	// agents' follows the repository's own settings.
	rep := replay.Analyze(data, cfg, s.Now())
	// The job keeps its replay slot until the files are read too (files).
	set(func() { j.Report, j.Done, j.Ended, j.Progress, j.files = &rep, true, s.Now(), "Done", true })
	defer func() { s.mu.Lock(); j.files = false; s.mu.Unlock() }()
	// Keep the list (and whatever files were read) for the next server
	// copy, however the files read ends.
	defer s.saveReplayList(j.Repo, cache)
	if err := cache.Files(ctx, host, &data, nil); err != nil {
		s.Log.Error("replay: changed files", "repo", j.Repo, "err", err)
		// Keep the numbers; say the table couldn't be read.
		failed := rep
		failed.FilesPending, failed.FilesFailed = false, true
		set(func() { j.Report = &failed })
		return
	}
	full := replay.Analyze(data, cfg, s.Now())
	set(func() { j.Report = &full })
}

// refreshAge is how old a stored 3- or 7-day report must be before a visit
// or the background reads it again (#3504).
const refreshAge = time.Hour

// maxRefreshDays is the longest period the background timer and webhook
// events read again (#3452): the 3- and 7-day reports. Longer ones read
// many more pull requests and are read when someone asks for them.
const maxRefreshDays = 7

// reportKey names one stored Report: a repository (lower case) and period.
type reportKey struct {
	repo string
	days int
}

func keyOf(repo string, days int) reportKey { return reportKey{strings.ToLower(repo), days} }

const (
	// viewedWithin is how long after a visit a stored Report is still
	// read in the background: one nobody opened for this long is left
	// alone until someone opens it again.
	viewedWithin = 7 * 24 * time.Hour
	// maxTracked caps the viewed and dirty maps.
	maxTracked = 5000
)

// noteViewLocked records that someone opened the repo's Report over days.
func (s *Server) noteViewLocked(repo string, days int, now time.Time) {
	if s.viewed == nil {
		s.viewed = map[reportKey]time.Time{}
	}
	k := keyOf(repo, days)
	if _, ok := s.viewed[k]; !ok && len(s.viewed) >= maxTracked {
		for o, at := range s.viewed {
			if now.Sub(at) > viewedWithin {
				delete(s.viewed, o)
				delete(s.dirty, o)
			}
		}
		if len(s.viewed) >= maxTracked {
			for o := range s.viewed { // all recent: drop one
				delete(s.viewed, o)
				delete(s.dirty, o)
				break
			}
		}
	}
	s.viewed[k] = now
}

// wantsRefreshLocked is whether the background may read k again: it is
// dirty and was opened within viewedWithin.
func (s *Server) wantsRefreshLocked(k reportKey, now time.Time) bool {
	at, ok := s.viewed[k]
	return ok && s.dirty[k] && now.Sub(at) <= viewedWithin
}

// RefreshReplays reads again, in the background, the latest stored report of
// each repository and period that is older than maxAge (refreshAge when
// zero), was marked dirty by a merge and was opened in the last 7 days. It
// starts at most limit reads, oldest first, so a timer spreads the work over
// its ticks, and leaves a replay slot free for people (backgroundSlots). It
// is safe to call often; with no views and no merges it reads nothing.
func (s *Server) RefreshReplays(maxAge time.Duration, limit int) int {
	if maxAge <= 0 {
		maxAge = refreshAge
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refreshLocked("", maxAge, limit)
}

// refreshLocked starts reads for stale reports (of repo only, when set)
// that wantsRefreshLocked allows, leaving a replay slot free for people
// (backgroundSlots, #2056): with a cap of 1 it starts none; the stored
// report stays until someone runs Replay.
func (s *Server) refreshLocked(repo string, maxAge time.Duration, limit int) int {
	latest := map[reportKey]*job{}
	ids := map[string]string{} // each name's current ID, read once
	for _, j := range s.jobs {
		if _, ok := ids[strings.ToLower(j.Repo)]; !ok {
			ids[strings.ToLower(j.Repo)] = s.reportRepoID(j.Repo)
		}
		if repo != "" && !strings.EqualFold(j.Repo, repo) {
			continue
		}
		if !sameRepoRead(j, j.Repo, ids[strings.ToLower(j.Repo)]) {
			continue // another repository's read (a reused name)
		}
		if j.Days > maxRefreshDays {
			continue // read when someone asks (#3452)
		}
		k := keyOf(j.Repo, j.Days)
		if o := latest[k]; o == nil || j.Started.After(o.Started) {
			latest[k] = j
		}
	}
	now := s.Now()
	var stale []*job
	for k, j := range latest {
		// A report whose changed files couldn't be read waits as long as
		// a good one (#3452): it was read again after 5 minutes, but a
		// background read fails mostly when the git host's hourly budget
		// is low, and those retries kept it low. A person can read it
		// again at once.
		if j.Done && !(j.Report != nil && j.Report.FilesPending) && now.Sub(j.Started) > maxAge && s.wantsRefreshLocked(k, now) {
			stale = append(stale, j)
		}
	}
	sort.Slice(stale, func(a, b int) bool { return stale[a].Started.Before(stale[b].Started) })
	n := 0
	for _, o := range stale {
		if n >= limit {
			break
		}
		j := &job{ID: newID(), Repo: o.Repo, Days: o.Days, Started: now, Progress: "Starting", basis: o.Started, rid: o.rid}
		if !s.addJobLeavingLocked(j, backgroundSlots) {
			break
		}
		delete(s.dirty, keyOf(o.Repo, o.Days))
		if s.runReport != nil {
			s.runReport(j)
		} else {
			safe.Go("replay run", func() { s.run(j) })
		}
		n++
	}
	return n
}

// refreshAfterMerge marks repo's 3- and 7-day Reports dirty after a merge
// and reads one of those someone opened in the last 7 days, at most once an
// hour (refreshAge). Other events (CI, reviews, opened pull requests) read
// nothing (#3504). A Report left dirty is read by the timer or by a visit.
func (s *Server) refreshAfterMerge(repo string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dirty == nil {
		s.dirty = map[reportKey]bool{}
	}
	for _, d := range []int{3, maxRefreshDays} {
		k := keyOf(repo, d)
		if _, seen := s.viewed[k]; seen {
			s.dirty[k] = true // only a viewed Report; the map stays within maxTracked
		}
	}
	s.refreshLocked(repo, refreshAge, 1)
}

// UnsavedReplays returns finished replays not yet written to the database.
func (s *Server) UnsavedReplays() []store.Replay {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []store.Replay
	for _, j := range s.jobs {
		if !j.Done || j.saved || j.remote || (j.Report != nil && j.Report.FilesPending) {
			continue
		}
		r := store.Replay{ID: j.ID, Repo: j.Repo, Days: j.Days, Started: j.Started, Error: j.Err}
		if j.Report != nil {
			b, err := json.Marshal(j.Report)
			if err != nil {
				continue
			}
			r.Report = b
		}
		out = append(out, r)
	}
	return out
}

// MarkSaved records that replays were written.
func (s *Server) MarkSaved(ids []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		if j, ok := s.jobs[id]; ok {
			j.saved = true
		}
	}
}

// RestoreReplays brings back replays saved before a restart, so their pages
// and the recent list still work.
func (s *Server) RestoreReplays(list []store.Replay) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range list {
		if _, ok := s.jobs[r.ID]; ok {
			continue
		}
		j := &job{ID: r.ID, Repo: r.Repo, Days: r.Days, Started: r.Started, Done: true, Err: r.Error, Progress: "Done", saved: true}
		if len(r.Report) > 0 {
			var rep replay.Report
			if err := json.Unmarshal(r.Report, &rep); err != nil {
				continue
			}
			j.Report = &rep
		}
		s.jobs[r.ID] = j
		n++
	}
	return n
}

// ReplayJobStore is the Report read every server copy shares (#3062,
// store.DB's ClaimReplayJob, UpdateReplayJob and ReplayJob).
type ReplayJobStore interface {
	ClaimReplayJob(ctx context.Context, j store.ReplayJob, basis, staleBefore time.Time) (bool, error)
	UpdateReplayJob(ctx context.Context, j store.ReplayJob) (rev int64, ours bool, err error)
	ReplayJob(ctx context.Context, repo string, days int, knownID string, knownRev int64) (store.ReplayJob, bool, error)
}

// BranchPushStore keeps the last push to each branch (store.DB's
// SaveBranchPush, DropBranchPush and BranchPushes, #4220).
type BranchPushStore interface {
	SaveBranchPush(ctx context.Context, repo, branch string, at time.Time) error
	DropBranchPush(ctx context.Context, repo, branch string) error
	BranchPushes(ctx context.Context, repo, branch string) (map[string]time.Time, error)
	// PushesUnder is savework.Pushes': the saved branches to delete (#1471).
	PushesUnder(ctx context.Context, repo, prefix string, before time.Time, most int) ([]savework.Push, error)
}

// ReplayListStore keeps each repository's kept list for the Report
// (#3452): data is replay.Cache.Export's.
type ReplayListStore interface {
	SaveReplayList(ctx context.Context, repo string, data []byte, at time.Time) error
	ReplayList(ctx context.Context, repo string) (data []byte, found bool, err error)
}

// loadReplayList fills repo's empty kept list from the database, so this
// copy's first read asks the git host only for what changed since another
// copy (or this one before a restart) saved it. Nothing happens when the
// list is already kept here or nothing is saved; a failure only means a
// read in full, as before.
func (s *Server) loadReplayList(ctx context.Context, repo string, cache *replay.Cache) {
	if s.ReplayLists == nil || !cache.Empty() {
		return
	}
	data, found, err := s.ReplayLists.ReplayList(ctx, repo)
	if err != nil {
		s.Log.Warn("replay: loading the kept list", "repo", repo, "err", err)
		return
	}
	if !found {
		return
	}
	if _, err := cache.Import(data, s.Now()); err != nil {
		s.Log.Warn("replay: reading the kept list", "repo", repo, "err", err)
	}
}

// saveReplayList writes repo's kept list to the database for the next
// server copy. It has its own short deadline, so a read that ran out of
// time still saves what it read.
func (s *Server) saveReplayList(repo string, cache *replay.Cache) {
	if s.ReplayLists == nil {
		return
	}
	data, err := cache.Export()
	if err != nil {
		s.Log.Warn("replay: writing the kept list", "repo", repo, "err", err)
		return
	}
	if len(data) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.ReplayLists.SaveReplayList(ctx, repo, data, s.Now()); err != nil {
		s.Log.Warn("replay: saving the kept list", "repo", repo, "err", err)
	}
}

const (
	// replayBeatEvery is how often the copy that reads writes the shared
	// row even when nothing changed, so the others know it still reads.
	replayBeatEvery = 20 * time.Second
	// replayStaleAfter is how old the heartbeat of a running shared read
	// may be before it counts as stopped (its copy went away): another
	// copy may then read again.
	replayStaleAfter = 2 * time.Minute
	// replayProgressEvery is the least time between two writes of a
	// progress line alone.
	replayProgressEvery = 5 * time.Second
	// replaySharedWait bounds one call to the shared row: a page never
	// waits longer on it, and without an answer the copy goes on alone.
	replaySharedWait = 2 * time.Second
)

// msgReadStopped is a shared read whose copy stopped before its numbers.
const msgReadStopped = "The read stopped before it finished. It starts again by itself."

// claimShared makes j the shared read of its repository and period
// (ReplayJobs), so this copy reads it and the others show it. It answers
// false when another copy's read keeps its place: j is dropped, and that
// read is shown here instead. Without a database, or when it doesn't
// answer, this copy reads on its own (true).
func (s *Server) claimShared(j *job) bool {
	if s.ReplayJobs == nil {
		return true
	}
	now := s.Now()
	s.mu.Lock()
	r := store.ReplayJob{ID: j.ID, Repo: sharedRepoKey(j.Repo, j.rid), Days: j.Days, Started: j.Started, Progress: j.Progress, Running: true, Heartbeat: now}
	basis := j.basis
	if basis.IsZero() {
		basis = j.Started
	}
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), replaySharedWait)
	defer cancel()
	ok, err := s.ReplayJobs.ClaimReplayJob(ctx, r, basis, now.Add(-replayStaleAfter))
	if err != nil {
		s.Log.Warn("report: couldn't share the read with other copies; reading here alone", "repo", j.Repo, "days", j.Days, "err", err)
		return true
	}
	if ok {
		s.mu.Lock()
		j.shared, j.wrote, j.shareMu = true, now, &sync.Mutex{}
		s.mu.Unlock()
		return true
	}
	s.mu.Lock()
	delete(s.jobs, j.ID)
	s.mu.Unlock()
	s.syncShared(j.Repo, j.rid, r.Days)
	return false
}

// beat writes j's shared row every replayBeatEvery while it reads. The
// function it returns stops that and writes j once more, so its last
// state is shared even if a write before failed. In requests mode it
// starts no ticker: the tick and each request write the row (beatReads).
func (s *Server) beat(j *job) (stop func()) {
	s.mu.Lock()
	shared := j.shared
	if shared && s.requestsMode() {
		j.beating = true
	}
	s.mu.Unlock()
	if !shared {
		return func() {}
	}
	if s.requestsMode() {
		return func() {
			s.mu.Lock()
			j.beating = false
			s.mu.Unlock()
			s.share(j, true)
		}
	}
	done := make(chan struct{})
	safe.Go("replay beat", func() {
		t := time.NewTicker(replayBeatEvery)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				s.share(j, true)
			case <-done:
				return
			}
		}
	})
	return func() {
		close(done)
		s.share(j, true)
	}
}

// share writes j to its shared row when this copy claimed it: always when
// force is set (a change of state, a heartbeat), a progress line at most
// every replayProgressEvery. The report goes only when it changed. When
// another copy took the row over, this copy stops writing it.
func (s *Server) share(j *job, force bool) {
	if s.ReplayJobs == nil {
		return
	}
	s.mu.Lock()
	mu := j.shareMu
	s.mu.Unlock()
	if mu == nil {
		return
	}
	mu.Lock() // writes in order: an older state never lands after a newer one
	defer mu.Unlock()
	now := s.Now()
	s.mu.Lock()
	if !j.shared || (!force && now.Sub(j.wrote) < replayProgressEvery) {
		s.mu.Unlock()
		return
	}
	r := store.ReplayJob{ID: j.ID, Repo: sharedRepoKey(j.Repo, j.rid), Days: j.Days, Started: j.Started, Progress: j.Progress, Done: j.Done, Error: j.Err,
		Running: !j.Done || (j.Report != nil && j.Report.FilesPending), Heartbeat: now, Ended: j.Ended}
	rep := j.Report
	send := rep != nil && rep != j.sharedRep
	j.wrote = now
	s.mu.Unlock()
	if send {
		b, err := json.Marshal(rep)
		if err != nil {
			send = false
		} else {
			r.Report = b
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), replaySharedWait)
	defer cancel()
	rev, ours, err := s.ReplayJobs.UpdateReplayJob(ctx, r)
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case err != nil:
		s.Log.Warn("report: couldn't share the read's progress; trying again", "repo", r.Repo, "days", r.Days, "err", err)
	case !ours:
		// Another copy counted this one as stopped and reads again: its
		// read is the one shown and saved to the history; this one is kept
		// here only, never saved, so the history holds one read of the
		// period.
		j.shared, j.saved = false, true
	default:
		j.rev = rev
		if send {
			j.sharedRep = rep
		}
	}
}

// syncShared brings in the shared read of repo over days (ReplayJobs), so
// this copy shows the read another copy runs or ran. It reads nothing
// while this copy's own shared read of it still runs, and leaves out the
// report when this copy has it already.
func (s *Server) syncShared(repo, rid string, days int) {
	if s.ReplayJobs == nil {
		return
	}
	s.mu.Lock()
	var newest *job
	for _, j := range s.jobs {
		if (j.remote || j.shared) && j.Days == days && sameRepoRead(j, repo, rid) && (newest == nil || j.Started.After(newest.Started)) {
			newest = j
		}
	}
	var id string
	var rev int64
	if newest != nil {
		if newest.shared && (!newest.Done || newest.Report != nil && newest.Report.FilesPending) {
			s.mu.Unlock()
			return // ours, and running: this copy knows best
		}
		id, rev = newest.ID, newest.rev
	}
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), replaySharedWait)
	defer cancel()
	r, found, err := s.ReplayJobs.ReplayJob(ctx, sharedRepoKey(repo, rid), days, id, rev)
	if err != nil {
		s.Log.Warn("report: couldn't read other copies' read; showing this copy's", "repo", repo, "days", days, "err", err)
		return
	}
	if !found {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mirrorLocked(r, id, rev)
}

// mirrorLocked keeps the shared read r here as a remote job (or updates
// the one kept): never this copy's own job. A running read whose heartbeat
// is old belongs to a copy that stopped: it shows as failed, or, with its
// numbers in, with its changed files failed, so it is read again. knownID
// and knownRev are what the read of r was given (its report is left out
// when they match). Call with s.mu held.
func (s *Server) mirrorLocked(r store.ReplayJob, knownID string, knownRev int64) {
	j, ok := s.jobs[r.ID]
	if ok && !j.remote {
		return
	}
	if !ok {
		j = &job{ID: r.ID, remote: true, saved: true}
	}
	rep := j.Report
	switch {
	case r.Report != nil:
		var got replay.Report
		if err := json.Unmarshal(r.Report, &got); err != nil {
			s.Log.Warn("report: couldn't read another copy's report", "repo", r.Repo, "days", r.Days, "err", err)
			return
		}
		rep = &got
	case r.ID != knownID || r.Rev != knownRev:
		rep = nil // the row has none
	}
	j.Repo, j.rid = splitSharedRepoKey(r.Repo)
	j.Days, j.Started, j.Progress, j.Done, j.Err, j.Ended, j.rev = r.Days, r.Started, r.Progress, r.Done, r.Error, r.Ended, r.Rev
	j.Report = rep
	if r.Running && s.Now().Sub(r.Heartbeat) > replayStaleAfter {
		switch {
		case !r.Done:
			j.Done, j.Err, j.Ended = true, msgReadStopped, r.Heartbeat
		case rep != nil && rep.FilesPending:
			failed := *rep
			failed.FilesPending, failed.FilesFailed = false, true
			j.Report = &failed
		}
	}
	if !ok {
		s.jobs[r.ID] = j
		s.evictLocked()
	}
}

// snapshot returns a copy of a job the person on r may see.
func (s *Server) snapshot(r *http.Request, id string) (job, bool) {
	s.mu.Lock()
	j, ok := s.jobs[id]
	var c job
	if ok {
		c = *j
	}
	s.mu.Unlock()
	if !ok || !s.canSee(r, c.Repo) {
		return job{}, false
	}
	return c, true
}

// showReplay leads to the replay's repository Report, for its period.
func (s *Server) showReplay(w http.ResponseWriter, r *http.Request) {
	j, ok := s.snapshot(r, r.PathValue("id"))
	if !ok {
		s.notFound(w, r)
		return
	}
	http.Redirect(w, r, repoPath(j.Repo)+"/report?days="+strconv.Itoa(j.Days), http.StatusFound)
}

func (s *Server) replayStatus(w http.ResponseWriter, r *http.Request) {
	j, ok := s.snapshot(r, r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.render(w, "replay", "status", pageData{Job: &j})
}

func (s *Server) replayJSON(w http.ResponseWriter, r *http.Request) {
	j, ok := s.snapshot(r, r.PathValue("id"))
	if !ok || j.Report == nil {
		http.NotFound(w, r)
		return
	}
	// The report's own fields, plus the stats for its repository and
	// period (stats.go).
	out := struct {
		*replay.Report
		Stats *statsAnswer `json:"stats,omitempty"`
	}{j.Report, s.reportStats(r, j.Repo, j.Days, j.Report.To, nil)}
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(out)
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
