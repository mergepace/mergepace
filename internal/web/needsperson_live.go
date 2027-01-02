package web

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/panels"
)

// liveAnswer is what an Overview action answers an htmx post with
// (templates/repo.html "liveanswer"): the live cards as the page shows them
// now, the problem (why the action didn't happen) said above them, and the
// agents-seen card, which sits outside the live part, swapped out of band.
type liveAnswer struct {
	liveData
	Problem  string
	SeenCard seenView
}

// liveHX answers an htmx post of one of the Overview's live-card actions
// (accept an agent, "CI is fixed", "Allow") with the live cards only, so the
// page swaps just them (#2983), whatever happened: 200, a problem said above
// the cards. changed says the action changed what the cards show: they are
// read again first (liveFresh), so the row just dealt with is gone. It
// reports false, writing nothing, for any other request (and on a server
// with no live cards): the caller answers as without script, with a redirect.
func (s *Server) liveHX(w http.ResponseWriter, r *http.Request, repo, problem string, changed bool) bool {
	return s.liveHXWith(w, r, repo, problem, changed, nil)
}

// liveHXWith is liveHX with edit, when set, run on the cards for the
// viewer before they are drawn (an action's own answer in them, such as a
// proposal's Saved line).
func (s *Server) liveHXWith(w http.ResponseWriter, r *http.Request, repo, problem string, changed bool, edit func(*liveData)) bool {
	if !isHX(r) || s.Router == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	var res liveResult
	var ok bool
	if changed {
		res, ok = s.liveRefreshed(ctx, r, repo)
	} else {
		res, ok = s.liveWaitFor(ctx, r, repo)
	}
	d := res.d
	switch {
	case !ok:
		d = liveData{Repo: repo, Err: "Couldn't read this repository just now. It will try again in a few seconds."}
	case res.unreadable:
		d = liveData{Repo: repo, Err: "Mergepace can't read " + repo + ". Check the name, and that the GitHub App has access to it."}
	default:
		s.liveForViewer(ctx, r, &d)
		if edit != nil {
			edit(&d)
		}
	}
	a := liveAnswer{liveData: d, Problem: problem, SeenCard: d.Seen}
	a.SeenCard.OOB = true
	// The card stays as it was on the page (templates/repo.html sends seen_open
	// while it is unfolded).
	a.SeenCard.Open = r.PostFormValue("seen_open") == "1"
	if onNeedsPage(r) {
		return needsAnswer(s, w, r, a)
	}
	return s.renderHX(w, r, "repo", "liveanswer", a)
}

// liveApply answers an htmx post of an Overview action that changed what the
// cards show, at once (#4691): change is applied to the cards kept for repo,
// so the answer (and the next /live) already shows it, and the full read
// runs in the background (liveStale), the streams told when it is in. It is
// the one step for every such action; the cards are read first only when
// there are none yet. It reports false, writing nothing, for any other
// request, as liveHX does.
func (s *Server) liveApply(w http.ResponseWriter, r *http.Request, repo string, change func(*liveData)) bool {
	if !isHX(r) || s.Router == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if res, ok := s.liveWaitFor(ctx, r, repo); ok && !res.unreadable {
		s.liveEdit(repo, change)
	}
	if !s.liveStale(repo) {
		s.changes.notify(repo)
	}
	return s.liveHXWith(w, r, repo, "", false, nil)
}

// noCardChange is liveApply's change for a press that saves something the
// rows are drawn from (pressNotes), so the cards themselves stay.
func noCardChange(*liveData) {}

// liveEdit applies change to the cards kept for repo, when there are some.
// change gets a copy of the cards: it must build new slices for what it
// drops, never change one in place, because copies share them.
func (s *Server) liveEdit(repo string, change func(*liveData)) {
	c := &s.live
	c.Mu.Lock()
	defer c.Mu.Unlock()
	if sl := c.M[strings.ToLower(repo)]; sl != nil && sl.Has && !sl.Unreadable {
		d := sl.D
		change(&d)
		sl.D = d
	}
}

// needCount is how many rows Needs you counts from the held tasks and the
// stuck items (see Waiting in computeLive).
func (d liveData) needCount() int { return d.heldItem() + d.stuckNeedsYou() }

// heldItem is 1 when some tasks are held for a person: they are one item
// in Needs you, however many (#4696), not one line each.
func (d liveData) heldItem() int {
	if len(d.Held) > 0 {
		return 1
	}
	return 0
}

// heldFixLine is the line the held tasks need corrected: pathsOrAfter when it
// isn't the same one for all of them.
func heldFixLine(rows []heldRow) string {
	line := ""
	for _, h := range rows {
		l := h.fixLine()
		if line != "" && line != l {
			return pathsOrAfter
		}
		line = l
	}
	return line
}

// HeldTitle is the heading of the held-tasks item.
func (d liveData) HeldTitle() string {
	n := len(heldAllowable(d.Held))
	switch {
	case n == 0:
		return plural(len(d.Held), "task needs its ", "tasks need their ") + heldFixLine(d.Held) + " corrected"
	case n == 1:
		return "1 task waits for you to allow"
	}
	return fmt.Sprintf("%d tasks wait for you to allow", n)
}

// afterChange runs change on the cards and moves Waiting by what it added
// or took off the rows it counts, so the status card's number follows.
func (d *liveData) afterChange(change func(*liveData)) {
	before := d.needCount()
	change(d)
	d.Waiting = max(d.Waiting+d.needCount()-before, 0)
}

