package dispatch

import (
	"context"
	"errors"
	"hash/fnv"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
)

// failWaits is how long a launcher waits after its 1st, 2nd, 3rd failed
// answer in a row; from the 4th on it waits LimitWindow.
var failWaits = [...]time.Duration{2 * time.Minute, 5 * time.Minute, 15 * time.Minute}

// FailWait is how long a launcher waits before it is tried again after
// its nth failed answer in a row (n counts from 1): a short, growing wait,
// so one passing failure doesn't take a launcher out for an hour, and a
// launcher that keeps failing can't use the day's budget in minutes. A
// 429 isn't this: it waits as long as its Retry-After says.
func FailWait(n int) time.Duration {
	if n >= 1 && n <= len(failWaits) {
		return failWaits[n-1]
	}
	return LimitWindow
}

// failStreak is how many failed answers in a row, ending at the latest of
// fails, there are: the answers with no gap over failStreakGap between
// them. fails is in no order.
func failStreak(fails []time.Time) (n int, latest time.Time) {
	if len(fails) == 0 {
		return 0, time.Time{}
	}
	s := slices.Clone(fails)
	slices.SortFunc(s, func(a, b time.Time) int { return b.Compare(a) })
	latest, prev := s[0], s[0]
	for _, t := range s {
		if prev.Sub(t) > failStreakGap {
			break
		}
		n++
		prev = t
	}
	return n, latest
}

// Backoff is why Mergepace holds a launcher back after failed or limited
// answers, and until when (BackoffOf).
type Backoff struct {
	// Limited is true for a 429 (the launcher's limit), false for failed
	// answers.
	Limited bool
	// Since is its latest failed or limited answer; Until is when
	// Mergepace tries it again. Failures is how many failed answers in a
	// row (0 when Limited).
	Since, Until time.Time
	Failures     int
	// StartID is the start of that latest answer: its saved detail says why.
	StartID string
}

// WaitsForWork is true for a launcher kind that is a worker waiting for
// work (launcher.Availability): a failed answer from it isn't held back,
// because nobody confirmed, which frees the budget (#470). The run and the
// Agents page ask here, so they agree.
func WaitsForWork(k launcher.Kind) bool {
	_, ok := k.(launcher.Availability)
	return ok
}

// BackoffOf is the hold on launcher id at now, read from starts (its starts
// of the last BudgetWindow) the same way a run reads it (newPool), for the
// Agents page: false when it isn't held back for a failed or limited answer.
// A 429 holds until the time saved with its start (the launcher's own
// Retry-After, limitEnd), as in a run.
func BackoffOf(id string, waiting bool, starts []launcher.Start, now time.Time) (Backoff, bool) {
	var fails []time.Time
	var sent time.Time
	var limited, failed launcher.Start
	var limitedEnd time.Time
	for _, st := range starts {
		if st.LauncherID != id {
			continue
		}
		switch st.Result {
		case launcher.ResultSent:
			if st.At.After(sent) {
				sent = st.At
			}
		case launcher.ResultFailed:
			if waiting {
				continue
			}
			fails = append(fails, st.At)
			if st.At.After(failed.At) {
				failed = st
			}
		case launcher.ResultLimited:
			// The answer whose wait ends last holds it, as in a run.
			if end := limitEnd(st); end.After(limitedEnd) || (end.Equal(limitedEnd) && st.At.After(limited.At)) {
				limited, limitedEnd = st, end
			}
		}
	}
	var out Backoff
	var found bool
	if !limited.At.IsZero() && limitedEnd.After(now) {
		out, found = Backoff{Limited: true, Since: limited.At, Until: limitedEnd, StartID: limited.ID}, true
	}
	var after []time.Time
	for _, t := range fails {
		if t.After(sent) {
			after = append(after, t)
		}
	}
	if n, at := failStreak(after); n > 0 {
		if until := at.Add(FailWait(n)); until.After(now) && (!found || at.After(out.Since)) {
			out, found = Backoff{Since: at, Until: until, Failures: n, StartID: failed.ID}, true
		}
	}
	return out, found
}

const (
	// CantApproveSameAccount: the runs sign in as the builders' account.
	CantApproveSameAccount CantApprove = "same_account"
	// CantApproveNoKey: two runs in a row got no approval key from start_info
	// (#2429).
	CantApproveNoKey CantApprove = "no_key"
)

// Offset is when in each minute the backstop runs repo: a hash of its
// lower-case name, so repositories are spread over the minute and each
// keeps its own second.
func Offset(repo string) time.Duration {
	h := fnv.New32a()
	h.Write([]byte(strings.ToLower(repo)))
	return time.Duration(h.Sum32()%60) * time.Second
}

// waitingIDs are the IDs of the launchers that start only a waiting worker.
func (p *pool) waitingIDs() map[string]bool {
	waiting := map[string]bool{}
	for _, s := range p.slots {
		if _, ok := s.kind.(launcher.Availability); ok {
			waiting[s.l.ID] = true
		}
	}
	return waiting
}

// RuleTest is the Rule of a launcher's test start (a start with no task,
// made when a launcher is saved or someone presses Test). It never counts
// against the day's budget (#2584).
const RuleTest = "test"

// StartsUsed is how many of starts (a repository's starts in the last
// BudgetWindow) count against its daily budget: all but test starts and
// the failed starts of launchers that start only a waiting worker (waiting
// reports those by launcher ID; nil means none), where nothing was there
// to take the work.
func StartsUsed(starts []launcher.Start, waiting func(launcherID string) bool) int {
	n := 0
	for _, s := range starts {
		if counts(s, waiting) {
			n++
		}
	}
	return n
}

// UsedToday is how many starts use up repo's daily budget in the window
// from since, for the starts RecentStarts listed (newest first). It counts
// the list, unless the list is as long as one read can be: it may be cut
// then (a daily limit above launcher.MaxStartsRead), so the database counts
// them (db, a launcher.StartCounter). A store that can't count, or a count
// that fails, is an error: callers treat the budget as used up (fail
// closed), never as the cut list's count. The times are those of the
// counted starts, only when the list was whole (nil otherwise: when the
// next start is allowed is then not known).
func UsedToday(ctx context.Context, db any, repo string, since time.Time, starts []launcher.Start, waiting map[string]bool) (int, []time.Time, error) {
	wait := func(id string) bool { return waiting[id] }
	if len(starts) < launcher.MaxStartsRead {
		var times []time.Time
		for _, s := range starts {
			if counts(s, wait) {
				times = append(times, s.At)
			}
		}
		return len(times), times, nil
	}
	sc, ok := db.(launcher.StartCounter)
	if !ok {
		return 0, nil, errors.New("the starts can't be counted past the newest 1,000")
	}
	ids := make([]string, 0, len(waiting))
	for id, w := range waiting {
		if w {
			ids = append(ids, id)
		}
	}
	n, err := sc.CountStarts(ctx, repo, since, ids)
	return n, nil, err
}

// counts reports whether start s counts against the daily budget (see
// StartsUsed).
func counts(s launcher.Start, waiting func(launcherID string) bool) bool {
	if s.Rule == RuleTest {
		return false
	}
	return s.Result != launcher.ResultFailed || waiting == nil || !waiting(s.LauncherID)
}
