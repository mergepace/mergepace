package web

// The Work tab (#191; docs/design/app/README.md, "Screens" › Work; mockup
// docs/design/lean/README.md): /r/{owner}/{name}/tasks. Where tasks come from
// and their order are buttons on one line (workSources), over a board with
// the columns Up next → Working → Tests and review → Merging → Merged today.
// Each card is one task or pull request: its title, one
// plain note (why it waits, who works on it, how long) and its state on the
// card's top edge; it opens the task page. A card's menu holds what a
// person may do to it, through the handlers that already do it: Edit, Move
// up and Remove go to Mergepace's list's own forms (tasklist.go), Allow to
// allowTask and Hand out again to handOutAgain, with the same checks.
//
// The board is drawn from the cards Today keeps (todaySnap, the first byte
// from saved data; nothing on the request path reads the git host) and
// Mergepace's list from the database. With no cards yet it says
// "Reading…" and asks again. The board part refreshes on the repository's
// own events (/changes), with a slow backstop.

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/todayline"
	"github.com/mergepace/mergepace/internal/web/mergeline"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Words of the page.
const (
	workTitle = "Work"
	workLine  = "What is being done, and where do tasks come from?"
	// workBack is the form field value that sends an action pressed on the
	// board back to the board (workBackTo).
	workBack = "work"
)

// workUpNextShown and workMergedShown are the cards Up next and Merged
// today show before "N more" and "See this week".
const (
	workUpNextShown = 5
	workMergedShown = 5
)

// The filters: All, Needs you (cards that need a person), Mine (tasks the
// viewer last changed, pull requests they opened).
const (
	workShowNeeds = "needs"
	workShowMine  = "mine"
)

// workColumns are a task's steps, in order, with what each one is: the step
// track of its page and panel.
var workColumns = [...]struct{ Name, Help string }{
	{"Up next", "Ready for the next free agent, most important first."},
	{"Working", "An agent is writing the change."},
	{"Pull request", "Opened on GitHub, waiting for tests."},
	{"Review", "A reviewer reads it; changes may be asked."},
	{"Merging", "Merges once tests pass on main."},
	{"Merged today", "Done. Each one is on main."},
}

// boardColumns are the board's columns, and boardColumn the one each step is
// in: what waits for tests or a review is one column.
var (
	boardColumns = [...]string{"Up next", "Working", "Tests and review", "Merging", "Merged today"}
	boardColumn  = [len(workColumns)]int{colPull: 2, colReview: 2, colWorking: 1, colMerging: 3, colMerged: 4}
)

// Step indexes.
const (
	colUpNext = iota
	colWorking
	colPull
	colReview
	colMerging
	colMerged
)

// workBoard is the board as the template draws it.
type workBoard struct {
	Repo string
	// Show is the filter in force ("" for All), All that Up next shows all
	// its cards.
	Show    string
	All     bool
	Filters []workFilter
	Columns []ui.Column
	// Loading: there are no cards yet; the board says "Reading…" and asks
	// again in a few seconds.
	Loading bool
	// Updated is "Updated 3 minutes ago", over saved cards.
	Updated string
	// Err says the repository couldn't be read just now (the cards may be
	// partly empty).
	Err string
	// Empty is said in place of the columns when the filter leaves no card.
	Empty *uiEmpty
	// MergeLine is the merge line's rows over the board (#1171): the
	// running trains, then what merges next and why; none when nothing is
	// ready and no train runs.
	MergeLine []uiRow
	// NoAgent is said over the board while no agent can start and none works.
	NoAgent *ui.Notice
}

// workFilter is one of All / Needs you / Mine.
type workFilter struct {
	Label, Href string
	On          bool
}

// Part is the address of the board part with the board's filter.
func (b *workBoard) Part() string { return repoPath(b.Repo) + "/tasks/board" + b.query("") }

// query is the board's filter as an address query, with frag after it.
func (b *workBoard) query(frag string) string {
	v := url.Values{}
	if b.Show != "" {
		v.Set("show", b.Show)
	}
	if b.All {
		v.Set("all", "1")
	}
	q := v.Encode()
	if q != "" {
		q = "?" + q
	}
	return q + frag
}

