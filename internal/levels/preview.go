package levels

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/prchecks"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/wording"
)

// The preview of a move (docs/design/projects/README.md, "Moving a
// repository, and changing projects"): before a repository moves into, out
// of or between projects, before a project is deleted, and in the audit
// entry of a transfer to another owner, people see what changes, in this
// order:
//  1. what moves ("Moving fabrikam/app from project Client X to project Mobile
//     app changes:");
//  2. everything that gets looser ("Looser: …"), or "Nothing gets looser.";
//  3. the other changes, one line each;
//  4. the repository's own values, which don't move ("Kept: …");
//  5. "Nothing changes until you move it." (or delete it; a transfer has
//     no such line: nobody confirms it).
//
// Everything here is pure: the chains before and after come in, the lines
// go out. A chain Resolve refuses gives an error and no preview, so a move
// is never shown as safe when Mergepace can't tell.

// Preview is what a move, a delete or a transfer changes, in the design's
// order and words.
type Preview struct {
	// Lines are the preview's lines, top first.
	Lines []string `json:"lines"`
	// Looser is true when at least one "Looser:" line is among them.
	Looser bool `json:"looser"`
}

// Move is one repository's chain before and after a change. Repo is the
// repository's name as people see it ("fabrikam/app"); after a transfer, its
// new name. FromProject and ToProject name the project it is in before and
// after a move between projects ("" for none): a project holds no settings,
// so they only name the move.
type Move struct {
	Repo   string
	Before Chain
	After  Chain
	// FromProject and ToProject are project names, for MovePreview and
	// MovesPreview.
	FromProject, ToProject string
}

// notInAProject is where a repository without a project is, on screen.
const notInAProject = `"Not in a group"`

// MovePreview is the preview of moving one repository into a project, out of
// one ("removing" it: After has no project) or from one to another.
func MovePreview(m Move, server Level) (Preview, error) {
	ch, err := changes(m, server)
	if err != nil {
		return Preview{}, err
	}
	p := Preview{Lines: []string{fmt.Sprintf("Moving %s from %s to %s changes:", m.Repo, projectName(m.FromProject), projectName(m.ToProject))}}
	p.add(ch)
	p.Lines = append(p.Lines, "Nothing changes until you move it.")
	return p, nil
}

// DeletePreview is the preview of deleting a project: every repository in
// it moves to "Not in a project" (moves, one per repository, in the order
// given), then the lines of each repository.
func DeletePreview(project string, moves []Move, server Level) (Preview, error) {
	var p Preview
	switch len(moves) {
	case 0:
		p.Lines = append(p.Lines, fmt.Sprintf("Deleting group %s moves no repositories: it has none.", project))
	case 1:
		p.Lines = append(p.Lines, fmt.Sprintf("Deleting group %s moves its 1 repository to %s.", project, notInAProject))
	default:
		p.Lines = append(p.Lines, fmt.Sprintf("Deleting group %s moves its %d repositories to %s.", project, len(moves), notInAProject))
	}
	for _, m := range moves {
		ch, err := changes(m, server)
		if err != nil {
			return Preview{}, err
		}
		p.Lines = append(p.Lines, fmt.Sprintf("%s changes:", m.Repo))
		p.add(ch)
	}
	p.Lines = append(p.Lines, "Nothing changes until you delete it.")
	return p, nil
}

// MovesPreview is the preview of putting several repositories into one
// project at once (docs/design/projects/README.md, "Making a project in one
// step"): the project's name, whether it is new (a new project sets
// nothing, and the preview says so), then each repository's lines as in
// MovePreview, grouped by repository, "Looser:" lines first within each.
func MovesPreview(project string, isNew bool, moves []Move, server Level) (Preview, error) {
	var p Preview
	n := wording.Count(len(moves), "repository", "repositories")
	if isNew {
		p.Lines = append(p.Lines, fmt.Sprintf("Making group %s with %s changes:", project, n))
	} else {
		p.Lines = append(p.Lines, fmt.Sprintf("Moving %s into group %s changes:", n, project))
	}
	for _, m := range moves {
		ch, err := changes(m, server)
		if err != nil {
			return Preview{}, err
		}
		p.Lines = append(p.Lines, fmt.Sprintf("%s (now in %s) changes:", m.Repo, projectName(m.FromProject)))
		p.add(ch)
	}
	if isNew {
		p.Lines = append(p.Lines, "Nothing changes until you make it.")
	} else {
		p.Lines = append(p.Lines, "Nothing changes until you move them.")
	}
	return p, nil
}

// LinkPreview is the preview of adding a code account (named account, as
// the screen names it: "GitLab group acme") to workspace org
// (docs/design/workspace, "One person, a big organization"; a repository
// that joins can't inherit a value nobody with a role on it approved):
// each of the code account's repositories (moves, one each: Before its
// chain now, After with org's level, and no project, since it joins none
// by being added) and its lines as in MovePreview, "Looser:" lines first.
// Nothing is added until it is confirmed.
func LinkPreview(account, org string, moves []Move, server Level) (Preview, error) {
	return sourcePreview("Adding", "add", account, org, moves, server)
}

// MoveSourcePreview is LinkPreview for a code account that leaves another
// workspace for org (docs/design/workspace, "Connected source"; #1199): Before
// is each repository's chain in the workspace it is in now.
func MoveSourcePreview(account, org string, moves []Move, server Level) (Preview, error) {
	return sourcePreview("Moving", "move", account, org, moves, server)
}

// ConnectPreview is LinkPreview in the words of Connect, on a workspace's
// settings.
func ConnectPreview(account, org string, moves []Move, server Level) (Preview, error) {
	return sourcePreview("Connecting", "connect", account, org, moves, server)
}

func sourcePreview(doing, do, account, org string, moves []Move, server Level) (Preview, error) {
	var p Preview
	switch len(moves) {
	case 0:
		p.Lines = append(p.Lines, fmt.Sprintf("%s %s to workspace %s changes no repositories: Mergepace serves none of its repositories yet.", doing, account, org))
	default:
		p.Lines = append(p.Lines, fmt.Sprintf("%s %s to workspace %s changes %s:", doing, account, org,
			wording.Count(len(moves), "repository", "repositories")))
	}
	for _, m := range moves {
		ch, err := changes(m, server)
		if err != nil {
			return Preview{}, err
		}
		p.Lines = append(p.Lines, fmt.Sprintf("%s changes:", m.Repo))
		p.add(ch)
	}
	p.Lines = append(p.Lines, "Nothing changes until you "+do+" it.")
	return p, nil
}

// TransferPreview is what a transfer to another owner changed, for its
// audit entry: nobody confirms a transfer, so it has no last line.
func TransferPreview(m Move, server Level) (Preview, error) {
	ch, err := changes(m, server)
	if err != nil {
		return Preview{}, err
	}
	p := Preview{Lines: []string{fmt.Sprintf("Transferring %s from %s to %s changes:", m.Repo, ownerName(m.Before), ownerName(m.After))}}
	p.add(ch)
	return p, nil
}

func (p *Preview) add(ch change) {
	if len(ch.looser) == 0 {
		p.Lines = append(p.Lines, "Nothing gets looser.")
	} else {
		p.Looser = true
		p.Lines = append(p.Lines, ch.looser...)
	}
	p.Lines = append(p.Lines, ch.other...)
	p.Lines = append(p.Lines, ch.kept...)
}

