package web

import (
	"context"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/stats"
)

// All repositories' stats sections (stats design, "Screens › Your
// repositories", mockup Org.dc.html): "What to change", the top 3
// suggestions across the person's repositories, and "Where the time went,
// last 7 days", summed over them. Both read the stored rows only
// (readSeeableStatsEach); the page never computes from events. Usage parts
// come with usage step U16.

// orgStatsDays is the Org page's period.
const orgStatsDays = 7

// orgTopMax is how many suggestions "What to change" shows.
const orgTopMax = 3

// orgStats is what the two sections show. Exactly one of NoDatabase,
// Failed, NoData or the numbers is shown.
type orgStats struct {
	uiMsg
	NoDatabase bool
	HostingDoc string // the hosting docs, with no database
	Failed     string // msgStatsFailed when the rows couldn't be read
	NoData     bool   // nothing stored for any repository yet
	// TooFew is "What to change"'s sentence while no repository has 5
	// ended agent pull requests; FewDays is the note on the numbers then.
	TooFew, FewDays string
	Nothing         string // nothing_to_suggest's sentence
	Top             []orgSuggestion
	TopCount        string // "Top 3 of 8, problems first"
	// Lost are the events_lost notes, one per day.
	Lost                []string
	SinkTitle, SinkText string
	Parts               []orgPart
	WaitTotal           string
	WorkTotal           string
	Wasted              []string
	// Count is how many suggestions there are in all, when Top is shown.
	Count int
}

// orgSuggestion is one suggestion of "What to change".
type orgSuggestion struct {
	Label, Tone    string
	Repo, RepoLink string
	// Project is the repository's project; empty (and not shown) while it
	// is in none, which is every repository until the account has a project.
	Project  string
	Sentence string
	Numbers  string
	// Details are the numbers one by one; the page shows them behind
	// "Details (N)", never inline.
	Details []string
	// Href and Link are its one action; Unavailable says
	// stats.NotAvailable instead of a dead end.
	Href, Link  string
	External    bool
	Unavailable bool

	id     string
	repos  []string // the repositories it is for: one, or a project's
	time   time.Duration
	count  int
	isMain bool
}

// orgPart is one waiting part of "Where the time went".
type orgPart struct {
	Name, Hours, Share string
	Seconds, Max       float64 // for the bar
	Biggest            bool
}

// orgSuggestionLabels name each rule's suggestion on its badge, with its
// tone (mockups Org.dc.html and Report.dc.html). The wait rules say
// "Biggest wait" when their part is the repository's biggest wait.
var orgSuggestionLabels = map[string][2]string{
	stats.SuggestMainBreaks:   {"Problem", toneRed},
	stats.SuggestReviewerWait: {"Waiting", toneAmber},
	stats.SuggestPeopleWait:   {"Waiting", toneAmber},
	stats.SuggestMergeWait:    {"Waiting", toneAmber},
	stats.SuggestRoomForMore:  {"Waiting", toneAmber},
	stats.SuggestWaitsOnTask:  {"Waiting on one task", toneAmber},
	stats.SuggestTestsWait:    {"Tests", toneGrey},
	stats.SuggestTestsFail:    {"Fixing", toneGrey},
	stats.SuggestChangesAsked: {"Fixing", toneGrey},
	stats.SuggestFileClash:    {"Files", toneGrey},
	stats.SuggestIdleRuns:     {"Runs that did nothing", toneGrey},
	stats.SuggestTasksDropped: {"Tasks", toneGrey},
	stats.SuggestOneFileTasks: {"Tasks", toneGrey},
	stats.SuggestEmptyStarts:  {"Starts", toneGrey},
}

// orgWaitParts is the part each wait rule is about.
var orgWaitParts = map[string]string{
	stats.SuggestReviewerWait: stats.PartReviewAgent,
	stats.SuggestPeopleWait:   stats.PartReviewPeople,
	stats.SuggestMergeWait:    stats.PartMerge,
	stats.SuggestRoomForMore:  stats.PartAgent,
}

