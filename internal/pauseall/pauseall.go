// Package pauseall walks a list of repositories to pause or resume them one
// by one, and finds the pauses one press made so that "Resume all" ends only
// those. It knows nothing of pages or settings: what to do to one repository
// is a function the caller passes in.
package pauseall

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/safe"
)

// Limit is how many repositories are changed at once: a team with hundreds
// of repositories doesn't make hundreds of saves and access checks together.
const Limit = 4

// Stamp is the time a press puts on every pause it makes (its "since"), so
// that Group finds them again. Whole seconds: the saved time keeps no more
// than the database does.
func Stamp(now time.Time) time.Time { return now.UTC().Truncate(time.Second) }

// Outcome is what a walk did, each list in the order of the repositories
// given.
type Outcome struct {
	// Changed were paused (or resumed) by this walk.
	Changed []string
	// Already needed nothing: they were paused already (or not paused).
	Already []string
	// Failed couldn't be changed; Reasons says why, for the same names.
	Failed  []string
	Reasons map[string]string
}

// Walk calls do for each of repos, at most limit at once (Limit when limit
// is less than 1), and sorts the answers. do reports whether it changed
// anything, or a reason why it couldn't (an error's text is what a person
// reads, so it must be written for them). A cancelled ctx makes the
// repositories not yet started fail with its error.
func Walk(ctx context.Context, repos []string, limit int, do func(ctx context.Context, repo string) (changed bool, err error)) Outcome {
	if limit < 1 {
		limit = Limit
	}
	type answer struct {
		changed bool
		err     error
	}
	got := make([]answer, len(repos))
	var wg sync.WaitGroup
	gate := make(chan struct{}, limit)
	for i, repo := range repos {
		gate <- struct{}{}
		wg.Add(1)
		safe.Go("pauseall", func() {
			defer wg.Done()
			defer func() { <-gate }()
			defer func() {
				if v := recover(); v != nil { // one repository never stops the others
					got[i].err = errPanic
				}
			}()
			if err := ctx.Err(); err != nil {
				got[i].err = err
				return
			}
			got[i].changed, got[i].err = do(ctx, repo)
		})
	}
	wg.Wait()
	out := Outcome{Reasons: map[string]string{}}
	for i, repo := range repos {
		switch a := got[i]; {
		case a.err != nil:
			out.Failed = append(out.Failed, repo)
			out.Reasons[repo] = a.err.Error()
		case a.changed:
			out.Changed = append(out.Changed, repo)
		default:
			out.Already = append(out.Already, repo)
		}
	}
	return out
}

type walkErr string

func (e walkErr) Error() string { return string(e) }

const errPanic = walkErr("Something went wrong here. Try again in a minute.")

// Mark is one repository's pause in force.
type Mark struct {
	Repo, By string
	Since    time.Time
}

// Group is the repositories that the latest press of by made: of the pauses
// by by, those that have the latest "since". Pauses by others, and ones by
// by made on their own at another time, aren't in it.
func Group(marks []Mark, by string) []string {
	var last time.Time
	for _, m := range marks {
		if m.By == by && m.Since.After(last) {
			last = m.Since
		}
	}
	if last.IsZero() {
		return nil
	}
	var out []string
	for _, m := range marks {
		if m.By == by && m.Since.Equal(last) {
			out = append(out, m.Repo)
		}
	}
	slices.Sort(out)
	return out
}
