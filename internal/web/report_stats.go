package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/weekrows"
)

// reportStatsViewFor reads repo's stats for the period and builds the
// sections. It reads the stored rows only.
//
// It says nothing about who looks but seeUsage, as it is kept and shown to
// others (reportNumbers), which adds the changes the viewer may undo. facts are
// the saved git-host facts (reportFactsFor).
func (s *Server) reportStatsViewFor(ctx context.Context, repo string, days int, seeUsage bool, facts *reportFacts) *reportStatsView {
	v := &reportStatsView{host: hostInfo(s.Router, repo)}
	if s.Events != nil {
		kept := s.Events.KeptLonger(repo)
		v.Flaky = reportFlakyFor(stats.Flaky(kept, s.Now()))
		from, to := statsPeriod(days, s.Now())
		v.RedTime = reportMainRedFor(mainEpisodes(ctx, s, repo, from), from, to, s.Now())
	}
	aFrom, aTo := statsPeriod(days, s.Now())
	v.AppErrors = reportAppErrorsFor(ctx, s.TaskHooks, s.Log, repo, aFrom, aTo)
	x := s.statsStore()
	if x == nil {
		v.NoDatabase = true
		if base := s.docsOutside(); base != "" {
			v.HostingDoc = base + "/hosting.md"
		}
		return v
	}
	now := s.Now()
	from, to := statsPeriod(days, now)
	v.Quarantine = s.quarantineFor(ctx, repo, from, to, days)
	repos := []string{repo}
	rd, err := readReport(ctx, x, repo, days, now)
	var rows statsRows
	if err == nil {
		rows, err = rd.within(ctx, from, to)
	}
	if err != nil {
		s.Log.Warn("report stats", "repo", repo, "err", err)
		v.Failed = msgStatsFailed
		return v
	}
	sf := s.statsFactsOf(ctx, repos, facts)
	rd.facts = &sf
	a := sumStats(repos, days, now, rows, sf)
	v.NoData = a.State == statsNoDataYet
	if a.State == statsNoCheck {
		v.NoCheck, v.SetupAt = msgStatsNoCheck, setupAt(repo)
	}
	v.Lost = reportLostLines(a.MayBeIncomplete)
	v.Dropped = reportDroppedLine(s.Events.DroppedTotal())
	v.Few = reportFewDays(a, rows, from, to)
	shown := s.shownAt(ctx, repo, &a, now)
	v.window, v.inWindow = shown.window, shown.inWindow
	v.suggestions(s, repo, a)
	flow := reportFlowOf(a, mergedNumbersOf(rows.pulls, from, to), flowNowFor(ctx, s.Router, repo, now, s.usageNow))
	v.Flow = flowStripFrom(flow)
	endedFlow, endedN := endedFlowOf(rows.pulls, from, to)
	v.ended = endedN
	v.timeStack, v.timeTotal = timeStackOf(endedFlow, endedN)
	if v.timeStack != nil {
		v.timeLine = "Average change: " + stats.Duration(v.timeTotal) + " from start to finish, closed ones included."
	}
	if mostlyUnknown(a) {
		v.timeStack, v.timeLine = nil, "Not known for most of the time: Mergepace's check didn't run on these pull requests."
	}
	w, weeks, ok := s.weeklyReviewWeeks(ctx, rd, seeUsage, func(href string) string { return href })
	v.mergedBars = mergedPerDay(rows.pulls, from, to, weeks.Last.Merged, ok)
	if ok {
		v.weekThis, v.weekLast, v.hasWeek = weeks.This.Merged, weeks.Last.Merged, true
		v.Week = w
		wFrom, wTo := statsPeriod(weekDays, now)
		pFrom, pTo := statsPeriod(weekDays, now.AddDate(0, 0, -weekDays))
		v.WeekThis, v.WeekLast = "This week, "+periodWords(wFrom, wTo), "Last week, "+periodWords(pFrom, pTo)
	}
	if !v.NoData {
		v.Counted = true
		m := mergedNumbersOf(rows.pulls, from, to)
		v.Merged, v.MayBeLow = m.N, lostIn(rows.days)
		if m.N > 0 {
			v.MergeUsual, v.MergeSlow = stats.Duration(m.Usual), stats.Duration(m.Slow)
		}
		v.Stopped, v.StoppedMinutes = a.Wasted.TestsStopped, int(a.Wasted.TestsStoppedMinutes)
		v.MainRed = "none failing"
		v.mainRed = mainRedIn(rows.days)
		if red := v.mainRed; red > 0 {
			v.MainRed = stats.Duration(red) + " failing"
		}
	}
	if h, ok := s.headlineOver(ctx, rd, days); ok {
		v.usual = h.This.ReadyMedian
		v.greenText, v.green = weekrows.MainShare(h)
		v.HeadlineBefore = "the " + strconv.Itoa(days) + " days before"
		tiles := headlineTilesFor(h, v.HeadlineBefore, func(key string) string { return weekrows.At(repoPath(repo), days, headlineAnchor(key)) })
		for i, r := range digest.HeadlineRows(h) {
			v.Headline = append(v.Headline, reportHeadline{weekTile: tiles[i], Key: r.Key})
			if r.Key == digest.HeadlineReady && r.Sub != "" {
				v.ReadyToMerged = r.Value + ", " + r.Sub
			}
		}
	}
	if err := v.agents(ctx, x, repos, from, to, rows.agents, mergedIn(rows.pulls, from, to)); err != nil {
		s.Log.Warn("report agents", "repo", repo, "err", err)
		v.NoAgents = true
	}
	if err := v.usageOf(ctx, s, s.reportUsageReader(), repo, rows, from, to, seeUsage); err != nil {
		s.Log.Warn("report usage", "repo", repo, "err", err)
	}
	if !v.NoData {
		v.moreOf(ctx, s, rd, rows, from, to)
	}
	prevented, counted := preventedIn(ctx, s, repo, from, to)
	if counted {
		v.preventedOf(prevented, days)
	}
	v.firstCheckOf(ctx, s, repo, from, to, days)
	v.Trains = s.reportTrainsFor(ctx, repo, from, to)
	if v.NoData {
		return v
	}
	v.time(a, rows, s, repo, from, to)
	idle, runs := idleRunsIn(rows.agents)
	v.runs, v.runsIdle = runs, idle
	v.Wasted = reportWastedLines(a.Wasted, idle, runs)
	if counted {
		v.Wasted = append(v.Wasted, emptyStartsLine(prevented))
	}
	return v
}

