package route

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// The question label (config Tasks.QuestionLabel, launch design, "The
// question label"): a task carrying it has a question on it that isn't
// answered yet, so it is never handed out, whatever its other labels.
// next_task leaves it out of the ready list (withoutQuestions); claim_task
// refuses a new claim on it (asksQuestion). Removing the label hands it out
// again.

// labelLister is the optional part of a TaskSource that lists the refs of
// its open tasks carrying a label, with or without the task label. Claim
// reads it for the question label; a source without it has its tasks
// checked only through their labels in the ready list.
type labelLister interface {
	Labelled(ctx context.Context, repo, label string) ([]string, error)
}

// askedList is the refs carrying the question label in one repository, as
// read at a time with one label.
type askedList struct {
	at    time.Time
	gen   uint64 // the repository's generation when read: Invalidate makes it old
	label string
	refs  map[string]bool
	// unread is set when a source's list could never be read: claims wait
	// (fail closed) from it until the cache time ends, so a repository
	// whose issues can't be read isn't read on every claim.
	unread bool
	// bySource is each source's last list read (by sourceKey: its kind and name,
	// never its place, which moves when a source is turned on or off), so a source that fails falls back on its own last
	// list while the others' fresh lists count; a source with no list
	// ever read isn't in it.
	bySource map[string]map[string]bool
}

// maxAsked caps the refs remembered per repository; a list past it is not
// cached (each claim reads it again), so no ref is ever forgotten.
const maxAsked = 1000

// hasLabel reports whether labels has label, ignoring case.
func hasLabel(labels []string, label string) bool {
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), label) {
			return true
		}
	}
	return false
}

// withoutQuestions is tasks without the ones carrying the question label.
func withoutQuestions(tasks []Task, label string) []Task {
	if label == "" {
		return tasks
	}
	out := tasks[:0:0]
	for _, t := range tasks {
		if !hasLabel(t.labels, label) {
			out = append(out, t)
		}
	}
	return out
}

// asksQuestion reports whether task carries repo's question label, and
// that label, from Asked. A task whose source can't list tasks by label is
// never asked (its labels are checked in the ready list only).
func (r *Router) asksQuestion(ctx context.Context, repo, task string) (asked, unread bool, label string) {
	cfg, err := r.cfg(repo)
	if err != nil {
		return false, true, "" // can't tell: hold (fail closed)
	}
	label = cfg.Tasks.QuestionLabel
	if label == "" {
		return false, false, ""
	}
	for _, src := range r.sources(repo, cfg) {
		if src.Owns(task) {
			if _, ok := src.(labelLister); !ok {
				return false, false, label
			}
			break
		}
	}
	refs, unread, label := r.Asked(ctx, repo)
	return refs[task], unread, label
}

// TaskAsked reports whether task (a ref its source owns, e.g. "#12")
// carries repo's question label, and that label, as claim_task reads it
// (asksQuestion): Mergepace doesn't merge a pull request that closes a task
// waiting for an answer (#2152). unread is true when that can't be told
// (the settings, or a source's list that was never read): the caller
// holds (fail closed). A task whose source can't list tasks by label is
// never asked.
func (r *Router) TaskAsked(ctx context.Context, repo, task string) (asked, unread bool, label string) {
	return r.asksQuestion(ctx, repo, task)
}

