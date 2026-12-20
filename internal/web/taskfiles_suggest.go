package web

import (
	"context"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/recovery"
)

// Task files suggestions in the server (docs/design/recovery/README.md,
// "Other uses of the helper"; #160): for a ready task with no file list,
// the repository's helper suggests one from Mergepace's own facts
// (recovery.TaskFilesFacts: the task's number, labels and the files that
// changed together in recent merged pull requests; never its title or
// body). Only paths that exist in the repository are kept. It is made
// once per task and file list: a page that shows it again, or another
// run, never asks again. It counts against the same monthly checks as
// recovery (askPicks), is a suggestion a person accepts and is never
// written by Mergepace itself. With rules only (or an agent helper)
// nothing is made.

const (
	// taskFilesMemory bounds how many suggestions one server copy keeps.
	taskFilesMemory = 2000
	// taskFilesRetryAfter is how long a task whose helper didn't answer
	// waits before one more try.
	taskFilesRetryAfter = 10 * time.Minute
	// taskFilesTimeout bounds one ask, the helper's answer included.
	taskFilesTimeout = 30 * time.Second
)

// TaskFilesSuggestion is a made suggestion: the files (existing paths, at
// most recovery.MaxTaskFilesAnswer) and who suggested them.
type TaskFilesSuggestion struct {
	Files []string
	By    string
}

// Label is the words shown with the files.
func (t TaskFilesSuggestion) Label() string { return "Suggested by " + t.By }

type taskFilesEntry struct {
	sug   TaskFilesSuggestion
	made  bool
	at    time.Time
	final bool // nothing to retry; a failed ask is retried after taskFilesRetryAfter
}

// taskFilesMem is the suggestions made on this copy and the keys being made.
type taskFilesMem struct {
	cache  *listcache.LRU[string, taskFilesEntry]
	making map[string]bool
}

// taskFilesMemory is the suggestions' memory, made when missing; the
// caller holds recoveryMemory().mu.
func (m *recoveryMem) taskFilesMemory() *taskFilesMem {
	if m.taskFiles == nil {
		m.taskFiles = &taskFilesMem{
			cache:  listcache.NewLRU[string, taskFilesEntry](taskFilesMemory, taskFilesMemory, func(string) string { return "" }),
			making: map[string]bool{},
		}
	}
	return m.taskFiles
}

func taskFilesCacheKey(repo string, f recovery.TaskFilesFacts) string {
	return strings.ToLower(repo) + "|" + recovery.TaskFilesKey(f)
}

// TaskFilesKept is the suggestion already made for f's task, with no ask
// and no read of any other service: what a page shows first.
func (s *Server) TaskFilesKept(repo string, f recovery.TaskFilesFacts) (TaskFilesSuggestion, bool) {
	m := s.recoveryMemory()
	e, ok := recoveryCacheGet(m, func() *listcache.LRU[string, taskFilesEntry] { return m.taskFilesMemory().cache }, taskFilesCacheKey(repo, f))
	return e.sug, ok && e.made
}

// MakeTaskFiles makes f's suggestion when none is kept and the
// repository's helper is a model with checks left this month, then keeps
// and returns it. exists says whether a path is in the repository (from
// saved data, never a read on a page's request path); only such paths are
// kept. It waits for the helper, so a caller runs it in the background.
// ok is false when there is nothing to show.
func (s *Server) MakeTaskFiles(ctx context.Context, repo string, f recovery.TaskFilesFacts, exists func(string) bool) (TaskFilesSuggestion, bool) {
	if f.Task <= 0 || exists == nil || s.Recovery.Store == nil || s.Router == nil {
		return TaskFilesSuggestion{}, false
	}
	key, now := taskFilesCacheKey(repo, f), s.Now()
	rm := s.recoveryMemory()
	rm.mu.Lock()
	m := rm.taskFilesMemory()
	if e, ok := m.cache.Get(key); ok && (e.made || e.final || now.Sub(e.at) < taskFilesRetryAfter) {
		rm.mu.Unlock()
		return e.sug, e.made
	}
	if m.making[key] {
		rm.mu.Unlock()
		return TaskFilesSuggestion{}, false
	}
	m.making[key] = true
	rm.mu.Unlock()

	e := s.askTaskFiles(ctx, repo, f, exists)
	e.at = now
	rm.mu.Lock()
	delete(m.making, key)
	m.cache.Put(key, e)
	rm.mu.Unlock()
	return e.sug, e.made
}

// askTaskFiles asks the helper once for f's suggestion.
func (s *Server) askTaskFiles(ctx context.Context, repo string, f recovery.TaskFilesFacts, exists func(string) bool) taskFilesEntry {
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil {
		return taskFilesEntry{} // settings unreadable: nothing asked (fail closed), tried again later
	}
	helper, conn := s.recoveryDefault(cfg).RecoveryHelper()
	picks, why := s.recoveryPicks(ctx, repo, helper, conn, cfg)
	picks = picks[:len(picks)-1] // not rules only: a suggestion has no rules' words
	if len(picks) == 0 {
		return taskFilesEntry{final: why == ""}
	}
	ctx, cancel := context.WithTimeout(ctx, taskFilesTimeout)
	defer cancel()
	pick, raw, _ := s.askPicks(ctx, s.Recovery.Store, repo, picks, why, recovery.TaskFilesInstructions, recovery.TaskFilesCase(f))
	if raw == "" {
		return taskFilesEntry{} // no answer or no checks left: tried again later
	}
	files := recovery.CheckTaskFiles(raw, exists)
	if len(files) == 0 {
		return taskFilesEntry{final: true} // nothing usable: not asked again for this list
	}
	return taskFilesEntry{made: true, final: true, sug: TaskFilesSuggestion{Files: files, By: recoveryPickName(pick)}}
}
