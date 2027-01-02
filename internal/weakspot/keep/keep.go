// Package keep runs weak spots once a day (docs/design/weakspots): it saves
// the counts of each whole day, opens the tasks internal/weakspot decides,
// and checks whether their fixes helped. It takes what it needs from the
// server and holds no rule of its own.
package keep

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/weakspot"
)

// Job is the daily job's name.
const Job = "weak-spots"

const (
	// Back is how far the first run counts.
	Back = 30
	// active is how long after its last event a repository is counted.
	active = Back * 24 * time.Hour
	// budget is how long one run may take before it goes on in the next:
	// well under the job's lease (duework.DefaultLease).
	budget = 3 * time.Minute
	// at is when in the UTC day the job runs: the day before is over, and
	// what is saved about it at midnight is in.
	at = 6 * time.Hour
)

// Store is the part of the database the job uses.
type Store interface {
	WeakRepos(ctx context.Context, who store.WeakWho, since, now time.Time) ([]store.WeakRepo, error)
	WeakFacts(ctx context.Context, repo string, day time.Time) (weakspot.Facts, error)
	SaveWeakCounts(ctx context.Context, repo string, day time.Time, version string, kinds []weakspot.Kind, counts []weakspot.Count) error
	WeakCountedThrough(ctx context.Context, repo string, day time.Time) error
	SaveWeakTypes(ctx context.Context, repo string, types []string, now time.Time) error
	WeakDays(ctx context.Context, who store.WeakWho, from, to, now time.Time) ([]weakspot.Day, error)
	WeakVersions(ctx context.Context, repos []string, since time.Time) ([]weakspot.Version, error)
	WeakSpots(ctx context.Context, since time.Time) ([]weakspot.Watch, error)
	OpenWeakSpot(ctx context.Context, w weakspot.Watch) (bool, error)
	SaveWeakSpot(ctx context.Context, w weakspot.Watch, was weakspot.State) (bool, error)
	CleanWeakDays(ctx context.Context, now time.Time) (int64, error)
}

// Settings is what one look at a repository's settings found: names only.
type Settings struct {
	Moved    map[string]string // which way each was moved from the server's value
	Differ   []string          // those the engine holds with another value
	Compared []string
	Shape    weakspot.Shape
}

// Tasks is where tasks are opened and checked. nil: the page only.
type Tasks struct {
	Repo   string // owner/name
	Host   apperrors.IssueHost
	Labels apperrors.IssueLabels // nil: an issue that needs its label off stays closed
	Label  string                // the label that makes an issue a task, "" for none
	// Approve keeps the exact text of issue n, so agents may take it while
	// it says that.
	Approve func(ctx context.Context, repo string, n int, body string) error
}

// Keeper is the daily job.
type Keeper struct {
	Store   func() Store // nil while the database isn't there
	Who     store.WeakWho
	Version string
	// Look reads a repository's settings and shape from what the server
	// keeps; an error leaves them out that day.
	Look  func(ctx context.Context, repo string) (Settings, error)
	Tasks *Tasks
	Log   *slog.Logger
	// Now is the clock the budget is measured on.
	Now func() time.Time
}

var errNoStore = errors.New("weak spots: the database isn't there")

// Run is one run, and when the next is due: tomorrow, or soon when there is
// more to count. Run again, here or on another server copy, it saves the
// same numbers and opens nothing twice.
func (k *Keeper) Run(ctx context.Context, now time.Time) (next time.Time, err error) {
	db := k.Store()
	if db == nil {
		return time.Time{}, errNoStore
	}
	repos, err := db.WeakRepos(ctx, k.Who, now.Add(-active), now)
	if err != nil {
		return time.Time{}, err
	}
	more, unread := k.count(ctx, db, repos, now)
	if more {
		return now.Add(time.Minute), unread
	}
	if err := k.release(ctx, db, repos, now); err != nil {
		return time.Time{}, errors.Join(unread, err)
	}
	if err := k.follow(ctx, db, repos, now); err != nil {
		return time.Time{}, errors.Join(unread, err)
	}
	if _, err := db.CleanWeakDays(ctx, now); err != nil {
		return time.Time{}, errors.Join(unread, err)
	}
	// What couldn't be read is tried again soon, by the job's own back-off.
	return nextRun(now), unread
}

