package web

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/livepage"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/todayline"
	"github.com/mergepace/mergepace/internal/web/livepublic"
	"github.com/mergepace/mergepace/internal/web/snap"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/wording"
)

// Right now on Today (docs/design/app, "Today: needs you, then the line"):
// the line to main, worked out by internal/todayline from Today's saved
// cards. Its part, /r/<repo>/junction (the address it had as the live
// junction, #190, which open pages still ask), asks again when the
// repository's event stream (changed.go) says something changed, and swaps
// only itself; it never reads the git host: the cards are read again behind
// it, after Mergepace's own events (eventChanged).

// mergesKept is how far back the cards keep merges: a day in any time zone,
// and the time the cards may be old.
const mergesKept = 30 * time.Hour

// mergeSeen is a merge as the cards save it.
type mergeSeen struct {
	PR    int
	At    time.Time
	Title string
}

// mergesSeen is repo's merges of the last mergesKept and the newest three
// before them that are still in memory, newest first: from the events
// saved in the database (usage, when it keeps them) and the ones in log,
// never the git host. known is false when neither reaches back that far,
// so a count would be too low.
func mergesSeen(ctx context.Context, log *events.Log, usage any, repo string, now time.Time) (out []mergeSeen, known bool) {
	since := now.Add(-mergesKept)
	var evs []events.Event
	if x, _ := usage.(MainEventReader); x != nil {
		saved, err := x.MainEvents(ctx, repo, since, now)
		evs, known = saved, err == nil
	}
	if log != nil {
		recent := log.Recent(repo, events.KeepPerRepo)
		// The newest events only: on a busy repository they can start today.
		known = known || len(recent) < events.KeepPerRepo || recent[len(recent)-1].At.Before(since)
		evs = append(slices.Clone(evs), recent...)
	}
	for i, m := range todayline.Newest(mergesOf(evs), now) {
		if i >= 3 && m.At.Before(since) {
			break
		}
		out = append(out, mergeSeen(m))
	}
	return out, known
}

// mergesOf is the merges among evs.
func mergesOf(evs []events.Event) (out []todayline.Merge) {
	for _, e := range evs {
		if e.Kind == events.PRMerged {
			out = append(out, todayline.Merge{PR: e.PR, At: e.At, Title: e.Title})
		}
	}
	return out
}

// linePull is pull request p as the line and the Work board place it: the
// one decision both pages show.
func (d liveData) linePull(p overviewPull) todayline.Pull {
	out := todayline.Pull{Number: p.Number, Title: p.Title, Href: whyPRPath(d.Repo, p.Number), Who: p.Opener, Phase: p.Phase, YouMerge: p.YouMerge,
		// Ready, but its merge is held back (pullStateWords), or all merging waits.
		Held:    d.Brake != nil || d.Paused || p.Phase == stats.PhaseReady && !p.YouMerge && p.State != "" && p.State != overviewLabel[stats.PhaseReady] && !onlyWaitsForTrain(p.State),
		InTrain: slices.ContainsFunc(d.Trains, func(t trainView) bool { return slices.Contains(t.PRs, p.Number) })}
	if p.Phase == stateConflict {
		out.Phase = todayline.PhaseConflict
	}
	if p.ByAgent {
		out.Who = "Agent"
	}
	for _, n := range p.Tasks {
		out.Tasks = append(out.Tasks, "#"+strconv.Itoa(n))
	}
	for _, a := range d.Status.Running { // an agent of any tracker's task that is on this pull request
		if a.PR == p.Number && a.Task != "" && !slices.Contains(out.Tasks, a.Task) {
			out.Tasks = append(out.Tasks, a.Task)
		}
	}
	_, stuck := workStuck(d.Stuck)
	out.NeedsYou = stuck[p.Number] || p.Turn.NeedsYou
	for _, a := range d.Status.Running {
		if a.PR != p.Number && (a.PR > 0 || a.Task == "" || !slices.Contains(out.Tasks, a.Task)) {
			continue
		}
		switch {
		case a.Role == route.RoleReviewer:
			out.Reviewing = true
		case a.Role == route.RoleFixer || p.Phase == stats.PhaseTestsFailed || p.Phase == stats.PhaseChangesAsked || p.Phase == stateConflict:
			// A builder can hold its claim after opening the pull
			// request: it fixes only when something is to be fixed.
			out.Fixing = true
		}
	}
	return out
}

