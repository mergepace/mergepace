package operator

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A report made a Mergepace task (docs/design/operator/README.md, "Report a
// problem"; #866): "Make it a Mergepace task" opens an issue whose words an
// operator wrote for it, never the reporter's text or names. Leaks says
// what of a report is in those words, so it isn't sent.

// RunWords is how many words in a row, taken from the report, count as its
// text in a task's words.
const RunWords = 8

// Limits of a task's words.
const (
	// TaskTitleMax is the most characters of a task's title.
	TaskTitleMax = 200
	// TaskBodyMax is the most characters of its text.
	TaskBodyMax = 10000
)

// Refusals of a task's words. They never quote them.
var (
	ErrNoTaskTitle   = errors.New("write the task's title, then press Open the issue again")
	ErrNoTaskBody    = errors.New("write what the task is, then press Open the issue again")
	ErrTaskTitleLong = fmt.Errorf("the title is longer than %d characters: shorten it, then press Open the issue again", TaskTitleMax)
	ErrTaskBodyLong  = fmt.Errorf("the text is longer than %d characters: shorten it, then press Open the issue again", TaskBodyMax)
)

// CheckTask checks a task's title and text: 1 to TaskTitleMax and 1 to
// TaskBodyMax characters, not counting spaces around them, and text
// Mergepace can read.
func CheckTask(title, body string) error {
	for _, c := range []struct {
		s          string
		max        int
		empty, big error
	}{{title, TaskTitleMax, ErrNoTaskTitle, ErrTaskTitleLong}, {body, TaskBodyMax, ErrNoTaskBody, ErrTaskBodyLong}} {
		if !utf8.ValidString(c.s) {
			return ErrNotUTF8Text
		}
		switch n := utf8.RuneCountInString(strings.TrimSpace(c.s)); {
		case n == 0:
			return c.empty
		case n > c.max:
			return c.big
		}
	}
	return nil
}

// TaskAct is the operator log's line for a report made a task; its Why is
// TaskWhy(n), and TaskOf reads the issue's number back from it.
const TaskAct = "Made it a Mergepace task"

// TaskWhy is the log line's why for issue n.
func TaskWhy(n int) string { return "Mergepace task #" + strconv.Itoa(n) }

// TaskOf is the issue number in a log line's why written by TaskWhy; ok is
// false for anything else.
func TaskOf(why string) (n int, ok bool) {
	s, found := strings.CutPrefix(why, "Mergepace task #")
	if !found {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	return n, err == nil && n > 0 && strconv.Itoa(n) == s
}

// TaskLabels are the labels of an issue Mergepace opens in the server's own
// repository: "bug", and task, the label that makes an issue a task, when
// there is one.
func TaskLabels(task string) []string {
	if task = strings.TrimSpace(task); task == "" {
		return []string{"bug"}
	}
	return []string{"bug", task}
}

// ReportText is what of a report must not reach a task: who sent it and
// the names they sent (ReportFacts), the case it is on, and their own words.
type ReportText struct {
	ReportFacts
	// Case is the report's case; its address must not go either.
	Case int64
	// Words are the sender's words: what happened, what they expected and
	// each of their messages.
	Words []string
}

// Leaks returns what of r is in a task's title or body, each once, in the
// order: the sender's login, the owner, the names they sent, the case's
// address, then each run of RunWords or more words in a row taken from
// their words, as the task's text has it. None: the task may go.
//
// A login, an owner or a name counts as a whole word in any case ("bob"
// in "Bob's", not in "bobcat"). A run counts words as letters and digits,
// in any case, whatever lies between them.
func Leaks(title, body string, r ReportText) []string {
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		if k := strings.ToLower(s); !seen[k] {
			seen[k] = true
			out = append(out, s)
		}
	}
	texts := []string{title, body}
	names := append([]string{r.Login, r.Owner}, r.Names...)
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" && slicesAny(texts, func(t string) bool { return hasWord(t, n) }) {
			add(n)
		}
	}
	if r.Case > 0 {
		addr := "/admin/case/" + strconv.FormatInt(r.Case, 10)
		if slicesAny(texts, func(t string) bool { return hasWord(t, addr) }) {
			add(addr)
		}
	}
	runs := reportRuns(r.Words)
	for _, t := range texts {
		for _, run := range takenRuns(t, runs) {
			add(run)
		}
	}
	return out
}

func slicesAny(ts []string, f func(string) bool) bool {
	for _, t := range ts {
		if f(t) {
			return true
		}
	}
	return false
}

// wordRune is a rune that joins a word: a name ends where these do.
func wordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-'
}

// hasWord says whether name is in text, in any case, with no word rune
// just before or after it where name starts or ends with one.
func hasWord(text, name string) bool {
	t, n := strings.ToLower(text), strings.ToLower(name)
	first, _ := utf8.DecodeRuneInString(n)
	last, _ := utf8.DecodeLastRuneInString(n)
	for from := 0; from <= len(t)-len(n); {
		i := strings.Index(t[from:], n)
		if i < 0 {
			return false
		}
		i += from
		end := i + len(n)
		before, _ := utf8.DecodeLastRuneInString(t[:i])
		after, _ := utf8.DecodeRuneInString(t[end:])
		if (!wordRune(first) || !wordRune(before)) && (!wordRune(last) || !wordRune(after)) {
			return true
		}
		from = i + 1
	}
	return false
}

// word is one word of a text: its letters and digits in lower case, and
// where it starts and ends in the text.
type word struct {
	w          string
	start, end int
}

// words are text's words: each run of letters and digits.
func words(text string) []word {
	var out []word
	start := -1
	for i, r := range text {
		in := unicode.IsLetter(r) || unicode.IsDigit(r)
		switch {
		case in && start < 0:
			start = i
		case !in && start >= 0:
			out = append(out, word{strings.ToLower(text[start:i]), start, i})
			start = -1
		}
	}
	if start >= 0 {
		out = append(out, word{strings.ToLower(text[start:]), start, len(text)})
	}
	return out
}

// runKey is RunWords words in a row, as one key.
func runKey(ws []word) string {
	var b strings.Builder
	for i, w := range ws {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(w.w)
	}
	return b.String()
}

// reportRuns are the runs of RunWords words in a row in each of texts.
func reportRuns(texts []string) map[string]bool {
	runs := map[string]bool{}
	for _, t := range texts {
		ws := words(t)
		for i := 0; i+RunWords <= len(ws); i++ {
			runs[runKey(ws[i:i+RunWords])] = true
		}
	}
	return runs
}

// takenRuns are the parts of text made of runs: each the longest stretch
// of words where every RunWords in a row is one, as text has it.
func takenRuns(text string, runs map[string]bool) []string {
	if len(runs) == 0 {
		return nil
	}
	ws := words(text)
	var out []string
	last := -1 // the last word of the stretch so far, -1 for none
	first := 0
	for i := 0; i+RunWords <= len(ws); i++ {
		if !runs[runKey(ws[i:i+RunWords])] {
			continue
		}
		if last < i {
			if last >= 0 {
				out = append(out, text[ws[first].start:ws[last].end])
			}
			first = i
		}
		last = i + RunWords - 1
	}
	if last >= 0 {
		out = append(out, text[ws[first].start:ws[last].end])
	}
	return out
}
