package panels

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/match"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/prchecks"
	"github.com/mergepace/mergepace/internal/quiethours"
	"github.com/mergepace/mergepace/internal/repofiles"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/wording"
)

// A setting's value as a panel's form holds it, and back. A form holds text:
// one of a question's choices, a number, or a list with one entry a line. A
// question may be about a part of a setting ("agents.fewest"): then only that
// part changes and the rest of the value stays exactly as it is.

const (
	on  = "on"
	off = "off"
	// Own is the text of a value none of the choices stands for (rules of the
	// repository's own, hours that differ from day to day, a mix).
	Own = "own"
)

// Unset is Put's value for "follow what is above": the level's own value goes.
type Unset struct{}

// parts are the questions about a part of a setting whose key isn't the
// setting's own, by the setting they are a part of.
var parts = map[string]levels.Setting{
	"agents.fewest":            levels.Agents,
	"merge.risky":              levels.Merge,
	"merge.other_person":       levels.Merge,
	"merge.agent_checks":       levels.Merge,
	"merge.needs_no_tests":     levels.Merge,
	"merge.queue":              levels.Merge,
	"usage_budgets.each":       levels.UsageBudgets,
	"usage_budgets.reached":    levels.UsageBudgets,
	"plan_limit.holds_all":     levels.PlanLimit,
	"biggest_task.hold":        levels.BiggestTask,
	"agent_detection.accounts": levels.AgentDetection,
	"repo_files.each":          levels.RepoFiles,
}

// partOf are the settings all of whose "<setting>.…" keys are parts.
var partOf = []levels.Setting{levels.QuietHours, levels.RunUsage, levels.SuggestionsRanges, levels.PRChecklist}

// SettingOf is the setting a question's key is about; ok is false for a key
// that is no setting's (a choice kept with the repository, or a key of the
// settings file).
func SettingOf(key string) (levels.Setting, bool) {
	if s := levels.Setting(key); known(s) {
		return s, true
	}
	if s, ok := parts[key]; ok {
		return s, true
	}
	for _, s := range partOf {
		if strings.HasPrefix(key, string(s)+".") {
			return s, true
		}
	}
	return "", false
}

func known(s levels.Setting) bool { _, ok := levels.Lookup(s); return ok }

// part is the last word of a key ("builder" of "run_usage.builder").
func part(key string) string { return key[strings.LastIndexByte(key, '.')+1:] }

// Default is the value in force of a setting nobody set, for the ones the
// server's settings may leave out; nil when it has none.
func Default(s levels.Setting) any {
	switch s {
	case levels.RunMinutes:
		return settings.DefaultRunMinutes
	case levels.RunReviews:
		return settings.DefaultRunReviews
	case levels.RunTasks:
		return settings.DefaultRunTasks
	case levels.ReviewRounds:
		return settings.DefaultReviewRounds
	case levels.PlanLimit:
		return settings.PlanLimit{Percent: settings.DefaultPlanLimitPercent}
	case levels.UseLeftover, levels.ApprovalCarriesOver, levels.AutoRevert, levels.RerunFailedOnMain, levels.SkillsOnly, levels.StartsPaused:
		return false
	case levels.FreshBase, levels.FoldersFirst:
		return true
	case levels.MaxPerHour:
		return mergerule.DefaultMaxPerHour
	case levels.StopAfterBreak:
		return mergerule.StopUntilGreen
	case levels.ReviewParallel:
		return settings.DefaultReviewParallel
	case levels.MaxOpenTasks:
		return settings.DefaultMaxOpenTasks
	case levels.MaxWaiting:
		return settings.DefaultMaxWaiting
	case levels.MaxOpenPerFolder:
		return settings.DefaultMaxOpenPerFolder
	case levels.PlannerSkipLimit:
		return config.DefaultPlannerSkipLimit
	case levels.BranchName:
		return config.DefaultBranchName
	case levels.Mode:
		return settings.ModeFull
	}
	return nil
}

// Codec reads and writes a value; its fields are what the values depend on
// beside themselves.
type Codec struct {
	// Clock is the person's clock, for the hours.
	Clock quiethours.Clock
	// Answer names the ready-made merge rules p is ("" for none), and Careful
	// is p with the ready-made ones of that name.
	Answer  func(p mergerule.Policy) string
	Careful func(name string, p mergerule.Policy) mergerule.Policy
	// Files are the repository's, as far as they are known.
	Files Files
}

