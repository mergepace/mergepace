package main

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/savework"
)

// mergepace work runs the saving script for an agent with no hooks: when
// the claim names a saved branch, the run's edits to the claim's files are
// saved to it when the agent stops, with why (here, an error). Without a saved branch
// nothing is saved.
func TestWorkSavesTheRunsEdits(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the script needs sh")
	}
	for _, named := range []bool{true, false} {
		dir := t.TempDir()
		bare := gitRepoWithHead(t, dir)
		const saved = "mergepace/saved/7-s-0000000001"
		next := `{"status":"assigned","task":{"ref":"#7","title":"Add a thing","paths":["a.go"],"tier":"light"},` +
			`"lease":{"id":"L1","expires":"` + time.Now().Add(time.Hour).Format(time.RFC3339) + `"}`
		if named {
			next += `,"saved_branch":"` + saved + `","save_paths":["a.go"]`
		}
		f := &fakeWork{auth: map[string]string{}, work: true, next: next + "}"}
		srv := httptest.NewServer(f.handler(t))
		w := newTestWorker(f, srv, "builder", func(ctx context.Context, _, _ []string, _ string, _ io.Writer) error {
			d, _ := ctx.Value(dirKey{}).(string)
			os.WriteFile(filepath.Join(d, "a.go"), []byte("package a\n"), 0o644)
			os.WriteFile(filepath.Join(d, "b.go"), []byte("package b\n"), 0o644)
			return errors.New("exit status 1")
		})
		w.clone, w.dir = bare, filepath.Join(dir, "starts")
		err := w.runStartWhy(context.Background(), "acme/app", "mpt_START", "s-0000000001", "light", startWhy{rule: "new_work"})
		srv.Close()
		if err == nil {
			t.Fatal("the agent's error was lost")
		}
		msg, gerr := exec.Command("git", "-C", bare, "log", "-1", "--format=%B", "refs/heads/"+saved).Output()
		if !named {
			if gerr == nil {
				t.Errorf("saved with no saved branch named:\n%s", msg)
			}
			continue
		}
		if gerr != nil {
			t.Fatalf("nothing saved to %s: %v", saved, gerr)
		}
		if got := savework.Parse(string(msg)); got.Reason != savework.Error || got.StartID != "s-0000000001" {
			t.Errorf("Parse = %+v, from:\n%s", got, msg)
		}
		if !strings.Contains(string(msg), "b.go (not in the claim)") {
			t.Errorf("b.go isn't named as left out:\n%s", msg)
		}
		if got, _ := exec.Command("git", "-C", bare, "show", "refs/heads/"+saved+":a.go").Output(); string(got) != "package a\n" {
			t.Errorf("a.go saved as %q", got)
		}
	}
}

// A run a worker starts as a separate agent user (#1481): the claim's saved
// branch and files reach the runner in its arguments, unless the runner is an
// older copy that doesn't know them, and only when Mergepace named a branch.
func TestTheRunnerGetsTheSavedBranch(t *testing.T) {
	t.Parallel()
	const saved = "mergepace/saved/7-s-0000000001"
	claim := withSaveClaim(context.Background(), saved, []string{"a.go", "docs/**"})
	w := &workCmd{key: workerKey{Token: "mpt_WORKER", Role: "builder"}, runAs: "mpa-builder", runner: agentRunner, runnerSaves: true}
	args := func(ctx context.Context) string {
		return strings.Join(w.agentRunArgv(ctx, "builder", "acme/app", "s-1", []string{"./a"}, nil), " ")
	}
	if got := args(claim); !strings.Contains(got, " --save-branch="+saved+" --save-path=a.go --save-path=docs/** -- ") {
		t.Errorf("argv %q", got)
	}
	if got := w.fork(); !got.runnerSaves {
		t.Error("a start running beside others doesn't save")
	}
	if got := args(context.Background()); strings.Contains(got, "--save-") {
		t.Errorf("no saved branch named: argv %q", got)
	}
	w.runnerSaves = false
	if got := args(claim); strings.Contains(got, "--save-") {
		t.Errorf("an older runner: argv %q", got)
	}
}

// The runner saves the run's edits, as mergepace work does for its own runs.
func TestAgentRunSavesTheEdits(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("agent-run needs sh and a user that isn't root")
	}
	dir := t.TempDir()
	bare := gitRepoWithHead(t, dir)
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	const saved = "mergepace/saved/7-s-0000000001"
	in := filepath.Join(dir, "in")
	os.WriteFile(in, []byte("do it"), 0o600)
	f, err := os.Open(in)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	stdin := os.Stdin
	os.Stdin = f
	defer func() { os.Stdin = stdin }()
	if err := runAgentRun([]string{"--start", "s-0000000001", "--repo", "acme/app", "--clone", bare,
		"--save-branch=" + saved, "--save-path=a.go", "--", "sh", "-c", "echo package a >a.go"}); err != nil {
		t.Fatal(err)
	}
	if got, err := exec.Command("git", "-C", bare, "show", "refs/heads/"+saved+":a.go").Output(); err != nil || string(got) != "package a\n" {
		t.Errorf("a.go saved as %q (%v)", got, err)
	}
}
