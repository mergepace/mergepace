package web

// The How much tab of an organization's and a project's page (#3555;
// docs/design/ui/README.md, "Layout (amendment, 2026-11-20)" › After launch
// › Organization and project pages, and › Launch › Agents › How much agents
// may do; mockup docs/design/ui/mockups/after-launch/OrgLevel.dc.html): the
// limits of a repository's How much card that are level settings today, set
// once for every repository here. They are Agents at once (with the sizes
// Low, Normal and High, and Custom: Fewest and Most), the usage budget, and
// Agent starts a day and Reviewers at once (#3674; the repository's Agents
// page rows, same words), and More limits (merges an hour, longest run,
// review rounds, quiet hours and how long a task is held). Agent starts a day
// is a limit each repository gets, not one pool shared by all of them.
//
// Every row is a row of the Rules tab (levelpages.go levelRow): the same
// marker (Set here, From this server, Locked by …) and "Below this level"
// (anything, only stricter, locked), the same Change with the lock question
// and "Use this server's value", the same save path (orgSetValue, then
// orgCommit: the admin asked fresh, locks from above, the version read,
// "Looser:" first, "Saved: X → Y" with Undo) and Recent changes here. The
// numbers use the repository card's stepper and words (limitDefs), the
// budget its small form (budgetSpec, parseBudgetAmount, budgetFrom), so the
// two can't drift.

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// The How much tab's groups.
const (
	howMuchAgents = "agents"
	howMuchBudget = "budget"
	howMuchLimits = "limits"
)

// orgHowMuchSettings are the settings the How much tab changes, in its
// order, with the group each is under.
var orgHowMuchSettings = []struct {
	group   string
	setting levels.Setting
}{
	{howMuchAgents, levels.Agents},
	{howMuchAgents, levels.StartBudget},
	{howMuchAgents, levels.ReviewParallel},
	{howMuchBudget, levels.UsageBudgets},
	{howMuchLimits, levels.MaxPerHour},
	{howMuchLimits, levels.RunMinutes},
	{howMuchLimits, levels.ReviewRounds},
	{howMuchLimits, levels.QuietHours},
	{howMuchLimits, levels.BiggestTask},
	{howMuchLimits, levels.PlanLimit},
	{howMuchLimits, levels.UseLeftover},
	{howMuchLimits, levels.ClaimMinutes},
}

// orgHowMuchSetting reports whether s is one the How much tab changes.
func orgHowMuchSetting(s levels.Setting) bool {
	for _, x := range orgHowMuchSettings {
		if x.setting == s {
			return true
		}
	}
	return false
}

// Words of the tab.
const (
	howMuchCardTitle = "How much agents may do, for every repository here"
	howMuchSizeNote  = "A size here sets Most agents at once only: agent starts a day and reviewers at once are set in their own rows."
	howMuchBudgetOwn = "This budget has settings this page doesn't show (a rolling window or a tier), so it can't be changed here. It can be changed with the settings API."
	howMuchQuietNote = "Shown only: setting the hours here comes later. What repositories below may do can be changed."
	howMuchQuietSave = "Nothing was saved: quiet hours can't be set on this page yet."
)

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

// levelBudgetForm is the usage budget's small form in a row's Change.
type levelBudgetForm struct {
	// Has: the level sets a budget the form shows (Remove is offered).
	Has bool
	// Amount is the amount the box shows; Week and Notify the choices.
	Amount       string
	Week, Notify bool
}

