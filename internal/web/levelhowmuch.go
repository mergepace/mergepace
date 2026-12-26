package web

// The limits a workspace sets for its repositories, in words: their titles,
// their values and what gets looser (docs/design/lean/README.md, "Where every
// setting goes"). They are changed in the side panels of Defaults
// (panelsave.go); Recent changes and the "Looser:" questions read these words,
// which are the ones a repository's own limits use (limitDefs), so the two
// can't drift. Agent starts a day is a limit each repository gets, not one
// pool shared by all of them.

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// orgHowMuchSettings are the limits a workspace sets.
var orgHowMuchSettings = []levels.Setting{levels.Agents, levels.StartBudget, levels.ReviewParallel, levels.QuietHours, levels.UsageBudgets, levels.MaxPerHour,
	levels.ClaimMinutes, levels.RunMinutes, levels.ReviewRounds, levels.BiggestTask, levels.PlanLimit, levels.UseLeftover}

// orgHowMuchSetting reports whether s is one of them.
func orgHowMuchSetting(s levels.Setting) bool { return slices.Contains(orgHowMuchSettings, s) }

// howMuchNumber is one whole-number limit of the tab: its range, its
// default when no level sets it (0: the server always sets it) and its
// words.
type howMuchNumber struct {
	min, max, def int
	unit          func(int) string
}

// howMuchNumberOf is setting s's number, when it is one.
func howMuchNumberOf(s levels.Setting) (howMuchNumber, bool) {
	switch s {
	case levels.MaxPerHour:
		d, _ := limitDefByKey(limitMerges)
		return howMuchNumber{min: d.Min, max: d.Max, unit: d.Unit}, true
	case levels.RunMinutes:
		return howMuchNumber{min: settings.MinRunMinutes, max: settings.MaxRunMinutes, def: settings.DefaultRunMinutes,
			unit: func(n int) string { return strconv.Itoa(n) + " minutes" }}, true
	case levels.ReviewRounds:
		return howMuchNumber{min: 1, max: settings.MaxReviewRounds, def: settings.DefaultReviewRounds,
			unit: func(n int) string { return plural(n, "round", "rounds") }}, true
	case levels.ClaimMinutes:
		d, _ := limitDefByKey(limitClaim)
		return howMuchNumber{min: d.Min, max: d.Max, unit: d.Unit}, true
	case levels.StartBudget:
		return howMuchNumber{min: 1, max: settings.MaxDailyStarts, def: config.Default().Pace.DailyStarts,
			unit: func(n int) string { return strconv.Itoa(n) + " a day" }}, true
	case levels.RecoveryAfter, levels.RecoveryActions, levels.RecoveryChecks:
		return recoveryNumber(s)
	case levels.TrainSize:
		// The merge train's size is a Rules row (levelpages_rows.go), a
		// number like these.
		return howMuchNumber{min: config.MinTrainSize, max: config.MaxTrainSize, def: config.DefaultTrainSize,
			unit: func(n int) string { return plural(n, "pull request", "pull requests") }}, true
	case levels.ReviewParallel:
		return howMuchNumber{min: settings.MinReviewParallel, max: settings.MaxReviewParallel, def: settings.DefaultReviewParallel,
			unit: func(n int) string { return plural(n, "reviewer", "reviewers") }}, true
	}
	return howMuchNumber{}, false
}

// howMuchTitle is a How much row's title and hint, as the repository's
// card names it.
func howMuchTitle(s levels.Setting) (title, hint string, ok bool) {
	switch s {
	case levels.Agents:
		return "Agents at once", "Fewest and Most agents working at the same time.", true
	case levels.UsageBudgets:
		return "Usage budget", "Budgets add up: a repository's own budget applies as well as this one.", true
	case levels.StartBudget:
		return "Agent starts a day", "For each repository here, not shared by all of them.", true
	case levels.ReviewParallel:
		return "Reviewers at once", "For each repository here.", true
	case levels.MaxPerHour:
		d, _ := limitDefByKey(limitMerges)
		return d.Name, "", true
	case levels.RunMinutes:
		return "Longest run", "", true
	case levels.ReviewRounds:
		return "Review rounds", "", true
	case levels.QuietHours:
		return "Quiet hours", "", true
	case levels.BiggestTask:
		return "Biggest task", "A bigger task is shown as too big, so it can be split.", true
	case levels.PlanLimit:
		return "Plan limits", "New starts wait when an agent's plan reports this much used.", true
	case levels.UseLeftover:
		return "Use what's left before the reset", "In the last hour before a budget resets, spreading is ignored for new work.", true
	case levels.ClaimMinutes:
		d, _ := limitDefByKey(limitClaim)
		return d.Name, "", true
	case levels.RecoveryAfter, levels.RecoveryActions, levels.RecoveryChecks:
		return recoveryRowTitle(s)
	}
	return "", "", false
}