func nextRun(now time.Time) time.Time {
	next := weakspot.Today(now).Add(at)
	if !next.After(now) {
		next = next.AddDate(0, 0, 1)
	}
	return next
}

// count saves the days of each repository that aren't counted yet. more is
// true when the time was up first.
func (k *Keeper) count(ctx context.Context, db Store, repos []store.WeakRepo, now time.Time) (more bool, err error) {
	end := k.Now().Add(budget)
	yesterday := weakspot.Today(now).AddDate(0, 0, -1)
	var errs []error
	for _, r := range repos {
		if !r.Through.Before(yesterday) {
			continue
		}
		from := yesterday.AddDate(0, 0, 1-Back)
		if d := r.Through.AddDate(0, 0, 1); d.After(from) {
			from = d
		}
		if r.From.After(from) { // turned off and on again: never a day with time off in it
			from = r.From
		}
		for day := from; !day.After(yesterday); day = day.AddDate(0, 0, 1) {
			if k.Now().After(end) {
				return true, errors.Join(errs...)
			}
			if err := k.countDay(ctx, db, r, day, day.Equal(yesterday), now); err != nil {
				// One repository that can't be read never holds up the others.
				errs = append(errs, err)
				break
			}
		}
	}
	return false, errors.Join(errs...)
}

// countDay counts one day of r. Settings and the version are what they are
// now, so only the last day gets them.
func (k *Keeper) countDay(ctx context.Context, db Store, r store.WeakRepo, day time.Time, last bool, now time.Time) error {
	f, err := db.WeakFacts(ctx, r.Repo, day)
	if err != nil {
		return err
	}
	version, kinds, counts := "", weakspot.FromEvents(), f.Counts()
	if last {
		version = k.Version
		if look, err := k.Look(ctx, r.Repo); err != nil {
			k.Log.Debug("weak spots: a repository's settings can't be read today, so they aren't compared", "err", err)
		} else {
			kinds, counts = append(kinds, weakspot.WrongDefault, weakspot.NoEffect), append(counts, settingCounts(look)...)
			if types := look.Shape.Types(); len(types) > 0 && now.Sub(r.Typed) >= 7*24*time.Hour {
				defer func() {
					if err := db.SaveWeakTypes(ctx, r.Repo, types, now); err != nil {
						k.Log.Warn("weak spots: couldn't save a repository's type; it is tried again tomorrow", "err", err)
					}
				}()
			}
		}
	}
	if err := db.SaveWeakCounts(ctx, r.Repo, day, version, kinds, counts); err != nil {
		return err
	}
	return db.WeakCountedThrough(ctx, r.Repo, day)
}

func settingCounts(s Settings) []weakspot.Count {
	var out []weakspot.Count
	for _, name := range slices.Sorted(maps.Keys(s.Moved)) {
		out = append(out, weakspot.Count{Spot: weakspot.Spot{Kind: weakspot.WrongDefault, What: name + " " + s.Moved[name]}, Tally: weakspot.Tally{Count: 1, Chances: 1}})
	}
	for _, name := range s.Compared {
		t := weakspot.Tally{Chances: 1}
		if slices.Contains(s.Differ, name) {
			t.Count = 1
		}
		out = append(out, weakspot.Count{Spot: weakspot.Spot{Kind: weakspot.NoEffect, What: name}, Tally: t})
	}
	return out
}

func names(repos []store.WeakRepo) []string {
	out := make([]string, len(repos))
	for i, r := range repos {
		out[i] = r.Repo
	}
	return out
}

