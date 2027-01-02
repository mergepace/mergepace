package taskform

import (
	"regexp"
	"strings"

	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
)

// section is the part of the text the reader is in.
type section int

const (
	inWhat section = iota
	inDone
	inHow
	inNot
	inPaths // after a Paths line: bullets under it still belong to it
	inAfter // after an "After:" line with nothing after the colon: a list under it is its refs
	inTail  // after the labelled parts: lines it can't place
)

// Read turns a task's plain text into the record (Title is left empty: a
// platform keeps it beside the text). Each adapter first turns its markup
// into plain text.
//
// It reads what Write writes, and is forgiving because people write tasks
// too: a heading with a list under it ("## Paths"), lists with "*", paths in
// code marks. The rules:
//
//   - "Done when" ends at the next label, or at the first line after a blank
//     one that is not a list item.
//   - "How to check" and "Not in this task" end at a blank line or at the next
//     Done when, How to check, Not in this task or Design label. A Paths or
//     After line inside them is their text: it gives no files and no refs.
//   - Files come from taskhelp.ParsePaths and refs from taskhelp.ParseAfterRefs,
//     over the Paths and After lines only.
//   - Text that fits no field is kept word for word in Unplaced.
func Read(text string) Task {
	r := reader{}
	for _, line := range splitLines(text) {
		r.line(line)
	}
	return r.task()
}

type reader struct {
	sec     section
	what    []string
	items   []string
	doneGap bool // a blank line since the last item
	how     []string
	not     []string
	scan    []string // the Paths and After lines, for the shared parsers
	design  string
	extra   []string
	left    []string // unplaced lines
	// leftAfter: the last of left is an "After:" line with no refs of its own,
	// which a list under it may still give.
	leftAfter bool
}

func (r *reader) line(line string) {
	label, rest, isLabel := labelOf(line)
	if isLabel && (r.sec == inHow || r.sec == inNot) && (label == labelPaths || label == labelFiles || label == labelAfter || label == labelDepends) {
		isLabel = false // their text, not the task's files or refs
	}
	if isLabel {
		r.label(line, label, rest)
		return
	}
	switch r.sec {
	case inWhat:
		r.what = append(r.what, line)
	case inDone:
		r.doneLine(line)
	case inHow:
		r.block(&r.how, line)
	case inNot:
		r.block(&r.not, line)
	case inPaths, inAfter:
		if listItem.MatchString(line) {
			if r.sec == inAfter && r.leftAfter {
				r.left, r.leftAfter = r.left[:len(r.left)-1], false
			}
			r.scan = append(r.scan, line)
			return
		}
		if isBlank(line) {
			return
		}
		r.sec = inTail
		r.tail(line)
	default:
		r.tail(line)
	}
}

func (r *reader) label(line, label, rest string) {
	switch label {
	case labelDoneWhen:
		r.sec, r.doneGap = inDone, false
		if rest != "" {
			r.items = append(r.items, box.ReplaceAllString(rest, ""))
		}
	case labelHow:
		r.sec, r.how = inHow, appendText(nil, rest)
	case labelNot:
		r.sec, r.not = inNot, appendText(nil, rest)
	case labelPaths, labelFiles:
		r.sec = inPaths
		r.scan = append(r.scan, "Paths: "+rest)
	case labelAfter, labelDepends:
		r.sec = inTail
		r.scan = append(r.scan, line)
		if strings.TrimSpace(rest) == "" {
			r.sec = inAfter
		}
		if len(taskhelp.ParseAfterRefs(line)) == 0 {
			r.left = append(r.left, strings.TrimSpace(line))
			r.leftAfter = r.sec == inAfter
		}
	case labelDesign:
		r.sec = inTail
		if r.design == "" {
			r.design = rest
		} else {
			r.left = append(r.left, strings.TrimSpace(line))
		}
	default: // Repository
		r.sec = inTail
		r.extra = append(r.extra, strings.TrimSpace(line))
	}
}

func appendText(lines []string, s string) []string {
	if s == "" {
		return lines
	}
	return append(lines, s)
}

