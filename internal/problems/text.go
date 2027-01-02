package problems

import (
	"cmp"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/taskform"
	"github.com/mergepace/mergepace/internal/wording"
)

// maxTitle is the longest an issue's title may be (docs/design/messages).
const maxTitle = 60

// frame writes one function of this repository as "file:line pkg.Func", or
// "" for any other: only this repository's own names are shown.
func frame(fn, file string, line int) string {
	rest, ok := strings.CutPrefix(fn, module)
	if !ok {
		return ""
	}
	// The file's folder is the function's package, whatever folder the
	// server was built in.
	dir := rest
	slash := strings.LastIndex(rest, "/") + 1
	if dot := strings.Index(rest[slash:], "."); dot >= 0 {
		dir = rest[:slash+dot]
	}
	at := path.Join(dir, path.Base(strings.ReplaceAll(file, "\\", "/")))
	if line > 0 {
		at += ":" + strconv.Itoa(line)
	}
	return at + " " + rest[slash:]
}

// splitFrame is frame's file, without its line, and function.
func splitFrame(s string) (file, fn string) {
	file, fn, _ = strings.Cut(s, " ")
	file, _, _ = strings.Cut(file, ":")
	return file, fn
}

// catches are the functions a crash passes through on its way to the log:
// not where it happened.
var catches = []string{"internal/safe/", "internal/web/errcount.go"}

var stackFile = regexp.MustCompile(`^\t(.+):(\d+)(?: \+0x[0-9a-f]+)?$`)

// frames reads debug.Stack's text and keeps this repository's own
// functions, where it crashed first. The arguments in it are dropped.
func frames(stack string) []string {
	lines := strings.Split(stack, "\n")
	// What is above "panic(" is the code that caught it.
	for i, l := range lines {
		if strings.HasPrefix(l, "panic(") {
			lines = lines[i:]
			break
		}
	}
	var out []string
	for i := 0; i+1 < len(lines) && len(out) < maxFrames; i++ {
		m := stackFile.FindStringSubmatch(lines[i+1])
		if m == nil {
			continue
		}
		fn := strings.TrimPrefix(lines[i], "created by ")
		fn, _, _ = strings.Cut(fn, " in goroutine")
		if j := strings.LastIndex(fn, "("); j > 0 && strings.HasSuffix(fn, ")") {
			fn = fn[:j]
		}
		line, _ := strconv.Atoi(m[2])
		f := frame(fn, m[1], line)
		if f == "" || slices.ContainsFunc(catches, func(c string) bool { return strings.HasPrefix(f, c) }) {
			continue
		}
		out = append(out, f)
	}
	return out
}

func sorted(ps []Problem) []Problem {
	slices.SortFunc(ps, func(a, b Problem) int { return strings.Compare(a.Key(), b.Key()) })
	return ps
}

// what names the problem in a few words.
func (p Problem) what() string {
	switch {
	case p.Crash && p.Func != "":
		return "crash in " + shortFunc(p.Func)
	case p.Status != "" && p.Where != "":
		return p.Status + " on " + p.Where
	}
	return strings.TrimSuffix(p.Text, ".")
}

// shortFunc is "(*Server).page.func1" as "page".
func shortFunc(fn string) string {
	parts := strings.Split(fn, ".")
	for i := len(parts) - 1; i > 0; i-- {
		if s := parts[i]; s != "" && !strings.HasPrefix(s, "func") && strings.Trim(s, "0123456789") != "" {
			return s
		}
	}
	return fn
}

// Title is the issue's title, and how the issue is found again: the same
// for the same kind of problem, whatever the version. The end of a long one
// is a short sum of the whole key, so two problems never share a title.
func (p Problem) Title() string {
	id := " (" + sum(p.Key()) + ")"
	return "Bug: " + wording.Clip(p.what(), maxTitle-len("Bug: ")-len(id)) + id
}