func yes(b bool) string {
	if b {
		return on
	}
	return off
}

// Text is the text of key's value in v, a setting's value in force. A nil v is
// the setting's default, or "" when it has none.
func (c Codec) Text(key string, v any) string {
	s, ok := SettingOf(key)
	if !ok {
		return ""
	}
	if v == nil {
		if v = Default(s); v == nil {
			d, _ := levels.Lookup(s)
			v = reflect.Zero(d.Type()).Interface()
		}
	}
	switch v := v.(type) {
	case string:
		return v
	case bool:
		return yes(v)
	case int:
		return strconv.Itoa(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case []string:
		// Mergepace's own risky files aren't typed: the panel names them.
		return strings.Join(slices.DeleteFunc(slices.Clone(v), func(g string) bool { return g == mergerule.RiskyMarker }), "\n")
	case levels.AgentRange:
		if key == "agents.fewest" {
			return strconv.Itoa(v.Fewest)
		}
		return strconv.Itoa(v.Most)
	case levels.Detection:
		if key == "agent_detection.accounts" {
			return strings.Join(v.Authors, "\n")
		}
		return strings.Join(v.BranchPrefixes, "\n")
	case []reviewkinds.Kind:
		return kindLines(v)
	case []config.TrustedStatus:
		out := make([]string, len(v))
		for i, t := range v {
			out[i] = t.Name + ": " + t.By
		}
		return strings.Join(out, "\n")
	case map[string]string:
		if key == string(levels.RepoFiles) {
			return sameForAll(v)
		}
		return mapLines(v)
	case mergerule.Policy:
		return c.ruleText(key, v)
	case prchecks.Settings:
		return checklistText(key, v)
	case settings.Budgets:
		return budgetText(key, v)
	case settings.PlanLimit:
		if key == "plan_limit.holds_all" {
			return yes(v.HoldsAll)
		}
		return strconv.Itoa(v.Percent)
	case settings.BiggestTask:
		if key == "biggest_task.hold" {
			return yes(v.HoldBig)
		}
		return tokensText(v.Amount)
	case settings.RunUsage:
		switch n := v[part(key)]; n {
		case settings.RunUsageOff:
			return off
		default:
			return tokensText(n)
		}
	case config.TrialRanges:
		if r := rangeOf(&v, part(key)); r != nil && r.Set() {
			return fmt.Sprintf("%d to %d", r.Fewest, r.Most)
		}
		return ""
	case settings.QuietHours:
		return c.hoursText(key, v)
	}
	return ""
}

// Put is v with key's part set to what text says, or a problem in words when
// the text is no value. The range a setting allows is checked where it is
// saved (levels.Level.Validate), in that setting's own words.
func (c Codec) Put(key, text string, v any) (any, string) {
	s, ok := SettingOf(key)
	if !ok {
		return nil, pickOne
	}
	d, _ := levels.Lookup(s)
	if v == nil {
		if v = Default(s); v == nil {
			v = reflect.Zero(d.Type()).Interface()
		}
	}
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	switch v := v.(type) {
	case []reviewkinds.Kind:
		return nil, "Kinds of work can't be changed here yet." // kindLines leaves out their texts
	case string:
		return text, ""
	case bool:
		if text != on && text != off {
			return nil, pickOne
		}
		return text == on, ""
	case int:
		return wholeNumber(text)
	case float64:
		n, err := strconv.ParseFloat(strings.ReplaceAll(text, ",", "."), 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			return nil, "Type a number."
		}
		return n, ""
	case []string:
		if s == levels.RiskyFiles {
			return c.putRisky(Entries(text), v)
		}
		if list := Entries(text); len(list) > 0 {
			if s == levels.Reviewers {
				for _, a := range list {
					if strings.IndexFunc(a, unicode.IsSpace) >= 0 {
						return nil, fmt.Sprintf("%q isn't an account: it has a space. Type one account a line, such as my-agent[bot].", wording.AtWord(a, 40))
					}
				}
			}
			return list, ""
		}
		return []string{}, ""
	case levels.AgentRange:
		return putAgents(key, text, v)
	case levels.Detection:
		return putDetection(key, text, v)
	case []config.TrustedStatus:
		return putStatuses(text, v)
	case map[string]string:
		return putMap(key, text)
	case mergerule.Policy:
		return c.putRule(key, text, v)
	case prchecks.Settings:
		return putChecklist(key, text, v)
	case settings.Budgets:
		return putBudget(key, text, v)
	case settings.PlanLimit:
		return putPlanLimit(key, text, v)
	case settings.BiggestTask:
		return putBiggestTask(key, text, v)
	case settings.RunUsage:
		return putRunUsage(key, text, v)
	case config.TrialRanges:
		return putTrialRanges(key, text, v)
	}
	return nil, pickOne
}

// putRisky is typed as the risky files over saved, those in force. They add
// to the list Mergepace comes with (mergerule.RiskyMarker), except where a
// saved list took its place: that stays the team's choice. None typed is that
// list alone, never no risky file.
func (c Codec) putRisky(typed, saved []string) (any, string) {
	list := match.FolderPatterns(typed)
	if len(list) == 0 {
		return Unset{}, ""
	}
	if why := c.Files.Problem(list, saved); why != "" {
		return nil, why
	}
	if (len(saved) == 0 || slices.Contains(saved, mergerule.RiskyMarker)) && !slices.Contains(list, mergerule.RiskyMarker) {
		list = slices.Insert(list, 0, mergerule.RiskyMarker)
	}
	return list, ""
}

// putAgents sets the fewest or the most agents at once.
func putAgents(key, text string, v levels.AgentRange) (any, string) {
	n, problem := wholeNumber(text)
	if problem != "" {
		return nil, problem
	}
	if key == "agents.fewest" {
		v.Fewest = n.(int)
	} else {
		v.Most = n.(int)
	}
	if v.Most < v.Fewest {
		return nil, fmt.Sprintf("The most agents (%d) can't be below the fewest (%d). Change the other one first.", v.Most, v.Fewest)
	}
	return v, ""
}

// putDetection sets the accounts or the branches of agents.
func putDetection(key, text string, v levels.Detection) (any, string) {
	if key == "agent_detection.accounts" {
		v.Authors = Entries(text)
	} else {
		v.BranchPrefixes = Entries(text)
	}
	return v, ""
}

// putStatuses reads trusted statuses, one a line; v are those saved.
func putStatuses(text string, v []config.TrustedStatus) (any, string) {
	out := []config.TrustedStatus{}
	for _, line := range Entries(text) {
		i := strings.LastIndex(line, ":")
		if i < 1 || strings.TrimSpace(line[i+1:]) == "" {
			return nil, "Write each status as its name, a colon and the account that posts it, like ci/build: build-bot."
		}
		t := config.TrustedStatus{Name: strings.TrimSpace(line[:i]), By: strings.TrimPrefix(strings.TrimSpace(line[i+1:]), "@")}
		// One listed already keeps the account's ID. A new one has none
		// yet: whoever saves it finds the ID first, so a renamed account
		// somebody else takes never counts.
		if j := slices.IndexFunc(v, func(x config.TrustedStatus) bool { return x.Name == t.Name && strings.EqualFold(x.By, t.By) }); j >= 0 {
			t = v[j]
		}
		out = append(out, t)
	}
	return out, ""
}

// putMap reads a name and its value a line, or one word for every kind of repository file.
func putMap(key, text string) (any, string) {
	if key == string(levels.RepoFiles) {
		if !config.KnownRepoFile(text) {
			return nil, pickOne
		}
		out := map[string]string{}
		for _, k := range repofiles.Default().Kinds() {
			out[k.Name] = text
		}
		return out, ""
	}
	out := map[string]string{}
	for _, line := range Entries(text) {
		k, x, ok := strings.Cut(line, ":")
		if k, x = strings.TrimSpace(k), strings.TrimSpace(x); !ok || k == "" || x == "" {
			return nil, "Write each line as a name, a colon and its value."
		}
		out[k] = x
	}
	return out, ""
}

// putPlanLimit sets a part of the plan limit.
func putPlanLimit(key, text string, v settings.PlanLimit) (any, string) {
	if key == "plan_limit.holds_all" {
		v.HoldsAll = text == on
		return v, ""
	}
	n, problem := wholeNumber(text)
	if problem != "" {
		return nil, problem
	}
	v.Percent = n.(int)
	return v, ""
}

// putBiggestTask sets the most tokens for one task, or whether a bigger one is held.
func putBiggestTask(key, text string, v settings.BiggestTask) (any, string) {
	if key == "biggest_task.hold" {
		if text != on && text != off {
			return nil, pickOne
		}
		if v.Amount == 0 {
			return nil, "Say the most tokens for one task first."
		}
		v.HoldBig = text == on
		return v, ""
	}
	if text == "" {
		return Unset{}, ""
	}
	n, ok := Amount(text)
	if !ok {
		return nil, typeTokens
	}
	v.Amount = n
	return v, ""
}

// putRunUsage sets the most tokens one role may use in a run.
func putRunUsage(key, text string, v settings.RunUsage) (any, string) {
	out := settings.RunUsage{}
	for role, n := range v {
		out[role] = n
	}
	switch role := part(key); text {
	case "":
		delete(out, role)
	case off:
		out[role] = settings.RunUsageOff
	default:
		n, ok := Amount(text)
		if !ok {
			return nil, typeTokens
		}
		out[role] = n
	}
	if len(out) == 0 {
		return Unset{}, ""
	}
	return out, ""
}

// putTrialRanges sets how far one number may move.
func putTrialRanges(key, text string, v config.TrialRanges) (any, string) {
	r := rangeOf(&v, part(key))
	if r == nil {
		return nil, pickOne
	}
	*r = config.TrialRange{}
	if text != "" {
		if n, err := fmt.Sscanf(text, "%d to %d", &r.Fewest, &r.Most); n != 2 || err != nil {
			return nil, "Write how far it may move as two numbers, like 1 to 4."
		}
	}
	return v, ""
}

const (
	pickOne    = "Pick one of the choices."
	typeTokens = "Type a number of tokens, like 2M or 500k."
)

func wholeNumber(text string) (any, string) {
	n, err := strconv.Atoi(strings.NewReplacer(",", "", " ", "").Replace(text))
	if err != nil {
		return nil, "Type a whole number."
	}
	return n, ""
}

// Entries are the lines of a list, trimmed, without empty ones or a second
// copy of the same.
func Entries(text string) []string {
	var out []string
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line != "" && !slices.Contains(out, line) {
			out = append(out, line)
		}
	}
	return out
}

