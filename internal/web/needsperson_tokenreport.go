package web

// The token report in Needs you (docs/design/recovery/README.md, "Other
// uses of the helper"; #159): one item for the waiting suggestions, about
// the first, with Apply and Skip for admins and what the helper saw
// behind it. Apply makes the change through the same checks as on the
// Rules tab ("Looser:" asked first); nothing is applied by Mergepace
// itself. The rest wait behind it, and all show on the Report
// (usage_suggest.html). It reads the saved suggestions only.

import (
	"context"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/usage"
	"github.com/mergepace/mergepace/internal/web/agentspage"
	"github.com/mergepace/mergepace/internal/web/weekrows"
)

// tokenNeed is the item: the waiting suggestions, oldest first.
type tokenNeed struct {
	List []helperuse.Suggestion
	// By is who worked them out, in plain words ("the hosted model").
	By string
	// Admin: the viewer may press Apply and Skip.
	Admin bool
	// Stopped are the connections Mergepace stopped starting agents with.
	Stopped []stoppedConn
	// Silent are the connections whose token reports stopped (#483).
	Silent []usage.Silent
	// Empty is set when runs that did nothing are over the limit (#22).
	Empty *stats.EmptyRuns
}

// Items is how many Needs-you items n makes.
func (n tokenNeed) Items() int {
	items := len(n.Stopped) + len(n.Silent)
	if len(n.List) > 0 {
		items++
	}
	if n.Empty != nil {
		items++
	}
	return items
}

// tokenNeedFor is repo's item; nil when no suggestion waits. The helper's
// name is the one in force now.
func (s *Server) tokenNeedFor(ctx context.Context, r *http.Request, repo string) *tokenNeed {
	list := s.tokenWaiting(ctx, repo)
	stopped := stoppedConns(ctx, s, repo)
	silent := s.tokenSilent(ctx, repo)
	empty := s.emptyRunsNeed(ctx, repo)
	if len(list) == 0 && len(stopped) == 0 && len(silent) == 0 && empty == nil {
		return nil
	}
	n := &tokenNeed{List: list, Stopped: stopped, Silent: silent, Empty: empty}
	if len(list) > 0 {
		n.By = s.tokenBy(ctx, repo)
	}
	if ok, err := s.editAccess(ctx, r, repo, false); err == nil && ok {
		n.Admin = true
	}
	return n
}

// tokenBy is who the report's suggestions are credited to: the helper set
// for repo now ("the helper" when that can't be read).
func (s *Server) tokenBy(ctx context.Context, repo string) string {
	if s.Router == nil {
		return "the helper"
	}
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil {
		return "the helper"
	}
	helper, conn := s.asking().Default(cfg).RecoveryHelper()
	return s.recoveryHelperName(ctx, repo, helper, conn)
}

// tokenSuggestText is what a role-text suggestion would set, as the
// escaped text in a fold ("" for a setting).
func tokenSuggestText(sg helperuse.Suggestion) template.HTML {
	if sg.Change.Kind != helperuse.KindRoleText {
		return ""
	}
	text := sg.Change.Text
	if strings.TrimSpace(text) == "" {
		text = "(no text: the role's own rule would be removed)"
	}
	return template.HTML(`<pre class="outside">` + template.HTMLEscapeString(text) + `</pre>`)
}

// tokenRow is the item as a shared row.
func (d liveData) tokenRow(n tokenNeed) uiRow {
	sg := n.List[0]
	id := strconv.FormatInt(sg.ID, 10)
	r := uiRow{ID: "token-report", Title: "Apply or skip: " + lowerFirst(tokenTitle(sg)), Line: "Suggested by " + n.By + ". Apply it or skip it.",
		Pill: &uiPill{Text: "Suggestion", Tone: toneWarn}}
	r.Details = tokenNumbers(sg)
	if more := len(n.List) - 1; more > 0 {
		r.Details = append(r.Details, plural(more, "more suggestion", "more suggestions")+" after this one: see the Report.")
	}
	if x := tokenSuggestText(sg); x != "" {
		r.Fold = &uiFold{Summary: "The text", Extra: x}
	}
	if !n.Admin {
		r.Line = "An admin can apply this."
		r.Action = needLink("Open Report", weekrows.At(repoPath(d.Repo), 0, "usage-suggestions"))
		return r
	}
	r.Action = d.needPost("Apply", "/usage-suggestions/"+id+"/apply")
	r.Also = []*uiAction{d.needPost("Skip", "/usage-suggestions/"+id+"/skip")}
	return r
}

// stoppedConn is a connection Mergepace starts no agents with any more: its
// name and why, with the fix.
type stoppedConn struct{ ID, Name, Why string }

// stoppedConns is repo's own connections that stopped (launcher.Broken), so a
// person sees it without opening Agents. A paused one isn't listed: a person
// stopped it. Nothing when they can't be read.
func stoppedConns(ctx context.Context, s *Server, repo string) []stoppedConn {
	if s.Launch.Store == nil {
		return nil
	}
	ls, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		return nil
	}
	var out []stoppedConn
	for _, l := range ls {
		if l.Broken != "" && !l.Paused && l.Kind != launcher.KindWorker {
			out = append(out, stoppedConn{ID: l.ID, Name: s.kindTitle(string(l.Kind)), Why: launcher.CleanReason(brokenWhy(s, l))})
		}
	}
	return out
}

