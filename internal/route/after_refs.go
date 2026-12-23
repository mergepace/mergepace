package route

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// After: across trackers. A task of any source can wait for a task of any
// other: "After: #12, ENG-4". GitHub issue refs ("#12") are read as ever
// (ParseAfter); a ref of another form needs the colon, so "After UTF-8
// decoding" in a sentence never makes a task wait. The source that Owns a
// ref says whether it is done (RefStater).

// extRefShape is the form of a tracker ref on an After: line, before any
// source is asked: "ENG-12", "CU-86abc12" or "group/project#12".
var extRefShape = regexp.MustCompile(`^(?:[A-Za-z0-9_.-]+/)*(?:[A-Z][A-Z0-9_]*-[0-9A-Za-z]*[0-9][0-9A-Za-z]*|[A-Za-z][A-Za-z0-9_.-]*#[0-9]+)$`)

// maxExtRef is the longest ref read from an After: line.
const maxExtRef = 200

func isExtRef(w string) bool { return len(w) <= maxExtRef && extRefShape.MatchString(w) }

// ParseAfterRefs is ParseAfter that also reads the refs of other trackers
// ("After: #12, ENG-4"). A line counts when its text starts with a ref; a
// ref that isn't a GitHub issue's counts only on a line with the colon.
// At most MaxAfter refs.
func ParseAfterRefs(body string) []string {
	out := parseAfterRefsAll(body)
	if len(out) > MaxAfter {
		out = out[:MaxAfter]
	}
	return out
}

// tooManyAfterRefs says the text's After lines hold more than MaxAfter distinct
// refs, which ParseAfterRefs would cut: such a task is not handed out.
func tooManyAfterRefs(body string) bool { return len(parseAfterRefsAll(body)) > MaxAfter }

func parseAfterRefsAll(body string) []string {
	var out []string
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		m := afterLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		colon := strings.Contains(strings.TrimSuffix(line, m[1]), ":")
		words := strings.FieldsFunc(outsideNotes(m[1]), func(c rune) bool { return c == ',' || c == ' ' || c == '\t' })
		if len(words) == 0 {
			continue
		}
		if first := afterWord(words[0]); !taskRef.MatchString(first) && !(colon && isExtRef(first)) {
			continue
		}
		for _, w := range words {
			w = afterWord(w)
			if (!taskRef.MatchString(w) && !(colon && isExtRef(w))) || seen[w] {
				continue
			}
			seen[w] = true
			out = append(out, w)
		}
	}
	return out
}

// SetAfter reads the After: lines of text, the task's whole text from its
// source, into t. A source calls it for every task it makes.
func (t *Task) SetAfter(text string) {
	t.after = ParseAfterRefs(text)
	t.afterMany = tooManyAfterRefs(text)
}

// AfterRefs is the refs t's text says it waits for ("#12", "ENG-4").
func (t Task) AfterRefs() []string { return slices.Clone(t.after) }

// Why a wait on a ref outside GitHub's issue numbers can't end yet.
const (
	extNoSource = " (no connected tracker has it)"
	extCantRead = " (can't read it)"
)

// maxExtReads caps the reads one decision makes of other trackers.
const maxExtReads = 20

// needsRefWait says whether markAfterRefs decides t's wait: it names a ref
// of another tracker, or it isn't a GitHub issue (orderWaitsDetail only
// knows those).
func needsRefWait(t Task) bool {
	if t.afterMany {
		return false
	}
	for _, ref := range t.after {
		if t.Number <= 0 || issueNumber(ref) == 0 {
			return true
		}
	}
	return false
}

// markAfterRefs returns tasks with the wait of each task that names a ref
// beyond GitHub issue numbers, or isn't a GitHub issue, set (afterWait).
// The tasks given are not changed. A task that waits for nothing costs no
// read. It may read other trackers, so callers hold no lock.
func (r *Router) markAfterRefs(ctx context.Context, repo string, snap *snapshot, tasks []Task) []Task {
	var todo []int
	for i, t := range tasks {
		if needsRefWait(t) {
			todo = append(todo, i)
		}
	}
	if len(todo) == 0 {
		return tasks
	}
	out := slices.Clone(tasks)
	ready := map[string]bool{}
	deps := map[string][]string{}
	names := map[string]string{} // lower case ref -> as written
	for _, t := range tasks {
		ready[strings.ToLower(t.Ref)] = true
		names[strings.ToLower(t.Ref)] = t.Ref
		for _, ref := range t.after {
			if !strings.EqualFold(ref, t.Ref) {
				deps[strings.ToLower(t.Ref)] = append(deps[strings.ToLower(t.Ref)], strings.ToLower(ref))
			}
		}
	}
	taken := map[string]bool{} // claimed, or closed by an open pull request
	for _, f := range snap.inFlight {
		if f.PR != 0 {
			taken["#"+strconv.Itoa(f.PR)] = true
		} else if f.holds != "" {
			taken[strings.ToLower(f.holds)] = true
		}
	}
	w := &refWaiter{r: r, ctx: ctx, repo: repo, ready: ready, taken: taken,
		look: &stateLookup{r: r, ctx: ctx, repo: repo, budget: maxStateReads}, budget: maxExtReads}
	for _, i := range todo {
		t := &out[i]
		if c := refCycle(strings.ToLower(t.Ref), deps, ready); len(c) > 0 {
			for j, ref := range c {
				c[j] = names[ref]
			}
			t.afterWait, t.afterBlockers = "each other: "+strings.Join(c, ", "), c
			continue
		}
		t.afterWait, t.afterBlockers = w.wait(*t)
	}
	return out
}

