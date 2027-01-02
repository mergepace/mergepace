package web

import (
	"context"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/web/needslist"
	"github.com/mergepace/mergepace/internal/web/wspages"
)

// All repositories (design: docs/design/ui, build order 3, mockup
// Org.dc.html): every repository with how it's going, problems first,
// and the totals. Every number comes from what the server already holds
// (the router's cached snapshot, the stored 7-day report, the Setup
// checker); a visit reads nothing from the code host for a repository
// that has nothing cached. Once the router's snapshot of a repository
// expires, its last row stays for orgKeptFor (orgKept), so the page stays
// filled and says how old its numbers are; with neither, it shows "—".

// How it's going, one word each, with its tone (never colour alone).
const (
	goingRed   = "Tests failing on main"
	goingSetup = "Setup to finish"
	goingIdle  = "No tasks yet"
	// Setup was never checked yet (setupState.Unread).
	goingUnread = "Checking setup"
	// While everything, or only starting agents, is paused.
	goingPaused   = wspages.Paused
	goingNoStarts = wspages.StartsPaused
	goingOK       = "All good"
	goingNone     = "—"
)

// The tones of a "How it's going" word, as the CSS class names them.
const (
	toneRed   = "red"
	toneAmber = "amber"
	toneGrey  = "grey"
	toneGreen = "green"
)

// orgPageSize is how many repositories one page of All repositories
// shows (ui design: "pages of 25").
const orgPageSize = 25

// orgFactsFresh is how long a row built for one visit stands in for its
// repository on later visits while the repository isn't on the page shown
// (orgForView): long enough that turning pages, picking Show or typing in
// Find a repository builds only the rows on the page, short enough that
// the answer card's count stays close to now. Rows on the page are always
// built for the visit.
const orgFactsFresh = 5 * time.Minute

// orgNeedsMax is how many "Needs you" lines show before "Show all".
const orgNeedsMax = 5

// orgReposMax bounds the repositories one visit works on.
const orgReposMax = 500

// orgWorkers is how many rows one visit builds at once.
const orgWorkers = 8

// How long a repository's last row is kept once the router's snapshot of
// it has expired, and how many rows are kept, over every person's visits
// (the oldest go first).
const (
	orgKeptFor = 6 * time.Hour
	orgKeptMax = 5000
)

// orgLoadingFor is how long after this copy of the server starts
// (Server.started) a row with no numbers held counts as loading (the
// totals show "—"): long enough for the first reads of the repositories
// in use. After it, a row still not held is an idle repository (no
// launcher, no agent calls, no visit), whose real numbers are zeros, so
// the totals show them and no "Still getting the numbers" line.
const orgLoadingFor = 3 * time.Minute

// orgRefreshAfter is how many seconds All repositories waits, while
// numbers are still loading, before it fetches them again by itself.
const orgRefreshAfter = 15

// orgKept holds each repository's last row with its "Needs you" lines,
// built from a snapshot, for when the snapshot has expired. Bounded by
// orgKeptMax and orgKeptFor. Safe for concurrent use.
type orgKept struct {
	mu sync.Mutex
	m  map[string]orgKeptRow // lower-case repository →
	// snap keeps each repository's row in the database too (homeSnap), so
	// a copy with none in memory shows the saved one at once.
	snap snapCache[homeRowData]
	// lists keeps each person's last list of repositories, the one this
	// page lists, in the database (KeepRepoLists); nil keeps it in this
	// copy's memory only.
	lists RepoListStore
	// rulesWait replaces orgRulesWait (tests of the page without the
	// column); 0 is pageWait(orgRulesWait).
	rulesWait time.Duration
	// rulesAfter, if set, replaces the timer that ends the page's wait
	// (tests: a wait that has run out, with no real time).
	rulesAfter func(time.Duration) <-chan time.Time
	// flights is each person's one rules read (orgRulesFlight), so polling
	// Home never stacks reads of the code host (#6296). Bounded by
	// orgKeptMax; guarded by mu.
	flights map[string]*orgRulesFlight
}

// orgRulesKeep is how long a finished rules read is shown again to the same
// person's next polls (Home polls every 3 s) before a new one starts.
const orgRulesKeep = 5 * time.Second

// orgRulesFlight is one person's rules read: done closes when it ends, and
// groups (set before that) hold its result.
type orgRulesFlight struct {
	done   chan struct{}
	groups []orgGroup
	ended  time.Time // set with done; zero while it runs
}

// endedAt is when j's read ended (job.Ended), or, for a job read back
// from the database without one, when it started. Call with s.mu held.
func endedAt(j *job) time.Time {
	if j.Ended.After(j.Started) {
		return j.Ended
	}
	return j.Started
}

// young reports whether now is within orgLoadingFor of this copy's start
// (a server not made by New has no start and is never young).
func (s *Server) young(now time.Time) bool {
	return !s.started.IsZero() && now.Sub(s.started) < orgLoadingFor
}

type orgKeptRow struct {
	row   orgRow
	needs []orgNeed
	at    time.Time
}

