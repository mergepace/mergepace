package web

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/recovery/askwho"
)

// Task files suggestions in the server (docs/design/recovery/README.md,
// "Other uses of the helper"; #160): for a ready task with no file list,
// the repository's helper suggests one from Mergepace's own facts
// (recovery.TaskFilesFacts: the task's number, labels and the files that
// changed together in recent merged pull requests; never its title or
// body). Only paths that exist in the repository are kept. It is made
// once per task and file list: a page that shows it again, or another
// run, never asks again. It counts against the same monthly checks as
// recovery (askwho.Chooser.Ask), is a suggestion a person accepts and is never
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

type taskFilesEntry = helperEntry[TaskFilesSuggestion]

type taskFilesMem = helperMem[taskFilesEntry]

// taskFilesMemory is the suggestions' memory, made when missing; the
// caller holds recoveryMemory().mu.
func (m *recoveryMem) taskFilesMemory() *taskFilesMem {
	return helperMemoryOf(&m.taskFiles, taskFilesMemory)
}

func taskFilesCacheKey(repo string, f recovery.TaskFilesFacts) string {
	return strings.ToLower(repo) + "|" + recovery.TaskFilesKey(f)
}

// TaskFilesKept is the suggestion already made for f's task, with no ask
// and no read of any other service: what a page shows first.
func (s *Server) TaskFilesKept(repo string, f recovery.TaskFilesFacts) (TaskFilesSuggestion, bool) {
	return recoveryKept(s.recoveryMemory(), (*recoveryMem).taskFilesMemory, taskFilesCacheKey(repo, f))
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
	return helperMakeOnce(s, (*recoveryMem).taskFilesMemory, taskFilesCacheKey(repo, f), taskFilesRetryAfter, func() taskFilesEntry {
		return s.askTaskFiles(ctx, repo, f, exists)
	})
}

// askTaskFiles asks the helper once for f's suggestion.
func (s *Server) askTaskFiles(ctx context.Context, repo string, f recovery.TaskFilesFacts, exists func(string) bool) taskFilesEntry {
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil {
		return taskFilesEntry{} // settings unreadable: nothing asked (fail closed), tried again later
	}
	if !cfg.HelperUse(helperuse.TaskFiles) {
		return taskFilesEntry{} // switched off (or rules only): nothing asked, looked at again later
	}
	if s.Recovery.Uses.Store == nil {
		return taskFilesEntry{} // nowhere to keep it: nothing asked (it could not be kept)
	}
	target := taskFilesTarget(f)
	saved, err := s.savedTaskFiles(ctx, repo, target)
	if err != nil {
		return taskFilesEntry{} // saved rows unreadable: not asked again blindly, tried later
	}
	if saved.found {
		// Made before (here, on another copy, or before a restart): never
		// asked again. Only a suggestion still waiting is shown.
		return taskFilesEntry{made: saved.sum.Files != nil, final: true, sum: saved.sum}
	}
	helper, conn := s.asking().Default(cfg).RecoveryHelper()
	picks, why := s.asking().Picks(ctx, repo, helper, conn, cfg)
	picks = picks[:len(picks)-1] // not rules only: a suggestion has no rules' words
	if len(picks) == 0 {
		return taskFilesEntry{final: why == ""}
	}
	ctx, cancel := context.WithTimeout(ctx, taskFilesTimeout)
	defer cancel()
	pick, raw, _ := s.asking().Ask(ctx, s.Recovery.Store, repo, picks, why, recovery.TaskFilesInstructions, recovery.TaskFilesCase(f))
	if raw == "" {
		return taskFilesEntry{} // no answer or no checks left: tried again later
	}
	files := recovery.CheckTaskFiles(raw, exists)
	if len(files) == 0 {
		return taskFilesEntry{final: true} // nothing usable: not asked again for this list
	}
	sum := TaskFilesSuggestion{Files: files, By: askwho.PickName(pick)}
	// Keep it before showing it: a restart or another copy reads it back.
	// The name of who suggested it is the helper's, kept in the first
	// number's label so it can be shown again.
	change := helperuse.Change{Kind: helperuse.KindFiles, Target: target, Files: files,
		Numbers: []helperuse.Number{{Label: "Suggested by " + sum.By}}}
	if _, err := s.Recovery.Uses.Keep(ctx, repo, helperuse.TaskFiles, []helperuse.Change{change}, s.Now()); err != nil {
		return taskFilesEntry{} // not kept: not shown, tried again later
	}
	return taskFilesEntry{made: true, final: true, sum: sum}
}

func taskFilesTarget(f recovery.TaskFilesFacts) string { return "#" + strconv.Itoa(f.Task) }

type savedTaskFilesRow struct {
	found bool
	sum   TaskFilesSuggestion // empty Files: decided by a person, not shown
}

// savedTaskFiles reads back what the helper suggested for target before:
// a waiting suggestion is shown; one a person applied or skipped counts as
// made but is not shown. Checked: the files are shaped again as when made.
func (s *Server) savedTaskFiles(ctx context.Context, repo, target string) (savedTaskFilesRow, error) {
	repo = strings.ToLower(repo)
	for _, st := range []helperuse.State{helperuse.StateWaiting, helperuse.StateApplied, helperuse.StateSkipped} {
		rows, err := s.Recovery.Uses.Store.Suggestions(ctx, repo, helperuse.TaskFiles, st, helperuse.TaskFiles.MaxWaiting())
		if err != nil {
			return savedTaskFilesRow{}, err
		}
		for _, r := range rows {
			if r.Change.Kind != helperuse.KindFiles || r.Change.Target != target {
				continue
			}
			if st != helperuse.StateWaiting {
				return savedTaskFilesRow{found: true}, nil
			}
			sum, _ := taskFilesOf(r)
			return savedTaskFilesRow{found: true, sum: sum}, nil
		}
	}
	return savedTaskFilesRow{}, nil
}

// taskFilesOf reads a kept suggestion back, its files shaped again as when
// it was made; ok is false for one that can't be shown.
func taskFilesOf(x helperuse.Suggestion) (TaskFilesSuggestion, bool) {
	if helperuse.Check(helperuse.TaskFiles, x.Change) != nil {
		return TaskFilesSuggestion{}, false
	}
	by := "the helper"
	if len(x.Change.Numbers) > 0 {
		by = strings.TrimPrefix(x.Change.Numbers[0].Label, "Suggested by ")
	}
	return TaskFilesSuggestion{Files: x.Change.Files, By: by}, true
}
