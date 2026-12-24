package web

// The usage budget on Agents › How much agents may do (#3139): the Budget
// block (#337) now sits inside that card, with the one small form that
// sets this repository's budget (the second half of this file).
//
// The Agents tab's Budget block (#337; docs/design/usage/README.md, "Boards
// still to draw", "Agents › Budget", and "Who sees usage"): for the
// repository, each usage budget in force with its level and tier, what is
// set aside for work in progress, the state of starts in one sentence, the
// per-run limits and where budgets are changed; and, on each launcher row,
// whether its runs report their usage.
//
// Everything comes from what the server holds: the settings at levels, the
// budgets' state (store.DB.BudgetStates), the dispatcher's last holds, the
// plan reports and the usage reports. Nothing is read from the code host
// for it (the permission answers pages already use are kept, as elsewhere).

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

const (
	// budgetRead bounds the block's reads, so a slow database doesn't hold
	// the page.
	budgetRead = 3 * time.Second
	// budgetSetAsideRuns is the most runs in flight whose reservations
	// one page view reads.
	budgetSetAsideRuns = 50
	// budgetReportsShown is how far back a launcher's last report is looked
	// for: as far as the Setup row looks.
	budgetReportsShown = usageRunsShown

	budgetHiddenText = "Usage is shown to people with write access."
	budgetNoDBText   = "Usage budgets need a database. Whoever runs this server sets DATABASE_URL."
	// budgetsHelp is where the server's budgets are changed: the settings
	// API (an organization's and a project's are on their How much tab,
	// budgetChangeHref).
	budgetsHelp = "/docs/reference/agent-tools-and-api#settings"
	// notSnapshotText goes next to a launcher whose runs report only at
	// the end while a budget is set.
	notSnapshotText = "This agent doesn't report before each call, so its runs can only be stopped by time."
)

// budgetBlock is the Agents tab's Budget block. Exactly one of Hidden,
// None, Err and the budget lines (Lines) is what it shows.
type budgetBlock struct {
	// Hidden: the person may not see this repository's usage.
	Hidden bool
	// None: no usage budget at any level.
	None bool
	// Err says the budgets can't be read just now (nothing else shows).
	Err   string
	Lines []budgetLine
	// SetAside is "Set aside for work in progress by agents Mergepace started: …", "" when nothing is.
	SetAside string
	// State is one sentence: starting normally, holding, spreading, quiet
	// hours or a plan limit.
	State string
	// RunLimits is "Each run: at most …".
	RunLimits string
	// Change is a "Change budgets" link per level the person may change
	// that sets budgets.
	Change []budgetChange
	// Reports is each launcher's "Reports usage" line, by launcher ID; nil
	// when they can't be read (the rows say nothing then).
	Reports map[string]launcherUsage
}

// Budget is the Agents tab's Budget block, nil on other pages. It rides
// on RepoPage (repoData.Budget) so the block needs no field of its own in
// pageData.
func (d pageData) Budget() *budgetBlock {
	if d.RepoPage == nil {
		return nil
	}
	return d.RepoPage.Budget
}

// budgetLine is one budget in force.
type budgetLine struct {
	// Mine: the budget the form edits (this repository's first); the
	// others are listed under More budgets.
	Mine bool
	Text string
	// Shown: the amounts are shown, with a bar Bar wide ("82.0%").
	Shown bool
	Bar   string
	// Used and Amount are the tokens used and the budget, when Shown (the
	// Team page's budget bar).
	Used, Amount int64
}

// budgetChange is one "Change budgets" link: where, and the level it is
// from ("organization mergepace").
type budgetChange struct {
	Href, From string
}

// launcherUsage is a launcher row's "Reports usage" line.
type launcherUsage struct {
	// Known: a run of the launcher reported in the last
	// budgetReportsShown; Text is then "Reports usage: yes, last report …".
	Known bool
	Text  string
	// Href is the Setup row's address, for "Not known".
	Href string
	// Note is notSnapshotText when it applies.
	Note string
}