func projectName(name string) string {
	if name == "" {
		return notInAProject
	}
	return "group " + name
}

func ownerName(c Chain) string {
	if c.Org == nil {
		return "an owner Mergepace doesn't know"
	}
	return c.Org.Ref.Name
}

// change is one repository's lines: looser first, then the others, then
// the values it keeps.
type change struct {
	looser, other, kept []string
}

// looserLine adds a "Looser:" line once.
func (c *change) looserLine(s string) {
	if !slices.Contains(c.looser, s) {
		c.looser = append(c.looser, s)
	}
}

func changes(m Move, server Level) (change, error) {
	before, err := Resolve(m.Before, server)
	if err != nil {
		return change{}, err
	}
	after, err := Resolve(m.After, server)
	if err != nil {
		return change{}, err
	}
	var c change
	// Patterns and entries the list settings' own lines already name, so
	// the merge rules don't name them again.
	said := listsSaid{}
	for _, d := range defs {
		if d.Setting == Merge {
			continue // after the lists, which it leans on
		}
		b, a := before.Get(d.Setting), after.Get(d.Setting)
		var one change
		settingLines(&one, d, b, a, &said)
		if d.Setting == SuggestionsApply {
			tryLines(&one, b, a, after.Get(SuggestionsRanges))
		}
		for _, l := range one.looser {
			c.looserLine(l)
		}
		// A new lock over the repository's own value says why the value
		// changes: only a "Looser:" line is added to it.
		if !lockLine(&c, d, b, a) {
			c.other = append(c.other, one.other...)
		}
		keptLine(&c, d, m.After, a)
	}
	// The merge rules come first: they decide who merges.
	var mc change
	mergeLines(&mc, before, after, reviewersFrom(m.After, server), said)
	keptLine(&mc, mustDef(Merge), m.After, after.Get(Merge))
	for _, l := range c.looser {
		mc.looserLine(l)
	}
	mc.other = append(mc.other, c.other...)
	mc.kept = append(mc.kept, c.kept...)
	return mc, nil
}

func mustDef(s Setting) Def {
	d, _ := Lookup(s)
	return d
}

// noun is a setting's name inside a sentence.
func noun(s Setting) string {
	switch s {
	case Label:
		return "task label"
	case Agents:
		return "agents at the same time"
	case ReviewParallel:
		return "reviewers at once"
	case MaxOpenTasks:
		return "open tasks"
	case MaxWaiting:
		return "waiting workers"
	case MaxOpenPerFolder:
		return "open pull requests per folder"
	case StartBudget:
		return "agent starts a day"
	case StartsPaused:
		return "starting agents paused"
	case AimHours:
		return "aim to merge within"
	case ClaimMinutes:
		return "task time"
	case Instructions:
		return "what agents are told with each task"
	case BranchName:
		return "branch name"
	case BranchTypes:
		return "branch types"
	case RepoFiles:
		return "repository files"
	case Merge:
		return "merge rules"
	case RiskyFiles:
		return "risky files"
	case RiskyFoundOff:
		return "found files not treated as risky"
	case OneAtATime:
		return "one pull request at a time"
	case FoldersFirst:
		return "folders with nothing open first"
	case SkillsOnly:
		return "only these skills"
	case RerunFailedOnMain:
		return "run main's failed jobs again once"
	case SuggestionsApply:
		return "apply suggestions"
	case SuggestionsRanges:
		return "how far each number may move"
	case Reviewers:
		return "trusted reviewer accounts"
	case AgentDetection:
		return "agent accounts and branch prefixes"
	case Mode:
		return "mode"
	case MaxPerHour:
		return "merges per hour"
	case StopAfterBreak:
		return "stop after a bad merge"
	case FreshBase:
		return "wait for a fresh base before merging"
	case ApprovalCarriesOver:
		return "an approval counts after main is merged in"
	case AutoRevert:
		return "undo a merge that breaks main by itself"
	case Train:
		return "merge train"
	case TrainSize:
		return "most pull requests in a train"
	case TrainsAtOnce:
		return "trains at once"
	case TrustedStatuses:
		return "trusted CI statuses"
	case Planner:
		return "planner agent"
	case PlannerSkipLimit:
		return "planner skip limit"
	case PRChecklist:
		return "pull request checklist"
	case Improver:
		return "improver agent"
	case QA:
		return "QA tester"
	case QAURL:
		return "QA tester's app address"
	case Security:
		return "security check after merging"
	case Triage:
		return "triage agent"
	case Ideas:
		return "improvement ideas"
	case UsageBudgets:
		return "usage budgets"
	case RunMinutes:
		return "most minutes per run"
	case RunUsage:
		return "most usage per run"
	case RunReviews:
		return "most reviews per run"
	case RunTasks:
		return "most tasks per run"
	case ReviewRounds:
		return "most review rounds"
	case QuietHours:
		return "quiet hours"
	case BiggestTask:
		return "biggest task"
	case PlanLimit:
		return "plan limit"
	case UseLeftover:
		return "use what's left before the reset"
	case RecoveryMode:
		return "when work gets stuck"
	case RecoveryHelper:
		return "who works out stuck work"
	case RecoveryAfter:
		return "recover after"
	case RecoveryActions:
		return "most recovery actions a day"
	case RecoveryChecks:
		return "most recovery checks a month"
	case AppErrorsAct:
		return "errors from your app"
	case AppErrorsHelperSees:
		return "what the helper may see of an error"
	case AppErrorsTasksIn:
		return "where error tasks go"
	case PlannerTasks:
		return "who writes the planner's tasks"
	case MustReadNotReceived:
		return "when a must-read wasn't received"
	case Kinds:
		return "kinds of work"
	case AboutCode:
		return "what agents know about your code"
	case SaveWork:
		return "save work as it goes"
	}
	return strings.ToLower(string(s))
}

// from is where a value comes from, after "from".
func from(r Ref) string {
	switch r.Kind {
	case Server:
		return "this server's settings"
	case Org:
		return workspaceNamed(r.Name)
	case Group:
		return "group " + r.Name
	case Repo:
		return "this repository"
	}
	return r.Name
}

// side is one side of a change: "1 to 2 (from project Client X)", or
// "not set".
func side(s Setting, r Resolved) string {
	if !r.Set {
		return "not set"
	}
	return valueText(s, r.Value) + " (from " + from(r.From) + ")"
}

