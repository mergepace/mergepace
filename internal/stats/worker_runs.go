package stats

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/usage"
)

// maxRefs mirrors the store's limit on pull requests and tasks read whatever
// their age; the newest are kept.
const maxRefs = 2000

// Refresh recomputes repo's rows as of now and saves them, unless another
// refresh holds repo's lock (then it does nothing). The same events give the
// same rows.
func (w *Worker) Refresh(ctx context.Context, repo string, now time.Time) error {
	_, err := w.refresh(ctx, repo, now)
	return err
}

// refresh is Refresh, saying whether it saved the rows (false when another
// refresh held the lock, or on an error).
func (w *Worker) refresh(ctx context.Context, repo string, now time.Time) (saved bool, err error) {
	release, ok := w.Store.TryLock(ctx, repo)
	if !ok {
		return false, nil
	}
	defer release()
	if err := w.compute(ctx, repo, now); err != nil {
		return false, err
	}
	w.applyAuto(ctx, repo, now)
	return true, nil
}

// Applying auto suggestions (docs/design/stats/README.md, "Suggestions
// that act", kind 2): after each refresh saved the rows, under the same
// lock, the worker saves which auto suggestions hold for the repository
// on this tick and makes the changes Decide allows. Only at the
// repository's level, from its own stats rows (never a replay's).

// AutoKey names one auto suggestion's change at a repository: its rule
// (Suggestion.ID) and what it adds (AutoTarget's Path or Ref).
type AutoKey struct{ Rule, Target string }

// autoKey is s's key, with t its Target.
func autoKey(s Suggestion, t AutoTarget) AutoKey {
	return AutoKey{Rule: s.ID, Target: t.Path + t.Ref}
}

// AutoSeen is what is saved about one auto suggestion at a repository.
type AutoSeen struct {
	// Seen are the ticks in a row it held on, as Decide takes them: the
	// first of them, then this one (only this one when it first held now).
	Seen []time.Time
	// Applied: its change is saved as made (or being made by another
	// copy), so it isn't made again.
	Applied bool
}

// AutoStore saves the ticks the auto suggestions held on, so the two
// ticks Decide needs survive a restart and count across server copies.
type AutoStore interface {
	// HeldOn saves that the suggestions held held on repo's tick at now,
	// forgets each other one of repo's (a tick it didn't hold on starts
	// it again), and gives each held one what is saved for it.
	HeldOn(ctx context.Context, repo string, held []AutoKey, now time.Time) (map[AutoKey]AutoSeen, error)
}

// Applier reads a repository's suggestions and settings, and makes an
// auto suggestion's change through the same save the Rules page uses. The
// server gives it; this package knows neither the pages nor the database.
type Applier interface {
	// Suggestions are repo's suggestions as of now, from its saved rows;
	// none when there aren't enough data yet. An error: they couldn't be
	// read (nothing is known about this tick).
	Suggestions(ctx context.Context, repo string, now time.Time) ([]Suggestion, error)
	// Facts reads, fresh, what Decide needs about repo's level and the
	// setting t changes; the zero value when they can't be read.
	Facts(ctx context.Context, repo string, s Suggestion, t AutoTarget, now time.Time) ApplyFacts
	// Apply makes t's change at repo's level, checking the locks and
	// "only stricter" again at that moment, records it, and saves it as
	// made: once per repository, rule and target, even with several
	// copies. applied is false when it was made already. An error: nothing
	// was changed, and the next tick tries again.
	Apply(ctx context.Context, repo string, s Suggestion, t AutoTarget, now time.Time) (applied bool, err error)
}

