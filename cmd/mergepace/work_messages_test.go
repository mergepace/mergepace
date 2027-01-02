package main

import (
	"strings"
	"testing"
	"time"
)

// The worker's start lines say one thing each, in plain words (#1798): a
// git check that couldn't run doesn't say "failed" and "fine" at once, a
// worker that waits for Mergepace doesn't say it asks on a timer, and the
// warning that agents run as you is one line with its link.
func TestWorkerStartLines(t *testing.T) {
	t.Parallel()
	if got, want := gitUncheckedLine("acme/app: couldn't reach Mergepace"), "Git access not checked this time, acme/app: couldn't reach Mergepace."; got != want {
		t.Errorf("git: %q, want %q", got, want)
	}
	got := workingLine("builder", []string{"acme/app", "acme/shop"}, []string{"standard", "strong"}, 2, 1, false, time.Minute)
	if want := "Working as a builder on acme/app, acme/shop (task sizes: standard, strong; 2 agents at once, shared by 1 role). Waiting for work."; got != want {
		t.Errorf("waiting: %q, want %q", got, want)
	}
	if got := workingLine("reviewer", []string{"acme/app"}, []string{"standard"}, 1, 2, true, 5*time.Minute); !strings.HasSuffix(got, "1 agent at once, shared by 2 roles). Asking for work every 5m0s.") {
		t.Errorf("poll: %q", got)
	}
	line := separationLine(nil, []string{"builder"}, "https://mp.example.com/")
	if strings.Contains(line, "\n") || !strings.HasPrefix(line, "Agents run as you (") ||
		!strings.HasSuffix(line, "How to keep them apart: https://mp.example.com/docs/reference/command-line#setup") {
		t.Errorf("run as you: %q", line)
	}
}
