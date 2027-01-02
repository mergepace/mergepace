package web

// The task page (#192; docs/design/app/README.md, "Screens" › Task page;
// mockup docs/design/app/mockups/Task.dc.html): one page per task and its
// pull request, at the old "why" pages' addresses (why.go):
//
//   - GET /r/{owner}/{name}/task/{id} and GET /r/{owner}/{name}/pr/{n}
//     show the same page once the task and its pull request are linked by
//     a saved event (an event that names both).
//
// The page has the title, its state pill and Follow; the step track (the
// Work board's six columns, with times); the one action needed (for a
// question the agent's words, its answer buttons and "Write my own
// answer"; Allow, Hand out again, or Undo this merge once merged); "What
// happened" in plain words; and a "For engineers" fold with the files,
// the folder held, the checks, the code host's link and the raw log.
//
// The first byte comes from saved data only: Today's cards as kept
// (todaySnap, never waiting for a read), the saved events (WhyStore) and
// the merge audit kept in memory. A task held as edited after it was
// labelled needs its text from the code host, so that part loads behind
// the page (whyHeldPart). Every button posts to the handler that already
// does it, with the same checks; each comes back to this page (taskBack).

import (
	"cmp"
	"context"
	"github.com/mergepace/mergepace/internal/whoseturn"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/attachments"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/taskbrief"
	"github.com/mergepace/mergepace/internal/todayline"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/why"
	"github.com/mergepace/mergepace/internal/wording"
)

// Words of the page (the mockup's).
const (
	taskBackLabel   = "Back to Work"
	taskAskTitle    = "The agent asks"
	taskAskLine     = "Before it goes on, it needs one answer from you."
	taskOwnAnswer   = "Write my own answer"
	taskSent        = "Sent. The next agent on this task gets your answer."
	taskUndoLater   = "Once merged, you can undo it here: Mergepace opens a pull request that takes the change back out."
	taskUndoLine    = "Mergepace opens a pull request that takes the change back out. It goes through the merge rules like any change."
	taskFoldSummary = "For engineers: files, checks and the raw log"
	taskReading     = "Reading where it is…"
	taskNoNews      = "It isn't on the board right now: it may be done, closed or not handed out yet."
)

// taskStoryShown is how many of the newest steps "What happened" shows
// open; the ones before are folded.
const taskStoryShown = 8

// taskStepLabels are the step track's steps in host's words: the Work board's
// columns, with "Merged" for "Merged today".
func taskStepLabels(host *codehost.Info) []string {
	out := make([]string, len(workColumns))
	for i, c := range workColumns {
		out[i] = inWordsOf(host, c.Name)
	}
	out[colMerged] = "Merged"
	return out
}

// stepInWordsOf is inWordsOf for a line of "What happened", which can also name
// the change that undid this one, or the one it undoes, by its number.
func stepInWordsOf(host *codehost.Info, text string) string {
	if host == nil {
		return text
	}
	ref := host.Nouns.ChangePrefix
	return inWordsOf(host, strings.NewReplacer("Undoes #", "Undoes "+ref, "reverts #", "reverts "+ref, "Pull request #", "Pull request "+ref).Replace(text))
}

// taskAction is the one action the page asks for.
type taskAction struct {
	// Ask: a person must act (a question, an allow, a hand-out), shown in
	// the "needs you" colours.
	Ask   bool
	Title string
	// Words are the agent's own words (outside text: shown as text).
	Words string
	Line  string
	// Buttons are the answers, or the one button; Own is "Write my own
	// answer".
	Buttons []*ui.Action
	Own     *ui.Action
	// Fold is the helper's lines for the person who must approve.
	Fold *ui.Fold
	// Note says what a press did (after a press came back here).
	Note *uiNotice
}

// taskFact is one line of the "For engineers" fold or of the work, with where
// it leads, if anywhere.
type taskFact struct{ Name, Value, Href string }

// taskWork is the work itself on a task's page (#1582): when it is done, its
// files, its ID, where it comes from and who added it, all from what Mergepace
// keeps already. Its text is outside text: shown as text.
type taskWork struct {
	// What is the writer's "What to do", a line each (outside text).
	What     []string
	DoneWhen []string
	Facts    []taskFact
	// Buttons are Edit and Remove, for a task on Mergepace's list and a person
	// who may change it.
	Buttons []*ui.Action
	// title is the task's, and since when it was put on the list, for one the
	// cards don't have yet (zero: they had their time to).
	title string
	since time.Time
}

// taskWorkFor is the work of task: from Mergepace's list as it is now, else
// from the ready tasks as last read. Nothing is read from the code host or a
// tracker. nil when Mergepace keeps nothing of it.
func taskWorkFor(ctx context.Context, s *Server, r *http.Request, repo, task string, evs []events.Event) *taskWork {
	if task == "" || s.Router == nil {
		return nil
	}
	if own := ownTaskOf(ctx, s, repo, task); own != nil {
		w := &taskWork{title: own.Title, What: doneLines(own.What), DoneWhen: doneLines(own.DoneWhen)}
		w.fact("Files", own.PathsLine(), "")
		w.fact("ID", own.Ref, "")
		w.fact("From", sourceNameBuiltin, "")
		if strings.HasPrefix(own.URL, "https://") {
			w.fact("Link", own.URL, own.URL)
		}
		added := lastAdded(evs, task)
		if added != nil {
			w.fact("Added", "by "+cmpOr(shownName(added.Agent), "someone")+", "+whenText(added.At), "")
		} else {
			w.fact("Last changed", "by "+cmpOr(shownName(own.By), "someone")+", "+whenText(own.Changed), "")
		}
		if s.taskListOn(repo) && s.Now().Sub(own.Changed) < taskJustAdded {
			w.since = own.Changed
			if added != nil {
				w.since = added.At
			}
		}
		if may, _, _ := s.taskPageBy(ctx, r, repo, false); may {
			w.Buttons = workOwnMenu(repo, *own, false)
		}
		return w
	}
	kept := s.Router.CachedTasks(repo)
	i := slices.IndexFunc(kept, func(t route.Task) bool { return t.Ref == task })
	if i < 0 {
		return nil
	}
	return readyWork(kept[i])
}

// readyWork is the work of a ready task as its source gave it: an issue, or a
// tracker's. Its source is where it is changed.
func readyWork(t route.Task) *taskWork {
	w := &taskWork{title: t.Title}
	done, more := taskbrief.DoneWhen(t.BodyText())
	if w.DoneWhen = done; more > 0 {
		w.DoneWhen = append(w.DoneWhen, "and "+strconv.Itoa(more)+" more")
	}
	if len(done) == 0 {
		w.DoneWhen = doneLines(t.DoneWhen)
	}
	link := ""
	if strings.HasPrefix(t.URL, "https://") {
		link = t.URL
	}
	w.fact("Files", strings.Join(t.Paths, ", "), "")
	w.fact("ID", t.Ref, "")
	w.fact("From", sourceShown(t.SourceName), link)
	return w
}

// fact adds a line, unless its value is empty.
func (w *taskWork) fact(name, value, href string) {
	if value = strings.TrimSpace(value); value != "" {
		w.Facts = append(w.Facts, taskFact{Name: name, Value: value, Href: href})
	}
}

// taskJustAdded is how long a task on Mergepace's list that the cards don't
// have yet is one that was just added: longer, and something else holds it.
const taskJustAdded = 5 * time.Minute