// lineAgent is the name an agent has on the line: its own, without the
// account it works through; a person working by hand is their account.
func lineAgent(name string) string {
	login, own, ok := strings.Cut(shownName(name), "/")
	if !ok || route.HandGuided(name) {
		return login
	}
	return own
}

// changes are the changes on their way to main, from the cards: the open
// pull requests, the claims, tasks taken outside Mergepace, and agents
// started that hold no claim yet.
func (d liveData) changes(now time.Time) todayline.Changes {
	f := todayline.Facts{MainRed: d.Status.MainRed, Now: now}
	listed := map[int]bool{}
	for _, p := range d.Over.Pulls {
		listed[p.Number] = true
		f.Pulls = append(f.Pulls, d.linePull(p))
	}
	stuckTasks, _ := workStuck(d.Stuck)
	for _, w := range d.Working {
		f.Works = append(f.Works, todayline.Work{Agent: lineAgent(w.Agent), Task: w.Task, Title: w.Title, Href: whyTaskPath(d.Repo, w.Task),
			Since: w.Granted, Quiet: w.Quiet != "", NeedsYou: stuckTasks[w.Task]})
	}
	for _, t := range d.Status.Taken {
		by := t.HeldBy
		if t.Label {
			by = "the “" + by + "” label"
		}
		f.Works = append(f.Works, todayline.Work{Agent: "Taken by " + by, Task: t.Task, Title: t.Title, Href: whyTaskPath(d.Repo, t.Task)})
	}
	for _, a := range d.Status.Running {
		if a.StartID == "" || !strings.EqualFold(a.Name, a.StartID) || listed[a.PR] {
			continue // it holds a claim, or its pull request has a row
		}
		w := todayline.Work{Agent: upperFirst(a.Role), Task: a.Task, Since: a.Since, Starting: a.State == route.AgentStarting}
		switch {
		case a.PR > 0:
			w.Task, w.Href = "PR #"+strconv.Itoa(a.PR), whyPRPath(d.Repo, a.PR)
			w.Title = todayline.RunTitle("", d.taskTitle(a.Task), a.PR, a.Role == route.RoleReviewer)
		case a.Task != "":
			w.Href = whyTaskPath(d.Repo, a.Task)
		default:
			w.Title = "The next task"
		}
		f.Works = append(f.Works, w)
	}
	return todayline.Of(f)
}

// taskTitle is the title the cards know for task, "" when none.
func (d liveData) taskTitle(task string) string {
	if task == "" {
		return ""
	}
	for _, w := range d.Working {
		if w.Task == task {
			return w.Title
		}
	}
	for _, t := range d.Status.Taken {
		if t.Task == task {
			return t.Title
		}
	}
	return ""
}

// nextText is the page's "Next:" line as one sentence of its own.
func (d liveData) nextText() string {
	if d.Next == nil {
		return ""
	}
	return upperFirst(strings.TrimSpace(strings.TrimSpace(d.Next.Text+" "+d.Next.LinkText) + d.Next.After))
}

// line is Today's line from the cards, at now in the viewer's time zone.
func (d liveData) line(now time.Time, zone *time.Location) ui.Line {
	c := d.changes(now)
	unread := d.Err != "" || d.Limited || d.PullsUnread
	l := ui.Line{ID: "right-now-title", Rows: c.Rows, More: c.More, All: repoPath(d.Repo) + "/tasks"}
	if !d.Older {
		folder := ""
		if busy := slices.DeleteFunc(slices.Clone(d.Folders), func(f route.FolderLoad) bool { return f.Waiting == 0 }); len(busy) == 1 {
			folder = busy[0].Folder
		}
		l.Waits = todayline.Groups(d.Waits, folder)
	}
	asked := ""
	if d.LastAgent != "" {
		asked = d.LastAgo
	}
	var add bool
	l.Unread = unread || d.Older && c.Moving+c.NeedsYou == 0
	l.Title, l.Text, add = todayline.Heading(todayline.HeadIn{Changes: c, MainRed: d.Status.MainRed, Paused: d.Paused, Unread: l.Unread,
		NoAgent: d.noAgent(), ByHand: d.Starters.Nobody(), Land: d.Land, Waiting: max(d.Waits.Total(), len(d.Queue)), Next: d.nextText(), LastAsked: asked})
	if add {
		l.Action = &ui.Action{Label: "Add a task", Href: repoPath(d.Repo) + "/tasks?add=1"}
	}
	l.Main = d.mainBlock(now, zone, unread)
	return l
}

// mergedTitleMax is how much of a merge's title the line shows.
const mergedTitleMax = 48

