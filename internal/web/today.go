package web

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/web/needslist"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Today (docs/design/app, "Screens › Today", mockup Main.dc.html, and
// "Today: needs you, then the line"): the answer with Pause everything and
// Going away beside Needs you (at most three items, the first open, the rest
// folded), Right now (the line to main, junction.go) and This week.

// todayNeedsShown is how many Needs-you items Today shows before the fold.
const todayNeedsShown = 3

// todayNeeds is Today's Needs you: the one set of things that wait for a
// person here (All), split into the items shown and the rest, folded; and
// the suggestions (proposals, and tests that fail at random), which wait for
// no one and fold as "no rush";
// and OnIt, what Mergepace is already dealing with, folded and not counted.
type todayNeeds struct {
	All, Shown, More, OnIt, Suggestions []uiRow
}

// needItem is one of the items Today shows, as its template draws it.
type needItem struct {
	Row uiRow
	// Heading stands before it: it is the first that holds nothing up.
	Heading string
}

// SameLink says the item's own link is where its button already goes.
func (i needItem) SameLink() bool { return i.Row.Action != nil && i.Row.Action.Href == i.Row.Href }

// Items are the items shown.
func (n todayNeeds) Items() []needItem {
	out := make([]needItem, len(n.Shown))
	for i, r := range n.Shown {
		out[i] = needItem{Row: r}
		if i == firstLater(n.Shown) {
			out[i].Heading = needslist.LaterTitle
		}
	}
	return out
}

// firstLater is where the rows that can wait begin (needslist.Order has them
// last).
func firstLater(rows []uiRow) int {
	if i := slices.IndexFunc(rows, needslist.CanWait); i >= 0 {
		return i
	}
	return len(rows)
}

// MoreNow and MoreLater are the folded items: the ones that hold something
// up, and the ones that don't, under MoreHeading unless it stands above.
func (n todayNeeds) MoreNow() []uiRow   { return n.More[:firstLater(n.More)] }
func (n todayNeeds) MoreLater() []uiRow { return n.More[firstLater(n.More):] }

// MoreHeading is the heading over MoreLater, "" when it stands above already.
func (n todayNeeds) MoreHeading() string {
	if firstLater(n.Shown) < len(n.Shown) {
		return ""
	}
	return needslist.LaterTitle
}

// proposalRowPrefix starts the ID of a proposal's row (proposalNeedRow).
const proposalRowPrefix = "proposal-"

// Counted is how many of All need this person: a change only others can
// approve stands in the list but isn't counted (waitingPill, #1810).
func (n todayNeeds) Counted() int {
	c := 0
	for _, r := range n.All {
		if r.Pill == nil || r.Pill.Text != waitingPill {
			c++
		}
	}
	return c
}