func (r *reader) doneLine(line string) {
	if isBlank(line) {
		r.doneGap = true
		return
	}
	if m := listItem.FindStringSubmatch(line); m != nil {
		r.items = append(r.items, box.ReplaceAllString(strings.TrimSpace(m[1]), ""))
		r.doneGap = false
		return
	}
	if r.doneGap && len(r.items) > 0 {
		r.sec = inTail
		r.tail(line)
		return
	}
	if len(r.items) == 0 { // text after "Done when:" before any item
		r.items = append(r.items, strings.TrimSpace(line))
		return
	}
	r.items[len(r.items)-1] += "\n" + strings.TrimSpace(line)
}

// block adds a line to How to check or Not in this task; a blank line ends it.
func (r *reader) block(dst *[]string, line string) {
	if isBlank(line) {
		r.sec = inTail
		return
	}
	*dst = append(*dst, strings.TrimSpace(line))
}

func (r *reader) tail(line string) {
	switch {
	case isBlank(line):
		if len(r.left) > 0 && r.left[len(r.left)-1] != "" {
			r.left = append(r.left, "")
		}
	case extraLine.MatchString(strings.TrimSpace(line)):
		r.extra = append(r.extra, strings.TrimSpace(line))
	default:
		r.left = append(r.left, strings.TrimRight(line, " \t"))
	}
}

func (r *reader) task() Task {
	t := Task{
		What:       strings.TrimSpace(strings.Join(r.what, "\n")),
		DoneWhen:   r.items,
		HowToCheck: strings.Join(r.how, "\n"),
		NotInTask:  strings.Join(r.not, "\n"),
		Design:     r.design,
		Extra:      r.extra,
		Unplaced:   strings.TrimSpace(strings.Join(r.left, "\n")),
	}
	scan := strings.Join(r.scan, "\n")
	names, unread := taskhelp.ParsePathsChecked(scan)
	t.PathsUnread = string(unread)
	_, bad := taskhelp.ParseAfterChecked(scan)
	switch {
	case t.PathsUnread == "":
		t.PathsUnread = string(taskhelp.AfterUnread(bad))
	case !unread.Dropped(): // both lines can't be read: say so
		t.PathsUnread = string(taskhelp.AlsoAfterUnread(unread, bad))
	}
	for _, n := range names {
		t.Paths = append(t.Paths, Path{Name: n, New: markedNew(scan, n)})
	}
	t.After = taskhelp.ParseAfterRefs(scan)
	return t
}

// markedNew says whether name is followed by "(new)" in the Paths text.
func markedNew(scan, name string) bool {
	re := regexp.MustCompile(`(?:^|[\s,*+\x60'"-])` + regexp.QuoteMeta(name) + `[\x60'"]?\s*\(new\)`)
	return re.MatchString(scan)
}

// PathNames are the files of the task, without the "(new)" mark.
func (t Task) PathNames() []string {
	var out []string
	for _, p := range t.Paths {
		out = append(out, p.Name)
	}
	return out
}

// DoneWhenText is the Done when list as the text a task source keeps: one
// "- " line per item, cut at max characters. "" when there is none, or when
// it holds a control or invisible character (taskhelp.PlainText).
func (t Task) DoneWhenText(max int) string {
	lines := make([]string, len(t.DoneWhen))
	for i, d := range t.DoneWhen {
		lines[i] = "- " + strings.ReplaceAll(d, "\n", "\n  ")
	}
	s := strings.Join(lines, "\n")
	if r := []rune(s); len(r) > max {
		s = string(r[:max])
	}
	if strings.ContainsFunc(s, func(r rune) bool { return r != '\n' && r != '\t' && !taskhelp.PlainText(string(r)) }) {
		return ""
	}
	return s
}

// IsNew says whether the task marks name as a file it creates, "(new)".
func (t Task) IsNew(name string) bool {
	for _, p := range t.Paths {
		if p.Name == name && p.New {
			return true
		}
	}
	return false
}