// fillLevelHowMuch fills the How much tab: its groups, with each value's
// marker and, for an admin, its Change, and Recent changes here. orgPlace
// names the organization on a project's page.
func (s *Server) fillLevelHowMuch(r *http.Request, v *levelPage, c *levelCall, repos []string, open, orgPlace string) {
	server, _ := s.serverLevel()
	eff, err := levels.Resolve(chainTo(c), server)
	if err != nil {
		v.State = &levelState{Text: "The settings above " + levelThis(c.ref.Kind) + " can't be used just now, so they can't be shown. Try again in a minute."}
		return
	}
	groups := []levelGroup{
		{ID: howMuchAgents, Title: "Agents at once"},
		{ID: howMuchBudget, Title: "Usage budget"},
		{ID: howMuchLimits, Title: "More limits"},
	}
	usageShown := v.CanEdit || s.levelUsageShown(r, c, repos)
	for _, x := range orgHowMuchSettings {
		if x.setting == levels.UsageBudgets && c.ref.Kind == levels.Project {
			continue // a project holds no budget: its shared one moved to the workspace (#805)
		}
		d, _ := levels.Lookup(x.setting)
		row := s.levelRow(c, eff, d, v.CanEdit, open == string(d.Setting), orgPlace)
		row.Post, row.Page, row.Card = v.Post, v.Page, levelCardID(v.Tab)
		s.howMuchRow(&row, c, eff, d)
		row.saysBelowOnlyWhenDifferent()
		if d.Setting == levels.Agents && !row.Elsewhere {
			if n := s.sizeOverrides(r.Context(), repos); n > 0 {
				row.Hint = plural(n, "repository overrides this.", "repositories override this.") + " " + row.Hint
			}
		}
		if d.Setting == levels.UsageBudgets && !usageShown {
			// "Who sees usage": a budget's amounts are usage.
			row.Value, row.Hint, row.Note, row.Budget, row.Open = budgetHiddenText, "", "", nil, false
		}
		for i := range groups {
			if groups[i].ID != x.group {
				continue
			}
			groups[i].Rows = append(groups[i].Rows, row)
		}
	}
	if c.ref.Kind == levels.Org {
		for i := range groups {
			if groups[i].ID == howMuchBudget {
				groups[i].Rows = append(groups[i].Rows, sharedBudgetRows(r.Context(), s.Log, c, usageShown)...)
			}
		}
	}
	v.Groups = groups
	org, _, _ := strings.Cut(v.Owner, "/")
	repo := ""
	if len(repos) > 0 {
		org, _, _ = strings.Cut(repos[0], "/")
		repo = repos[0]
	}
	v.Cap = s.howMuchCapRows(r.Context(), org, repo, v.CanEdit)
	if usageShown {
		v.Usage = s.levelUsageOf(r, repos)
	}
}