// orgAnchors are the suggestion anchors whose target exists on this
// server: the path under the repository and the link's words. Any other
// anchor's suggestion says stats.NotAvailable until its page lands.
var orgAnchors = map[string][2]string{
	stats.AnchorInstructions: {"/agents?open=z_prompt", "Open Agents: what builders are told"},
	stats.AnchorPace:         {"/agents?open=atonce", "Open Agents: agents at once"},
	stats.AnchorYours:        {"/agents?open=builders", "Open Agents: each agent"},
	stats.AnchorWho:          {"/merging?open=level", "Open Merging: how careful"},
	stats.AnchorHouseRules:   {"/knowledge?open=addrule", "Open Knowledge: add a house rule"},
}

// orgRepoStats is one repository's stored numbers for "By project": its
// row's "Biggest wait" and its group's totals.
type orgRepoStats struct {
	has         bool // numbers are stored for it
	waiting     int64
	parts       []statsPart // its waiting parts
	biggest     *statsPart
	suggest     bool // it has enough pull requests for suggestions
	suggestions int  // its suggestions to do (not the ones Mergepace does)
	// mergeUsual is its usual time to merge from the saved numbers,
	// stopped hours left out (0: none merged).
	mergeUsual time.Duration
}

// cell is the "Biggest wait" cell: "Tests, 3.9 h", or "—" with nothing
// stored or no waiting.
func (x orgRepoStats) cell() string {
	if !x.has || x.biggest == nil || x.biggest.Seconds <= 0 {
		return goingNone
	}
	name := strings.TrimPrefix(orgSinkName(x.biggest.Name), "the ")
	if name != "" {
		name = strings.ToUpper(name[:1]) + name[1:]
	}
	return name + ", " + stats.Duration(secondsOf(x.biggest.usualSeconds(orgStatsDays)))
}

// usualSeconds is the usual wait of one task in the part: the average per
// start, never more than the days counted (a week's table never shows 80
// days). A part nothing started in keeps its total, as that is all there is.
func (p statsPart) usualSeconds(days int) int64 {
	sec := p.Seconds
	if p.Started > 0 {
		sec = p.AverageSeconds
	}
	return min(sec, int64(days)*86400)
}

// orgStatsFor reads and builds the stats sections for repos, which the
// person can see, and each repository's numbers (keyed lower case).
func (s *Server) orgStatsFor(ctx context.Context, r *http.Request, repos []string) (orgStats, map[string]orgRepoStats) {
	answers, err := s.readSeeableStatsEach(ctx, r, repos, orgStatsDays, s.Now())
	if err != nil && len(answers) > 0 && answers[0].State != statsNoDatabase {
		s.Log.Warn("org stats", "err", err)
	}
	return s.orgStatsOf(answers), s.orgRepoStatsOf(answers)
}

// orgRepoStatsOf is each repository's numbers from its answer, keyed
// lower case; none without the stored rows.
func (s *Server) orgRepoStatsOf(answers []statsAnswer) map[string]orgRepoStats {
	out := map[string]orgRepoStats{}
	if s.statsStore() == nil {
		return out
	}
	for _, a := range answers {
		if len(a.Repos) != 1 || a.State == statsFailed || a.State == statsNoDatabase || a.State == statsNoDataYet {
			continue
		}
		x := orgRepoStats{has: true, waiting: a.WaitingSeconds, biggest: a.BiggestWait, suggest: stats.EnoughData(a.EndedPulls), mergeUsual: a.mergeUsual}
		for _, p := range a.Parts {
			if waitingPart(p.Part) {
				x.parts = append(x.parts, p)
			}
		}
		for _, sg := range a.Suggestions {
			if sg.Kind != string(stats.KindDone) {
				x.suggestions++
			}
		}
		out[strings.ToLower(a.Repos[0])] = x
	}
	return out
}

