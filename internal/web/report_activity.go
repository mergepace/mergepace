package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/weekrows"
)

// reportQuery is the query of a Report link: the period, the filter and
// how many events.
func reportQuery(days int, show string, limit int, before ...string) string {
	v := url.Values{}
	v.Set("days", strconv.Itoa(days))
	if show != "" {
		v.Set("show", show)
	}
	if limit > activityStep {
		v.Set("limit", strconv.Itoa(limit))
	}
	if len(before) > 0 && before[0] != "" {
		v.Set("before", before[0])
	}
	return v.Encode()
}

// showFilter is the filter ?show= asks for: one of activityFilters' keys,
// Everything ("") for anything else.
func showFilter(r *http.Request) string {
	v := r.URL.Query().Get("show")
	for _, f := range activityFilters {
		if f.Key == v {
			return v
		}
	}
	return ""
}

// showLimit is how many events ?limit= asks for: a multiple of 50 from 50
// up to what is held.
func showLimit(r *http.Request) int {
	n, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || n < activityStep {
		return activityStep
	}
	return min(n/activityStep*activityStep, events.KeepPerRepo)
}

// beforeCursor is where ?before= says the next page of "Changes and
// actions" starts ("" is the newest); the store reads it, and one it can't
// read starts at the newest.
func beforeCursor(r *http.Request) string {
	c := r.URL.Query().Get("before")
	if len(c) > 64 {
		return ""
	}
	return c
}

// inFilter says whether event e belongs to the filter show: Merged is
// pull requests merged, with their audit entries; Problems are failed tests, claims nobody renewed,
// Mergepace's check failing and the tests on main failing; Reviews are
// reviewers' verdicts and approvals; Tasks taken are claims granted; Changes and actions are
// events.AuditKinds.
func inFilter(e events.Event, show string) bool {
	switch show {
	case "merged":
		return e.Kind == events.PRMerged || e.Kind == events.MergeRecorded
	case "problems":
		return e.Kind == events.CIFailed || e.Kind == events.ClaimExpired || e.Kind == events.MainRed ||
			(e.Kind == events.MergeCheck && e.Detail == "failure")
	case "reviews":
		return e.Kind == events.Approved || e.Kind == events.Review
	case "tasks":
		return e.Kind == events.ClaimGranted
	case "changes":
		return events.IsAudit(e.Kind)
	}
	return true
}

// runGroupWindow is how far apart a run's events can be and still be one
// line in the list of what happened.
const runGroupWindow = 5 * time.Minute

// runGroupMax is how many different sentences one line holds.
const runGroupMax = 4

// openedByAgent names the agent that opened a pull request, not the account
// it was opened with (every agent of one person shares that login): evs is
// newest first, and a pr_opened for a task takes the name of whoever last
// took that task before it. One with no such claim in evs keeps the account.
// The list is copied only when a name changes.
func openedByAgent(evs []events.Event) []events.Event {
	var out []events.Event
	claimed := map[string]string{}       // task -> agent that last took it
	for i := len(evs) - 1; i >= 0; i-- { // oldest first
		e := evs[i]
		switch {
		case e.Kind == events.ClaimGranted && e.Task != "" && e.Agent != "":
			claimed[e.Task] = e.Agent
		case e.Kind == events.PROpened && e.Task != "" && claimed[e.Task] != "" && claimed[e.Task] != e.Agent:
			if out == nil {
				out = slices.Clone(evs)
			}
			out[i].Agent = claimed[e.Task]
		}
	}
	if out == nil {
		return evs
	}
	return out
}

// activityRows is repo's recent events that pass the filter show, newest
// first, as one row each, except that one agent's events (the same name,
// start ID included, so the same run) at most runGroupWindow apart are one
// row: their sentences in the order they happened, a repeated one once with
// how many times.
func (s *Server) activityRows(repo, show string, now time.Time) []activityRow {
	return s.groupRows(repo, s.Events.Recent(repo, events.KeepPerRepo), show, now)
}