// reportRead is the stored rows one visit to the Report needs: every period
// its parts sum (its own, this week, last week, the days before) cut from one
// read of the widest, so no row is read twice. Made without wide, each period
// is read by itself.
type reportRead struct {
	x    StatsStore
	repo string
	now  time.Time
	from time.Time  // wide's first day; its last is now's
	wide *statsRows // nil: not read, or too many rows for one read
	// facts are the settings and launchers the suggestions need, read once;
	// nil reads them as ever (statsFacts).
	facts *statsFacts
	// red are the episodes of main's failing tests, by the time read from.
	red map[time.Time][]stats.RedEpisode
}

// readReport reads what the Report of repo over the last days days needs.
func readReport(ctx context.Context, x StatsStore, repo string, days int, now time.Time) (*reportRead, error) {
	rd := &reportRead{x: x, repo: repo, now: now}
	from, to := statsPeriod(2*max(days, weekDays), now)
	rows, err := readStatsRows(ctx, x, []string{repo}, from, to, now)
	switch {
	case err == nil:
		rd.from, rd.wide = from, &rows
	case !errors.Is(err, store.ErrTooManyStats):
		return nil, err
	}
	return rd, nil
}

// within is the rows of [from, to] (UTC dates), as readStatsRows reads them.
func (rd *reportRead) within(ctx context.Context, from, to time.Time) (statsRows, error) {
	if rd.wide == nil || from.Before(rd.from) {
		return readStatsRows(ctx, rd.x, []string{rd.repo}, from, to, rd.now)
	}
	return rowsWithin(*rd.wide, from, to, rd.now), nil
}

// episodes is mainEpisodes since from, read once.
func (rd *reportRead) episodes(ctx context.Context, s *Server, from time.Time) []stats.RedEpisode {
	eps, ok := rd.red[from]
	if !ok {
		eps = mainEpisodes(ctx, s, rd.repo, from)
		if rd.red == nil {
			rd.red = map[time.Time][]stats.RedEpisode{}
		}
		rd.red[from] = eps
	}
	return eps
}

// rowsWithin is the part of rows, read over a longer period ending now, that
// readStatsRows reads for [from, to] (UTC dates): the same conditions as the
// store's reads (internal/store/stats.go). The lists are new ones.
func rowsWithin(rows statsRows, from, to, now time.Time) statsRows {
	end := to.AddDate(0, 0, 1)
	in := func(t time.Time) bool { return !t.Before(from) && t.Before(end) }
	openOrIn := func(ended time.Time) bool { return ended.IsZero() || in(ended) }
	since := from
	if dayAgo := now.Add(-24 * time.Hour); dayAgo.Before(since) {
		since = dayAgo
	}
	day := func(d store.StatsDay) bool { return in(d.Day) }
	return statsRows{
		days:     rowsWhere(rows.days, day),
		agents:   rowsWhere(rows.agents, day),
		pulls:    rowsWhere(rows.pulls, func(p store.StatsPull) bool { return openOrIn(p.Ended) }),
		tasks:    rowsWhere(rows.tasks, func(t store.StatsTask) bool { return openOrIn(t.Ended) }),
		files:    rowsWhere(rows.files, func(f store.StatsFile) bool { return in(f.Day) }),
		blockers: rowsWhere(rows.blockers, func(b store.StatsBlocker) bool { return in(b.Day) }),
		breaks: rowsWhere(rows.breaks, func(b store.StatsBreak) bool {
			return b.FailingFrom.Before(end) && (b.FailingTo.IsZero() || !b.FailingTo.Before(from))
		}),
		runs: rowsWhere(rows.runs, func(r store.StatsRun) bool {
			return !r.Started.Before(since) || r.Ended.IsZero() || !r.Ended.Before(since)
		}),
		flow: rowsWhere(rows.flow, func(d stats.FlowDay) bool { return in(d.Date) }),
	}
}