// budgetReader reads the budgets' state and the plan reports.
// *store.DB is one.
// Its methods are budgetReaderMethods, shared with OrgBudgetReader.
type budgetReader interface {
	budgetReaderMethods
}

// budgetForecaster is a budgetReader that also reads each budget's
// forecast (*store.DB is one; OrgBudgetReader has the same method).
type budgetForecaster interface {
	BudgetForecasts(ctx context.Context, chain store.ReserveChain) ([]store.BudgetForecast, error)
}

// budgetViewer is what the person looking may see and change.
type budgetViewer struct {
	// usage: they may see this repository's usage ("Who sees usage").
	usage bool
	// sees: they may see a shared budget's amounts at that level.
	sees func(levels.Ref) bool
	// may: they may change the settings at that level.
	may func(levels.Ref) bool
}

// agentsBudget is the Budget block for the person on r. canWrite is the
// Agents page's own write access check (pageAccess). Usage is shown as on
// the Report ("Who sees usage"): a private repository's to anyone who can
// see it, a public one's to people with write access (teamUsageShown).
func (s *Server) agentsBudget(r *http.Request, repo string, canWrite bool) *budgetBlock {
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(budgetRead))
	defer cancel()
	v := s.budgetViewerFor(r, repo)
	v.usage = s.teamUsageShown(r, repo, canWrite)
	return s.budgetBlockFor(ctx, repo, v)
}

// teamUsageShown reports whether the person on r may see repo's usage on
// the Team tab: canWrite (the page's own write access check), or
// usageShown (a private repository sign-in's list says they can see, or
// write access that list says). The list is the one the page's menu reads
// anyway (myRepos, reused): read here first so the first page after
// sign-in isn't decided before it. Anything not known is no (fail closed):
// a public repository without write access, a list that can't be read, a
// check that can't be made.
func (s *Server) teamUsageShown(r *http.Request, repo string, canWrite bool) bool {
	if canWrite {
		return true
	}
	if s.Auth != nil {
		s.myRepos(r)
	}
	return s.usageShown(r, repo)
}

// budgetViewerFor is what the person on r may see and change in repo's
// budgets ("Who sees usage"); the caller sets whether they may see the
// repository's usage. It fails closed: a check that can't be made is no.
//
//   - the repository's own budget: whoever may see its usage;
//   - an organization's or a project's: its admins (the owner's admins)
//     and people who can see every repository at that level (asked
//     fresh); without sign-in, everyone past the web password, who sees
//     every repository;
//   - the server's: whoever runs the server.
func (s *Server) budgetViewerFor(r *http.Request, repo string) budgetViewer {
	ctx := r.Context()
	var (
		read bool
		sr   store.Repository
		ok   bool
	)
	owner := func() (store.Repository, bool) {
		if !read {
			read = true
			got, err := s.levelsRepo(ctx, repo, s.readRepoID(ctx, repo))
			sr, ok = got, err == nil
		}
		return sr, ok
	}
	var asked, admin bool
	// ownerAdmin: the person administers the repository's owner (asked
	// once per page; an answer kept for pages, as canEditLevel's).
	ownerAdmin := func() bool {
		if asked || s.Auth == nil {
			return admin
		}
		asked = true
		u := s.Auth.Current(r)
		got, found := owner()
		if u == nil || u.ID <= 0 || !found {
			return false
		}
		yes, err := s.isOwnerAdmin(ctx, u.ID, u.Login, ownerIDOf(got), repo, false)
		admin = err == nil && yes
		return admin
	}
	// seesAll: the person can see every repository at ref's level, asked
	// fresh as the level pages ask (levelRepos), once per level per page.
	// It fails closed: a list that can't be read is no.
	seen := map[levels.Ref]bool{}
	seesAll := func(ref levels.Ref) bool {
		if yes, ok := seen[ref]; ok {
			return yes
		}
		yes := false
		if all, known := s.budgetLevelRepos(ctx, ref, owner); known && len(all) > 0 {
			got := map[string]bool{}
			for _, m := range s.levelRepos(r, all) {
				got[strings.ToLower(m)] = true
			}
			yes = true
			for _, repo := range all {
				yes = yes && got[strings.ToLower(repo)]
			}
		}
		seen[ref] = yes
		return yes
	}
	sees := func(ref levels.Ref) bool {
		switch ref.Kind {
		case levels.Repo:
			return true
		case levels.Server:
			return s.serverAdmin(r)
		case levels.Org, levels.Project, store.SharedKind:
			return s.Auth == nil || ownerAdmin() || seesAll(ref)
		}
		return false
	}
	may := func(ref levels.Ref) bool {
		t := levelTarget{Kind: ref.Kind, Repo: repo}
		if ref.Kind == levels.Org || ref.Kind == levels.Project {
			got, found := owner()
			if !found {
				return false
			}
			t.Owner, t.OwnerID = got.OwnerLogin, ownerIDOf(got)
		}
		return s.canEditLevel(ctx, r, t, false).OK
	}
	return budgetViewer{sees: sees, may: may}
}

