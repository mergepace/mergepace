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

func (f *team) handler(now time.Time) Handler {
	return Handler{Claims: f, Now: func() time.Time { return now }, Log: slog.New(slog.DiscardHandler),
		Record: func(_ context.Context, _ string, n int, s codehost.Step) {
			f.did = append(f.did, fmt.Sprint("record ", n, " ", s.What))
		},
		Fixed: func(_ context.Context, _ string, refs []string, commit string, _ time.Time) error {
			f.did = append(f.did, "fixed "+strings.Join(refs, ",")+" "+commit)
			return nil
		},
		EndMerged: func(_ context.Context, _ string, refs []string) ([]string, error) {
			f.did = append(f.did, "end "+strings.Join(refs, ","))
			if f.fails--; f.fails >= 0 {
				return nil, errors.New("the tasks can't be read")
			}
			return refs, nil
		}}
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
		"closed without merging":               {with(func(s *codehost.Step) { s.What = codehost.StepClosed }), []string{"mark mp-1 pr_closed"}},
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
	// A mark or unmark that fails is only logged, as on the main host: no error, so
	// the host isn't asked to send it again.
	for _, what := range []codehost.StepKind{codehost.StepClosed, codehost.StepReopened} {
		f = &team{claim: errors.New("no database")}
		step := with(func(s *codehost.Step) { s.What = what })
		if err := f.handler(now).Arrived(t.Context(), repo, 5, step); err != nil {
			t.Errorf("%s with claims that can't be changed: %v", what, err)
		}
	}
	f = &team{claim: errors.New("no database")}
	if err := f.handler(now).Arrived(t.Context(), repo, 5, merge); err == nil || !slices.Contains(f.did, "end mp-1") {
		t.Errorf("a claim that can't be ended: %v after %q; want an error and the tasks ended", err, f.did)
	}
}

// TestEndingAMerge is the step every host's merge shares (the main host's
// too): only a merge into the default branch ends tasks, a fix is watched
// first when anyone watches, and a fix that can't be watched ends nothing.
func TestEndingAMerge(t *testing.T) {
	t.Parallel()
	merge := Merge{DefaultBranch: "main", Base: "main", Body: "Fixes mp-1", Commit: "c1"}
	for name, c := range map[string]struct {
		m        Merge
		noFixes  bool
		fixFails bool
		want     []string
		err      bool
	}{
		"merged":                    {m: merge, want: []string{"fixed mp-1 c1", "end mp-1"}},
		"no fixes watched":          {m: merge, noFixes: true, want: []string{"end mp-1"}},
		"a fix that can't be saved": {m: merge, fixFails: true, want: []string{"fixed mp-1 c1"}, err: true},
		"into another branch":       {m: Merge{DefaultBranch: "main", Base: "next", Body: "Fixes mp-1"}},
		"default branch not known":  {m: Merge{Base: "main", Body: "Fixes mp-1"}},
		"naming no task":            {m: Merge{DefaultBranch: "main", Base: "main"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := &team{}
			h := f.handler(time.Now())
			e := Ends{EndMerged: h.EndMerged, Fixed: h.Fixed, Log: h.Log}
			if c.noFixes {
				e.Fixed = nil
			}
			if c.fixFails {
				e.Fixed = func(_ context.Context, _ string, refs []string, commit string, _ time.Time) error {
					f.did = append(f.did, "fixed "+strings.Join(refs, ",")+" "+commit)
					return errors.New("the errors can't be saved")
				}
			}
			err := e.End(context.Background(), repo, c.m)
			if (err != nil) != c.err || !slices.Equal(f.did, c.want) {
				t.Errorf("End: %v, did %q; want error %v, did %q", err, f.did, c.err, c.want)
			}
		})
	}
}

// A change closed without merging tells the files task its text names, on
// any host: not one from a fork, and even when its time can't be read.
func TestClosedChangeTellsTheFilesTask(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	closed := codehost.Step{What: codehost.StepClosed, At: now, Body: "Fixes repo-files", Head: "mp-1"}
	for name, c := range map[string]struct {
		step codehost.Step
		want []string
	}{
		"closed":           {closed, []string{"Fixes repo-files"}},
		"no readable time": {func() codehost.Step { s := closed; s.At = time.Time{}; return s }(), []string{"Fixes repo-files"}},
		"from a fork":      {func() codehost.Step { s := closed; s.FromFork = true; return s }(), nil},
		"merged":           {func() codehost.Step { s := closed; s.What = codehost.StepMerged; return s }(), nil},
		"no branch":        {func() codehost.Step { s := closed; s.Head = ""; return s }(), nil},
	} {
		f := &team{}
		var got []string
		h := f.handler(now)
		h.Closed = func(_ context.Context, _, body string) { got = append(got, body) }
		if err := h.Arrived(t.Context(), repo, 5, c.step); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: told %q, want %q", name, got, c.want)
		}
	}
}
