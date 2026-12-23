package web

import (
	"context"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// rerunSource is "Run main's failed jobs again once" as the Rules page shows
// it: the value in force and where it comes from, read from saved facts only
// (the saved settings and levels, and the repository's file as the page's
// snapshot last read it): never a read of the code host on the page's
// request (#29).
type rerunSource struct {
	// On is the value in force.
	On bool
	// FromFile is true when the repository's own .mergepace.yml turns it on:
	// the box is drawn ticked and can't be changed here.
	FromFile bool
	// Text says where the value comes from, e.g. "Off: the default".
	Text string
}

// rerunSourceFor reports repo's value and its source. An unreadable level
// counts as off (fail closed), with the reason in the text.
func (s *Server) rerunSourceFor(ctx context.Context, repo string) rerunSource {
	on, text, held := s.rerunLevelValue(ctx, repo)
	// The repository's file, as last read (kept in memory, never read now).
	if a, ok := s.statusIssue.getAlerts(repo); ok && a.RerunFailedOnMain && !held {
		return rerunSource{On: true, FromFile: true, Text: "On: this repository's .mergepace.yml turns it on."}
	}
	if held {
		text += " This repository's .mergepace.yml can't turn it on."
	}
	return rerunSource{On: on, Text: text}
}

// rerunLevelValue is the value the Rules settings give (the repository's,
// project's, organization's and server's), where it is from in words, and
// whether a lock, a stricter off or settings that can't be read hold it off
// for the file too (the router counts them as off).
func (s *Server) rerunLevelValue(ctx context.Context, repo string) (on bool, text string, held bool) {
	if s.levelsOn(ctx) {
		lv, err := s.readLevels(ctx, repo, s.readRepoID(keptIDsOnly(ctx), repo))
		if err != nil || lv == nil {
			return false, "Off: the settings couldn't be read just now, so it stays off. Reload in a minute.", true
		}
		r := lv.eff.Get(levels.RerunFailedOnMain)
		v, ok := r.Value.(bool)
		on = r.Set && ok && v
		held = !on && heldOff(r)
		return on, rerunWords(on, r.Set, r.From), held
	}
	own, custom := s.Settings.For(repo), false
	if own.RerunFailedOnMain != nil {
		custom = true
	}
	on = own.Apply(s.Settings.Base).CI.RerunFailedOnMain
	switch {
	case custom:
		return on, rerunWords(on, true, levels.Ref{Kind: levels.Repo}), false
	case on:
		return on, rerunWords(on, true, levels.Ref{Kind: levels.Server}), false
	}
	return on, rerunWords(on, false, levels.Ref{}), false
}

func rerunWords(on, set bool, from levels.Ref) string {
	word := "Off"
	if on {
		word = "On"
	}
	if !set {
		return word + ": the default."
	}
	return word + ": set for " + heldPlace(from) + "."
}

// rerunNotAllowed is true while the code host last refused a re-run and the
// setting is on, from the saved Setup note.
func (s *Server) rerunNotAllowed(repo string, on bool) bool {
	_, ok := setupcheck.RerunRow(on, s.noted(repo))
	return ok
}