// applyAuto saves which of repo's auto suggestions hold on this tick and
// applies those Decide allows. Failures are logged: nothing is applied,
// and the next tick tries again.
func (w *Worker) applyAuto(ctx context.Context, repo string, now time.Time) {
	if !w.AutoApply || w.Auto == nil || w.Applier == nil {
		return
	}
	list, err := w.Applier.Suggestions(ctx, repo, now)
	if err != nil {
		// Nothing is known about this tick: the saved ticks stay as they
		// are.
		w.warn("stats: couldn't read a repository's suggestions; will try again on the next tick", "repo", repo, "err", err)
		return
	}
	held := map[AutoKey]Suggestion{}
	var keys []AutoKey
	for _, s := range list {
		t, ok := Target(s)
		if !ok {
			continue
		}
		if k := autoKey(s, t); held[k].ID == "" {
			held[k] = s
			keys = append(keys, k)
		}
	}
	seen, err := w.Auto.HeldOn(ctx, repo, keys, now)
	if err != nil {
		w.warn("stats: couldn't save which suggestions hold; will try again on the next tick", "repo", repo, "err", err)
		return
	}
	for _, k := range keys {
		a := seen[k]
		if a.Applied || len(a.Seen) < 2 {
			continue // made already, or held on one tick only: no settings read
		}
		s := held[k]
		t, _ := Target(s)
		if ok, _ := Decide(s, a.Seen, w.Applier.Facts(ctx, repo, s, t, now), now); !ok {
			continue
		}
		if _, err := w.Applier.Apply(ctx, repo, s, t, now); err != nil {
			w.warn("stats: couldn't apply a suggestion; will try again on the next tick", "repo", repo, "rule", s.ID, "err", err)
		}
	}
}

// compute reads repo's events, computes its rows as of now and saves them;
// the caller holds repo's refresh lock.
func (w *Worker) compute(ctx context.Context, repo string, now time.Time) error {
	since := now.Add(-Recent)
	var open []OpenPull
	if w.OpenPulls != nil {
		open, _ = w.OpenPulls(repo)
	}
	var prs []int
	for _, p := range open {
		prs = append(prs, p.Number)
	}
	own := w.ownSince(repo)
	prs = append(prs, w.overlong(ctx, repo, own, now)...)
	slices.Sort(prs)
	prs = slices.Compact(prs)
	if len(prs) > maxRefs {
		prs = prs[len(prs)-maxRefs:]
	}
	recent, err := w.Store.Events(ctx, repo, since, prs, nil)
	if err != nil {
		return err
	}
	recent = ownEvents(recent, own)
	// The pull requests and tasks in that time, with all their events.
	prSet, taskSet := map[int]bool{}, map[string]bool{}
	for _, p := range prs {
		prSet[p] = true
	}
	for _, e := range recent {
		if e.PR != 0 {
			prSet[e.PR] = true
		}
		if e.Task != "" {
			taskSet[e.Task] = true
		}
	}
	evs := recent
	if len(prSet) > len(prs) || len(taskSet) > 0 {
		all := make([]int, 0, len(prSet))
		for p := range prSet {
			all = append(all, p)
		}
		slices.Sort(all)
		if len(all) > maxRefs {
			all = all[len(all)-maxRefs:]
		}
		tasks := make([]string, 0, len(taskSet))
		for t := range taskSet {
			tasks = append(tasks, t)
		}
		slices.Sort(tasks)
		if len(tasks) > maxRefs {
			tasks = tasks[len(tasks)-maxRefs:]
		}
		if evs, err = w.Store.Events(ctx, repo, since, all, tasks); err != nil {
			return err
		}
		evs = ownEvents(evs, own)
	}
	var starts []StartInfo
	if w.Starts != nil {
		// RunLimit earlier, so a start whose calls fall in the window is
		// known and its calls aren't taken for a visit.
		if starts, err = w.Starts(ctx, repo, since.Add(-RunLimit)); err != nil {
			return err
		}
	}
	rows := Compute(repo, evs, open, starts, now, w.stopsFor(ctx, repo, evs, now)...)
	if rows.Breaks, err = w.breaksFor(ctx, repo, evs, since, own, now); err != nil {
		return err
	}
	incomplete := map[time.Time]bool{}
	if w.LostDays != nil {
		for _, d := range w.LostDays(repo) {
			incomplete[d] = true
		}
	}
	var noticed map[int]time.Time
	if ms, ok := w.Store.(MarkStore); ok {
		saved, n, err := ms.Marks(ctx, repo, since)
		if err != nil {
			return err
		}
		for _, d := range saved {
			incomplete[d] = true
		}
		noticed = n
	}
	w.reconcile(&rows, repo, evs, open, incomplete, noticed)
	for _, d := range rows.Days {
		if incomplete[d.Date] {
			rows.Incomplete = append(rows.Incomplete, d.Date)
		}
	}
	slices.SortFunc(rows.Incomplete, func(a, b time.Time) int { return a.Compare(b) })
	if err := w.Store.Save(ctx, rows); err != nil {
		return err
	}
	w.forgetOlder(ctx, repo, own)
	if err := w.saveFlow(ctx, repo, evs, now); err != nil {
		return err
	}
	if w.Usage == nil {
		return nil
	}
	// RunLimit earlier, so the starts whose runs reach into the period are
	// known.
	in, err := w.Usage.UsageInputs(ctx, repo, usageFrom(now).Add(-RunLimit))
	if err != nil {
		return err
	}
	if err := w.saveUsage(ctx, repo, UsageRollup(repo, evs, in, now), evs, now); err != nil {
		return err
	}
	// Under the same lock: the runs that ended with no final report get
	// their assumed rows, and their reservations end (the store's backstop
	// runs even when none did).
	if es, ok := w.Usage.(RunEndStore); ok {
		return es.EndRuns(ctx, repo, EndedRuns(in, evs, now), now)
	}
	return nil
}

