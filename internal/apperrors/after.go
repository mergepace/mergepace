package apperrors

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/deploy"
)

// After the deploy (docs/design/errors/README.md, "After the deploy"): once
// the pull request that closed an error task merges, Mergepace watches the
// task's error until it can say whether the fix worked. It decides from
// saved facts only: the deploy fact (internal/deploy) and the errors as they
// are saved. Nothing here reads the code host or the error tool.
//
//   - Quiet for QuietFor after the deploy that has the fix: the task says it
//     is fixed.
//   - Seen again in a version that has the fix, the first time: the task
//     opens again and says so, for the way it was made (an agent gets it
//     under ActFix). Without a version, a sighting more than NoVersionAfter
//     after the deploy finished counts. A sighting in an older version
//     changes nothing.
//   - Seen again after the second fix: the task opens again with AskBy, so
//     no agent starts on it, and it is a Needs-you item.
//   - No deploy of the fix known within DeployWithin, or a repository whose
//     deploys Mergepace can't see: the task says so, and never says fixed.
//   - A task that waited for this one (the helper's "same cause") closes
//     only when the fix is deployed and its own error was quiet too; seen
//     again, its wait ends as Release says.
//
// A version "has the fix" when it wasn't seen before the fix's deploy
// finished: the versions the kinds were seen in before (saved) are the old
// ones. Each watch is saved (Watches) and moves on only through a change
// that names the state it moves from, so a restart or a second server copy
// changes nothing and acts once.

// The times the design names.
const (
	// QuietFor is how long the error must stay quiet after the fix's
	// deploy for the task to say it is fixed.
	QuietFor = 48 * time.Hour
	// NoVersionAfter is how long after the deploy finished a sighting
	// without a version counts as "seen again".
	NoVersionAfter = 30 * time.Minute
	// ClockSkew is how much the clock that read a commit and the clock
	// that saw its merge may differ: a commit first read less than this
	// after the merge may have been read before it, so it isn't taken to
	// hold the fix.
	ClockSkew = time.Minute
	// DeployWithin is how long after the merge a deploy of the fix is
	// waited for.
	DeployWithin = 7 * 24 * time.Hour
	// MaxWatchKinds bounds the kinds one watch holds.
	MaxWatchKinds = 50
	// KindRefLen is how many characters of a kind's Key its task's ref
	// (kindRef) holds after RefPrefix.
	KindRefLen = 12
	// MaxOld bounds the old versions one watch keeps, the newest.
	MaxOld = 100
	// MaxWatches bounds the watches open for one repository: past it a
	// merge isn't watched, and its task says nothing after the merge.
	MaxWatches = 500
)

// The states of a watch. Watching is the only one that changes again,
// but for a reopened task, whose next merge starts a new watch.
const (
	Watching = "watching" // merged; deploy or quiet still to come
	Fixed    = "fixed"    // quiet for QuietFor after the deploy
	Reopened = "reopened" // seen again after the first fix
	ToPerson = "person"   // seen again after the second fix: Needs you
	Unseen   = "unseen"   // no deploy known: never says fixed
	Released = "released" // a waiting task whose error was seen again
)

// Watch is what is saved about one merged error task.
type Watch struct {
	Ref string // the task
	By  string // AskBy or FixBy, as the task was made
	// Kinds are the kind refs (kindRef) of the errors the task is about.
	Kinds []string
	// Commit is the merged fix; MergedAt when it merged.
	Commit   string
	MergedAt time.Time
	// Fixes is how many fixes of this task merged, this one counted.
	Fixes int
	// WaitsFor is the task whose fix this one waited for ("" for the
	// task that was fixed itself).
	WaitsFor string
	// Old are the versions the kinds were seen in before the fix was
	// deployed, at most MaxOld, newest last.
	Old []string
	// DeployedAt is when the deploy that has the fix finished; zero
	// until it is known.
	DeployedAt time.Time
	State      string
	// Since is when State was reached.
	Since time.Time
	// Version is the version the error was seen again in, when it was.
	Version string
}