// tokenSilent is repo's connections whose token reports stopped, from the
// saved starts and reports of the last 7 days (the same read as Setup's
// usage row, kept a minute). Nothing when they can't be read.
func (s *Server) tokenSilent(ctx context.Context, repo string) []usage.Silent {
	rd, ok := s.Usage.(teamUsageReader)
	if !ok || s.Launch.Store == nil {
		return nil
	}
	now := s.Now()
	seen, starts, err := s.usageSeenCached(ctx, rd, repo, now)
	if err != nil {
		return nil
	}
	return usage.SilentConnections(finishedRuns(starts, seen, now))
}

// finishedRuns are the starts a launcher accepted whose run called in and
// is old enough that its report would be here by now (usage.RunLimit),
// with whether each reported.
func finishedRuns(starts []launcher.Start, seen map[string]usageSeen, now time.Time) []usage.FinishedRun {
	var out []usage.FinishedRun
	for _, st := range starts {
		if st.Result != launcher.ResultSent || st.CalledIn.IsZero() || st.LauncherID == "" || now.Sub(st.At) < usage.RunLimit {
			continue
		}
		out = append(out, usage.FinishedRun{Connection: st.LauncherID, At: st.At, Reported: seen[strings.ToLower(st.ID)].any})
	}
	return out
}

// silentRows are the items about connections: the ones that stopped, then
// the "Token reports stopped" ones, one per connection, then the item for runs that did nothing when it applies (#22).
func (d liveData) silentRows(n tokenNeed) []uiRow {
	var out []uiRow
	for _, c := range n.Stopped {
		out = append(out, uiRow{ID: "stopped-" + c.ID, Title: "Fix a connection that stopped: " + c.Name,
			Line:   c.Why + " Then press Test on its row.",
			Pill:   &uiPill{Text: "Stopped", Tone: toneBad},
			Action: needLink("Open Agents", agentsAt(d.Repo, agentspage.Connections))})
	}
	for _, sc := range n.Silent {
		out = append(out, uiRow{ID: "token-silent-" + sc.Connection, Title: "Get the token reports back",
			Line:   "Connection " + sc.Connection + " has sent no report for its last " + strconv.Itoa(sc.Runs) + " runs, since " + sc.Since.UTC().Format("2 Jan") + ". The next report closes this.",
			Pill:   &uiPill{Text: "Check", Tone: toneWarn},
			Action: needLink("Open setup", setupAt(d.Repo)+"#setup-"+setupcheck.KeyUsageReport)})
	}
	if n.Empty != nil {
		out = append(out, d.emptyRunsRow(*n.Empty))
	}
	return out
}

// sentCounter counts a repository's accepted starts in the database
// (store.DB.SentStarts).
type sentCounter interface {
	SentStarts(ctx context.Context, repo string, since time.Time) (int, error)
}

// emptyRunsNeed is repo's runs that did nothing over the last 7 days when
// they are over the limit (stats.EmptyRuns.Over); nil otherwise or when
// they can't be read. Both numbers are the database's own counts of the
// same days: a read of the starts stops at launcher.MaxStartsRead, which
// would make the share too high on a busy repository. Nothing is read from
// the code host.
func (s *Server) emptyRunsNeed(ctx context.Context, repo string) *stats.EmptyRuns {
	c, _ := s.Usage.(PreventedCounter)
	starts, ok := s.Launch.Store.(sentCounter)
	if c == nil || !ok || s.Now == nil {
		return nil
	}
	now := s.Now()
	groups, err := c.PreventedCounts(ctx, repo, now.Add(-usageRunsShown), now.Add(time.Minute))
	if err != nil || stats.EmptyRunsOf(groups, 0).Empty == 0 {
		return nil
	}
	sent, err := starts.SentStarts(ctx, repo, now.Add(-usageRunsShown))
	if err != nil {
		return nil
	}
	return emptyRunsOf(sent, groups)
}

// emptyRunsOf is the week's runs that did nothing out of sent, nil when not
// over the limit.
func emptyRunsOf(sent int, groups []stats.PreventedGroup) *stats.EmptyRuns {
	e := stats.EmptyRunsOf(groups, sent)
	if !e.Over() {
		return nil
	}
	return &e
}

// emptyRunsFix is the one thing to do about the most common answer.
func emptyRunsFix(why string) string {
	switch why {
	case "no_free_task":
		return "Add a task, or start fewer agents."
	case route.CauseOpenLimit:
		return "Pull requests come faster than they merge: merge or close some, or start fewer agents."
	case "pace_reached", route.CauseFixPlace, route.CauseMostAgents:
		return "Enough agents are already working: start fewer agents."
	case "files_in_use":
		return "Free tasks wait on files that open pull requests hold: merge or close them, or split the tasks."
	}
	return "Check that a free task fits the agent's tier and files."
}

// emptyRunsRow is the item for runs that did nothing.
func (d liveData) emptyRunsRow(e stats.EmptyRuns) uiRow {
	line := "Runs that did nothing: " + strconv.Itoa(e.Empty) + " of " + strconv.Itoa(e.Starts) + " in the last 7 days."
	if e.TopWhy != "" {
		line += " Most often: " + emptyWhyWords(e.TopWhy) + " (" + strconv.Itoa(e.TopCount) + ")."
	}
	return uiRow{ID: "empty-runs", Title: "Cut the runs that do nothing", Line: line + " " + emptyRunsFix(e.TopWhy) + " This closes when they are under 10%.",
		Pill:   &uiPill{Text: "Check", Tone: toneWarn},
		Action: needLink("Open Agents", repoPath(d.Repo)+"/agents")}
}