// mainBlock is main at the end of the line.
func (d liveData) mainBlock(now time.Time, zone *time.Location, unread bool) ui.MainBlock {
	m := ui.MainBlock{Red: d.Status.MainRed, State: cmp.Or(todayline.MainUnknown(d.Status.MainUnread, d.Status.MainUntested), "Tests pass"), Known: d.MergesKnown}
	day := todayline.Midnight(now, zone)
	switch {
	case m.Red:
		m.State = "Tests fail"
		if red := d.Over.MainRed; red != nil && !red.Since.IsZero() {
			m.State += " since " + clockOrDay(red.Since, day)
		}
	case unread:
		m.State = "Not checked just now"
	}
	list := make([]todayline.Merge, len(d.Merges))
	for i, x := range d.Merges {
		list[i] = todayline.Merge(x)
	}
	words := codehost.Nouns{ChangePrefix: "#"}
	if d.host != nil {
		words = d.host.Nouns
	}
	n, last := todayline.MergedToday(list, now, zone)
	m.Merged = n
	for _, x := range last {
		m.Last = append(m.Last, ui.MergedPull{Ref: words.ChangeRef(x.PR), Title: wording.AtWord(x.Title, mergedTitleMax), Href: whyPRPath(d.Repo, x.PR), When: mergedWhen(x.At, now), Full: whenText(x.At)})
	}
	return m
}

// onlyWaitsForTrain is whether state ("Waits for: <reason>", heldWords) says
// the pull request only waits for the next merge train or for the one
// before it: that is the line's "Next to merge", not "Held".
func onlyWaitsForTrain(state string) bool {
	return state == heldWords(trainFormingWhy) || strings.HasPrefix(state, heldWords("Next to merge after #"))
}

// mergedWhen is when a merge happened for the line: "35 minutes ago" for
// the last day (kept current in the page), the date after that.
func mergedWhen(t, now time.Time) string {
	if now.Sub(t) >= 24*time.Hour {
		return whenText(t)
	}
	return agoMark(t, now)
}

// clockOrDay is t's time ("15:04 UTC") since day began, else with its day;
// localTimes shows either in the viewer's own time.
func clockOrDay(t, day time.Time) string {
	if t.Before(day) {
		return whenText(t)
	}
	return t.UTC().Format("15:04") + " UTC"
}

// junctionView is the part's data: the line, and the repository for the
// part's own address and its event stream.
type junctionView struct {
	Repo string
	ui.Line
	// Reading: no cards are saved yet; the part asks again in a few seconds.
	Reading bool
}

// lineView is the part for the person on r, from the cards as saved.
func (s *Server) lineView(r *http.Request, d *liveData) *junctionView {
	d.Paused = d.Paused || s.Settings != nil && s.pauseShown(r.Context(), d.Repo) != nil
	d.Starters = s.startersOf(r.Context(), d)
	if d.noAgent() {
		d.Land = s.landingNow(r.Context(), d.Repo)
	}
	now := s.Now()
	v := &junctionView{Repo: d.Repo, Line: d.line(now, cmp.Or(clockOf(r, now).Zone, time.UTC))}
	if v.Action != nil {
		// Only for someone the Work tab shows the form to (fillTaskList).
		may, _, _ := s.taskPageBy(r.Context(), r, d.Repo, false)
		if !may || s.ownList() == nil || !s.taskListOn(d.Repo) {
			v.Action = nil
		}
	}
	return v
}

// repoJunction is GET /r/<owner>/<name>/junction: the line alone, from the
// saved cards (a read starts behind it when they are old or missing).
func (s *Server) repoJunction(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok || s.Router == nil {
		if ok {
			http.NotFound(w, r)
		}
		return
	}
	e, has := s.liveEntryFor(r, repo)
	if !has || e.unreadable {
		// Unreadable: the live part beside it says why.
		s.render(w, "repo", "junction", &junctionView{Repo: repo, Reading: !has})
		return
	}
	d := e.d
	d.agoWords(s.Now())
	s.render(w, "repo", "junction", s.lineView(r, &d))
}

// The live page (internal/web/livepublic; docs/design/visitors): the same
// line for anyone, from its own saved row, for the repositories the server's
// file lists.
const (
	// liveVisits is how many times one address may ask for a live page or
	// its JSON within rateWindow.
	liveVisits = 60
	// liveQuietRead is how often a listed repository's cards are read again
	// when no event does it: well inside livepage.BehindAfter.
	liveQuietRead = 30 * time.Minute
	// ownHistoryWait is how long a live page's read waits for the time its
	// repository was made; the next read has it otherwise.
	ownHistoryWait     = 3 * time.Second
	msgTooManyLiveAsks = "Too many visits from this address. Wait a minute, then try again."
)

