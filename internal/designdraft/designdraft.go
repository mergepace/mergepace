// Package designdraft checks a design the planner sends (docs/design/designdrafts,
// "What Mergepace checks", #1974). It knows no server and no page: a draft and
// the facts about the repository go in, and the first thing to fix comes out
// in plain words, or nil. No model is asked; the text is outside text and only
// its shape is read, never what it says.
//
// The checks:
//
//   - one Markdown file, inside the repository's design paths, and never
//     agent rules, CI files or .mergepace.yml, also when a design path would
//     match them;
//   - at most MaxLines lines and MaxChars characters;
//   - the parts of a design, as headings: the problem, what a person sees,
//     what changes, what stays out, the build order;
//   - every file the text names in backticks exists on the default branch or
//     is marked "(new)";
//   - at most MaxQuestions questions, each with MinChoices to MaxChoices
//     choices and at most one marked as recommended;
//   - nothing that looks like a key or a password.
package designdraft

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/match"
	"github.com/mergepace/mergepace/internal/route"
)

// Limits of a draft.
const (
	// MaxLines is the longest a design is; a longer one is two designs.
	MaxLines = 300
	// MaxChars bounds the text in characters (well above MaxLines of
	// ordinary lines).
	MaxChars = 60000
	// MaxQuestions is the most questions a draft asks a person.
	MaxQuestions = 4
	// MinChoices and MaxChoices bound each question's choices.
	MinChoices = 2
	MaxChoices = 4
	// MaxQuestionChars and MaxChoiceChars bound a question and a choice.
	MaxQuestionChars = 300
	MaxChoiceChars   = 200
	// MaxFiles is the most files a text may name before the check stops
	// (each is looked up on the default branch).
	MaxFiles = 200
)

// StartRule is the rule of a planner start made to write a design for one
// issue; its Task is that issue ("#12"). Only such a start may send a design.
const StartRule = "design"

// StartIssue is the issue a start made to write a design is for, from the
// start's rule and task; ok is false for any other start (fail closed).
func StartIssue(rule, task string) (issue int, ok bool) {
	if rule != StartRule || !strings.HasPrefix(task, "#") {
		return 0, false
	}
	n := 0
	digits := task[1:]
	if digits == "" || len(digits) > 9 {
		return 0, false
	}
	for _, r := range digits {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int(r-'0')
	}
	return n, n > 0
}

// BranchPrefix starts the name of every branch a design is opened on
// (under mergepace/, which is a person's to merge).
const BranchPrefix = "design-"

// ChangeName is the name of the change for issue: the branch is
// mergepace/<ChangeName>.
func ChangeName(issue int) string { return fmt.Sprintf("%s%d", BranchPrefix, issue) }

// Question is one question for the person, with its choices.
type Question struct {
	Text    string   `json:"text"`
	Choices []Choice `json:"choices"`
}

// Choice is one answer to a question; at most one of a question's is marked
// as recommended.
type Choice struct {
	Text        string `json:"text"`
	Recommended bool   `json:"recommended,omitempty"`
}

// Draft is what the planner sends.
type Draft struct {
	Issue     int
	Path      string
	Text      string
	Questions []Question
}

// Rules is what the repository says about designs.
type Rules struct {
	// Paths are the design paths (config.Config.DesignPaths).
	Paths []string
	// Exists says whether a file is on the default branch. It answers an
	// error when that can't be read: then nothing is accepted (fail
	// closed). Nil counts as unreadable.
	Exists func(file string) (bool, error)
}

// ErrUnread is the refusal when the default branch's files can't be read.
var ErrUnread = errors.New("Mergepace couldn't read the files of the default branch just now, so it can't check the files your design names. Send it again in a minute.")

// parts are the parts every design has: its name, and the words of a heading
// that hold it (lower case).
var parts = []struct {
	name  string
	words []string
}{
	{"the problem", []string{"problem"}},
	{"what a person sees", []string{"what a person sees", "what people see"}},
	{"what changes", []string{"what changes"}},
	{"what stays out", []string{"stays out", "not in this", "out of scope"}},
	{"the build order", []string{"build order"}},
}