// doneLines is a "Done when" as typed, a line each.
func doneLines(text string) (out []string) {
	for _, l := range strings.Split(text, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// lastAdded is the newest event that put task on Mergepace's list.
func lastAdded(evs []events.Event, task string) *events.Event {
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Kind == events.TaskAdded && evs[i].Task == task {
			return &evs[i]
		}
	}
	return nil
}

// ownTaskOf is the open task with ref on Mergepace's list for repo; nil for
// none, or when the list can't be read just now.
func ownTaskOf(ctx context.Context, s *Server, repo, ref string) *ownTaskRow {
	b := s.ownList()
	if b == nil || issueOf(ref) > 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, whyReadWait)
	defer cancel()
	open, err := b.Store.OpenOwnTasks(ctx, repo, store.OwnTasksOpenMax)
	if err != nil {
		s.Log.Warn("task page: reading Mergepace's list", "repo", repo, "err", err)
		return nil
	}
	i := slices.IndexFunc(open, func(t store.OwnTask) bool { return t.Ref == ref })
	if i < 0 {
		return nil
	}
	row := ownTaskRowOf(open[i])
	return &row
}

// taskPlace is where a task and its pull request are on the board, from
// Today's cards.
type taskPlace struct {
	Found bool
	Step  int
	State string
	Note  string
	Title string
	// Since is when the current step began, when known.
	Since time.Time
	Agent string
	// Files are the task's files; Held the files its agent holds now.
	Files, Held []string
	Link        string
	Pull        *overviewPull
	Queued      *route.Queued
	// Ask is the task's question waiting for an answer; SetAside its
	// "too many review rounds" or "given back twice" line.
	Ask, SetAside *stuckLine
	// Approvers says who may approve the pull request ("" when it waits for
	// no approval, or nobody is known).
	Approvers string
	// HeldWhy is why a task held for an allow whose pull request is open
	// already waits (heldRow.Why, #1084); "" otherwise.
	HeldWhy string
}

// placeTask finds task (its ref, may be "") and pull request pr (may be 0)
// in Today's cards d, as the Work board places them (buildWorkBoard).
func placeTask(d liveData, task string, pr int, now time.Time) taskPlace {
	var p taskPlace
	for i, t := range d.Queue {
		if task == "" || t.Ref != task {
			continue
		}
		p.Found, p.Step, p.Title, p.Files, p.Link = true, colUpNext, t.Title, t.Paths, t.URL
		p.Note, p.State = workQueueNote(d, t, i)
		q := t
		p.Queued = &q
		break
	}
	for _, w := range d.Working {
		if task == "" || w.Task != task {
			continue
		}
		p.Found, p.Step, p.State, p.Since = true, colWorking, ui.StateNow, w.Granted
		who := cmpOr(agentShown(w.Program, w.Agent, w.Maker), shownName(w.Agent)) // "Codex (alice)" when known (#1800)
		p.Agent, p.Held, p.Note = w.Agent, w.Paths, who+" is writing the change"
		p.Title, p.Link = cmpOr(w.Title, p.Title), cmpOr(w.URL, p.Link)
		if q := quietText(w.LastNews(), now); q != "" {
			p.State, p.Note = ui.StateHold, who+" is "+q
		}
		break
	}
	for _, t := range d.Status.Taken {
		if task == "" || t.Task != task || p.Found {
			continue
		}
		by := t.HeldBy
		if t.Label {
			by = "the “" + by + "” label"
		}
		p.Found, p.Step, p.State, p.Note, p.Title = true, colWorking, ui.StateNow, "Taken by "+by, t.Title
	}
	if pr == 0 {
		pr = d.pullOf(task) // no saved event links them: the cards do
	}
	if pr > 0 {
		for _, o := range d.Over.Pulls {
			if o.Number != pr {
				continue
			}
			col, state, note := d.pullPlace(o)
			pull := o
			p.Found, p.Step, p.State, p.Note, p.Pull = true, col, state, note, &pull
			p.Title, p.Link = cmpOr(o.Title, p.Title), cmpOr(o.Link, p.Link)
			p.Since = time.Time{}
			break
		}
	}
	// Held for an allow while its pull request is open already, whoever
	// opened it (#1084): the same Allow as Today's Needs you.
	if h, ok := heldInWorkFor(d.Held, task, pr); ok && p.Queued == nil {
		p.Queued = &route.Queued{Task: route.Task{Ref: h.Ref, Title: h.Title, URL: h.Link}, WaitsFor: route.NeedsPersonWaits, PR: h.PR}
		p.HeldWhy = h.Why
		if !p.Found {
			p.Found, p.Step, p.Title, p.Link = true, colUpNext, h.Title, h.Link
		}
	}
	for i := range d.Stuck {
		l := d.Stuck[i]
		switch {
		case task == "":
		case l.Kind == stuck.NeedsAnswer && l.Ref == task:
			p.Ask = &l
			if !p.Found {
				p.Found, p.Step = true, colUpNext
			}
			p.State, p.Since = ui.StateStop, l.Since
		case l.SetAside == task:
			p.SetAside = &l
			if !p.Found {
				p.Found, p.Step = true, colUpNext
			}
			p.State = ui.StateStop
		}
	}
	return p
}

// pullOf is the open pull request that is task's work, 0 for none: where the
// task is, as on Today's line and the board.
func (d liveData) pullOf(task string) int {
	for _, o := range d.Over.Pulls {
		if task != "" && todayline.Opened([]todayline.Pull{d.linePull(o)})[strings.ToLower(task)] {
			return o.Number
		}
	}
	return 0
}

// taskStop is Stop this run on a task's page: the run's start ID and the
// agent's name.
type taskStop struct{ Start, Name string }

// StopRun is v's Stop this run, nil for none.
func (v *whyView) StopRun() *ui.StopRun {
	if v.Stop == nil {
		return nil
	}
	b := &ui.StopRun{Repo: v.Repo, Name: v.Stop.Name, Start: v.Stop.Start, Back: v.Self}
	if v.InPanel {
		b.Target = "#panel"
	}
	return b
}

// QuietNotice is what the page says while the run's computer is quiet, with
// Give it back now for who may stop the run; nil when it isn't.
func (v *whyView) QuietNotice() *ui.Notice {
	if v.Quiet == "" {
		return nil
	}
	n := &ui.Notice{Text: v.Quiet, StopRun: v.StopRun()}
	if n.StopRun != nil {
		n.StopRun.GiveBack = true
	}
	return n
}

// taskStopFor is the run Mergepace started that works on task or pull request
// pr now, for a viewer who may stop it (stopRunPage asks again); nil for none.
func taskStopFor(ctx context.Context, s *Server, r *http.Request, d liveData, p taskPlace, v *whyView) *taskStop {
	stop := taskStop{Name: shownName(p.Agent)}
	if _, id, ok := launcher.StartIDFromAgent(p.Agent); ok {
		stop.Start = id
	}
	for _, a := range d.Status.Running {
		if stop.Start == "" && a.StartID != "" && (v.Task != "" && a.Task == v.Task || v.PR > 0 && a.PR == v.PR) {
			stop = taskStop{Start: a.StartID, Name: shownName(a.Name)}
		}
	}
	if stop.Start == "" || s.startStopper() == nil {
		return nil
	}
	if may, _, _ := s.pageAccess(ctx, r, v.Repo, false); !may {
		return nil
	}
	return &stop
}

// questionWords is the agent's question in an item waiting for an answer:
// the question itself, or the item's sentence when it couldn't be read.
func questionWords(l stuckLine) string { return cmpOr(askedWords(l), l.Why) }

// askedWords is the question an item waiting for an answer asks: whole, or
// the line cut short that Stuck now quotes; "" when neither was read.
func askedWords(l stuckLine) string {
	if l.Question != "" {
		return l.Question
	}
	_, line, _ := strings.Cut(l.Why, " for an answer: ")
	return strings.TrimSpace(line)
}

