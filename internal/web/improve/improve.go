// Package improve is "Help improve Mergepace" on Settings › Workspace: what
// this server counts of a workspace's work, and the switch that stops it
// (docs/design/weakspots, "What people see"). It never says the counts can't
// lead to a workspace: in the database each belongs to a repository.
package improve

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/mergepace/mergepace/internal/web/ui"
)

// Off and On are the presses, as the form's "act".
const (
	Off = "improve-off"
	On  = "improve-on"
)

const title = "Help improve Mergepace"

var counted = []string{
	"How often setup stops, a form is refused and a page is slow.",
	"How often Mergepace gets stuck, starts an agent for nothing, or a person has to step in.",
	"Which settings were moved from this server's own, and which way: up, down, on or off. Never the number or text they were changed to.",
	"The rough type of each repository: its size, main language, and whether it has tests.",
	"Never kept: who did it, code, titles, comments, file or branch names, or what anyone typed.",
	"If the same problem shows in 3 or more workspaces, it becomes a public task for Mergepace. Whoever runs this server can also make a public task of a problem fewer workspaces have. Either way the task says nothing about whose it was.",
}

// Switch is one workspace's switch.
type Switch struct {
	Store interface {
		WeakOff(ctx context.Context, id string) (bool, error)
		SetWeakOff(ctx context.Context, id string, off bool, now time.Time) error
	}
	Everyone bool   // the server counts every workspace; else there is nothing to turn off
	ID, Name string // the workspace's
	Log      *slog.Logger
}

func (s Switch) none() bool { return !s.Everyone || s.Store == nil }

// Row is the switch, with a button for an admin, posting to post; nil where
// there is nothing to turn off.
func (s Switch) Row(ctx context.Context, admin bool, post string) []ui.Row {
	if s.none() {
		return nil
	}
	row := ui.Row{Title: "Count where it gets in the way", Value: "On", Details: counted,
		Line: "Mergepace counts where it gets in your way, so its team can fix it. The counts are numbers for each repository and day, kept 90 days."}
	off, err := s.Store.WeakOff(ctx, s.ID)
	if err != nil {
		s.Log.Warn("workspace settings: couldn't read whether it helps improve Mergepace", "err", err)
		return []ui.Row{{Title: row.Title, Line: "Mergepace couldn't read this just now. Reload in a minute."}}
	}
	label, act := "Turn it off", Off
	if off {
		row.Line, row.Value, label, act = "Nothing is counted for this workspace.", "Off", "Turn it on", On
	}
	if admin {
		row.Action = &ui.Action{Label: label, Post: post, Plain: true, Aria: label + ": " + title, Fields: []ui.Field{{Name: "act", Value: act}}}
	} else {
		row.Line += " An admin of the workspace can change this."
	}
	return []ui.Row{row}
}

// Press turns it off or on for by, an admin or not, as read fresh. Off
// deletes what was counted at once, and no server copy counts it again. On
// again counts from the next whole UTC day (store.WeakOnFrom).
func (s Switch) Press(ctx context.Context, admin, off bool, by string, now time.Time) (code int, done, failed string) {
	if s.none() {
		return http.StatusNotFound, "", "This server doesn't count where Mergepace gets in the way of workspaces, so there is nothing to change."
	}
	if !admin {
		return http.StatusForbidden, "", "Only an admin of " + s.Name + " can change this."
	}
	if err := s.Store.SetWeakOff(ctx, s.ID, off, now); err != nil {
		s.Log.Warn("workspace settings: couldn't change whether it helps improve Mergepace", "err", err)
		return http.StatusServiceUnavailable, "", "Mergepace couldn't save this just now, so nothing changed. Try again in a minute."
	}
	s.Log.Info("workspace: help improve Mergepace changed", "org", s.ID, "off", off, "by", by)
	if off {
		return http.StatusOK, title + " is off. What was counted for " + s.Name + " is deleted.", ""
	}
	return http.StatusOK, title + " is on. Counting starts again tomorrow.", ""
}