// workIn is what a board is built from.
type workIn struct {
	d liveData
	// label is the repository's task label, for a board with nothing on it.
	label string
	// own is Mergepace's list's open tasks; canWrite that the viewer may
	// change them (Edit, Move up, Remove).
	own      []ownTaskRow
	ownAll   bool // own is every open task of the list (none past the page's cap, and it was read)
	canWrite bool
	// merged are the repository's recent events (newest first): the
	// pull_request merges since the start of today make Merged today,
	// with the cards' own (liveData.Merges).
	merged []events.Event
	// zone is the viewer's time zone, which their day starts in; nil is UTC.
	zone *time.Location
	// readAt is when the cards were read: a task of the list changed
	// after it isn't in the cards yet, so it shows in Up next.
	readAt time.Time
	// turn is the order agents get tasks in here.
	turn route.Turn
	// line is the merge line, built from saved facts (mergeLineFor).
	line mergeline.View
	// nobody is said while no agent can start and none works.
	nobody *ui.Notice
	login  string
	show   string
	all    bool
	now    time.Time
}

// workCard is a card, with whether it is the viewer's (Mine).
type workCard struct {
	ui.TaskCard
	mine bool
}

// workStuck are the tasks (by ref) and pull requests (by number) Today's
// Needs you lists as stuck, so the board shows them red and its Needs you
// filter keeps them. What Mergepace is dealing with itself isn't among them,
// nor what only the pause holds: that is one thing to do, on Today.
func workStuck(lines []stuckLine) (tasks map[string]bool, pulls map[int]bool) {
	tasks, pulls = map[string]bool{}, map[int]bool{}
	for _, l := range lines {
		if l.OnIt || l.NoRush() || l.Kind == stuck.PausedWork {
			continue
		}
		if l.SetAside != "" {
			tasks[l.SetAside] = true
		}
		for _, ref := range append([]string{l.Ref}, l.Refs...) {
			ref = strings.TrimSpace(ref)
			if n, err := strconv.Atoi(strings.TrimPrefix(ref, "PR #")); err == nil && n > 0 {
				pulls[n] = true
			} else if ref != "" {
				tasks[ref] = true
			}
		}
	}
	return tasks, pulls
}

// workEmpty is what a filter with no card of d says; label is the label that
// makes an issue a task.
func workEmpty(d liveData, show, label string) *uiEmpty {
	repo := d.Repo
	switch show {
	case workShowNeeds:
		return &uiEmpty{Text: "No task or pull request needs you. Anything else that does is on Today.", Action: &ui.Action{Label: "Open Today", Href: repoPath(repo) + "/today"}}
	case workShowMine:
		return &uiEmpty{Text: "No task or pull request here is yours.", Action: &ui.Action{Label: "Show all", Href: repoPath(repo) + "/tasks"}}
	}
	then := "An agent takes it in its turn."
	switch {
	case d.Paused:
		then = "It waits here while the repository is paused."
	case d.noAgent():
		then = "It waits here until an agent can start."
	}
	if d.host != nil { // tasks come from issues on the main host only
		return &uiEmpty{Text: "Nothing is on the way. Add a task. " + then}
	}
	return &uiEmpty{Text: "Nothing is on the way. Add a task, or add the label " + label + " to an issue on " + hostName + ". " + then}
}

