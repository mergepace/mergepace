package web

import (
	"net/url"
	"strconv"
	"strings"
)

// orgLink is a link at the bottom of All repositories.
type orgLink struct{ Text, Href, Get string }

// The Show choices of All repositories (ui design: "Show: Needs you ·
// Slowest · All", default All).
const (
	orgShowNeeds   = "needs"
	orgShowSlowest = "slowest"
	orgShowAll     = "all"
)

// orgQueryMax bounds what Find a repository matches on.
const orgQueryMax = 100

// orgView is what the person asked All repositories to show: Q, the text a
// repository's name contains (any case); Show, one of the orgShow…
// choices; Page, from 1.
type orgView struct {
	Q    string
	Show string
	Page int
}

// orgViewOf is the view the request's address asks for (?q=, ?show=,
// ?page=); anything not understood is the default (every repository, the
// first page).
func orgViewOf(q url.Values) orgView {
	v := orgView{Q: strings.TrimSpace(q.Get("q")), Show: q.Get("show"), Page: 1}
	if r := []rune(v.Q); len(r) > orgQueryMax {
		v.Q = string(r[:orgQueryMax])
	}
	if v.Show != orgShowNeeds && v.Show != orgShowSlowest {
		v.Show = orgShowAll
	}
	if n, err := strconv.Atoi(q.Get("page")); err == nil && n > 1 && n <= orgReposMax {
		v.Page = n
	}
	return v
}

// Filtered reports whether the view leaves some repositories out.
func (v orgView) Filtered() bool {
	return v.Q != "" || (v.Show != "" && v.Show != orgShowAll)
}

// Query is the view's address query ("q=web&show=needs&page=2"), without
// the defaults; "" for the default view.
func (v orgView) Query() string {
	q := url.Values{}
	if v.Q != "" {
		q.Set("q", v.Q)
	}
	if v.Show != orgShowAll && v.Show != "" {
		q.Set("show", v.Show)
	}
	if v.Page > 1 {
		q.Set("page", strconv.Itoa(v.Page))
	}
	return q.Encode()
}

// href is the view's address on All repositories.
func (v orgView) href() string {
	if q := v.Query(); q != "" {
		return "/?" + q
	}
	return "/"
}

// PartHref is the view's address of the page's numbers alone (homePart),
// for htmx.
func (v orgView) PartHref() string {
	if q := v.Query(); q != "" {
		return "/home/part?" + q
	}
	return "/home/part"
}

// ShowChoices are the Show radio group's choices (the shared choices
// partial), the view's checked.
func (d orgData) ShowChoices() *uiChoices {
	on := func(key string) bool { return key == d.View.Show || (d.View.Show == "" && key == orgShowAll) }
	return &uiChoices{Name: "show", Label: "Show", Items: []uiChoice{
		{Value: orgShowNeeds, Title: "Needs you", On: on(orgShowNeeds)},
		{Value: orgShowSlowest, Title: "Slowest", On: on(orgShowSlowest)},
		{Value: orgShowAll, Title: "All", On: on(orgShowAll)}}}
}

// matches reports whether r is in view v (the page aside).
func (v orgView) matches(r orgRow) bool {
	if v.Q != "" && !strings.Contains(strings.ToLower(r.Name), strings.ToLower(v.Q)) {
		return false
	}
	switch v.Show {
	case orgShowNeeds:
		return orgNeedsOf(r) > 0
	case orgShowSlowest:
		return r.mergeHours > 0 || r.waitSecs > 0
	}
	return true
}

