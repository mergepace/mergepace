package web

import (
	"context"

	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
)

// stuckLists is Stuck now for one dispatcher run, worked out at most
// once and only when asked, so the run's readers share it (#256): Full is
// the list as the panel shows it (stuckNow with the task queue), for the
// improver and recovery; Any is the Full list when it was built or will
// be (full), else the list without the task queue, which reads no task
// source: the CI hold, which reads only its ci_not_started item, then adds
// no read of its own. Not safe for concurrent use: one run uses it.
type stuckLists struct {
	s    *Server
	ctx  context.Context
	repo string
	st   route.Status
	q    *route.Queue
	// full: a reader of the Full list comes later in the run (recovery
	// is on), so Any builds that one instead of a second list.
	full bool
	// readAsked: the questions waiting for an answer are read as the page
	// reads them (the improver is on: its run read them before #256).
	// Otherwise only the last kept read counts (stuckNowAsked), so a run
	// on the dispatcher's pace never refreshes them.
	readAsked bool

	fullItems, bareItems []stuck.Item
	haveFull, haveBare   bool
}

// Full is Stuck now with the task queue.
func (l *stuckLists) Full() []stuck.Item {
	if !l.haveFull {
		l.fullItems, l.haveFull = l.s.stuckNowAsked(l.ctx, l.repo, l.st, l.q, l.readAsked), true
	}
	return l.fullItems
}

// Any is the Full list when it is built or wanted, else Stuck now without
// the task queue.
func (l *stuckLists) Any() []stuck.Item {
	if l.haveFull || l.full {
		return l.Full()
	}
	if !l.haveBare {
		l.bareItems, l.haveBare = l.s.stuckNow(l.ctx, l.repo, l.st, nil), true
	}
	return l.bareItems
}