// valueText is a value in words; empty for values that don't fit on a line
// (merge rules, instructions), which are then named by where they come
// from only.
func valueText(s Setting, v any) string {
	switch x := v.(type) {
	case string:
		switch s {
		case Label:
			return fmt.Sprintf("%q", x)
		case Mode:
			switch settings.CleanMode(x) {
			case settings.ModeWatch:
				return `"Watch only"`
			case settings.ModeHandOut:
				return `"Hand out work"`
			}
			return `"Full"`
		case StopAfterBreak:
			return fmt.Sprintf("%q", mergerule.StopTitle(x))
		case Planner, Improver, Ideas, QA, Security, Triage, Train, TrainsAtOnce, AppErrorsAct, AppErrorsHelperSees, AppErrorsTasksIn, AboutCode, SaveWork:
			return fmt.Sprintf("%q", strings.ReplaceAll(x, "_", " "))
		case SuggestionsApply:
			return fmt.Sprintf("%q", suggestionsTitle(x))
		case PlannerTasks:
			return fmt.Sprintf("%q", PlannerTasksTitle(x))
		case MustReadNotReceived:
			return fmt.Sprintf("%q", config.MustReadNotReceivedTitle(x))
		}
	case config.TrialRanges:
		return rangesText(x)
	case AgentRange:
		if x.Fewest == x.Most {
			return fmt.Sprint(x.Most)
		}
		return fmt.Sprintf("%d to %d", x.Fewest, x.Most)
	case float64:
		if x == 1 {
			return "1 hour"
		}
		return fmt.Sprintf("%g hours", x)
	case int:
		switch s {
		case ClaimMinutes:
			return fmt.Sprintf("%d minutes", x)
		case MaxPerHour:
			return fmt.Sprintf("%d an hour", x)
		case RunMinutes:
			return fmt.Sprintf("%d minutes", x)
		case RunReviews:
			return wording.Count(x, "review", "reviews")
		case RunTasks:
			return wording.Count(x, "task", "tasks")
		case ReviewRounds:
			return wording.Count(x, "round", "rounds")
		case ReviewParallel:
			return wording.Count(x, "reviewer", "reviewers")
		case MaxOpenTasks:
			return wording.Count(x, "open task", "open tasks")
		case PlannerSkipLimit:
			if x == 0 {
				return "off"
			}
			return wording.Count(x, "skip", "skips")
		case MaxWaiting:
			return wording.Count(x, "waiting worker", "waiting workers")
		case MaxOpenPerFolder:
			return wording.Count(x, "open pull request per folder", "open pull requests per folder")
		case StartBudget:
			return wording.Count(x, "agent start", "agent starts")
		case TrainSize:
			return wording.Count(x, "pull request", "pull requests")
		}
	case bool:
		if s == UseLeftover {
			if x {
				return "on"
			}
			return "off"
		}
		if s == StartsPaused {
			if x {
				return "paused"
			}
			return "not paused"
		}
		if s == FreshBase || s == FoldersFirst || s == SkillsOnly || s == ApprovalCarriesOver || s == AutoRevert || s == RerunFailedOnMain {
			if x {
				return "on"
			}
			return "off"
		}
	case []LevelBudget:
		return wording.Count(len(x), "budget", "budgets")
	case settings.RunUsage:
		parts := make([]string, 0, len(x))
		for _, role := range slices.Sorted(maps.Keys(x)) {
			if x[role] == settings.RunUsageOff {
				parts = append(parts, role+" off")
			} else {
				parts = append(parts, fmt.Sprintf("%s %s", role, wording.Thousands(int(x[role]))))
			}
		}
		if len(parts) == 0 {
			return "the default"
		}
		return strings.Join(parts, ", ")
	case settings.QuietHours:
		n := 0
		for _, hs := range x {
			n += len(hs)
		}
		return wording.Count(n, "quiet hour", "quiet hours")
	case settings.BiggestTask:
		if x.HoldBig {
			return wording.Thousands(int(x.Amount)) + ", big tasks held"
		}
		return wording.Thousands(int(x.Amount))
	case settings.PlanLimit:
		if x.HoldsAll {
			return fmt.Sprintf("%d%%, holds all repositories", x.Percent)
		}
		return fmt.Sprintf("%d%%", x.Percent)
	case []config.TrustedStatus:
		if len(x) == 0 {
			return "none"
		}
		return codeList(statusPairs(x))
	case prchecks.Settings:
		return checklistText(x)
	case []string:
		if len(x) == 0 {
			return "none"
		}
		return codeList(x)
	}
	return ""
}

// rank orders the values of a setting whose looser direction a preview
// names, higher is stricter. ok is false for a setting the preview doesn't
// order (its changes are listed with the other changes).
func rank(s Setting, v any) (r int, ok bool) {
	if v == nil {
		return 0, false
	}
	switch s {
	case Mode:
		return -settings.ModeRank(settings.CleanMode(v.(string))), true
	case MaxPerHour:
		return -v.(int), true
	case StopAfterBreak:
		return stopRank(v.(string)), true
	case Planner:
		return -slices.Index(config.PlannerLevels, v.(string)), true
	case PlannerSkipLimit:
		if n := v.(int); n > 0 {
			return -n, true // fewer skips is stricter
		}
		return -config.MaxPlannerSkipLimit - 1, true // off is the loosest
	case Improver:
		return -slices.Index(config.ImproverLevels, v.(string)), true
	case QA:
		return -slices.Index(config.QALevels, v.(string)), true
	case Security:
		return -slices.Index(config.SecurityLevels, v.(string)), true
	case RecoveryMode:
		return -slices.Index(config.RecoveryModes, v.(string)), true
	case RecoveryActions, RecoveryChecks:
		return -v.(int), true // fewer is stricter
	case AppErrorsAct, AppErrorsHelperSees, AppErrorsTasksIn:
		return -slices.Index(appErrorsOrder(s), v.(string)), true
	case PlannerTasks:
		return -slices.Index(config.PlannerTasksChoices, config.CleanPlannerTasks(v.(string))), true
	case MustReadNotReceived:
		return -slices.Index(config.MustReadNotReceivedChoices, config.CleanMustReadNotReceived(v.(string))), true
	case AboutCode:
		return -slices.Index(config.AboutCodeChoices, config.CleanAboutCode(v.(string))), true
	case SaveWork:
		return -slices.Index(config.SaveWorkChoices, config.CleanSaveWork(v.(string))), true
	case Triage:
		return -slices.Index(config.TriageLevels, v.(string)), true
	case Ideas:
		return -slices.Index(config.IdeasLevels, v.(string)), true
	case SuggestionsApply:
		return -slices.Index(config.SuggestionsLevels, config.CleanSuggestions(v.(string))), true
	case Train:
		return -slices.Index(trainLevels, v.(string)), true
	case TrainsAtOnce:
		return -slices.Index(config.TrainsAtOnceValues, v.(string)), true
	case RunMinutes, RunReviews, RunTasks, ReviewRounds, ReviewParallel, StartBudget, MaxOpenTasks, MaxWaiting, MaxOpenPerFolder:
		return -v.(int), true // fewer is stricter
	case StartsPaused, FreshBase, FoldersFirst, SkillsOnly:
		if v.(bool) {
			return 1, true // paused, or waiting for a fresh base, is stricter
		}
		return 0, true
	case ApprovalCarriesOver, AutoRevert, RerunFailedOnMain:
		if v.(bool) {
			return 0, true // an approval carrying over, or a revert Mergepace opens by itself, is looser
		}
		return 1, true
	}
	return 0, false
}

