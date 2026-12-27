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