// put keeps repo's row, made at at.
func (k *orgKept) put(repo string, row orgRow, needs []orgNeed, at time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.m == nil {
		k.m = map[string]orgKeptRow{}
	}
	key := strings.ToLower(repo)
	if _, ok := k.m[key]; !ok && len(k.m) >= orgKeptMax {
		k.evictLocked(at)
	}
	k.m[key] = orgKeptRow{row: row, needs: append([]orgNeed(nil), needs...), at: at}
}

// evictLocked drops the rows older than orgKeptFor, or, when none is, the
// oldest.
func (k *orgKept) evictLocked(now time.Time) {
	oldest, at := "", time.Time{}
	for key, e := range k.m {
		if now.Sub(e.at) >= orgKeptFor {
			delete(k.m, key)
			continue
		}
		if oldest == "" || e.at.Before(at) {
			oldest, at = key, e.at
		}
	}
	if len(k.m) >= orgKeptMax && oldest != "" {
		delete(k.m, oldest)
	}
}

// get is repo's kept row, if one younger than orgKeptFor is kept.
func (k *orgKept) get(repo string, now time.Time) (orgKeptRow, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	e, ok := k.m[strings.ToLower(repo)]
	if !ok || now.Sub(e.at) >= orgKeptFor {
		return orgKeptRow{}, false
	}
	e.needs = append([]orgNeed(nil), e.needs...)
	return e, true
}

// orgRow is one repository in the table.
type orgRow struct {
	Name, Link  string
	Going       string // one of the going… words, or goingNone
	Tone        string
	Agents      string
	TimeToMerge string
	BiggestWait string // "Tests, 3.9 h", or "—" without stored numbers
	Needs       string // "—", "Nothing" or a count
	Setup       string
	SetupLink   string
	// Alerts is the "Security alerts" cell (orgAlertsCell), set for the
	// person viewing only, and only when AlertsShown (withAlerts).
	Alerts      string
	AlertsShown bool
	// Conflicts is the "Conflicts" cell (orgConflictsCell): open pull
	// requests that can't merge because of conflicts, "—" when not read.
	Conflicts string
	// UsagePerMerged is the "Usage per merged" cell ("about 380k"), set
	// for the person viewing only (withUsage).
	UsagePerMerged string
	// Rules is the "Rules" cell (orgRulesCell): what the repository gets
	// by level, "Starter only", or "—" when it can't be read.
	Rules string

	red   bool
	needs int
	// listed: needs is Today's list for the person (withNeedLines), which
	// has the conflicts and alerts in it.
	listed bool
	// conflictN and alertN are the open pull requests with conflicts and
	// the security alerts counted in the row's Needs you (withConflicts,
	// withAlerts); mergeHours and waitSecs order the rows slowest first.
	conflictN, alertN int
	// looserN is the person's unconfirmed "Looser:" changes of the
	// repository, as Today › Needs you lists them (menuStatus).
	looserN    int
	mergeHours float64
	waitSecs   float64
	merged     int
	agents     int
	hasData    bool
	hasReport  bool // a 7-day report is held (merged is real)
	setupTodo  int  // Setup steps left that need a person (optional ones don't count), for the answer card's button
	// setupUnread: Setup was never checked yet, so setupTodo isn't known.
	setupUnread bool
	stats       orgRepoStats
}

// orgGroup is a set of repositories under one heading.
type orgGroup struct {
	Name string
	// page is the workspace's page, also for the plain list; owner is a
	// code account of it.
	page, owner string
	// Link is the organization's own page (/w/{owner}) for a group named
	// by its organization, so the heading leads there (projects design,
	// "Getting around"); empty for the plain list.
	Link string
	// Plain is true for the one list of an account with no project and
	// one organization: no heading, no group name.
	Plain   bool
	Going   string
	Tone    string
	Summary string
	// NeedsN is the group's Needs you count over all its repositories
	// (orgGroupsNeed), before the page picks.
	NeedsN int
	// Open is true for a group with a problem (tests failing on main or
	// setup to finish), for a group with a limit line (so the warning is
	// never hidden behind a click), and for the only group on the page.
	Open bool
	// Rows are the group's repositories: all of them while the page is
	// built, then only those on the page shown (orgPick).
	Rows []orgRow
	// Total is how many of the group's repositories match the view, over
	// every page.
	Total int
	// Limits are the organization's lines at 80% or more of a cap
	// this server sets (orgLimitLines), with more than one organization.
	Limits []string
	// Alerts: the tables have the "Security alerts" column (withAlerts).
	Alerts bool
	// Usage: the tables have the "Usage per merged" column (withUsage).
	Usage bool
	// Rules: the tables have the "Rules" column (withRulesGaps).
	Rules bool
	// Gaps is the line "3 repositories miss required files" with its list,
	// for a person who may see it (withRulesGaps); nil otherwise.
	Gaps *orgGaps
	// Invite leads to the workspace's invite form, for whoever may invite
	// there (withRulesGaps); "" otherwise.
	Invite string
	// Held: the card while the person's list is checked (homeChecking):
	// its name and its repositories' names only, every other part held in
	// its place, hidden; heldRows are its rows.
	Held     bool
	heldRows []uiRow
	failed   bool // the check failed: nothing is coming, so no shapes
	// order is where each repository (lower case) was in the saved list a
	// waiting page showed (keepOrder): Short keeps it. Nil: needs you first.
	order map[string]int

	all     []string // every repository of the group, before the page picks
	waiting int64    // seconds, summed over its repositories
	// sumHead and sumTail are Summary around where the group's usage goes
	// (withUsage): before the suggestions.
	sumHead, sumTail string
}