// Asked is the refs of repo's open tasks carrying its question label, read
// from every task source that can list tasks by label, and that label (""
// when none is set: refs is then empty). A read made within the task cache
// time is reused, unless a webhook (Invalidate) came since. When one
// source's read fails, that source's last list read for the label answers,
// whatever its age, and the other sources' fresh lists count. When that
// source's list was never read, unread is true: the caller can't tell, so
// it holds (fail closed, AGENTS.md). That failure is kept for the task cache time
// like a list, so the next callers hold without reading again. claim_task
// and the dispatcher share this one cache. The answer is shared: don't
// change it.
func (r *Router) Asked(ctx context.Context, repo string) (refs map[string]bool, unread bool, label string) {
	cfg, err := r.cfg(repo)
	if err != nil {
		return nil, true, "" // the settings can't be read: can't tell, hold
	}
	label = cfg.Tasks.QuestionLabel
	if label == "" {
		return nil, false, ""
	}
	var (
		listers []labelLister
		keys    []string // each one's sourceKey, "" when two share it
	)
	for _, src := range r.sources(repo, cfg) {
		if l, ok := src.(labelLister); ok {
			listers = append(listers, l)
			keys = append(keys, sourceKey(src))
		}
	}
	if len(listers) == 0 {
		return nil, false, label
	}
	keys = uniqueKeys(keys)
	key := strings.ToLower(repo)
	now := r.now()
	r.mu.Lock()
	c, cached := r.asked[key]
	cached = cached && c.label == label
	if cached && c.gen == r.gen[key] && now.Sub(c.at) < r.taskTTL() {
		r.mu.Unlock()
		return c.refs, c.unread, label
	}
	gen := r.gen[key]
	r.mu.Unlock()
	set, bySource := map[string]bool{}, map[string]map[string]bool{}
	for i, l := range listers {
		skey := keys[i]
		list, err := l.Labelled(ctx, repo, label)
		if err != nil {
			// Read at most once per task cache time per repository (the
			// failure is kept like a list), so this warns as rarely.
			r.logger().Warn("question label: couldn't read which tasks carry it; its last list answers, or claims wait if it was never read", "repo", repo, "source", skey, "label", label, "err", err)
		}
		var refs map[string]bool
		if err == nil {
			refs = make(map[string]bool, len(list))
			for _, ref := range list {
				refs[ref] = true
			}
		} else if old, ok := c.bySource[skey]; cached && ok && skey != "" {
			// This source's last list answers, and is used until the
			// cache time ends, so a source that can't be read isn't read
			// on every call.
			refs = old
		} else {
			// Never read: the failure itself is kept.
			unread = true
			continue
		}
		if skey != "" {
			bySource[skey] = refs
		}
		for ref := range refs {
			set[ref] = true
		}
	}
	if unread && len(set) == 0 {
		set = nil
	}
	r.mu.Lock()
	// Kept unless invalidated while reading (Invalidate leaves the last
	// list for a failed read to fall back on, and bumps the generation so
	// it isn't used otherwise).
	if r.gen[key] == gen && len(set) <= maxAsked {
		if r.asked == nil {
			r.asked = map[string]askedList{}
		}
		r.asked[key] = askedList{at: now, gen: gen, label: label, refs: set, unread: unread, bySource: bySource}
	}
	r.mu.Unlock()
	return set, unread, label
}

// questionUnread is the answer to a new claim when the tasks carrying the
// question label couldn't be read and never were.
func questionUnread(task string, paths []string, label string) Result {
	t := Task{Ref: task, Paths: paths}
	return Result{Status: Wait,
		Reason: fmt.Sprintf("Couldn't read which tasks have the %q label, so %s can't be checked for an open question. Try again in a minute; if it keeps happening, check Mergepace can read the repository's issues.", label, task),
		Task:   &t}
}

// questionWait is the answer to a claim on a task carrying the question
// label.
func questionWait(task string, paths []string, label string) Result {
	t := Task{Ref: task, Paths: paths}
	return Result{Status: Wait,
		Reason: fmt.Sprintf("%s has the %q label: a question on it isn't answered yet, so it isn't handed out. Pick another task, or stop; it is handed out again once the label is removed.", task, label),
		Task:   &t}
}

// logger is r.Log, or slog.Default() when none is set.
func (r *Router) logger() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.Default()
}

// MaxQuestionLine is the most characters of a question line kept to show.
const MaxQuestionLine = 120

// MaxFullLine is the most characters of a question line kept whole, for its
// options (5 of up to 200 characters each, and the question): a longer line
// keeps none, so it shows as it does without options.
const MaxFullLine = 1500

// askComment is one comment of an issue, as openQuestion reads it.
type askComment struct {
	Login string
	At    time.Time
	URL   string
	Body  string
}

// questionPrefixes start a question line. "Needs a person:" is the planner's
// and reviewer's escalation of a question: it is the newest open question, not
// the answer to the one above it.
var questionPrefixes = []string{"Owner?", "Question:", "Needs a person:"}

// statusPrefixes start a comment that Mergepace's role texts write as a
// status line, not as a reply: it never answers a question (like a newer
// question line, plain prefix matching, no AI). Keep them next to
// questionPrefixes.
var statusPrefixes = []string{"Planner run:", "Builder run:", "Reviewer run:", "Improver run:", "Giving this task back"}

// isStatusComment reports whether body starts with one of statusPrefixes
// (after the markdown marks a comment may begin with).
func isStatusComment(body string) bool {
	body = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(body), "*_> "))
	for _, p := range statusPrefixes {
		if strings.HasPrefix(body, p) {
			return true
		}
	}
	return false
}