// orgStatsOf builds the sections from each repository's answer.
func (s *Server) orgStatsOf(answers []statsAnswer) orgStats {
	var o orgStats
	switch {
	case s.statsStore() == nil:
		o.NoDatabase = true
		if base := s.docsOutside(); base != "" {
			o.HostingDoc = base + "/hosting.md"
		}
		return o
	case len(answers) > 0 && answers[0].State == statsFailed:
		o.Failed = msgStatsFailed
		return o
	}
	most, enough, data := 0, false, false
	lost := map[string][]string{}
	parts := map[string]*orgPartSum{}
	var waiting, working int64
	var w statsWasted
	var firstDay string
	var all []orgSuggestion
	for _, a := range answers {
		repo := a.Repos[0]
		if a.State != statsNoDataYet {
			data = true
		}
		most = max(most, a.EndedPulls)
		if a.FirstDay != "" && (firstDay == "" || a.FirstDay < firstDay) {
			firstDay = a.FirstDay
		}
		enough = enough || stats.EnoughData(a.EndedPulls)
		for _, day := range a.MayBeIncomplete {
			lost[day] = append(lost[day], repo)
		}
		for _, p := range a.Parts {
			if p.Part == stats.PartWorking {
				working += p.Seconds
			}
			if !waitingPart(p.Part) {
				continue
			}
			x := parts[p.Part]
			if x == nil {
				x = &orgPartSum{name: p.Name}
				parts[p.Part] = x
			}
			x.seconds += p.Seconds
			if p.Seconds > 0 {
				x.repos++
			}
		}
		waiting += a.WaitingSeconds
		idle, runs := idleRunsOfAgents(a.Agents)
		w.Runs += runs
		w.RunsIdle += idle
		w.TasksTaken += a.Wasted.TasksTaken
		w.MainRedAfterMergeSeconds += a.Wasted.MainRedAfterMergeSeconds
		w.TasksNoPR += a.Wasted.TasksNoPR
		w.TasksRanOut += a.Wasted.TasksRanOut
		w.TestsStopped += a.Wasted.TestsStopped
		w.TestsStoppedMinutes += a.Wasted.TestsStoppedMinutes
		w.PRsRedone += a.Wasted.PRsRedone
		w.PRsClosed += a.Wasted.PRsClosed
		w.TimeThrownSeconds += a.Wasted.TimeThrownSeconds
		w.MainBreaks += a.Wasted.MainBreaks
		for _, sg := range a.Suggestions {
			if sg.Kind == string(stats.KindDone) {
				continue // Mergepace does it: never a to-do
			}
			all = append(all, s.orgSuggestionOf(repo, a, sg))
		}
	}
	if !data {
		o.NoData = true
		o.TooFew = orgTooFew(0)
		return o
	}
	switch all = orgDedupe(all); {
	case !enough:
		o.TooFew = orgTooFew(most)
		o.FewDays = orgCountingSince(firstDay) + "No repository has 5 pull requests from agents yet (the most is " + strconv.Itoa(most) +
			"); the numbers get more useful with more."
	case len(all) == 0:
		o.Nothing = stats.NothingToSuggest()
	default:
		sort.SliceStable(all, func(i, j int) bool { return orgBefore(all[i], all[j]) })
		o.Top = all[:min(orgTopMax, len(all))]
		o.Count = len(all)
		if len(all) > orgTopMax {
			o.TopCount = "Top " + strconv.Itoa(orgTopMax) + " of " + strconv.Itoa(len(all)) + ", problems first"
		} else {
			o.TopCount = strconv.Itoa(len(all)) + " of " + strconv.Itoa(len(all)) + ", problems first"
		}
	}
	o.Lost = orgLostLines(lost)
	o.orgTime(parts, waiting, working)
	o.Wasted = orgWastedLines(w)
	return o
}

// orgPartSum is one waiting part summed over the repositories.
type orgPartSum struct {
	name    string
	part    string
	seconds int64
	repos   int // how many repositories had time in it
}