// howMuchRow fills a How much row's value in words and, when its Change is
// open, its editor: the sizes and the Fewest and Most steppers, a number's
// stepper, or the budget's form. Each control posts to the page's save path.
func (s *Server) howMuchRow(row *levelRow, c *levelCall, eff levels.Effective, d levels.Def) {
	res := eff.Get(d.Setting)
	row.Title, row.Hint, _ = howMuchTitle(d.Setting)
	// A marker from the organization links to where the value is set: its
	// How much tab.
	row.Marker.Link = strings.Replace(row.Marker.Link, "/rules#", "/"+workspaceTabPath(orgTabHowMuch)+"#", 1)
	hidden := func(more ...stepperField) []stepperField {
		return append([]stepperField{{"setting", row.Setting}, {"act", orgActSet}, {"v", strconv.FormatInt(row.Version, 10)}}, more...)
	}
	switch d.Setting {
	case levels.Agents:
		a, _ := res.Value.(levels.AgentRange)
		row.Value = agentsText(a)
		size := "Custom"
		for _, p := range settings.UsagePresets {
			if p.MaxAgents == a.Most {
				size = p.Name
			}
		}
		row.Hint = "Size: " + size + ". " + row.Hint
		if !row.Open {
			return
		}
		row.Choices = nil
		for _, p := range settings.UsagePresets {
			row.Choices = append(row.Choices, levelChoice{Value: p.Key, Title: p.Name,
				Text: fmt.Sprintf("Most %d agents at once. %s", p.MaxAgents, p.Hint), On: p.MaxAgents == a.Most})
		}
		row.Note = howMuchSizeNote
		fewest := intStepper("fewest", "Fewest agents at once", a.Fewest, 1, max(a.Most, 1))
		fewest.Post = &stepperPost{URL: row.Post, Down: a.Fewest - 1, Up: a.Fewest + 1, Hidden: hidden(stepperField{"most", strconv.Itoa(a.Most)})}
		most := intStepper("most", "Most agents at once", a.Most, 1, settings.MaxAgents)
		most.Post = &stepperPost{URL: row.Post, Down: a.Most - 1, Up: a.Most + 1, Hidden: hidden(stepperField{"fewest", strconv.Itoa(a.Fewest)})}
		row.Steppers = []stepper{fewest, most}
	case levels.UsageBudgets:
		own := ownBudgets(c)
		row.Value = budgetsText(own)
		row.Value = strings.ToUpper(row.Value[:1]) + row.Value[1:]
		if n := len(eff.Budgets()) - len(own); n > 0 {
			row.Hint = plural(n, "more budget from above applies too.", "more budgets from above apply too.") + " " + row.Hint
		}
		if !row.Open {
			return
		}
		if len(own) > 0 && !simpleBudget(own[0]) {
			row.Note = howMuchBudgetOwn
			return
		}
		f := &levelBudgetForm{Week: true} // a budget each week is what most people set
		if len(own) > 0 {
			spec := specOf(own[0])
			f.Has, f.Amount, f.Week, f.Notify = true, strconv.FormatInt(spec.Amount, 10), spec.Week, spec.Notify
		}
		row.Budget = f
	case levels.QuietHours:
		q, _ := res.Value.(settings.QuietHours)
		row.Value = limitQuietText(q)
		if row.Open {
			row.Note = howMuchQuietNote
		}
	case levels.BiggestTask, levels.PlanLimit, levels.UseLeftover:
		if !formLimitReadable(d.Setting, res.Value) {
			row.Value = "not known just now"
			return
		}
		row.Value = limitFormText(d.Setting, res.Value)
		if !row.Open {
			return
		}
		// The boxes start from what this level sets, else what is in force.
		f := limitFormOf(d.Setting, res.Value, "A plan limit reported in any repository here holds all of "+levelThis(c.ref.Kind)+".")
		f.ID, f.Post = row.ID+"-form", row.Post
		for _, h := range hidden() {
			f.Hidden = append(f.Hidden, uiField{Name: h.Name, Value: h.Value})
		}
		row.Limit = f
	default:
		howMuchNumberRow(row, res, d, hidden)
	}
}

// howMuchNumberRow fills a number's row: its value in words and, when its
// Change is open, a stepper that posts to the page's save path (hidden are
// the fields every press sends). A setting that isn't a number leaves it
// as it is.
func howMuchNumberRow(row *levelRow, res levels.Resolved, d levels.Def, hidden func(more ...stepperField) []stepperField) {
	num, ok := howMuchNumberOf(d.Setting)
	if !ok {
		return
	}
	n, _ := res.Value.(int)
	if n == 0 {
		n = num.def
	}
	row.Value = "not known just now"
	if n > 0 {
		row.Value = num.unit(n)
	}
	if !row.Open || n == 0 {
		return
	}
	st := intStepper("value", row.Title, n, num.min, num.max)
	st.Post = &stepperPost{URL: row.Post, Down: n - 1, Up: n + 1, Hidden: hidden()}
	row.Steppers = []stepper{st}
}