// usageLooser reports whether a is looser than b for a usage setting whose
// values have more than one part, and whether the preview orders the
// setting that way at all. A value it can't read counts as looser.
func usageLooser(s Setting, b, a any) (looser, ok bool) {
	switch s {
	case UseLeftover:
		bv, bok := b.(bool)
		av, aok := a.(bool)
		return !bok || !aok || (av && !bv), true
	case RunUsage:
		bv, bok := b.(settings.RunUsage)
		av, aok := a.(settings.RunUsage)
		if !bok || !aok {
			return true, true
		}
		for role, n := range bv {
			if n == settings.RunUsageOff {
				continue
			}
			// A role left out follows the default, which Mergepace can't
			// compare here: count it as looser.
			m, has := av[role]
			if !has || m == settings.RunUsageOff || m > n {
				return true, true
			}
		}
		return false, true
	case QuietHours:
		bv, bok := b.(settings.QuietHours)
		av, aok := a.(settings.QuietHours)
		if !bok || !aok {
			return true, true
		}
		for day, hs := range bv {
			for _, h := range hs {
				if !av.Quiet(day, h) {
					return true, true
				}
			}
		}
		return false, true
	case BiggestTask:
		bv, bok := b.(settings.BiggestTask)
		av, aok := a.(settings.BiggestTask)
		return !bok || !aok || av.Amount > bv.Amount || (bv.HoldBig && !av.HoldBig), true
	case PlanLimit:
		bv, bok := b.(settings.PlanLimit)
		av, aok := a.(settings.PlanLimit)
		return !bok || !aok || av.Percent > bv.Percent || (bv.HoldsAll && !av.HoldsAll), true
	}
	return false, false
}

// budgetText describes one budget in words, such as "500,000 tokens a week,
// starting Monday 00:00 UTC".
func budgetText(b settings.Budget) string {
	window, starts := "a day", ", starting "+b.At+" UTC"
	switch {
	case b.Window == settings.WindowRolling:
		window, starts = "over the last "+wording.Count(b.Hours, "hour", "hours"), ""
	case b.Every == settings.EveryWeek:
		day := time.Weekday((slices.Index(settings.Weekdays, b.Day) + 1) % 7) // Weekdays start on Monday
		window, starts = "a week", fmt.Sprintf(", starting %s %s UTC", day, b.At)
	}
	t := wording.Thousands(int(b.Amount)) + " tokens " + window
	if b.Tier != "" {
		t += " for " + b.Tier + " work"
	}
	return t + starts
}

// budgetLines says, one line each, which budgets of before no budget of
// after is at least as strict as: gone, or with a bigger amount, a smaller
// reserve or spreading turned off, or "only tell me" instead of holding
// new starts. A budget is the same one in both when
// its window and tier are. Adding a budget or tightening one is stricter
// and gets no line here.
func budgetLines(b, a []LevelBudget) []string {
	var out []string
	for _, lb := range b {
		x := lb.Budget
		if budgetMatched(x, a) {
			continue
		}
		var why []string
		for _, la := range a {
			if y := la.Budget; sameWindow(x, y) {
				if y.Amount > x.Amount {
					why = append(why, fmt.Sprintf("the amount is raised to %s tokens", wording.Thousands(int(y.Amount))))
				}
				if y.ReservePercent() < x.ReservePercent() {
					why = append(why, fmt.Sprintf("the reserve is lowered to %d%%", y.ReservePercent()))
				}
				if x.Spreads() && !y.Spreads() {
					why = append(why, "spreading over the window is turned off")
				}
				if y.Notifies() && !x.Notifies() {
					why = append(why, "it only tells people when it is reached, and no longer holds new starts")
				}
				break
			}
		}
		if len(why) == 0 {
			out = append(out, fmt.Sprintf("Looser: the usage budget of %s (from %s) is removed.", budgetText(x), from(lb.Level)))
			continue
		}
		out = append(out, fmt.Sprintf("Looser: the usage budget of %s (from %s): %s.", budgetText(x), from(lb.Level), strings.Join(why, " and ")))
	}
	return out
}

func sameWindow(x, y settings.Budget) bool {
	return y.Window == x.Window && y.Hours == x.Hours && y.Every == x.Every && y.Day == x.Day && y.At == x.At && y.Tier == x.Tier
}

// budgetMatched reports whether some budget of a is at least as strict as x
// with the same window and tier.
func budgetMatched(x settings.Budget, a []LevelBudget) bool {
	for _, la := range a {
		y := la.Budget
		if sameWindow(x, y) && y.Amount <= x.Amount && y.ReservePercent() >= x.ReservePercent() && (!x.Spreads() || y.Spreads()) && (x.Notifies() || !y.Notifies()) {
			return true
		}
	}
	return false
}

// listsSaid are the list entries the list settings' "Looser:" lines
// already name.
type listsSaid struct {
	risky, agents []string
	// reviewers are the trusted reviewer lines as ReviewersChanges writes
	// them, before "(from …)" names the level of the reviewer list.
	reviewers []string
}

// ownLines are the settings whose lines a function of their own writes.
var ownLines = map[Setting]func(c *change, d Def, b, a Resolved){
	RepoFiles:           repoFilesLines,
	SuggestionsRanges:   rangesLines,
	PlannerTasks:        plannerTasksLines,
	MustReadNotReceived: mustReadLines,
	AboutCode:           aboutCodeLines,
	SaveWork:            saveWorkLines,
	Kinds:               kindsLines,
}

// aboutCodeLines adds the lines of a change of AboutCode, each side as
// Mergepace reads it (not set is on, a value it can't read is off): the
// "Looser:" line when it is turned on again, else one line saying what it
// was and is.
func aboutCodeLines(c *change, d Def, b, a Resolved) {
	read := func(r Resolved) string {
		if !r.Set {
			return config.AboutCodeOn
		}
		v, _ := r.Value.(string)
		return config.CleanAboutCode(v)
	}
	switchLines(c, d, read(b), read(a), settings.AboutCodeLooser)
}

// switchLines adds the lines of an on or off setting that goes from was to
// now: looser's "Looser:" lines, else one line saying what it was and is.
func switchLines(c *change, d Def, was, now string, looser func(was, now string) []string) {
	if was == now {
		return // the same in force, written differently
	}
	if lines := looser(was, now); len(lines) > 0 {
		for _, l := range lines {
			c.looserLine(l)
		}
		return
	}
	c.other = append(c.other, fmt.Sprintf("%s: was %s, now %s.", d.Name, was, now))
}