// taskEvents reads the saved events of task and pull request pr, and links
// the one not given from them: the newest event that names both. Either
// may come back filled in.
func (s *Server) taskEvents(ctx context.Context, repo string, task *string, pr *int, since time.Time) ([]events.Event, error) {
	ctx, cancel := context.WithTimeout(ctx, whyReadWait)
	defer cancel()
	var evs []events.Event
	readTask := func() error {
		got, err := s.Why.WhyEventsForTask(ctx, repo, *task, s.Now())
		evs = append(evs, events.Since(got, since)...)
		return err
	}
	readPR := func() error {
		got, err := s.Why.WhyEventsForPR(ctx, repo, *pr, s.Now())
		evs = append(evs, events.Since(got, since)...)
		return err
	}
	if *task != "" {
		if err := readTask(); err != nil {
			return nil, err
		}
		if *pr <= 0 {
			*pr = linkedPR(evs, *task)
		}
		if *pr > 0 {
			if err := readPR(); err != nil {
				return nil, err
			}
		}
		return evs, nil
	}
	if err := readPR(); err != nil {
		return nil, err
	}
	if *task = linkedTask(evs, *pr); *task != "" {
		if err := readTask(); err != nil {
			return nil, err
		}
	}
	return evs, nil
}

// linkedPR is the pull request of task: the newest event about task that
// names one, a pull request opened first.
func linkedPR(evs []events.Event, task string) int {
	pr, opened := 0, false
	var at time.Time
	for _, e := range evs {
		if e.Task != task || e.PR <= 0 {
			continue
		}
		isOpen := e.Kind == events.PROpened
		if pr == 0 || (isOpen && !opened) || (isOpen == opened && !e.At.Before(at)) {
			pr, at, opened = e.PR, e.At, isOpen
		}
	}
	return pr
}

// linkedTask is the task of pull request pr: the newest event about it
// that names one.
func linkedTask(evs []events.Event, pr int) string {
	task := ""
	var at time.Time
	for _, e := range evs {
		if e.PR == pr && e.Task != "" && (task == "" || !e.At.Before(at)) {
			task, at = e.Task, e.At
		}
	}
	return task
}

// stepStarts is when each step was first reached, from the saved events
// (zero when not known).
func stepStarts(evs []events.Event, task string, pr int) [len(workColumns)]time.Time {
	var out [len(workColumns)]time.Time
	first := func(i int, at time.Time) {
		if out[i].IsZero() || at.Before(out[i]) {
			out[i] = at
		}
	}
	for _, e := range evs {
		mine := (task != "" && e.Task == task) || (pr > 0 && e.PR == pr)
		if !mine {
			continue
		}
		switch e.Kind {
		case events.ClaimGranted:
			first(colWorking, e.At)
		case events.PROpened:
			first(colPull, e.At)
		case events.ReviewHandedOut, events.Review:
			first(colReview, e.At)
		case events.MergeCheck:
			if e.Detail == "success" {
				first(colMerging, e.At)
			}
		case events.PRMerged, events.MergeRecorded:
			first(colMerged, e.At)
		}
	}
	return out
}

// taskMerged says whether pull request pr was merged, and closed whether it
// was closed without merging (the newest of opened, reopened and closed is
// a close), from the saved events.
func taskMerged(evs []events.Event, pr int) (merged, closed bool) {
	var last string
	var at time.Time
	for _, e := range evs {
		if e.PR != pr || pr <= 0 {
			continue
		}
		switch e.Kind {
		case events.PRMerged, events.MergeRecorded:
			merged = true
		case events.PROpened, events.PRReopened, events.PRClosed:
			if last == "" || !e.At.Before(at) {
				last, at = e.Kind, e.At
			}
		}
	}
	return merged, !merged && last == events.PRClosed
}

// stepWhen is a step's time in short words: "Mon 09:12 UTC".
func stepWhen(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("Mon 15:04") + " UTC"
}

// taskPill is the page's state pill.
func taskPill(p taskPlace, merged, closed bool) *ui.Pill {
	switch {
	case merged:
		return &ui.Pill{Text: "Merged", Tone: ui.ToneOK}
	case closed:
		return &ui.Pill{Text: "Closed"}
	}
	switch p.State {
	case ui.StateStop:
		return &ui.Pill{Text: "Needs you", Tone: ui.ToneBad}
	case ui.StateHold:
		return &ui.Pill{Text: "Waiting", Tone: ui.ToneWarn}
	case ui.StateNow:
		return &ui.Pill{Text: "Moving", Tone: ui.ToneOK}
	case ui.StateNext:
		if p.Pull != nil {
			return &ui.Pill{Text: "Draft"}
		}
		return &ui.Pill{Text: "Up next"}
	}
	return nil
}

// pullLine is the page's sentence for an open pull request: what its step
// is, and where it stands in it. The step of tests says it waits for them
// only while it does.
func pullLine(p taskPlace) string {
	switch {
	case p.Pull.Phase == stats.PhaseDraft:
		return "Opened on GitHub. Draft: it waits until it is marked ready for review."
	case p.Pull.Phase == stateConflict:
		return "Opened on GitHub. " + sentenceOf(p.Pull.State) + " " + p.Pull.Next
	case p.Step == colPull && p.Pull.Phase != stats.PhaseTests:
		return "Opened on GitHub. " + sentenceOf(p.Note)
	}
	return workColumns[p.Step].Help + " " + sentenceOf(p.Note)
}

// approversNamed is how many people a pull request's page names.
const approversNamed = 5

// mayApprove says who may approve p, which waits for an approval: the
// repository's trusted reviewer accounts, a reviewer agent when one is asked
// for, and the people with write access, but not who opened it. Only from
// what is kept, so the page never waits for the code host; "" when p doesn't
// wait for one, or nobody else can.
func (s *Server) mayApprove(ctx context.Context, repo string, p overviewPull) string {
	agent := p.Phase == stats.PhaseReviewAgent
	if p.Cause != "" || p.YouMerge || p.AllowTask != "" || !agent && p.Phase != stats.PhaseReviewPeople {
		return ""
	}
	// The settings as saved: who may approve doesn't hang on the found
	// entries, and reading those could wait for the code host (#1807).
	cfg, err := s.repoConfigSaved(ctx, repo)
	if err != nil {
		return ""
	}
	policy := cfg.Merge
	var names []string
	add := func(logins []string) {
		for _, l := range logins {
			if !strings.EqualFold(l, p.Opener) && !containsFold(names, l) {
				names = append(names, l)
			}
		}
	}
	people, known := s.approverLogins(withKeptHost(ctx), repo, policy.Reviewers)
	if agent {
		add(policy.Reviewers)
	}
	add(people)
	if more := len(names) - approversNamed; more > 0 {
		names = append(names[:approversNamed:approversNamed], plural(more, "other person", "other people"))
	}
	if agent {
		names = append([]string{"a reviewer agent"}, names...)
	}
	if !known {
		names = append(names, "anyone else with write access")
	}
	if len(names) == 0 {
		return ""
	}
	return upperFirst(wording.OrList(names)) + " can approve it."
}

// sentenceOf is s with a capital first letter and a full stop.
func sentenceOf(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = strings.ToUpper(s[:1]) + s[1:]
	if !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

// taskBackField is the form field that brings a press back to this page.
const taskBackField = "back"

// taskBackPath is the task page a press came from (its back field), made
// again from the parts it names: only a task or pull request page of repo
// itself, never another address. False when the press didn't come from
// one.
func taskBackPath(r *http.Request, repo string) (string, bool) {
	at, task, pr, ok := taskAt(r.PostFormValue(taskBackField))
	switch {
	case !ok || at != repo:
		return "", false
	case pr > 0:
		return whyPRPath(repo, pr), true
	}
	return whyTaskPath(repo, task), true
}

// taskPost is a button that posts to repo's path with the fields given, as
// a whole page, and comes back to the task page at back (as the Work
// board's buttons come back to the board).
func taskPost(back, label, repo, path string, pairs ...string) *ui.Action {
	a := workPost(label, repo, path, pairs...)
	a.Fields[len(a.Fields)-1].Value = back
	return a
}

// failedRuns is what launchers (the server's store) saved about pull
// request pr's failed runs, so its history names the tests or jobs that
// failed (#26). None when the history wasn't read, there is no store for
// them or it can't be read: each failure then reads "Tests failed" as
// before.
func failedRuns(ctx context.Context, launchers LauncherStore, log *slog.Logger, repo string, pr int, read bool) []events.FailedRun {
	st, ok := launchers.(FailedNamesStore)
	if !read || !ok || pr <= 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, whyReadWait)
	defer cancel()
	runs, err := st.FailedRuns(ctx, repo, pr)
	if err != nil {
		log.Warn("task page: reading which tests failed", "repo", repo, "pr", pr, "err", err)
		return nil
	}
	return runs
}

