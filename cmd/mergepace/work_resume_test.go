package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// resumeWorker is a Claude Code worker whose next task is #7, left by the
// run started as *last ("" for none), and whose agent is run.
func resumeWorker(t *testing.T, last *string, run func(dir string, argv []string) error) *workCmd {
	t.Helper()
	f := &fakeWork{auth: map[string]string{}, work: true}
	h := f.handler(t)
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/next":
			note := ""
			if *last != "" {
				note = `,"resume_note":"An earlier run worked on this task.\n","resume_start":"` + *last + `"`
			}
			io.WriteString(rw, `{"status":"assigned","task":{"ref":"#7","title":"Add a thing","paths":["a.go"]},"lease":{"id":"L1","expires":"`+
				time.Now().Add(time.Hour).Format(time.RFC3339)+`"}`+note+`}`)
		case "/api/v1/renew":
			io.WriteString(rw, `{"renewed":true}`)
		default:
			h.ServeHTTP(rw, r)
		}
	}))
	t.Cleanup(srv.Close)
	w := newTestWorker(f, srv, "builder", func(ctx context.Context, argv, _ []string, _ string, _ io.Writer) error {
		d, _ := ctx.Value(dirKey{}).(string)
		return run(d, argv)
	})
	w.agent, w.tiers, w.dir = "claude", map[string]string{"standard": ""}, t.TempDir()
	return w
}