// release compares yesterday with a week before, when the server got a new
// version yesterday.
func (k *Keeper) release(ctx context.Context, db Store, repos []store.WeakRepo, now time.Time) error {
	today := weakspot.Today(now)
	day := today.AddDate(0, 0, -1)
	vs, err := db.WeakVersions(ctx, names(repos), day)
	if err != nil || !slices.ContainsFunc(vs, func(v weakspot.Version) bool { return v.First.Before(today) }) {
		return err
	}
	days, err := db.WeakDays(ctx, k.Who, day.AddDate(0, 0, -7), today, now)
	if err != nil {
		return err
	}
	for repo, counts := range weakspot.Worse(days, day) {
		if err := db.SaveWeakCounts(ctx, repo, day, k.Version, []weakspot.Kind{weakspot.WorseRelease}, counts); err != nil {
			return err
		}
	}
	return nil
}

// follow checks the tasks there are and opens those that are due.
func (k *Keeper) follow(ctx context.Context, db Store, repos []store.WeakRepo, now time.Time) error {
	if k.Tasks == nil {
		return nil
	}
	today := weakspot.Today(now)
	watches, err := db.WeakSpots(ctx, now.Add(-weakspot.Quiet))
	if err != nil {
		return err
	}
	// Far enough back for the check of the oldest fix.
	days, err := db.WeakDays(ctx, k.Who, today.AddDate(0, 0, -2*weakspot.CheckDays-7), today, now)
	if err != nil {
		return err
	}
	vs, err := db.WeakVersions(ctx, names(repos), now.Add(-weakspot.Quiet))
	if err != nil {
		return err
	}
	// Each task on its own: one that can't be read or written waits for
	// tomorrow, and never holds up the others.
	var errs []error
	for i, w := range watches {
		if w.Ended.IsZero() {
			got, err := k.check(ctx, db, w, days, vs, now)
			watches[i] = got
			errs = append(errs, err)
		}
	}
	return errors.Join(append(errs, k.open(ctx, db, watches, days, vs, now))...)
}

// check looks at one task, and saves where it goes before it writes on its
// issue, so two copies never write twice. What can't be written is put back.
func (k *Keeper) check(ctx context.Context, db Store, w weakspot.Watch, days []weakspot.Day, vs []weakspot.Version, now time.Time) (weakspot.Watch, error) {
	owner, name, _ := strings.Cut(k.Tasks.Repo, "/")
	closed, err := k.Tasks.Host.ClosedAt(ctx, owner, name, w.Issue)
	if err != nil {
		return w, err
	}
	look := weakspot.Look{Closed: closed, Versions: vs, Now: now}
	if w.State == weakspot.Live {
		from, to := w.CheckedDays()
		look.After = weakspot.Sum(days, w.Spot, from, to)
	}
	next, do := weakspot.Next(w, look)
	if next == w {
		return w, nil
	}
	saved, err := db.SaveWeakSpot(ctx, next, w.State)
	if err != nil || !saved {
		return w, err
	}
	if err := k.write(ctx, owner, name, w.Issue, do); err != nil {
		if next.Ended.IsZero() { // an ended one stays: only its comment is missing
			_, back := db.SaveWeakSpot(ctx, w, next.State)
			return w, errors.Join(err, back)
		}
		k.Log.Warn("weak spots: couldn't say on the issue how its fix did; Operator › Weak spots shows it", "issue", w.Issue, "err", err)
	}
	return next, nil
}

func (k *Keeper) write(ctx context.Context, owner, name string, issue int, do weakspot.Do) error {
	if do.Unlabel && k.Tasks.Label != "" {
		if k.Tasks.Labels == nil {
			return errors.New("weak spots: the issue can't open again without its task label, and the labels can't be changed")
		}
		if err := k.Tasks.Labels.RemoveIssueLabel(ctx, owner, name, issue, k.Tasks.Label); err != nil {
			return err
		}
	}
	if do.Reopen {
		if err := k.Tasks.Host.ReopenIssue(ctx, owner, name, issue); err != nil {
			return err
		}
	}
	if do.Comment == "" {
		return nil
	}
	err := k.Tasks.Host.AddComment(ctx, owner, name, issue, do.Comment)
	if err != nil && do.Reopen { // it is open again, which is what counts
		k.Log.Warn("weak spots: couldn't say on the issue why it opened again", "issue", issue, "err", err)
		return nil
	}
	return err
}