func mapLines(m map[string]string) string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+": "+v)
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

// sameForAll is what every kind of repository file is set to, or Own when
// they differ. A kind left out is recommended.
func sameForAll(m map[string]string) string {
	all := ""
	for _, k := range repofiles.Default().Kinds() {
		v := m[k.Name]
		if v == "" {
			v = config.RepoFileRecommended
		}
		if all == "" {
			all = v
		}
		if v != all {
			return Own
		}
	}
	return all
}

func rangeOf(r *config.TrialRanges, number string) *config.TrialRange {
	switch number {
	case config.TrialReviewParallel:
		return &r.ReviewParallel
	case config.TrialAgents:
		return &r.Agents
	case config.TrialMaxOpenPerFolder:
		return &r.MaxOpenPerFolder
	}
	return nil
}

func tokensText(n int64) string {
	if n <= 0 {
		return ""
	}
	// Exact, so a value read back is the value saved.
	for _, u := range []struct {
		of   int64
		name string
	}{{1_000_000_000, "B"}, {1_000_000, "M"}, {1_000, "k"}} {
		if n >= u.of && n*10%u.of == 0 {
			return strconv.FormatFloat(float64(n)/float64(u.of), 'f', -1, 64) + u.name
		}
	}
	return wording.Thousands(int(n))
}

