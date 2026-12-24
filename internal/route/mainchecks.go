package route

import (
	"context"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

const (
	// mainChecksBackstop is how long main's check runs and commit statuses
	// are trusted without an event or a new head: only a backstop, in case
	// a webhook was missed (AGENTS.md, "Events first, not timers").
	mainChecksBackstop = 10 * time.Minute
	// maxMainChecksKept caps the repositories whose main checks a Router
	// keeps; the oldest read goes first.
	maxMainChecksKept = 500
)

// mainChecksRead is one repository's default-branch check runs and commit
// statuses as last read, for the head commit they were read at.
type mainChecksRead struct {
	branch string
	head   string // newest workflow run's commit; "" when no run is listed
	checks []codehost.Run
	at     time.Time
}

// mainChecks returns main's check runs and commit statuses, from the last
// read while main's head is the same, no event about main arrived and the
// backstop hasn't passed; otherwise it reads them (cr.BranchChecks) and
// keeps the answer. head is main's head as the workflow runs show it. A
// failed read is an error and keeps nothing.
func (r *Router) mainChecks(ctx context.Context, cr checkReader, owner, name, branch, head string, noActions bool) ([]codehost.Run, error) {
	key := strings.ToLower(owner + "/" + name)
	now := r.now()
	r.mu.Lock()
	kept, ok := r.mainChecksKept[key]
	drops := r.mainChecksDrops
	r.mu.Unlock()
	if ok && kept.branch == branch && kept.head == head && now.Sub(kept.at) < mainChecksBackstop && now.Sub(kept.at) >= 0 {
		return kept.checks, nil
	}
	checks, err := cr.CIChecks(ctx, owner, name, branch, ownCheck, noActions)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	last, dropped := r.mainChecksDropped[key]
	if !dropped {
		last = r.mainChecksFloor
	}
	if last > drops {
		return checks, nil // an event about this repository arrived during the read: don't keep it
	}
	// The drop stays recorded: an older read of this repository still in
	// flight must not be kept after a newer one. Later reads start with
	// drops >= it, so they pass.
	if r.mainChecksKept == nil {
		r.mainChecksKept = map[string]mainChecksRead{}
	}
	if _, have := r.mainChecksKept[key]; !have && len(r.mainChecksKept) >= maxMainChecksKept {
		var oldest string
		for k, v := range r.mainChecksKept {
			if oldest == "" || v.at.Before(r.mainChecksKept[oldest].at) {
				oldest = k
			}
		}
		delete(r.mainChecksKept, oldest)
	}
	r.mainChecksKept[key] = mainChecksRead{branch: branch, head: head, checks: checks, at: now}
	return checks, nil
}

// forgetMainChecks drops repo's kept main checks, so the next look reads
// them again: an event about main arrived (NoteMainRun) or the cached view
// was dropped (Invalidate).
func (r *Router) forgetMainChecks(repo string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.forgetMainChecksLocked(repo)
}

func (r *Router) forgetMainChecksLocked(repo string) {
	key := strings.ToLower(repo)
	delete(r.mainChecksKept, key)
	r.mainChecksDrops++
	if r.mainChecksDropped == nil {
		r.mainChecksDropped = map[string]uint64{}
	}
	if _, have := r.mainChecksDropped[key]; !have && len(r.mainChecksDropped) >= maxMainChecksKept {
		// Forget the oldest drop, but remember it in the floor, so a read of
		// that repository started before it still isn't kept.
		var oldest string
		for k, v := range r.mainChecksDropped {
			if oldest == "" || v < r.mainChecksDropped[oldest] {
				oldest = k
			}
		}
		if g := r.mainChecksDropped[oldest]; g > r.mainChecksFloor {
			r.mainChecksFloor = g
		}
		delete(r.mainChecksDropped, oldest)
	}
	r.mainChecksDropped[key] = r.mainChecksDrops
}

// newestHead is the commit of the newest run in runs ("" when none).
func newestHead(runs []codehost.Run) string {
	var head string
	var at time.Time
	for _, run := range runs {
		if run.SHA != "" && (head == "" || run.Created.After(at)) {
			head, at = run.SHA, run.Created
		}
	}
	return head
}