// buildWorkBoard places every task and pull request of in on the board.
func buildWorkBoard(in workIn) workBoard {
	d := in.d
	repo := d.Repo
	b := workBoard{Repo: repo, Show: in.show, All: in.all, NoAgent: in.nobody}
	own := map[string]ownTaskRow{}
	for _, t := range in.own {
		own[t.Ref] = t
	}
	cols := make([][]workCard, len(boardColumns))
	put := func(step int, c workCard) { cols[boardColumn[step]] = append(cols[boardColumn[step]], c) }
	opened := openedBy(d)
	stuckTasks, _ := workStuck(d.Stuck)
	menu := func(ref string, up bool) []*ui.Action {
		t, ok := own[ref]
		if !ok || !in.canWrite {
			return nil
		}
		return workOwnMenu(repo, t, up)
	}

	// Up next: the queue in the order agents get it, then the list's tasks
	// changed since the cards were read.
	line := workLineUp(in)
	for i, t := range line {
		note, state := workQueueNote(d, t.Queued, i)
		if t.added {
			note, state = "Just added: an agent gets it in its turn", ui.StateNext
			if d.Paused {
				note, state = "Just added. "+pausedNote, ui.StateHold
			}
		}
		if t.Priority > 0 {
			note = route.PriorityWord(t.Priority) + " · " + note
		}
		o, ok := own[t.Ref]
		up := i > 0 && ok && in.canWrite && !d.Older
		if up {
			var why string
			if up, why = in.turn.CanGoAbove(t.Queued, line[i-1].Queued); !up {
				note += " · " + why
			}
		}
		c := workCard{TaskCard: taskCard(repo, t.Ref, t.Title, note, state)}
		if stuckTasks[t.Ref] {
			c.State = ui.StateStop
		}
		c.Menu = menu(t.Ref, up)
		switch t.WaitsFor {
		case route.NeedsPersonWaits:
			if d.CanAllow {
				c.Menu = append(c.Menu, workPost("Allow", repo, "/tasks/allow", "task", t.Ref))
			}
		case route.ReviewRoundsWaits, route.GivenBackWaits:
			if d.CanHandOut {
				c.Menu = append(c.Menu, workPost("Hand out again", repo, "/tasks/hand-out-again", "task", t.Ref))
			}
		}
		c.mine = ok && in.login != "" && o.By == in.login
		put(colUpNext, c)
	}

	// Working: the claims, and tasks taken outside Mergepace, until their
	// pull request is open: then that is where the task is.
	for _, w := range d.Working {
		if opened[strings.ToLower(w.Task)] {
			continue
		}
		note := shownName(w.Agent)
		if !w.Granted.IsZero() {
			note += " · " + workFor(in.now.Sub(w.Granted))
		}
		state := ui.StateNow
		if q := quietText(w.LastNews(), in.now); q != "" {
			note, state = shownName(w.Agent)+" · "+q, ui.StateHold
		}
		if stuckTasks[w.Task] {
			state = ui.StateStop
		}
		// The title the router knew, else the list's own (#723).
		o, ok := own[w.Task]
		c := workCard{TaskCard: taskCard(repo, w.Task, cmpOr(todayline.Titled(w.Title, w.Task), o.Title), note, state)}
		c.Menu = menu(w.Task, false)
		c.mine = ok && in.login != "" && o.By == in.login
		put(colWorking, c)
	}
	for _, t := range d.Status.Taken {
		if opened[strings.ToLower(t.Task)] {
			continue
		}
		by := t.HeldBy
		if t.Label {
			by = "the “" + by + "” label"
		}
		put(colWorking, workCard{TaskCard: taskCard(repo, t.Task, t.Title, "Taken by "+by, ui.StateNow)})
	}

	// The pull requests, by where they are.
	for _, p := range d.openPulls() {
		col, state, note := d.pullPlace(p)
		c := workCard{TaskCard: ui.TaskCard{Title: todayline.PullTitle(p.Title, p.Number), Href: whyPRPath(repo, p.Number), Note: changeRefOf(d.host, p.Number) + " · " + note, State: state}}
		if p.AllowTask != "" && d.CanAllow {
			c.Menu = []*ui.Action{workPost("Allow", repo, "/tasks/allow", "task", p.AllowTask, "pr", strconv.Itoa(p.Number))}
		}
		c.mine = in.login != "" && strings.EqualFold(p.Opener, in.login)
		put(col, c)
	}

	cols[boardColumn[colMerged]] = mergedCards(in)

	total := workFillColumns(&b, cols, in)
	workFilters(&b, in)
	switch {
	case total == 0 && d.Older:
		b.Loading = true // nothing in older cards doesn't mean there is nothing
	case total == 0 && (in.show != "" || d.Err == "" && !d.PullsUnread):
		b.Empty = workEmpty(d, in.show, in.label)
	}
	b.Updated = d.Updated
	if !in.line.Empty() {
		b.MergeLine = mergeLineRows(repo, in.line)
	}
	if d.Err != "" || d.PullsUnread {
		b.Err = inWordsOf(d.host, "Couldn't read everything from GitHub just now, so some cards may be missing. This board tries again by itself.")
	}
	return b
}