// workspaceBudgetRepos lists the repositories a workspace budget holds
// (store.DB).
type workspaceBudgetRepos interface {
	WorkspaceBudgetRepos(ctx context.Context, id string) ([]string, error)
}

// budgetOrgReposMax is the most repositories of one organization the
// app's list holds (ghapp.App.InstalledRepos reads up to 3,000 per
// installation): a list that long may have been cut short, so it doesn't
// count as every repository.
const budgetOrgReposMax = 3000

// budgetLevelRepos is every repository at ref's level (an organization's
// or a project's) for the repository owner reads: a project's from the
// store, an organization's from the app's installed repositories. known
// is false when the list can't be read in budgetRead or may be cut short
// (fail closed).
func (s *Server) budgetLevelRepos(ctx context.Context, ref levels.Ref, owner func() (store.Repository, bool)) (repos []string, known bool) {
	ctx, cancel := context.WithTimeout(ctx, pageWait(budgetRead))
	defer cancel()
	switch ref.Kind {
	case store.SharedKind:
		wb, has := s.levelsStore().(workspaceBudgetRepos)
		if !has {
			return nil, false
		}
		list, err := wb.WorkspaceBudgetRepos(ctx, ref.ID)
		if err != nil {
			s.Log.Warn("agents: couldn't read the workspace budget's repositories for the Budget block", "budget", ref.ID, "err", err)
			return nil, false
		}
		return list, true
	case levels.Project:
		db := s.levelsStore()
		if db == nil {
			return nil, false
		}
		pdb, has := projectsStoreOf(db)
		if !has {
			return nil, false
		}
		list, err := pdb.ProjectRepos(ctx, ref.ID)
		if err != nil {
			s.Log.Warn("agents: couldn't read the project's repositories for the Budget block", "project", ref.ID, "err", err)
			return nil, false
		}
		for _, sr := range list {
			repos = append(repos, sr.Name)
		}
		return repos, true
	case levels.Org:
		got, found := owner()
		if !found || got.OwnerLogin == "" || s.App == nil {
			return nil, false
		}
		all, err := s.App.InstalledRepos(ctx)
		if err != nil {
			s.Log.Warn("agents: couldn't list the organization's repositories for the Budget block", "owner", got.OwnerLogin, "err", err)
			return nil, false
		}
		for _, repo := range all {
			if o, _, _ := strings.Cut(repo, "/"); strings.EqualFold(o, got.OwnerLogin) {
				repos = append(repos, repo)
			}
		}
		if len(repos) >= budgetOrgReposMax {
			return nil, false
		}
		return repos, true
	}
	return nil, false
}