// attachedRow is the task page's one line naming the files attached to
// task (attachments design, "What a person sees"), from the facts saved
// when it was handed out: nil when there are none, nothing is saved, or
// the read fails. Nothing is read from the code host and no file is
// opened.
func attachedRow(ctx context.Context, launchers LauncherStore, log *slog.Logger, repo, task string) *uiRow {
	st, ok := launchers.(attachments.Store)
	if !ok || task == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, whyReadWait)
	defer cancel()
	saved, found, err := st.Attached(ctx, repo, task)
	if err != nil {
		log.Warn("task page: reading the attached files", "repo", repo, "task", task, "err", err)
		return nil
	}
	line := attachments.PageLine(saved.Files, saved.More)
	if !found || line == "" {
		return nil
	}
	return &uiRow{Title: line, Line: attachments.PageNote}
}

// taskPageFor builds the task page of task and/or pull request pr for the
// viewer on r. Only saved data is read.
func (s *Server) taskPageFor(ctx context.Context, r *http.Request, repo, task string, pr int) *whyView {
	v := &whyView{Repo: repo, Task: task, PR: pr, Back: &ui.Action{Label: taskBackLabel, Href: repoPath(repo) + "/tasks"}}
	host := hostInfo(s.Router, repo)
	words := s.wordsOf(repo).Nouns
	since, sinceKnown := HistorySince(s, repo)
	var read func() ([]events.Event, error) // nil: no database
	if s.Why != nil {
		read = func() ([]events.Event, error) { return s.taskEvents(ctx, repo, &v.Task, &v.PR, since) }
	}
	evs := taskHistory(v, sinceKnown, read, s.Log)
	histRead := s.Why != nil && v.Status == nil // read, and read well
	task, pr = v.Task, v.PR
	evs, others := ownEvents(evs, pr)
	v.Self = whyPRPath(repo, pr)
	if task != "" {
		v.Self = whyTaskPath(repo, task)
	}
	v.Story.Events, v.Log = taskStory(why.ForTaskAndPR(evs, task, pr, failedRuns(ctx, s.Launch.Store, s.Log, repo, pr, histRead)...), lastAdded(evs, task), others, host, words)
	v.Work = taskWorkFor(ctx, s, r, repo, task, evs)
	storied := len(v.Story.Events) > 0
	v.Story = v.Story.Fold(taskStoryShown)
	if v.Status == nil && !storied {
		v.Status = &uiStatus{Title: "Nothing saved about it yet", Text: "Mergepace has nothing about it in the last 400 days."}
	}

	merged, closed := taskMerged(evs, pr)
	var undo *undoView
	if pr > 0 && sinceKnown {
		undo = s.undoFacts(repo, pr)
		merged = merged || !undo.Merged.IsZero() || undo.Revert != 0
		closed = closed && !merged
	}

	// Where it is, from Today's cards as kept: never a wait for a read.
	var d liveData
	var place taskPlace
	prClosed, closedLine := closed, ""
	if s.Router != nil {
		res, has := todaySnap.entryFor(s, r, repo)
		if has && !res.unreadable {
			d = res.d
			d.Limit = ""
			s.liveForViewer(ctx, r, &d)
			place = placeTask(d, task, pr, s.Now())
			if closed {
				// A closed pull request is no step: the cards as kept may
				// still hold it. Where the task is now (on the list or
				// worked on) is what the page says, with one line about
				// the pull request.
				place = placeTask(withoutPull(d, pr), task, 0, s.Now())
				if place.Found {
					closed = false
					closedLine = "Its " + words.Change + " " + words.ChangeRef(pr) + " was closed without merging."
				} else {
					place = taskPlace{Title: place.Title}
				}
			}
			v.Updated = savedUpdated(res)
			// A finished read of the history and of the board that found
			// nothing: the number is unknown (the page answers 404).
			v.Unknown = histRead && !storied && !place.Found && v.Work == nil
		} else if !merged && !closed {
			v.Loading = true
		}
	}

	if v.Work != nil && !place.Found && !merged && !closed && !prClosed && !v.Work.since.IsZero() {
		// On the list, and not in the cards yet.
		place = taskPlace{Found: true, Step: colUpNext, State: ui.StateNext, Title: v.Work.title,
			Note: "Just added, " + agoText(s.Now().Sub(v.Work.since)) + ": an agent gets it in its turn"}
		if d.Paused {
			place.State, place.Note = ui.StateHold, "Just added, "+agoText(s.Now().Sub(v.Work.since))+". "+pausedNote
		}
	}

	if merged {
		place.State = ui.StateDone
	}
	v.Steps = taskSteps(host, place, stepStarts(evs, task, pr), merged, s.Now())

	// The head: title, one sentence, the pill, Follow.
	if place.Pull != nil && pr == 0 {
		pr, v.PR = place.Pull.Number, place.Pull.Number // the cards link them
	}
	if v.Work != nil && place.Title == "" {
		place.Title = v.Work.title
	}
	v.Title = taskTitle(task, pr, place, evs, d.Merges)
	var kicker []string
	if task != "" {
		kicker = append(kicker, "Task "+task)
	} else {
		kicker = append(kicker, "Task")
	}
	if pr > 0 {
		kicker = append(kicker, upperFirst(words.Change)+" "+words.ChangeRef(pr))
	}
	v.Kicker = strings.Join(kicker, " · ")
	line := taskHeadLine(host, &place, merged, closed, v.Loading, func(p overviewPull) (string, string) {
		ans, _, ok := s.keptDecision(repo, p.Number)
		return s.mayApprove(ctx, repo, p), heldForReview(p, ans, ok)
	})
	if closedLine != "" {
		line = strings.TrimSpace(line + " " + closedLine)
	}
	v.Head = ui.PageHead{Title: v.Title, Line: line}
	v.Pill = taskPill(place, merged, closed)
	if pr > 0 && !v.Unknown {
		_, person := s.notifyPerson(r)
		v.Follow = taskFollow(repo, v.Self, pr, merged || prClosed, person != 0, person != 0 && s.followedIn(r, repo)[pr])
	}

	if !merged && !closed {
		v.Stop = taskStopFor(ctx, s, r, d, place, v)
		v.Quiet = route.TaskQuietLine(ctx, routerLeases(s.Router), workerSignerOf(s.Launch.Store), repo, v.Task, s.started, s.Now())
	}
	if r.URL.Query().Get("stopped") == "1" {
		v.Stopped = stoppedNotice
	}

	// The one action needed.
	v.Action = s.taskActionFor(r, d, place, v, undo, merged)
	if !merged && !prClosed && pr > 0 && v.Action == nil {
		v.UndoLater = inWordsOf(host, taskUndoLater)
	}

	if !merged && !prClosed && pr > 0 {
		v.AgentChecks = agentChecksOn(ctx, s, r, repo, pr)
	}
	if pr > 0 {
		var reading bool
		if v.MustRead, reading = whatWasRead(ctx, s, repo, task, pr); reading {
			v.Loading = true
		}
	}

	v.Facts = engineerFacts(place, v.Work, undo, task, pr, words)
	v.HostLink = taskHostLink(s, repo, task, pr, place)
	if task != "" && s.Router != nil && s.Router.TaskTexts != nil && s.GitHub != nil && issueOf(task) > 0 {
		v.HeldPart = whyTaskPath(repo, task) + "/held"
	}
	v.TaskHref = whyTaskPath(repo, task)
	v.Errors = taskErrorsFor(ctx, s.TaskHooks, s.Log, s.ownList(), repo, task, s.Now())
	v.StartNow = startNowFor(s, ctx, r, repo, task, v.Errors)
	v.Attached = attachedRow(ctx, s.Launch.Store, s.Log, repo, task)
	return v
}

