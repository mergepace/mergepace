package web

// Train marks (#6452): what Mergepace knows of each pull request for its
// merge trains, on one head: held by the fresh-base rule, ready (joined),
// or left out. A train builds once two or more are ready, so every server
// copy must see the same marks: they are saved (TrainMarkStore, the
// database's), not kept in one copy's memory, where two ready pull requests
// whose checks ran on different copies, or before a restart, never met and
// no train formed. Without the store (tests, a server with no database) they
// are kept in this copy's memory, as before; no train runs there anyway
// without a MergeTrainStore.

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/store"
)

// TrainMarkStore keeps train marks (store.DB's). The MergeHolds store keeps
// them when it has these methods, as the database's does (cmd/mergepace).
type TrainMarkStore interface {
	EditTrainMark(ctx context.Context, repo string, pr int, at time.Time, edit func(cur store.TrainMark, found bool) (store.TrainMark, store.TrainMarkEdit)) (store.TrainMark, bool, error)
	TrainMarkOf(ctx context.Context, repo string, pr int) (store.TrainMark, bool, error)
	ReadyTrainMarks(ctx context.Context, repo string, readySince time.Time) ([]store.TrainMark, error)
	DropTrainMarks(ctx context.Context, repo string, prs []int) error
}

// trainMarkStore is where train marks are kept: the test's, the database's
// (on MergeHolds), else this copy's memory.
func (s *Server) trainMarkStore() TrainMarkStore {
	st := s.train()
	if st.markStore != nil {
		return st.markStore
	}
	if ms, ok := s.MergeHolds.(TrainMarkStore); ok {
		return ms
	}
	return memTrainMarks{st}
}

// trainMarkEdit edits pull request pr's mark in repo (TrainMarkStore's
// EditTrainMark), bounded by trainSavedFor.
func (s *Server) trainMarkEdit(ctx context.Context, repo string, pr int, edit func(cur store.TrainMark, found bool) (store.TrainMark, store.TrainMarkEdit)) (store.TrainMark, bool, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
	defer cancel()
	return s.trainMarkStore().EditTrainMark(ctx, repo, pr, s.Now(), edit)
}

// trainMarkOf reads pull request pr's mark in repo, bounded by
// trainSavedFor.
func (s *Server) trainMarkOf(ctx context.Context, repo string, pr int) (store.TrainMark, bool, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
	defer cancel()
	return s.trainMarkStore().TrainMarkOf(ctx, repo, pr)
}

// trainMarksWarn logs the warnings about marks that can't be read or
// saved, per repository.
func (s *Server) trainMarksWarn(repo, msg string, err error) {
	if s.mergeLogLimits().brake.allow(repo, s.Now()) {
		s.Log.Warn(msg, "repo", repo, "err", err)
	}
}

// readyMarks is repo's pull requests ready for a train at now: joined on
// their head in the last trainReadyFor, and not left out on it, each with
// its waiting time (First) as Since. A pull
// request whose latest decision on this copy, made after it joined, is about
// another head moved on since: it joins again with that head's check. A
// decision older than the mark (another copy marked it later) says nothing.
func (s *Server) readyMarks(ctx context.Context, repo string, now time.Time) ([]mergequeue.Ready, error) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
	marks, err := s.trainMarkStore().ReadyTrainMarks(rctx, repo, now.Add(-trainReadyFor+time.Nanosecond))
	cancel()
	if err != nil {
		return nil, err
	}
	out := make([]mergequeue.Ready, 0, len(marks))
	for _, m := range marks {
		if m.Left || m.Ready.IsZero() || now.Sub(m.Ready) >= trainReadyFor || m.PR <= 0 {
			continue
		}
		if ans, at, ok := s.keptDecision(repo, m.PR); ok && ans.Head != m.Head && at.After(m.Ready) {
			continue
		}
		since := m.First // its waiting time; a mark saved without one, since it joined
		if since.IsZero() || since.After(m.Ready) {
			since = m.Ready
		}
		out = append(out, mergequeue.Ready{Number: m.PR, Head: m.Head, Since: since})
	}
	slices.SortFunc(out, func(a, b mergequeue.Ready) int {
		if c := a.Since.Compare(b.Since); c != 0 {
			return c
		}
		return a.Number - b.Number
	})
	return out, nil
}