// groupRows is activityRows for the events evs (newest first).
func (s *Server) groupRows(repo string, evs []events.Event, show string, now time.Time) []activityRow {
	type group struct {
		events []events.Event // newest first
	}
	var groups []*group
	evs = openedByAgent(evs)
	// A merge with an audit sentence shows as that one row, not also as
	// "Pull request #N merged" (#4391).
	audited := map[int]bool{}
	for _, e := range evs {
		if e.Kind == events.MergeRecorded && e.PR > 0 && eventTextAt(e, now) != "" {
			audited[e.PR] = true
		}
	}
	for _, e := range evs {
		if !inFilter(e, show) || eventTextAt(e, now) == "" || (e.Kind == events.PRMerged && audited[e.PR]) {
			continue
		}
		if n := len(groups); n > 0 && e.Agent != "" {
			g := groups[n-1]
			last := g.events[len(g.events)-1]
			if last.Agent == e.Agent && last.At.Sub(e.At) <= runGroupWindow && last.At.Sub(e.At) >= 0 {
				g.events = append(g.events, e)
				continue
			}
		}
		groups = append(groups, &group{events: []events.Event{e}})
	}
	rows := make([]activityRow, 0, len(groups))
	for _, g := range groups {
		newest := g.events[0]
		a := activity{At: newest.At, Text: eventTextAt(newest, now), Title: eventHover(newest)}
		setting := slices.ContainsFunc(g.events, func(e events.Event) bool {
			return e.Kind == events.SettingChanged && !strings.Contains(eventTextAt(e, now), securityDismissedName)
		})
		if newest.PR > 0 {
			a.URL = whyPRPath(repo, newest.PR)
		}
		if len(g.events) > 1 {
			var texts []string
			count := map[string]int{}
			var titles []string
			samePR := true
			for i := len(g.events) - 1; i >= 0; i-- { // oldest first
				e := g.events[i]
				t := eventTextAt(e, now)
				if count[t]++; count[t] == 1 {
					texts = append(texts, t)
				}
				if d := eventHover(e); d != "" && !slices.Contains(titles, d) {
					titles = append(titles, d)
				}
				samePR = samePR && e.PR == newest.PR
			}
			more := 0
			if len(texts) > runGroupMax {
				more = len(texts) - runGroupMax
				texts = texts[:runGroupMax]
			}
			for i, t := range texts {
				if n := count[t]; n > 1 {
					texts[i] = t + " (" + strconv.Itoa(n) + " times)"
				}
			}
			a.Text = strings.Join(texts, "; ")
			if more > 0 {
				a.Text += "; and " + strconv.Itoa(more) + " more"
			}
			a.Title = strings.Join(titles, " · ")
			if !samePR {
				a.URL = ""
			}
		}
		rows = append(rows, activityRow{activity: a, Setting: setting, UndoAt: s.rowUndoAt(repo, g.events, now)})
	}
	return rows
}

// rowUndoAt is where a row's setting changes are undone when none of them
// is a saved setting (undoHrefOf), as a link; "" otherwise.
func (s *Server) rowUndoAt(repo string, evs []events.Event, now time.Time) string {
	at := ""
	for _, e := range evs {
		if e.Kind != events.SettingChanged {
			continue
		}
		p := s.undoHrefOf(repo, eventTextAt(e, now))
		if p == "" || at != "" && p != at {
			return ""
		}
		at = p
	}
	return at
}

// mayChangeBack says whether to show "Change back": only in the filter
// "Changes and actions", and only to someone who may change the rules. The
// check is made only then, so the other filters cost nothing more.
func (s *Server) mayChangeBack(r *http.Request, repo, show string) bool {
	return show == "changes" && s.canEdit(r.Context(), r, repo)
}

// mayUndo is whether the person on r may undo a change Mergepace made at
// repo (the repository's settings, as Rules asks), asked when the Report
// shows one.
func (s *Server) mayUndo(r *http.Request, repo string) func() bool {
	return func() bool { return s.canEdit(r.Context(), r, repo) }
}

// activityList is the list of "Everything that happened" for repo.
// changeBack says whether the viewer may change the repository's rules:
// then, in "Changes and actions", each setting change ends with "Change
// back", a link to Rules › Recent changes, where Restore asks as it always
// does. It is not a new way to change a setting.
func (s *Server) activityList(ctx context.Context, db AuditReader, repo string, days int, show string, limit int, before string, changeBack bool) *activityView {
	v := &activityView{Repo: repo, Days: days, Show: show, Limit: limit}
	if changeBack && show == "changes" {
		v.ChangeBack = repoPath(repo) + "/rules?open=recent#recent-changes"
	}
	now := s.Now()
	if db != nil && show == "changes" && s.fillChanges(ctx, v, db, before, now) {
		// The database's list is filled in.
	} else {
		held := 0
		for _, a := range s.activityRows(repo, show, now) {
			held++
			if held > limit {
				continue
			}
			v.Rows = append(v.Rows, a)
		}
		if held > limit {
			q := reportQuery(days, show, limit+activityStep)
			v.MoreHref = repoPath(repo) + "/report?" + q + "&open=" + weekrows.Merged + "#all"
			v.MorePart = repoPath(repo) + "/report/activity?" + q
		}
	}
	for _, f := range activityFilters {
		q := reportQuery(days, f.Key, 0)
		v.Filters = append(v.Filters, activityFilter{
			Label: f.Label, On: f.Key == show,
			Href: repoPath(repo) + "/report?" + q + "&open=" + weekrows.Merged + "#all",
			Part: repoPath(repo) + "/report/activity?" + q,
		})
	}
	return v
}