// Body is the issue's text. version is the commit the server runs.
func (p Problem) Body(version string) string {
	why := "The live server logged this " + wording.Count(p.Count, "time", "times") + " since " + p.First.UTC().Format("2 Jan, 15:04") + " UTC: " + message.Quote(p.Text, 200)
	if p.Crash {
		why = "The live server crashed here and went on. Seen " + wording.Count(p.Count, "time", "times") + " since " + p.First.UTC().Format("2 Jan, 15:04") + " UTC"
	}
	if p.Job != "" {
		why += ", in the job " + message.Quote(p.Job, 100)
	} else if p.Where != "" {
		why += ", in " + message.Quote(p.Where, 100)
	}
	why += ". Cause, from the type of error: " + string(p.cause()) + "."
	next := "find the cause and fix that, with a test that fails without the fix. Don't only hide the log line."
	t := taskform.Task{Title: p.Title(), DoneWhen: []string{"The error no longer happens, or it is handled and logged as a warning because nothing is broken."}}
	file, fn := p.File, p.Func
	if p.JobFile != "" { // the job's own code, not the scheduler that logged it
		file, fn = p.JobFile, p.JobFunc
	}
	if file != "" {
		t.Paths = []taskform.Path{{Name: file}, {Name: strings.TrimSuffix(file, ".go") + "_test.go"}}
	}
	detail := []string{}
	if file != "" {
		detail = append(detail, "- From: `"+file+"`, `"+fn+"`.")
	}
	if p.JobFile != "" && p.File != "" {
		detail = append(detail, "- Logged by: `"+p.File+"`, `"+p.Func+"`.")
	}
	if p.Kind != "" {
		detail = append(detail, "- Type of error: `"+p.Kind+"`.")
	}
	detail = append(detail, "- Version: `"+version+"`.",
		"- The error's own text isn't here, because it can name a repository or a person. It is in the server's log, next to the line above.")
	if len(p.Stack) > 0 {
		detail = append(detail, "", "Where it crashed, innermost first:", "", "```", strings.Join(p.Stack, "\n"), "```")
	}
	return taskIssue(message.Message{Why: why, Next: next, Detail: detail}, t)
}

// taskIssue writes m in the one task layout (message.TaskIssue). If the
// writer refuses (a file name it can't read back), the issue is still
// opened, as plain text with its Done when line, and the task check sends
// it to a person.
func taskIssue(m message.Message, t taskform.Task) string {
	if r, err := message.TaskIssue(m, "", t); err == nil {
		return r.Body
	}
	m.Next += "\n\nDone when: " + strings.Join(t.DoneWhen, " ")
	return message.Issue(m).Body
}

// cause is p's cause, CauseUnknown when the line had no error.
func (p Problem) cause() Cause { return cmp.Or(p.Cause, CauseUnknown) }

// AgainComment says a closed problem came back.
func (p Problem) AgainComment(version string) string {
	return message.Comment(message.Message{What: "This happened again on the live server, " + wording.Count(p.Count, "time", "times"),
		Why:    "The server started after this issue was closed, so the fix didn't cover it.",
		Next:   "find what the first fix missed. This issue is open again.",
		Detail: []string{"Version: `" + version + "`."}}).Body
}

// togetherTitle is the one issue for many kinds at once.
const togetherTitle = "Bug: many server errors at the same time"

func togetherBody(ps []Problem, version string) string {
	var b strings.Builder
	for i, p := range ps {
		if i == 20 {
			fmt.Fprintf(&b, "- and %d more\n", len(ps)-i)
			break
		}
		fmt.Fprintf(&b, "- %s", message.Quote(p.what(), 120))
		if f := cmp.Or(p.JobFile, p.File); f != "" {
			fmt.Fprintf(&b, " in `%s`", f)
		}
		fmt.Fprintf(&b, ", cause: %s\n", p.cause())
	}
	return taskIssue(message.Message{
		Why:    wording.Count(len(ps), "kind", "kinds") + " of errors came within minutes of each other on the live server. They likely share one cause, such as the database not answering, so this is one issue:\n\n" + strings.TrimRight(b.String(), "\n"),
		Next:   "a person checks the server's log for that time and says what the cause was. If it was an outage that is over, close this.",
		Detail: []string{"Version: `" + version + "`."},
	}, taskform.Task{Title: togetherTitle, DoneWhen: []string{"The log for that time is checked and the cause is written here, or this is closed because the outage is over."}})
}