// settingLines adds the lines for one setting other than the merge rules:
// a "Looser:" line when its value in force gets looser, else one line
// saying what it was and what it is.
func settingLines(c *change, d Def, b, a Resolved, said *listsSaid) {
	if b.Set == a.Set && reflect.DeepEqual(b.Value, a.Value) {
		return
	}
	s := d.Setting
	if lines, ok := ownLines[s]; ok {
		lines(c, d, b, a)
		return
	}
	switch s {
	case AgentRules:
		rulesLines(c, b, a)
		return
	case References:
		referencesLines(c, b, a)
		return
	case RiskyFiles:
		bl, al := riskyList(b), riskyList(a)
		if gone := missingFolded(bl, al); len(gone) > 0 {
			said.risky = append(said.risky, gone...)
			c.looserLine(fmt.Sprintf("Looser: risky files: %s no longer on the list (from %s): %s.", count(len(gone), "pattern", "patterns"), listFrom(b), codeList(gone)))
		}
		if added := missingFolded(al, bl); len(added) > 0 {
			c.other = append(c.other, fmt.Sprintf("Risky files: %s added (from %s): %s.", wording.Count(len(added), "pattern", "patterns"), listFrom(a), codeList(added)))
		}
		return
	case RiskyFoundOff:
		bl, al := asList(b.Value), asList(a.Value)
		if off := missingFolded(al, bl); len(off) > 0 {
			c.looserLine(fmt.Sprintf("Looser: %s no longer treated as risky (from %s): %s.", count(len(off), "found file", "found files"), listFrom(a), codeList(off)))
		}
		if back := missingFolded(bl, al); len(back) > 0 {
			c.other = append(c.other, fmt.Sprintf("%s treated as risky again (from %s): %s.", capital(count(len(back), "found file", "found files")), listFrom(a), codeList(back)))
		}
		return
	case OneAtATime:
		// Fewer files handed out one at a time is looser: more pull
		// requests may change a file at once.
		bl, al := asList(b.Value), asList(a.Value)
		if gone := missingExact(bl, al); len(gone) > 0 {
			them := "them"
			if len(gone) == 1 {
				them = "it"
			}
			c.looserLine(fmt.Sprintf("Looser: one pull request at a time: %s no longer on the list, so several pull requests may change %s at once (from %s): %s.", count(len(gone), "file", "files"), them, listFrom(b), codeList(gone)))
		}
		if added := missingExact(al, bl); len(added) > 0 {
			c.other = append(c.other, fmt.Sprintf("One pull request at a time: %s added (from %s): %s.", wording.Count(len(added), "file", "files"), listFrom(a), codeList(added)))
		}
		return
	case Reviewers:
		for _, ch := range mergerule.ReviewersChanges(mergerule.Policy{Reviewers: asList(b.Value)}, mergerule.Policy{Reviewers: asList(a.Value)}) {
			text := mergerule.Origin{Now: listFrom(a)}.WithNow(ch.Text)
			if ch.Kind == mergerule.ChangeLooser {
				said.reviewers = append(said.reviewers, ch.Text)
				c.looserLine(text)
			} else {
				c.other = append(c.other, text)
			}
		}
		return
	case TrustedStatuses:
		// More pairs is looser: each added status counts as passed even
		// when its account made commits in the pull request. A side that
		// isn't set or can't be read counts as trusting none.
		bl, _ := b.Value.([]config.TrustedStatus)
		al, _ := a.Value.([]config.TrustedStatus)
		bp, ap := statusPairs(bl), statusPairs(al)
		if added := missingExact(ap, bp); len(added) > 0 {
			counts := "they count"
			if len(added) == 1 {
				counts = "it counts"
			}
			c.looserLine(fmt.Sprintf("Looser: trusted CI statuses: %s added, so %s as passed even from an account that made commits in the pull request (from %s): %s.", count(len(added), "status", "statuses"), counts, listFrom(a), codeList(added)))
		}
		if gone := missingExact(bp, ap); len(gone) > 0 {
			c.other = append(c.other, fmt.Sprintf("Trusted CI statuses: %s no longer trusted (from %s): %s.", wording.Count(len(gone), "status", "statuses"), listFrom(b), codeList(gone)))
		}
		return
	case AgentDetection:
		bd, _ := b.Value.(Detection)
		ad, _ := a.Value.(Detection)
		if gone := detectionMissing(bd, ad); len(gone) > 0 {
			said.agents = append(said.agents, gone...)
			c.looserLine(fmt.Sprintf("Looser: agent accounts and branch prefixes: %s no longer on the list, so their pull requests no longer count as agents' (from %s): %s.", count(len(gone), "entry", "entries"), listFrom(b), codeList(gone)))
		}
		if added := detectionMissing(ad, bd); len(added) > 0 {
			c.other = append(c.other, fmt.Sprintf("Agent accounts and branch prefixes: %s added (from %s): %s.", wording.Count(len(added), "entry", "entries"), listFrom(a), codeList(added)))
		}
		return
	}
	if s == UsageBudgets {
		// Budgets add up: a side with none counts as an empty list.
		bb, _ := b.Value.([]LevelBudget)
		ab, _ := a.Value.([]LevelBudget)
		lines := budgetLines(bb, ab)
		for _, l := range lines {
			c.looserLine(l)
		}
		if len(lines) == 0 {
			c.other = append(c.other, fmt.Sprintf("%s: was %s, now %s.", d.Name, wording.Count(len(bb), "budget", "budgets"), wording.Count(len(ab), "budget", "budgets")))
		}
		return
	}
	if _, multi := usageLooser(s, nil, nil); multi && b.Set && a.Set {
		if looser, _ := usageLooser(s, b.Value, a.Value); looser {
			c.looserLine(fmt.Sprintf("Looser: %s was %s, now %s.", noun(s), side(s, b), side(s, a)))
			return
		}
	} else if multi {
		c.looserLine(fmt.Sprintf("Looser: %s was %s, now %s.", noun(s), side(s, b), side(s, a)))
		return
	}
	if s == Agents || s == ClaimMinutes {
		if lines, ok := capLooser(s, b, a); ok {
			for _, l := range lines {
				c.looserLine(l)
			}
			if len(lines) > 0 {
				return
			}
		}
	}
	if orderedSetting(s) {
		// A side that isn't set can't be ordered: count the change as
		// looser (fail closed), never as safe.
		looser := !b.Set || !a.Set
		if !looser {
			rb, _ := rank(s, b.Value)
			ra, _ := rank(s, a.Value)
			if ra == rb {
				return // the same in force, written differently
			}
			looser = ra < rb
		}
		if looser {
			c.looserLine(fmt.Sprintf("Looser: %s was %s, now %s.", noun(s), side(s, b), side(s, a)))
			return
		}
	}
	if valueText(s, b.Value) == "" && valueText(s, a.Value) == "" {
		c.other = append(c.other, fmt.Sprintf("%s: changes (was %s, now %s).", d.Name, sourceText(b), sourceText(a)))
		return
	}
	c.other = append(c.other, fmt.Sprintf("%s: was %s, now %s.", d.Name, side(s, b), side(s, a)))
}

// rulesLines is the lines of a change in the rules for agents in force:
// rules sent before and no longer sent as they were (a move away from an
// organization's or project's rules) give agents fewer rules, so they are
// "Looser:" lines, by the level they came from; new rules are other lines.
// Rules in force that can't be read count as looser (fail closed).
func rulesLines(c *change, b, a Resolved) {
	br, bok := rulesOf(b)
	ar, aok := rulesOf(a)
	if !bok || !aok {
		c.looserLine(fmt.Sprintf("Looser: rules for agents: the rules in force can't be compared, so fewer may be sent (was %s, now %s).", sourceText(b), sourceText(a)))
		return
	}
	for _, g := range rulesMissing(br, ar) {
		c.looserLine(settings.RulesNotSentLine(g.from, g.titles))
	}
	for _, g := range rulesMissing(ar, br) {
		c.other = append(c.other, fmt.Sprintf("Rules for agents: %s added (from %s): %s.", wording.Count(len(g.titles), "rule", "rules"), g.from, titleList(g.titles)))
	}
}

// referencesLines is rulesLines for references: a reference no longer
// sent gives agents less to read, so it is a "Looser:" line.
func referencesLines(c *change, b, a Resolved) {
	br, bok := referencesOf(b)
	ar, aok := referencesOf(a)
	if !bok || !aok {
		c.looserLine(fmt.Sprintf("Looser: references: the references in force can't be compared, so fewer may be sent (was %s, now %s).", sourceText(b), sourceText(a)))
		return
	}
	for _, g := range referencesMissing(br, ar) {
		c.looserLine(settings.ReferencesNotSentLine(g.from, g.titles))
	}
	for _, line := range mustReadLooser(br, ar) {
		c.looserLine(line)
	}
	for _, g := range referencesMissing(ar, br) {
		c.other = append(c.other, fmt.Sprintf("References: %s added (from %s): %s.", wording.Count(len(g.titles), "reference", "references"), g.from, titleList(g.titles)))
	}
}