// orgTable is one table of a group's repositories, named for screen
// readers (Label: "Repositories in <organization>", or "Repositories"
// for the one plain list).
type orgTable struct {
	Label  string
	Rows   []orgRow
	Alerts bool // with the "Security alerts" column
	Usage  bool // with the "Usage per merged" column
	Rules  bool // with the "Rules" column
}

// tableLabel is the screen-reader name of g's tables.
func (g orgGroup) tableLabel() string {
	if g.Plain {
		return "Repositories"
	}
	return "Repositories in " + g.Name
}

// Table is the group's repositories on the page shown.
func (g orgGroup) Table() orgTable {
	return orgTable{Label: g.tableLabel(), Rows: g.Rows, Alerts: g.Alerts, Usage: g.Usage, Rules: g.Rules}
}

// orgNeed is one line of "Needs you".
type orgNeed struct {
	Text, Link string
	red        bool
	// item is the line as an item of the one Needs-you list, where Today's
	// row made it (needLinesOf); withItems makes it for the others.
	item needslist.Item
}

// orgData is what All repositories shows.
type orgData struct {
	uiMsg
	Updated                    time.Time
	InstallURL                 string
	Agents, Merged, Needs, Red int
	// Loading counts the repositories with no numbers held yet while
	// this copy of the server is young (orgLoadingFor): the totals then
	// show "—" (Agents working "at least N"), never a 0 that looks real.
	// Later, a row not held is an idle repository and counts as its
	// zeros. MergedLoading counts, the same way, the repositories with no
	// 7-day report held, for "Merged this week".
	Loading, MergedLoading int
	LoadingText            string
	// Refresh is how many seconds until the page fetches its numbers
	// again by itself (orgRefreshAfter), while some are still loading.
	Refresh int
	// Reading: the person's list of repositories is still being read and
	// none is saved yet; the page shows only that (homeReading).
	Reading bool
	// Checking are the cards of the person's saved list while this copy
	// reads it again (homeChecking): names and links only, no numbers,
	// since the person may have lost access to some (fail closed).
	Checking []orgGroup
	// Kept: the groups and rows keep the order the saved list had while it
	// was checked (keepOrder), so nothing moves when this page replaces it.
	Kept bool
	// CheckFailed: the read that should confirm the list ended without
	// doing so; the page says so and offers to try again.
	CheckFailed bool
	Groups      []orgGroup
	NeedsYou    []orgNeed // the first orgNeedsMax
	NeedsMore   []orgNeed
	// list is what needs the person in every repository of the page
	// (withNeeds): Needs, each row's count and the lines are from it. Nil
	// while the page has only names (homeChecking).
	list *needslist.List
	// Limits are the one organization's lines at 80% or more of a cap
	// this server sets (orgLimitLines), shown at the top.
	Limits []string
	// Caps are the accounts' lines about their monthly cap (orgCapLines), each
	// once, with where to see the plan.
	Caps []*uiNotice
	// Answer is the card that opens the page ("Is everything OK?").
	Answer orgAnswer
	// Stats are "What to change" and "Where the time went".
	Stats orgStats
	// Usage is the "Usage, last 7 days" total, for the person viewing
	// (withUsage); nil without a store of usage.
	Usage *orgUsage
	// BudgetHeld is the status banner while starts in a repository shown
	// are held by a usage budget (state budget_held; withBudgets), nil
	// otherwise.
	BudgetHeld *orgBudgetHeld

	// View is what Find a repository and Show ask for, and the page
	// (orgPick); Shown and Total count the repositories on the page and
	// those matching the view over every page.
	View         orgView
	Shown, Total int
	// Prev and Next are the links to the pages before and after, nil on
	// the first and the last.
	Prev, Next *orgLink
	// Projects are the links to each organization's Projects tab
	// ("Projects and their limits").
	Projects []orgLink
	// Several: the person has more than one workspace, so the page is Your
	// workspaces, each with its repositories under it (inWorkspaces); Bare
	// are those with no repository yet.
	Several bool
	Bare    []crumb
	// All counts the person's repositories, whatever the view.
	All int

	places []crumb // the workspaces of the repositories, by name
}

// orgBudgetHeld is the banner while starts are held by a usage budget.
type orgBudgetHeld struct {
	Title string // "Starts are on hold: the 5-hour budget for organization mergepace is used up"
	Text  string
	// Href is "See the budget": a held repository's Agents tab.
	Href string
}