// howMuchForm puts the value a How much editor sends in the field "value",
// as orgSetValue reads it: Fewest and Most as "1-8", the budget's form as
// "2M/week/hold". A post that already has a value ("Use it", a size, Remove)
// is left as it is.
func howMuchForm(r *http.Request, s levels.Setting) {
	pressedSteps(r.PostForm)
	if r.PostForm == nil || r.PostFormValue("act") != orgActSet || r.PostFormValue("value") != "" {
		return
	}
	switch s {
	case levels.Agents:
		f, m := strings.TrimSpace(r.PostFormValue("fewest")), strings.TrimSpace(r.PostFormValue("most"))
		if f != "" || m != "" {
			r.PostForm.Set("value", f+"-"+m)
		}
	case levels.UsageBudgets:
		each, reached := "week", "hold"
		if r.PostFormValue("each") == "day" {
			each = "day"
		}
		if r.PostFormValue("reached") == settings.ReachedNotify {
			reached = "notify"
		}
		r.PostForm.Set("value", strings.TrimSpace(r.PostFormValue("amount"))+"/"+each+"/"+reached)
	case levels.BiggestTask, levels.PlanLimit, levels.UseLeftover:
		// The boxes are saved as one line of the same names (what "Use it"
		// and Undo send back as well); howMuchValueFrom reads it.
		keys := []string{"amount", "hold"}
		switch s {
		case levels.PlanLimit:
			keys = []string{"percent", "all"}
		case levels.UseLeftover:
			keys = []string{"leftover"}
		}
		q := url.Values{}
		for _, k := range keys {
			q.Set(k, strings.TrimSpace(r.PostFormValue(k)))
		}
		r.PostForm.Set("value", q.Encode())
	default:
		if _, ok := howMuchNumberOf(s); ok {
			// A stepper posts its number as "value" already; nothing to do.
			return
		}
	}
}

