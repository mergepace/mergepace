package startevent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/launcher"
)

// stopHost is a code host with runs that can be stopped: each run's ID to
// the workflow file it was started from, and whether it still runs.
type stopHost struct {
	fakeHost
	mu      sync.Mutex
	from    map[string]string
	running map[string]bool
	err     error
}

func (h *stopHost) StopRun(_ context.Context, repo, file, runID string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err != nil {
		return false, h.err
	}
	if repo != "acme/app" || h.from[runID] != file || !h.running[runID] {
		return false, nil
	}
	h.running[runID] = false
	return true, nil
}

var _ launcher.Stopper = (*Kind)(nil)

// #1016: Stop ends only the stopped start's own run on the code host;
// another run of the same launcher goes on.
func TestStopEndsOnlyThatRun(t *testing.T) {
	t.Parallel()
	h := &stopHost{
		from:    map[string]string{"101": "mergepace.yml", "102": "mergepace.yml", "103": "other.yml"},
		running: map[string]bool{"101": true, "102": true, "103": true},
	}
	k := &Kind{Host: h, Enabled: on}
	if err := k.Stop(context.Background(), startEventLauncher(), "", "s-0123456789", "101"); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if h.running["101"] {
		t.Error("the stopped run still runs")
	}
	if !h.running["102"] || !h.running["103"] {
		t.Errorf("other runs were stopped too: %v", h.running)
	}
}

// Without a host that can stop runs, without a run ID, or with a launcher
// whose file can't be used, nothing is asked and the error says the run
// stops at its next call (fail closed); a host's error is passed on.
func TestStopAsksNothingItCantName(t *testing.T) {
	t.Parallel()
	running := func() *stopHost {
		return &stopHost{from: map[string]string{"101": "mergepace.yml"}, running: map[string]bool{"101": true}}
	}
	bad := startEventLauncher()
	bad.URL = "../deploy.yml"
	for _, c := range []struct {
		name  string
		host  Host
		l     launcher.Launcher
		runID string
	}{
		{"host can't stop", &fakeHost{}, startEventLauncher(), "101"},
		{"no host", nil, startEventLauncher(), "101"},
		{"no run ID", running(), startEventLauncher(), ""},
		{"bad file", running(), bad, "101"},
	} {
		t.Run(c.name, func(t *testing.T) {
			k := &Kind{Host: c.host, Enabled: on}
			err := k.Stop(context.Background(), c.l, "", "s-0123456789", c.runID)
			if err == nil || !strings.Contains(err.Error(), "next call") {
				t.Fatalf("Stop = %v; want an error saying the run stops at its next call", err)
			}
			if h, ok := c.host.(*stopHost); ok && !h.running["101"] {
				t.Fatal("stopped a run anyway")
			}
		})
	}
	boom := errors.New("GitHub didn't let Mergepace stop the run")
	h := running()
	h.err = boom
	if err := (&Kind{Host: h}).Stop(context.Background(), startEventLauncher(), "", "s-0123456789", "101"); !errors.Is(err, boom) {
		t.Fatalf("Stop = %v; want the host's error", err)
	}
}