// budgetBlockFor builds repo's Budget block for viewer v.
func (s *Server) budgetBlockFor(ctx context.Context, repo string, v budgetViewer) *budgetBlock {
	b := &budgetBlock{}
	now := s.Now()
	if !v.usage {
		b.Hidden = true
		b.Reports = s.launcherReports(ctx, repo, false, now)
		return b
	}
	lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil {
		s.Log.Warn("agents: couldn't read the usage settings for the Budget block", "repo", repo, "err", err)
		b.Err = budgetUnreadText
		return b
	}
	if lv == nil || len(lv.eff.Budgets()) == 0 {
		b.None = true
		b.Reports = s.launcherReports(ctx, repo, false, now)
		return b
	}
	b.Reports = s.launcherReports(ctx, repo, true, now)
	mine := formBudgetIndex(lv.eff.Budgets())
	rd, isReader := s.Usage.(budgetReader)
	if !isReader {
		b.Err = budgetNoDBText
		return b
	}
	chain, err := s.DispatchUsageChain(ctx, repo)
	refs := lv.eff.Budgets()
	if err != nil || chain.Off || len(chain.Budgets) != len(refs) {
		s.Log.Warn("agents: couldn't read the usage budgets for the Budget block", "repo", repo, "err", err)
		b.Err = budgetUnreadText
		return b
	}
	for i := range chain.Budgets {
		chain.Budgets[i].Budget.SeesLevel = v.sees(refs[i].Level)
	}
	read := store.ReserveChain{Repo: repo, Budgets: chain.Budgets, Now: now}
	var (
		states    []usage.BudgetState
		forecasts []usage.Projection
	)
	if fd, ok := s.Usage.(budgetForecaster); ok {
		// Each budget's forecast comes with its state (#2907).
		got, err := fd.BudgetForecasts(ctx, read)
		if err == nil && len(got) == len(refs) {
			for _, f := range got {
				states, forecasts = append(states, f.State), append(forecasts, f.Forecast)
			}
		} else {
			s.Log.Warn("agents: couldn't read the usage budgets' state", "repo", repo, "err", err)
			b.Err = budgetUnreadText
			return b
		}
	} else {
		var err error
		states, err = rd.BudgetStates(ctx, read)
		if err != nil || len(states) != len(refs) {
			s.Log.Warn("agents: couldn't read the usage budgets' state", "repo", repo, "err", err)
			b.Err = budgetUnreadText
			return b
		}
	}
	for i, st := range states {
		line := budgetLineOf(st, refs[i].Level, refs[i].Budget)
		if forecasts != nil && st.Visible {
			// Only where the amounts are shown: a forecast tells them.
			if p := forecasts[i]; p.Runs() {
				line.Text += " · runs out " + clockText(p.RunsOut, now) + " at this pace"
			}
		}
		line.Mine = i == mine
		b.Lines = append(b.Lines, line)
	}
	b.SetAside = s.setAside(ctx, repo, now)
	reports, err := rd.PlanReports(ctx, repo, chain.PlanLevels, now.Add(-usage.MaxWindow))
	if err != nil {
		// Without them a plan hold can't be told: say nothing rather than
		// "starting normally".
		s.Log.Warn("agents: couldn't read the plan reports", "repo", repo, "err", err)
		reports = nil
	}
	var held []dispatch.HeldReason
	if s.Launch.Held != nil {
		held = s.Launch.Held(repo)
	}
	b.State = budgetState(budgetFacts{repo: repo, now: now, chain: chain, states: states, refs: refs,
		planRefs: planRefs(lv.eff), reports: reports, plansRead: err == nil, held: held})
	b.RunLimits = runLimitsText(lv.eff.Limits())
	seen := map[levels.Ref]bool{}
	for _, lb := range refs {
		if seen[lb.Level] {
			continue
		}
		seen[lb.Level] = true
		// This repository's own budgets are changed in the form above.
		if lb.Level.Kind != levels.Repo && v.may(lb.Level) {
			b.Change = append(b.Change, budgetChange{Href: budgetChangeHref(orgPageOf(lv.slug, ownerOf(repo)), lb.Level), From: budgetPlace(lb.Level)})
		}
	}
	return b
}