// Check returns nil when d may be opened as a pull request, else the first
// thing to fix, in words for the planner.
func Check(d Draft, r Rules) error {
	for _, f := range []func(Draft, Rules) error{checkPath, checkSize, checkParts, checkSecrets, checkQuestions, checkFiles} {
		if err := f(d, r); err != nil {
			return err
		}
	}
	return nil
}

// CheckPath is the first thing wrong with path as the file of a design for
// issue inside paths (the repository's design paths), or nil: the check
// Check starts with, for a caller that reads a design's file before there
// is a draft.
func CheckPath(issue int, path string, paths []string) error {
	return checkPath(Draft{Issue: issue, Path: path}, Rules{Paths: paths})
}

func checkPath(d Draft, r Rules) error {
	p := d.Path
	switch {
	case d.Issue <= 0:
		return errors.New("Name the issue the design is for (its number).")
	case p == "" || !utf8.ValidString(p) || strings.IndexFunc(p, unicode.IsControl) >= 0 || strings.ContainsAny(p, `\:*?"<>|`) ||
		strings.HasPrefix(p, "/") || path.Clean(p) != p || strings.Contains(p, ".."):
		return errors.New("The file's path must be a plain path inside the repository, such as docs/design/export/README.md.")
	case !strings.EqualFold(path.Ext(p), ".md"):
		return errors.New("A design is one Markdown file: give a path that ends in .md.")
	case protected(p):
		return errors.New("A design never goes in agent rules, CI files or .mergepace.yml. Choose a path in the design folder.")
	case !match.Any(r.Paths, p):
		return fmt.Errorf("The path %s is outside this repository's design paths (%s). Choose a path inside them.", p, strings.Join(r.Paths, ", "))
	}
	return nil
}

// protected reports whether p is agent rules, a CI file or Mergepace's
// settings, or could be taken for one (by its case), whatever the design
// paths say.
func protected(p string) bool {
	return route.NeedsPerson([]string{p}) || route.NeedsPerson([]string{strings.ToLower(p)})
}

func checkSize(d Draft, _ Rules) error {
	switch {
	case !utf8.ValidString(d.Text) || strings.ContainsRune(d.Text, 0):
		return errors.New("The text has characters Mergepace can't keep (not UTF-8, or a NUL). Remove them and send it again.")
	case strings.TrimSpace(d.Text) == "":
		return errors.New("The design is empty. Send its whole text.")
	case utf8.RuneCountInString(d.Text) > MaxChars:
		return fmt.Errorf("The design is longer than %d characters. Shorten it, or split it into two designs.", MaxChars)
	}
	if n := lines(d.Text); n > MaxLines {
		return fmt.Errorf("The design has %d lines; a design has at most %d. A longer one is two designs: send the first, and the next when it is merged.", n, MaxLines)
	}
	return nil
}

// lines is the number of lines in s (a last line without a line break counts).
func lines(s string) int {
	n := strings.Count(s, "\n")
	if !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

var heading = regexp.MustCompile(`^#{1,6}\s+(.*\S)\s*$`)

func checkParts(d Draft, _ Rules) error {
	var heads []string
	inFence := false
	for _, l := range strings.Split(d.Text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			inFence = !inFence
			continue
		}
		if m := heading.FindStringSubmatch(l); m != nil && !inFence {
			heads = append(heads, strings.ToLower(m[1]))
		}
	}
	var missing []string
next:
	for _, p := range parts {
		for _, h := range heads {
			for _, w := range p.words {
				if strings.Contains(h, w) {
					continue next
				}
			}
		}
		missing = append(missing, p.name)
	}
	if len(missing) > 0 {
		return fmt.Errorf("The design lacks a heading for: %s. Add a heading for each (for example \"## Problem\", \"## What a person sees\", \"## What changes\", \"## Not in this design\", \"## Build order\").", strings.Join(missing, ", "))
	}
	return nil
}

// Patterns of what looks like a key or a password (the repository's own rule
// for code, plus a bearer token): a design is public once merged.
var secretShapes = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(secret|token|passw(or)?d|api[_-]?key)["']?\s*[:=]\s*["']?[^"'\s]{12,}`),
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\b(?:[A-Za-z]{2,12}[_-]){1,3}[A-Za-z0-9]{8,}[0-9][A-Za-z0-9]{8,}`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`),
	regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]{16,}`),
}

