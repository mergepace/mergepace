package route

import (
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/events"
)

// While a pull request has a "Request changes" review on its current head,
// it also holds the files of the task it closes (the Paths line of its
// "Closes #N" issue), so new work can't take the files the fix will need
// (#3523). The hold ends with a new head or an approval on the head; from
// then on the pull request holds only its changed files.
//
// Only facts Mergepace already has are used: the review events it recorded
// (a verdict and a commit, never review text), the open pull requests' list
// and the last task list read. Nothing is read from the git host.

// fixHolds are the extra holds of the open pull requests that have changes
// requested on their head: one InFlight per such pull request, with the
// task's Paths. A pull request whose task isn't in the cached task list
// holds nothing extra.
func (r *Router) fixHolds(snap *snapshot) []InFlight {
	if r.Events == nil || snap.repo == "" || len(snap.inFlight) == 0 {
		return nil
	}
	heads := map[int]string{}
	for _, p := range snap.open {
		heads[p.Number] = p.HeadSHA
	}
	asked := changesAsked(r.Events.KeptLonger(snap.repo), heads)
	if len(asked) == 0 {
		return nil
	}
	r.mu.Lock()
	cached := r.tasks[strings.ToLower(snap.repo)].tasks
	r.mu.Unlock()
	var out []InFlight
	for _, f := range snap.inFlight {
		if f.PR == 0 || f.doneBy != 0 || !asked[f.PR] {
			continue
		}
		var paths []string
		for _, n := range f.closes {
			for _, t := range cached {
				if t.Number == n || t.Ref == "#"+strconv.Itoa(n) {
					paths = append(paths, t.Paths...)
				}
			}
		}
		if len(paths) == 0 {
			continue
		}
		out = append(out, InFlight{Source: f.Source, Paths: paths, PR: f.PR, Branch: f.Branch, fork: f.fork,
			author: f.author, listed: f.listed, opened: f.opened})
	}
	return out
}

// changesAsked says which of the pull requests in heads (number → head
// commit) have a review asking for changes on that head that no approval on
// the same head came after. A review or approval on another commit doesn't
// count, so a new head ends the hold.
func changesAsked(evs []events.Event, heads map[int]string) map[int]bool {
	asked := map[int]events.Event{}
	approved := map[int]events.Event{}
	later := func(m map[int]events.Event, e events.Event) {
		if old, ok := m[e.PR]; !ok || !e.At.Before(old.At) {
			m[e.PR] = e
		}
	}
	for _, e := range evs {
		head := heads[e.PR]
		if head == "" {
			continue
		}
		switch e.Kind {
		case events.Approved:
			if headMatches(e.Detail, head) {
				later(approved, e)
			}
		case events.Review:
			verdict, commit, _ := strings.Cut(e.Detail, " ")
			if !headMatches(commit, head) {
				continue
			}
			switch verdict {
			case "changes_asked":
				later(asked, e)
			case "approved":
				later(approved, e)
			}
		}
	}
	out := map[int]bool{}
	for pr, e := range asked {
		if a, ok := approved[pr]; ok && !a.At.Before(e.At) {
			continue
		}
		out[pr] = true
	}
	return out
}