// orgUsage is the "Usage, last 7 days" total and its note.
type orgUsage struct {
	Total string // "about 9.1M", or "not known yet"
	Note  string // "From 3 of 5 repositories"
	// Hidden: some repositories' usage isn't shown to this person
	// ("Who sees usage").
	Hidden bool
}

// OrgUseReader counts what each organization holds of the caps this
// server sets per organization (org_limits; launch design, "Limits per
// organization on a shared server"). *store.DB is one; the launcher store
// implements it when the server has a database. Without one, no 80%
// line shows.
type OrgUseReader interface {
	// OrgUse counts, per lower-case organization, what each of orgs (any
	// case; nil for every organization) holds of each stored cap
	// (orglimits.NearKinds).
	OrgUse(ctx context.Context, orgs []string, now time.Time) (map[string]orglimits.Counts, error)
}

// orgUseReader is the store counting what organizations hold, or nil.
func (s *Server) orgUseReader() OrgUseReader {
	r, _ := s.Launch.Store.(OrgUseReader)
	return r
}

// orgUseWithin bounds one read of the organizations' counts: a page
// shows without its 80% lines rather than wait.
const orgUseWithin = 2 * time.Second

// orgLimitLines are, for each of orgs (as written; keyed lower case), its
// lines at 80% or more of a cap ("fabrikam uses 410 of 500 repositories this
// server allows."), in one read; none when the counts can't be read (the
// caps still refuse as they do, so hiding a line loosens nothing).
func (s *Server) orgLimitLines(ctx context.Context, orgs []string) map[string][]string {
	rd := s.orgUseReader()
	if rd == nil || len(orgs) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, orgUseWithin)
	defer cancel()
	counts, err := rd.OrgUse(ctx, orgs, s.Now())
	if err != nil {
		s.Log.Warn("All repositories: couldn't count the organizations' use of this server's limits; the 80% lines are left out", "err", err)
		return nil
	}
	caps := s.orgCaps()
	out := map[string][]string{}
	for _, org := range orgs {
		for _, n := range orglimits.NearOf(caps, org, counts[strings.ToLower(org)]) {
			out[strings.ToLower(org)] = append(out[strings.ToLower(org)], n.Text())
		}
	}
	return out
}

// orgPage builds the page for repos with every row built for the visit
// and not cut to a page (orgForView is the page people see). Repositories
// are shown problems first; every one sits in "Not in a project" (the
// projects design adds the other groups), under its organization when
// there is more than one.
func (s *Server) orgPage(ctx context.Context, repos []string) orgData {
	repos, ctx = s.orgPrepare(ctx, repos)
	rows := buildOrgRows(repos, func(repo string) orgBuilt {
		return s.orgRowSafe(ctx, repo, s.orgRowFor)
	})
	return s.orgPageOf(repos, rows, s.orgReadsFor(ctx, nil, repos))
}

// orgReads is what All repositories reads once per visit for every
// repository at once: the stats sections with each repository's numbers
// (orgStatsFor), and the organizations' lines near this server's caps
// (orgLimitLines).
type orgReads struct {
	stats  orgStats
	each   map[string]orgRepoStats
	limits map[string][]string
	// places is each owner's workspace (workspaceKept), by lower-cased
	// login; an owner it lacks goes by its login.
	places map[string]crumb
	// capNeeds are the organizations' monthly merge cap items
	// (orgCapLines).
	capNeeds []orgNeed
	// person is what only the person has: their unconfirmed "Looser:"
	// changes and the server's own items (personNeeds).
	person []needslist.Item
}

// orgReadsFor reads repos' orgReads.
func (s *Server) orgReadsFor(ctx context.Context, r *http.Request, repos []string) orgReads {
	var x orgReads
	x.stats, x.each = s.orgStatsFor(ctx, r, repos)
	repoOf := map[string]string{}
	var orgs []string
	for _, r := range repos {
		if o, _, _ := strings.Cut(r, "/"); repoOf[o] == "" {
			repoOf[o] = r
			orgs = append(orgs, o)
		}
	}
	sort.Strings(orgs)
	x.places = make(map[string]crumb, len(orgs))
	for _, o := range orgs {
		x.places[strings.ToLower(o)] = workspaceKept(ctx, s, repoOf[o])
	}
	x.limits, x.capNeeds = s.orgLimitLines(ctx, orgs), s.orgCapLines(ctx, orgs, repoOf)
	return x
}

// orgPrepare is repos cut to orgReposMax and ctx for building their rows:
// the page reads no repository ID from the code host, only the kept ones
// (the Setup column's count, the settings in force), and the Setup rows of
// every repository are read at once.
func (s *Server) orgPrepare(ctx context.Context, repos []string) ([]string, context.Context) {
	if len(repos) > orgReposMax {
		repos = repos[:orgReposMax]
	}
	if p, ok := s.Setup.(SetupPrefetcher); ok {
		p.Prefetch(repos)
	}
	return repos, keptIDsOnly(ctx)
}