// howMuchValueFrom reads the value a post sets for How much setting d at
// the call's level, or says what is wrong with it.
func (s *Server) howMuchValueFrom(c *levelCall, d levels.Def, raw string) (any, string) {
	switch d.Setting {
	case levels.Agents:
		cur, _ := s.orgInForce(c, d).(levels.AgentRange)
		if p, ok := settings.UsageByKey(raw); ok {
			// A size sets Most; Fewest comes down with it, never above it.
			return levels.AgentRange{Fewest: max(min(cur.Fewest, p.MaxAgents), 1), Most: p.MaxAgents}, ""
		}
		fs, ms, ok := strings.Cut(raw, "-")
		f, ferr := strconv.Atoi(strings.TrimSpace(fs))
		m, merr := strconv.Atoi(strings.TrimSpace(ms))
		if !ok || ferr != nil || merr != nil || f < 1 || m < 1 || f > settings.MaxAgents || m > settings.MaxAgents {
			return nil, fmt.Sprintf("Nothing was saved: agents at once must be whole numbers from 1 to %d. Type one in that range.", settings.MaxAgents)
		}
		if f > m {
			if m >= cur.Most {
				return nil, "Nothing was saved: Fewest agents at once can't be above Most. Raise Most first."
			}
			f = m // lowering Most brings Fewest down with it
		}
		return levels.AgentRange{Fewest: f, Most: m}, ""
	case levels.UsageBudgets:
		own := ownBudgets(c)
		if len(own) > 0 && !simpleBudget(own[0]) {
			return nil, "Nothing was saved: " + howMuchBudgetOwn
		}
		if raw == "none" {
			if len(own) == 0 {
				return nil, "Nothing was removed: no usage budget is set here."
			}
			return append(settings.Budgets{}, own[1:]...), ""
		}
		parts := strings.Split(raw, "/")
		amount, ok := int64(0), false
		if len(parts) == 3 {
			amount, ok = parseBudgetAmount(parts[0])
		}
		if !ok {
			return nil, fmt.Sprintf("Nothing was saved: type the usage budget as a number of tokens from %s to %s, for example 2M or 500k.",
				usage.Short(settings.MinBudgetAmount), usage.Short(settings.MaxBudgetAmount))
		}
		if (parts[1] != "day" && parts[1] != "week") || (parts[2] != "hold" && parts[2] != "notify") {
			return nil, levelPickText
		}
		spec := budgetSpec{Amount: amount, Week: parts[1] == "week", Notify: parts[2] == "notify"}
		var prev *settings.Budget
		if len(own) > 0 {
			prev = &own[0]
		}
		next := settings.Budgets{budgetFrom(prev, spec)}
		if len(own) > 1 {
			next = append(next, own[1:]...)
		}
		return next, ""
	case levels.QuietHours:
		return nil, howMuchQuietSave
	case levels.BiggestTask, levels.PlanLimit, levels.UseLeftover:
		q, err := url.ParseQuery(raw)
		if err != nil {
			return nil, levelPickText
		}
		return limitFormValue(d.Setting, q.Get)
	}
	num, ok := howMuchNumberOf(d.Setting)
	if !ok {
		return nil, levelPickText
	}
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < num.min || n > num.max {
		title, _, _ := howMuchTitle(d.Setting)
		return nil, fmt.Sprintf("Nothing was saved: %s must be a whole number from %d to %d. Type one in that range.", title, num.min, num.max)
	}
	return n, ""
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
	case levels.Project:
		cur = &ch.Project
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

// sizeOverrides is how many of repos set their own size (Most agents at
// once) instead of following the level above. Nothing is read from the code
// host (keptIDsOnly); a repository whose settings can't be read counts as not
// overriding, so the number is never too high, and at most levelCoverageMax
// are counted.
func (s *Server) sizeOverrides(ctx context.Context, repos []string) int {
	ctx = keptIDsOnly(ctx)
	n := 0
	for _, repo := range repos[:min(len(repos), levelCoverageMax)] {
		lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
		if err == nil && lv != nil && lv.eff.Get(levels.Agents).From.Kind == levels.Repo {
			n++
		}
	}
	return n
}

// howMuchAnswer is the How much tab's answer card: how many repositories
// the limits reach, and how many are set or locked here.
func howMuchAnswer(n int, v *levelPage) string {
	out := howMuchCounts(n, v)
	if len(v.Groups) == 0 {
		return out
	}
	return out + " Below this level: " + belowAnything + ", unless a row says otherwise."
}

// howMuchCounts is howMuchAnswer without its closing "Below this level".
func howMuchCounts(n int, v *levelPage) string {
	reach := plural(n, "repository you can see here gets these limits, unless it sets its own.", "repositories you can see here get these limits, unless they set their own.")
	if len(v.Groups) == 0 {
		return reach
	}
	set, locked := 0, 0
	for _, g := range v.Groups {
		for _, row := range g.Rows {
			if row.Elsewhere {
				continue
			}
			if row.Marker.From == levelSetHere {
				set++
			}
			if row.Marker.Below != belowAnything && row.Marker.BelowNote == "" {
				locked++
			}
		}
	}
	switch {
	case set == 0 && locked == 0:
		return reach + " Nothing is set here yet: every limit comes from this server."
	case locked == 0:
		return reach + " " + plural(set, "limit is set here", "limits are set here") + "; repositories may change any of them."
	}
	return reach + " " + plural(set, "limit is set here", "limits are set here") + ", " + plural(locked, "is", "are") + " locked or only stricter for repositories below."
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
// project when projects became groups. They are shown, not changed, here
// (Elsewhere: no marker, no Change); amounts only when usageShown.
func sharedBudgetRows(ctx context.Context, log *slog.Logger, c *levelCall, usageShown bool) []levelRow {
	db, ok := c.db.(workspaceBudgetsStore)
	if !ok || c.orgHost == "" || c.orgOwnerID == "" {
		return nil
	}
	list, err := db.WorkspaceBudgetsOf(ctx, c.orgHost, c.orgOwnerID)
	if err != nil {
		log.Warn("how much: couldn't read the workspace's shared budgets", "err", err)
		return []levelRow{{ID: sharedBudgetsRow, Title: "Shared budgets", Value: sharedBudgetUnread, Elsewhere: true}}
	}
	rows := make([]levelRow, 0, len(list))
	for _, b := range list {
		row := levelRow{ID: sharedBudgetRowID(b.ID), Title: "Shared budget: " + b.Name, Elsewhere: true, BelowOnPage: true}
		row.Value = budgetHiddenText
		if usageShown {
			row.Value = sharedBudgetText(b.Budgets)
		}
		row.Hint = sharedBudgetHint(b)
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