// mergedCards is Merged today: the merges since midnight in the viewer's
// zone, newest first, the same ones main counts on Today.
func mergedCards(in workIn) (out []workCard) {
	list := mergesOf(in.merged)
	for _, m := range in.d.Merges {
		list = append(list, todayline.Merge(m))
	}
	day := todayline.Midnight(in.now, in.zone)
	for _, m := range todayline.Newest(list, in.now) {
		if m.At.Before(day) {
			break
		}
		out = append(out, workCard{TaskCard: ui.TaskCard{Title: todayline.PullTitle(m.Title, m.PR), Href: whyPRPath(in.d.Repo, m.PR), Note: changeRefOf(in.d.host, m.PR) + " · merged " + agoText(in.now.Sub(m.At)), State: ui.StateDone}})
	}
	return out
}

// workFillColumns applies the filter to each column's cards, caps the long
// ones and adds the columns to b. It returns how many cards are shown.
func workFillColumns(b *workBoard, cols [][]workCard, in workIn) (total int) {
	repo := in.d.Repo
	for i, cards := range cols {
		cards = slices.DeleteFunc(cards, func(c workCard) bool {
			switch in.show {
			case workShowNeeds:
				return c.State != ui.StateStop
			case workShowMine:
				return !c.mine
			}
			return false
		})
		col := ui.Column{Name: boardColumns[i], Count: len(cards)}
		shown := len(cards)
		total += shown
		switch {
		case i == colUpNext && !in.all && shown > workUpNextShown:
			shown = workUpNextShown
			all := *b
			all.All = true
			col.More = &ui.Action{Label: strconv.Itoa(len(cards)-shown) + " more", Href: repoPath(repo) + "/tasks" + all.query("#"+col.ID())}
		case i == boardColumn[colMerged] && shown > workMergedShown:
			shown = workMergedShown
			col.More = &ui.Action{Label: "See this week", Href: repoPath(repo) + "/report"}
		case i == boardColumn[colMerged] && shown > 0:
			col.More = &ui.Action{Label: "See this week", Href: repoPath(repo) + "/report"}
		}
		for _, c := range cards[:shown] {
			col.Cards = append(col.Cards, c.TaskCard)
		}
		b.Columns = append(b.Columns, col)
	}
	return total
}

// workFilters adds the All / Needs you / Mine filters to b.
func workFilters(b *workBoard, in workIn) {
	repo := in.d.Repo
	for _, f := range []struct{ show, label string }{{"", "All"}, {workShowNeeds, "Needs you"}, {workShowMine, "Mine"}} {
		if f.show == workShowMine && in.login == "" {
			continue // nobody signed in: nothing is anyone's
		}
		to := workBoard{Show: f.show}
		b.Filters = append(b.Filters, workFilter{Label: f.label, Href: repoPath(repo) + "/tasks" + to.query(""), On: f.show == in.show})
	}
}

// lineTask is a task of Up next: added says it isn't in the cards yet.
type lineTask struct {
	route.Queued
	added bool
}

// workLineUp is Up next in the order agents get it: the queue with the
// list's tasks as they are now (ownQueueNow), and those changed since the
// cards were read, each in its turn.
func workLineUp(in workIn) []lineTask {
	queue := ownQueueNow(in.d.Queue, in.own, in.ownAll, in.turn)
	seen := map[string]bool{}
	for _, q := range queue {
		seen[q.Ref] = true
	}
	for _, w := range in.d.Working {
		seen[w.Task] = true
	}
	added := map[string]bool{}
	for _, t := range in.own {
		if seen[t.Ref] || t.Changed.Before(in.readAt) {
			continue
		}
		added[t.Ref] = true
		queue = inTurn(queue, route.Queued{Task: route.Task{Ref: t.Ref, Title: t.Title, Priority: t.Priority, Order: t.Added, SourceName: config.SourceBuiltin}, Place: route.Place{Late: route.IsRepoFilesRef(t.Ref)}}, in.turn)
	}
	out := make([]lineTask, len(queue))
	for i, q := range queue {
		out[i] = lineTask{q, added[q.Ref]}
	}
	return out
}

// workOwnMenu is the menu of a task on Mergepace's list: Edit, Move up
// (up: it can go above the one over it in Up next) and Remove.
func workOwnMenu(repo string, t ownTaskRow, up bool) []*ui.Action {
	ref := url.QueryEscape(t.Ref)
	out := []*ui.Action{{Label: "Edit", Href: repoPath(repo) + "/tasks?edit=" + ref, Aria: "Edit " + t.Title}}
	if up {
		move := workPost("Move up", repo, "/tasks/edit", "ref", t.Ref, "move", "up")
		move.Aria = "Move up " + t.Title
		out = append(out, move)
	}
	return append(out, &ui.Action{Label: "Remove", Href: repoPath(repo) + "/tasks?remove=" + ref + "#remove-task", Aria: "Remove " + t.Title})
}