// agentsText is an agents range in words: "Most 8 · fewest 1".
func agentsText(a levels.AgentRange) string {
	return fmt.Sprintf("Most %d · fewest %d", a.Most, a.Fewest)
}

// budgetsText is the budgets a level sets, in words: "none", "2M tokens a
// week · hold new starts", with "and N more" when there are more.
func budgetsText(bs settings.Budgets) string {
	if len(bs) == 0 {
		return "none"
	}
	t := "a budget set with the settings API"
	if simpleBudget(bs[0]) {
		spec := specOf(bs[0])
		t = spec.text()
		if !spec.Notify {
			t += " · hold new starts"
		}
	}
	if len(bs) > 1 {
		t += fmt.Sprintf(" and %d more", len(bs)-1)
	}
	return t
}

// howMuchValueText is a value of a How much setting in words; false for
// any other setting, or a value of another type. Nil is a limit no level
// sets: no budget, no quiet hours, or the number's default.
func howMuchValueText(s levels.Setting, v any) (string, bool) {
	if v == nil {
		switch s {
		case levels.UsageBudgets, levels.QuietHours:
			return "none", true
		case levels.BiggestTask, levels.PlanLimit, levels.UseLeftover:
			return limitFormText(s, nil), true
		}
		if num, ok := howMuchNumberOf(s); ok && num.def > 0 {
			return num.unit(num.def), true
		}
		return "", false
	}
	switch s {
	case levels.Agents:
		a, ok := v.(levels.AgentRange)
		if !ok || a == (levels.AgentRange{}) {
			return "", false
		}
		return agentsText(a), true
	case levels.UsageBudgets:
		switch bs := v.(type) {
		case settings.Budgets:
			return budgetsText(bs), true
		case []levels.LevelBudget:
			out := make(settings.Budgets, 0, len(bs))
			for _, lb := range bs {
				out = append(out, lb.Budget)
			}
			return budgetsText(out), true
		}
		return "", false
	case levels.QuietHours:
		q, ok := v.(settings.QuietHours)
		if !ok {
			return "", false
		}
		return limitQuietText(q), true
	case levels.BiggestTask, levels.PlanLimit, levels.UseLeftover:
		if !formLimitReadable(s, v) {
			return "", false
		}
		return limitFormText(s, v), true
	}
	num, ok := howMuchNumberOf(s)
	if !ok {
		return "", false
	}
	n, ok := v.(int)
	if !ok {
		return "", false
	}
	if n == 0 && num.def > 0 {
		n = num.def // not set anywhere: the default applies
	}
	if n == 0 {
		return "", false
	}
	return num.unit(n), true
}

// howMuchLooser is the "Looser:" lines of a change of a How much setting
// that the levels' preview doesn't order (more agents at once, a task held
// longer), from the values in force at the call's level before and after
// it, in the repository card's words. A value that can't be worked out
// counts as looser (fail closed).
func (s *Server) howMuchLooser(c *levelCall, d levels.Def, change store.Change) []string {
	if _, form := limitFormDefByLevel(d.Setting); d.Setting != levels.Agents && d.Setting != levels.ClaimMinutes && !form {
		return nil
	}
	before, after, ok := s.inForceBeforeAfter(c, d, change)
	if !ok {
		return []string{inForceLooserText}
	}
	switch d.Setting {
	case levels.BiggestTask, levels.PlanLimit, levels.UseLeftover:
		// A level that sets none is no limit, not a looser one: the
		// preview counts it so, these lines don't.
		return formLimitLooser(d.Setting, before, after)
	case levels.Agents:
		b, bok := before.(levels.AgentRange)
		a, aok := after.(levels.AgentRange)
		if !bok || !aok {
			return []string{inForceLooserText}
		}
		var out []string
		if a.Most > b.Most {
			out = append(out, fmt.Sprintf("Looser: up to %d agents at once, instead of %d.", a.Most, b.Most))
		}
		if a.Fewest > b.Fewest {
			out = append(out, fmt.Sprintf("Looser: at least %d agents kept working at once, instead of %d.", a.Fewest, b.Fewest))
		}
		return out
	default: // levels.ClaimMinutes
		b, bok := before.(int)
		a, aok := after.(int)
		if !bok || !aok {
			return []string{inForceLooserText}
		}
		if a > b {
			ld, _ := limitDefByKey(limitClaim)
			return []string{ld.Looser(b, a)}
		}
		return nil
	}
}

