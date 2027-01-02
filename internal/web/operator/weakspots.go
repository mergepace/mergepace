package operator

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/weakspot"
	"github.com/mergepace/mergepace/internal/weakspot/keep"
	"github.com/mergepace/mergepace/internal/web/admin"
	"github.com/mergepace/mergepace/internal/web/pagewait"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/wording"
)

// Weak spots (docs/design/weakspots, "What people see"): GET
// /admin/weak-spots, what Mergepace found wrong with itself and how each
// fix did, and POST /admin/weak-spots/task, which makes a task of one that
// doesn't open its own. It reads saved counts only, and names no workspace
// and no repository.

// PageWeak is the Weak spots page.
const PageWeak = "weak"

// weakPath is the page's address.
const weakPath = "/admin/weak-spots"

const (
	// weakBack is how many days the page looks back for what would have
	// opened a task.
	weakBack = 30

	msgWeakOff     = "This server doesn't look for its own weak spots. To start, list your own workspaces under weak_spots.own in the server's settings file, then restart Mergepace."
	msgWeakOpened  = "Opened. It is a Mergepace task now, and nothing on it says whose work it was seen in."
	msgWeakAlready = "It is a Mergepace task already."
	msgWeakGone    = "Nothing was opened: this wasn't seen in the last 7 days any more."
	msgWeakFail    = "Mergepace couldn't open the issue just now. Press Make it a Mergepace task again in a minute."
)

// Weak is what the server's file says about weak spots, and where their
// tasks go.
type Weak struct {
	Who store.WeakWho
	// Tasks: each opens a task by itself.
	Tasks bool
	// To is where tasks go, nil without MERGEPACE_PROBLEMS_REPO or a way
	// to open issues there.
	To *keep.Tasks
}

// WeakView is the page's lists.
type WeakView struct {
	// Tasks: they open by themselves. Else Would is what would have.
	Tasks                          bool
	NeedsYou, Fixing, Fixed, Would []ui.Row
	// Since says since when it counts.
	Since string
}

func (h *handler) weak(w http.ResponseWriter, r *http.Request) {
	if h.notFound(w, r) {
		return
	}
	ctx, cancel := h.ctx(r)
	defer cancel()
	notice := ""
	if r.URL.Query().Get("done") == "task" {
		notice = msgWeakOpened
	}
	h.showWeak(ctx, w, r, http.StatusOK, notice, "")
}

func (h *handler) showWeak(ctx context.Context, w http.ResponseWriter, r *http.Request, status int, notice, problem string) {
	v := &View{Page: PageWeak, At: weakPath, Notice: notice, Problem: problem,
		Head: ui.PageHead{Title: "Weak spots", Line: "Where Mergepace itself got in the way, and whether each fix helped."}}
	db, weak := h.Store(), h.Weak()
	switch {
	case weak.Who.None():
		v.Empty = msgWeakOff
	case db == nil:
		v.NoDB = true
	default:
		days, watches, err := h.readWeak(ctx, db, weak.Who)
		if err != nil {
			h.Log.Warn("operator page: couldn't read the weak spots", "err", err)
			v.Unread = true
			break
		}
		if v.Weak = h.weakView(weak, days, watches); v.Weak == nil {
			v.Empty = "Nothing is counted yet. Mergepace adds up each day once it is over, so come back tomorrow."
		}
	}
	h.show(w, r, status, v)
}

func (h *handler) readWeak(ctx context.Context, db Store, who store.WeakWho) ([]weakspot.Day, []weakspot.Watch, error) {
	now := h.Now()
	today := weakspot.Today(now)
	days, err := db.WeakDays(ctx, who, today.AddDate(0, 0, -weakBack-weakspot.WindowDays), today, now)
	if err != nil {
		return nil, nil, err
	}
	watches, err := db.WeakSpots(ctx, now.Add(-weakspot.Quiet))
	return days, watches, err
}