// orgTime fills "Where the time went": the biggest time sink in one
// sentence, then each waiting part, most first.
func (o *orgStats) orgTime(parts map[string]*orgPartSum, waiting, working int64) {
	o.WaitTotal = stats.Duration(secondsOf(waiting))
	o.WorkTotal = stats.Duration(secondsOf(working))
	var order []string
	for _, p := range partNames {
		if parts[p.part] != nil {
			order = append(order, p.part)
		}
	}
	sort.SliceStable(order, func(i, j int) bool { return parts[order[i]].seconds > parts[order[j]].seconds })
	if len(order) == 0 {
		return
	}
	top := parts[order[0]]
	share := func(sec int64) string {
		if waiting <= 0 {
			return "0%"
		}
		return strconv.Itoa(int(float64(100*sec)/float64(waiting)+0.5)) + "%"
	}
	if top.seconds > 0 {
		o.SinkTitle = "Most waiting: " + orgSinkName(top.name) + "."
		o.SinkText = stats.Duration(secondsOf(top.seconds)) + " across " + plural(top.repos, "repository", "repositories") +
			", " + share(top.seconds) + " of all waiting."
	}
	for i, k := range order {
		p := parts[k]
		o.Parts = append(o.Parts, orgPart{Name: p.name, Hours: stats.Duration(secondsOf(p.seconds)), Share: share(p.seconds),
			Seconds: float64(p.seconds), Max: float64(top.seconds), Biggest: i == 0 && top.seconds > 0})
	}
}

// orgSinkName is a part's name in the sentence "Most waiting: …":
// "Waiting for the reviewer agent" is "the reviewer agent", "Fixing
// failed tests" is "fixing failed tests".
func orgSinkName(name string) string {
	if rest, ok := strings.CutPrefix(name, "Waiting for "); ok {
		return rest
	}
	if name == "" {
		return name
	}
	return strings.ToLower(name[:1]) + name[1:]
}

// orgTooFew is "What to change"'s sentence while no repository has 5
// ended agent pull requests; most is the most any has.
func orgTooFew(most int) string {
	return "Not enough yet: suggestions need at least 5 pull requests from agents in a repository. So far the most is " +
		strconv.Itoa(most) + "."
}

// orgLostLines are the events_lost notes (design, "Restart safety"), one
// per day, oldest first, naming the repositories.
func orgLostLines(lost map[string][]string) []string {
	days := make([]string, 0, len(lost))
	for d := range lost {
		days = append(days, d)
	}
	sort.Strings(days)
	out := make([]string, 0, len(days))
	for _, d := range days {
		name := d
		if t, err := time.Parse(time.DateOnly, d); err == nil {
			name = t.Format("Mon 2 Jan")
		}
		out = append(out, "Some events from "+name+" were lost; its numbers may be low for "+orgAnd(lost[d])+".")
	}
	return out
}

// orgAnd lists names as "a", "a and b" or "a, b and c".
func orgAnd(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// orgCountingSince is "Counting since Thu 12 Nov. " from a UTC date, or
// "" when none is known.
func orgCountingSince(day string) string {
	t, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return ""
	}
	return "Counting since " + t.Format("Mon 2 Jan") + ". "
}

// idleRunsOfAgents is idleRunsIn's count (the Report's and the Agents
// table's) from the per-agent rows a statsAnswer carries, so every page
// says the same "Runs that did nothing" for the same days (#3267).
func idleRunsOfAgents(agents []statsAgent) (idle, runs int) {
	for _, a := range agents {
		if a.Agent == "" {
			continue
		}
		idle += a.RunsIdle
		runs += a.Runs
	}
	return idle, runs
}

// orgWastedLines are the "Wasted work" counts (design, "Wasted work").
// Runs that never checked in aren't stored yet, so they aren't said.
func orgWastedLines(w statsWasted) []string {
	tasks := "Tasks taken that ended without a pull request: " + strconv.Itoa(w.TasksNoPR) + " of " + strconv.Itoa(w.TasksTaken)
	if w.TasksRanOut > 0 {
		tasks += " (" + strconv.Itoa(w.TasksRanOut) + " ran out of time)"
	}
	tests := "Test runs stopped by a newer push: " + strconv.Itoa(w.TestsStopped)
	if w.TestsStopped > 0 {
		tests += "; they had run up to " + plural(int(w.TestsStoppedMinutes), "minute", "minutes")
	}
	return []string{
		"Runs that did nothing: " + strconv.Itoa(w.RunsIdle) + " of " + strconv.Itoa(w.Runs) + ".",
		tasks + ".",
		tests + ".",
		"Pull requests closed and started again: " + strconv.Itoa(w.PRsRedone) + ".",
		closedLine(w),
		w.mainTotals().Sentence(),
	}
}