// workPost is a menu button that posts to the repository's path with the
// fields given, as a whole page (the handler answers with a redirect), and
// comes back to the board.
func workPost(label, repo, path string, pairs ...string) *ui.Action {
	a := &ui.Action{Label: label, Post: repoPath(repo) + path, Plain: true}
	for i := 0; i+1 < len(pairs); i += 2 {
		a.Fields = append(a.Fields, ui.Field{Name: pairs[i], Value: pairs[i+1]})
	}
	a.Fields = append(a.Fields, ui.Field{Name: "back", Value: workBack})
	return a
}

// workBackTo is where an action goes after it is done: the board when it
// was pressed there (back=work), the task page when pressed on one
// (taskBackPath), else Today, as it always went.
func workBackTo(r *http.Request, repo string) string {
	if p, ok := taskBackPath(r, repo); ok {
		return p
	}
	if r.PostFormValue("back") == workBack {
		return repoPath(repo) + "/tasks"
	}
	return repoPath(repo)
}

// pausedNote is what a ready task says while its repository is paused.
const pausedNote = "Waits while paused"

// workQueueNote is the note and state of Up next task t, the i-th in the
// queue: why it waits, in plain words, or that it is next.
func workQueueNote(d liveData, t route.Queued, i int) (note, state string) {
	switch t.WaitsFor {
	case "":
		if d.Paused {
			return pausedNote, ui.StateHold
		}
		if i == 0 {
			return "Next in line", ui.StateNext
		}
		return "Ready for the next free agent", ui.StateNext
	case route.NeedsPersonWaits:
		return "Waits for you to allow it", ui.StateStop
	case route.ForPersonWaits:
		return "Waits for a person to do it", ui.StateStop
	case route.NeedsFixWaits:
		switch {
		case t.PathsUnread.IsAfter():
			return "Its After: line can't be read: correct it on the task", ui.StateStop
		case t.PathsUnread.Both():
			return "Its Paths and After: lines can't be read: correct them on the task", ui.StateStop
		}
		return "Its list of files can't be read: correct it on the task", ui.StateStop
	case route.ReviewRoundsWaits:
		return "Too many review rounds: hand it out again or split it", ui.StateStop
	case route.GivenBackWaits:
		if t.SetAsideForStops() {
			return "Its runs stopped " + strconv.Itoa(interrupted.Most) + " times in a row with nothing new pushed: hand it out again or close it", ui.StateStop
		}
		return "Agents gave it back twice: hand it out again or close it", ui.StateStop
	case route.TooBigWaits:
		return "Too big: split it into smaller tasks", ui.StateStop
	}
	return d.WaitText(t.WaitsFor), ui.StateHold
}

// pullPlace is the column, state and note of open pull request p. Where it is
// and its state come from the line on Today (internal/todayline), so the
// two pages never disagree.
func (d liveData) pullPlace(p overviewPull) (col int, state, note string) {
	lp := d.linePull(p)
	place, state, _ := todayline.PlaceOf(lp, d.Status.MainRed)
	col = [...]int{ui.PlaceBuilding: colPull, ui.PlaceTests: colPull, ui.PlaceReview: colReview, ui.PlaceMerging: colMerging}[place]
	note = workPullNote(p, lp.InTrain)
	switch {
	case lp.Fixing && state == ui.StateNow && place != ui.PlaceMerging:
		note = strings.TrimSuffix(note, agentFixes) + ": an agent fixes it now"
	case lp.Reviewing && place == ui.PlaceReview && state == ui.StateNow:
		note = "being reviewed"
	case state == ui.StateStop:
		note = strings.TrimSuffix(note, agentFixes)
	}
	if p.Turn.NeedsYou && p.Turn.Short != "" && !lp.InTrain {
		note = p.Turn.Short
	}
	return col, state, note
}

// agentFixes ends the note of failing tests while an agent has yet to fix
// them.
const agentFixes = ": the agent fixes them"