// weakView sorts what was found into the page's lists; nil with nothing
// counted and no task.
func (h *handler) weakView(weak Weak, days []weakspot.Day, watches []weakspot.Watch) *WeakView {
	if len(days) == 0 && len(watches) == 0 {
		return nil
	}
	now := h.Now()
	v := &WeakView{Tasks: weak.Tasks && weak.To != nil}
	if len(days) > 0 {
		v.Since = "Counted since " + days[0].Date.UTC().Format("2 January") + ", one day at a time."
	}
	found := weakspot.Decide(days, now)
	of := map[weakspot.Spot]weakspot.Found{}
	for _, f := range found {
		of[f.Spot] = f
	}
	taken := map[weakspot.Spot]bool{}
	for _, w := range watches {
		taken[weakspot.Under(w.Spot)] = true
		row := h.watchRow(w, of, days, now)
		switch w.State {
		case weakspot.Person:
			v.NeedsYou = append(v.NeedsYou, row)
		case weakspot.Open, weakspot.Live:
			v.Fixing = append(v.Fixing, row)
		default:
			v.Fixed = append(v.Fixed, row)
		}
	}
	due := map[weakspot.Spot]bool{}
	for _, f := range weakspot.Due(found) {
		due[f.Spot] = true
	}
	for _, f := range found {
		if taken[weakspot.Under(f.Spot)] || f.Task() && !due[f.Spot] {
			continue
		}
		row := foundRow(f, days, now)
		if f.Task() {
			if v.Tasks {
				row.Pill = &ui.Pill{Text: "Opens a task soon"}
				v.Fixing = append(v.Fixing, row)
			}
			continue // else it is under Would
		}
		if weak.To != nil {
			row.Action = &ui.Action{Label: "Make it a Mergepace task", Post: weakPath + "/task", Target: "#panel",
				Aria: "Make it a Mergepace task: " + row.Title, Fields: []ui.Field{{Name: "kind", Value: string(f.Spot.Kind)}, {Name: "what", Value: f.Spot.What}}}
		}
		v.NeedsYou = append(v.NeedsYou, row)
	}
	if !v.Tasks {
		for _, w := range weakspot.WouldOpen(days, now, weakBack) {
			row := foundRow(w.Found, days, now)
			if !w.Current(now) {
				row.Line = strings.Replace(row.Line, "in the last 7 days", "in the 7 days to "+w.LastDay().Format("2 January"), 1)
			}
			v.Would = append(v.Would, row)
		}
	}
	return v
}

func foundRow(f weakspot.Found, days []weakspot.Day, now time.Time) ui.Row {
	_, line := weakspot.Words(f.Spot)
	seen := fmt.Sprintf("%s in %s in the last 7 days.", wording.Count(f.Tally.Count, "time", "times"), wording.Count(f.Workspaces, "workspace", "workspaces"))
	if f.Lost > 0 {
		seen += " Time lost: " + wording.Duration(f.Lost) + "."
	}
	return ui.Row{Title: weakspot.Title(f.Spot), Line: seen, Details: weakDetails(line, f.Spot, days, now)}
}

func weakDetails(line string, s weakspot.Spot, days []weakspot.Day, now time.Time) []string {
	out := []string{line}
	if t := weakspot.Trend(days, s, now); t != "" {
		out = append(out, "The last 4 weeks, as a share of the times it could have happened: "+t+".")
	}
	return append(out, "Counted as "+string(s.Kind)+": "+s.What+".")
}

func (h *handler) watchRow(w weakspot.Watch, of map[weakspot.Spot]weakspot.Found, days []weakspot.Day, now time.Time) ui.Row {
	_, line := weakspot.Words(w.Spot)
	row := ui.Row{Title: weakspot.Title(w.Spot), Line: watchLine(w), Details: weakDetails(line, w.Spot, days, now)}
	if f, ok := of[w.Spot]; ok {
		row.Details = slices.Insert(row.Details, 1, foundRow(f, nil, now).Line)
	}
	if t := h.tasks(); t != nil {
		row.Action = &ui.Action{Label: fmt.Sprintf("Open #%d", w.Issue), Href: t.URL(w.Issue)}
	}
	if w.State == weakspot.Fixed {
		row.Pill = &ui.Pill{Text: "Fixed", Tone: "ok"}
	}
	return row
}

