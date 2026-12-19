package web

import (
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
)

// flakyTasksOf lists repo's tasks as last read (no read from the git host)
// for a flaky_test item to link to the one that names its test or job (#67).
// Titles are outside text: they are only compared, never followed.
func flakyTasksOf(r *route.Router, repo string) []stuck.FlakyTask {
	tasks := r.CachedTasks(repo)
	out := make([]stuck.FlakyTask, 0, len(tasks))
	for _, t := range tasks {
		if t.Title != "" {
			out = append(out, stuck.FlakyTask{Ref: t.Ref, Title: t.Title, URL: t.URL})
		}
	}
	return out
}