// rowsWhere is the rows that keep says, in a list of their own.
func rowsWhere[T any](rows []T, keep func(T) bool) []T {
	var out []T
	for _, r := range rows {
		if keep(r) {
			out = append(out, r)
		}
	}
	return out
}

// periodWords names the days [from, to] (UTC dates): "7–13 Nov",
// "31 Oct–6 Nov", or "13 Nov" for one day.
func periodWords(from, to time.Time) string { return periodSpan(from, to, "2 Jan", "–") }

// periodSpan names the days [from, to] (UTC dates) with layout for a day
// and sep between the first and the last; the month is said once when both
// are in it.
func periodSpan(from, to time.Time, layout, sep string) string {
	from, to = from.UTC(), to.UTC()
	switch {
	case from.Equal(to):
		return to.Format(layout)
	case from.Month() == to.Month() && from.Year() == to.Year():
		return from.Format("2") + sep + to.Format(layout)
	}
	return from.Format(layout) + sep + to.Format(layout)
}

// mergedIn is the agent pull requests merged in [from, to] (UTC dates):
// the one count of merged pull requests the Report's tile, This week vs
// last week and the Usage section's "Per merged pull request" all use.
func mergedIn(pulls []store.StatsPull, from, to time.Time) []store.StatsPull {
	end := to.AddDate(0, 0, 1)
	var out []store.StatsPull
	for _, p := range pulls {
		if p.Outcome == stats.OutcomeMerged && !p.Ended.Before(from) && p.Ended.Before(end) {
			out = append(out, p)
		}
	}
	return out
}

// mergedNumbers is mergedIn's pull requests counted: how many, the middle
// time to merge and the slowest 1 in 10 (the one taking longer than 9 in
// 10). The Report's tiles, This week vs last week and the Overview's This
// week all take them from here (#3266).
type mergedNumbers struct {
	N           int
	Usual, Slow time.Duration
}

func mergedNumbersOf(pulls []store.StatsPull, from, to time.Time) mergedNumbers {
	var took []time.Duration
	for _, p := range mergedIn(pulls, from, to) {
		took = append(took, p.Ended.Sub(p.Opened))
	}
	m := mergedNumbers{N: len(took), Usual: median(took)}
	if len(took) > 0 {
		slices.Sort(took)
		// Nearest rank, as the read from GitHub counts its 1 in 10.
		m.Slow = took[max(0, int(math.Ceil(0.9*float64(len(took))))-1)]
	}
	return m
}

// lostIn reports whether a day of the repository's own rows lost events:
// its numbers then show "may be low", on the tiles and in This week vs
// last week alike.
func lostIn(days []store.StatsDay) bool {
	for _, d := range days {
		if d.Agent == "" && d.MayBeIncomplete {
			return true
		}
	}
	return false
}

// runIdleOf is the runs of one agent row that did nothing: those that
// checked in and did nothing, and the starts that never checked in.
func runIdleOf(d store.StatsDay) int { return d.RunsIdle + d.RunsSilent }

// idleRunsIn is the runs that did nothing and all runs of the agents'
// rows (accounts left out): the one count Wasted work, This week vs last
// week and the Agents table (row by row) show.
func idleRunsIn(agents []store.StatsDay) (idle, runs int) {
	for _, d := range agents {
		if d.Account || d.Agent == "" {
			continue
		}
		idle += runIdleOf(d)
		runs += d.Runs
	}
	return idle, runs
}