// liveNextRead is when repo's cards are read next, given what their job says
// (zero: not until an event). A live page says how old it is, and on a quiet
// day nothing else would read its cards again.
func liveNextRead(cfg config.Config, repo string, next, now time.Time) time.Time {
	if _, listed := cfg.LivePageOf(repo); listed && next.IsZero() {
		return now.Add(liveQuietRead)
	}
	return next
}

// liveWeek is repo's last 7 days for the live page: the headline numbers Today
// and the Report show for the same days, from saved rows only, never the code
// host. nil with no error when there is nothing to say yet.
func liveWeek(ctx context.Context, s *Server, repo string, now time.Time) (*livepage.WeekFacts, error) {
	x := s.statsStore()
	if x == nil {
		return nil, nil
	}
	rd := &reportRead{x: x, repo: repo, now: now}
	h, ok := s.headlineOver(ctx, rd, weekDays)
	if !ok {
		return nil, errors.New("the week's numbers couldn't be read")
	}
	from, to := statsPeriod(weekDays, now)
	rows, err := rd.within(ctx, from, to)
	if err != nil {
		return nil, err
	}
	return livepublic.WeekOf(h.This, lostIn(rows.days)), nil
}

// livePage is s's live pages.
func livePage(s *Server) *livepublic.Page {
	return s.per.livePage.get(func() *livepublic.Page {
		visits := newRateLimiter(liveVisits, rateWindow)
		return livepublic.New(livepublic.Deps{
			Listed: s.Config.LivePageOf,
			Store: func() snap.Store {
				if _, cardsOnly := s.live.Store.(liveCardsSnaps); cardsOnly {
					return nil // it keeps one row per repository: Today's cards
				}
				return s.live.Store
			},
			Allow:  func(r *http.Request) (bool, time.Duration) { return visits.allow(s.clientAddr(r), s.Now()) },
			Refuse: func(w http.ResponseWriter, wait time.Duration) { tooMany(w, wait, msgTooManyLiveAsks) },
			Render: func(w http.ResponseWriter, code int, v livepublic.Screen) {
				renderPlainAs(s, w, "livepublic", "livepublic", code, v)
			},
			Now: func() time.Time { return s.Now() },
			Log: s.Log,
		})
	})
}

// publishLive gives repo's live page, when it has one, what its cards d say.
// A read that missed something keeps the page as it was.
func publishLive(ctx context.Context, s *Server, repo string, at time.Time, d liveData) {
	if _, listed := s.Config.LivePageOf(repo); !listed {
		return
	}
	if d.Removed {
		livePage(s).Hide(ctx, repo)
		return
	}
	if d.Err != "" || d.Limited || d.PullsUnread {
		return
	}
	now := s.Now()
	since, known := ownHistory(ctx, s, repo)
	d.Merges = slices.DeleteFunc(slices.Clone(d.Merges), func(m mergeSeen) bool { return !known || m.At.Before(since) })
	f := livepublic.Facts{Facts: d.publicFacts(now, linksOf(s)), Unread: !known}
	f.Updated = at
	if len(d.Merges) > 0 {
		f.Newest = d.Merges[0].PR
	}
	f.Public = func(ctx context.Context, fresh bool) livepublic.Answer {
		if fresh {
			s.forgetVisibility(repo)
		}
		private, _, err := readVisibility(ctx, s, repo, false)
		switch {
		case err != nil && !errors.Is(err, github.ErrNoRepo):
			return livepublic.NotAsked
		case err != nil || private:
			return livepublic.NotPublic
		}
		return livepublic.Public
	}
	f.Week = func(ctx context.Context) (int, error) {
		week := now.Add(-7 * 24 * time.Hour)
		if since.After(week) {
			week = since
		}
		return mergesCounted(ctx, s, repo, week, now)
	}
	f.Headline = func(ctx context.Context) (*livepage.WeekFacts, error) { return liveWeek(ctx, s, repo, now) }
	f.Events = func(ctx context.Context) ([]events.Event, error) {
		if s.Why == nil || f.Newest == 0 {
			return nil, nil
		}
		evs, err := s.Why.WhyEventsForPR(ctx, repo, f.Newest, now)
		return events.Since(evs, since), err
	}
	livePage(s).Publish(ctx, repo, at, f)
}