// breaksFor is Breaks of evs with every green they need. evs hold all
// events of the pull requests they name, so a merge that broke main weeks
// ago is in them, but a green names no pull request and is in them only from
// since on: that old break would be saved as failing until today's green.
// The reds and greens from the oldest such break on are read for it.
func (w *Worker) breaksFor(ctx context.Context, repo string, evs []Event, since, own, now time.Time) ([]Break, error) {
	oldest := since
	for _, e := range evs {
		if e.Kind == events.MainRed && e.At.Before(oldest) {
			oldest = e.At
		}
	}
	ms, ok := w.Store.(MainStore)
	if !ok || !oldest.Before(since) {
		return Breaks(evs), nil
	}
	saved, err := ms.MainEvents(ctx, repo, oldest, now)
	if err != nil {
		return nil, err
	}
	main := make([]Event, 0, len(saved))
	for _, e := range saved {
		if e.Kind == events.MainRed || e.Kind == events.MainGreen {
			main = append(main, Event{Event: e})
		}
	}
	return Breaks(ownEvents(main, own)), nil
}

// RunEnd is a run with a start ID that ended without a final report
// (usage.RunEnded): its usage is assumed and its reservations end.
type RunEnd struct {
	StartID string
	// NeverCalled: the start never called in (marked not working); only
	// its setup reservation is assumed.
	NeverCalled bool
}

// RunEndStore is what a UsageStore may also offer: ending the usage
// reservations of runs that ended with no final report
// (docs/design/usage/README.md, "When reservations end", rules 3 and 4),
// through one assumed row per run, and those of runs too old to be listed
// (its backstop). A run whose final report counts is left as it is there.
// Without it, a refresh ends none.
type RunEndStore interface {
	EndRuns(ctx context.Context, repo string, ends []RunEnd, now time.Time) error
}

// EndedRuns lists the starts in in whose runs count as ended at now
// (usage.RunEnded), from their calls (their call-in, their calls in evs
// and their usage reports) and their claims in evs: a claim ends with its
// task's claim_released, claim_expired or claim_done, or when another
// agent is granted the task (a takeover). Starts the launcher refused
// (limited or failed) are left out: their reservations ended with that
// answer. Whether a run sent a final report is the store's to check (one
// may have been ignored since). Starts are matched ignoring case.
func EndedRuns(in UsageInputs, evs []Event, now time.Time) []RunEnd {
	type tally struct {
		id   string
		a    usage.RunActivity
		open map[string]bool // lower-case tasks it holds a claim on
		skip bool
	}
	byID := map[string]*tally{}
	var order []*tally
	for _, s := range in.Starts {
		id := lowerTrim(s.ID)
		if id == "" || byID[id] != nil {
			continue
		}
		t := &tally{id: strings.TrimSpace(s.ID), a: usage.RunActivity{Started: s.Started, LastCall: s.CalledIn}, open: map[string]bool{}}
		t.skip = s.Fire == string(launcher.ResultLimited) || s.Fire == string(launcher.ResultFailed)
		byID[id] = t
		order = append(order, t)
	}
	call := func(t *tally, at time.Time) {
		if at.After(t.a.LastCall) && !at.After(now) {
			t.a.LastCall = at
		}
	}
	for _, r := range in.Reports {
		if t := byID[lowerTrim(r.StartID)]; t != nil {
			call(t, r.ReceivedAt)
		}
	}
	holder := map[string]*tally{} // lower-case task → the run holding its claim
	end := func(task string, at time.Time) {
		h := holder[task]
		if h == nil {
			return
		}
		delete(holder, task)
		delete(h.open, task)
		if at.After(h.a.LastClaimEnd) {
			h.a.LastClaimEnd = at
		}
	}
	for _, e := range sortedUpTo(evs, now) {
		var t *tally
		if _, id, ok := launcher.StartIDFromAgent(strings.TrimSpace(e.Agent)); ok {
			t = byID[strings.ToLower(id)]
		}
		task := lowerTrim(e.Task)
		switch e.Kind {
		case events.ClaimGranted:
			if task != "" {
				if h := holder[task]; h != nil && h != t {
					end(task, e.At)
				}
				if t != nil {
					holder[task] = t
					t.open[task] = true
				} else {
					delete(holder, task)
				}
			}
		case events.ClaimReleased, events.ClaimExpired, events.ClaimDone:
			if task != "" {
				end(task, e.At)
			}
		}
		if t != nil && (runCall(e) || e.Kind == events.ClaimPathsAdded) {
			call(t, e.At)
		}
	}
	var out []RunEnd
	for _, t := range order {
		if t.skip {
			continue
		}
		t.a.OpenClaims = len(t.open)
		if ended, never := usage.RunEnded(t.a, now); ended {
			out = append(out, RunEnd{StartID: t.id, NeverCalled: never})
		}
	}
	return out
}