// orgPageOf is orgPage with each repository's row given (rows, in repos'
// order) and what is read for all of them (x).
func (s *Server) orgPageOf(repos []string, rows []orgBuilt, x orgReads) orgData {
	d := orgData{Updated: s.Now()}
	byOrg := map[string][]orgRow{}    // by the workspace's page
	placeOf := map[string]crumb{}     // the same, its name and page
	ownersOf := map[string][]string{} // the same, its code accounts
	var needs []orgNeed
	d.Caps = capNotices(x.capNeeds)
	young := s.young(s.Now())
	reading := s.orgReading(repos)
	for i, repo := range repos {
		row, n, at := rows[i].row, rows[i].needs, rows[i].at
		// A row with no numbers (never saved again) says nothing about how
		// old the numbers shown are.
		if row.hasData && !at.IsZero() && at.Before(d.Updated) {
			d.Updated = at // the page says how old its oldest numbers are
		}
		org, _, _ := strings.Cut(repo, "/")
		p, ok := x.places[strings.ToLower(org)]
		if !ok {
			p = crumb{org, orgPageOf("", org)}
		}
		byOrg[p.Link], placeOf[p.Link] = append(byOrg[p.Link], row), p
		if !slices.ContainsFunc(ownersOf[p.Link], func(o string) bool { return strings.EqualFold(o, org) }) {
			ownersOf[p.Link] = append(ownersOf[p.Link], org)
		}
		needs = append(needs, n...)
		// No numbers yet means loading while the server is young, or, at
		// any age, while a read Mergepace started for it still runs; a
		// repository with neither is idle and its zeros are real.
		if !row.hasData && (young || reading[strings.ToLower(repo)]) {
			d.Loading++
		}
		if young && !row.hasReport {
			d.MergedLoading++
		}
		d.Agents += row.agents
		d.Merged += row.merged
		d.Needs += row.needs
		if row.red {
			d.Red++
		}
	}
	// Only the repositories with no numbers held say they're loading. A
	// missing 7-day report is started here, one at a time (startOrgReport),
	// and the page fetches its numbers again while one is read, so "Merged
	// this week" fills in by itself; meanwhile it says "at least" or "—".
	if d.Loading > 0 {
		d.LoadingText = "Still getting the numbers for " + plural(d.Loading, "repository", "repositories") + "."
		d.Refresh = orgRefreshAfter
	}
	if young && d.MergedLoading > 0 {
		var missing []string
		for i, repo := range repos {
			if !rows[i].row.hasReport {
				missing = append(missing, repo)
			}
		}
		if s.startOrgReport(missing) {
			d.Refresh = orgRefreshAfter
		}
	}
	// The stats of the repositories on the page only (each row's own), so
	// a group's totals never count one the person can't see.
	d.Stats = x.stats
	each := x.each
	for o, rows := range byOrg {
		for i := range rows {
			rows[i].stats = each[strings.ToLower(rows[i].Name)]
			rows[i].BiggestWait = rows[i].stats.cell()
			if st := rows[i].stats; st.has {
				// The saved numbers leave stopped hours out, as Today does.
				rows[i].TimeToMerge, rows[i].mergeHours = "—", 0
				if st.mergeUsual > 0 {
					rows[i].TimeToMerge, rows[i].mergeHours = stats.Duration(st.mergeUsual), st.mergeUsual.Hours()
				}
			}
			if b := rows[i].stats.biggest; rows[i].stats.has && b != nil {
				rows[i].waitSecs = float64(b.Seconds)
			}
		}
		byOrg[o] = rows
	}
	orgs := make([]string, 0, len(byOrg))
	for o := range byOrg {
		orgs = append(orgs, o)
	}
	sort.Slice(orgs, func(i, j int) bool { return placeOf[orgs[i]].Text < placeOf[orgs[j]].Text })
	limits := x.limits
	for _, o := range orgs {
		d.places = append(d.places, placeOf[o])
		// No project exists yet, so there is no project name to show:
		// one organization is a plain list, several are named by
		// their organization.
		g := orgGroup{Plain: len(orgs) <= 1, Name: "Repositories", page: o, owner: ownersOf[o][0]}
		if !g.Plain {
			g.Name, g.Link = placeOf[o].Text, o
		}
		for _, login := range ownersOf[o] {
			if g.Plain {
				d.Limits = append(d.Limits, limits[strings.ToLower(login)]...)
			} else {
				g.Limits = append(g.Limits, limits[strings.ToLower(login)]...)
			}
		}
		rows := byOrg[o]
		sort.SliceStable(rows, func(i, j int) bool { return orgRowBefore(rows[i], rows[j]) })
		// The group is as bad as its worst repository (not the slowest).
		g.Going, g.Tone = rows[0].Going, rows[0].Tone
		for _, r := range rows {
			if orgRank(r.Going) < orgRank(g.Going) {
				g.Going, g.Tone = r.Going, r.Tone
			}
		}
		head, tail := orgGroupStats(rows)
		g.sumHead = plural(len(rows), "repository", "repositories") + " · " + orgMergedText(rows, young) + " merged" + head
		g.sumTail = tail
		g.Summary = g.sumHead + g.sumTail
		for _, r := range rows {
			g.waiting += r.stats.waiting
		}
		g.Rows = rows
		for _, r := range rows {
			g.all = append(g.all, r.Name)
		}
		d.Groups = append(d.Groups, g)
	}
	// A group's state is its worst repository's; groups sit problems
	// first, then the most waiting. Those with a problem are open; the
	// only group on the page is too, as closing it would only add a
	// click.
	sort.SliceStable(d.Groups, func(i, j int) bool {
		a, b := d.Groups[i], d.Groups[j]
		if orgProblem(a.Going) != orgProblem(b.Going) {
			return orgProblem(a.Going) < orgProblem(b.Going)
		}
		return a.waiting > b.waiting
	})
	for i := range d.Groups {
		d.Groups[i].Open = orgProblem(d.Groups[i].Going) < orgNoProblem || len(d.Groups[i].Limits) > 0 || len(d.Groups) == 1
	}
	orgNeedsOrder(needs)
	d.NeedsYou = needs
	if len(needs) > orgNeedsMax {
		d.NeedsYou, d.NeedsMore = needs[:orgNeedsMax], needs[orgNeedsMax:]
	}
	return d
}