// isAnswerFromAsker reports whether body starts with "Answer" (as in
// "Answer: …" or "Answer (planner): …"): the only comment from the account
// that asked that counts as its answer.
func isAnswerFromAsker(body string) bool {
	body = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(body), "*_> "))
	return strings.HasPrefix(strings.ToLower(body), "answer")
}

// questionLine is the first line of body that starts with one of
// questionPrefixes (plain prefix matching, no AI), cut at MaxQuestionLine
// characters; "" when no line does.
func questionLine(body string) string {
	line := fullQuestionLine(body)
	if utf8.RuneCountInString(line) > MaxQuestionLine {
		line = string([]rune(line)[:MaxQuestionLine-1]) + "…"
	}
	return line
}

// fullQuestionLine is questionLine before it is cut: the options of a
// question are read from it whole.
func fullQuestionLine(body string) string {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		line = strings.TrimSpace(strings.TrimLeft(line, "*_> "))
		isQ := false
		for _, p := range questionPrefixes {
			if strings.HasPrefix(line, p) {
				isQ = true
				break
			}
		}
		if !isQ {
			continue
		}
		return line
	}
	return ""
}

// The form of a question's options, written by the planner on the question
// line (launch design, Decisions): "Options: (1) a (2) b … Recommended: (2)".
const (
	minOptions      = 2
	maxOptions      = 5
	maxOptionLength = 200
)

// ParseOptions reads the options of a question line (one starting with
// "Owner?", "Question:" or "Needs a person:") written as
// "Options: (1) <option> (2) <option> … Recommended: (<n>)": 2 to 5
// options in order, each up to 200 characters, numbered 1, 2, … in turn,
// and the recommended one's number (0 when the line names none). Anything
// else, such as no "Options:", one option, more than 5, an option that is
// too long or empty, a marker after "(1)" written twice, or a
// "Recommended:" naming no option, returns no
// options (nil, 0), so the question shows as it does today, never a guessed
// button. The line is outside text: options are kept as plain text only.
func ParseOptions(line string) (options []string, recommended int) {
	line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "*_> "))
	isQ := false
	for _, p := range questionPrefixes {
		if strings.HasPrefix(line, p) {
			isQ = true
			break
		}
	}
	if !isQ {
		return nil, 0
	}
	i := strings.Index(line, "Options:")
	if i < 0 || strings.Contains(line[i+len("Options:"):], "Options:") {
		return nil, 0
	}
	rest := strings.TrimSpace(line[i+len("Options:"):])
	rec := ""
	if j := strings.LastIndex(rest, "Recommended:"); j >= 0 {
		rec = strings.TrimSpace(rest[j+len("Recommended:"):])
		rest = strings.TrimSpace(rest[:j])
	}
	// Split at "(1)", "(2)", … in turn: a "(3)" inside option 1's text
	// before "(2)" is part of it.
	var opts []string
	pos := 0
	for n := 1; ; n++ {
		marker := fmt.Sprintf("(%d)", n)
		if !strings.HasPrefix(rest[pos:], marker) {
			return nil, 0
		}
		start := pos + len(marker)
		next := strings.Index(rest[start:], fmt.Sprintf("(%d)", n+1))
		end := len(rest)
		if next >= 0 {
			end = start + next
		}
		o := stripRecommendTail(strings.TrimSpace(rest[start:end]))
		if o == "" || utf8.RuneCountInString(o) > maxOptionLength {
			return nil, 0
		}
		opts = append(opts, o)
		if next < 0 {
			break
		}
		pos = end
	}
	if len(opts) < minOptions || len(opts) > maxOptions {
		return nil, 0
	}
	// A marker used to split, other than "(1)", written more than once
	// ("(1) like (2) above (2) b") makes the split a guess: no options.
	for n := 2; n <= len(opts); n++ {
		if strings.Count(rest, fmt.Sprintf("(%d)", n)) > 1 {
			return nil, 0
		}
	}
	if rec == "" {
		return opts, 0
	}
	rec = strings.TrimSuffix(strings.TrimSpace(rec), ".")
	var n int
	if _, err := fmt.Sscanf(rec, "(%d)", &n); err != nil || fmt.Sprintf("(%d)", n) != rec || n < 1 || n > len(opts) {
		return nil, 0
	}
	return opts, n
}

// recommendTail matches an option's own note that only repeats the
// recommendation, at its end: "(my recommendation)" or "(recommended)".
var recommendTail = regexp.MustCompile(`(?i)\s*\((?:my recommendation|recommended)\)[\s.]*$`)

