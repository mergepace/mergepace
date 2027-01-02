package main

// The command that starts this worker again (#1798): the Agents page shows
// it under the computer, so a person who closed the window can start it
// again without the PATH, and with the setup's name where the computer
// has more than one (#1899). The worker sends it with each wait
// (workerstate.StartParam); the server shows it only when it is a plain
// command (workerstate.Start).

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/wording"
)

// startCommand is the command that starts this program's worker again:
// exe (this program, links followed), from the home folder as ~/... when
// it is there, then "work", then --setup with the picked setup's name when
// setups has more than one. picked is that setup's folder (setupEntry.sub).
func startCommand(exe, home string, setups []setupEntry, picked string) string {
	if home != "" {
		if rel, err := filepath.Rel(home, exe); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			exe = "~/" + filepath.ToSlash(rel)
		}
	}
	line := exe + " work"
	if len(setups) > 1 {
		for _, s := range setups {
			if s.sub == picked {
				line += " --setup " + s.name
				break
			}
		}
	}
	return line
}

// ownStartCommand is startCommand for this program and the setup picked
// in this process; "" when the program can't be found.
func ownStartCommand() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	home, _ := os.UserHomeDir()
	return startCommand(exe, home, listSetups(), pickedSetup.sub)
}

// gitUncheckedLine is what the worker says of a repository whose git
// access it couldn't check at start (Mergepace or the git host didn't
// answer): one thing, in plain words. line is "<repo>: <why>".
func gitUncheckedLine(line string) string {
	return "Git access not checked this time, " + line + "."
}

// workingLine is what the worker says once it serves a key: the role, the
// repositories, the task sizes and the agents at once, and how it gets
// work. It waits for Mergepace to hand it work, so it says so; only with
// --poll does it ask on a timer.
func workingLine(role string, repos, tiers []string, slots, roles int, poll bool, every time.Duration) string {
	how := "Waiting for work."
	if poll {
		how = "Asking for work every " + every.String() + "."
	}
	return fmt.Sprintf("Working as a %s on %s (task sizes: %s; %s, shared by %s). %s", role, strings.Join(repos, ", "), strings.Join(tiers, ", "),
		wording.Count(slots, "agent at once", "agents at once"), wording.Count(roles, "role", "roles"), how)
}