// reconcile ends the open pull requests the router's open list doesn't
// hold and no pr_merged or pr_closed explains (a missed webhook): outcome
// unknown_end, ended when noticed, and that day is marked incomplete. Only
// a list read after the pull request's last event counts (an older list
// can't know of a reopen), and a list of MaxOpenList is skipped (it may be
// cut off). The noticed day is added to days when it has no row yet.
// noticed holds the times saved by earlier refreshes: a pull request keeps
// the time it was first noticed, unless it was reopened after that.
func (w *Worker) reconcile(rows *Rows, repo string, evs []Event, open []OpenPull, incomplete map[time.Time]bool, noticed map[int]time.Time) {
	if w.OpenAt == nil || w.OpenPulls == nil || len(open) >= MaxOpenList {
		return
	}
	at, ok := w.OpenAt(repo)
	if !ok {
		return
	}
	if _, cached := w.OpenPulls(repo); !cached {
		return
	}
	listed := map[int]bool{}
	for _, p := range open {
		listed[p.Number] = true
	}
	last := map[int]time.Time{}
	reopened := map[int]time.Time{}
	for _, e := range evs {
		if e.PR == 0 {
			continue
		}
		if e.At.After(last[e.PR]) {
			last[e.PR] = e.At
		}
		if (e.Kind == events.PRReopened || e.Kind == events.PROpened) && e.At.After(reopened[e.PR]) {
			reopened[e.PR] = e.At
		}
	}
	for i, p := range rows.Pulls {
		if p.Outcome != OutcomeOpen || listed[p.PR] || !at.After(last[p.PR]) {
			continue
		}
		when := at
		if t, ok := noticed[p.PR]; ok && t.After(reopened[p.PR]) {
			// Only a reopen starts it over: other late events (a merge
			// check, an agent asking) don't move the noticed day.
			when = t
		}
		rows.Pulls[i].Outcome, rows.Pulls[i].Ended = OutcomeUnknownEnd, when
		when = when.UTC()
		day := time.Date(when.Year(), when.Month(), when.Day(), 0, 0, 0, 0, time.UTC)
		incomplete[day] = true
		if !slices.ContainsFunc(rows.Days, func(d Day) bool { return d.Date.Equal(day) }) {
			rows.Days = append(rows.Days, Day{Repo: repo, Date: day, Seconds: map[string]float64{}, Started: map[string]int{}})
		}
	}
}