// inForceBeforeAfter is d's value in force at the call's level (an
// organization or a project) before change and after it: the chain down to
// the level, without the levels below. ok is false when either can't be
// worked out, or the change isn't a value's.
func (s *Server) inForceBeforeAfter(c *levelCall, d levels.Def, change store.Change) (before, after any, ok bool) {
	if change.Op != store.SetValue && change.Op != store.UseParent {
		return nil, nil, false
	}
	server, _ := s.serverLevel()
	b, err := levels.Resolve(chainTo(c), server)
	if err != nil {
		return nil, nil, false
	}
	ch := chainTo(c)
	var cur **levels.Level
	switch c.ref.Kind {
	case levels.Org:
		cur = &ch.Org
	default:
		return nil, nil, false
	}
	own := levels.Level{Ref: c.ref, Settings: map[levels.Setting]levels.Entry{}}
	if *cur != nil {
		own.Ref = (*cur).Ref
		maps.Copy(own.Settings, (*cur).Settings)
	}
	e := own.Settings[d.Setting]
	e.Value = nil
	if change.Op == store.SetValue {
		e.Value = change.Value
	}
	own.Settings[d.Setting] = e
	*cur = &own
	a, err := levels.Resolve(ch, server)
	if err != nil {
		return nil, nil, false
	}
	return b.Get(d.Setting).Value, a.Get(d.Setting).Value, true
}

// looserOnce is the "Looser:" lines of one change: the levels preview's,
// and howMuchLooser's only when the preview has none, so one change never
// shows two lines in two sets of words (#3783).
func looserOnce(preview, howMuch []string) []string {
	if len(preview) > 0 {
		return preview
	}
	return howMuch
}

// levelUsageShown reports whether the person on r may see the usage
// amounts of the level c is (an organization's or a project's), whose
// repositories they can see are repos: the level's admins and people who
// can see every repository at it (budgetViewerFor's rule), and then only
// when "Who sees usage" lets them see each of those repositories' usage
// (usageShown). Everyone without sign-in. It fails closed.
func (s *Server) levelUsageShown(r *http.Request, c *levelCall, repos []string) bool {
	if s.Auth == nil {
		return true
	}
	if len(repos) == 0 {
		return false
	}
	for _, repo := range repos {
		if !s.usageShown(r, repo) {
			return false
		}
	}
	return s.budgetViewerFor(r, repos[0]).sees(c.ref)
}

// workspaceBudgetsStore lists a workspace's shared budgets (store.DB).
type workspaceBudgetsStore interface {
	WorkspaceBudgetsOf(ctx context.Context, host, ownerID string) ([]store.WorkspaceBudget, error)
}

// sharedBudgetsRow is the anchor of the row shown when the shared budgets
// can't be read; sharedBudgetRowID names each budget's row.
const sharedBudgetsRow = "row-shared-budgets"

func sharedBudgetRowID(id string) string { return "row-shared-" + id }

// sharedBudgetRepos is how many repository names a shared budget's row
// lists before "and N more".
const sharedBudgetRepos = 5

// sharedBudgetUnread is the row shown when the shared budgets can't be read.
const sharedBudgetUnread = "Shared budgets can't be read just now. Try again in a minute."