// watchLine says where a task is.
func watchLine(w weakspot.Watch) string {
	switch w.State {
	case weakspot.Open:
		if w.Tries > 0 {
			return "The first fix didn't help, so it is open again."
		}
		return "It is a task."
	case weakspot.Live:
		_, to := w.CheckedDays()
		return "The fix is live. Mergepace checks on " + to.Format("2 January") + " whether it helped."
	case weakspot.Person:
		if w.Proposal {
			return "It would change a default or loosen a rule, so you decide."
		}
		return "Two fixes didn't help. You decide what is next."
	case weakspot.Fixed:
		return fmt.Sprintf("It happens %d%% less often.", w.Down)
	case weakspot.Little:
		return "Too little use to tell whether the fix helped."
	case weakspot.NotLive:
		return "No newer version ran within 7 days, so Mergepace can't tell whether it helped."
	}
	return "Closed by a person."
}

// makeWeakTask is POST /admin/weak-spots/task: a task for a spot that
// doesn't open its own, in Mergepace's own words.
func (h *handler) makeWeakTask(w http.ResponseWriter, r *http.Request) {
	if h.notFound(w, r) {
		return
	}
	db, weak := h.Store(), h.Weak()
	if db == nil || weak.Who.None() || weak.To == nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	spot := weakspot.Spot{Kind: weakspot.Kind(r.PostFormValue("kind")), What: r.PostFormValue("what")}
	ctx, cancel := context.WithTimeout(r.Context(), pagewait.For(taskWait))
	defer cancel()
	by := h.Login(r)
	if by == "" {
		h.showWeak(ctx, w, r, http.StatusForbidden, "", "Making it a task needs you signed in on this page.")
		return
	}
	days, watches, err := h.readWeak(ctx, db, weak.Who)
	if err != nil {
		h.Log.Warn("operator page: couldn't read the weak spots", "err", err)
		h.showWeak(ctx, w, r, http.StatusServiceUnavailable, "", msgWeakFail)
		return
	}
	if slices.ContainsFunc(watches, func(x weakspot.Watch) bool { return weakspot.Under(x.Spot) == weakspot.Under(spot) }) {
		h.showWeak(ctx, w, r, http.StatusOK, msgWeakAlready, "")
		return
	}
	now := h.Now()
	found := weakspot.Decide(days, now)
	i := slices.IndexFunc(found, func(f weakspot.Found) bool { return f.Spot == spot })
	if i < 0 {
		h.showWeak(ctx, w, r, http.StatusConflict, "", msgWeakGone)
		return
	}
	n, err := keep.Open(ctx, weak.To, found[i], found[i].Versions)
	if err != nil {
		h.Log.Warn("operator page: couldn't open the task of a weak spot", "issue", n, "err", err)
	}
	if n == 0 {
		h.showWeak(ctx, w, r, http.StatusServiceUnavailable, "", msgWeakFail)
		return
	}
	bg := context.WithoutCancel(ctx) // the issue is open: what links to it is saved
	if _, err := db.OpenWeakSpot(bg, keep.Started(found[i], n, days, now)); err != nil {
		h.Log.Warn("operator page: the task of a weak spot was opened but not saved; the next daily look finds it", "issue", n, "err", err)
	}
	if _, err := db.LogOperatorAct(bg, store.OperatorAct{At: now, By: by, What: "Made a weak spot a task", Why: fmt.Sprintf("#%d", n)}); err != nil {
		h.Log.Warn("operator page: a task was opened but its log line wasn't saved", "issue", n, "err", err)
	}
	if h.IsHX(r) {
		h.showWeak(ctx, w, r, http.StatusOK, msgWeakOpened, "")
		return
	}
	admin.GoTo(w, r, false, weakPath+"?done=task")
}
