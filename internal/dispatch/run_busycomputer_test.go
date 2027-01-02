package dispatch

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
)

// busyHarness is a worker launcher with nobody waiting and one start a
// worker confirmed that still runs (#1901).
func busyHarness(t *testing.T, ended bool) *harness {
	t.Helper()
	h := newHarness(t)
	k := &availKind{Fake: &launcher.Fake{KindName: "waiting"}}
	h.runner.Kinds.(*launcher.Registry).Register(k)
	h.addLauncher("l-worker000001", "acme/app", launcher.RoleBuilder).Kind = "waiting"
	h.addStart("s-busy000001", "l-worker000001", launcher.RoleBuilder, 10*time.Minute, launcher.ResultSent)
	h.store.mu.Lock()
	st := &h.store.starts[len(h.store.starts)-1]
	st.Offer, st.Holder, st.Task = launcher.OfferSent, "key-1", "#55"
	st.CalledIn = h.clock.Now().Add(-time.Minute)
	if ended {
		st.Ended = h.clock.Now()
	}
	h.store.mu.Unlock()
	h.freeTask()
	return h
}

func TestRunBusyComputerHoldSaysItIsBusy(t *testing.T) {
	t.Parallel()
	h := busyHarness(t, false)
	h.runner.ComputerNames = func(_ context.Context, _ string) map[string]string {
		return map[string]string{"key-1": "Codex on build-1"}
	}
	h.run()
	held := h.runner.Held("acme/app")
	if len(held) != 1 || held[0].Code != HoldNoLauncher {
		t.Fatalf("held: %+v", held)
	}
	want := "Its computer is busy: Codex on build-1 works on #55. New work starts when it is done."
	if held[0].Why != want {
		t.Fatalf("why = %q, want %q", held[0].Why, want)
	}
	if strings.Contains(held[0].Why, "no connection is working") || strings.Contains(held[0].Why, "Agents page") {
		t.Fatalf("still sends a person to repair: %q", held[0].Why)
	}
	if made := h.store.made(0); len(made) != 1 { // only the seeded start
		t.Fatalf("started while busy: %+v", made)
	}
}

// A run that ended leaves the words as before.
func TestRunEndedRunKeepsWaitingWords(t *testing.T) {
	t.Parallel()
	h := busyHarness(t, true)
	h.run()
	held := h.runner.Held("acme/app")
	if len(held) != 1 || !strings.Contains(held[0].Why, "no connection is working") {
		t.Fatalf("held: %+v", held)
	}
}

// A paused connection reads as before even with a run on it.
func TestRunPausedStaysPausedWithBusyRun(t *testing.T) {
	t.Parallel()
	h := busyHarness(t, false)
	h.store.mu.Lock()
	h.store.launchers[0].Paused = true
	h.store.mu.Unlock()
	h.run()
	held := h.runner.Held("acme/app")
	if len(held) != 1 || !strings.Contains(held[0].Why, "paused") || strings.Contains(held[0].Why, "busy") {
		t.Fatalf("held: %+v", held)
	}
}

func TestBusyLineOneLinePerComputer(t *testing.T) {
	t.Parallel()
	got := BusyLine("Codex on build-1", []BusyRun{{Task: "#55"}, {PR: 7}})
	if got != "Codex on build-1 works on #55 and #7" {
		t.Fatalf("got %q", got)
	}
	if got := BusyLine("", []BusyRun{{}}); got != "A computer works on a task" {
		t.Fatalf("got %q", got)
	}
}
