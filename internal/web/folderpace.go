package web

import (
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/route"
)

// Most open pull requests per folder (#6451): repo_status lists the busy
// folders, and says in its held lines when they are why nothing starts.

// folderLimitHint is the line under the setting's row (Rules, More limits).
const folderLimitHint = "Mergepace merges one pull request per folder at a time, or a few together in a merge train, so many open ones in a folder only queue. New tasks wait while a folder is at this number, and tasks in other folders go first."

// busyFolderLines is repo_status's busy_folders: "internal/web: 2 open, 6
// tasks wait" for each folder at the limit; none when q is nil.
func busyFolderLines(q *route.Queue) []string {
	if q == nil {
		return nil
	}
	out := make([]string, 0, len(q.Folders))
	for _, f := range q.Folders {
		out = append(out, f.Words())
	}
	return out
}

// folderHeld is repo_status's held line when every task that could start
// waits for a busy folder: nothing starts until a pull request there
// merges. "" when some task can start, or no task waits for a folder.
func folderHeld(q *route.Queue) string {
	if q == nil || q.Ready > 0 {
		return ""
	}
	var names []string
	waiting := 0
	for _, f := range q.Folders {
		if f.Waiting > 0 {
			names = append(names, f.Folder+" ("+strconv.Itoa(f.Open)+" open)")
			waiting += f.Waiting
		}
	}
	if waiting == 0 {
		return ""
	}
	return "No new work starts: " + strconv.Itoa(waiting) + " " + map[bool]string{true: "task waits", false: "tasks wait"}[waiting == 1] +
		" for a busy folder, " + strings.Join(names, ", ") + ". Pull requests there merge one at a time, or a few together in a merge train, so more work starts as they merge."
}
