package web

import (
	"context"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
)

// appErrorReader is what the task's page and the Report read of the saved
// errors (the task webhook's store, cmd/mergepace/persist_apperrors.go).
type appErrorReader interface {
	AppErrorKinds(ctx context.Context, repo string, limit int) ([]store.AppErrorKind, error)
	AppErrorWatchesAll(ctx context.Context, repo string) ([]apperrors.Watch, error)
}

// appErrorsRead is repo's saved kinds of error and watches, in the shape
// the numbers use; ok false without a store or when it can't be read (the
// page then shows nothing about errors, and says nothing false).
func (s *Server) appErrorsRead(ctx context.Context, repo string) (kinds []stats.ErrorKind, watches []apperrors.Watch, ok bool) {
	rd, _ := s.TaskHooks.(appErrorReader)
	if rd == nil {
		return nil, nil, false
	}
	ks, err := rd.AppErrorKinds(ctx, repo, apperrors.MaxKinds)
	if err == nil {
		watches, err = rd.AppErrorWatchesAll(ctx, repo)
	}
	if err != nil {
		s.Log.Warn("reading the errors from the app", "repo", repo, "err", err)
		return nil, nil, false
	}
	for _, k := range ks {
		kinds = append(kinds, errorKindOf(k))
	}
	return kinds, watches, true
}

// taskErrorsFor is what the task's page shows about an error task: first
// seen, how often, the version, the helper's notes, why it waits and how the
// fix turned out. nil for any other task. It reads saved data only.
func (s *Server) taskErrorsFor(ctx context.Context, repo, task string, now time.Time) *stats.ErrorTask {
	if !strings.HasPrefix(task, apperrors.RefPrefix) {
		return nil
	}
	kinds, watches, ok := s.appErrorsRead(ctx, repo)
	if !ok {
		return nil
	}
	var w *apperrors.Watch
	for i := range watches {
		if watches[i].Ref == task {
			w = &watches[i]
		}
	}
	var shown apperrors.Shown
	if own := s.ownList(); own != nil {
		if list, err := own.Tasks(ctx, repo); err == nil {
			for _, t := range list {
				if t.Ref == task {
					shown = apperrors.ParseShown(t.DoneWhen)
				}
			}
		}
	}
	return stats.ErrorTaskFor(task, kinds, w, shown, now)
}

// errorKindOf is a saved error kind as the statistics read it.
func errorKindOf(k store.AppErrorKind) stats.ErrorKind {
	e := stats.ErrorKind{Key: k.Key, Type: k.Type, File: k.File, Function: k.Function, Group: k.Group}
	e.Text, e.Fatal, e.Versions, e.Seen = k.Text, k.Fatal, k.Versions, k.Seen
	e.FirstSeen, e.LastSeen = k.FirstSeen, k.LastSeen
	return e
}