// taskHeadLine is the page's one sentence under its title: merged, closed,
// the question, where it is (for a pull request, what it waits for and why it
// is held for a review), or that it is still being read. It notes on place
// who may approve it, for the action: review gives, for its pull request,
// who may approve it and why it is held for a review ("" for none).
func taskHeadLine(host *codehost.Info, place *taskPlace, merged, closed, loading bool, review func(overviewPull) (approvers, held string)) string {
	switch {
	case merged:
		return "Merged: it is on main."
	case closed:
		return "Closed without merging."
	case place.Ask != nil:
		return taskAskLine
	case place.Found:
		if place.Pull == nil {
			return sentenceOf(place.Note)
		}
		who, held := review(*place.Pull)
		if who != "" {
			place.Note, place.Approvers = "it needs an approval", who
			place.Pull.State = "Needs an approval" // placeTask's own copy
		}
		return strings.TrimSpace(inWordsOf(host, pullLine(*place)) + " " + held)
	case loading:
		return taskReading
	}
	return taskNoNews
}

// taskFollow is Follow, or Following ✓, for a person who gets notifications:
// only Following ✓ once pull request pr is done (merged or closed). nil for
// anyone else (person false). following: the viewer follows pr already.
func taskFollow(repo, self string, pr int, done, person, following bool) *ui.Action {
	switch {
	case !person:
	case following:
		a := taskPost(self, "Following ✓", repo, "/unfollow", "pr", strconv.Itoa(pr))
		a.Aria = "Stop following #" + strconv.Itoa(pr)
		return a
	case !done:
		a := taskPost(self, "Follow", repo, "/follow", "pr", strconv.Itoa(pr))
		a.Aria = "Follow #" + strconv.Itoa(pr) + ": get a notification on each change"
		return a
	}
	return nil
}

// taskHistory reads the saved events of v's task and pull request (linking
// the one not given, taskEvents) with read, and says on v why it can't
// when it can't: no database (read nil), the history's start not known yet,
// or a read that failed.
func taskHistory(v *whyView, sinceKnown bool, read func() ([]events.Event, error), log *slog.Logger) []events.Event {
	switch {
	case read == nil:
		v.Status = &uiStatus{Tone: toneWarn, Title: "Can't show its history yet", Text: "Mergepace keeps no history without a database. Set one up, then come back."}
	case !sinceKnown:
		v.Loading = true
		v.Status = &uiStatus{Title: "Reading its history…", Text: historyReading}
	default:
		task, pr := v.Task, v.PR
		got, err := read()
		if err != nil {
			log.Warn("task page: reading the events", "repo", v.Repo, "task", task, "pr", pr, "err", err)
			v.Status = &uiStatus{Tone: toneWarn, Title: "Couldn't read its history", Text: "Mergepace couldn't read what it saved. Reload the page in a minute."}
		}
		return got
	}
	return nil
}

// taskStory is "What happened" and the raw log, from the history's lines,
// the event that put the task on Mergepace's list (added, may be nil) and
// one line for each other pull request of the same task (others).
func taskStory(lines []why.Line, added *events.Event, others []events.Event, host *codehost.Info, words codehost.Nouns) (story []ui.Event, log []uiRow) {
	for _, l := range lines {
		l.Title, l.Reason = stepInWordsOf(host, l.Title), stepInWordsOf(host, l.Reason)
		state := ui.StateDone
		if l.Waits {
			state = ui.StateHold
		}
		story = append(story, ui.Event{When: stepWhen(l.At), At: l.At, What: l.Title, Why: l.Reason, State: state})
		log = append(log, uiRow{Title: l.Title, LineHTML: whyLine(l)})
	}
	if added != nil {
		story = slices.Insert(story, 0, ui.Event{When: stepWhen(added.At), At: added.At, What: "Added to Mergepace's list", Why: "By " + cmpOr(shownName(added.Agent), "someone") + ".", State: ui.StateDone})
	}
	return withOthers(story, others, words), log
}

// taskSteps is the page's step track: every step done once merged, the
// step it is at from the cards, else the steps its saved events reached
// (starts), with each step's time.
func taskSteps(host *codehost.Info, place taskPlace, starts [len(workColumns)]time.Time, merged bool, now time.Time) (track ui.StepTrack) {
	labels := taskStepLabels(host)
	switch {
	case merged:
		track = ui.NewStepTrack(labels, len(labels), false)
	case place.Found:
		track = ui.NewStepTrack(labels, place.Step, place.State == ui.StateStop)
		track.Steps[place.Step].State, track.Steps[place.Step].Here = place.State, true
	default:
		reached := -1
		for i, t := range starts {
			if !t.IsZero() {
				reached = i
			}
		}
		track = ui.NewStepTrack(labels, reached+1, false)
		if reached+1 < len(labels) {
			track.Steps[reached+1].State = ui.StateNext
		}
	}
	for i := range track.Steps {
		st := &track.Steps[i]
		switch {
		case st.State == ui.StateDone:
			st.When, st.At = stepWhen(starts[i]), starts[i]
		case place.Found && i == place.Step:
			since := place.Since
			if since.IsZero() {
				since = starts[i]
			}
			if !since.IsZero() {
				lasted := now.Sub(since)
				st.When = workFor(lasted)
				if lasted >= time.Minute {
					st.When = "for " + st.When
				}
			}
		}
	}
	var said []string
	for _, st := range track.Steps {
		word := ui.StateWord(st.State)
		if st.Here && st.State == ui.StateNext {
			word = "where it is now"
		}
		said = append(said, st.Label+" "+word)
	}
	track.Label = "Steps: " + strings.Join(said, ", ") + "."
	return track
}

// engineerFacts are the lines of the "For engineers" fold.
func engineerFacts(place taskPlace, work *taskWork, undo *undoView, task string, pr int, words codehost.Nouns) (facts []taskFact) {
	if task != "" {
		facts = append(facts, taskFact{Name: "Task", Value: task})
	}
	if pr > 0 {
		facts = append(facts, taskFact{Name: upperFirst(words.Change), Value: words.ChangeRef(pr)})
	}
	if len(place.Files) > 0 && work == nil {
		facts = append(facts, taskFact{Name: "Files", Value: strings.Join(place.Files, ", ")})
	}
	if len(place.Held) > 0 {
		facts = append(facts, taskFact{Name: "Folder held", Value: strings.Join(place.Held, ", ")})
	}
	if place.Agent != "" {
		facts = append(facts, taskFact{Name: "Agent", Value: place.Agent})
	}
	if p := place.Pull; p != nil {
		checks := cmpOr(p.State, "not checked yet")
		if p.Facts != "" {
			checks += " · " + p.Facts
		}
		facts = append(facts, taskFact{Name: "Checks", Value: checks})
		for _, c := range p.Checklist {
			facts = append(facts, taskFact{Name: "Checklist", Value: c})
		}
	}
	if undo != nil && undo.Rule != "" {
		facts = append(facts, taskFact{Name: "Merged under", Value: undo.Rule})
	}
	return facts
}