// historySource is a repository elsewhere that says when it was created
// (hostsource.Repo).
type historySource interface {
	HistorySince() (since time.Time, known bool)
	ReadHistorySince(ctx context.Context) (time.Time, error)
}

// HistorySince is the earliest time a saved event can be repo's own: when its
// own code host says the repository was created. known is false until that is
// read, which it starts; it never waits.
func HistorySince(s *Server, repo string) (since time.Time, known bool) {
	if src := sourceElsewhere(s.Router, repo); src != nil {
		if own, ok := src.(historySource); ok {
			return own.HistorySince()
		}
		return time.Time{}, false
	}
	return s.RepoIDs.HistorySince(repo)
}

// ownHistory is HistorySince for a read behind the pages: while the
// repository's creation time isn't kept, it waits for the read of it that
// HistorySince starts, at most ownHistoryWait.
func ownHistory(ctx context.Context, s *Server, repo string) (since time.Time, known bool) {
	if since, known = HistorySince(s, repo); known {
		return since, true
	}
	ctx, cancel := context.WithTimeout(ctx, ownHistoryWait)
	defer cancel()
	if own, ok := sourceElsewhere(s.Router, repo).(historySource); ok {
		since, err := own.ReadHistorySince(ctx)
		return since, err == nil
	}
	if _, err := s.RepoIDs.Current(ctx, repo); err != nil {
		return time.Time{}, false
	}
	return s.RepoIDs.HistorySince(repo)
}

// mergesCounted counts repo's merges from since to now, from the saved events
// and the ones in memory, never the git host.
func mergesCounted(ctx context.Context, s *Server, repo string, since, now time.Time) (int, error) {
	var evs []events.Event
	if x, _ := s.statsStore().(MainEventReader); x != nil {
		saved, err := x.MainEvents(ctx, repo, since, now)
		if err != nil {
			return 0, err
		}
		evs = saved
	}
	if s.Events != nil {
		evs = append(slices.Clone(evs), s.Events.Recent(repo, events.KeepPerRepo)...)
	}
	n := 0
	for _, m := range todayline.Newest(mergesOf(evs), now) {
		if !m.At.Before(since) {
			n++
		}
	}
	return n, nil
}

// publicFacts is the cards as the live page may use them. A task that isn't
// an issue of the repository itself (Mergepace's own list, another tracker)
// isn't public there, so it has no title and no name.
func (d liveData) publicFacts(now time.Time, webBase changeLinks) livepage.Facts {
	const aTask = "A task"
	d.Working = slices.Clone(d.Working)
	for i := range d.Working {
		if w := &d.Working[i]; !isIssueRef(w.Task) {
			w.Title = aTask
		}
	}
	d.Status.Taken = slices.Clone(d.Status.Taken)
	for i := range d.Status.Taken {
		if t := &d.Status.Taken[i]; !isIssueRef(t.Task) {
			t.Title = aTask
		}
	}
	d.Status.Running = slices.Clone(d.Status.Running)
	for i := range d.Status.Running {
		if a := &d.Status.Running[i]; !isIssueRef(a.Task) {
			a.Task = ""
		}
	}
	c := d.changes(now)
	f := livepage.Facts{TestsPass: !d.Status.MainRed, TestsWords: todayline.MainUnknown(d.Status.MainUnread, d.Status.MainUntested)}
	for _, r := range c.Rows {
		f.Changes = append(f.Changes, livepage.Change{Title: r.Title, Place: ui.Places[r.Place], Words: r.Words})
	}
	f.Changes = append(f.Changes, make([]livepage.Change, c.More)...) // counted, never shown
	if red := d.Over.MainRed; red != nil {
		f.TestsFailSince = red.Since
	}
	for _, m := range d.Merges {
		f.Merges = append(f.Merges, livepage.Merge{Title: todayline.PullTitle(m.Title, m.PR), URL: pullURL(webBase, d.Repo, m.PR), At: m.At})
	}
	if len(f.Merges) > 0 {
		f.FollowedTitle = f.Merges[0].Title
	}
	for _, g := range todayline.Groups(d.Waits, "") {
		f.Waiting = append(f.Waiting, livepage.Wait{For: g.Text, Count: g.N})
	}
	return f
}

// isIssueRef reports whether task is an issue of the repository ("#12").
func isIssueRef(task string) bool {
	n, ok := strings.CutPrefix(task, "#")
	v, err := strconv.Atoi(n)
	return ok && err == nil && v > 0
}