// sharedBudgetRows are the workspace's shared budgets on its How much tab
// (#805): each a budget for the repositories it names, moved from a
// project when projects became groups. They are shown, not changed, here;
// amounts only when usageShown.
func sharedBudgetRows(ctx context.Context, log *slog.Logger, c *levelCall, usageShown bool) []uiRow {
	db, ok := c.db.(workspaceBudgetsStore)
	if !ok || c.orgHost == "" || c.orgOwnerID == "" {
		return nil
	}
	list, err := db.WorkspaceBudgetsOf(ctx, c.orgHost, c.orgOwnerID)
	if err != nil {
		log.Warn("how much: couldn't read the workspace's shared budgets", "err", err)
		return []uiRow{{ID: sharedBudgetsRow, Title: "Shared budgets", Value: sharedBudgetUnread}}
	}
	rows := make([]uiRow, 0, len(list))
	for _, b := range list {
		row := uiRow{ID: sharedBudgetRowID(b.ID), Title: "Shared budget: " + b.Name}
		row.Value = budgetHiddenText
		if usageShown {
			row.Value = sharedBudgetText(b.Budgets)
		}
		row.Line = sharedBudgetHint(b)
		rows = append(rows, row)
	}
	return rows
}

// sharedBudgetText is a shared budget's amounts in words: "Every 5 hours:
// 700K · Each week, strong tasks: 2M".
func sharedBudgetText(bs settings.Budgets) string {
	parts := make([]string, 0, len(bs))
	for _, b := range bs {
		parts = append(parts, windowEach(b)+tierPart(b.Tier, ", ")+": "+usage.Short(b.Amount))
	}
	return strings.Join(parts, " · ")
}

// sharedBudgetHint says which repositories share a budget: "Shared by
// 2 repositories: acme/app and acme/web. Moved from project Mobile app
// when projects became groups."
func sharedBudgetHint(b store.WorkspaceBudget) string {
	names := b.Repos
	more := 0
	if len(names) > sharedBudgetRepos {
		names, more = names[:sharedBudgetRepos], len(names)-sharedBudgetRepos
	}
	t := "Shared by no repository now."
	switch {
	case more > 0:
		t = fmt.Sprintf("Shared by %d repositories: %s and %d more.", len(b.Repos), strings.Join(names, ", "), more)
	case len(names) == 1:
		t = "Shared by 1 repository: " + names[0] + "."
	case len(names) > 1:
		t = fmt.Sprintf("Shared by %d repositories: %s and %s.", len(names), strings.Join(names[:len(names)-1], ", "), names[len(names)-1])
	}
	if b.MovedFrom == "project" {
		t += " Moved from project " + b.Name + " when projects became groups: a repository added to the project later doesn't join it."
	}
	return t
}

// The monthly merge cap under Plan (#92): this month's merged
// agent pull requests against the organization's cap and, when a plan
// provider is set and the person is an admin, its one action (Upgrade, or
// Manage plan), as the Plan section of Settings draws it (planRow,
// planUIRows). It is read from saved counts and plans (OrgCapState,
// PlanOf): no call to a provider or the code host while the page draws;
// the provider is asked only when the person presses the button.

// howMuchCapRows is the tab's cap row, or nil: no cap set (nothing to
// show), or no way to read it. org is the organization; repo one of its
// repositories ("" when none is known), which the button names; admin says
// the person may change settings here, who alone gets the button (and
// /plans/upgrade asks again when pressed).
func (s *Server) howMuchCapRows(ctx context.Context, org, repo string, admin bool) []uiRow {
	if s.OrgCapState == nil || org == "" {
		return nil
	}
	c := s.OrgCapState(ctx, org, s.Now())
	if !c.Capped() && !c.Unread {
		return nil
	}
	row := planRowView{Org: org, Text: capLine(c)}
	if s.Plans.Provider != nil && s.Plans.Store != nil {
		row = s.planRow(ctx, org, repo, c)
	}
	if !admin {
		row.Link, row.Button, row.Choices = "", "", nil
	}
	if c.Capped() && !c.Unread {
		row.Text = strings.TrimSpace(row.Text)
	}
	rows := planUIRows([]planRowView{row})
	rows[0].Title = "Merged this month"
	return rows
}

// howMuchLink is where a cap sentence points: Plan of repo's workspace, built
// from kept IDs only.
func (s *Server) howMuchLink(ctx context.Context, repo string) string {
	return s.orgPageKept(ctx, repo) + "/settings?open=plan"
}