// trainForming is repo's pull requests ready for a train while a train
// forms or runs (trainOn, and two or more ready, or any while the train
// after a stop is being gathered: trainGathering, #1043): none of them is
// brought up to date on its own (mayCatchUp), so they go into one train
// instead of being updated and tested one by one. nil when trains are off or
// the marks can't be read: branch updates go on as without trains. Once the
// gather ends with one ready, it is brought up to date at the next dispatch,
// as without trains.
func (s *Server) trainForming(repo string) map[int]bool {
	if s.trainStore() == nil {
		return nil
	}
	ctx := context.Background()
	if !s.trainOn(ctx, repo) {
		return nil
	}
	ready, err := s.readyMarks(ctx, repo, s.Now())
	if err != nil {
		s.trainMarksWarn(repo, "merge train: couldn't read which pull requests are ready; branch updates go on as without trains", err)
		return nil
	}
	if len(ready) == 0 || len(ready) < 2 && !trainGathering(&s.train().gathers, repo, s.Now()) {
		return nil
	}
	out := make(map[int]bool, len(ready))
	for _, r := range ready {
		out[r.Number] = true
	}
	return out
}

// trainGathering says whether repo's first train after a stop is still
// being gathered at now in gs, this copy's gathers (mergequeue.Gather.On):
// more pull requests may join it, so one ready so far waits for them
// instead of being brought up to date and tested on its own, then again in
// the train.
func trainGathering(gs *mergequeue.Gathers, repo string, now time.Time) bool {
	g, ok := gs.Get(repo)
	return ok && g.On(now)
}

// trainFormingWhy is why a pull request ready for a train isn't brought up
// to date on its own (mayCatchUp).
const trainFormingWhy = "Ready to be tested with the next group"

// memTrainMarks keeps train marks in this copy's memory (trainState.marks):
// the store when none is saved.
type memTrainMarks struct{ st *trainState }

func (m memTrainMarks) EditTrainMark(_ context.Context, repo string, pr int, at time.Time, edit func(cur store.TrainMark, found bool) (store.TrainMark, store.TrainMarkEdit)) (store.TrainMark, bool, error) {
	k := checkKey(repo, pr)
	m.st.mu.Lock()
	defer m.st.mu.Unlock()
	old, found := m.st.marks.Get(k)
	cur := old.saved(pr)
	next, what := edit(cur, found)
	switch what {
	case store.TrainMarkDrop:
		m.st.marks.Delete(k)
		return store.TrainMark{}, false, nil
	case store.TrainMarkSave:
		next.PR, next.Updated = pr, at
		m.st.marks.Put(k, trainMarkOf(next))
		return next, true, nil
	}
	return cur, found, nil
}

func (m memTrainMarks) TrainMarkOf(_ context.Context, repo string, pr int) (store.TrainMark, bool, error) {
	m.st.mu.Lock()
	defer m.st.mu.Unlock()
	old, found := m.st.marks.Get(checkKey(repo, pr))
	return old.saved(pr), found, nil
}

func (m memTrainMarks) ReadyTrainMarks(_ context.Context, repo string, readySince time.Time) ([]store.TrainMark, error) {
	prefix := strings.ToLower(repo) + "#"
	m.st.mu.Lock()
	defer m.st.mu.Unlock()
	var out []store.TrainMark
	m.st.marks.Range(func(k string, t trainMark) bool {
		if !strings.HasPrefix(k, prefix) || t.left || t.ready.IsZero() || t.ready.Before(readySince) {
			return true
		}
		if n, err := strconv.Atoi(strings.TrimPrefix(k, prefix)); err == nil && n > 0 {
			out = append(out, t.saved(n))
		}
		return true
	})
	return out, nil
}

func (m memTrainMarks) DropTrainMarks(_ context.Context, repo string, prs []int) error {
	m.st.mu.Lock()
	defer m.st.mu.Unlock()
	for _, pr := range prs {
		m.st.marks.Delete(checkKey(repo, pr))
	}
	return nil
}

// saved is t as the store keeps it, for pull request pr.
func (t trainMark) saved(pr int) store.TrainMark {
	if t.head == "" {
		return store.TrainMark{}
	}
	return store.TrainMark{PR: pr, Head: t.head, Held: t.held, Ready: t.ready, First: t.first, Left: t.left}
}

// trainMarkOf is a saved mark as this copy's memory keeps it.
func trainMarkOf(m store.TrainMark) trainMark {
	return trainMark{head: m.Head, held: m.Held, ready: m.Ready, first: m.First, left: m.Left}
}
