package web

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/todayline"
	"github.com/mergepace/mergepace/internal/web/ui"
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
	PR int
	At time.Time
}

// mergesSeen is repo's merges of the last mergesKept and the newest three
// before them, newest first: the agents' from the stored statistics and
// everyone's from Mergepace's own events, never the git host. known is false
// when neither reaches back that far, so a count would be too low.
func (s *Server) mergesSeen(ctx context.Context, repo string, now time.Time) (out []mergeSeen, known bool) {
	since := now.Add(-mergesKept)
	var list []todayline.Merge
	if s.Events != nil {
		recent := s.Events.Recent(repo, events.KeepPerRepo)
		// The newest events only: on a busy repository they can start today.
		known = len(recent) < events.KeepPerRepo || recent[len(recent)-1].At.Before(since)
		for _, e := range recent {
			if e.Kind == events.PRMerged {
				list = append(list, todayline.Merge{PR: e.PR, At: e.At})
			}
		}
	}
	if x := s.statsStore(); x != nil {
		from, to := since.UTC().Truncate(24*time.Hour), now.UTC().Truncate(24*time.Hour)
		if pulls, err := x.StatsPulls(ctx, []string{repo}, from, to); err == nil {
			known = true
			for _, p := range pulls {
				if p.Outcome == stats.OutcomeMerged {
					list = append(list, todayline.Merge{PR: p.PR, At: p.Ended})
				}
			}
		}
	}
	for i, m := range todayline.Newest(list, now) {
		if i >= 3 && m.At.Before(since) {
			break
		}
		out = append(out, mergeSeen(m))
	}
	return out, known
}

// linePull is pull request p as the line and the Work board place it: the
// one decision both pages show.
func (d liveData) linePull(p overviewPull) todayline.Pull {
	out := todayline.Pull{Number: p.Number, Title: p.Title, Href: whyPRPath(d.Repo, p.Number), Who: p.Opener, Phase: p.Phase, YouMerge: p.YouMerge,
		// Ready, but its merge is held back (pullStateWords), or all merging waits.
		Held:    d.Brake != nil || d.Paused || p.Phase == stats.PhaseReady && !p.YouMerge && p.State != "" && p.State != overviewLabel[stats.PhaseReady],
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
	_, stuck := workStuck(d.Stuck)
	out.NeedsYou = stuck[p.Number]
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
			w.Task, w.Title, w.Href = "PR #"+strconv.Itoa(a.PR), "Pull request #"+strconv.Itoa(a.PR), whyPRPath(d.Repo, a.PR)
		case a.Task != "":
			w.Href = whyTaskPath(d.Repo, a.Task)
		default:
			w.Title = "The next task"
		}
		f.Works = append(f.Works, w)
	}
	return todayline.Of(f)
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
	l.Title, l.Text, add = todayline.Heading(todayline.HeadIn{Changes: c, MainRed: d.Status.MainRed, Paused: d.Paused, Unread: unread || d.Older && c.Moving+c.NeedsYou == 0,
		NoAgent: d.Connect, Waiting: max(d.Waits.Total(), len(d.Queue)), Next: d.nextText(), LastAsked: asked})
	if add {
		l.Action = &ui.Action{Label: "Add a task", Href: repoPath(d.Repo) + "/tasks?add=1"}
	}
	l.Main = d.mainBlock(now, zone, unread)
	return l
}

// mainBlock is main at the end of the line.
func (d liveData) mainBlock(now time.Time, zone *time.Location, unread bool) ui.MainBlock {
	m := ui.MainBlock{Red: d.Status.MainRed, State: "Tests pass", Known: d.MergesKnown}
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
	n, last := todayline.MergedToday(list, now, zone)
	m.Merged = n
	for _, x := range last {
		m.Last = append(m.Last, ui.MergedPull{Number: x.PR, Href: whyPRPath(d.Repo, x.PR), When: clockOrDay(x.At, day)})
	}
	return m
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
	now := s.Now()
	v := &junctionView{Repo: d.Repo, Line: d.line(now, cmp.Or(clockOf(r, now).Zone, time.UTC))}
	if v.Action != nil && !s.mayAddTask(r, d.Repo) {
		v.Action = nil
	}
	return v
}

// mayAddTask says whether the Work tab has the form to add a task for the
// person on r (fillTaskList).
func (s *Server) mayAddTask(r *http.Request, repo string) bool {
	if s.ownList() == nil || !s.taskListOn(repo) {
		return false
	}
	may, _, _ := s.taskPageBy(r.Context(), r, repo, false)
	return may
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