// suggestions fills "What to change": problems first, as stats.Suggest
// orders them, with what Mergepace already does after them. The ones at
// the indexes in v.inWindow are shown as the change Mergepace made
// instead (Applied).
func (v *reportStatsView) suggestions(s *Server, repo string, a statsAnswer) {
	applied := v.inWindow
	if v.NoData {
		v.TooFew = stats.NotEnoughYet(0)
		return
	}
	if !stats.EnoughData(a.EndedPulls) {
		v.TooFew = stats.NotEnoughYet(a.EndedPulls)
		return
	}
	var todo, done, notHere []reportSuggestion
	for i, sg := range a.Suggestions {
		if applied[i] {
			continue
		}
		o := s.orgSuggestionOf(repo, a, sg)
		r := reportSuggestion{orgSuggestion: o, Why: sg.Why}
		switch {
		case sg.Kind == string(stats.KindDone):
			r.Done, r.Label, r.Tone, r.Unavailable = true, "Already on", toneGrey, false
			done = append(done, r)
		case r.Unavailable:
			notHere = append(notHere, r)
		default:
			if strings.HasPrefix(r.Href, "/") {
				r.Link = reportOpenSetting
			}
			todo = append(todo, r)
		}
	}
	shown := append(todo, done...)
	v.NotHere = notHere
	if len(shown) == 0 {
		// Nothing to do here: the ones this server can't open stay folded.
		if len(applied) > 0 {
			return // the change Mergepace made is shown instead
		}
		v.Nothing = stats.NothingToSuggest()
		return
	}
	if len(shown) > reportTopOpen {
		v.Suggestions, v.More = shown[:reportTopOpen], shown[reportTopOpen:]
	} else {
		v.Suggestions = shown
	}
	v.Count = plural(len(shown), "suggestion", "suggestions")
}

// Anchor is the id of this suggestion in What to change, where its tile
// links to.
func (r reportSuggestion) Anchor() string { return "suggestion-" + r.id }

// reportTopOpen is how many suggestions What to change shows open; the
// rest fold under "N other suggestions".
const reportTopOpen = 3

// reportOpenSetting is the link of a suggestion that opens one of
// Mergepace's own pages (Report mockup, design check of 20 Nov).
const reportOpenSetting = "Open the setting"

// reportFewDays is the few_days note: where counting began when that is
// inside the period, and how few pull requests there are. "" when there
// are enough.
func reportFewDays(a statsAnswer, rows statsRows, from, to time.Time) string {
	if a.State == statsNoDataYet || stats.EnoughData(a.EndedPulls) {
		return ""
	}
	var since time.Time
	for _, d := range rows.days {
		if since.IsZero() || d.Day.Before(since) {
			since = d.Day
		}
	}
	out := ""
	if since = since.UTC(); !since.IsZero() && since.After(from) {
		shown := int(to.Sub(since)/(24*time.Hour)) + 1
		out = "Counting since " + since.Format("Mon 2 Jan") + ", so the " + strconv.Itoa(a.Days) + " days show only " + strconv.Itoa(shown) + ". "
	}
	return out + "Only " + strconv.Itoa(a.EndedPulls) + " pull requests from agents so far; the numbers get more useful with more."
}

// reportDroppedLine is the note that n events were dropped before they
// could be saved since this server started; "" for none.
func reportDroppedLine(n int) string {
	switch {
	case n <= 0:
		return ""
	case n == 1:
		return "1 event was dropped before it could be saved since this server started, so the numbers of its day may be low. Whoever runs this server can find why in its log (\"events were dropped\")."
	}
	return digits(n) + " events were dropped before they could be saved since this server started, so the numbers of those days may be low. Whoever runs this server can find why in its log (\"events were dropped\")."
}

// reportLostLines is the events_lost note: one line for all the days,
// oldest first, with runs of days given as a range ("15–17 Nov").
func reportLostLines(days []string) []string {
	var ts []time.Time
	for _, d := range days {
		if t, err := time.Parse(time.DateOnly, d); err == nil {
			ts = append(ts, t)
		}
	}
	if len(ts) == 0 {
		return nil
	}
	slices.SortFunc(ts, func(a, b time.Time) int { return a.Compare(b) })
	if len(ts) == 1 {
		return []string{"Some events from " + ts[0].Format("Mon 2 Jan") + " were lost, so that day's numbers may be low."}
	}
	var parts []string
	for i := 0; i < len(ts); {
		j := i
		for j+1 < len(ts) && ts[j+1].Sub(ts[j]) <= 24*time.Hour+time.Hour {
			j++
		}
		switch {
		case j == i:
			parts = append(parts, ts[i].Format("2 Jan"))
		case ts[i].Month() == ts[j].Month():
			parts = append(parts, ts[i].Format("2")+"–"+ts[j].Format("2 Jan"))
		default:
			parts = append(parts, ts[i].Format("2 Jan")+"–"+ts[j].Format("2 Jan"))
		}
		i = j + 1
	}
	return []string{"Some events from " + strings.Join(parts, ", ") + " were lost, so those days' numbers may be low."}
}