// rulesOf is the rules in force of r: none when it isn't set, ok false
// when its value isn't rules.
func rulesOf(r Resolved) ([]agentrules.Rule, bool) {
	if !r.Set || r.Value == nil {
		return nil, true
	}
	v, ok := r.Value.([]agentrules.Rule)
	return v, ok
}

// referencesOf is rulesOf for references.
func referencesOf(r Resolved) ([]LevelReference, bool) {
	if !r.Set || r.Value == nil {
		return nil, true
	}
	v, ok := r.Value.([]LevelReference)
	return v, ok
}

// fromGroup is the titles of rules or references from one level.
type fromGroup struct {
	from   string
	titles []string
}

// addTo adds title to the group of from in gs, keeping the levels' order.
func addTo(gs []fromGroup, from, title string) []fromGroup {
	for i := range gs {
		if gs[i].from == from {
			gs[i].titles = append(gs[i].titles, title)
			return gs
		}
	}
	return append(gs, fromGroup{from: from, titles: []string{title}})
}

// rulesMissing is the rules of was with no rule saying the same in now
// (each matched once), by the level they come from. Where a rule comes
// from, or whether it was added before a lock, isn't what it says, so it
// isn't compared; anything else that differs (its text, its roles, how a
// principle is checked) is a rule not sent as it was.
func rulesMissing(was, now []agentrules.Rule) []fromGroup {
	used := make([]bool, len(now))
	var out []fromGroup
	for _, w := range was {
		found := false
		for j, n := range now {
			if !used[j] && sameRule(w, n) {
				used[j], found = true, true
				break
			}
		}
		if !found {
			out = addTo(out, ruleFromText(w.From), w.Title)
		}
	}
	return out
}

// sameRule is whether x and y say the same, wherever they come from.
func sameRule(x, y agentrules.Rule) bool {
	x.From, y.From = agentrules.From{}, agentrules.From{}
	return reflect.DeepEqual(x, y)
}

// referencesMissing is rulesMissing for references: the same document
// (agentrules.Reference.Key) from any level counts as still sent.
func referencesMissing(was, now []LevelReference) []fromGroup {
	used := make([]bool, len(now))
	var out []fromGroup
	for _, w := range was {
		found := false
		for j, n := range now {
			if !used[j] && n.Reference.Key() == w.Reference.Key() {
				used[j], found = true, true
				break
			}
		}
		if !found {
			title := w.Reference.Title
			if title == "" {
				title = w.Reference.Ref()
			}
			out = addTo(out, from(w.Level), title)
		}
	}
	return out
}

// ruleFromText is where a rule in force comes from, after "from".
func ruleFromText(f agentrules.From) string {
	switch f.Level {
	case agentrules.LevelServer:
		return from(Ref{Kind: Server})
	case agentrules.LevelOrganization:
		return from(Ref{Kind: Org, Name: f.Name})
	case agentrules.LevelProject:
		return from(Ref{Kind: Group, Name: f.Name})
	case agentrules.LevelRepository:
		return from(Ref{Kind: Repo, Name: f.Name})
	}
	return f.Label
}

// titleList is the first title, quoted, and how many more.
func titleList(titles []string) string {
	if len(titles) == 0 {
		return ""
	}
	return wording.AndMore([]string{fmt.Sprintf("%q", titles[0])}, len(titles)-1)
}

// capChange is one number that went up in a setting where a bigger number is
// looser: most agents at once, fewest kept working, or how long a task is held.
type capChange struct {
	Kind     string // "most", "fewest" or "claim"
	Was, Now int
}

// capGrowth is the numbers of setting s that are bigger in a than in b. isCap
// is false when s isn't one of the settings where a bigger number is looser
// (Agents, ClaimMinutes); readable is false when b or a isn't a value of
// s's type (fail closed: the callers count that as looser). It is the one
// comparison behind both capLooser's lines and looserThan.
func capGrowth(s Setting, b, a any) (grew []capChange, isCap, readable bool) {
	switch s {
	case Agents:
		bv, bok := b.(AgentRange)
		av, aok := a.(AgentRange)
		if !bok || !aok {
			return nil, true, false
		}
		if av.Most > bv.Most {
			grew = append(grew, capChange{"most", bv.Most, av.Most})
		}
		if av.Fewest > bv.Fewest {
			grew = append(grew, capChange{"fewest", bv.Fewest, av.Fewest})
		}
		return grew, true, true
	case ClaimMinutes:
		bv, bok := b.(int)
		av, aok := a.(int)
		if !bok || !aok {
			return nil, true, false
		}
		if av > bv {
			grew = append(grew, capChange{"claim", bv, av})
		}
		return grew, true, true
	}
	return nil, false, true
}

// capLooser is the "Looser:" lines of the settings whose bigger number is
// looser: most and fewest agents at once, and how long a task is held, in
// the repository settings page's words. A side that isn't set or can't be
// read counts as looser (fail closed), in the generic line. ok is false
// when nothing needs saying about s.
func capLooser(s Setting, b, a Resolved) ([]string, bool) {
	generic := []string{fmt.Sprintf("Looser: %s was %s, now %s.", noun(s), side(s, b), side(s, a))}
	if !b.Set || !a.Set {
		return generic, true
	}
	grew, _, readable := capGrowth(s, b.Value, a.Value)
	if !readable {
		return generic, true
	}
	var out []string
	for _, c := range grew {
		switch c.Kind {
		case "most":
			out = append(out, fmt.Sprintf("Looser: up to %d agents at once, instead of %d.", c.Now, c.Was))
		case "fewest":
			out = append(out, fmt.Sprintf("Looser: at least %d agents kept working at once, instead of %d.", c.Now, c.Was))
		case "claim":
			out = append(out, fmt.Sprintf("Looser: a quiet agent keeps its task %d minutes, instead of %d.", c.Now, c.Was))
		}
	}
	return out, true
}

// orderedSetting reports whether the preview orders a setting's values (see
// rank), without a value to rank.
func orderedSetting(s Setting) bool {
	switch s {
	case Mode, MaxPerHour, StopAfterBreak, Planner, Improver, QA, Security, Triage, Ideas, Train, TrainsAtOnce, RunMinutes, RunReviews, RunTasks, ReviewRounds,
		ReviewParallel, StartBudget, StartsPaused, FreshBase, FoldersFirst, SkillsOnly, ApprovalCarriesOver, AutoRevert, RerunFailedOnMain, MaxOpenTasks, MaxWaiting, MaxOpenPerFolder, PlannerSkipLimit,
		RecoveryMode, RecoveryActions, RecoveryChecks, AppErrorsAct, AppErrorsHelperSees, AppErrorsTasksIn, SuggestionsApply, PlannerTasks, AboutCode, SaveWork, MustReadNotReceived:
		return true
	}
	return false
}

// statusPairs are trusted statuses as people read them: "<name> by
// <account>", with the account ID when one is set.
func statusPairs(l []config.TrustedStatus) []string {
	out := make([]string, 0, len(l))
	for _, t := range l {
		p := t.Name + " by " + strings.ToLower(t.By)
		if t.ByID != 0 {
			p += fmt.Sprintf(" (ID %d)", t.ByID)
		}
		out = append(out, p)
	}
	return out
}

// sourceText is "from project Client X", or "not set".
func sourceText(r Resolved) string {
	if !r.Set {
		return "not set"
	}
	return "from " + from(r.From)
}

