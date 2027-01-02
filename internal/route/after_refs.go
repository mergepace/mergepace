package route

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
)

// After: across trackers. A task of any source can wait for a task of any
// other: "After: #12, ENG-4". GitHub issue refs ("#12") are read as ever
// (ParseAfter); a ref of another form needs the colon, so "After UTF-8
// decoding" in a sentence never makes a task wait. The source that Owns a
// ref says whether it is done (RefStater).

// ParseAfterRefs is ParseAfter that also reads the refs of other trackers
// ("After: #12, ENG-4"). A line counts when its text starts with a ref; a
// ref that isn't a GitHub issue's counts only on a line with the colon.
// At most MaxAfter refs.
func ParseAfterRefs(body string) []string { return taskhelp.ParseAfterRefs(body) }

// tooManyAfterRefs says the text's After lines hold more than MaxAfter distinct
// refs, which ParseAfterRefs would cut: such a task is not handed out.
func tooManyAfterRefs(body string) bool { return taskhelp.TooManyAfterRefs(body) }

// PathsLines is how many Paths lines the text has. With more than one only
// the last counts, which the task's card and page say.
func PathsLines(body string) int { return taskhelp.PathsLines(body) }

// SetAfter reads the After: lines of text, the task's whole text from its
// source, into t. A source calls it for every task it makes.
func (t *Task) SetAfter(text string) {
	t.after = ParseAfterRefs(text)
	t.afterMany = tooManyAfterRefs(text)
	t.forPerson = ParseForPerson(text)
}

// SetBlockedBy adds the refs of the platform's own "blocked by" links to
// what t waits for, beside its After: lines. A source calls it after SetAfter
// with links its list already carries (no read for each task). A ref the After
// lines name too stays an After ref. More than MaxAfter refs in all hold the
// task, as After lines do. Never call it with refs read from a call made for
// the task alone.
func (t *Task) SetBlockedBy(refs []string) {
	for _, ref := range refs {
		ref = strings.TrimSpace(ref)
		if ref == "" || len(ref) > maxLinkRef || strings.ContainsAny(ref, " \t\r\n,") ||
			slices.ContainsFunc(t.after, func(a string) bool { return strings.EqualFold(a, ref) }) {
			continue
		}
		if len(t.after) >= MaxAfter {
			t.afterMany = true
			return
		}
		t.after = append(t.after, ref)
		t.blocked = append(t.blocked, ref)
	}
}

// maxLinkRef is the longest ref read from a "blocked by" link.
const maxLinkRef = 200

// BlockedByRefs is the refs t waits for only because of the platform's
// "blocked by" links.
func (t Task) BlockedByRefs() []string { return slices.Clone(t.blocked) }

// linkNote says a wait comes from the platform's link, not an After: line.
const linkNote = " (blocked-by link)"

// AfterRefs is the refs t's text says it waits for ("#12", "ENG-4").
func (t Task) AfterRefs() []string { return slices.Clone(t.after) }

// Why a wait on a ref outside GitHub's issue numbers can't end yet.
const (
	extNoSource = " (no connected tracker has it)"
	extCantRead = " (can't read it)"
	// extNotIn, the tool's name and extCheck follow a ref its task tool
	// doesn't have.
	extNotIn = " (isn't in "
	extCheck = ": check the number)"
)

// NotInTool is the refs a wait text says their task tool doesn't have, each
// as "TES-999 isn't in Linear".
func NotInTool(w string) []string {
	var out []string
	for _, part := range strings.Split(w, ", ") {
		if said, ok := strings.CutSuffix(strings.TrimSuffix(part, linkNote), extCheck); ok {
			out = append(out, strings.Replace(said, extNotIn, " isn't in ", 1))
		}
	}
	return out
}

// missingFirst names h's task and the refs it waits for that don't exist
// ("TES-5 (After TES-999 isn't in Linear)"); "" when it waits for none.
func (h hold) missingFirst(ref string) string {
	switch {
	case h.class != heldAfter:
		return ""
	case len(h.missing) > 0:
		return afterMissingFirst(ref, h.missing)
	case len(h.notInTool) > 0:
		return ref + " (After: " + strings.Join(h.notInTool, ", ") + ")"
	}
	return ""
}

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
		if c := cycleOf(strings.ToLower(t.Ref), deps, ready); len(c) > 0 {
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
			state, tool := w.state(ref)
			switch state {
			case refClosed:
				continue
			case refMissing:
				if note = missingNote; tool != "" {
					note = extNotIn + tool + extCheck
				}
			case refUnreadable:
				note = extCantRead
			case refNoSource:
				note = extNoSource
			}
		}
		if slices.ContainsFunc(t.blocked, func(b string) bool { return strings.EqualFold(b, ref) }) {
			note += linkNote
		}
		refs = append(refs, ref)
		texts = append(texts, ref+note)
	}
	return strings.Join(texts, ", "), refs
}

// refNoSource: no connected tracker holds the ref. It counts as waiting.
const refNoSource refState = refMissing + 1

// state is ref's, and the name of the task tool that said so ("" for the git
// host's).
func (w *refWaiter) state(ref string) (refState, string) {
	if n := issueNumber(ref); n > 0 {
		return w.look.state(n), ""
	}
	return w.extState(ref)
}

// extState asks the sources that Own ref whether it is done, and keeps a
// closed or open answer for as long as a GitHub issue's.
func (w *refWaiter) extState(ref string) (refState, string) {
	r := w.r
	key := stateKey{repo: "ext\x00" + strings.ToLower(w.repo) + "\x00" + ref}
	now := r.now()
	r.mu.Lock()
	if r.states != nil {
		if s, ok := r.states.Get(key); ok && now.Sub(s.at) < r.stateTTL(s.state) {
			r.mu.Unlock()
			return s.state, s.tool
		}
	}
	gen := r.gen[strings.ToLower(w.repo)]
	r.mu.Unlock()
	answer, asked, tool := refNoSource, false, ""
	for _, s := range r.TaskSources {
		rs, ok := s.(RefStater)
		if !ok || !s.Owns(ref) {
			continue
		}
		if w.budget <= 0 {
			return refUnreadable, ""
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
		case st == RefClosed, st == RefCanceled, st == RefClosedUnsaid:
			answer, asked = refClosed, true
		case st == RefOpen:
			answer, asked = refOpen, true
		default:
			answer, asked = refUnreadable, true
		}
		tool = ""
		if t, ok := s.(titled); ok {
			tool = t.Title()
		}
		if asked && answer != refUnreadable {
			break
		}
	}
	if !asked {
		return refNoSource, "" // nothing was read; asked again at no cost
	}
	r.mu.Lock()
	if r.gen[strings.ToLower(w.repo)] == gen {
		r.remember(key.repo, 0, stateAt{at: now, state: answer, tool: tool})
	}
	r.mu.Unlock()
	return answer, tool
}