// stripRecommendTail drops such a note from option o: the recommendation is
// said once, in "Recommended: (<n>)". Other text in brackets stays; an
// option that is nothing but the note comes back empty.
func stripRecommendTail(o string) string {
	return strings.TrimSpace(recommendTail.ReplaceAllString(o, ""))
}

// QuestionText is the question a question line asks, without the words that
// start it and without its options when ParseOptions reads them (they are
// shown as buttons); "" when nothing is left. It is outside text: shown as
// plain text only.
func QuestionText(line string) string {
	line = fullQuestionLine(line)
	if opts, _ := ParseOptions(line); len(opts) > 0 {
		line, _, _ = strings.Cut(line, "Options:")
	}
	for again := true; again; { // "Question: Owner? Which way?"
		again = false
		for _, p := range questionPrefixes {
			if rest, ok := strings.CutPrefix(line, p); ok {
				line, again = strings.TrimSpace(rest), true
			}
		}
	}
	return strings.TrimSpace(strings.TrimRight(line, "*_ "))
}

// openQuestion finds the newest question line written by an account with
// write access (mayWrite) in comments, oldest first, and whether it is
// settled: a later comment from an account with write access (a reply: any
// that isn't itself a question, since a newer question would be the one
// found, nor a status line (statusPrefixes); from the account that asked,
// only one starting "Answer"), or a pull request that linked the issue merging after it (merged).
// found is false when no such line exists. A comment from an account
// without write access never counts, either way. An error from mayWrite
// stops it.
func openQuestion(comments []askComment, merged []time.Time, mayWrite func(login string) (bool, error)) (q Question, found bool, err error) {
	qi := -1
	for i := len(comments) - 1; i >= 0; i-- {
		c := comments[i]
		if strings.TrimSpace(c.Login) == "" || questionLine(c.Body) == "" {
			continue
		}
		ok, err := mayWrite(c.Login)
		if err != nil {
			return Question{}, false, err
		}
		if ok {
			qi = i
			break
		}
	}
	if qi < 0 {
		return Question{}, false, nil
	}
	c := comments[qi]
	q = Question{At: c.At, Line: questionLine(c.Body), URL: c.URL}
	if full := fullQuestionLine(c.Body); utf8.RuneCountInString(full) <= MaxFullLine {
		q.FullLine = full
	}
	for _, m := range merged {
		if m.After(q.At) {
			q.Settled = true
			return q, true, nil
		}
	}
	for _, r := range comments[qi+1:] {
		if strings.TrimSpace(r.Login) == "" || !r.At.After(q.At) || isStatusComment(r.Body) {
			continue
		}
		// The account that asked answers only with "Answer…": its other
		// comments (a status line, a note) leave the question open.
		if strings.EqualFold(strings.TrimSpace(r.Login), strings.TrimSpace(c.Login)) && !isAnswerFromAsker(r.Body) {
			continue
		}
		ok, err := mayWrite(r.Login)
		if err != nil {
			return Question{}, false, err
		}
		if ok {
			q.Settled = true
			break
		}
	}
	return q, true, nil
}

// LabelRemover is the optional part of a TaskSource that removes a label
// from one of its tasks: the "remove needs-answer" button on a question
// nobody is left to answer (#3365). A refusal comes back as the source gave
// it, so the caller can tell a missing permission from a failure.
type LabelRemover interface {
	RemoveLabel(ctx context.Context, repo, ref, label string) error
}

// ErrNoLabelRemoval is RemoveQuestionLabel's error when no task source of
// repo that owns ref can remove a label.
var ErrNoLabelRemoval = fmt.Errorf("no task source of this repository can remove a label")

// RemoveQuestionLabel removes repo's question label from the task ref, through
// the task source that owns it, and makes the next read of the lists see it.
func (r *Router) RemoveQuestionLabel(ctx context.Context, repo, ref string) error {
	cfg, err := r.cfg(repo)
	if err != nil {
		return err
	}
	label := strings.TrimSpace(cfg.Tasks.QuestionLabel)
	if label == "" {
		return ErrNoLabelRemoval
	}
	for _, src := range r.sources(repo, cfg) {
		if !src.Owns(ref) {
			continue
		}
		rm, ok := src.(LabelRemover)
		if !ok {
			continue
		}
		if err := rm.RemoveLabel(ctx, repo, ref, label); err != nil {
			return err
		}
		r.Invalidate(repo)
		return nil
	}
	return ErrNoLabelRemoval
}