// taskHostLink is "Open on GitHub" (the code host's own name) for the pull
// request or the task's issue, or "Open its page" for a task elsewhere; nil
// for none.
func taskHostLink(s *Server, repo, task string, pr int, place taskPlace) *ui.Action {
	title := s.wordsOf(repo).Title // "Open on GitLab", never GitHub, for a repository there
	switch {
	case pr > 0:
		return &ui.Action{Label: "Open on " + title, Href: cmpOr(func() string {
			if place.Pull != nil {
				return place.Pull.Link
			}
			return ""
		}(), pullURL(linksOf(s), repo, pr))}
	case issueOf(task) > 0:
		return &ui.Action{Label: "Open on " + title, Href: cmpOr(place.Link, issueURL(linksOf(s), repo, issueOf(task)))}
	case strings.HasPrefix(place.Link, "https://"):
		return &ui.Action{Label: "Open its page", Href: place.Link}
	}
	return nil
}

// taskTitle is what a task's page and panel are called: the task's own title or
// its pull request's, from the cards or the title saved with an event; else words that say none is known.
func taskTitle(task string, pr int, p taskPlace, evs []events.Event, merges []mergeSeen) string {
	pull := "PR #" + strconv.Itoa(pr)
	ref := cmpOr(task, pull)
	titles := []string{p.Title}
	if p.Pull != nil {
		titles = append(titles, p.Pull.Title)
	}
	if p.Ask != nil {
		titles = append(titles, p.Ask.Title)
	}
	if p.SetAside != nil {
		titles = append(titles, p.SetAside.Title)
	}
	if p.Queued != nil {
		titles = append(titles, p.Queued.Title)
	}
	for _, e := range evs {
		switch {
		case e.Title != "" && pr > 0 && e.PR == pr:
			titles = append(titles, e.Title) // the delivery's title, as saved with the event
		case (e.Kind == events.TaskAdded || e.Kind == events.TaskChanged) && task != "" && e.Task == task:
			titles = append(titles, squashSpace(e.Detail)) // Mergepace's own list keeps the title there
		}
	}
	for _, m := range merges {
		if m.PR == pr {
			titles = append(titles, m.Title)
		}
	}
	for _, t := range titles {
		if t = todayline.Titled(todayline.Titled(t, ref), pull); t != "" {
			return t
		}
	}
	return todayline.TaskTitle("", ref)
}

// taskActionFor is the one action the page asks for, nil when none: the
// question's answers, Allow, Hand out again, a review by people, or Undo
// this merge once merged. Each button posts to its own handler, which
// checks again; only people who may press it see it.
func (s *Server) taskActionFor(r *http.Request, d liveData, p taskPlace, v *whyView, undo *undoView, merged bool) *taskAction {
	repo := v.Repo
	q := r.URL.Query()
	switch {
	case merged && undo != nil:
		switch {
		case undo.Revert != 0:
			n := undo.Ref(undo.Revert)
			return &taskAction{Title: "Undone", Line: "Undone: " + n + " reverts it. Mergepace asked " + undo.Host + " to undo " + undo.Ref(v.PR) + "; the revert goes through the merge rules like any change.",
				Buttons: []*ui.Action{{Label: "Open " + n + " on " + undo.Host, Href: pullURL(linksOf(s), repo, undo.Revert)}}}
		case undo.Refused == "":
			if may, _, _ := s.pageAccess(r.Context(), r, repo, false); may {
				if q.Get("undo") == "1" {
					// Asked here, where it was pressed: one page, not a second one with the same card.
					return &taskAction{Title: "Undo " + undo.Ref(v.PR) + "?", Line: inWordsOf(hostInfo(s.Router, repo), taskUndoLine),
						Buttons: []*ui.Action{
							{Label: "Undo this merge", Post: undoMergePath(repo, v.PR), Plain: true, Danger: true},
							{Label: "Cancel", Href: v.Self}}}
				}
				return &taskAction{Title: "Undo this merge", Line: inWordsOf(hostInfo(s.Router, repo), taskUndoLine),
					Buttons: []*ui.Action{{Label: "Undo this merge", Href: v.Self + "?undo=1#task-action", Danger: true}}}
			}
		}
		return nil
	case p.Ask != nil:
		a := &taskAction{Ask: true, Title: taskAskTitle, Words: questionWords(*p.Ask)}
		if d.CanAnswer {
			for _, b := range d.answerButtons(*p.Ask) {
				b.Target, b.Swap, b.Plain = "", "", true
				b.Fields = append(b.Fields, ui.Field{Name: taskBackField, Value: v.Self})
				a.Buttons = append(a.Buttons, b)
			}
		}
		if link := cmpOr(p.Ask.Link, p.Link); strings.HasPrefix(link, "https://") {
			a.Own = &ui.Action{Label: taskOwnAnswer, Href: link}
		} else if n := issueOf(v.Task); n > 0 {
			a.Own = &ui.Action{Label: taskOwnAnswer, Href: issueURL(linksOf(s), repo, n)}
		}
		switch {
		case q.Get("answered") == "1":
			a.Note = &uiNotice{Tone: toneOK, Text: taskSent}
		case q.Get("done") == "answer":
			a.Note = s.answerDoneNotice(repo, q)
		}
		return a
	case p.Queued != nil && p.Queued.WaitsFor == route.NeedsPersonWaits:
		a := &taskAction{Ask: true, Title: "Waits for you to allow it", Line: "Mergepace holds it for a person before an agent gets it."}
		if p.Queued.PR > 0 {
			a.Line = heldInWorkLine(p.HeldWhy, p.Queued.PR)
		}
		if d.CanAllow {
			b := taskPost(v.Self, "Allow", repo, "/tasks/allow", "task", p.Queued.Ref)
			b.Primary = true
			a.Buttons = []*ui.Action{b}
		} else if d.AllowNote != "" {
			a.Line += " " + d.AllowNote
		}
		return a
	case p.SetAside != nil || (p.Queued != nil && (p.Queued.WaitsFor == route.ReviewRoundsWaits || p.Queued.WaitsFor == route.GivenBackWaits)):
		line := p.Note
		if p.SetAside != nil {
			line = cmpOr(p.SetAside.Reason, p.SetAside.Why)
		}
		a := &taskAction{Ask: true, Title: "Set to one side", Line: sentenceOf(line)}
		if d.CanHandOut {
			b := taskPost(v.Self, "Hand out again", repo, "/tasks/hand-out-again", "task", v.Task)
			b.Primary = true
			a.Buttons = []*ui.Action{b}
		}
		return a
	case p.Pull != nil && p.Pull.AllowTask != "":
		a := &taskAction{Ask: true, Title: "Waits for you to allow its task", Line: sentenceOf(p.Pull.Facts), Fold: approverFold(p.Pull.Summary)}
		if d.CanAllow {
			b := taskPost(v.Self, "Allow", repo, "/tasks/allow", "task", p.Pull.AllowTask, "pr", strconv.Itoa(v.PR))
			b.Primary = true
			a.Buttons = []*ui.Action{b}
		} else if d.AllowNote != "" {
			a.Line += " " + d.AllowNote
		}
		return a
	case p.Pull != nil && p.Pull.Cause != "":
		return p.Pull.causeAction(repo)
	case p.Pull != nil && p.Pull.Unclaimed:
		return turnAction("Waits for you to merge it", *p.Pull)
	case p.Pull != nil && p.Pull.Phase == stats.PhaseChangesAsked:
		ans, _, _ := s.keptDecision(repo, v.PR)
		return changesAskedAction(*p.Pull, ans, s.wordsOf(repo).Title)
	case p.Pull != nil && p.Pull.Turn.Who == whoseturn.Author:
		return withStartAgain(turnAction("Waits for its author", *p.Pull), d, repo, v.Self, v.PR)
	case p.Pull != nil && p.Approvers != "":
		a := &taskAction{Ask: p.State == ui.StateStop, Title: sentenceOf(cmpOr(p.Pull.Needs, p.Note)), Line: strings.TrimSpace(p.Approvers + " " + sentenceOf(p.Pull.Facts)), Fold: approverFold(p.Pull.Summary)}
		if p.Pull.Link != "" {
			a.Buttons = []*ui.Action{{Label: "Approve on " + s.wordsOf(repo).Title, Href: p.Pull.Link}}
		}
		return a
	case p.Pull != nil && p.State == ui.StateStop:
		a := &taskAction{Ask: true, Title: sentenceOf(cmpOr(p.Pull.Needs, p.Note)), Line: sentenceOf(p.Pull.Facts), Fold: approverFold(p.Pull.Summary)}
		if p.Pull.Link != "" {
			a.Buttons = []*ui.Action{{Label: "Review it on " + s.wordsOf(repo).Title, Href: p.Pull.Link}}
		}
		return a
	}
	return nil
}