// time fills "Where the time went": the biggest time sink, every part
// with its numbers, the line for what isn't known, and the slowest pull
// requests.
func (v *reportStatsView) time(a statsAnswer, rows statsRows, s *Server, repo string, from, to time.Time) {
	var top int64
	var working, unknown int64
	for _, p := range a.Parts {
		switch {
		case p.Part == stats.PartWorking:
			working = p.Seconds
		case p.Part == stats.PartUnknown:
			unknown = p.Seconds
		default:
			top = max(top, p.Seconds)
		}
	}
	pct := func(share float64) string { return strconv.Itoa(int(share*100+0.5)) + "%" }
	for _, p := range a.Parts {
		if p.Part == stats.PartWorking || p.Part == stats.PartUnknown {
			continue
		}
		rp := reportPart{Name: p.Name, Hours: stats.Duration(secondsOf(p.Seconds)), Average: "—", Started: p.Started,
			Share: pct(p.Share), Seconds: float64(p.Seconds), Max: float64(top), Biggest: p.Seconds == top && top > 0}
		if p.Started > 0 {
			rp.Average = stats.Duration(secondsOf(p.AverageSeconds))
		}
		v.Parts = append(v.Parts, rp)
	}
	if big := a.BiggestWait; big != nil {
		v.SinkTitle = "Most waiting: " + orgSinkName(big.Name) + "."
		v.SinkText = stats.Duration(secondsOf(big.Seconds)) + ", " + pct(big.Share) + " of all waiting."
		if !mostlyUnknown(a) { // a share of the little that is known misleads
			v.BigName, v.BigShare = orgSinkName(big.Name), pct(big.Share)
		}
	}
	if unknown > 0 {
		v.NotKnown = "Not known: " + stats.Duration(secondsOf(unknown)) +
			" after pull requests opened (Mergepace's check isn't running here). Not counted as waiting."
	}
	v.WaitTotal = stats.Duration(secondsOf(a.WaitingSeconds))
	v.WorkTotal = stats.Duration(secondsOf(working))
	v.Slow = s.slowestPulls(repo, rows.pulls, from, to)
}

// mostlyUnknown reports whether more of the pull requests' time is not
// known (Mergepace's check didn't run) than is: shares and averages of the
// rest say nothing about a usual change.
func mostlyUnknown(a statsAnswer) bool {
	var known, unknown int64
	for _, p := range a.Parts {
		if p.Part == stats.PartUnknown {
			unknown += p.Seconds
		} else {
			known += p.Seconds
		}
	}
	return unknown > known
}

// slowestPulls are the agent pull requests that ended in the period with
// the most time in their parts, slowest first (the lower number first when
// equal), each with its parts, most time first.
func (s *Server) slowestPulls(repo string, pulls []store.StatsPull, from, to time.Time) []slowPull {
	fromAt, toAt := from, to.AddDate(0, 0, 1)
	var out []slowPull
	for _, p := range pulls {
		if p.Outcome == stats.OutcomeOpen || p.Ended.Before(fromAt) || !p.Ended.Before(toAt) {
			continue
		}
		type seg struct {
			name string
			secs int64
		}
		var segs []seg
		var total int64
		for _, n := range partNames {
			if part, ok := p.Parts[n.part]; ok && n.part != stats.PartUnknown && part.Seconds > 0 {
				segs = append(segs, seg{n.name, part.Seconds})
				total += part.Seconds
			}
		}
		if total == 0 {
			continue
		}
		sort.SliceStable(segs, func(i, j int) bool { return segs[i].secs > segs[j].secs })
		text := make([]string, len(segs))
		for i, g := range segs {
			text[i] = g.name + " " + stats.Duration(secondsOf(g.secs))
		}
		out = append(out, slowPull{PR: "#" + strconv.Itoa(p.PR), URL: whyPRPath(repo, p.PR), Agent: p.Agent,
			Total: stats.Duration(secondsOf(total)), Parts: strings.Join(text, " · "), secs: total, num: p.PR})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].secs != out[j].secs {
			return out[i].secs > out[j].secs
		}
		return out[i].num < out[j].num
	})
	return out[:min(len(out), slowestPulls)]
}

// reportWastedLines are the "Wasted work" counts (design, "Wasted work"),
// with tasks given back and tasks that ran out of time apart. idle and
// runs are idleRunsIn's: the runs that did nothing are counted as the
// Agents table counts them.
func reportWastedLines(w statsWasted, idle, runs int) []string {
	n := strconv.Itoa
	return []string{
		"Runs that did nothing: " + n(idle) + " of " + n(runs) + ".",
		"Tasks taken that ended without a pull request: " + n(w.TasksNoPR) + " (" + n(w.TasksGivenBack) + " given back, " +
			n(w.TasksRanOut) + " ran out of time).",
		"Test runs stopped by a newer push: " + n(w.TestsStopped) + "; the tests had run up to " +
			plural(int(w.TestsStoppedMinutes), "minute", "minutes") + ".",
		"Pull requests closed and started again: " + n(w.PRsRedone) + ".",
		closedLine(w),
		w.mainTotals().Sentence(),
	}
}

