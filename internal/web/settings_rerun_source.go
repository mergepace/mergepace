package web

import (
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

// rerunNotAllowed is true while the code host last refused a re-run and the
// setting is on, from the saved Setup note.
func (s *Server) rerunNotAllowed(repo string, on bool) bool {
	_, ok := setupcheck.RerunRow(on, s.noted(repo))
	return ok
}