// riskyList is the risky-files list in force; when no level sets one, the
// default list (what the risky-files marker means then).
func riskyList(r Resolved) []string {
	if !r.Set {
		return mergerule.Sensitive
	}
	return asList(r.Value)
}

// listFrom is where a list comes from, after "from".
func listFrom(r Resolved) string {
	if !r.Set {
		return "Mergepace's default list"
	}
	return from(r.From)
}

// lockLine says when a lock the repository wasn't under before now stops its
// own value from applying, and reports whether it did.
func lockLine(c *change, d Def, b, a Resolved) bool {
	if a.LockedBy == nil || (b.LockedBy != nil && *b.LockedBy == *a.LockedBy) {
		return false
	}
	for _, k := range a.Kept {
		if k.Level.Kind == Repo {
			c.other = append(c.other, fmt.Sprintf("Locked by %s: %s. This repository's own value is kept but won't apply.", from(*a.LockedBy), noun(d.Setting)))
			return true
		}
	}
	return false
}

// keptLine lists a value the repository sets itself, which doesn't move and
// still wins where nothing locks it.
func keptLine(c *change, d Def, after Chain, a Resolved) {
	if after.Repo == nil || a.LockedBy != nil {
		return
	}
	e := after.Repo.Settings[d.Setting]
	if !e.IsSet() || !a.Set || a.From.Kind != Repo {
		return
	}
	if v := valueText(d.Setting, e.Value); v != "" {
		c.kept = append(c.kept, fmt.Sprintf("Kept: this repository's own %s, %s.", noun(d.Setting), v))
		return
	}
	c.kept = append(c.kept, fmt.Sprintf("Kept: this repository's own %s.", noun(d.Setting)))
}

// mergeLines compares the merge rules a pull request is decided with
// before and after (Effective.MergeSets: every set must allow a merge). The
// rules after are at least as strict when each set before is matched by a
// set after that is at least as strict, by the Rules design's comparison
// (mergerule.ChangesLines, which never misses a loosening) and with its own
// facts: risky files, trusted reviewers and agent detection. A set before
// that no set after matches is compared with the set in force after, and
// its "Looser:" lines are listed.
func mergeLines(c *change, before, after Effective, aReviewers func(Ref) string, said listsSaid) {
	b, a := before.MergeSets, after.MergeSets
	if reflect.DeepEqual(b, a) {
		return
	}
	switch {
	case len(a) == 0:
		c.other = append(c.other, "Merge rules: none apply any more, so nothing merges.")
		return
	case len(b) == 0:
		c.looserLine(fmt.Sprintf("Looser: merge rules: none applied before, so nothing merged; now the rules from %s decide.", setsFrom(a)))
		return
	}
	looser := false
	for i, bs := range b {
		matched := false
		for _, as := range a {
			if len(compareSets(bs, as, mergeFrom(b, i), "", "", listsSaid{})) == 0 {
				matched = true
				break
			}
		}
		if matched {
			continue
		}
		last := a[len(a)-1]
		for _, l := range compareSets(bs, last, mergeFrom(b, i), mergeFrom(a, len(a)-1), aReviewers(last.Level), said) {
			c.looserLine(l)
			looser = true
		}
	}
	if bf, af := setsFrom(b), setsFrom(a); !looser && bf != af {
		c.other = append(c.other, fmt.Sprintf("Merge rules: was from %s, now from %s.", bf, af))
	}
}

// compareSets lists what is looser in set a than in set b: the lines, the
// trusted reviewers and review.other_person (the Rules design's
// comparison), then the risky files and the agent detection each set
// decides with, leaving out the entries said already names. bFrom and
// aFrom say where each comes from, aReviewers where a's trusted reviewer
// list comes from (often a level above a's); aFrom empty leaves the lines as
// the comparison writes them. A set the comparison can't read counts as
// looser.
func compareSets(b, a MergeSet, bFrom, aFrom, aReviewers string, said listsSaid) []string {
	o := mergerule.Origin{}
	if aFrom != "" {
		o = mergerule.Origin{Was: bFrom, Now: aFrom, Reviewers: aReviewers}
	}
	cl := mergerule.ChangesLinesFrom(b.Policy, a.Policy, o)
	if cl == nil {
		return []string{fmt.Sprintf("Looser: merge rules: the rules from %s can't be compared with the rules from %s, so they may let pull requests merge that were held back.", aFrom, bFrom)}
	}
	// A trusted reviewer line the reviewer list's own line already said
	// (with the level that set the list) isn't said again with the level
	// of the merge rules.
	saidReviewers := map[string]bool{}
	for _, ch := range mergerule.ReviewersChanges(b.Policy, a.Policy) {
		if ch.Kind == mergerule.ChangeLooser && slices.Contains(said.reviewers, ch.Text) {
			saidReviewers[mergerule.Origin{Now: o.Reviewers}.WithNow(ch.Text)] = true
		}
	}
	var out []string
	for _, ch := range cl {
		if ch.Kind == mergerule.ChangeLooser && !saidReviewers[ch.Text] {
			out = append(out, ch.Text)
		}
	}
	for _, ch := range mergerule.ReviewChanges(b.Policy, a.Policy) {
		if ch.Kind == mergerule.ChangeLooser {
			out = append(out, o.WithNow(ch.Text))
		}
	}
	if gone := withoutFolded(missingFolded(b.RiskyFiles, a.RiskyFiles), said.risky); len(gone) > 0 {
		out = append(out, fmt.Sprintf("Looser: risky files: %s no longer on the list (from %s): %s.", count(len(gone), "pattern", "patterns"), bFrom, codeList(gone)))
	}
	if gone := withoutFolded(detectionMissing(b.Agents, a.Agents), said.agents); len(gone) > 0 {
		out = append(out, fmt.Sprintf("Looser: agent accounts and branch prefixes: %s no longer on the list, so their pull requests no longer count as agents' (from %s): %s.", count(len(gone), "entry", "entries"), bFrom, codeList(gone)))
	}
	return out
}

// reviewersFrom says, for a merge set at a level of chain, where the trusted
// reviewer list that set decides with comes from (MergeSet.Reviewers: the
// list in force at that level). It answers "" when it can't tell, so a line
// names no level rather than a wrong one.
func reviewersFrom(chain Chain, server Level) func(Ref) string {
	top := walk(chain, &server)
	return func(at Ref) string {
		for i, l := range top {
			if l == nil || l.Ref != at {
				continue
			}
			r, _, err := resolve(mustDef(Reviewers), top[:i+1])
			if err != nil {
				return ""
			}
			return listFrom(r)
		}
		return ""
	}
}

// mergeFrom is where set i of sets comes from: a floor at the server is
// "this server's minimum".
func mergeFrom(sets []MergeSet, i int) string {
	r := sets[i].Level
	if r.Kind == Server && i < len(sets)-1 {
		return SetName(r)
	}
	return from(r)
}

// setsFrom names every set: "this server's minimum and project Mobile app".
func setsFrom(sets []MergeSet) string {
	names := make([]string, len(sets))
	for i := range sets {
		names[i] = mergeFrom(sets, i)
	}
	return wording.AndList(names)
}