// workPullNote says where an open pull request is, for its card.
func workPullNote(p overviewPull, inTrain bool) string {
	if inTrain {
		return "merging"
	}
	if p.Cause != "" {
		return p.Needs
	}
	switch p.Phase {
	case stats.PhaseReady:
		if p.YouMerge {
			return "ready for you to merge"
		}
		return lowerFirst(cmpOr(p.State, "next to merge"))
	case stats.PhaseReviewAgent:
		return "waiting for the reviewer"
	case stats.PhaseReviewPeople:
		if p.AllowTask != "" {
			return "allow its task or close it"
		}
		return cmpOr(p.Needs, "needs a person")
	case stats.PhaseChangesAsked:
		return "changes asked"
	case stats.PhaseHeld:
		return "held by the rules"
	case stats.PhaseTests:
		return "tests running"
	case stateConflict:
		return lowerFirst(p.State)
	case stats.PhaseTestsFailed:
		return "tests failing" + agentFixes
	case stats.PhaseNoTests:
		return "no tests ran"
	case stats.PhaseDraft:
		return "draft"
	}
	return "not checked yet"
}

// taskCard is the card of the task ref: its own title, then its number and
// note.
func taskCard(repo, ref, title, note, state string) ui.TaskCard {
	c := ui.TaskCard{Title: todayline.TaskTitle(title, ref), Href: whyTaskPath(repo, ref), Note: ref + " · " + note, State: state}
	if todayline.Titled(title, ref) == "" {
		c.Note = note // the title says which one
	}
	return c
}

// openedBy are the tasks whose pull request is open, as Today's line has them.
func openedBy(d liveData) map[string]bool {
	open := d.openPulls()
	pulls := make([]todayline.Pull, len(open))
	for i, p := range open {
		pulls[i] = d.linePull(p)
	}
	return todayline.Opened(pulls)
}

// workFor is how long an agent has worked, in short words: "12 min",
// "3 h".
func workFor(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just started"
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + " min"
	}
	return strconv.Itoa(int(d/time.Hour)) + " h"
}

// workBoardFor builds repo's board for the viewer on r: Today's cards as
// kept (never waiting for a read), the viewer's buttons, and the list in
// v. With no cards yet (a read starts) the board says "Reading…".
func (s *Server) workBoardFor(r *http.Request, repo string, v *taskListView) workBoard {
	in, ok := s.workInFor(r, repo, v)
	if !ok {
		return workBoard{Repo: repo, Show: in.show, All: in.all, Loading: true}
	}
	return buildWorkBoard(in)
}

// workInFor is what the board of repo is built from; ok is false while there
// are no cards yet.
func (s *Server) workInFor(r *http.Request, repo string, v *taskListView) (in workIn, ok bool) {
	q := r.URL.Query()
	in = workIn{d: liveData{Repo: repo}, label: s.howLabel(repo), own: v.Open, canWrite: v.CanWrite, show: q.Get("show"), all: q.Get("all") == "1", now: s.Now()}
	if in.show != workShowNeeds && in.show != workShowMine {
		in.show = ""
	}
	in.login, _ = s.userID(r)
	in.d.Paused = s.Settings != nil && s.pauseShown(r.Context(), repo) != nil
	if s.Router == nil {
		// No task router on this server: nothing is handed out, so the
		// board has only the list's own tasks.
		return in, true
	}
	if cfg, err := s.Router.ConfigOf(repo); err == nil {
		in.turn = route.TurnOf(cfg, in.now)
	}
	res, has := todaySnap.entryOlderFor(s, r, repo)
	if !has || res.unreadable {
		return in, false
	}
	in.d = res.d
	in.d.Updated = savedUpdated(res)
	in.d.Limit = ""
	s.liveForViewer(r.Context(), r, &in.d)
	in.ownAll, in.zone, in.readAt = !v.More && !v.Unread, clockOf(r, in.now).Zone, in.now.Add(-res.age)
	if s.Events != nil {
		in.merged = s.Events.Recent(repo, events.KeepPerRepo)
	}
	if !in.d.Paused && in.d.Starters.Stuck() && len(in.d.Working) == 0 && in.d.Status.Agents == 0 {
		in.nobody = nobodyStarts(in.d.Starters, repoPath(repo), s.canEdit(r.Context(), r, repo))
	}
	in.line = mergeLineFor(r.Context(), s, in.d, in.now)
	return in, true
}