// Compute makes the rows for repo from its events, as of now. open are the
// router's cached open pull requests (their files fill the files rows);
// starts the launcher starts (for the runs). stops are the hours nothing
// could merge, which time to merge leaves out (#5623).
func Compute(repo string, evs []Event, open []OpenPull, starts []StartInfo, now time.Time, stops ...events.StopPeriod) Rows {
	parts := Timeline(evs, now)
	pulls := Pulls(evs, parts, now)
	days := Daily(parts, stops...)
	days = AddCounts(days, pulls, evs, now)
	days = AddTaskCounts(days, evs, now)
	days = AddBreaks(days, evs, now)
	runs := Runs(starts, evs, now)
	days = AddRuns(days, runs)

	files := map[int][]string{}
	for _, p := range open {
		files[p.Number] = p.Files
	}
	var fp []FilePull
	for _, p := range pulls {
		if f := files[p.PR]; len(f) > 0 {
			fp = append(fp, FilePull{Repo: p.Repo, PR: p.PR, Opened: p.Opened, Ended: p.Ended, Files: f})
		}
	}
	// The first kept day is a UTC day, taken from now in UTC: events are read
	// by absolute time, so a local date could start on a day only partly read.
	u := now.UTC()
	from := time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
	r := Rows{
		Repo:   repo,
		Now:    now,
		Pulls:  pulls,
		Tasks:  Tasks(evs, now),
		Breaks: Breaks(evs),
	}
	for _, d := range days {
		if !d.Date.Before(from) {
			r.Days = append(r.Days, d)
		}
	}
	for _, a := range Agents(evs, pulls, now, stops...) {
		if !a.Date.Before(from) {
			r.Agents = append(r.Agents, a)
		}
	}
	for _, run := range runs {
		if !run.Started.Before(from) {
			r.Runs = append(r.Runs, run)
		}
	}
	for _, a := range RunsByAgent(runs) {
		if !a.Date.Before(from) {
			r.AgentRuns = append(r.AgentRuns, a)
		}
	}
	for _, h := range HostReviews(evs, now) {
		if !h.Date.Before(from) {
			r.HostReviews = append(r.HostReviews, h)
		}
	}
	for _, f := range Files(fp, evs, nil, now) {
		if !f.Date.Before(from) {
			r.Files = append(r.Files, f)
		}
	}
	for _, b := range Blockers(evs, now) {
		if !b.Date.Before(from) {
			r.Blockers = append(r.Blockers, b)
		}
	}
	return r
}

// saveUsage saves one refresh's usage rows and, when the store keeps them,
// recomputes repo's estimates from the rounds of the last EstimateWindow
// (the rows just saved included), and from its project's and
// organization's when the store offers them (GroupSampleStore). A failed
// read of those keeps the repository's own estimates: it is logged, and
// the next refresh tries again. The caller holds repo's lock.
func (w *Worker) saveUsage(ctx context.Context, repo string, rows UsageRows, evs []Event, now time.Time) error {
	est, ok := w.Usage.(EstimateStore)
	if !ok {
		return w.Usage.SaveUsage(ctx, rows)
	}
	if err := est.SaveUsageShown(ctx, rows, ShownOn(rows.Tasks, evs)); err != nil {
		return err
	}
	since := now.Add(-EstimateWindow)
	samples, err := est.TaskSamples(ctx, repo, since)
	if err != nil {
		return err
	}
	list := Estimates(repo, samples, now)
	if g, ok := w.Usage.(GroupSampleStore); ok {
		project, org, err := g.GroupSamples(ctx, repo, since)
		if err != nil {
			w.warn("stats: couldn't read the project's and organization's usage; the repository's own estimates are saved", "repo", repo, "err", err)
		} else {
			list = append(list, GroupEstimates(repo, project, org, now)...)
		}
	}
	return est.SaveEstimates(ctx, repo, list, now)
}

// The worker as due-work jobs (#4895, part 4). In Requests mode the
// scheduler (internal/duework) runs these instead of Run's ticker, at the
// same pace: a repository with events in the last ActiveWindow or open agent
// pull requests every ActiveEvery, any other every QuietEvery, a kick or a
// failure after its gap. Each has duework.Job's field signatures (Repos,
// Run), so the server registers them as they are.
const (
	// RepoJobName names the per repository refresh job.
	RepoJobName = "stats"
	// UpkeepJobName names the server-wide job: Hook, task_seen and deleting
	// old rows.
	UpkeepJobName = "stats-upkeep"
)