// validTaskID says whether id may be a task's reference on its page.
func validTaskID(id string) bool {
	return id != "" && len(id) <= whyTaskMax && utf8.ValidString(id) && !strings.ContainsFunc(id, func(c rune) bool { return c < ' ' || c == 0x7f })
}

// historyReading is what a page says while the repository's creation time
// isn't kept yet (#346).
const historyReading = "Mergepace is still reading when this repository was created, so it shows no history yet. This page checks again in a few seconds."

// errorStarter is what Start now needs of the task webhook's store: whether
// an error task waits for another one's fix now (from the saved waits), and
// ending that wait (apperrors.Maker, wired in cmd/mergepace/wire.go).
type errorStarter interface {
	Waiting(ctx context.Context, repo, ref string) (bool, error)
	StartNow(ctx context.Context, repo, ref string) (started bool, err error)
}

// whyStart is the task page's Start now: Button says whether to show it
// (the task waits and the viewer may press it); Result and Error answer a
// press.
type whyStart struct {
	Button bool
	Result string
	Error  string
}

// startNowFor is the Start now part of an error task's page, nil when
// there is nothing to show. It reads saved data and the cached permission
// only; the press asks the git host fresh.
func startNowFor(s *Server, ctx context.Context, r *http.Request, repo, task string, e *stats.ErrorTask) *whyStart {
	st, _ := s.TaskHooks.(errorStarter)
	if st == nil || e == nil || s.Auth == nil || !strings.HasPrefix(task, apperrors.RefPrefix) {
		return nil
	}
	waiting, err := st.Waiting(ctx, repo, task)
	if err != nil {
		s.Log.Warn("start now: reading whether a task waits", "repo", repo, "task", task, "err", err)
		return nil
	}
	if !waiting {
		e.Waits = "" // the line outlives the wait in the task's text
		return nil
	}
	if may, _, _ := s.pageAccess(ctx, r, repo, false); !may {
		return nil
	}
	return &whyStart{Button: true}
}

// taskStartNow answers POST /r/{owner}/{name}/task/{id} with start=1: Start
// now. Only a person on the pages, signed in, with write access asked
// fresh; a second press finds no wait and changes nothing. false when the
// form isn't a Start now (Accept's).
func taskStartNow(s *Server, w http.ResponseWriter, r *http.Request, repo, id string) bool {
	if err := r.ParseForm(); err != nil || r.PostFormValue("start") == "" {
		return false
	}
	ctx := r.Context()
	answer := func(res, msg string, code int) {
		v := s.taskPageFor(ctx, r, repo, id, 0)
		v.StartNow = &whyStart{Result: res, Error: msg}
		s.renderWhyCode(w, r, repo, v, code)
	}
	st, _ := s.TaskHooks.(errorStarter)
	switch {
	case st == nil || !strings.HasPrefix(id, apperrors.RefPrefix):
		answer("", id+" doesn't wait for another task, so there is nothing to start.", http.StatusBadRequest)
		return true
	case s.Auth == nil:
		answer("", "Start now needs sign-in with GitHub, which this server doesn't use. Ask for the error to be seen again, or wait 7 days.", http.StatusForbidden)
		return true
	}
	may, who, problem := s.pageAccess(ctx, r, repo, true)
	switch {
	case problem != "":
		answer("", problem, http.StatusServiceUnavailable)
		return true
	case !may || who == "":
		answer("", "Only people with write access to "+repo+" can start it. Ask someone who has it.", http.StatusForbidden)
		return true
	}
	started, err := st.StartNow(ctx, repo, id)
	switch {
	case err != nil:
		s.Log.Warn("start now: ending a task's wait", "repo", repo, "task", id, "err", err)
		answer("", "Mergepace couldn't start "+id+" just now, so nothing changed. Try again in a minute.", http.StatusServiceUnavailable)
	case !started:
		answer("It isn't waiting any more, so nothing changed.", "", http.StatusOK)
	default:
		s.Log.Info("start now: a task that waited for another's fix", "repo", repo, "task", id, "by", who)
		if wait, follow := s.Router.Changed(repo, route.Change{Tasks: true, Follow: true}); follow {
			s.kickAfter(ctx, repo, wait)
		}
		answer("Started: Mergepace hands "+id+" out now.", "", http.StatusOK)
	}
	return true
}

// mustReadOn are the lines of what an agent read for pull request pr, as
// its latest check kept them (keepMustRead): "✓ Read: Database guide
// 4f2a91c", or what is missing. They come from saved facts and memory, never
// a read of another service, and say nothing about whether the text was
// followed. nil when the check kept none.
func mustReadOn(s *Server, repo string, pr int) []string {
	s.mu.Lock()
	m := s.merges[rulesFactsKey(repo, pr)]
	s.mu.Unlock()
	if m == nil {
		return nil
	}
	select {
	case <-m.done:
	default:
		return nil
	}
	if m.err != nil || m.ans.Head == "" {
		return nil
	}
	var out []string
	for _, l := range keptMustReadLines(s, repo, pr, m.ans.Head) {
		out = append(out, strings.TrimLeft(mustReadLineText(l), "· "))
	}
	return out
}

// "What its agent read" on a pull request's page
// (docs/design/mustread/README.md, "What a person sees"). While the lines
// of its last check are kept in memory, the page shows those. After a
// restart, and once it has merged, none are: the page then lists the saved
// receipts of its task (store.ReferenceReceipt). A receipt shows only that
// a text was received, so nothing here says that one is missing: only a
// check says that.
//
// The page never waits for another service. Which documents it may name
// depends on facts about the repository (its ID, its owner, whether it is
// private) that are kept from earlier reads. While they aren't, one read
// behind the page gets them, and the page asks again.

// factsAgain is how long after a read behind a page the next may start, so
// a page left open while the code host is down doesn't ask it over and over.
const factsAgain = time.Minute

// factRead is a repository's last read behind a page (factsBehind).
type factRead struct {
	at      time.Time
	running bool
}

// whatWasRead are the lines of "What its agent read" for pull request pr of
// task: its last check's, or else its saved receipts'. reading is true
// while the facts they depend on are being read behind the page.
func whatWasRead(ctx context.Context, s *Server, repo, task string, pr int) (lines []string, reading bool) {
	if kept := mustReadOn(s, repo, pr); len(kept) > 0 || task == "" {
		return kept, false
	}
	st, ok := s.Launch.Store.(MustReadReceiptStore)
	if !ok {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, whyReadWait)
	defer cancel()
	got, err := st.ReferenceReceipts(ctx, repo, mustReadUsedBy(task))
	if err != nil {
		s.Log.Warn("task page: reading what its agent received", "repo", repo, "task", task, "err", err)
		return nil, false
	}
	if len(got) == 0 {
		return nil, false
	}
	refs, known := keptRefs(ctx, s, repo)
	db, _ := s.Launch.Store.(MustReadStore)
	m := mustReader{db: db, log: s.Log, now: s.Now}
	cands, _ := m.cands(ctx, repo, mustReadUsedBy(task), refs)
	lines = receiptLines(cands, refs, got)
	return lines, !known && factsBehind(s, repo)
}

