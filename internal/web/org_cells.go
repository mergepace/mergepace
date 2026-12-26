package web

import (
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/web/needslist"
)

// orgNoProblem is orgProblem's value for a repository without a problem.
const orgNoProblem = 2

// orgProblem orders "How it's going" by the problems the design sorts
// first: tests failing on main (0), then setup to finish (1); anything
// else is orgNoProblem.
func orgProblem(going string) int {
	return min(orgRank(going), orgNoProblem)
}

// orgRowBefore orders a group's repositories slowest first (All
// repositories, ui design): the longest time to merge, then the biggest
// wait, then by name. A repository with no numbers comes last.
func orgRowBefore(a, b orgRow) bool {
	if a.mergeHours != b.mergeHours {
		return a.mergeHours > b.mergeHours
	}
	if a.waitSecs != b.waitSecs {
		return a.waitSecs > b.waitSecs
	}
	return strings.ToLower(a.Name) < strings.ToLower(b.Name)
}

// orgGroupStats is the rest of a group's header from its repositories'
// stored numbers: " · 14 h waiting · biggest wait: tests" (head), then "
// · 3 suggestions" (tail), sums of its rows, the biggest wait the part
// with the most time over them; the group's usage goes between them
// (withUsage). Both "" when none of its repositories has numbers stored;
// the suggestions only once one has enough pull requests for them.
func orgGroupStats(rows []orgRow) (head, tail string) {
	var waiting int64
	parts := map[string]*orgPartSum{}
	has, suggest, count := false, false, 0
	for _, r := range rows {
		x := r.stats
		if !x.has {
			continue
		}
		has = true
		waiting += x.waiting
		for _, p := range x.parts {
			sum := parts[p.Part]
			if sum == nil {
				sum = &orgPartSum{name: p.Name, part: p.Part}
				parts[p.Part] = sum
			}
			sum.seconds += p.Seconds
		}
		suggest = suggest || x.suggest
		count += x.suggestions
	}
	if !has {
		return "", ""
	}
	out := " · " + orgWaitTotal(secondsOf(waiting)) + " of waiting in total"
	// The biggest part, in the design's order on a tie.
	var top *orgPartSum
	for _, p := range partNames {
		if x := parts[p.part]; x != nil && x.seconds > 0 && (top == nil || x.seconds > top.seconds) {
			top = x
		}
	}
	if top != nil {
		out += " · biggest wait: " + orgBiggestWait(top.part, top.name)
	}
	if suggest {
		tail = " · " + plural(count, "suggestion", "suggestions")
	}
	return out, tail
}

// orgWaitTotal is a total waiting time in plain words: minutes or hours
// up to 48 hours, then whole days ("140 days"), as nobody reads "3370.1 h".
func orgWaitTotal(d time.Duration) string {
	if d <= 48*time.Hour {
		return stats.Duration(d)
	}
	days := int(d.Hours()/24 + 0.5)
	return plural(days, "day", "days")
}

// orgBiggestWaitWords name, in the numbers line, what waited in each
// waiting part ("tasks waiting for an agent").
var orgBiggestWaitWords = map[string]string{
	stats.PartAgent:        "tasks waiting for an agent",
	stats.PartFreeTask:     "agents waiting for a free task",
	stats.PartTests:        "pull requests waiting for tests",
	stats.PartFixTests:     "agents fixing failed tests",
	stats.PartFixReview:    "agents fixing after changes were asked",
	stats.PartReviewAgent:  "pull requests waiting for the reviewer agent",
	stats.PartReviewPeople: "pull requests waiting for people to approve",
	stats.PartMerge:        "approved pull requests waiting to be merged",
	stats.PartHeld:         "pull requests held by the rules",
}

// orgBiggestWait is the biggest waiting part named as what waited; a part
// with no words of its own keeps its name.
func orgBiggestWait(part, name string) string {
	if w, ok := orgBiggestWaitWords[part]; ok {
		return w
	}
	return orgSinkName(name)
}

// orgMergedText is a group's merged count: "—" while this copy is young
// and no 7-day report of the group's is held, "at least N" while only
// some are, never a 0 that looks real.
func orgMergedText(rows []orgRow, young bool) string {
	merged, missing := 0, false
	for _, r := range rows {
		merged += r.merged
		missing = missing || !r.hasReport
	}
	switch {
	case !young || !missing:
		return strconv.Itoa(merged)
	case merged > 0:
		return "at least " + strconv.Itoa(merged)
	}
	return "—"
}

// The "Security alerts" column (#343; the owner asked for it, 2026-11-01):
// each repository's open security alerts, as the Setup checker's latest
// rows hold them (setupcheck.AlertsOf), so a visit reads nothing from the
// code host. It is filled per person after the rows are built (withAlerts),
// never in the rows kept for every visit (orgKept), and only for the
// repositories the person may see the alerts of on the code host.

// orgAlertsCell is a repository's "Security alerts" cell from its latest
// Setup rows (ok false: not checked yet): the open count, "100+" when the
// count filled the one page the checker reads, "Off" when alerts are off
// or not given to the app, "—" before the first check or when it
// couldn't be read.
func orgAlertsCell(rows []setupcheck.Row, ok bool) string {
	if !ok {
		return goingNone
	}
	switch st, n := setupcheck.AlertsOf(rows); st {
	case setupcheck.AlertsOn:
		if n >= setupcheck.AlertsCountMax {
			return strconv.Itoa(setupcheck.AlertsCountMax) + "+"
		}
		return strconv.Itoa(n)
	case setupcheck.AlertsOff:
		return "Off"
	}
	return goingNone
}