// Amount reads "2M", "1.5m", "500k", "2,000,000" or "2M tokens".
func Amount(raw string) (int64, bool) {
	t := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), "tokens")
	t = strings.NewReplacer(",", "", " ", "", "_", "").Replace(t)
	mult := 1.0
	for suffix, m := range map[string]float64{"k": 1e3, "m": 1e6, "b": 1e9} {
		if strings.HasSuffix(t, suffix) {
			mult, t = m, strings.TrimSuffix(t, suffix)
			break
		}
	}
	f, err := strconv.ParseFloat(t, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 || f*mult > settings.MaxBudgetAmount {
		return 0, false
	}
	return int64(math.Round(f * mult)), true
}

// ruleText is a part of the merge rules. A rule set that isn't one of the
// ready-made ones, or whose risky files aren't one line, is Own.
func (c Codec) ruleText(key string, p mergerule.Policy) string {
	switch key {
	case "merge.other_person":
		return yes(p.Review.OtherPerson)
	case "merge.agent_checks":
		return yes(p.AgentChecks)
	case "merge.needs_no_tests":
		return strings.Join(p.NeedsNoTests, "\n")
	case "merge.queue":
		return p.Queue
	case "merge.risky":
		then, ok := Risky(p)
		if !ok {
			return Own
		}
		return outcomeText(then)
	}
	if c.Answer != nil {
		if name := c.Answer(plainRisky(p)); name != "" {
			return name
		}
	}
	return Own
}