// refWaiter decides waits for one decision, with its read budgets.
type refWaiter struct {
	r      *Router
	ctx    context.Context
	repo   string
	ready  map[string]bool
	taken  map[string]bool
	look   *stateLookup
	budget int
}

// wait is the text of what t waits for ("ENG-4, #12 (can't read it)") and
// the refs in it, or "" when nothing is open.
func (w *refWaiter) wait(t Task) (string, []string) {
	var texts, refs []string
	for _, ref := range t.after {
		if strings.EqualFold(ref, t.Ref) { // a task never waits for itself
			continue
		}
		low := strings.ToLower(ref)
		note := ""
		if !w.ready[low] && !w.taken[low] {
			switch w.state(ref) {
			case refClosed:
				continue
			case refMissing:
				note = missingNote
			case refUnreadable:
				note = extCantRead
			case refNoSource:
				note = extNoSource
			}
		}
		refs = append(refs, ref)
		texts = append(texts, ref+note)
	}
	return strings.Join(texts, ", "), refs
}

// refNoSource: no connected tracker holds the ref. It counts as waiting.
const refNoSource refState = refMissing + 1

func (w *refWaiter) state(ref string) refState {
	if n := issueNumber(ref); n > 0 {
		return w.look.state(n)
	}
	return w.extState(ref)
}

// extState asks the sources that Own ref whether it is done, and keeps a
// closed or open answer for as long as a GitHub issue's.
func (w *refWaiter) extState(ref string) refState {
	r := w.r
	key := stateKey{repo: "ext\x00" + strings.ToLower(w.repo) + "\x00" + ref}
	now := r.now()
	r.mu.Lock()
	if r.states != nil {
		if s, ok := r.states.Get(key); ok && now.Sub(s.at) < r.stateTTL(s.state) {
			r.mu.Unlock()
			return s.state
		}
	}
	gen := r.gen[strings.ToLower(w.repo)]
	r.mu.Unlock()
	answer, asked := refNoSource, false
	for _, s := range r.TaskSources {
		rs, ok := s.(RefStater)
		if !ok || !s.Owns(ref) {
			continue
		}
		if w.budget <= 0 {
			return refUnreadable
		}
		w.budget--
		st, err := rs.RefState(w.ctx, w.repo, ref)
		switch {
		case errors.Is(err, ErrRefNotHere):
			continue
		case errors.Is(err, ErrRefMissing):
			answer, asked = refMissing, true
		case err != nil:
			answer, asked = refUnreadable, true
		case strings.EqualFold(st, "closed"):
			answer, asked = refClosed, true
		case strings.EqualFold(st, "open"):
			answer, asked = refOpen, true
		default:
			answer, asked = refUnreadable, true
		}
		if asked && answer != refUnreadable {
			break
		}
	}
	if !asked {
		return refNoSource // nothing was read; asked again at no cost
	}
	r.mu.Lock()
	if r.gen[strings.ToLower(w.repo)] == gen {
		r.remember(key.repo, 0, stateAt{at: now, state: answer})
	}
	r.mu.Unlock()
	return answer
}

// refCycle is the refs (lower case) that wait for each other with ref, in
// order, or nil when ref is in no cycle. Only ready tasks are followed.
func refCycle(ref string, deps map[string][]string, ready map[string]bool) []string {
	reach := func(from string) map[string]bool {
		seen := map[string]bool{}
		stack := []string{from}
		for len(stack) > 0 {
			m := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			for _, p := range deps[m] {
				if ready[p] && !seen[p] {
					seen[p] = true
					stack = append(stack, p)
				}
			}
		}
		return seen
	}
	if !reach(ref)[ref] {
		return nil
	}
	var c []string
	for m := range reach(ref) {
		if reach(m)[ref] {
			c = append(c, m)
		}
	}
	sort.Strings(c)
	return c
}