// orgAlertsCount is the number of security alerts orgAlertsCell shows
// (0 when off or not read).
func orgAlertsCount(rows []setupcheck.Row, ok bool) int {
	if !ok {
		return 0
	}
	if st, n := setupcheck.AlertsOf(rows); st == setupcheck.AlertsOn {
		return min(n, setupcheck.AlertsCountMax)
	}
	return 0
}

// alertsShown reports whether the person on r may see repo's security
// alerts on the code host: write access or more, from the repository list
// sign-in already read (auth.Sessions.CanWrite: no call to the code host;
// false when it doesn't say). Without sign-in, as canEdit: whoever runs
// the server, who sees the same row on the Setup page.
func (s *Server) alertsShown(r *http.Request, repo string) bool {
	if s.Auth == nil {
		return true
	}
	return s.Auth.CanWrite(r, repo)
}

// withAlerts fills d's "Security alerts" cells for the person on r, and
// gives the tables the column when they may see any repository's alerts.
// Others see no value in it, and no column when they see none.
func (s *Server) withAlerts(r *http.Request, d *orgData) {
	if s.Setup == nil {
		return
	}
	shown := false
	fill := func(rows []orgRow) {
		for i := range rows {
			row := &rows[i]
			row.Alerts, row.AlertsShown, row.alertN = "", false, 0
			if !s.alertsShown(r, row.Name) {
				continue
			}
			latest, _, ok := s.Setup.Latest(row.Name)
			row.Alerts, row.AlertsShown = orgAlertsCell(latest, ok), true
			row.alertN = orgAlertsCount(latest, ok)
			shown = true
		}
	}
	for i := range d.Groups {
		fill(d.Groups[i].Rows)
	}
	for i := range d.Groups {
		d.Groups[i].Alerts = shown
	}
}

// orgConflictsCell is a repository's "Conflicts" cell from its latest rows:
// the count, "N+" when there may be more (more open pull requests than
// Mergepace looks at, or some GitHub hasn't worked out yet), "—" when not
// read.
func orgConflictsCell(rows []setupcheck.Row, ok bool) string {
	if !ok {
		return goingNone
	}
	n, more, read := setupcheck.ConflictsOf(rows)
	switch {
	case !read:
		return goingNone
	case more:
		return strconv.Itoa(n) + "+"
	}
	return strconv.Itoa(n)
}

// orgConflictsCount is the number orgConflictsCell shows (0 when not read).
func orgConflictsCount(rows []setupcheck.Row, ok bool) int {
	if !ok {
		return 0
	}
	n, _, read := setupcheck.ConflictsOf(rows)
	if !read {
		return 0
	}
	return n
}

// withConflicts fills d's "Conflicts" cells from the Setup checker's latest
// rows: pull request state anyone who sees the repository can see, and no
// call to the code host per visit.
func (s *Server) withConflicts(d *orgData) {
	fill := func(rows []orgRow) {
		for i := range rows {
			rows[i].Conflicts, rows[i].conflictN = goingNone, 0
			if s.Setup == nil {
				continue
			}
			latest, _, ok := s.Setup.Latest(rows[i].Name)
			rows[i].Conflicts = orgConflictsCell(latest, ok)
			rows[i].conflictN = orgConflictsCount(latest, ok)
		}
	}
	for i := range d.Groups {
		fill(d.Groups[i].Rows)
	}
}

// withNeeds puts l, what needs the person in d's repositories, on the page:
// in each repository's Needs you, in Waiting for you, and as the lines of
// Needs you, those about failing tests first. caps are the organizations'
// lines about their monthly cap (orgCapLines): every page counts the same
// list, and reading a cap on every page would cost each one a read, so they
// show above Needs you and not in it.
func withNeeds(d *orgData, l needslist.List, caps []orgNeed) {
	d.list, d.Needs = &l, l.Count()
	for _, g := range d.Groups {
		for j := range g.Rows {
			row := &g.Rows[j]
			row.needs, row.listed = 0, true
			for _, it := range l.In(row.Name) {
				if !it.Server() { // about no repository, so no row's
					row.needs++
				}
			}
		}
	}
	red := map[string]bool{}
	for _, n := range append(slices.Clone(d.NeedsYou), d.NeedsMore...) {
		red[n.item.ID] = red[n.item.ID] || n.red
	}
	for _, c := range caps {
		d.Limits = append(d.Limits, c.Text)
	}
	var lines []orgNeed
	for _, it := range l.Items {
		text := it.Title
		if it.Repo != "" {
			text = it.Repo + ": " + text
		}
		lines = append(lines, orgNeed{Text: text, Link: it.Href, red: red[it.ID], item: it})
	}
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].red && !lines[j].red })
	d.NeedsYou, d.NeedsMore = lines, nil
	if len(lines) > orgNeedsMax {
		d.NeedsYou, d.NeedsMore = lines[:orgNeedsMax], lines[orgNeedsMax:]
	}
}