// closedLine is the pull requests that closed without merging, on a line of
// their own: no run is wasted for it (#1576).
func closedLine(w statsWasted) string {
	return "Pull requests closed without merging: " + strconv.Itoa(w.PRsClosed) + ". They were open or in work for " + stats.Duration(secondsOf(w.TimeThrownSeconds)) + " in all, waiting included."
}

// reportAgentTotals is one agent's or account's numbers over the period.
type reportAgentTotals struct {
	name                                       string
	tasks, back, prs, merged, changes, reviews int
	runs, idle, reviewerRuns                   int
	ttm                                        stats.Histogram
}

// agents fills "Agents" from the stored per agent rows: one row per stable
// agent name (the rows are kept by it, so two start IDs of one agent are
// one), accounts apart, and the reviews made on the code host. days are the
// agents' and accounts' rows of the period (statsRows.agents). merged are
// the pull requests the Merged number counts: each agent's are counted from
// them, so they add up to it.
func (v *reportStatsView) agents(ctx context.Context, x StatsStore, repos []string, from, to time.Time, days []store.StatsDay, merged []store.StatsPull) error {
	host, err := x.StatsHostReviews(ctx, repos, from, to)
	if err != nil {
		return err
	}
	byAgent, byAccount := map[string]*reportAgentTotals{}, map[string]*reportAgentTotals{}
	for _, d := range days {
		m := byAgent
		if d.Account {
			m = byAccount
		}
		name := d.Agent
		if !d.Account {
			// Rows that differ only by start ID or launcher are one agent
			// on screen, so they are one row.
			name = shownName(name)
		}
		key := strings.ToLower(strings.TrimSpace(name))
		t := m[key]
		if t == nil {
			t = &reportAgentTotals{name: name}
			m[key] = t
		}
		t.tasks += d.TasksTaken
		t.back += d.TasksGivenBack
		t.prs += d.PRs
		t.merged += d.Merged
		t.changes += d.ChangesAsked
		t.reviews += d.Reviews
		t.runs += d.Runs
		t.idle += runIdleOf(d)
		t.reviewerRuns += d.ReviewerRuns
		for i := range t.ttm {
			t.ttm[i] += d.TimeToMerge[i]
		}
	}
	usualOf := func(h stats.Histogram) string {
		longest := stats.Buckets[len(stats.Buckets)-1]
		switch u := usual(h); {
		case u > longest: // past the last step, so how far isn't known
			return "over " + stats.Duration(longest)
		case u > 0:
			return stats.Duration(u)
		}
		return "—"
	}
	built := map[string]int{}
	for _, p := range merged {
		if k := strings.ToLower(strings.TrimSpace(shownName(p.Agent))); k != "" {
			built[k]++
		}
	}
	n := strconv.Itoa
	for _, k := range sortedMapKeys(byAgent) {
		t := byAgent[k]
		// Reviewers don't take tasks; builders don't review.
		reviewer := t.reviewerRuns > 0 || t.reviews > 0
		if len(built) > 0 { // else no pull request says who built it: the saved count
			t.merged = built[k]
		}
		if reviewer && t.tasks == 0 {
			// It only asked about the pull requests saved under its name.
			t.merged, t.prs = 0, 0
		}
		r := reportAgent{Name: t.name, Tasks: n(t.tasks), PRs: n(t.prs), Merged: n(t.merged), Rounds: "—", Usual: usualOf(t.ttm),
			Runs: n(t.runs), DidNothing: "—", GivenBack: n(t.back), Reviews: n(t.reviews)}
		if t.merged > 0 {
			r.Rounds = strconv.FormatFloat(float64(t.changes)/float64(t.merged), 'f', 1, 64)
		}
		if t.runs > 0 {
			r.DidNothing = n(t.idle) + " of " + n(t.runs)
			r.Idle = t.idle*2 >= t.runs
		}
		if reviewer && t.tasks == 0 {
			r.Tasks, r.GivenBack = "—", "—"
		}
		if !reviewer {
			r.Reviews = "—"
		}
		r.key, r.merged, r.reviews, r.reviewer = k, t.merged, t.reviews, reviewer
		v.Reviews += t.reviews
		v.Agents = append(v.Agents, r)
	}
	for _, k := range sortedMapKeys(byAccount) {
		t := byAccount[k]
		v.Accounts = append(v.Accounts, reportAccount{Name: t.name, PRs: n(t.prs), Merged: n(t.merged), Usual: usualOf(t.ttm)})
	}
	type verdicts struct{ approved, changes int }
	accounts := map[string]*verdicts{}
	for _, h := range host {
		a := accounts[h.Account]
		if a == nil {
			a = &verdicts{}
			accounts[h.Account] = a
		}
		a.approved += h.Approved
		a.changes += h.ChangesAsked
	}
	var parts []string
	for _, k := range sortedMapKeys(accounts) {
		a := accounts[k]
		if a.approved+a.changes > 0 {
			parts = append(parts, k+" "+n(a.approved)+" approved, "+n(a.changes)+" changes asked")
		}
	}
	if len(parts) > 0 {
		v.HostReviews = "Reviews on " + v.HostTitle() + " (by account, not by agent): " + strings.Join(parts, "; ") + "."
	}
	v.NoAgents = len(v.Agents) == 0 && len(v.Accounts) == 0 && v.HostReviews == ""
	return nil
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// preventedIn is what Mergepace prevented in [from, to] (UTC dates), counted
// once for the parts of the Report that say it. ok is false when it can't be
// read: those parts are left out, with a line in the log and no error on the
// page.
func preventedIn(ctx context.Context, s *Server, repo string, from, to time.Time) (groups []stats.PreventedGroup, ok bool) {
	c, _ := s.Usage.(PreventedCounter)
	if c == nil {
		return nil, false
	}
	// One grouped count over the period only: never a read of every event.
	groups, err := c.PreventedCounts(ctx, repo, from, to.AddDate(0, 0, 1))
	if err != nil {
		s.Log.Warn("report prevented", "repo", repo, "err", err)
		return nil, false
	}
	return groups, true
}

// preventedOf fills the Usage section's "What Mergepace prevented" over the
// last days days from the counts (preventedIn).
func (v *reportStatsView) preventedOf(groups []stats.PreventedGroup, days int) {
	p := stats.PreventedOf(groups)
	// What the watchdog fixed is no usage figure: every viewer sees it.
	v.SelfHealed = selfHealedOf(p.SelfHealed, days)
	if v.Usage == nil || v.Usage.Hidden || v.Usage.Failed {
		return
	}
	v.Usage.Prevented = reportPreventedOf(p)
}

// reportSelfHealed is "Mergepace fixed by itself" (#3952): how often each
// kind of stall ended by itself in the period. A kind that fires every day
// is a bug to file (#3938). Total is 0 when nothing was fixed; then Lines is
// empty and the card says so.
type reportSelfHealed struct {
	Total int
	Hint  string
	Lines []string
}

// selfHealWords is each self-heal, by the invariant's name, in plain words.
// A name it doesn't know is shown as it is, so a new kind still counts.
var selfHealWords = map[string]string{
	"idle_team":           "agent started because tasks were ready and nobody was working",
	"approved_not_merged": "merge checked again for a pull request that was green and approved",
	"merge_stop_stale":    "merge stop ended after main was green again",
}

// selfHealedOf words the watchdog's counts over the last days days, in
// plain words, the kinds in a fixed order and unknown ones last.
func selfHealedOf(by map[string]int, days int) *reportSelfHealed {
	out := &reportSelfHealed{}
	names := make([]string, 0, len(by))
	for k, n := range by {
		if n > 0 {
			names = append(names, k)
		}
	}
	order := func(k string) int {
		i := slices.Index([]string{"idle_team", "approved_not_merged", "merge_stop_stale"}, k)
		if i < 0 {
			return 99
		}
		return i
	}
	slices.SortFunc(names, func(a, b string) int { return cmp.Or(cmp.Compare(order(a), order(b)), strings.Compare(a, b)) })
	for _, k := range names {
		out.Total += by[k]
		w := selfHealWords[k]
		if w == "" {
			w = strings.ReplaceAll(k, "_", " ")
		}
		line := strconv.Itoa(by[k]) + " " + w
		if by[k] != 1 {
			line = strconv.Itoa(by[k]) + " × " + w
		}
		out.Lines = append(out.Lines, line)
	}
	when := "in the last " + strconv.Itoa(days) + " days"
	if days == weekDays {
		when = "this week"
	}
	out.Hint = "none " + when
	if out.Total > 0 {
		out.Hint = strconv.Itoa(out.Total) + " " + when
	}
	return out
}

// reportPreventedOf words the counts. A count of 0 is left out, and tasks
// set aside too: nothing records that yet, so 0 is not a known fact.
func reportPreventedOf(p stats.Prevented) *reportPrevented {
	out := &reportPrevented{}
	plural := func(n int, one, many string) string {
		if n == 1 {
			return fmt.Sprintf("1 %s", one)
		}
		return fmt.Sprintf("%d %s", n, many)
	}
	reasons := make([]string, 0, len(p.StartsHeld))
	for r, n := range p.StartsHeld {
		// While main is broken only merges wait: agents still start.
		if n > 0 && r != string(dispatch.HoldMainBroken) {
			reasons = append(reasons, r)
		}
	}
	sort.Strings(reasons)
	for _, r := range reasons {
		w := startHeldWords[r]
		if w == "" {
			w = "for another reason (" + strings.ReplaceAll(r, "_", " ") + ")"
		}
		out.Lines = append(out.Lines, plural(p.StartsHeld[r], "agent start", "agent starts")+" held back "+w)
	}
	if p.FileClashes > 0 {
		out.Lines = append(out.Lines, plural(p.FileClashes, "time an agent was sent to other work", "times an agent was sent to other work")+" because another agent was changing the same files")
	}
	if p.RunsStopped > 0 {
		out.Lines = append(out.Lines, plural(p.RunsStopped, "run", "runs")+" stopped at the run limit")
	}
	if p.TasksSetAside > 0 {
		out.Lines = append(out.Lines, plural(p.TasksSetAside, "task", "tasks")+" set aside after too many rounds of review")
	}
	if len(out.Lines) == 0 {
		out.Nothing = msgNothingPrevented
	}
	return out
}

// reportAppErrors is the Report's "Errors from your app" section: how many
// were fixed and stayed quiet, the usual time from first seen to fixed, how
// many came back, and how often a task that waited for another's fix saw its
// own error stay quiet (docs/design/errors, "What a person sees", "How we'll
// know"). It is built from the saved errors only, never a read of another
// service.
type reportAppErrors struct {
	// Count is the fold's summary ("3 fixed").
	Count string
	Rows  [][2]string // each a measure and its number
	Note  string
}

// reportAppErrorsFor builds the section for the period from..to (to is the
// start of the last day), nil when nothing happened to an error in it or
// the errors can't be read.
func reportAppErrorsFor(ctx context.Context, hooks any, log *slog.Logger, repo string, from, to time.Time) *reportAppErrors {
	kinds, watches, ok := appErrorsRead(ctx, hooks, log, repo)
	if !ok {
		return nil
	}
	return reportAppErrorsOf(stats.ErrorNumbersFor(kinds, watches, from, to.AddDate(0, 0, 1)))
}

// reportAppErrorsOf says n in plain words; nil when n has nothing.
func reportAppErrorsOf(n stats.ErrorNumbers) *reportAppErrors {
	if !n.Any() {
		return nil
	}
	v := &reportAppErrors{Count: strconv.Itoa(n.Fixed) + " fixed"}
	v.Rows = append(v.Rows, [2]string{"Errors fixed and quiet since", strconv.Itoa(n.Fixed)})
	took := "not known yet"
	if n.Median > 0 {
		took = stats.Duration(n.Median)
	}
	v.Rows = append(v.Rows, [2]string{"Usual time from first seen to fixed", took})
	v.Rows = append(v.Rows, [2]string{"Came back after a fix", strconv.Itoa(n.Back)})
	if n.Waited > 0 {
		v.Rows = append(v.Rows, [2]string{"Waited for another's fix and stayed quiet", strconv.Itoa(n.Quiet) + " of " + strconv.Itoa(n.Waited)})
		v.Note = "A task waits for another's fix when the helper thinks they share a cause. If most of those errors do not stay quiet, waiting does not help."
	}
	return v
}

// Table is the numbers.
func (v *reportAppErrors) Table() *uiTable {
	t := &uiTable{Label: "Errors from your app", RowHead: true, Head: []string{"What", "Number"}}
	for _, r := range v.Rows {
		t.Rows = append(t.Rows, []template.HTML{cellText(r[0]), cellText(r[1])})
	}
	return t
}

// FirstCheckCounter is what the Report may also ask its usage store for:
// how many of repo's new tasks of [from, to) passed the task check when
// first listed (store.DB.FirstCheckCounts). It reads saved events only.
// Without one the line is left out.
type FirstCheckCounter interface {
	FirstCheckCounts(ctx context.Context, repo string, from, to time.Time) (stats.FirstChecks, error)
}

// firstCheckOf fills FirstCheck for the period [from, to] (UTC dates) and
// the same number of days before it. A read that fails leaves the line
// out, with a line in the log and no error on the page.
func (v *reportStatsView) firstCheckOf(ctx context.Context, s *Server, repo string, from, to time.Time, days int) {
	c, _ := s.Usage.(FirstCheckCounter)
	if c == nil {
		return
	}
	end := to.AddDate(0, 0, 1)
	cur, err := c.FirstCheckCounts(ctx, repo, from, end)
	if err == nil {
		var before stats.FirstChecks
		if before, err = c.FirstCheckCounts(ctx, repo, from.AddDate(0, 0, -days), from); err == nil {
			v.FirstCheck = stats.FirstCheckLine(cur, before, "the "+strconv.Itoa(days)+" days before")
			return
		}
	}
	s.Log.Warn("report first check", "repo", repo, "err", err)
}