// kindLines say kinds of work to read, one a line: not enough to save one.
func kindLines(kinds []reviewkinds.Kind) string {
	if len(kinds) == 0 {
		return "None"
	}
	out := make([]string, len(kinds))
	for i, k := range kinds {
		reads, told := "advice only", "builders not told"
		switch {
		case k.NoReview:
			reads = "no reviewer"
		case k.Needed():
			reads = "needed"
		}
		if k.Builders != nil && k.Builders.On {
			told = "builders told"
		}
		out[i] = k.Name + ": " + wording.Count(len(k.Files), "file pattern", "file patterns") + ", " + reads + ", " + told
	}
	return strings.Join(out, "\n")
}

// Risky is what a change to risky files needs under p: the two lines the
// questions on the rules write for them, the files and an open security
// alert. ok is false when p has no such lines.
func Risky(p mergerule.Policy) (then mergerule.Outcome, ok bool) {
	if len(p.Rules) < 3 || outcomeText(p.Rules[1].Then) != outcomeText(p.Rules[2].Then) {
		return mergerule.Outcome{}, false
	}
	if _, _, ok := mergerule.ReadBack(WithRisky(p, mergerule.Outcome{Kind: mergerule.ReviewerAgent})); !ok {
		return mergerule.Outcome{}, false
	}
	return p.Rules[1].Then, true
}

// WithRisky is p with those two lines asking for then.
func WithRisky(p mergerule.Policy, then mergerule.Outcome) mergerule.Policy {
	p.Rules = slices.Clone(p.Rules)
	p.Rules[1].Then, p.Rules[2].Then = then, then
	return p
}

// plainRisky is p with a count of its own for risky files left out, so rules
// that differ from a ready-made set only there still go by its name.
func plainRisky(p mergerule.Policy) mergerule.Policy {
	if then, ok := Risky(p); ok && (then.ReviewersNeeded() > 1 || then.People > 1) {
		return WithRisky(p, mergerule.Outcome{Kind: mergerule.ReviewerAgent})
	}
	return p
}

func outcomeText(o mergerule.Outcome) string {
	switch o.Kind {
	case mergerule.People:
		return "people:" + strconv.Itoa(max(o.People, 1))
	case mergerule.ReviewerAgent:
		return "reviewer:" + strconv.Itoa(o.ReviewersNeeded())
	}
	return Own
}

func (c Codec) putRule(key, text string, p mergerule.Policy) (any, string) {
	switch key {
	case "merge.other_person":
		p.Review.OtherPerson = text == on
	case "merge.agent_checks":
		p.AgentChecks = text == on
	case "merge.needs_no_tests":
		p.NeedsNoTests = match.FolderPatterns(Entries(text))
	case "merge.risky":
		kind, count, _ := strings.Cut(text, ":")
		n, err := strconv.Atoi(count)
		var then mergerule.Outcome
		switch {
		case err != nil:
			return nil, pickOne
		case kind == "people":
			then = mergerule.Outcome{Kind: mergerule.People, People: n}
		case kind == "reviewer":
			then = mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: n}
		default:
			return nil, pickOne
		}
		if _, ok := Risky(p); !ok {
			return nil, "This repository has rules of its own. Change this line in Folders with their own rule."
		}
		p = WithRisky(p, then)
		p.Preset = ""
		p = p.Normalize()
	case string(levels.Merge):
		if c.Careful == nil || text == Own {
			return nil, pickOne
		}
		p = c.Careful(text, p)
	default:
		return nil, pickOne
	}
	return p, ""
}

