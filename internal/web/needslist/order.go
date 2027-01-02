package needslist

import (
	"cmp"
	"html/template"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// QuestionsTitle is the heading over what asks the person a question.
const QuestionsTitle = "Questions"

// LaterTitle is the heading over what holds nothing up.
const LaterTitle = "When you have time"

// CanWait says row r goes under LaterTitle: it holds nothing up and isn't
// security.
func CanWait(r ui.Row) bool { return r.Holds == 0 && !r.First }

// before puts what is always first before the rest, then what holds up the
// most.
func before(aFirst, bFirst bool, aHolds, bHolds int) int {
	switch {
	case aFirst && !bFirst:
		return -1
	case bFirst && !aFirst:
		return 1
	}
	return cmp.Compare(bHolds, aHolds)
}

// Order sorts rows as Needs you lists them: security first, then what holds
// up the most tasks and pull requests, then the oldest. A row with no known
// age comes after the ones with one.
func Order(rows []ui.Row) {
	slices.SortStableFunc(rows, func(a, b ui.Row) int {
		if c := before(a.First, b.First, a.Holds, b.Holds); c != 0 {
			return c
		}
		switch {
		case a.Since.IsZero() == b.Since.IsZero():
			return a.Since.Compare(b.Since)
		case a.Since.IsZero():
			return 1
		}
		return -1
	})
}

// OnePerChange is rows with one row for each pull request (Row.Change): the
// first that waits for a person, with what the others say and offer added.
func OnePerChange(rows []ui.Row) []ui.Row {
	quiet := func(r ui.Row) bool { return r.OnIt || r.NoRush }
	out := make([]ui.Row, 0, len(rows))
	at, more := map[string]int{}, map[string]int{}
	for _, r := range rows {
		key := r.Cause
		if r.Change != 0 {
			key = "PR #" + strconv.Itoa(r.Change)
		}
		i, seen := at[key]
		switch {
		case key == "" || !seen:
			if key != "" {
				at[key] = len(out)
			}
			out = append(out, r)
			continue
		case quiet(out[i]) && !quiet(r):
			out[i] = join(r, out[i])
		default:
			out[i] = join(out[i], r)
		}
		if r.Change == 0 {
			more[key]++
		}
	}
	for key, n := range more {
		out[at[key]] = saysMore(out[at[key]], n)
	}
	return out
}

// saysMore adds to r's line how many more rows with its cause it stands for.
func saysMore(r ui.Row, n int) ui.Row {
	note := plural(n, "more waits", "more wait") + " for this"
	if r.LineHTML != "" {
		r.LineHTML += " · " + template.HTML(template.HTMLEscapeString(note))
	} else {
		r.Line = strings.TrimSpace(r.Line + " · " + note)
		r.Line = strings.TrimPrefix(r.Line, "· ")
	}
	return r
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// join is r with what other, about the same pull request, says and offers.
func join(r, other ui.Row) ui.Row {
	r.Holds, r.First = max(r.Holds, other.Holds), r.First || other.First
	if r.Since.IsZero() || !other.Since.IsZero() && other.Since.Before(r.Since) {
		r.Since = other.Since
	}
	r.Details = slices.Clone(r.Details)
	for _, line := range append([]string{other.Line}, other.Details...) {
		if line != "" && line != r.Line && !slices.Contains(r.Details, line) {
			r.Details = append(r.Details, line)
		}
	}
	r.Also = slices.Clone(r.Also)
	for _, a := range append([]*ui.Action{other.Action}, other.Also...) {
		same := func(b *ui.Action) bool {
			return b != nil && (b.Label == a.Label || a.Href != "" && a.Href == b.Href)
		}
		if a != nil && !same(r.Action) && !slices.ContainsFunc(r.Also, same) {
			r.Also = append(r.Also, a)
		}
	}
	if len(r.Answers) == 0 {
		r.Answers = other.Answers
	}
	r.ID = cmp.Or(r.ID, other.ID)
	if r.Fold == nil {
		r.Fold = other.Fold
	}
	if r.Note == nil {
		r.Note = other.Note
	}
	return r
}

// Board is what waits in a repository, to count what an item holds up. It is
// made from what the page already has: nothing is read for it.
type Board struct {
	// Behind is how many tasks wait only for each pull request's files.
	Behind map[int]int
	// Tasks are the tasks that haven't started, as listed, and Waiting how
	// many there are in all.
	Tasks   []route.Queued
	Waiting int
	// Pulls is how many pull requests are open.
	Pulls int
}

var taskRef = regexp.MustCompile(`#\d+`)

// After is how many of the tasks wait for task ref ("#12") to finish.
func (b Board) After(ref string) int {
	n := 0
	for _, t := range b.Tasks {
		if !strings.HasPrefix(t.WaitsFor, "PR ") && t.Ref != ref && slices.Contains(taskRef.FindAllString(t.WaitsFor, -1), ref) {
			n++
		}
	}
	return n
}

// Up is how many tasks and pull requests are held up while refs ("#12",
// "PR #12") are: themselves, and the tasks that wait for them.
func (b Board) Up(refs ...string) int {
	n, seen := 0, map[string]bool{}
	for _, ref := range refs {
		if ref = strings.TrimSpace(ref); ref == "" || seen[ref] {
			continue
		}
		seen[ref] = true
		n++
		if pr, err := strconv.Atoi(strings.TrimPrefix(ref, "PR #")); err == nil {
			n += b.Behind[pr]
		} else {
			n += b.After(ref)
		}
	}
	return n
}

// Now are the items that can't wait: security, and what holds something up.
func (g Group) Now() []Item {
	return g.pick(func(it Item) bool { return it.First || !it.Asks && it.Holds > 0 })
}

// Questions are the questions that hold up nothing first, after Now.
func (g Group) Questions() []Item {
	return g.pick(func(it Item) bool { return it.Asks && !it.First })
}

// QuestionsTitle is the heading over Questions.
func (Group) QuestionsTitle() string { return QuestionsTitle }

// LaterTitle is the heading over Later.
func (Group) LaterTitle() string { return LaterTitle }

// Later are the ones that hold up nothing, for "When you have time".
func (g Group) Later() []Item {
	return g.pick(func(it Item) bool { return !it.Asks && !it.First && it.Holds == 0 })
}

func (g Group) pick(keep func(Item) bool) (out []Item) {
	for _, it := range g.Items {
		if keep(it) {
			out = append(out, it)
		}
	}
	return out
}

// byUrgency puts security first, then what holds up the most; Today's order
// stays otherwise.
func byUrgency(items []Item) {
	slices.SortStableFunc(items, func(a, b Item) int { return before(a.First, b.First, a.Holds, b.Holds) })
}

// first says g has an item that is always first.
func (g Group) first() bool {
	return slices.ContainsFunc(g.Items, func(it Item) bool { return it.First })
}

func (g Group) holds() (n int) {
	for _, it := range g.Items {
		n += it.Holds
	}
	return n
}