// allowedCards is the change an Allow makes to the cards: the tasks refs are no
// longer held, and a pull request waiting for it no longer asks for it.
func allowedCards(refs ...string) func(*liveData) {
	return func(d *liveData) {
		d.afterChange(func(d *liveData) {
			d.Held = slices.DeleteFunc(slices.Clone(d.Held), func(h heldRow) bool { return slices.Contains(refs, h.Ref) })
			d.Queue = goesOn(d.Queue, refs, heldForPerson)
			for _, ref := range refs {
				d.Over.ForYou = clearAllowAsked(d.Over.ForYou, ref)
				d.Over.Pulls = clearAllowAsked(d.Over.Pulls, ref)
			}
		})
	}
}

// goesOn is queue with the tasks refs no longer waiting for what a person just
// did (waited).
func goesOn(queue []route.Queued, refs []string, waited func(route.Queued) bool) []route.Queued {
	out := slices.Clone(queue)
	for i, q := range out {
		if slices.Contains(refs, q.Ref) && waited(q) {
			out[i].WaitsFor = ""
		}
	}
	return out
}

// clearAllowAsked returns pulls with the Allow for task ref taken off.
func clearAllowAsked(pulls []overviewPull, ref string) []overviewPull {
	out := slices.Clone(pulls)
	for i := range out {
		if out[i].AllowTask == ref {
			out[i].AllowTask = ""
		}
	}
	return out
}

// liveRefreshed is liveWaitFor after a change: a read in flight (which may
// have started before the change) is waited for, then the cards are read
// again and waited for, so the answer shows the change. The read is made
// for the viewer of r (liveWaitFor).
func (s *Server) liveRefreshed(ctx context.Context, r *http.Request, repo string) (liveResult, bool) {
	c, key := &s.live, strings.ToLower(repo)
	c.Mu.Lock()
	var inflight chan struct{}
	if sl := c.M[key]; sl != nil {
		inflight = sl.Loading
	}
	c.Mu.Unlock()
	if inflight != nil {
		select {
		case <-inflight:
		case <-ctx.Done():
		}
	}
	c.Mu.Lock()
	if sl := c.M[key]; sl != nil && sl.Loading == nil {
		sl.At = time.Time{} // older than liveMaxAge: the next ask waits for a new read
	}
	c.Mu.Unlock()
	return s.liveWaitFor(ctx, r, repo)
}

// liveFail refuses an Overview action: as text with its status without
// script, and above the live cards for an htmx post (liveHX).
func (s *Server) liveFail(w http.ResponseWriter, r *http.Request, repo, msg string, code int) {
	if id := knowledgePress(r); id != "" { // pressed in a panel: it says so there
		answerKnowledge(s, w, r, repo, id, code, panels.Result{Problem: msg, Posted: r.PostForm})
		return
	}
	if s.liveHX(w, r, repo, msg, false) {
		return
	}
	http.Error(w, msg, code)
}

// A budget set to "only tell me" never holds work (usage design, "When it's
// reached"), so a person has to be told it is full: one line for each such
// budget that is full now. A budget is full for one window, so the line is
// there once for the window and is gone when the window resets or someone
// raises the budget; it never repeats inside it.
const (
	reachedOwn    = "The %s usage budget is reached. Work goes on, because the budget only tells you. To hold new starts when it is reached, change it on Agents › How much."
	reachedShared = "A shared usage budget (set above this repository) is reached. Work goes on, because it only tells you. Ask whoever sets it to change it if you want new starts held."
)

// reachedRow is one budget that only tells people and is full now, or the
// day's agent starts used up.
type reachedRow struct {
	// Text is the line (with no amounts for a usage budget); Link leads to
	// the page that fixes it.
	Text, Link string
}

// budgetReachedRows are repo's day's agent starts when they are used up
// (startsUsedUp), then its "only tell me" budgets that are full now. It
// reads the budgets' states fresh from the database, and only when some
// budget is set to only tell; none when none is, when usage limits are off,
// or when they can't be read (the next call asks again).
func (s *Server) budgetReachedRows(ctx context.Context, repo string) []reachedRow {
	var out []reachedRow
	if used, limit, ok := s.startsUsedUp(ctx, repo); ok {
		// No agent starts until the oldest start is a day old: the one
		// fix is on Agents › How much (#3700, #4045).
		out = append(out, reachedRow{Text: startsUsedUpText(used, limit), Link: repoPath(repo) + "/agents?open=atonce"})
	}
	rd, ok := s.Usage.(budgetReader)
	if !ok {
		return out
	}
	chain, err := s.DispatchUsageChain(ctx, repo)
	if err != nil || chain.Off {
		return out
	}
	_, notify, _ := dispatch.SplitNotify(chain.Budgets, chain.Budgets)
	if len(notify) == 0 {
		return out
	}
	states, err := rd.BudgetStates(ctx, store.ReserveChain{Repo: repo, Budgets: notify, Now: s.Now()})
	if err != nil || len(states) != len(notify) {
		return out
	}
	for _, st := range dispatch.ReachedStates(states) {
		text := reachedShared
		if st.Visible { // the repository's own budget, as the store sets it
			text = fmt.Sprintf(reachedOwn, st.Name)
		}
		out = append(out, reachedRow{Text: text, Link: repoPath(repo) + "/agents"})
	}
	return out
}