func checklistText(key string, s prchecks.Settings) string {
	line := func(b *bool) string { return yes(b == nil || *b) }
	switch part(key) {
	case "tests":
		return line(s.Tests)
	case "docs":
		return line(s.Docs)
	case "change_note":
		return line(s.ChangeNote)
	}
	if l := checklistFiles(&s, part(key)); l != nil {
		return strings.Join(*l, "\n")
	}
	return ""
}

func checklistFiles(s *prchecks.Settings, name string) *[]string {
	switch name {
	case "code_files":
		return &s.CodeFiles
	case "test_files":
		return &s.TestFiles
	case "docs_files":
		return &s.DocsFiles
	case "change_note_files":
		return &s.ChangeNoteFiles
	}
	return nil
}

func putChecklist(key, text string, s prchecks.Settings) (any, string) {
	s = s.Clone()
	b := text == on
	switch part(key) {
	case "tests":
		s.Tests = &b
	case "docs":
		s.Docs = &b
	case "change_note":
		s.ChangeNote = &b
	default:
		l := checklistFiles(&s, part(key))
		if l == nil {
			return nil, pickOne
		}
		*l = match.FolderPatterns(Entries(text))
	}
	if err := s.Problem(); err != nil {
		return nil, err.Error()
	}
	return s, ""
}

// SimpleBudget reports whether a budget is one a panel can show: a fixed day
// or week, for all work.
func SimpleBudget(b settings.Budget) bool {
	return b.Window == settings.WindowFixed && b.Tier == "" && (b.Every == settings.EveryDay || b.Every == settings.EveryWeek)
}

func budgetText(key string, bs settings.Budgets) string {
	var b settings.Budget
	if len(bs) > 0 {
		b = bs[0]
	}
	switch key {
	case "usage_budgets.each":
		if b.Every == settings.EveryDay {
			return "day"
		}
		return "week"
	case "usage_budgets.reached":
		if b.Notifies() {
			return settings.ReachedNotify
		}
		return "hold"
	}
	return tokensText(b.Amount)
}

// putBudget changes the first budget, the one a panel shows, and keeps the
// others. An empty amount takes it away.
func putBudget(key, text string, bs settings.Budgets) (any, string) {
	bs = slices.Clone(bs)
	if len(bs) == 0 {
		if key != string(levels.UsageBudgets) {
			return nil, "Say the most tokens first."
		}
		if text == "" {
			return Unset{}, ""
		}
		bs = settings.Budgets{{Window: settings.WindowFixed, Every: settings.EveryWeek, Day: settings.Weekdays[0], At: "00:00"}}
	}
	if !SimpleBudget(bs[0]) {
		return nil, "This budget has parts that don't show here, so it can't be changed here."
	}
	b := &bs[0]
	switch key {
	case "usage_budgets.each":
		b.Every, b.Day = settings.EveryDay, ""
		if text == "week" {
			b.Every, b.Day = settings.EveryWeek, settings.Weekdays[0]
		} else if text != "day" {
			return nil, pickOne
		}
	case "usage_budgets.reached":
		b.Reached = ""
		if text == settings.ReachedNotify {
			b.Reached = settings.ReachedNotify
		} else if text != "hold" {
			return nil, pickOne
		}
	default:
		if text == "" {
			if len(bs) == 1 {
				return Unset{}, ""
			}
			return bs[1:], ""
		}
		n, ok := Amount(text)
		if !ok {
			return nil, typeTokens
		}
		b.Amount = n
	}
	return bs, ""
}

// The ready-made hours agents may start in, and the ones the form starts from
// while none are set.
var (
	workDays  = quiethours.Pick{Start: 0, End: 0, Days: settings.Weekdays[:5]}
	atNight   = quiethours.Pick{Start: 18, End: 8, Days: settings.Weekdays}
	workHours = quiethours.Pick{Start: 8, End: 18, Days: settings.Weekdays[:5]}
)

// The parts of the hours, beside the question which hours they are.
const (
	hoursStart = "quiet_hours.start"
	hoursEnd   = "quiet_hours.end"
	hoursDays  = "quiet_hours.days"
	hoursZone  = "quiet_hours.zone"
	// hoursKept goes before hours in words that no one pick gives (they differ
	// from day to day): they are shown as a choice of their own, and stay as
	// they are while another isn't picked.
	hoursKept = "kept:"
)

