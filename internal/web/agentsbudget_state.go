package web

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// budgetFacts are what the state sentence is told from.
type budgetFacts struct {
	repo   string
	now    time.Time
	chain  dispatch.UsageChain
	states []usage.BudgetState
	refs   []levels.LevelBudget
	// planRefs name the levels that hold all on a plan limit, by their
	// budget level.
	planRefs map[store.BudgetLevel]levels.Ref
	reports  []store.UsageReport
	// plansRead: the plan reports were read.
	plansRead bool
	held      []dispatch.HeldReason
}

// budgetState is the one-sentence state of starts: quiet hours first, then
// a plan limit, then a budget that holds or spreads, else "Starting
// normally." A shared budget the person may not see holds without numbers.
// "" when it can't be told (the plan reports weren't read).
func budgetState(f budgetFacts) string {
	if until := dispatch.QuietUntil(f.chain.QuietHours, f.now); !until.IsZero() {
		return "Quiet hours until " + clockText(until, f.now) + "."
	}
	if !f.plansRead {
		return ""
	}
	if s := planState(f); s != "" {
		return s
	}
	var (
		code   dispatch.HoldCode
		resets time.Time
	)
	for _, h := range f.held {
		switch h.Code {
		case dispatch.HoldUsageBudget:
			code, resets = h.Code, laterOf(resets, h.Resets)
		case dispatch.HoldUsagePace:
			if code == "" || code == dispatch.HoldUsagePace {
				code, resets = h.Code, laterOf(resets, h.Resets)
			}
		}
	}
	// A budget whose room for new work is gone holds whatever the
	// dispatcher last saw.
	full := -1
	for i, st := range f.states {
		if st.Counted >= st.Amount-st.Reserve && (full < 0 || st.FreesAt.After(f.states[full].FreesAt)) {
			full = i
		}
	}
	switch {
	case full >= 0 || code == dispatch.HoldUsageBudget:
		i := full
		if i < 0 {
			i = holdingBudget(f.states, resets)
		}
		until := resets
		if full >= 0 {
			until = laterOf(until, f.states[full].FreesAt)
		}
		return holdingText(f.states[i], f.refs[i], until, f.now)
	case code == dispatch.HoldUsagePace:
		if resets.IsZero() {
			return "Spreading: new work starts as the budget's window goes on."
		}
		return "Spreading: next start about " + clockText(resets, f.now) + "."
	}
	return "Starting normally."
}

// holdingText is the sentence for a budget that holds starts.
func holdingText(st usage.BudgetState, lb levels.LevelBudget, until, now time.Time) string {
	if !st.Visible {
		s := "Held by a shared budget of " + budgetPlace(lb.Level)
		if until.IsZero() {
			return s + "."
		}
		return s + "; starts again about " + clockText(until, now) + "."
	}
	name := "the " + windowAdjective(lb.Budget) + " budget" + tierPart(st.Tier, " for ")
	if lb.Level.Kind != levels.Repo {
		name += " of " + budgetPlace(lb.Level)
	}
	s := "Holding: " + name + " is used up."
	if until.IsZero() {
		return s
	}
	return s + " Starts again about " + clockText(until, now) + "."
}

// holdingBudget is the budget the dispatcher's hold is about: the one that
// frees up when the hold's reset says (the latest such, as the hold keeps
// the latest), else, when none matches, the tightest.
func holdingBudget(states []usage.BudgetState, resets time.Time) int {
	if !resets.IsZero() {
		match := -1
		for i, st := range states {
			if st.FreesAt.Equal(resets) {
				match = i
				break
			}
		}
		if match >= 0 {
			return match
		}
	}
	return tightest(states)
}

// tightest is the budget with the least room left for new work.
func tightest(states []usage.BudgetState) int {
	best := 0
	for i, st := range states {
		if st.Amount-st.Reserve-st.Counted < states[best].Amount-states[best].Reserve-states[best].Counted {
			best = i
		}
	}
	return best
}

