package recovery

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Task files (docs/design/recovery/README.md, "Other uses of the helper"):
// for a ready task with no file list, the helper suggests one. The case
// holds only Mergepace's own facts: the task's number, its labels and the
// files that changed together in recent merged pull requests near the
// files the task names. Never the task's title or body. The answer is a
// suggestion a person accepts; Mergepace never writes it by itself.

// TaskFilesInstructions is the fixed text a helper gets with every case.
const TaskFilesInstructions = `You help a planner choose which files a task will change.
Read the case: the task's number and labels, the files it already names, and groups of files that changed together in recent merged pull requests.
Answer with a list of file paths, one path per line, most likely first, nothing else.
Only list paths that appear in the case. Do not write links or explanations.`

// Limits of a task-files case and answer.
const (
	// MaxTaskFilesLabels is the most labels a case lists.
	MaxTaskFilesLabels = 20
	// MaxTaskFilesGroups is the most groups of files a case lists.
	MaxTaskFilesGroups = 20
	// MaxTaskFilesPerGroup is the most files of one group a case lists.
	MaxTaskFilesPerGroup = 15
	// MaxTaskFilesNamed is the most named files a case lists.
	MaxTaskFilesNamed = 30
	// MaxTaskFilesAnswer is the most files a suggestion keeps.
	MaxTaskFilesAnswer = 20
	// MaxTaskFilesAnswerBytes is the most of a raw answer that is read.
	MaxTaskFilesAnswerBytes = 4000
)

// TaskFilesFacts is what Mergepace knows about a ready task with no file
// list. It holds no title, body or comment.
type TaskFilesFacts struct {
	Task   int
	Labels []string
	// Named are the files the task already names (its Paths: line, where
	// it has some).
	Named []string
	// Together are groups of files that changed together in recent merged
	// pull requests near Named, one group per pull request.
	Together [][]string
}

// labelRe is the only shape of label a case carries.
var labelRe = regexp.MustCompile(`^[a-z][a-z0-9_:-]{0,39}$`)

// TaskFilesKey is the key a suggestion is made once for: the task and
// the files it names. A changed list is a new key.
func TaskFilesKey(f TaskFilesFacts) string {
	var named []string
	for _, p := range f.Named {
		if pathRe.MatchString(p) {
			named = append(named, p)
		}
	}
	sort.Strings(named)
	return fmt.Sprintf("%d@%s", f.Task, strings.Join(named, ","))
}

// TaskFilesCase is the case as plain text for a helper: cleaned facts
// only, cut to the limits above. Labels and paths are outside text, so
// any of another shape is left out.
func TaskFilesCase(f TaskFilesFacts) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Task #%d\n", max(f.Task, 0))
	b.WriteString("Labels:")
	n := 0
	for _, l := range f.Labels {
		if n == MaxTaskFilesLabels {
			break
		}
		if labelRe.MatchString(l) {
			fmt.Fprintf(&b, " %s", l)
			n++
		}
	}
	if n == 0 {
		b.WriteString(" none")
	}
	b.WriteString("\n\nFiles the task names:\n")
	n = 0
	for _, p := range f.Named {
		if n < MaxTaskFilesNamed && pathRe.MatchString(p) {
			fmt.Fprintf(&b, "- %s\n", p)
			n++
		}
	}
	if n == 0 {
		b.WriteString("- none\n")
	}
	b.WriteString("\nFiles that changed together in recent merged pull requests:\n")
	groups := 0
	for _, g := range f.Together {
		var ok []string
		for _, p := range g {
			if len(ok) < MaxTaskFilesPerGroup && pathRe.MatchString(p) {
				ok = append(ok, p)
			}
		}
		if len(ok) == 0 || groups == MaxTaskFilesGroups {
			continue
		}
		groups++
		fmt.Fprintf(&b, "- %s\n", strings.Join(ok, ", "))
	}
	if groups == 0 {
		b.WriteString("- none\n")
	}
	return b.String()
}

// CheckTaskFiles reads a helper's raw answer: one path per line, list
// marks removed. A path is kept only when it has the plain shape of a
// path and exists reports it is in the repository, so a made-up or odd
// name is dropped. At most MaxTaskFilesAnswer paths, in the order given,
// without repeats. A too long or unreadable answer, or one with no path
// left, gives nil: nothing is shown (fail closed). The paths are
// suggestions only and never read as facts.
func CheckTaskFiles(raw string, exists func(path string) bool) []string {
	if len(raw) > MaxTaskFilesAnswerBytes || !utf8.ValidString(raw) || exists == nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, l := range strings.Split(raw, "\n") {
		l = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
				return ' '
			}
			return r
		}, l)
		l = strings.Trim(strings.TrimSpace(listRe.ReplaceAllString(strings.TrimSpace(l), "")), "`")
		if !pathRe.MatchString(l) || seen[l] || !exists(l) {
			continue
		}
		seen[l] = true
		out = append(out, l)
		if len(out) == MaxTaskFilesAnswer {
			break
		}
	}
	return out
}
