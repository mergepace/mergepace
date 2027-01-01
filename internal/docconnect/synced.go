package docconnect

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/store"
)

// When a company's sign-in turns a person off, removes them or takes them
// out of a group (#1681; internal/scim): the document connections they
// signed in for are checked at once, as when a role is removed in
// Mergepace (Leaver.Account), not only before the next read. Who is
// checked comes from what is saved: the code host accounts linked to the
// person's company sign-in (or to the ID they had before the company gave
// them another), in each code account of the workspace. A
// person with none starts nothing. The check runs in the background after
// the change is saved, so the company's call is answered as before
// whatever it finds; a check that fails stops nothing, and the one before
// each read still runs.
//
// Many changes in a burst make one check: while a workspace's check runs,
// the people of later changes wait in one set, checked together once it
// ends. No timer.

// SyncedStore says whom company sync's changes about people reach, from
// what is saved (*store.DB is one).
type SyncedStore interface {
	SyncLeaving(ctx context.Context, workspace string, people []string) (store.SyncLeaving, error)
}

var _ SyncedStore = (*store.DB)(nil)

// maxWaiting is the most people of one workspace waiting for a check; past
// it, a change starts none (the check before the next read still runs).
const maxWaiting = 20000

// syncedWait bounds one check.
const syncedWait = time.Minute

// Synced starts the check for the people company sync changed. Its zero
// value isn't usable: set every field but Log.
type Synced struct {
	Leaver  *Leaver
	Store   SyncedStore
	Conns   Lister
	Sources func() []sources.DocSource
	// Go runs f in the background (the server's goBackground).
	Go  func(name string, f func())
	Log *slog.Logger

	mu      sync.Mutex
	waiting map[string]map[string]bool // workspace: people
	running map[string]bool            // workspace: a check runs
}

// Left says company sync may have taken their role from people (the
// company's IDs of them, scim.Person.ID, or scim.FormerID of an externalId
// a person had before, #1749) in workspace (its ID): a check starts, or
// joins the one waiting. It never blocks on the check.
func (s *Synced) Left(workspace string, people []string) {
	if s == nil || s.Leaver == nil || s.Store == nil || s.Conns == nil || s.Go == nil || workspace == "" || len(people) == 0 {
		return
	}
	s.mu.Lock()
	if s.waiting == nil {
		s.waiting, s.running = map[string]map[string]bool{}, map[string]bool{}
	}
	set := s.waiting[workspace]
	if set == nil {
		set = map[string]bool{}
		s.waiting[workspace] = set
	}
	dropped := 0
	for _, p := range people {
		if p == "" || set[p] {
			continue
		}
		if len(set) >= maxWaiting {
			dropped++
			continue
		}
		set[p] = true
	}
	start := !s.running[workspace]
	s.running[workspace] = true
	s.mu.Unlock()
	if dropped > 0 && s.Log != nil {
		s.Log.Warn("documents: too many people waiting for the company sync check; they are checked again before the next read", "workspace", workspace, "people", dropped)
	}
	if start {
		s.Go("documents: company sync may have taken a role", func() { s.run(workspace) })
	}
}

// run checks workspace's waiting people until none wait.
func (s *Synced) run(workspace string) {
	for {
		s.mu.Lock()
		people := slices.Sorted(maps.Keys(s.waiting[workspace]))
		delete(s.waiting, workspace)
		if len(people) == 0 {
			delete(s.running, workspace)
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
		s.check(workspace, people)
	}
}

// check is one check of people in workspace. It logs counts only: never a
// person's name, email or groups.
func (s *Synced) check(workspace string, people []string) {
	ctx, cancel := context.WithTimeout(context.Background(), syncedWait)
	defer cancel()
	leaving, err := s.Store.SyncLeaving(ctx, workspace, people)
	if err != nil {
		s.warn(workspace, err)
		return
	}
	if len(leaving.Accounts) == 0 {
		return
	}
	accounts := map[int64]bool{}
	for _, a := range leaving.Accounts {
		accounts[a] = true
	}
	var all []sources.DocSource
	if s.Sources != nil {
		all = s.Sources()
	}
	stopped := 0
	for _, code := range leaving.Sources {
		n, err := s.Leaver.Accounts(ctx, s.Conns, all, code.Key, code.Login, accounts)
		stopped += n
		if err != nil {
			s.warn(workspace, err)
		}
	}
	if stopped > 0 && s.Log != nil {
		s.Log.Info("documents: stopped connections whose signer the company turned off", "workspace", workspace, "connections", stopped)
	}
}

func (s *Synced) warn(workspace string, err error) {
	if s.Log != nil {
		s.Log.Warn("documents: couldn't check whether someone the company turned off signed in for a connection; checked again before the next read",
			"workspace", workspace, "err", err)
	}
}
