package todayline

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A change is called by its own title, with its number after it. A title that
// says no more than the number ("#41", "Task #41") is none.

// types are the commit types a title may lead with ("feat: ..."). Only these
// are cut, so "Login: keep the name" stays.
var types = map[string]bool{"feat": true, "fix": true, "docs": true, "chore": true, "refactor": true, "test": true,
	"tests": true, "perf": true, "style": true, "build": true, "ci": true, "revert": true}

// Plain is title as people read it: a leading type ("feat:", "fix(web):",
// "docs!:") is cut and the next letter is a capital. A title that would be
// left empty, or whose lead isn't a known type, stays as it is. Use it only
// to show a title: what is saved, sent or decided on keeps the full one.
func Plain(title string) string {
	t := strings.TrimSpace(title)
	head, rest, ok := strings.Cut(t, ":")
	if !ok {
		return title
	}
	name := strings.TrimSuffix(head, "!")
	if i := strings.IndexByte(name, '('); i >= 0 {
		if !strings.HasSuffix(name, ")") || i == len(name)-2 {
			return title
		}
		name = name[:i]
	}
	rest = strings.TrimSpace(rest)
	if !types[strings.ToLower(name)] || rest == "" {
		return title
	}
	r, size := utf8.DecodeRuneInString(rest)
	return string(unicode.ToUpper(r)) + rest[size:]
}

// Titled is title as people read it (Plain), or "" when it is empty or only
// ref ("#41", "PR #7", "LIN-4").
func Titled(title, ref string) string {
	title = Plain(strings.TrimSpace(title))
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

// RunTitle is what a run on pull request n is called: the pull request's
// title, else its task's, else in words what the agent does ("Fixing pull
// request #55"), never that no title is known. reviewing picks the verb.
func RunTitle(prTitle, taskTitle string, n int, reviewing bool) string {
	ref := "PR #" + strconv.Itoa(n)
	for _, t := range []string{prTitle, taskTitle} {
		if t = Titled(t, ref); t != "" {
			return t
		}
	}
	if reviewing {
		return "Reviewing pull request #" + strconv.Itoa(n)
	}
	return "Fixing pull request #" + strconv.Itoa(n)
}
