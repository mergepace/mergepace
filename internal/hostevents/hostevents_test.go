package hostevents

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

const repo = "forge.example:acme/web"

// team notes what a Handler asks of the claims, the tasks and the record.
type team struct {
	did   []string
	fails int   // how many times ending the tasks fails
	claim error // what the claims answer
	fix   error // what watching a fix answers
}

func (f *team) note(what, task, reason string) (int, error) {
	f.did = append(f.did, what+" "+task+" "+reason)
	return 1, f.claim
}

func (f *team) ReleaseTaskEnded(_, task, kind, reason string) (int, error) {
	return f.note("release:"+kind, task, reason)
}
func (f *team) MarkEnded(_, task, reason string) (int, error) { return f.note("mark", task, reason) }
func (f *team) DropEnded(_, task, reason string) (int, error) { return f.note("unmark", task, reason) }

func (f *team) ErrorFixMerged(_ context.Context, _ string, refs []string, commit string, _ time.Time) error {
	f.did = append(f.did, "fixed "+strings.Join(refs, ",")+" "+commit)
	return f.fix
}

func (f *team) tasks() Tasks {
	return Tasks{Fixes: f, Log: slog.New(slog.DiscardHandler),
		EndMerged: func(_ context.Context, _ string, refs []string) ([]string, error) {
			f.did = append(f.did, "end "+strings.Join(refs, ","))
			if f.fails--; f.fails >= 0 {
				return nil, errors.New("the tasks can't be read")
			}
			return refs, nil
		}}
}

func (f *team) handler(now time.Time) Handler {
	return Handler{Claims: f, Tasks: f.tasks(), Now: func() time.Time { return now }, Log: slog.New(slog.DiscardHandler),
		Record: func(_ context.Context, _ string, n int, s codehost.Step) {
			f.did = append(f.did, fmt.Sprint("record ", n, " ", s.What))
		},
		Closed: func(_ context.Context, _, body string) { f.did = append(f.did, "closed "+body) }}
}

func TestWhatAStepDoes(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	merge := codehost.Step{What: codehost.StepMerged, At: now, Body: "Fixes mp-1", Head: "mp-1", Base: "main", DefaultBranch: "main", MergeCommit: "c1"}
	with := func(change func(s *codehost.Step)) codehost.Step {
		s := merge
		change(&s)
		return s
	}
	released, ended := "release:done mp-1 pr_merged", []string{"fixed mp-1 c1", "end mp-1"}
	for name, c := range map[string]struct {
		step codehost.Step
		want []string // after what is recorded
	}{
		"merged":                               {merge, append([]string{released}, ended...)},
		"merged into another branch":           {with(func(s *codehost.Step) { s.Base = "next" }), []string{released}},
		"merged, the default branch not known": {with(func(s *codehost.Step) { s.DefaultBranch = "" }), []string{released}},
		"merged, naming no task":               {with(func(s *codehost.Step) { s.Body = "" }), []string{released}},
		"merged from a fork":                   {with(func(s *codehost.Step) { s.FromFork = true }), nil},
		"merged long ago, and sent again":      {with(func(s *codehost.Step) { s.At = now.Add(-recentFor - time.Second) }), nil},
		"merged at a time that can't be read":  {with(func(s *codehost.Step) { s.At = time.Time{} }), nil},
		"merged in the future":                 {with(func(s *codehost.Step) { s.At = now.Add(time.Hour) }), nil},
		"closed without merging":               {with(func(s *codehost.Step) { s.What = codehost.StepClosed }), []string{"closed Fixes mp-1", "mark mp-1 pr_closed"}},
		"closed without merging, from a fork":  {with(func(s *codehost.Step) { s.What, s.FromFork = codehost.StepClosed, true }), nil},
		"reopened":                             {with(func(s *codehost.Step) { s.What = codehost.StepReopened }), []string{"unmark mp-1 pr_closed"}},
		"opened":                               {with(func(s *codehost.Step) { s.What = codehost.StepOpened }), nil},
		"commits pushed":                       {with(func(s *codehost.Step) { s.What = codehost.StepPushed }), nil},
	} {
		f := &team{}
		if err := f.handler(now).Arrived(t.Context(), repo, 5, c.step); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if want := append([]string{fmt.Sprint("record 5 ", c.step.What)}, c.want...); !slices.Equal(f.did, want) {
			t.Errorf("%s: %q, want %q", name, f.did, want)
		}
	}

	f := &team{fails: 1}
	if err := f.handler(now).Arrived(t.Context(), repo, 5, merge); err != nil {
		t.Errorf("tasks that end at the second try: %v", err)
	}
	f = &team{fails: 2}
	if err := f.handler(now).Arrived(t.Context(), repo, 5, merge); err == nil {
		t.Error("tasks that don't end are no error")
	}
	f = &team{claim: errors.New("no database")}
	if err := f.handler(now).Arrived(t.Context(), repo, 5, with(func(s *codehost.Step) { s.What = codehost.StepClosed })); err != nil {
		t.Errorf("a claim that can't be marked: %v; its agent just works on", err)
	}
	f = &team{fix: errors.New("no database")}
	if err := f.handler(now).Arrived(t.Context(), repo, 5, merge); err == nil || slices.Contains(f.did, "end mp-1") {
		t.Errorf("a fix that can't be watched: %v after %q; want an error, its task still open", err, f.did)
	}
	f = &team{claim: errors.New("no database")}
	if err := f.handler(now).Arrived(t.Context(), repo, 5, merge); err == nil || !slices.Contains(f.did, "end mp-1") {
		t.Errorf("a claim that can't be ended: %v after %q; want an error and the tasks ended", err, f.did)
	}
}

// Nobody is told of a fix on a server that watches none.
func TestTasksEndWithNobodyWatching(t *testing.T) {
	t.Parallel()
	f := &team{}
	tasks := f.tasks()
	tasks.Fixes = nil
	if err := tasks.End(t.Context(), repo, Merge{Base: "main", DefaultBranch: "main", Body: "Fixes mp-1"}); err != nil || !slices.Equal(f.did, []string{"end mp-1"}) {
		t.Errorf("%v after %q", err, f.did)
	}
}