// planState is the plan limit's sentence, "" when no plan window holds
// the repository: its own runs' reports first ("Your agents' plan
// reported 96% of its 5-hour limit used."), else another repository's
// through a level that holds all, with no repository or percentage.
func planState(f budgetFacts) string {
	percent := f.chain.PlanPercent
	if percent == 0 {
		percent = settings.DefaultPlanLimitPercent
	}
	var (
		own      usage.PlanHold
		used     float64
		other    time.Time
		otherRef levels.Ref
	)
	for _, rep := range f.reports {
		if strings.EqualFold(rep.Report.Repo, f.repo) {
			h, ok := usage.NewPlanHold(rep.Report, rep.ReceivedAt, percent, nil)
			if !ok || !h.Until.After(f.now) || !h.Until.After(own.Until) {
				continue
			}
			own = h
			used = 0
			for _, w := range rep.Report.Plan {
				if w.Window == h.Window && w.UsedPercent != nil {
					used = max(used, *w.UsedPercent)
				}
			}
			continue
		}
		h, ok := usage.NewPlanHold(rep.Report, rep.ReceivedAt, percent, nil)
		if !ok || !h.Until.After(f.now) || !h.Until.After(other) {
			continue
		}
		ref, found := reportLevel(rep.Report.Repo, f.repo, f.chain.PlanLevels, f.planRefs)
		if !found {
			continue
		}
		other, otherRef = h.Until, ref
	}
	if !own.Until.IsZero() {
		return fmt.Sprintf("Your agents' plan reported %d%% of its %s limit used. Starts again at %s.",
			int(used), planWindowName(own.Window), clockText(own.Until, f.now))
	}
	if !other.IsZero() {
		return fmt.Sprintf("A plan limit was reported in %s. Starts again at %s.", budgetPlace(otherRef), clockText(other, f.now))
	}
	return ""
}

// reportLevel is the level that holds all through which another
// repository's report holds repo: the organization when both have the same
// owner, else the narrowest of the others the store matched it by (a
// project, then the server).
func reportLevel(from, repo string, plan []store.BudgetLevel, refs map[store.BudgetLevel]levels.Ref) (levels.Ref, bool) {
	fromOwner, _, _ := strings.Cut(from, "/")
	owner, _, _ := strings.Cut(repo, "/")
	var best levels.Ref
	found := false
	for _, l := range plan {
		ref, ok := refs[store.BudgetLevel{Kind: l.Kind, Key: strings.ToLower(l.Key)}]
		if !ok {
			continue
		}
		switch l.Kind {
		case store.BudgetOrg:
			if strings.EqualFold(fromOwner, owner) {
				return ref, true
			}
		case store.BudgetServer:
			if !found {
				best, found = ref, true
			}
		}
	}
	return best, found
}

// planRefs are the levels that set the plan limit in force and the
// stricter ones above it, by their budget level, to name them.
func planRefs(eff levels.Effective) map[store.BudgetLevel]levels.Ref {
	out := map[store.BudgetLevel]levels.Ref{}
	add := func(r levels.Ref) {
		out[store.BudgetLevel{Kind: string(r.Kind), Key: strings.ToLower(r.ID)}] = r
	}
	res := eff.Get(levels.PlanLimit)
	add(res.From)
	for _, f := range res.Floors {
		add(f.Level)
	}
	return out
}

// planWindowName is "5-hour" or "weekly".
func planWindowName(w string) string {
	if w == usage.FiveHourWindow {
		return "5-hour"
	}
	return "weekly"
}

// clockText is t as pages show a time to come: "14:20 UTC" on now's day,
// else with its day ("Mon Nov 23, 14:20 UTC"); pages show it in the
// viewer's time zone (localTimes).
func clockText(t, now time.Time) string {
	t = t.UTC()
	if t.Format(time.DateOnly) == now.UTC().Format(time.DateOnly) {
		return t.Format("15:04") + " UTC"
	}
	return t.Format("Mon Jan 2, 15:04") + " UTC"
}

// runLimitsText is "Each run: at most 180 min, about 1M tokens for
// builders, 5 reviews." for the limits in force while a budget is set.
func runLimitsText(l levels.Limits) string {
	parts := []string{fmt.Sprintf("at most %d min", l.RunMinutes)}
	var each []string
	for _, role := range settings.RunRoles {
		if n, ok := l.RunUsage[role]; ok && n > 0 {
			each = append(each, "about "+usage.Short(n)+" tokens for "+role+"s")
		}
	}
	switch {
	case len(each) == 0:
		parts = append(parts, "about twice what it set aside")
	case len(each) < len(settings.RunRoles):
		parts = append(parts, strings.Join(each, ", "), "twice what it set aside for the others")
	default:
		parts = append(parts, strings.Join(each, ", "))
	}
	parts = append(parts, fmt.Sprintf("%d reviews", l.RunReviews))
	if l.RunTasks > 0 {
		parts = append(parts, fmt.Sprintf("%d tasks for builders", l.RunTasks))
	}
	return "Each run: " + strings.Join(parts, ", ") + "."
}