// orgSuggestionOf is one repository's suggestion as "What to change"
// shows it.
func (s *Server) orgSuggestionOf(repo string, a statsAnswer, sg statsAdvice) orgSuggestion {
	o := orgSuggestion{Repo: repo, RepoLink: repoPath(repo) + "/report", Sentence: sg.Sentence,
		id: sg.ID, repos: []string{repo}, time: sg.TimeInvolved, count: sg.Count, isMain: sg.ID == stats.SuggestMainBreaks}
	o.Label, o.Tone = "Suggestion", toneGrey
	if l, ok := orgSuggestionLabels[sg.ID]; ok {
		o.Label, o.Tone = l[0], l[1]
	}
	if part, ok := orgWaitParts[sg.ID]; ok && a.BiggestWait != nil && a.BiggestWait.Part == part {
		o.Label = "Biggest wait"
	}
	nums := make([]string, 0, len(sg.Numbers))
	for _, n := range sg.Numbers {
		nums = append(nums, n.Label+": "+n.Value)
	}
	o.Numbers = strings.Join(nums, " · ")
	o.Details = nums
	switch stats.Action(sg.Action) {
	case stats.ActionOpen:
		if _, anchor, ok := strings.Cut(sg.Link, "#"); ok {
			if t, ok := orgAnchors["#"+anchor]; ok {
				o.Href, o.Link = repoPath(repo)+t[0], t[1]
			}
		} else if t, ok := orgAnchors[stats.AnchorHouseRules]; ok && strings.HasPrefix(sg.Link, repoPath(repo)+t[0]+"&") {
			o.Href, o.Link = sg.Link, t[1] // the panel with the reviews' files filled in (houseRuleFrom)
		}
	case stats.ActionMakeTask:
		// The advice stands as text: no button yet (#6564), and nothing
		// is missing, so it isn't "not available".
		return o
	case stats.ActionHost:
		if n, err := strconv.Atoi(strings.TrimPrefix(sg.HostRef, "#")); err == nil && n > 0 {
			switch sg.HostPage {
			case stats.HostTask:
				o.Href = issueURL(linksOf(s), repo, n)
			case stats.HostPull:
				o.Href = pullURL(linksOf(s), repo, n)
			}
			o.Link, o.External = "Open "+sg.HostRef+" ↗", true
		}
	case stats.ActionDoc:
		if sg.Link == stats.DocLightFirstStep && s.ciDocsURL() != "" {
			o.Href, o.Link, o.External = s.ciDocsURL(), "How to add the light first step ↗", true
		}
		if sg.Link == stats.DocFlakyTests && s.docsOutside() != "" {
			o.Href, o.Link, o.External = s.docsOutside()+"/stats.md#flaky-tests", "What to do about a flaky test ↗", true
		}
	}
	if o.Href == "" {
		o.Link, o.External = "", false
		// The flaky test sentence stands alone when the docs have no link
		// here: nothing is missing, so it isn't "not available".
		o.Unavailable = sg.Link != stats.DocFlakyTests
	}
	return o
}

// orgBefore is the order rule (design, "Suggestions › Order"), as
// stats.Suggest orders one repository's: main_breaks first, then by time
// involved, most first; those with none after them, by count.
func orgBefore(a, b orgSuggestion) bool {
	if a.isMain != b.isMain {
		return a.isMain
	}
	if timed := a.time > 0; timed != (b.time > 0) {
		return timed
	} else if !timed {
		return a.count > b.count
	}
	return a.time > b.time
}

// orgDedupe shows the same rule once for the same repositories: when a
// project's suggestion and one of its repositories' have the same id, the
// one with more time involved is kept (design, "Per project and
// overall").
func orgDedupe(list []orgSuggestion) []orgSuggestion {
	overlap := func(a, b []string) bool {
		for _, x := range a {
			for _, y := range b {
				if strings.EqualFold(x, y) {
					return true
				}
			}
		}
		return false
	}
	out := make([]orgSuggestion, 0, len(list))
next:
	for _, sg := range list {
		for i, kept := range out {
			if kept.id == sg.id && (len(kept.repos) > 1 || len(sg.repos) > 1) && overlap(kept.repos, sg.repos) {
				if sg.time > kept.time {
					out[i] = sg
				}
				continue next
			}
		}
		out = append(out, sg)
	}
	return out
}