// orgPick cuts d's groups to view v's page: the repositories that match, in
// the groups' order and each group's (slowest first), orgPageSize at a
// time, each group on the page keeping its heading. A page past the last
// shows the last.
func orgPick(d *orgData, v orgView) {
	type at struct{ g, r int }
	var list []at
	totals := make([]int, len(d.Groups))
	d.All = 0
	for gi, g := range d.Groups {
		d.All += len(g.Rows)
		for ri, r := range g.Rows {
			if v.matches(r) {
				list = append(list, at{gi, ri})
				totals[gi]++
			}
		}
	}
	d.Total = len(list)
	last := max(1, (d.Total+orgPageSize-1)/orgPageSize)
	v.Page = min(max(v.Page, 1), last)
	d.View = v
	from := (v.Page - 1) * orgPageSize
	list = list[from:min(from+orgPageSize, d.Total)]
	d.Shown = len(list)
	on := make([][]orgRow, len(d.Groups))
	for _, x := range list {
		on[x.g] = append(on[x.g], d.Groups[x.g].Rows[x.r])
	}
	var groups []orgGroup
	for gi, g := range d.Groups {
		if len(on[gi]) == 0 {
			continue
		}
		g.Rows, g.Total = on[gi], totals[gi]
		groups = append(groups, g)
	}
	for i := range groups {
		// What the person searched or picked is never behind a click.
		groups[i].Open = groups[i].Open || v.Filtered() || len(groups) == 1
	}
	d.Groups = groups
	d.Prev, d.Next = nil, nil
	if v.Page > 1 {
		p := v
		p.Page--
		d.Prev = &orgLink{Text: "Previous " + strconv.Itoa(orgPageSize), Href: p.href(), Get: p.PartHref()}
	}
	if v.Page < last {
		n := v
		n.Page++
		d.Next = &orgLink{Text: "Next " + strconv.Itoa(min(orgPageSize, d.Total-from-orgPageSize)), Href: n.href(), Get: n.PartHref()}
	}
}

// inWorkspaces makes the page Your workspaces when owners, the person's
// workspaces, are more than one: every group is named, and those with no
// repository are Bare (on the first page, when the view doesn't leave them
// out).
func (d *orgData) inWorkspaces(owners []crumb) {
	if len(owners) < 2 {
		return
	}
	d.Several = true
	has := map[string]bool{}
	for _, o := range d.owners {
		has[o] = true
	}
	for _, o := range owners {
		if !has[strings.ToLower(o.Text)] {
			if d.View.Page <= 1 && (d.View.Show == "" || d.View.Show == orgShowAll) && strings.Contains(strings.ToLower(o.Text), strings.ToLower(d.View.Q)) {
				d.Bare = append(d.Bare, o)
			}
			continue
		}
		for i := range d.Groups {
			if g := &d.Groups[i]; g.Plain { // the only one with repositories
				g.Plain, g.Name, g.Link = false, o.Text, o.Link
			}
		}
	}
}

// orgShowFrom is from how many repositories Your workspaces offers Show:
// with fewer, everything is in sight.
const orgShowFrom = 10

// ShowPicks reports whether Your workspaces offers Show.
func (d orgData) ShowPicks() bool {
	return d.All > orgShowFrom || (d.View.Show != "" && d.View.Show != orgShowAll)
}

// Showing is the line under the list: "Showing 25 of 312", "Showing 26–50
// of 312" on a later page; "" when every repository is on the page and
// nothing is left out.
func (d orgData) Showing() string {
	if d.View.Page == 0 || (d.Total <= d.Shown && !d.View.Filtered()) {
		return ""
	}
	if d.View.Page > 1 && d.Shown > 1 {
		from := (d.View.Page-1)*orgPageSize + 1
		return "Showing " + strconv.Itoa(from) + "–" + strconv.Itoa(from+d.Shown-1) + " of " + strconv.Itoa(d.Total)
	}
	if d.View.Page > 1 && d.Shown == 1 {
		return "Showing " + strconv.Itoa(d.Total) + " of " + strconv.Itoa(d.Total)
	}
	return "Showing " + strconv.Itoa(d.Shown) + " of " + strconv.Itoa(d.Total)
}

