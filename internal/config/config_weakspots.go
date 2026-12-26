package config

import (
	"fmt"
	"strings"
)

// WeakSpots is the server file's weak_spots: whether this server looks for
// its own weak spots, in whose work, and whether each opens a task
// (docs/design/weakspots/README.md). Only the server's own file counts; at
// the defaults nothing is counted.
type WeakSpots struct {
	// Own are the operator's own workspaces: a workspace's name or
	// address, or an account on the code host.
	Own []string `yaml:"own"`
	// Everyone counts every workspace that didn't turn it off.
	Everyone bool `yaml:"everyone"`
	// Tasks opens a task for each in MERGEPACE_PROBLEMS_REPO.
	Tasks bool `yaml:"tasks"`
}

// MaxWeakSpotsOwn bounds weak_spots.own.
const MaxWeakSpotsOwn = 100

// On reports whether anything is counted.
func (w WeakSpots) On() bool {
	if w.Everyone {
		return true
	}
	for _, o := range w.Own {
		if strings.TrimSpace(o) != "" {
			return true
		}
	}
	return false
}

// WeakSpotsError says what is wrong with w, or nil.
func WeakSpotsError(w WeakSpots) error {
	if len(w.Own) > MaxWeakSpotsOwn {
		return fmt.Errorf("weak_spots.own can list %d workspaces, not %d", MaxWeakSpotsOwn, len(w.Own))
	}
	for _, o := range w.Own {
		if o = strings.TrimSpace(o); o == "" || len(o) > MaxOrgName || strings.Contains(o, "/") {
			return fmt.Errorf("weak_spots.own lists workspaces by name or address, or accounts on the code host, never a repository: not %q", o)
		}
	}
	if w.Tasks && !w.On() {
		return fmt.Errorf("weak_spots.tasks needs weak_spots.own or weak_spots.everyone: with neither, nothing is counted")
	}
	return nil
}
