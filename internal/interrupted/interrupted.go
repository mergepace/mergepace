// Package interrupted is the interrupted state of a task
// (docs/design/resume/README.md, section 3; #1467): a run that stopped
// (out of credits, a time limit, a crash) while it held a claim, with no
// hand-off and no pull request, left its task interrupted, not failed. The
// task's files stay held for its continuation, the task goes first among
// the tasks of its label, and the stop isn't counted as a claim given back.
// Only a task whose runs stopped Most times in a row with nothing new pushed
// is set aside for a person.
//
// This package holds the facts and the arithmetic over them; the router
// (internal/route) acts on them, and the database keeps them, so a restart
// or another server copy reads the same.
package interrupted

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"
)

// Why a run stopped, as far as Mergepace knows it (Stop.Why). Fixed words,
// never text from the run.
const (
	// WhyQuiet: the claim ran out with no call from its run.
	WhyQuiet = "quiet"
	// WhyStalled: the claim was ended as stalled (its run stopped working
	// on it while it still called in).
	WhyStalled = "stalled"
	// WhyComputerQuiet: the claim was ended because the run's computer went
	// quiet (asleep, off or offline).
	WhyComputerQuiet = "computer_quiet"
	// WhyRunEnded: the run sent its final report, or its worker ended the
	// start, while it still held the claim.
	WhyRunEnded = "run_ended"
)

// Most is how many stops in a row with nothing new pushed set a task aside
// for a person.
const Most = 3

// Stop is a task's interrupted state: its newest stop, and how many came in
// a row with nothing new pushed.
type Stop struct {
	// Task is the task's ref.
	Task string
	// Start is the start ID the run was started with, "" for a run
	// Mergepace didn't start.
	Start string
	// Account is the account the run called in as (the login in front of
	// its agent name), and Agent its agent name.
	Account string
	Agent   string
	// Why is why it stopped (WhyQuiet, WhyStalled, WhyComputerQuiet, WhyRunEnded), "" when
	// not known.
	Why string
	// Head is the commit of the task's pushed branch when it stopped, ""
	// when none was found; SavedAt when that commit was made: when its
	// work was last saved (zero: never, or not known).
	Head    string
	SavedAt time.Time
	// Paths are the files the claim held, kept held for its continuation.
	Paths []string
	// At is when the stop was saved.
	At time.Time
	// InARow is how many stops in a row, this one included, came with
	// nothing new pushed (the same Head as the one before).
	InARow int
}

// After is s counted after prev, the task's stop before it (nil: none):
// InARow goes on when nothing new was pushed in between (the same Head),
// and starts at 1 otherwise.
func After(prev *Stop, s Stop) Stop {
	s.InARow = 1
	if prev != nil && prev.Head == s.Head {
		s.InARow = prev.InARow + 1
	}
	return s
}

// SetAside says whether the task waits for a person: its runs stopped Most
// times in a row with nothing new pushed. Its files are then free, and it
// isn't handed out until a person hands it out again.
func (s Stop) SetAside() bool { return s.InARow >= Most }

// Memory keeps stops in memory, one per task of each repository, at most
// most per repository (the oldest go first), with the methods of the
// router's store (route.InterruptedStore): for tests. The database keeps
// them on a server.
type Memory struct {
	mu   sync.Mutex
	rows map[string][]Stop // by repository, lower case; newest first
}

// SaveInterrupted keeps s for repo, counted after the task's stop before it
// (After), and returns it as kept. Stops saved more than keep before s.At,
// and past most, the oldest, are dropped.
func (m *Memory) SaveInterrupted(_ context.Context, repo string, s Stop, keep time.Duration, most int) (Stop, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rows == nil {
		m.rows = map[string][]Stop{}
	}
	key := strings.ToLower(repo)
	list := m.rows[key]
	var prev *Stop
	if i := slices.IndexFunc(list, func(o Stop) bool { return strings.EqualFold(o.Task, s.Task) }); i >= 0 {
		p := list[i]
		prev = &p
		list = slices.Delete(slices.Clone(list), i, i+1)
	}
	s = After(prev, s)
	s.Paths = slices.Clone(s.Paths)
	list = append([]Stop{s}, list...)
	list = slices.DeleteFunc(list, func(o Stop) bool { return !o.At.After(s.At.Add(-keep)) })
	if len(list) > most {
		list = list[:max(most, 0)]
	}
	m.rows[key] = list
	return s, nil
}

// InterruptedTasks is repo's stops, at most most, the newest first.
func (m *Memory) InterruptedTasks(_ context.Context, repo string, most int) ([]Stop, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := m.rows[strings.ToLower(repo)]
	out := make([]Stop, 0, min(len(list), max(most, 0)))
	for _, s := range list {
		if len(out) == most {
			break
		}
		s.Paths = slices.Clone(s.Paths)
		out = append(out, s)
	}
	return out, nil
}

// EndInterrupted drops repo's stop of task saved at or before through: a
// newer one is kept.
func (m *Memory) EndInterrupted(_ context.Context, repo, task string, through time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := strings.ToLower(repo)
	if len(m.rows[key]) == 0 {
		return nil
	}
	m.rows[key] = slices.DeleteFunc(slices.Clone(m.rows[key]), func(o Stop) bool {
		return strings.EqualFold(o.Task, task) && !o.At.After(through)
	})
	return nil
}

// List is repo's stops, at most most, the newest first (InterruptedTasks
// without its context, for tests).
func (m *Memory) List(repo string, most int) []Stop {
	out, _ := m.InterruptedTasks(context.Background(), repo, most)
	return out
}