// Empty is what the list says when no repository matches the view, with
// the way back to every repository; nil when some do.
func (d orgData) Empty() *uiEmpty {
	if d.View.Page == 0 || d.Total > 0 { // not cut to a page (orgPick), or some match
		return nil
	}
	e := &uiEmpty{Action: &uiAction{Label: "Show all repositories", Href: "/"}}
	switch {
	case d.View.Show == orgShowNeeds && d.View.Q == "":
		e.Text = "Nothing needs you in any repository."
	case d.View.Show == orgShowNeeds:
		e.Text = "Nothing needs you in the repositories named like “" + d.View.Q + "”."
	case d.View.Show == orgShowSlowest && d.View.Q == "":
		e.Text = "No times to merge yet. They show once agents' pull requests merge."
	case d.View.Show == orgShowSlowest:
		e.Text = "No times to merge yet in the repositories named like “" + d.View.Q + "”."
	case d.View.Q != "":
		e.Text = "No repository's name has “" + d.View.Q + "” in it."
	default:
		e.Text = "No repositories to show yet."
		e.Action = nil
	}
	return e
}

// MoreSummary is the summary line of the closed More fold at the bottom
// of All repositories (#3002; ui design, "Layout (amendment,
// 2026-11-20)", pattern 6): it names what the fold holds, with the number
// of suggestions when there are some.
func (d orgData) MoreSummary() string {
	var parts []string
	switch st := d.Stats; {
	case st.NoDatabase || st.Failed != "":
		parts = append(parts, "Wait times and suggestions")
	default:
		todo := "What to change"
		if st.Count > 0 {
			todo += " (" + strconv.Itoa(st.Count) + ")"
		}
		parts = append(parts, todo, "Where the time went")
		if !st.NoData {
			parts = append(parts, "Wasted work")
		}
	}
	if d.Usage != nil {
		parts = append(parts, "How usage is counted")
	}
	return strings.Join(parts, " · ")
}

// orgAnswer is the plain answer card at the top of All repositories (ui
// design, mockup Home.dc.html): Lead (bold) and Rest are its sentences,
// Still the line while some repositories haven't answered, OpenRepo and
// OpenLink the one filled button (empty when nothing needs anyone).
type orgAnswer struct {
	Lead, Rest, Still  string
	OpenRepo, OpenLink string
}

// orgNeedsOf is what one row's Needs you counts: what Today lists for the
// repository (pull requests waiting for a person, tests failing on main,
// held tasks, Setup steps, the person's unconfirmed Looser changes), plus
// its conflicts and its security alerts, one thing each (the person's own
// view: withAlerts counts none the person may not see). A row that counts
// Today's own lines (listed) has both in them already.
func orgNeedsOf(r orgRow) int {
	n := r.needs + r.looserN
	if !r.listed {
		n += findingsCount(r)
	}
	return n
}

// orgNeedsCell is the "Needs you" cell: the count, "—" when nothing needs
// anyone or the repository has no numbers yet.
func orgNeedsCell(r orgRow) string {
	if n := orgNeedsOf(r); n > 0 {
		return strconv.Itoa(n)
	}
	return goingNone
}

// orgAnswerFor words the answer from the rows on the page, in table order:
// how many repositories need the person and the one with the most. While
// some repositories haven't answered it says "at least" or "—" rather than
// a count that looks real.
func orgAnswerFor(d orgData, rows []orgRow) orgAnswer {
	var a orgAnswer
	var first orgRow
	n, most := 0, 0
	for _, r := range rows {
		if k := orgNeedsOf(r); k > 0 {
			n++
			if k > most {
				first, most = r, k
			}
		}
	}
	repos := func(n int) string {
		if n == 1 {
			return "1 repository needs you"
		}
		return strconv.Itoa(n) + " repositories need you"
	}
	switch {
	case n == 0 && d.Loading > 0:
		a.Lead = "Nothing needs you so far"
	case n == 0:
		a.Lead = "Nothing needs you"
	case d.Loading > 0:
		a.Lead = "At least " + repos(n)
	default:
		a.Lead = repos(n)
	}
	if d.Loading > 0 {
		a.Still = "Still getting numbers…"
	}
	if n > 0 {
		a.OpenRepo, a.OpenLink = first.Name, first.Link
		if first.setupTodo > 0 {
			a.OpenLink = first.SetupLink
		}
		a.Rest = first.Name + ": " + plural(most, "thing", "things") + "."
		if n == 1 && d.Loading == 0 {
			a.Rest += " The others run fine."
		}
	}
	return a
}