// Needs is Needs you as Today shows it. The answer card and the app bar's
// pill count All (less what Counted leaves out), so the three never differ. The first item's button is
// the one filled button; a suggestion's never is.
func (d liveData) Needs() todayNeeds {
	var n todayNeeds
	for _, r := range nameControls(d.lookOnly(d.NeedRows())) {
		if r.Action != nil {
			r.Action.Primary = false
		}
		if r.NoRush || strings.HasPrefix(r.ID, proposalRowPrefix) {
			n.Suggestions = append(n.Suggestions, r)
			continue
		}
		if r.OnIt {
			n.OnIt = append(n.OnIt, r)
			continue
		}
		n.All = append(n.All, r)
	}
	if r, ok := d.makeRuleRow(); ok {
		n.Suggestions = append(n.Suggestions, nameControls(d.lookOnly([]uiRow{r}))...)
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

// nameControls gives every button and fold of rows a name for screen readers
// that ends with its row's title ("Close it: Fix the flaky test"), so a list
// of them never holds two with one name and another target. A name set
// already stays. The rows' actions are copied first: they may be shared.
func nameControls(rows []uiRow) []uiRow {
	name := func(a *uiAction, title string) *uiAction {
		if a == nil || a.Aria != "" || title == "" {
			return a
		}
		c := *a
		c.Aria = a.Label + ": " + title
		return &c
	}
	for i := range rows {
		r := &rows[i]
		r.Action = name(r.Action, r.Title)
		r.Also = slices.Clone(r.Also)
		for j, a := range r.Also {
			r.Also[j] = name(a, r.Title)
		}
		r.Answers = slices.Clone(r.Answers)
		for j, a := range r.Answers {
			r.Answers[j] = name(a, r.Title)
		}
		if r.Fold != nil {
			f := *r.Fold
			f.Name, r.Fold = r.Title, &f
		}
	}
	return rows
}

// lookOnly is rows without what can be pressed while the cards are Older
// (links stay): a button there could be decided from a field that is empty
// only because an update added it. Otherwise it is rows.
func (d liveData) lookOnly(rows []uiRow) []uiRow {
	if !d.Older {
		return rows
	}
	link := func(a *uiAction) bool { return a != nil && a.Post == "" && a.Form == "" && a.Copy == "" }
	for i := range rows {
		r := &rows[i]
		if !link(r.Action) {
			r.Action = nil
		}
		r.Answers = nil
		r.Also = slices.DeleteFunc(slices.Clone(r.Also), func(a *uiAction) bool { return !link(a) })
		if r.Note != nil && !link(r.Note.Action) {
			n := *r.Note
			n.Action, r.Note = nil, &n
		}
		r.Extra, r.Fold, r.Stepper = "", nil, nil // the page's own HTML, often a form
	}
	return rows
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
// you" becomes "Nothing needs you". Older cards only say they are being updated.
func (d liveData) Answer() *overviewCard {
	if d.Older {
		return &overviewCard{Tone: "warn", Title: "Updating…", Text: "Mergepace was just updated and is reading this repository again. " +
			"Below is what it saw last. The buttons work again when the new cards are in, in a moment."}
	}
	if d.Top == nil || d.Top.Facts == "" && d.Top.Tone != "ok" {
		return d.Top // a problem (main broken, the server's own) stays first
	}
	c := *d.Top
	switch n := d.Needs().Counted(); {
	case n > 0:
		nc := needsYouCard(n, c.Change)
		c.Tone, c.Title, c.Facts, c.Text, c.Link, c.LinkText = nc.Tone, nc.Title, factsNeeds, "", "", ""
	case c.Facts != "":
		c.Tone, c.Title, c.Facts = "ok", "Nothing needs you", factsYes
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
	repos := []string{d.Repo}
	if list := s.repoListOf(r, true); !list.saved {
		for _, repo := range list.repos {
			if !strings.EqualFold(repo, d.Repo) {
				repos = append(repos, repo)
			}
		}
	}
	b := &bell{}
	uctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	b.Unread, _ = notify.Unread(uctx, s.Notify, person, s.Now())
	b.Open = needsList(uctx, s, r, repos, d).Count()
	return b
}

// weekView is Today's "This week": six numbers, merged per day, and the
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
	// Words: Num is a sentence (the biggest wait), so it reads at text
	// size: at a number's size it filled four lines.
	Words bool
	// Href is the part of the Report the number opens.
	Href string
}

// weekFor is "This week": the six headline numbers (stats.Headline, the
// same the digest shows) each with last week's, and the merges of each of
// the 7 days, from the stored statistics. It reads nothing from the code
// host, and starts no read. Until something is counted every number reads
// "–", never a "0".
func (s *Server) weekFor(ctx context.Context, repo string) *weekView {
	counted, now := false, s.Now()
	from, to := statsPeriod(weekDays, now)
	perDay := make([]int, weekDays)
	if x := s.statsStore(); x != nil {
		repos := []string{repo}
		if rows, err := readStatsRows(ctx, x, repos, from, to, now); err == nil {
			if a := sumStats(repos, weekDays, now, rows, statsFacts{}); a.State != statsNoDataYet {
				counted = true
				for _, p := range mergedIn(rows.pulls, from, to) {
					if i := int(p.Ended.UTC().Sub(from).Hours() / 24); i >= 0 && i < weekDays {
						perDay[i]++
					}
				}
			}
		}
	}
	w := &weekView{ReportHref: repoPath(repo) + "/report?days=7"}
	if h, ok := s.headlineFor(ctx, repo, now); ok && counted {
		w.Tiles = headlineTiles(repo, h)
	} else {
		w.Tiles = headlineTiles(repo, stats.HeadlineNumbers{})
		for i := range w.Tiles {
			w.Tiles[i].Num, w.Tiles[i].Hint, w.Tiles[i].Bad = "–", "", false
		}
	}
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