// receiptLines is one "✓ Read:" line for each of cands (the must-read
// references in force) that got has a receipt of, higher levels first, as
// a check lists them. A reference received at more than one version shows
// the one its task keeps, or else the newest it received.
func receiptLines(cands []mustReadCand, refs []servedRef, got []store.ReferenceReceipt) []string {
	versions := map[int64][]string{}
	for _, r := range got {
		versions[r.ReferenceID] = append(versions[r.ReferenceID], r.Version)
	}
	listed := map[int64]agentrules.Reference{}
	for _, r := range refs {
		listed[r.out.ID] = r.ref
	}
	cands = slices.Clone(cands)
	slices.SortStableFunc(cands, func(a, b mustReadCand) int {
		return cmp.Or(cmp.Compare(a.ref.Level, b.ref.Level), strings.Compare(a.ref.Name, b.ref.Name), strings.Compare(a.ref.ID, b.ref.ID))
	})
	var out []string
	for _, c := range cands {
		vs := versions[c.id]
		if len(vs) == 0 {
			continue
		}
		line := &mustReadLine{Version: vs[len(vs)-1]}
		if slices.Contains(vs, c.ref.Version) {
			line.Version, line.Part = c.ref.Version, cutWhenRead(listed[c.id], c.text)
		}
		out = append(out, mustReadLineText(principleResult{
			Rule: agentrules.Rule{Title: c.title}, Result: principles.Result{Outcome: principles.Pass}, MustRead: line,
		}))
	}
	return out
}

// keptRefs are the references in force for repo (servedWhen) from what is
// saved and kept alone: the code host is never read. known is false while
// the repository's own facts aren't kept: then only what needs none of them
// is listed (fail closed).
func keptRefs(ctx context.Context, s *Server, repo string) (refs []servedRef, known bool) {
	ctx = keptIDsOnly(ctx)
	repo = strings.ToLower(strings.TrimSpace(repo))
	q := s.queue()
	q.mu.Lock()
	v, found := q.visible[repo]
	q.mu.Unlock()
	found = found && s.Now().Sub(v.at) < visibilityTTL
	owner := func() (int64, bool) { return v.ownerID, found && v.ownerID > 0 }
	private := func() (bool, bool) { return v.private, found }
	refs, _ = servedWhen(ctx, s, repo, owner, private, s.referenceLevels(ctx, repo, owner))
	rid := s.readRepoID(ctx, repo)
	return refs, found && v.ownerID > 0 && (!rid.byID || rid.id != "")
}

// factsBehind reads, behind the page, what keptRefs needs of repo from the
// code host, one read at a time for each repository and at most one each
// factsAgain, and says whether one is running now. A repository on another
// code host has no such read: what isn't public is never served for it.
func factsBehind(s *Server, repo string) bool {
	if s.GitHub == nil || s.RepoIDs == nil || hostInfo(s.Router, repo) != nil {
		return false
	}
	repo = strings.ToLower(strings.TrimSpace(repo))
	now := s.Now()
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	last, ok := q.factReads[repo]
	if last.running || ok && now.Sub(last.at) < factsAgain {
		return last.running
	}
	if q.factReads == nil || !ok && len(q.factReads) >= visibilityMost {
		q.factReads = map[string]factRead{}
	}
	q.factReads[repo] = factRead{at: now, running: true}
	s.goBackground("task page: the repository's facts", func() {
		defer func() {
			q.mu.Lock()
			q.factReads[repo] = factRead{at: s.Now()}
			q.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), pageWait(levelsReadWait))
		defer cancel()
		refsInForce(ctx, s, repo)
		s.repoVisibilityOf(ctx, repo, true) // also when no reference asked for the owner
	})
	return true
}

// ownEvents are the events of evs that are about pull request pr, or about
// its task and no other pull request (#1807): what another pull request of
// the same task did isn't this one's history. others are those other pull
// requests' events. With no pull request (pr 0) every event is its own.
func ownEvents(evs []events.Event, pr int) (own, others []events.Event) {
	if pr <= 0 {
		return evs, nil
	}
	for _, e := range evs {
		if e.PR > 0 && e.PR != pr && !(e.Kind == events.PRReverts && e.Detail == strconv.Itoa(pr)) {
			others = append(others, e)
			continue
		}
		own = append(own, e)
	}
	return own, others
}

// withOthers adds to story one line for each other pull request of the same
// task (ownEvents' others), at its newest event: "#40 did this task and
// merged." Oldest first, as the story is.
func withOthers(story []ui.Event, others []events.Event, words codehost.Nouns) []ui.Event {
	if len(others) == 0 {
		return story
	}
	var order []int
	last := map[int]time.Time{}
	for _, e := range others {
		if _, seen := last[e.PR]; !seen {
			order = append(order, e.PR)
		}
		if e.At.After(last[e.PR]) {
			last[e.PR] = e.At
		}
	}
	for _, n := range order {
		merged, closed := taskMerged(others, n)
		what := words.ChangeRef(n) + " is also open for this task."
		switch {
		case merged:
			what = words.ChangeRef(n) + " did this task and merged."
		case closed:
			what = words.ChangeRef(n) + " was closed without merging."
		}
		at := last[n]
		story = append(story, ui.Event{When: stepWhen(at), At: at, What: what, State: ui.StateDone})
	}
	slices.SortStableFunc(story, func(a, b ui.Event) int { return a.At.Compare(b.At) })
	return story
}

// withoutPull is d with pull request pr taken out of its cards: a closed one
// the cards as kept may still hold is no step and asks for nothing (#1807).
func withoutPull(d liveData, pr int) liveData {
	d.Over.Pulls = slices.DeleteFunc(slices.Clone(d.Over.Pulls), func(o overviewPull) bool { return o.Number == pr })
	return d
}

// heldForReview is why pull request p waits for a review, naming the file
// or the rule (mergerule.HeldWhy), as saved with its kept decision (#1807):
// "" when it waits for no review or nothing is kept (ok false). Nothing is
// read.
func heldForReview(p overviewPull, ans mergeAnswer, ok bool) string {
	if p.Phase != stats.PhaseReviewAgent && p.Phase != stats.PhaseReviewPeople {
		return ""
	}
	if !ok || ans.Allowed {
		return ""
	}
	return ans.Held
}

// changesAskedNext is who is at a pull request a reviewer asked changes on,
// from its row's sentence: an agent, or what holds the fix (who acts then).
func changesAskedNext(p overviewPull) string {
	switch {
	case p.Turn.Who == whoseturn.Author:
		return "No agent is coming, so it waits for its author."
	case p.Next == "" || p.Next == overviewNext(stats.PhaseChangesAsked, mergeAnswer{}, "", false):
		return "An agent fixes it next."
	}
	return sentenceOf(p.Next)
}

// changesAskedAction is the card of a pull request a reviewer asked changes
// on (#1807): the first line of what they asked, as saved with the verdict
// (ans: its kept decision, zero when none), marked as their words, who is at
// it, and a link to the review on the code host (title: its name). Nothing
// is read.
func changesAskedAction(p overviewPull, ans mergeAnswer, title string) *taskAction {
	a := &taskAction{Title: "Changes asked", Line: "A reviewer asked for changes. " + changesAskedNext(p), Ask: p.Turn.NeedsYou}
	if ans.changesAsked && ans.changesAskedLine != "" {
		a.Title, a.Words, a.Line = "The reviewer asks", ans.changesAskedLine, changesAskedNext(p)
	}
	if strings.HasPrefix(p.Link, "https://") {
		a.Own = &ui.Action{Label: "Read the review on " + title, Href: p.Link}
	}
	return a
}

// turnAction is the card of a pull request that waits for a person by
// whoseturn's answer: green but naming no task (Mergepace doesn't merge it),
// or failing tests or changes asked with no agent coming (its author's turn).
func turnAction(title string, p overviewPull) *taskAction {
	a := &taskAction{Ask: true, Title: title, Line: p.Turn.Words}
	if strings.HasPrefix(p.Link, "https://") {
		a.Buttons = []*ui.Action{{Label: p.Turn.Action, Href: p.Link, Primary: true}}
	}
	return a
}