// workBoardPart is GET /r/{owner}/{name}/tasks/board: the board alone,
// for its refresh.
func (s *Server) workBoardPart(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	v := &taskListView{}
	s.fillTaskList(r.Context(), r, repo, v)
	b := s.workBoardFor(r, repo, v)
	s.render(w, "work", "workboard", &b)
}

// workForms fills what the page shows above the board from the address:
// the add form (?add=1), a task's edit form (?edit=ref) and the ask before
// a remove (?remove=ref). A form refused keeps what the view already has.
func workForms(r *http.Request, v *taskListView) {
	if !v.CanWrite {
		return
	}
	q := r.URL.Query()
	if q.Get("add") == "1" {
		v.Adding = true
	}
	find := func(ref string) (ownTaskRow, bool) {
		i := slices.IndexFunc(v.Open, func(t ownTaskRow) bool { return t.Ref == ref })
		if i < 0 {
			return ownTaskRow{}, false
		}
		return v.Open[i], true
	}
	if ref := q.Get("edit"); ref != "" && v.Editing == "" {
		if t, ok := find(ref); ok {
			v.Editing, v.Edit = t.Ref, t.form()
		} else if v.Problem == "" {
			v.Problem = msgTaskListGone
		}
	}
	if ref := q.Get("remove"); ref != "" {
		if t, ok := find(ref); ok {
			v.Removing = &t
		} else if v.Problem == "" {
			v.Problem = msgTaskListGone
		}
	}
}

// EditTask is the task whose edit form shows, with the form.
func (v *taskListView) EditTask(repo string) *taskFormData {
	if v.Editing == "" {
		return nil
	}
	d := v.FormFor(repo, "edit", v.Editing, v.Edit)
	return &d
}

// Starts says whether the form opens with the cursor in field: the one
// that was refused, else the title.
func (d taskFormData) Starts(field string) bool {
	if d.Form.Field == "" {
		return field == route.TaskFieldTitle
	}
	return field == d.Form.Field
}

// Priorities are the priority picks, most usual first.
func (d taskFormData) Priorities() []principleFolder {
	var out []principleFolder
	for p := range route.UrgentPriority + 1 {
		out = append(out, principleFolder{Value: strconv.Itoa(p), Name: route.PriorityWord(p), On: d.Form.Priority == p})
	}
	return out
}

// RemoveAsk is the ask before Remove.
func (v *taskListView) RemoveAsk(repo string) *ui.Dialog {
	t := v.Removing
	if t == nil {
		return nil
	}
	return &ui.Dialog{ID: "remove-task", Title: "Remove “" + t.Title + "”?",
		Text:    "It leaves Mergepace's list and no agent gets it. This can't be undone.",
		Confirm: &ui.Action{Label: "Remove", Post: repoPath(repo) + "/tasks/remove", Plain: true, Danger: true, Fields: []ui.Field{{Name: "ref", Value: t.Ref}}},
		Cancel:  &ui.Action{Label: "Keep it", Href: repoPath(repo) + "/tasks"}}
}

// Head is the page head: "Add a task" while the list takes changes from
// the viewer and no form is open already.
func (v *taskListView) Head(repo string) ui.PageHead {
	h := ui.PageHead{Title: workTitle, Line: workLine}
	if v.CanWrite && !v.Adding && v.Editing == "" {
		h.Action = &ui.Action{Label: "Add a task", Href: repoPath(repo) + "/tasks?add=1",
			Primary: v.Board == nil || v.Board.NoAgent == nil} // one filled button: connecting an agent comes first
	}
	return h
}

// fillTaskList is renderTaskList's reads without the page: the list, and
// what the viewer may do.
func (s *Server) fillTaskList(ctx context.Context, r *http.Request, repo string, v *taskListView) {
	b := s.ownList()
	v.NoDB = b == nil
	v.Off = !v.NoDB && !s.taskListOn(repo)
	if v.NoDB {
		return
	}
	may, _, problem := s.taskPageBy(ctx, r, repo, false)
	switch {
	case problem != "":
		v.Why = problem
	case !may:
		v.Why = msgTaskListReadOnly
	}
	v.CanWrite = may && !v.Off
	s.readTaskList(ctx, b, repo, v)
}