// Secret reports whether s looks like it holds a key or a password.
func Secret(s string) bool {
	for _, re := range secretShapes {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

func checkSecrets(d Draft, _ Rules) error {
	all := d.Text
	for _, q := range d.Questions {
		all += "\n" + q.Text
		for _, c := range q.Choices {
			all += "\n" + c.Text
		}
	}
	if Secret(all) {
		return errors.New("Something in the text looks like a key or a password. A design is public once merged: take it out and send the design again.")
	}
	return nil
}

func checkQuestions(d Draft, _ Rules) error {
	if len(d.Questions) > MaxQuestions {
		return fmt.Errorf("A design asks at most %d questions; this one asks %d. Keep the ones only a person can answer.", MaxQuestions, len(d.Questions))
	}
	for i, q := range d.Questions {
		n := i + 1
		switch {
		case strings.TrimSpace(q.Text) == "" || utf8.RuneCountInString(q.Text) > MaxQuestionChars || !utf8.ValidString(q.Text):
			return fmt.Errorf("Question %d needs its text, at most %d characters.", n, MaxQuestionChars)
		case len(q.Choices) < MinChoices || len(q.Choices) > MaxChoices:
			return fmt.Errorf("Question %d has %d choices; give it %d to %d.", n, len(q.Choices), MinChoices, MaxChoices)
		}
		rec := 0
		for _, c := range q.Choices {
			if strings.TrimSpace(c.Text) == "" || utf8.RuneCountInString(c.Text) > MaxChoiceChars || !utf8.ValidString(c.Text) {
				return fmt.Errorf("Each choice of question %d needs its text, at most %d characters.", n, MaxChoiceChars)
			}
			if c.Recommended {
				rec++
			}
		}
		if rec > 1 {
			return fmt.Errorf("Question %d marks %d choices as recommended; mark at most one.", n, rec)
		}
	}
	return nil
}

// fileName is a name in backticks that reads as a file of the repository: a
// path with a folder or a known extension, no spaces, no glob, no address.
var (
	backticked = regexp.MustCompile("`([^`\\n]+)`")
	fileLike   = regexp.MustCompile(`^[A-Za-z0-9_.][A-Za-z0-9_./@+-]*$`)
	fileExt    = regexp.MustCompile(`\.(go|md|yml|yaml|json|sql|html|css|js|ts|sh|txt|toml)$`)
)

// Files are the files text names: what is in backticks and reads as a file
// path, each once, with whether it is marked "(new)" right after.
func Files(text string) (names []string, isNew map[string]bool) {
	isNew = map[string]bool{}
	seen := map[string]bool{}
	inFence := false
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		for _, m := range backticked.FindAllStringSubmatchIndex(l, -1) {
			f := l[m[2]:m[3]]
			if !fileLike.MatchString(f) || strings.Contains(f, "://") || strings.Contains(f, "..") ||
				strings.HasPrefix(f, "/") || strings.HasSuffix(f, "/") || !(strings.Contains(f, "/") || fileExt.MatchString(f)) ||
				match.Wild(f) || !strings.Contains(f, ".") {
				continue
			}
			if !seen[f] {
				seen[f] = true
				names = append(names, f)
			}
			after := l[m[1]:]
			if len(after) > 12 {
				after = after[:12]
			}
			if strings.Contains(strings.ToLower(after), "(new)") {
				isNew[f] = true
			}
		}
	}
	return names, isNew
}

func checkFiles(d Draft, r Rules) error {
	names, isNew := Files(d.Text)
	if len(names) > MaxFiles {
		return fmt.Errorf("The design names %d files; at most %d are checked. Name fewer, or split the design.", len(names), MaxFiles)
	}
	var missing []string
	for _, f := range names {
		if isNew[f] || f == d.Path {
			continue
		}
		if r.Exists == nil {
			return ErrUnread
		}
		ok, err := r.Exists(f)
		if err != nil {
			return ErrUnread
		}
		if !ok {
			missing = append(missing, f)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("These files are not on the default branch: %s. Fix the name, or mark a file the build creates with \"(new)\" right after it.", strings.Join(missing, ", "))
	}
	return nil
}