// Watches keeps the watches across restarts and server copies.
type Watches interface {
	// StartErrorWatch saves w as ref's watch, replacing a finished one;
	// fixes is how many fixes of ref merged, w's counted. A watch with
	// WaitsFor set watches another task's fix and counts as no fix of ref.
	StartErrorWatch(ctx context.Context, repo string, w Watch) (fixes int, err error)
	// ErrorWatches are repo's watches still Watching.
	ErrorWatches(ctx context.Context, repo string) ([]Watch, error)
	// MoveErrorWatch saves w when ref's watch is still in state from;
	// moved is false when another copy moved it first.
	MoveErrorWatch(ctx context.Context, repo string, w Watch, from string) (moved bool, err error)
	// ErrorVersions are the versions repo's kinds (by kind ref) were seen
	// in, newest last.
	ErrorVersions(ctx context.Context, repo string, kinds []string) ([]string, error)
}

// AfterTasks is what a watch changes on the task list.
type AfterTasks interface {
	// ReopenErrorTask opens the done task ref again for by, adding note.
	// needsYou marks it a Needs-you item.
	ReopenErrorTask(ctx context.Context, repo, ref, by, note string, needsYou bool) error
	// NoteErrorTask adds note to the task ref, open or done.
	NoteErrorTask(ctx context.Context, repo, ref, note string) error
	// CloseErrorTask closes the open task ref as done, adding note.
	CloseErrorTask(ctx context.Context, repo, ref, note string) error
}

// After watches merged error tasks. It holds no Server and no store: the
// server gives it what it needs.
type After struct {
	Watches Watches
	Tasks   AfterTasks
	Deploys deploy.Store
	// Waits ends a waiting task's wait when it closes; nil: no waiting
	// task is watched.
	Waits Waits
	// Act gives repo's app_errors.act in force: a task opens again for an
	// agent only while it is ActFix. nil: as the task was made.
	Act func(ctx context.Context, repo string) string
	Now func() time.Time
}

// Merged starts watching ref after its fix, commit, merged at at: by is
// how the task was made and kinds its kinds (kindRef); a task for one
// kind may leave them out. The tasks waiting for ref (Waits) are watched
// with it, each on its own error.
func (a *After) Merged(ctx context.Context, repo, ref, by, commit string, kinds []string, at time.Time) error {
	repo = strings.ToLower(repo)
	if len(kinds) == 0 && !strings.HasPrefix(ref, RefPrefix+"many-") {
		kinds = []string{ref}
	}
	if len(kinds) == 0 || commit == "" || !strings.HasPrefix(ref, RefPrefix) {
		return errors.New("app errors: a merged task needs its kinds and its commit")
	}
	open, err := a.Watches.ErrorWatches(ctx, repo)
	if err != nil {
		return err
	}
	if len(open) >= MaxWatches {
		return nil
	}
	w := Watch{Ref: ref, By: by, Kinds: bound(kinds), Commit: commit, MergedAt: at.UTC(), State: Watching, Since: at.UTC()}
	if w.Old, err = a.Watches.ErrorVersions(ctx, repo, w.Kinds); err != nil {
		return err
	}
	w.Old = keepNewest(w.Old)
	if w.Fixes, err = a.Watches.StartErrorWatch(ctx, repo, w); err != nil {
		return err
	}
	return a.watchWaiting(ctx, repo, w)
}

