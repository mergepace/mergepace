package web

import (
	"cmp"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Right now on Today (#190; docs/design/app, "Screens › Today", "Motion",
// "Accessibility", "Live updates"): the live junction, drawn on the
// junction part from Today's saved cards. Its part, /r/<repo>/junction,
// asks again when the repository's event stream (changed.go) says something
// changed, and swaps only itself; it never reads the git host: the cards are
// read again behind it, after Mergepace's own events (eventChanged).

// junctionMergedScan is how many of a repository's newest events are looked
// through for the newest merge.
const junctionMergedScan = 100

// lastMerged is the newest merged pull request in repo's events (Mergepace's
// own log, never the git host), 0 for none in the newest junctionMergedScan.
func (s *Server) lastMerged(repo string) int {
	if s.Events == nil {
		return 0
	}
	for _, e := range s.Events.Recent(repo, junctionMergedScan) {
		if e.Kind == events.PRMerged && e.PR > 0 {
			return e.PR
		}
	}
	return 0
}

// junctionLaneWords is each pull request phase's chip: words and state.
// Red is only for what needs a person; a phase not listed waits (amber),
// with the overview's own short label.
var junctionLaneWords = map[string]ui.JunctionLane{
	stats.PhaseReady:        {Text: "ready to merge", State: ui.StateNow},
	stats.PhaseTests:        {Text: "tests running", State: ui.StateHold},
	stats.PhaseNoTests:      {Text: "waiting for tests", State: ui.StateHold},
	stats.PhaseReviewAgent:  {Text: "waiting for a reviewer", State: ui.StateHold},
	stats.PhaseTestsFailed:  {Text: "tests failed", State: ui.StateStop},
	stats.PhaseChangesAsked: {Text: "changes asked · needs you", State: ui.StateStop},
	stats.PhaseReviewPeople: {Text: "waiting for your review", State: ui.StateStop},
	stats.PhaseHeld:         {Text: "held · needs you", State: ui.StateStop},
	stats.PhaseDraft:        {Text: "draft", State: ui.StateNext},
}

// junctionStateOrder puts moving lanes first, then waiting, then those
// that need a person, then drafts, as the mockup reads.
var junctionStateOrder = map[string]int{ui.StateNow: 0, ui.StateHold: 1, ui.StateStop: 2, ui.StateNext: 3}

// Junction is Right now's picture from the cards: the agents at work (the
// newest first), then the open pull requests (the newest first within each
// state), so the six drawn are the most recent; the waiting tasks only
// counted.
func (d liveData) Junction() ui.Junction {
	j := ui.Junction{Merged: d.Merged}
	work := slices.Clone(d.Working)
	slices.SortStableFunc(work, func(a, b working) int { return b.Granted.Compare(a.Granted) })
	for _, w := range work {
		l := ui.JunctionLane{Name: shownName(w.Agent), Text: strings.TrimSpace("working on " + w.Task), State: ui.StateNow}
		if w.Quiet != "" {
			l.Text, l.State = w.Quiet, ui.StateHold
		}
		j.Lanes = append(j.Lanes, l)
	}
	started := slices.Clone(d.Started)
	slices.SortStableFunc(started, func(a, b startedRow) int { return b.Since.Compare(a.Since) })
	for _, s := range started {
		l := ui.JunctionLane{Name: s.Who, Text: s.What, State: ui.StateNow}
		if s.Starting {
			l.Text = cmp.Or(s.What, "starting")
		}
		j.Lanes = append(j.Lanes, l)
	}
	pulls := slices.Clone(d.Over.Pulls)
	slices.SortStableFunc(pulls, func(a, b overviewPull) int {
		return cmp.Or(junctionStateOrder[junctionPull(a).State]-junctionStateOrder[junctionPull(b).State], b.Number-a.Number)
	})
	for _, p := range pulls {
		j.Lanes = append(j.Lanes, junctionPull(p))
	}
	for _, t := range d.Queue {
		if t.WaitsFor != "" {
			j.Waiting++
		} else {
			j.UpNext++
		}
	}
	return j
}

// junctionPull is an open pull request's lane.
func junctionPull(p overviewPull) ui.JunctionLane {
	l, ok := junctionLaneWords[p.Phase]
	if !ok {
		l = ui.JunctionLane{Text: cmp.Or(strings.ToLower(p.State), "waiting"), State: ui.StateHold}
	}
	l.Name, l.Pull = "Pull request #"+strconv.Itoa(p.Number), true
	return l
}

// junctionView is the junction part's data: the picture, and the repository
// for the part's own address and its event stream.
type junctionView struct {
	Repo string
	ui.Junction
	// Reading: no cards are saved yet; the part asks again in a few seconds.
	Reading bool
}

// JunctionView is the junction part for the page's first paint.
func (d liveData) JunctionView() junctionView {
	return junctionView{Repo: d.Repo, Junction: d.Junction()}
}

// repoJunction is GET /r/<owner>/<name>/junction: the junction alone, from
// the saved cards (a read starts behind it when they are old or missing).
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
		s.render(w, "repo", "junction", junctionView{Repo: repo, Reading: !has})
		return
	}
	d := e.d
	d.agoWords(s.Now())
	s.render(w, "repo", "junction", d.JunctionView())
}