// budgetChangeHref is where a budget set at level l is changed, for a
// repository of the organization whose page is org (orgPageOf): the
// usage budget on its organization's or project's How much tab
// (levelhowmuch.go), else the settings API.
func budgetChangeHref(org string, l levels.Ref) string {
	switch {
	case l.Kind == levels.Org:
		return org + "/" + workspaceTabPath(orgTabHowMuch) + "#row-usage_budgets"
	case l.Kind == levels.Project && projectIDShape(l.ID):
		return org + "/p/" + l.ID + "/" + workspaceTabPath(orgTabHowMuch) + "#row-usage_budgets"
	case l.Kind == store.SharedKind:
		return org + "/" + workspaceTabPath(orgTabHowMuch) + "#" + sharedBudgetRowID(l.ID)
	}
	return budgetsHelp
}

// budgetLineOf is one budget's line: with its amounts when st.Visible,
// else the level's name and window only.
func budgetLineOf(st usage.BudgetState, ref levels.Ref, bud settings.Budget) budgetLine {
	if !st.Visible {
		return budgetLine{Text: fmt.Sprintf("%s has %s budget%s (amounts shown to %s).",
			upperFirst(budgetPlace(ref)), withArticle(windowAdjective(bud)), tierPart(st.Tier, " for "), budgetAdmins(ref))}
	}
	pct := 0
	if st.Amount > 0 {
		pct = int(min(st.Counted, st.Amount*10) * 100 / st.Amount)
	}
	return budgetLine{Shown: true, Bar: fmt.Sprintf("%.1f%%", float64(min(pct, 100))), Used: st.Counted, Amount: st.Amount,
		Text: fmt.Sprintf("%s, %s%s: about %s of %s used (%d%%)", windowEach(bud), budgetPlace(ref), tierPart(st.Tier, ", "),
			usage.Short(max(0, st.Counted)), usage.Short(st.Amount), pct)}
}

// tierPart is ", strong tasks" (with sep) for a tier budget, "" for one
// counting all work.
func tierPart(tier, sep string) string {
	if tier == "" {
		return ""
	}
	return sep + tier + " tasks"
}

// budgetPlace names a level as the block does: "organization mergepace",
// "project Mobile app", "shared budget Mobile app" (a workspace budget
// for some of its repositories), "this repository", "this server".
func budgetPlace(r levels.Ref) string {
	switch r.Kind {
	case store.SharedKind:
		return "shared budget " + r.Name
	case levels.Server:
		return "this server"
	case levels.Org:
		return "organization " + r.Name
	case levels.Project:
		return "project " + r.Name
	}
	return "this repository"
}

// budgetAdmins is who sees a shared level's amounts, in plain words.
func budgetAdmins(r levels.Ref) string {
	if r.Kind == levels.Server {
		return "whoever runs it"
	}
	return "its admins"
}

// windowEach is "Each week", "Each day", "Every 5 hours", "Every hour".
func windowEach(b settings.Budget) string {
	return windowWords(b, "Each week", "Each day", "Every hour", "Every %d hours")
}

// windowAdjective is "weekly", "daily", "hourly", "5-hour".
func windowAdjective(b settings.Budget) string {
	return windowWords(b, "weekly", "daily", "hourly", "%d-hour")
}

// windowWords names b's window with the given words: week or day for a
// fixed window, hour for a rolling one of one hour, and hoursFormat (with
// the hours) for a longer rolling one.
func windowWords(b settings.Budget, week, day, hour, hoursFormat string) string {
	switch {
	case b.Window == settings.WindowFixed && b.Every == settings.EveryWeek:
		return week
	case b.Window == settings.WindowFixed:
		return day
	case b.Hours == 1:
		return hour
	}
	return fmt.Sprintf(hoursFormat, b.Hours)
}

// withArticle is "a weekly", "an hourly", "an 8-hour".
func withArticle(w string) string {
	for _, p := range []string{"hour", "8", "11-", "18-"} {
		if strings.HasPrefix(w, p) {
			return "an " + w
		}
	}
	if w != "" && strings.ContainsRune("aeiou", rune(w[0])) {
		return "an " + w
	}
	return "a " + w
}

// Errors made from internal/message's shared sentences.
var (
	budgetUnreadText = message.CouldntRead("the usage budgets").Text()
)