// AuditReader reads a repository's audit log from the database, a page at
// a time (store.DB.AuditEvents). Without one, "Changes and actions" shows
// the events held in memory.
type AuditReader interface {
	AuditEvents(ctx context.Context, repo string, before store.AuditCursor, limit int, now time.Time) ([]events.Event, store.AuditCursor, error)
}

// auditReader is the database's audit log, nil without one.
func (s *Server) auditReader() AuditReader {
	r, _ := s.Usage.(AuditReader)
	return r
}

// changesIntro is the first line of "Changes and actions" when it reads the
// database.
const changesIntro = "Changes and actions from the last 400 days, newest first."

// changesUnreadable is what the list says when the database can't be read.
const changesUnreadable = "Older changes can't be read just now. Try again in a minute."

// fillChanges fills v with one page (activityStep events) of the audit log
// from db, starting past the cursor before ("" is the newest). The newest
// page also takes the events held in memory that aren't saved yet, once
// each. A failed read leaves the notice and, on the newest page, the
// events in memory. It reports false when there is no database (the server
// runs without one), and then the list is the events in memory as before.
func (s *Server) fillChanges(ctx context.Context, v *activityView, db AuditReader, before string, now time.Time) bool {
	page, next, err := db.AuditEvents(ctx, v.Repo, store.AuditCursor(before), activityStep, now)
	if errors.Is(err, ErrNoDatabase) {
		return false
	}
	v.Intro = changesIntro
	if err != nil {
		s.Log.Warn("report changes", "repo", v.Repo, "err", err)
		v.Notice = changesUnreadable
		page, next = nil, ""
	}
	evs := page
	if before == "" {
		type key struct {
			at                int64
			kind, agent, task string
			pr                int
			detail            string
		}
		keyOf := func(e events.Event) key {
			return key{e.At.UTC().UnixMicro(), e.Kind, e.Agent, e.Task, e.PR, e.Detail}
		}
		seen := make(map[key]bool, len(page))
		for _, e := range page {
			seen[keyOf(e)] = true
		}
		evs = slices.Clone(page)
		for _, e := range s.Events.Recent(v.Repo, events.KeepPerRepo) {
			if !events.IsAudit(e.Kind) || seen[keyOf(e)] {
				continue
			}
			// Older than this page's last event: a later page has it.
			if next != "" && len(page) > 0 && e.At.Before(page[len(page)-1].At) {
				continue
			}
			evs = append(evs, e)
		}
		slices.SortStableFunc(evs, func(a, b events.Event) int { return b.At.Compare(a.At) })
	}
	v.Rows = s.groupRows(v.Repo, evs, "changes", now)
	if next != "" {
		q := reportQuery(v.Days, v.Show, 0, string(next))
		v.MoreHref = repoPath(v.Repo) + "/report?" + q + "&open=" + weekrows.Merged + "#all"
		v.MorePart = repoPath(v.Repo) + "/report/activity?" + q
	}
	return true
}

// reportActivity is the list of "Everything that happened" alone, for the
// filters and "Show older" when script runs.
func (s *Server) reportActivity(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	s.render(w, "report", "activity", s.activityList(r.Context(), s.auditReader(), repo, s.days(r, repo), showFilter(r), showLimit(r), beforeCursor(r), s.mayChangeBack(r, repo, showFilter(r))))
}

// The Overview's "What happened" shows the newest events, no more.
const happenedRows = 10

// happenedFor is the Overview's "What happened" (#281): the Report's list
// (activityList, so the filters and the text are the same) cut to the last
// 10, with its filters and "Everything that happened" pointing at the
// Overview and the Report.
func (s *Server) happenedFor(repo, show string) *activityView {
	v := s.activityList(context.Background(), nil, repo, 7, show, happenedRows, "", false)
	v.MoreHref, v.MorePart = "", ""
	v.AllHref = repoPath(repo) + "/report?" + reportQuery(7, show, 0) + "&open=" + weekrows.Merged + "#all"
	for i, f := range activityFilters {
		href := repoPath(repo)
		if f.Key != "" {
			href += "?show=" + f.Key
		}
		v.Filters[i].Href = href + "#act"
	}
	return v
}