// setAside is "Set aside for work in progress by agents Mergepace started: about 600k (2 tasks, 1
// review)." for the runs of repo Mergepace started that still run, from
// what each reserved less what it used; "" when nothing is set aside or it
// can't be read.
func (s *Server) setAside(ctx context.Context, repo string, now time.Time) string {
	rs, ok := s.Usage.(RunLimitStore)
	if !ok {
		return ""
	}
	running := s.runningStarts(ctx, repo, now)
	if len(running.runs) == 0 {
		return ""
	}
	count, err := s.budgetCount(ctx, repo)
	if err != nil {
		return ""
	}
	var (
		total          float64
		tasks, reviews int
		read           int
	)
	seen := map[string]bool{}
	for _, run := range running.runs {
		id := runStartID(run)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if read++; read > budgetSetAsideRuns {
			break
		}
		used, err := rs.RunUsed(ctx, repo, id, count)
		if err != nil {
			s.Log.Warn("agents: couldn't read what a run set aside", "repo", repo, "start", id, "err", err)
			return ""
		}
		open := used.Reserved - used.Used
		if open <= 0 {
			continue
		}
		total += open
		if st, ok := running.byID[id]; ok && st.Role == launcher.RoleReviewer {
			reviews++
		} else {
			tasks++
		}
	}
	if total < 1 {
		return ""
	}
	var what []string
	if tasks > 0 {
		what = append(what, plural(tasks, "task", "tasks"))
	}
	if reviews > 0 {
		what = append(what, plural(reviews, "review", "reviews"))
	}
	return fmt.Sprintf("Set aside for work in progress by agents Mergepace started: about %s (%s).", usage.Short(int64(total+0.5)), strings.Join(what, ", "))
}

// launcherReports is each launcher's "Reports usage" line, by launcher ID,
// from the stored reports of the runs it started in the last
// budgetReportsShown. A launcher with no entry has no report: its row says
// "Not known". budget: a usage budget is in force, so a launcher whose
// runs never sent a snapshot gets notSnapshotText. nil when the starts or
// reports can't be read.
func (s *Server) launcherReports(ctx context.Context, repo string, budget bool, now time.Time) map[string]launcherUsage {
	rd, isReader := s.Usage.(teamUsageReader)
	if !isReader || s.Launch.Store == nil {
		return nil
	}
	from := now.Add(-budgetReportsShown)
	starts, err := s.Launch.Store.RecentStarts(ctx, repo, from)
	if err != nil {
		s.Log.Warn("agents: reading the starts for the launchers' usage", "repo", repo, "err", err)
		return nil
	}
	reports, err := rd.UsageReports(ctx, repo, from, now)
	if err != nil {
		s.Log.Warn("agents: reading the usage reports for the launchers' usage", "repo", repo, "err", err)
		return nil
	}
	byStart := make(map[string]string, len(starts))
	for _, st := range starts {
		if st.LauncherID != "" {
			byStart[strings.ToLower(st.ID)] = st.LauncherID
		}
	}
	type seen struct {
		last     time.Time
		snapshot bool
	}
	by := map[string]seen{}
	for _, r := range reports {
		l, ok := byStart[strings.ToLower(strings.TrimSpace(r.StartID))]
		if !ok {
			continue
		}
		x := by[l]
		if r.ReceivedAt.After(x.last) {
			x.last = r.ReceivedAt
		}
		x.snapshot = x.snapshot || r.Kind == "snapshot"
		by[l] = x
	}
	cover, _ := s.repoCoverage(ctx, s.orgUsageReader(), repo)
	out := make(map[string]launcherUsage, len(by))
	for l, x := range by {
		u := launcherUsage{Known: true, Text: "Reports usage: yes, last report " + setupcheck.Ago(now.Sub(x.last))}
		if cover.Runs() > 0 {
			u.Text += " · " + cover.From() + ", last 7 days"
		}
		if budget && !x.snapshot {
			u.Note = notSnapshotText
		}
		out[l] = u
	}
	return out
}

// launcherUsageOf is the "Reports usage" line of the launcher row named
// id, or nil when the block has none (reports unread, or not a launcher).
func (b *budgetBlock) launcherUsageOf(repo, id string) *launcherUsage {
	if b == nil || b.Reports == nil {
		return nil
	}
	if u, ok := b.Reports[id]; ok {
		return &u
	}
	return &launcherUsage{Text: "Not known: set up the usage report", Href: repoPath(repo) + "/setup#setup-" + setupcheck.KeyUsageReport}
}