// installURL is "Add a repository", or "" without the GitHub App.
func (s *Server) installURL(ctx context.Context) string {
	if s.App == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return s.appInstallURL(s.App.Slug(ctx))
}

// homePart is All repositories' numbers again, for the page to fetch by
// itself while some are still loading (orgData.Refresh), or while the
// person's list is still being read.
func (s *Server) homePart(w http.ResponseWriter, r *http.Request) {
	r = oneVisit(r, s.Now())
	list := s.homeRepos(r)
	w.Header().Set("Cache-Control", "no-store")
	if list.reading {
		o := homeReading(orgViewOf(r.URL.Query()))
		s.render(w, "home", "org", s.page(r, pageData{Repos: []string{}, Org: &o}))
		return
	}
	repos := list.repos
	if len(repos) == 0 {
		w.Header().Set("HX-Redirect", "/")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(8*time.Second))
	defer cancel()
	o := s.homeOrg(ctx, r, list)
	// The address keeps what Find a repository, Show and the page ask
	// for, without a new history entry for each letter typed.
	w.Header().Set("HX-Replace-Url", o.View.href())
	d := s.page(r, pageData{Repos: repos, Org: &o})
	o.inWorkspaces(d.Head.Owners)
	s.render(w, "home", "org", d)
}

// orgForView is the page for view v: the rows, then what is the person's
// to see (alerts, conflicts), then each row's Needs you and the answer,
// which count every repository, then usage, then the page (orgPick).
//
// Only the rows on the page are built for the visit (build, orgRowFor):
// every other repository counts with the row built for an earlier visit
// within orgFactsFresh (orgKept, nothing read), and is built only when it
// has none that fresh. So turning pages, picking Show or typing in Find a
// repository builds at most orgPageSize rows, however many repositories
// there are, while the answer card and the totals still count all of them.
func (s *Server) orgForView(ctx context.Context, r *http.Request, repos []string, v orgView, build func(context.Context, string) (orgRow, []orgNeed, time.Time)) orgData {
	o := orgViewData(ctx, s, r, repos, v, build)
	s.orgRulesGaps(ctx, r, &o)
	return o
}

// orgViewData is orgForView without the Rules column, which a workspace's
// Home doesn't show: a read of it there would stand in for the home page's.
func orgViewData(ctx context.Context, s *Server, r *http.Request, repos []string, v orgView, build func(context.Context, string) (orgRow, []orgNeed, time.Time)) orgData {
	repos, ctx = s.orgPrepare(ctx, repos)
	now := s.Now()
	fresh := make([]bool, len(repos)) // built for this visit
	rows := make([]orgBuilt, len(repos))
	var stale []int
	for i, repo := range repos {
		if k, ok := s.orgLast.get(repo, now); ok && now.Sub(k.at) < orgFactsFresh {
			rows[i] = orgBuilt{s.withReport(k.row), k.needs, k.at}
			continue
		}
		stale = append(stale, i)
	}
	s.orgBuildAt(ctx, repos, rows, fresh, stale, build)
	x := s.orgReadsFor(ctx, r, repos)
	x.person = personNeeds(ctx, s, r, repos)
	o := s.orgAssemble(r, repos, rows, x)
	// The rows on the page are built for the visit; if any came from an
	// earlier one, they are built now and the page is put together again
	// (with nothing read again but those rows).
	index := make(map[string]int, len(repos))
	for i, repo := range repos {
		index[strings.ToLower(repo)] = i
	}
	picked := o
	orgPick(&picked, v)
	var old []int
	for _, g := range picked.Groups {
		for _, row := range g.Rows {
			if i := index[strings.ToLower(row.Name)]; !fresh[i] {
				old = append(old, i)
			}
		}
	}
	if len(old) > 0 {
		s.orgBuildAt(ctx, repos, rows, fresh, old, build)
		o = s.orgAssemble(r, repos, rows, x)
	}
	s.withUsage(ctx, r, &o)
	o.InstallURL = s.installURL(r.Context())
	for _, p := range o.places {
		l := orgLink{Text: "Groups and their limits", Href: p.Link + "?open=group"}
		if len(o.places) > 1 {
			l.Text += " in " + p.Text
		}
		o.Projects = append(o.Projects, l)
	}
	orgPick(&o, v)
	return o
}

