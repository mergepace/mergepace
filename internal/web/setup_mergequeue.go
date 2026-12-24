package web

import (
	"context"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// queues is the merge queues this server has: Server.Queues, or the
// server-wide registry (mergequeue.Queues) when that isn't set.
func (s *Server) queues() *mergequeue.Registry {
	if s.Queues != nil {
		return s.Queues
	}
	return mergequeue.Queues()
}

// mergeQueueFacts are the facts about repo's merge queue (launch design,
// "Batching through the code host's own queue"; #723): merge.queue as
// saved, the queue the server has for that name, whether CI runs on its
// events as the Setup check saved it (SetupMergeQueueCI), and whether
// Mergepace's own check gets them as saved for the server
// (SetupOwnCheck): no read here, so a page view makes no call. ok is false
// while the settings can't be read: no row then, as Mergepace doesn't
// know.
func (s *Server) mergeQueueFacts(ctx context.Context, repo string) (setupcheck.MergeQueue, bool) {
	cfg, ok := s.plannerSettingOf(repo)
	if !ok {
		return setupcheck.MergeQueue{}, false
	}
	reg := s.queues()
	f := setupcheck.MergeQueue{Host: hostName, Queue: cfg.Merge.Queue, Names: reg.Names(), CheckName: CheckName}
	if q, found := reg.Lookup(strings.TrimSpace(cfg.Merge.Queue)); found {
		f.Title, f.Event, f.Example = q.Spec().Title, q.Event(), q.CIExample()
		if ci, ok := s.Setup.(SetupMergeQueueCI); ok && f.Event != "" {
			f.CI = ci.MergeQueueCI(ctx, repo, f.Event)
		}
		if own, ok := s.Setup.(SetupOwnCheck); ok && f.Event != "" {
			f.OwnCheck = own.OwnCheckEvent(ctx, f.Event)
		}
	}
	return f, true
}

// MergeQueueEvent is the event of the merge queue repo's merge.queue names,
// for the Setup check to read whether CI runs on it (#4790): on is false
// while merge.queue is off or not set, names no queue the server has, or
// the settings can't be read, so nothing is read then. While it is on,
// whether Mergepace's own check gets the event is read too, once for the
// whole server when nothing is saved yet (SetupOwnCheck, #4791).
func (s *Server) MergeQueueEvent(repo string) (event string, on bool) {
	cfg, ok := s.plannerSettingOf(repo)
	if !ok {
		return "", false
	}
	q, found := s.queues().Lookup(strings.TrimSpace(cfg.Merge.Queue))
	if !found || strings.TrimSpace(q.Event()) == "" {
		// No queue: the train's CI event, while a train could run.
		return s.trainEvent(repo)
	}
	if own, ok := s.Setup.(SetupOwnCheck); ok {
		own.OwnCheckNeeded()
	}
	return q.Event(), true
}

// SetupTrees are the default branch's file lists for the Setup check's
// merge queue fact (#4790): kept is the one the tree cache keeps for the
// current head, never a read; read reads it through the same cache when
// the head moved (the push webhook says so) or nothing is kept, so pages,
// routing and Setup share one read per head. Without a code host to read,
// read finds none.
func (s *Server) SetupTrees() (kept func(string) (*codehost.Tree, bool), read func(context.Context, string) (*codehost.Tree, bool)) {
	kept = func(repo string) (*codehost.Tree, bool) { return s.trees().Cached(repo) }
	read = func(ctx context.Context, repo string) (*codehost.Tree, bool) {
		host := s.pickerSource(repo)
		if host == nil {
			return nil, false
		}
		return s.trees().Tree(ctx, pickerTrees{host}, repo, "", time.Time{})
	}
	return kept, read
}

// mergeQueueSetup is the merge queue's Setup row (mergeQueueRow) and, when
// Mergepace's own check doesn't get the queue's event and admin (the
// person runs the server: only they change what the install receives),
// the code host's page where that is changed, as saved; an empty link
// otherwise.
func (s *Server) mergeQueueSetup(ctx context.Context, repo string, admin bool) (setupcheck.Row, codehost.Link, bool) {
	f, ok := s.mergeQueueFacts(ctx, repo)
	if !ok {
		return setupcheck.Row{}, codehost.Link{}, false
	}
	row, ok := setupcheck.MergeQueueRow(f)
	if !ok {
		return setupcheck.Row{}, codehost.Link{}, false
	}
	if !admin {
		return setupcheck.AskServerAdmin(row, f), codehost.Link{}, true
	}
	if f.OwnCheck != setupcheck.No {
		return row, codehost.Link{}, true
	}
	own, _ := s.Setup.(SetupOwnCheck)
	if own == nil {
		return row, codehost.Link{}, true
	}
	l, ok := own.OwnCheckLink(ctx)
	if !ok || l.URL == "" || l.Text == "" {
		return row, codehost.Link{}, true
	}
	return row, l, true
}

// mergeQueueRow is the merge queue's Setup row: only while merge.queue
// names a queue (none with it off or not set).
func (s *Server) mergeQueueRow(ctx context.Context, repo string) (setupcheck.Row, bool) {
	f, ok := s.mergeQueueFacts(ctx, repo)
	if !ok {
		return setupcheck.Row{}, false
	}
	return setupcheck.MergeQueueRow(f)
}