// open opens a task for each spot that is due, at most weakspot.MaxNewPerDay a day.
func (k *Keeper) open(ctx context.Context, db Store, watches []weakspot.Watch, days []weakspot.Day, vs []weakspot.Version, now time.Time) error {
	today := weakspot.Today(now)
	openNow, openedToday := 0, 0
	has := map[weakspot.Spot]bool{}
	for _, w := range watches {
		has[weakspot.Under(w.Spot)] = true // open, or ended less than weakspot.Quiet ago
		if w.Ended.IsZero() {
			openNow++
		}
		if !w.Opened.Before(today) {
			openedToday++
		}
	}
	found := slices.DeleteFunc(weakspot.Due(weakspot.Decide(days, now)), func(f weakspot.Found) bool { return has[weakspot.Under(f.Spot)] })
	for _, f := range weakspot.Pick(found, openedToday, openNow) {
		if err := k.openOne(ctx, db, f, days, vs, now); err != nil {
			return err
		}
	}
	return nil
}

func (k *Keeper) openOne(ctx context.Context, db Store, f weakspot.Found, days []weakspot.Day, vs []weakspot.Version, now time.Time) error {
	versions := f.Versions
	if f.Spot.Kind == weakspot.WorseRelease { // the versions of those days, not today's
		versions = nil
		for _, v := range vs {
			if !v.First.Before(weakspot.Today(now).AddDate(0, 0, -weakspot.WindowDays)) {
				versions = append(versions, v.Commit)
			}
		}
	}
	n, err := Open(ctx, k.Tasks, f, versions)
	if n == 0 {
		return err
	}
	if err != nil {
		k.Log.Warn("weak spots: couldn't save the new issue's text, so it waits for a person to add the task label", "issue", n, "err", err)
	}
	_, err = db.OpenWeakSpot(ctx, Started(f, n, days, now))
	if err == nil {
		k.Log.Info("weak spots: opened an issue", "issue", n, "kind", f.Spot.Kind)
	}
	return err
}

// Started is the saved task of f, opened as issue n: what its fix is
// checked against is the CheckDays before today.
func Started(f weakspot.Found, n int, days []weakspot.Day, now time.Time) weakspot.Watch {
	today := weakspot.Today(now)
	w := weakspot.Watch{Spot: f.Spot, Issue: n, State: weakspot.Open, Proposal: f.Proposal, Opened: now,
		Before: weakspot.Sum(days, f.Spot, today.AddDate(0, 0, -weakspot.CheckDays), today)}
	if f.Proposal {
		w.State = weakspot.Person
	}
	if f.Spot.Kind == weakspot.WorseRelease {
		w.Before = f.Tally // the days it was worse, not those before the release
	}
	return w
}

// Open opens f's issue, or finds the open one with its title: a run that
// stopped before it was saved, or another server copy, opened it. With a
// number and an error it is open, and waits for a person.
func Open(ctx context.Context, t *Tasks, f weakspot.Found, versions []string) (int, error) {
	title, body, err := weakspot.Task(f, versions)
	if err != nil {
		return 0, err
	}
	labels := []string{"bug"}
	switch {
	case f.Proposal:
		labels = []string{"enhancement"}
	case t.Label != "":
		labels = append(labels, t.Label)
	}
	n, did, err := apperrors.FileIssue(ctx, t.Host, t.Repo, apperrors.Issue{Title: title, Body: body, Labels: labels}, nil)
	if err != nil {
		return 0, err
	}
	if did == apperrors.IssueOpened && !f.Proposal && t.Approve != nil {
		// Without it the issue waits for a person to add the label.
		return n, t.Approve(ctx, t.Repo, n, body)
	}
	return n, nil
}