// orgRulesWait is how long All repositories waits for its "Rules" column
// (withRulesGaps), which asks the code host whether the person may write
// (kept for a while once read): past it the page goes without the column
// and the read ends in the background, so the next visit has it (#6276).
const orgRulesWait = 500 * time.Millisecond

// orgRulesGaps is withRulesGaps that never holds the page longer than
// orgRulesWait (orgKept.rulesWait in tests).
func (s *Server) orgRulesGaps(ctx context.Context, r *http.Request, o *orgData) {
	cp := *o
	cp.Groups = make([]orgGroup, len(o.Groups))
	for i, g := range o.Groups {
		g.Rows = slices.Clone(g.Rows)
		cp.Groups[i] = g
	}
	f := s.orgLast.flight(s.rulesPerson(r), s.Now(), func() *orgRulesFlight {
		f := &orgRulesFlight{done: make(chan struct{})}
		bg := context.WithoutCancel(ctx)
		req := r.Clone(bg)
		s.goBackground("all repositories rules", func() {
			defer close(f.done)
			rctx, cancel := context.WithTimeout(bg, homeTimeout)
			defer cancel()
			s.withRulesGaps(rctx, req, &cp)
			s.orgLast.mu.Lock()
			f.groups, f.ended = cp.Groups, s.Now()
			s.orgLast.mu.Unlock()
		})
		return f
	})
	wait := s.orgLast.rulesWait
	if wait <= 0 {
		wait = pageWait(orgRulesWait)
	}
	var fire <-chan time.Time
	if s.orgLast.rulesAfter != nil {
		fire = s.orgLast.rulesAfter(wait)
	} else {
		t := time.NewTimer(wait)
		defer t.Stop()
		fire = t.C
	}
	select {
	case <-f.done:
		applyOrgRules(o, f.groups)
	case <-fire:
	case <-ctx.Done():
	}
}

// orgBuildAt builds the rows of repos at the indexes which (orgRowSafe),
// orgWorkers at a time, and marks them fresh.
func (s *Server) orgBuildAt(ctx context.Context, repos []string, rows []orgBuilt, fresh []bool, which []int, build func(context.Context, string) (orgRow, []orgNeed, time.Time)) {
	if len(which) == 0 {
		return
	}
	names := make([]string, len(which))
	for j, i := range which {
		names[j] = repos[i]
	}
	built := buildOrgRows(names, func(repo string) orgBuilt { return s.orgRowSafe(ctx, repo, build) })
	for j, i := range which {
		rows[i], fresh[i] = built[j], true
	}
}

// orgAssemble puts the page together from every repository's row: the
// groups (orgPageOf), the person's alerts and conflicts, each row's Needs
// you and the answer, over every repository.
func (s *Server) orgAssemble(r *http.Request, repos []string, rows []orgBuilt, x orgReads) orgData {
	// Today's lines, worked out in parallel for the pill just before (kept);
	// past 2 seconds the rest count their rows' own.
	nctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	built := make([]orgBuilt, len(rows))
	for i, b := range rows {
		built[i] = withItems(s, r, repos[i], s.withNeedLines(nctx, r, repos[i], b))
		if row := &built[i].row; !row.red {
			if word := s.pausedWord(r.Context(), repos[i]); word != "" {
				row.Going, row.Tone = word, toneAmber
			}
		}
	}
	o := s.orgPageOf(repos, built, x)
	s.withAlerts(r, &o)
	s.withConflicts(&o)
	withNeeds(&o, needsOf(built, x.person))
	var all []orgRow
	for i := range o.Groups {
		list := o.Groups[i].Rows
		for j := range list {
			list[j].Needs = orgNeedsCell(list[j])
		}
		all = append(all, list...)
	}
	orgGroupsNeed(&o)
	// The workspace that needs the person most comes first.
	sort.SliceStable(o.Groups, func(i, j int) bool { return o.Groups[i].NeedsN > o.Groups[j].NeedsN })
	o.Answer = orgAnswerFor(o, all)
	return o
}

// orgGroupsNeed opens each group that holds a repository with anything in
// Needs you and gives it that count in place of "All good" or "No tasks",
// so a group that needs the person never reads as fine (the count is the
// rows' Needs you, as everywhere).
func orgGroupsNeed(d *orgData) {
	for i := range d.Groups {
		g := &d.Groups[i]
		n := 0
		for _, r := range g.Rows {
			n += orgNeedsOf(r)
		}
		g.NeedsN = n
		if n == 0 {
			continue
		}
		g.Open = true
		if orgProblem(g.Going) == orgNoProblem {
			g.Going, g.Tone = strconv.Itoa(n)+" need you", toneAmber
		}
	}
}

