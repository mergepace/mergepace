package todayline

import (
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Groups are the tasks that haven't started in words, by what they wait for;
// folder names the busiest folder, "" when there are several or none.
func Groups(w route.WaitCounts, folder string) []ui.WaitGroup {
	if folder != "" {
		folder = ", " + folder
	}
	var out []ui.WaitGroup
	for _, g := range []struct {
		n    int
		one  string
		many string
		rest string
	}{
		{w.Ready, "starts", "start", " next"},
		{w.AfterTask, "waits", "wait", " for another task to finish"},
		{w.Folder, "waits", "wait", " for a busy folder" + folder},
		{w.Files, "waits", "wait", " for a file"},
		{w.Person, "waits", "wait", " for a person"},
		{w.Other, "waits", "wait", " for something else"},
	} {
		if g.n <= 0 {
			continue
		}
		verb := g.many
		if g.n == 1 {
			verb = g.one
		}
		out = append(out, ui.WaitGroup{N: g.n, Text: verb + g.rest})
	}
	return out
}
