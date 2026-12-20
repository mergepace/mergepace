package web

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Today (docs/design/app, "Screens › Today"; mockups Main.dc.html and
// TodayPhone.dc.html): the answer card with Pause everything and Going
// away, Right now (the live junction, #190), Needs you (at most three
// items, the rest folded) and This week. Built from the shared parts only:
// the answer card (status card), needs-you items (rows), folds and bars.

// todayNeedsShown is how many Needs-you items Today shows before the fold.
const todayNeedsShown = 3

// todayNeeds is Today's Needs you: the one set of things that wait for a
// person here (All), split into the items shown and the rest, folded; and
// the suggestions (proposals), which wait for no one and fold as "no rush".
type todayNeeds struct {
	All, Shown, More, Suggestions []uiRow
}

// proposalRowPrefix starts the ID of a proposal's row (proposalNeedRow).
const proposalRowPrefix = "proposal-"

// Needs is Needs you as Today shows it. The answer card and the app bar's
// pill count All, so the three never differ. The first item's button is
// the one filled button; a suggestion's never is.
func (d liveData) Needs() todayNeeds {
	var n todayNeeds
	for _, r := range d.NeedRows() {
		if r.Action != nil {
			r.Action.Primary = false
		}
		if strings.HasPrefix(r.ID, proposalRowPrefix) {
			n.Suggestions = append(n.Suggestions, r)
			continue
		}
		n.All = append(n.All, r)
	}
	for _, r := range n.All {
		if r.Action != nil {
			r.Action.Primary = true
			break
		}
	}
	n.Shown, n.More = n.All, nil
	if len(n.All) > todayNeedsShown {
		n.Shown, n.More = n.All[:todayNeedsShown], n.All[todayNeedsShown:]
	}
	return n
}

// SuggestionCount is how many suggestions fold under Needs you: the
// proposals, and the optional Setup steps as one.
func (d liveData) SuggestionCount() int {
	n := len(d.Needs().Suggestions)
	if d.SetupReq() == 0 && d.SetupTodo > 0 {
		n++
	}
	return n
}

// Answer is the answer card: the overview's card, except that while
// anything needs you and nothing is broken it says how many from Needs you
// itself, so the count is the list's; with nothing in it, "N things need
// you" becomes "All clear".
func (d liveData) Answer() *overviewCard {
	if d.Top == nil || d.Top.Facts == "" && d.Top.Tone != "ok" {
		return d.Top // a problem (main broken, the server's own) stays first
	}
	c := *d.Top
	switch n := len(d.Needs().All); {
	case n > 0:
		nc := needsYouCard(n, c.Change)
		c.Tone, c.Title, c.Facts, c.Text, c.Link, c.LinkText = nc.Tone, nc.Title, factsNeeds, "", "", ""
	case c.Facts != "":
		c.Tone, c.Title, c.Facts = "ok", "All clear", factsYes
	}
	return &c
}

// PillNow is the app bar's pill as Today counts it (todayPill), for a live
// refresh to swap in; nil when the person has none.
func (d liveData) PillNow() *bell { return d.pill }

// todayPill is the "N need you" pill on Today: the person's other
// repositories, and this
// repository's own Needs you (liveData.Needs), so the pill and the list on
// the page come from one set. nil when nobody signed in has a pill.
func (s *Server) todayPill(ctx context.Context, r *http.Request, d *liveData) *bell {
	_, person := s.notifyPerson(r)
	if person == 0 {
		return nil
	}
	// The person's last list (repoListOf, quick: no longer a wait than the
	// page frame's), never a second read of the git host; a saved list this
	// copy hasn't read again yet counts nothing, so the pill never counts a
	// repository the person may have lost (as bellFor, #260).
	var others []string
	list := s.repoListOf(r, true)
	if list.saved {
		list.repos = nil
	}
	for _, repo := range list.repos {
		if !strings.EqualFold(repo, d.Repo) {
			others = append(others, repo)
		}
	}
	b := &bell{}
	uctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	b.Unread, _ = notify.Unread(uctx, s.Notify, person, s.Now())
	cancel()
	b.Open, _ = s.needsNow(ctx, others)
	b.Open += s.viewerNeeds(ctx, r, others) + len(d.Needs().All)
	if d.Rotation != "" {
		b.Open-- // the server's own item: viewerNeeds counted it, and so does this list
	}
	b.Open = max(b.Open, 0)
	return b
}

// weekView is Today's "This week": three numbers, merged per day, and the
// link to the Report.
type weekView struct {
	ReportHref string
	Tiles      []weekTile
	Bars       ui.Bars
}

// weekTile is one number of "This week": Num is "–" when it isn't known.
// Hint says what it measures, when that needs saying; Bad marks a number
// that is a problem (main was broken).
type weekTile struct {
	Num   string
	Label string
	Hint  string
	Bad   bool
}

// weekFor is "This week": merged, the typical wait to merge and how long
// main was broken, with the merges of each of the 7 days, from the stored
// statistics; until something is counted, GitHub's count of merged pull
// requests stands in, as on the Report's Merged tile (#3266). It reads
// nothing from the code host, and starts no read.
func (s *Server) weekFor(ctx context.Context, repo string) *weekView {
	const dash = "–"
	merged, usual, broken := dash, dash, dash
	counted, now := false, s.Now()
	from, to := statsPeriod(weekDays, now)
	perDay := make([]int, weekDays)
	if x := s.statsStore(); x != nil {
		repos := []string{repo}
		if rows, err := readStatsRows(ctx, x, repos, from, to, now); err == nil {
			a := sumStats(repos, weekDays, now, rows, statsFacts{})
			if a.State != statsNoDataYet {
				counted = true
				m := mergedNumbersOf(rows.pulls, from, to)
				merged = strconv.Itoa(m.N)
				if m.N > 0 {
					usual = replay.FormatHours(m.Usual.Hours())
				}
				for _, p := range mergedIn(rows.pulls, from, to) {
					if i := int(p.Ended.UTC().Sub(from).Hours() / 24); i >= 0 && i < weekDays {
						perDay[i]++
					}
				}
			}
		}
	}
	if c, ok, _ := s.latestOrStart(repo, weekDays, false); ok && c.Done && c.Err == "" && c.Report != nil && !counted {
		merged = strconv.Itoa(c.Report.PullsMerged)
	}
	// The one total of how long main's tests failed (#2923), from the same
	// stored days as the Report's.
	brokenTile := weekTile{Label: "main was broken"}
	if t, ok := s.mainTotalsFor(ctx, repo, weekDays); ok {
		broken = t.Failing()
		brokenTile.Hint, brokenTile.Bad = stats.MainTotalsHint, t.RedAfterMerge > 0
	}
	brokenTile.Num = broken
	w := &weekView{ReportHref: repoPath(repo) + "/report?days=7", Tiles: []weekTile{
		{Num: merged, Label: "changes merged"}, {Num: usual, Label: "typical wait to merge"}, brokenTile,
	}}
	if counted {
		w.Bars.Label = "Merged per day"
		for i, n := range perDay {
			day := from.AddDate(0, 0, i)
			w.Bars.Items = append(w.Bars.Items, ui.Bar{Label: day.Format("Mon"), Value: float64(n), Muted: day.Equal(to)})
		}
	}
	return w
}

// weekForViewer is weekFor for the person on r. The week has no number that
// depends on who looks (the security alerts moved to the Report, #2928).
func (s *Server) weekForViewer(r *http.Request, repo string) *weekView {
	return s.weekFor(r.Context(), repo)
}