func (c Codec) hoursText(key string, q settings.QuietHours) string {
	if key == hoursZone {
		// The zone the hours are kept on, else the reader's own.
		if zones := q.Zones(); len(zones) == 1 && zones[0] != "" {
			return zones[0]
		}
		return c.Clock.Zone.String()
	}
	// Hours kept on a zone are read on that zone's clock, as they were picked.
	if zones := q.Zones(); len(zones) == 1 && zones[0] != "" {
		if zone, ok := quiethours.ZoneNamed(zones[0]); ok {
			c.Clock.Zone = zone
		}
	}
	q = c.Clock.Flat(q)
	p, picked := c.Clock.PickedOnly(q)
	if !picked {
		p = workHours
	}
	switch key {
	case hoursStart:
		return hourText(p.Start)
	case hoursEnd:
		return hourText(p.End)
	case hoursDays:
		return strings.Join(p.Days, " ")
	}
	if quiethours.Same(q, nil) {
		return "any"
	}
	for name, ready := range map[string]quiethours.Pick{"workdays": workDays, "night": atNight} {
		if h, problem := c.Clock.Only(ready); problem == "" && quiethours.Same(q, h) {
			return name
		}
	}
	if !picked {
		return hoursKept + c.Clock.Words(q)
	}
	return Own
}

func hourText(h int) string { return fmt.Sprintf("%02d:00", h) }

// putHours is the hours a form says, all its parts together: one question
// names a ready-made answer or the hours set beside it. was gives the same
// parts as they are in force. ok is false when the form changes none of them.
func (c Codec) putHours(get, was func(string) string) (v any, wrongs []Wrong, ok bool) {
	which, moved := get(string(levels.QuietHours)), false
	for _, part := range []string{hoursStart, hoursEnd, hoursDays} {
		moved = moved || !sameText(get(part), was(part))
	}
	if which == was(string(levels.QuietHours)) && which != Own {
		switch {
		case moved: // hours were set beside a ready-made answer nobody changed
			which = Own
		case which == "any" || strings.HasPrefix(which, hoursKept):
			return nil, nil, false // only the zone: these don't depend on it
		}
	}
	if zone, known := quiethours.ZoneNamed(get(hoursZone)); known {
		c.Clock.Zone = zone
	} else {
		wrongs = append(wrongs, Wrong{hoursZone, "Pick a time zone from the list."})
	}
	var pick quiethours.Pick
	switch which {
	case "any":
		return settings.QuietHours{}, nil, true
	case "workdays":
		pick = workDays
	case "night":
		pick = atNight
	case Own:
		var ok bool
		if pick.Start, ok = hourOf(get(hoursStart)); !ok {
			wrongs = append(wrongs, Wrong{hoursStart, "Pick a whole hour, like 08:00."})
		}
		if pick.End, ok = hourOf(get(hoursEnd)); !ok {
			wrongs = append(wrongs, Wrong{hoursEnd, "Pick a whole hour, like 18:00."})
		}
		if pick.Days, ok = daysOf(get(hoursDays)); !ok {
			wrongs = append(wrongs, Wrong{hoursDays, "Pick at least one day."})
		}
	default:
		wrongs = append(wrongs, Wrong{string(levels.QuietHours), pickOne})
	}
	if len(wrongs) > 0 {
		return nil, wrongs, true
	}
	q, problem := c.Clock.Kept(pick, true)
	if problem != "" {
		return nil, []Wrong{{hoursDays, strings.ToUpper(problem[:1]) + problem[1:]}}, true
	}
	return q, nil, true
}

func hourOf(text string) (int, bool) {
	h, rest, _ := strings.Cut(strings.TrimSpace(text), ":")
	n, err := strconv.Atoi(h)
	return n, err == nil && n >= 0 && n <= 23 && (rest == "" || strings.Trim(rest, "0") == "")
}

// daysOf reads days by their first three letters.
func daysOf(text string) ([]string, bool) {
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return r == ' ' || r == ',' || r == '\n' }) {
		if len(w) < 3 || !slices.Contains(settings.Weekdays, w[:3]) {
			return nil, false
		}
		out = append(out, w[:3])
	}
	return out, len(out) > 0
}

// same reports whether two values are the same value as saved.
func same(a, b any) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(x) == string(y)
}
