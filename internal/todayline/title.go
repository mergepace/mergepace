package todayline

import (
	"strconv"
	"strings"
)

// A change is called by its own title, with its number after it. A title that
// says no more than the number ("#41", "Task #41") is none.

// Titled is title, or "" when it is empty or only ref ("#41", "PR #7", "LIN-4").
func Titled(title, ref string) string {
	title = strings.TrimSpace(title)
	bare := strings.ToLower(title)
	for _, lead := range []string{"task ", "pull request ", "pr "} {
		bare = strings.TrimPrefix(bare, lead)
	}
	if number := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ref)), "pr "); bare == number || "#"+bare == number {
		return ""
	}
	return title
}

// TaskTitle is what the task ref is called: its title, or in words that none
// is known. A ref "PR #7" is a pull request.
func TaskTitle(title, ref string) string {
	if t := Titled(title, ref); t != "" {
		return t
	}
	if number, ok := strings.CutPrefix(ref, "PR #"); ok {
		return "A pull request with no title yet, #" + number
	}
	return "A task with no title yet, " + ref
}

// PullTitle is TaskTitle for pull request n.
func PullTitle(title string, n int) string { return TaskTitle(title, "PR #"+strconv.Itoa(n)) }

// Opened are the tasks and pull requests that pulls are the work of ("#41",
// "pr #7", in lower case): such a task is where its pull request is, whoever
// still holds it.
func Opened(pulls []Pull) map[string]bool {
	out := map[string]bool{}
	for _, p := range pulls {
		out["pr #"+strconv.Itoa(p.Number)] = true
		for _, t := range p.Tasks {
			out[strings.ToLower(t)] = true
		}
	}
	return out
}