// watchWaiting starts a watch for each task waiting for w's task.
func (a *After) watchWaiting(ctx context.Context, repo string, w Watch) error {
	if a.Waits == nil {
		return nil
	}
	waits, err := a.Waits.ErrorWaits(ctx, repo)
	if err != nil {
		return err
	}
	var errs []error
	for _, wt := range waits {
		if wt.For != w.Ref {
			continue
		}
		ww := w
		ww.Ref, ww.By, ww.Kinds, ww.WaitsFor, ww.Fixes = wt.Ref, wt.Task.By, bound(wt.Covers()), w.Ref, 0
		if ww.Old, err = a.Watches.ErrorVersions(ctx, repo, ww.Kinds); err == nil {
			ww.Old = keepNewest(ww.Old)
			_, err = a.Watches.StartErrorWatch(ctx, repo, ww)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// Saw is told the errors as they are saved: a sighting in a version with
// the fix, after its deploy, ends the watch of the kind's task.
func (a *After) Saw(ctx context.Context, repo string, reports []Report) error {
	if len(reports) == 0 {
		return nil
	}
	return a.each(ctx, repo, func(w Watch, f deploy.Fact, found bool) (Watch, bool) {
		w = deployed(w, f, found)
		for _, r := range reports {
			if !slices.Contains(w.Kinds, kindRef(r)) {
				continue
			}
			if w.WaitsFor != "" || again(w, r) {
				return seenAgain(w, r), true
			}
			if r.Version != "" && !slices.Contains(w.Old, r.Version) && (w.DeployedAt.IsZero() || r.At.Before(w.DeployedAt)) {
				w.Old = keepNewest(append(w.Old, r.Version)) // still the old version
			}
		}
		return w, false
	})
}

// Tick decides what time alone decides, from saved facts: quiet for
// QuietFor after the deploy, or no deploy known. The server calls it on
// repo's pace.
func (a *After) Tick(ctx context.Context, repo string) error {
	now := a.Now().UTC()
	return a.each(ctx, repo, func(w Watch, f deploy.Fact, found bool) (Watch, bool) {
		w = deployed(w, f, found)
		switch {
		case !w.DeployedAt.IsZero() && now.Sub(w.DeployedAt) >= QuietFor:
			w.State = Fixed
		case w.DeployedAt.IsZero() && (now.Sub(w.MergedAt) >= DeployWithin || !found || f.LastDeploy.IsZero()):
			w.State = Unseen
		default:
			return w, false
		}
		w.Since = now
		return w, true
	})
}

// each runs step on each of repo's open watches with repo's saved deploy
// fact, and saves what changed: done true moves the watch to its new
// state and tells the task; otherwise new old versions or the deploy's
// time are kept. A watch another copy moved first is left to it.
func (a *After) each(ctx context.Context, repo string, step func(Watch, deploy.Fact, bool) (Watch, bool)) error {
	repo = strings.ToLower(repo)
	open, err := a.Watches.ErrorWatches(ctx, repo)
	if err != nil || len(open) == 0 {
		return err
	}
	f, found, err := a.Deploys.DeployFact(ctx, repo)
	if err != nil {
		return err
	}
	var errs []error
	for _, w := range open {
		next, done := step(w, f, found)
		if !done {
			if !next.DeployedAt.Equal(w.DeployedAt) || !slices.Equal(next.Old, w.Old) {
				_, err := a.Watches.MoveErrorWatch(ctx, repo, next, Watching)
				errs = append(errs, err)
			}
			continue
		}
		moved, err := a.Watches.MoveErrorWatch(ctx, repo, next, Watching)
		if err != nil || !moved {
			errs = append(errs, err)
			continue
		}
		errs = append(errs, a.tell(ctx, repo, next))
	}
	return errors.Join(errs...)
}

// deployed is w with the time its fix was deployed, when the saved fact
// shows it: the fix's own commit deployed, or a commit that became the
// newest more than ClockSkew after the fix merged (so it holds the fix).
func deployed(w Watch, f deploy.Fact, found bool) Watch {
	if !w.DeployedAt.IsZero() || !found || !f.Deployed || f.DeployedAt.IsZero() {
		return w
	}
	if strings.EqualFold(f.Commit, w.Commit) || f.First.After(w.MergedAt.Add(ClockSkew)) {
		w.DeployedAt = f.DeployedAt.UTC()
	}
	return w
}

// again says whether r, of one of w's kinds, is the error seen again in a
// version with the fix (a waiting task's error seen at all ends its wait,
// as Release says, and is never checked here): after the deploy, in a version not seen before
// it, or with no version more than NoVersionAfter after it.
func again(w Watch, r Report) bool {
	if w.DeployedAt.IsZero() || r.At.Before(w.DeployedAt) {
		return false
	}
	if r.Version == "" {
		return r.At.Sub(w.DeployedAt) > NoVersionAfter
	}
	return !slices.Contains(w.Old, r.Version)
}

// seenAgain is w once r was seen again: a waiting task's wait ends (its
// task is handed out by Release), the first fix's task opens again, a
// later fix's goes to a person.
func seenAgain(w Watch, r Report) Watch {
	switch {
	case w.WaitsFor != "":
		w.State = Released
	case w.Fixes >= 2:
		w.State = ToPerson
	default:
		w.State = Reopened
	}
	w.Since, w.Version = r.At.UTC(), r.Version
	return w
}

// tell changes w's task for the state it reached.
func (a *After) tell(ctx context.Context, repo string, w Watch) error {
	switch w.State {
	case Fixed:
		if w.WaitsFor == "" {
			return a.Tasks.NoteErrorTask(ctx, repo, w.Ref, FixedNote)
		}
		if a.Waits == nil {
			return nil
		}
		ended, err := a.Waits.EndErrorWait(ctx, repo, w.Ref)
		if err != nil || !ended {
			return err // handed out already, or by another copy
		}
		return a.Tasks.CloseErrorTask(ctx, repo, w.Ref, fmt.Sprintf(WaitFixedNote, quote1(w.WaitsFor, 60)))
	case Reopened:
		if a.Act != nil {
			w.By = byInForce(w.By, a.Act(ctx, repo))
		}
		return a.Tasks.ReopenErrorTask(ctx, repo, w.Ref, w.By, againNote(w, false), false)
	case ToPerson:
		return a.Tasks.ReopenErrorTask(ctx, repo, w.Ref, AskBy, againNote(w, true), true)
	case Unseen:
		if w.WaitsFor != "" {
			return nil // its wait ends after WaitFor, as Release says
		}
		return a.Tasks.NoteErrorTask(ctx, repo, w.Ref, UnseenNote)
	}
	return nil
}

// What the task says after the deploy.
const (
	FixedNote     = "Fixed: the error wasn't seen in the 48 hours after the fix was deployed."
	WaitFixedNote = "Closed: %s was fixed, and this error wasn't seen in the 48 hours after that fix was deployed."
	UnseenNote    = "Merged. Mergepace can't see your deploys, so it can't tell if the error stopped. To let it see them, pick the workflow that deploys your app in Setup."
)

// againNote is what a reopened task says.
func againNote(w Watch, toPerson bool) string {
	in := "after the fix was deployed"
	if w.Version != "" {
		in = "in version " + quote1(w.Version, MaxName) + ", which has the fix"
	}
	if toPerson {
		return "Opened again: the error was seen again " + in + ", after a second fix. No agent starts on it: decide what to do next, or start it yourself."
	}
	if w.By == AskBy {
		return "Opened again: the error was seen again " + in + ". Start it when you're ready."
	}
	return "Opened again: the error was seen again " + in + ". An agent picks it up next."
}

// bound is kinds without repeats, at most MaxWatchKinds.
func bound(kinds []string) []string {
	out := make([]string, 0, min(len(kinds), MaxWatchKinds))
	for _, k := range kinds {
		if k != "" && !slices.Contains(out, k) && len(out) < MaxWatchKinds {
			out = append(out, k)
		}
	}
	return out
}

// keepNewest is vs cut to its newest MaxOld.
func keepNewest(vs []string) []string {
	if len(vs) > MaxOld {
		vs = vs[len(vs)-MaxOld:]
	}
	return vs
}