// missingFolded is the entries of was that now lacks (case and spaces
// don't matter), each once.
// missingExact is the entries of was that now lacks, compared case and all
// (paths match that way), with blanks and repeats left out.
func missingExact(was, now []string) []string {
	var out []string
	for _, x := range was {
		if x == "" || slices.Contains(now, x) || slices.Contains(out, x) {
			continue
		}
		out = append(out, x)
	}
	return out
}

func missingFolded(was, now []string) []string {
	var out []string
	for _, x := range was {
		if strings.TrimSpace(x) == "" || hasFolded(now, x) || hasFolded(out, x) {
			continue
		}
		out = append(out, strings.TrimSpace(x))
	}
	return out
}

// withoutFolded is list without the entries of drop.
func withoutFolded(list, drop []string) []string {
	var out []string
	for _, x := range list {
		if !hasFolded(drop, x) {
			out = append(out, x)
		}
	}
	return out
}

// detectionMissing is the branch prefixes (case and all) and the accounts
// (case doesn't matter) of was that now lacks.
func detectionMissing(was, now Detection) []string {
	var out []string
	for _, p := range was.BranchPrefixes {
		if p != "" && !slices.Contains(now.BranchPrefixes, p) && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return append(out, missingFolded(was.Authors, now.Authors)...)
}

// codeList is "`**/billing/**`", or "`**/billing/**` and 2 more".
func codeList(l []string) string {
	if len(l) == 0 {
		return ""
	}
	return wording.AndMore([]string{"`" + l[0] + "`"}, len(l)-1)
}

// count is "1 pattern is" or "3 patterns are".
func count(n int, one, many string) string {
	return wording.Count(n, one, many) + " " + wording.Plural(n, "is", "are")
}

func capital(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// SettingLooser is the "Looser:" lines of changing one setting at one
// level, in the preview's words (#3071): the value in force there before
// (chain before) against after, as a move compares them. The merge rules
// compare every set a pull request is decided with, as a move does. A
// chain Resolve refuses gives an error and no lines, so the caller can
// count the change as looser (fail closed) rather than as safe.
func SettingLooser(s Setting, before, after Chain, server Level) ([]string, error) {
	d, ok := Lookup(s)
	if !ok {
		return nil, fmt.Errorf("unknown setting %q", s)
	}
	b, err := Resolve(before, server)
	if err != nil {
		return nil, err
	}
	a, err := Resolve(after, server)
	if err != nil {
		return nil, err
	}
	var c change
	if s == Merge {
		mergeLines(&c, b, a, reviewersFrom(after, server), listsSaid{})
	} else {
		settingLines(&c, d, b.Get(s), a.Get(s), &listsSaid{})
	}
	if s == SuggestionsApply {
		tryLines(&c, b.Get(s), a.Get(s), a.Get(SuggestionsRanges))
	}
	return c.looser, nil
}

// checklistText is the pull request checklist a level sets, in words: each
// line it turns on or off, then each pattern list it sets.
func checklistText(x prchecks.Settings) string {
	var parts []string
	for _, l := range []struct {
		name string
		on   *bool
	}{{"checklist", x.Enabled}, {"tests", x.Tests}, {"docs", x.Docs}, {"change note", x.ChangeNote}} {
		if l.on != nil {
			parts = append(parts, l.name+" "+map[bool]string{true: "on", false: "off"}[*l.on])
		}
	}
	for _, l := range []struct {
		name string
		list []string
	}{{"code files", x.CodeFiles}, {"test files", x.TestFiles}, {"docs files", x.DocsFiles}, {"change-note files", x.ChangeNoteFiles}} {
		switch {
		case l.list == nil:
		case len(l.list) == 0:
			parts = append(parts, l.name+" none")
		default:
			parts = append(parts, l.name+" "+codeList(l.list))
		}
	}
	if len(parts) == 0 {
		return "the defaults"
	}
	return strings.Join(parts, ", ")
}

// suggestionsTitle is a suggestions.apply value as the Rules page names
// its choice (learning design, "What a person sees"); one Mergepace can't
// read is named as ask, as it counts.
func suggestionsTitle(v string) string {
	switch config.CleanSuggestions(v) {
	case config.SuggestionsAuto:
		return "Safe ones by itself"
	case config.SuggestionsTry:
		return "Try changes and keep what helps"
	}
	return "Ask me"
}

// trialNoun is a number under suggestions.ranges inside a sentence.
func trialNoun(number string) string {
	switch number {
	case config.TrialReviewParallel:
		return "reviewers at once"
	case config.TrialAgents:
		return "the most agents at once"
	case config.TrialMaxOpenPerFolder:
		return "the most open pull requests per folder"
	}
	return number
}

// spanText is a trial's range in words: "from 2 to 4", or "at 3" when the
// fewest and the most are the same.
func spanText(r config.TrialRange) string {
	if r.Fewest == r.Most {
		return fmt.Sprintf("at %d", r.Most)
	}
	return fmt.Sprintf("from %d to %d", r.Fewest, r.Most)
}

// rangesText is suggestions.ranges in words: each number that may be
// tried and its range, or "no number tried".
func rangesText(r config.TrialRanges) string {
	var parts []string
	for _, n := range config.TrialNumbers {
		if v, ok := r.Range(n); ok {
			parts = append(parts, trialNoun(n)+" "+spanText(v))
		}
	}
	if len(parts) == 0 {
		return "no number tried"
	}
	return strings.Join(parts, ", ")
}

// tryLines are the lines of moving suggestions.apply to try (learning
// design, "Settings"): one "Looser:" line for each number Mergepace may then
// try, with its range from ranges (suggestions.ranges in force after the
// change), or a line saying no number is tried. Nothing when a is not try,
// or b already was.
func tryLines(c *change, b, a Resolved, ranges Resolved) {
	av, _ := a.Value.(string)
	if !a.Set || config.CleanSuggestions(av) != config.SuggestionsTry {
		return
	}
	if bv, _ := b.Value.(string); b.Set && config.CleanSuggestions(bv) == config.SuggestionsTry {
		return
	}
	r, _ := ranges.Value.(config.TrialRanges)
	tried := false
	for _, n := range config.TrialNumbers {
		if v, ok := r.Range(n); ok {
			c.looserLine(fmt.Sprintf("Looser: Mergepace may try %s %s, and keep it when it helps.", trialNoun(n), spanText(v)))
			tried = true
		}
	}
	if !tried {
		c.other = append(c.other, "No number has a range to try, so Mergepace changes no number by itself.")
	}
}

// rangesLines are the lines of a change in suggestions.ranges: a range
// that reaches further than before (or a number not tried before that now
// is) is a "Looser:" line naming the number and both ranges; a narrower
// range, or a number no longer tried, is one other line. A side that isn't
// set, or a range Mergepace can't read, counts as not tried.
func rangesLines(c *change, d Def, b, a Resolved) {
	br, _ := b.Value.(config.TrialRanges)
	ar, _ := a.Value.(config.TrialRanges)
	for _, n := range ar.Wider(br) {
		now, _ := ar.Range(n)
		was := "not at all"
		if w, ok := br.Range(n); ok {
			was = spanText(w)
		}
		c.looserLine(fmt.Sprintf("Looser: %s may be tried %s, instead of %s (%s).", trialNoun(n), spanText(now), was, sourceText(a)))
	}
	if len(br.Wider(ar)) > 0 {
		c.other = append(c.other, fmt.Sprintf("%s: was %s, now %s.", d.Name, side(d.Setting, b), side(d.Setting, a)))
	}
}