// home is All repositories, with one repository too (#5091): the list, with
// New project above it, never a redirect. The first run shows above it
// until set up is done. Its first byte never waits for the git host
// (#6276): the person's list and the rows come from what is held or saved,
// with their age, and are read again behind them; with nothing saved the
// page says it is reading the list and asks again by itself.
func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	r = oneVisit(r, s.Now())
	list := s.homeRepos(r)
	if list.reading {
		o := homeReading(orgViewOf(r.URL.Query()))
		d := s.page(r, pageData{Title: "All repositories", Repos: []string{}, Org: &o})
		s.render(w, "home", "layout.html", d)
		return
	}
	d := s.page(r, pageData{Title: "All repositories", Repos: list.repos})
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(8*time.Second))
	defer cancel()
	if s.firstRunOn() {
		// Waiting for an owner's yes, on any device (#1795); once it is
		// installed, setup goes on.
		var to string
		if d.First, to = savedWaitRun(ctx, s, r, d.Repos); to != "" {
			http.Redirect(w, r, to, http.StatusSeeOther)
			return
		}
	}
	switch {
	case d.First != nil && len(d.Repos) == 0:
		d.Title = "Welcome to Mergepace"
	case len(d.Repos) > 0:
		// The first run shows above the list until its four steps are
		// done for one of the person's repositories (firstrun.go).
		if d.First == nil && s.firstRunOn() && !firstRunDoneInAny(s, d.Repos) {
			d.First = s.firstRunOpen(ctx, r, s.firstRunRepo(r, d.Repos))
		}
		// Set up opens first while it isn't done (#5091).
		if len(d.Repos) == 1 && d.First == nil && !s.setupStepsDone(ctx, d.Repos[0]) {
			http.Redirect(w, r, setupAt(d.Repos[0]), http.StatusFound)
			return
		}
		o := s.homeOrg(ctx, r, list)
		d.Head.Bell = d.Head.Bell.counting(o.list)
		o.inWorkspaces(d.Head.Owners)
		if o.Several {
			d.Title = "Your workspaces"
		}
		d.Org = &o
		d.How = s.howStrip(s.firstRunRepo(r, d.Repos), d.Repos...)
	case s.firstRunOn():
		// No repository yet: the first run, from step 1.
		d.Title = "Welcome to Mergepace"
		d.First = s.firstRunFor(ctx, r, "")
	}
	s.render(w, "home", "layout.html", d)
}

// rulesPerson is who the rules read is for: the signed-in login ("" with
// sign-in off).
func (s *Server) rulesPerson(r *http.Request) string {
	if s.Auth != nil {
		if u := s.Auth.Current(r); u != nil {
			return strings.ToLower(u.Login)
		}
	}
	return ""
}

// flight is person's rules read: the one running, or one that ended less
// than orgRulesKeep ago, else a new one from start. At the cap with none to
// drop, the read isn't shared.
func (k *orgKept) flight(person string, now time.Time, start func() *orgRulesFlight) *orgRulesFlight {
	k.mu.Lock()
	defer k.mu.Unlock()
	if f, ok := k.flights[person]; ok && (f.ended.IsZero() || now.Sub(f.ended) < orgRulesKeep) {
		return f
	}
	if k.flights == nil {
		k.flights = map[string]*orgRulesFlight{}
	}
	if _, ok := k.flights[person]; !ok && len(k.flights) >= orgKeptMax {
		for key, e := range k.flights {
			if !e.ended.IsZero() && now.Sub(e.ended) >= orgRulesKeep {
				delete(k.flights, key)
			}
		}
		if len(k.flights) >= orgKeptMax {
			return start()
		}
	}
	f := start()
	k.flights[person] = f
	return f
}

// applyOrgRules copies a rules read's column and gaps onto the groups and
// rows of o that it covers, by name.
func applyOrgRules(o *orgData, read []orgGroup) {
	for i := range o.Groups {
		g := &o.Groups[i]
		for _, rg := range read {
			if rg.Name != g.Name || rg.page != g.page {
				continue
			}
			g.Rules, g.Gaps, g.Invite = rg.Rules, rg.Gaps, rg.Invite
			for j := range g.Rows {
				for _, rr := range rg.Rows {
					if rr.Name == g.Rows[j].Name {
						g.Rows[j].Rules = rr.Rules
						break
					}
				}
			}
			break
		}
	}
}

// orgNeedsOrder puts security first, then a broken main, and keeps the
// order of the rest.
func orgNeedsOrder(needs []orgNeed) {
	sort.SliceStable(needs, func(i, j int) bool {
		if a, b := needs[i].item.First, needs[j].item.First; a != b {
			return a
		}
		return needs[i].red && !needs[j].red
	})
}