// JobRepos lists the repositories RepoRun runs for: those known from saved
// events, those active and those kicked, lower case. It reads the database
// at most as often as Step does.
func (w *Worker) JobRepos(ctx context.Context) ([]string, error) {
	if w.Store == nil {
		return nil, nil
	}
	now := w.now()
	w.activeRepos(ctx, now) // refreshes w.active, at most every activeEvery
	w.mu.Lock()
	stale := w.knownAt.IsZero() || now.Sub(w.knownAt) >= knownEvery || w.knownAt.After(now)
	w.mu.Unlock()
	if stale {
		known, err := w.Store.EventRepos(ctx, now.Add(-KeepRows))
		if err != nil {
			return nil, err
		}
		w.mu.Lock()
		w.known, w.knownAt = known, now
		w.mu.Unlock()
	}
	set := map[string]bool{}
	w.mu.Lock()
	for _, r := range w.known {
		set[strings.ToLower(r)] = true
	}
	for _, r := range w.active {
		set[strings.ToLower(r)] = true
	}
	for k := range w.kicked {
		set[k] = true
	}
	w.mu.Unlock()
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	slices.Sort(out)
	return out, nil
}

// activeSet is the lower-case set of active repositories as Step counts
// them: events in the last ActiveWindow, or open agent pull requests.
func (w *Worker) activeSet(ctx context.Context, now time.Time) map[string]string {
	active := map[string]string{}
	for _, r := range w.activeRepos(ctx, now) {
		active[strings.ToLower(r)] = r
	}
	if w.OpenRepos != nil && w.OpenPulls != nil {
		for _, r := range w.OpenRepos() {
			if pulls, ok := w.OpenPulls(r); ok && slices.ContainsFunc(pulls, func(p OpenPull) bool { return p.Agent }) {
				active[strings.ToLower(r)] = r
			}
		}
	}
	return active
}

// RepoRun refreshes repo now, in this call (it starts nothing in the
// background), and says when it is next due: ActiveEvery or QuietEvery
// later, or after the gap when the refresh didn't save (another copy holds
// the lock, or it failed: the error is returned so the scheduler backs off
// too). One refresh of a repository at a time on this copy; across copies
// the refresh lock and the scheduler's lease.
func (w *Worker) RepoRun(ctx context.Context, repo string, now time.Time) (time.Time, error) {
	ctx = integration.WithPriority(integration.WithCaller(ctx, "stats"), integration.Background)
	key := strings.ToLower(strings.TrimSpace(repo))
	if w.Store == nil || key == "" {
		return time.Time{}, nil
	}
	active := w.activeSet(ctx, now)
	period := QuietEvery
	if _, ok := active[key]; ok {
		period = ActiveEvery
	}
	w.mu.Lock()
	if w.last == nil {
		w.last, w.slot, w.running = map[string]time.Time{}, map[string]slotKey{}, map[string]bool{}
	}
	if w.running[key] {
		w.mu.Unlock()
		return now.Add(KickGap), nil
	}
	w.running[key] = true
	w.last[key] = now
	delete(w.kicked, key)
	w.mu.Unlock()
	saved, err := w.refresh(ctx, repo, now)
	w.mu.Lock()
	delete(w.running, key)
	if saved {
		delete(w.fails, key)
	} else if err != nil && ctx.Err() == nil {
		if w.fails == nil {
			w.fails = map[string]int{}
		}
		if n, ok := w.fails[key]; ok || len(w.fails) < keepRepos {
			w.fails[key] = min(n+1, maxFails)
		}
	}
	gap := w.gapLocked(key, period)
	w.mu.Unlock()
	if err != nil {
		w.warn("stats: couldn't refresh a repository; will try again later", "repo", repo, "err", err)
		return now.Add(gap), err
	}
	if !saved {
		return now.Add(gap), nil
	}
	return now.Add(period), nil
}

// UpkeepRun does what Step does apart from the refreshes, once, in this
// call: Hook, task_seen for the ready lists and deleting old rows. It is
// next due after HookEvery.
func (w *Worker) UpkeepRun(ctx context.Context, _ string, now time.Time) (time.Time, error) {
	if w.Store == nil {
		return time.Time{}, nil
	}
	ctx = integration.WithPriority(integration.WithCaller(ctx, "stats"), integration.Background)
	if w.Hook != nil {
		w.Hook()
		w.mu.Lock()
		w.hookAt = now
		w.mu.Unlock()
	}
	w.recordSeen()
	w.deleteOld(ctx, now)
	return now.Add(HookEvery), nil
}