func left(t *testing.T, base string) []string {
	t.Helper()
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// #1474: a run that is interrupted leaves its folder, and the next run on its
// task goes on in it, on the same session, with the edits that were never
// saved. That run ends well: nothing is left.
func TestWorkGoesOnWithAnInterruptedRun(t *testing.T) {
	t.Parallel()
	last := ""
	var dirs []string
	var argvs [][]string
	w := resumeWorker(t, &last, func(dir string, argv []string) error {
		dirs, argvs = append(dirs, dir), append(argvs, argv)
		if len(dirs) == 1 {
			os.WriteFile(filepath.Join(dir, "half.go"), []byte("package half\n"), 0o600)
			return errors.New("exit status 1") // out of credits
		}
		if _, err := os.Stat(filepath.Join(dir, "half.go")); err != nil {
			t.Errorf("the first run's edits: %v", err)
		}
		return nil
	})
	start := func(id string) error {
		return w.runStartWhy(context.Background(), "acme/app", "mpt_START", id, "standard", startWhy{rule: "new_work"})
	}
	if err := start("s-0000000001"); err == nil {
		t.Fatal("the agent's error was lost")
	}
	if got := left(t, w.dir); len(got) != 2 {
		t.Fatalf("left after the interrupted run: %v, want its folder and whose it is", got)
	}
	last = "s-0000000001"
	if err := start("s-0000000002"); err != nil {
		t.Fatal(err)
	}
	if len(dirs) != 2 || dirs[0] != dirs[1] {
		t.Fatalf("folders %v, want the same one", dirs)
	}
	if slices.Contains(argvs[0], "--continue") || !slices.Contains(argvs[1], "--continue") {
		t.Errorf("commands %q: want only the second to go on with the session", argvs)
	}
	for _, want := range []string{"An earlier run worked on this task.", resumedLine, "s-0000000002"} {
		if task := argvs[1][len(argvs[1])-1]; !strings.Contains(task, want) {
			t.Errorf("the start text lacks %q:\n%s", want, task)
		}
	}
	if got := left(t, w.dir); len(got) != 0 {
		t.Errorf("left after the task was done: %v", got)
	}
}

// Another run worked on the task since, or the server doesn't say which did:
// the folder is out of date, so the task starts in a fresh one, from the
// resume note.
func TestWorkResumesOnlyTheLastRun(t *testing.T) {
	t.Parallel()
	last := "s-0000000009"
	var dirs []string
	w := resumeWorker(t, &last, func(dir string, argv []string) error {
		if dirs = append(dirs, dir); slices.Contains(argv, "--continue") {
			t.Errorf("went on with a session: %q", argv)
		}
		return errors.New("exit status 1")
	})
	for i, l := range []string{"", "s-0000000009", ""} {
		last = l
		if err := w.runStartWhy(context.Background(), "acme/app", "mpt_START", fmt.Sprintf("s-000000000%d", i+1), "standard", startWhy{rule: "new_work"}); err == nil {
			t.Fatal("the agent's error was lost")
		}
	}
	if len(dirs) != 3 || dirs[0] == dirs[1] || dirs[1] == dirs[2] {
		t.Errorf("folders %v, want a fresh one each", dirs)
	}
}

// The session can't go on: the task starts in a fresh folder with the resume
// note alone. When the agent can't run there either (its credits are still
// out), the folder waits for the next try; when it can, it is removed.
func TestWorkResumeFailsThenUsesTheNote(t *testing.T) {
	t.Parallel()
	for _, broken := range []bool{false, true} {
		last := ""
		var dirs []string
		w := resumeWorker(t, &last, func(dir string, argv []string) error {
			dirs = append(dirs, dir)
			on, task := slices.Contains(argv, "--continue"), argv[len(argv)-1]
			if on != strings.Contains(task, resumedLine) || (len(dirs) > 1 && !strings.Contains(task, "An earlier run worked on this task.")) {
				t.Errorf("run %d, goes on %v, start text:\n%s", len(dirs), on, task)
			}
			if len(dirs) == 1 || on || broken {
				return errors.New("exit status 1")
			}
			return nil
		})
		run := func(id string) error {
			return w.runStartWhy(context.Background(), "acme/app", "mpt_START", id, "standard", startWhy{rule: "new_work"})
		}
		if run("s-0000000001") == nil {
			t.Fatal("the agent's error was lost")
		}
		last, w.ff = "s-0000000001", newFailFast()
		if err := run("s-0000000002"); (err != nil) != broken {
			t.Fatalf("broken %v: %v", broken, err)
		}
		if len(dirs) != 3 || dirs[0] != dirs[1] || dirs[2] == dirs[1] {
			t.Fatalf("broken %v: folders %v, want the kept one, then a fresh one", broken, dirs)
		}
		kept := keptIn(w.dir)
		if !broken && len(left(t, w.dir)) != 0 {
			t.Errorf("left once the task was done from the note: %v", left(t, w.dir))
		}
		if broken && (len(left(t, w.dir)) != 2 || len(kept) != 1 || kept[0].dir != dirs[0] || kept[0].run.Start != "s-0000000001") {
			t.Errorf("kept %+v, want the first run's folder", kept)
		}
	}
}

// A folder is kept only for a run that was interrupted: not when a person
// stopped it, nor for an agent that can't go on with a session, nor for a
// run of a separate agent user, whose folder isn't the worker's.
func TestWorkKeepsOnlyInterruptedRuns(t *testing.T) {
	t.Parallel()
	failed := errors.New("exit status 1")
	for name, c := range map[string]struct {
		agent, runAs string
		stopped      bool
		err          error
		kept         bool
	}{
		"interrupted":       {agent: "claude", err: failed, kept: true},
		"done":              {agent: "claude"},
		"stopped by person": {agent: "claude", err: failed, stopped: true},
		"any command":       {agent: "./a", err: failed},
		"an agent user":     {agent: "claude", runAs: "agent", err: failed},
	} {
		w := &workCmd{agent: c.agent, runAs: c.runAs, dir: t.TempDir()}
		dir := filepath.Join(w.dir, "s-0000000001-1")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		ctx := withResume(context.Background(), resumeRun{over: func() bool { return c.stopped }})
		w.endDir(ctx, dir, "acme/app", "s-0000000001", keptRun{}, c.err, time.Now())
		if got := len(left(t, w.dir)) == 2; got != c.kept {
			t.Errorf("%s: kept %v, want %v", name, got, c.kept)
		}
	}
}

// Kept folders end: the newest maxKept for keepRun at most, and a start-up
// sweep takes no other of them.
func TestKeptFoldersAreBounded(t *testing.T) {
	t.Parallel()
	base, now := t.TempDir(), time.Now()
	old := now.Add(-staleStartDir - time.Hour)
	for i := range maxKept + 2 {
		dir := filepath.Join(base, fmt.Sprintf("s-00000000%02d-1", i))
		if err := errors.Join(os.Mkdir(dir, 0o700), keepDir(dir, keptRun{Repo: "acme/app", Start: "s-1", Agent: "claude"})); err != nil {
			t.Fatal(err)
		}
		at := old.Add(-time.Duration(i) * time.Minute)
		if i == 3 {
			at = now.Add(-keepRun)
		}
		if err := errors.Join(os.Chtimes(dir, old, old), os.Chtimes(dir+keptSuffix, at, at)); err != nil {
			t.Fatal(err)
		}
	}
	if n := sweepStartDirs(base, now); n != 2 {
		t.Errorf("removed %d, want the one past its time and the one past the most", n)
	}
	kept := keptIn(base)
	if len(kept) != maxKept || len(left(t, base)) != 2*maxKept || slices.ContainsFunc(kept, func(k keptDir) bool { return strings.HasSuffix(k.dir, "s-0000000003-1") }) {
		t.Errorf("left %v", left(t, base))
	}
	// A run that takes one has it alone.
	w := &workCmd{agent: "claude", dir: base}
	ctx := withResume(context.Background(), resumeRun{last: "s-1"})
	seen := map[string]bool{}
	for range maxKept {
		dir, _ := w.takeKept(ctx, "Acme/App", now)
		if dir == "" || seen[dir] {
			t.Fatalf("took %q again", dir)
		}
		seen[dir] = true
	}
	if dir, _ := w.takeKept(ctx, "acme/app", now); dir != "" {
		t.Errorf("took %q, want none left", dir)
	}
}
