// Package levels works out which settings are in force for a repository when
// they can be set at three levels: the server, the workspace (an
// organization in the code) and the repository itself, with the values the
// workspace set on a repository between those two
// (docs/design/workspace/README.md, "In the code"; docs/design/projects/
// README.md, "Locks" and "Resolving").
//
// For each setting the nearest level that sets it wins, starting at the
// repository and going up. A level can lock a setting for every level below
// it: "locked" stops them changing it, "stricter" lets them change it only
// in its stricter direction. The highest lock wins.
//
// The package is pure: plain levels in, Effective out. It reads nothing from
// the database, the code host or the server's file.
package levels

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/prchecks"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/wording"
)

// Kind is a level's kind.
type Kind string

// The level kinds, from top to bottom.
const (
	Server Kind = "server"
	Org    Kind = "org"
	Repo   Kind = "repo"
)

// Group is the kind of a project: a named group of repositories in one
// workspace (docs/design/workspace/README.md, "The model"). It is no level
// of a chain: projects hold no settings (#327). Its refs only name a
// project, in its history and as the project a workspace value was copied
// from when projects became groups (FromWorkspace.CopiedFrom; migration
// 0216), so rules for agents and references keep their principle ids
// (project:pN), labels and saved references.
const Group Kind = "project"

// Shared is the kind of a workspace's shared budget (#805). It is no level
// of a chain: it shows only where usage budgets are listed, in the budgets
// in force and among the values an organization's lock of usage budgets
// stops (LevelsBelow), as a project's budget did before.
const Shared Kind = "shared"

// Ref names a level: its kind, its key and the name people see.
//
// The key is built from the code host's stable IDs, never from names, which
// can change: for an organization its host and owner ID (or its workspace
// ID), for a repository its host and repository ID, for the project a value
// (Group) its own ID. The server's key is
// empty. Name is for display only ("fabrikam", "Mobile app", "fabrikam/app").
type Ref struct {
	Kind Kind   `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Lock is a setting's lock at one level. It binds every level below.
type Lock string

// The kinds of lock.
const (
	// Open (the default, also when empty) lets lower levels set their own value.
	Open Lock = "open"
	// Locked stops lower levels changing the value.
	Locked Lock = "locked"
	// Stricter lets lower levels change the value only in the setting's
	// stricter direction. Only for settings that have one.
	Stricter Lock = "stricter"
)

// words is the lock as the Resolve errors say it.
func (k Lock) words() string {
	if k == Stricter {
		return "set to only stricter"
	}
	return "locked"
}

// Setting names one setting. The names are the ones the server's file uses
// under lock: (docs/design/projects/README.md, "The server's floor").
type Setting string

// The settings that exist today. Settings from other designs (where tasks
// come from, launchers) join the list in defs when they are built.
const (
	Label        Setting = "label"
	Agents       Setting = "agents"
	AimHours     Setting = "aim_hours"
	ClaimMinutes Setting = "claim_minutes"
	Instructions Setting = "instructions"
	Merge        Setting = "merge"
	RiskyFiles   Setting = "risky_files"
	// RiskyFoundOff are the found risky entries turned off ("Don't treat
	// as risky"; ui design, "Lists found in each repository"): fewer is
	// stricter, so it is locked like risky_files.
	RiskyFoundOff  Setting = "risky_found_off"
	Reviewers      Setting = "reviewers"
	AgentDetection Setting = "agent_detection"
	// Mode is what Mergepace does: Watch only, Hand out work or Full
	// (trust design, section 1), stricter first.
	Mode Setting = "mode"
	// MaxPerHour and StopAfterBreak are the brake on merging (trust
	// design, section 3): at most this many merges an hour (lower is
	// stricter), and what a merge that breaks main stops (until_person,
	// then until_green, then off, stricter first).
	MaxPerHour     Setting = "merge.max_per_hour"
	StopAfterBreak Setting = "merge.stop_after_break"
	// FreshBase is "Wait for a fresh base before merging" (#3764): on, the
	// default, is stricter; a value Mergepace can't read is refused, never
	// taken as off.
	FreshBase Setting = "merge.fresh_base"
	// ApprovalCarriesOver is "An approval counts after main is merged in"
	// (#5062): off, the default, is stricter; a value Mergepace can't read
	// is refused, never taken as on.
	ApprovalCarriesOver Setting = "merge.approval_carries_over"
	// AutoRevert is "Undo the merge by itself" (#5306; trust design, "Undo
	// after main breaks"): off, the default, is stricter (it writes to the
	// repository); a value Mergepace can't read is refused, never taken as
	// on.
	AutoRevert Setting = "merge.auto_revert"
	// Train is merge.train, Mergepace's own merge train while the code
	// host's queue is off (launch design, "Merge train when the code host
	// has no queue"; #5892): auto or off. Off is stricter (a train writes
	// branches to the repository), and a value Mergepace can't read counts
	// as off, as config.Config.TrainOn reads it. TrainSize is
	// merge.train_size, the most pull requests in one train: no stricter
	// direction (a train holds only pull requests the merge rules allow),
	// so open or locked; one out of range is refused, never dropped for
	// the level above's.
	Train     Setting = "merge.train"
	TrainSize Setting = "merge.train_size"
	// TrainsAtOnce is merge.trains_at_once (#1170): how many merge trains
	// may test at once, each on top of the one before; auto (2) or 1 to 4.
	// Fewer is stricter (more trains use more test machines, never more
	// pull requests the merge rules allow), and a value Mergepace can't
	// read counts as 1, as config.Config.TrainsAtOnce reads it.
	TrainsAtOnce Setting = "merge.trains_at_once"
	// TrustedStatuses is ci.trusted_statuses (#5884, #5914): commit
	// statuses that count as passed even when their account made commits
	// in the pull request. Fewer pairs is stricter: a "stricter" lock lets
	// lower levels only remove pairs (config.NarrowTrustedStatuses), and a
	// list Mergepace can't read trusts no status (fail closed), never the
	// list from above.
	TrustedStatuses Setting = "ci.trusted_statuses"
	// Planner and Improver are the two role settings "Your team" turns on
	// (launch design, "A ready-made team", part 1a): off is the strictest,
	// and a value Mergepace can't read counts as off, as config reads them
	// (settings.PlannerLooser and settings.ImproverLooser).
	Planner  Setting = "planner"
	Improver Setting = "improver"
	// PlannerSkipLimit is the planner skip limit (Settings.PlannerSkipLimit,
	// planner_skip_limit): the skips in 24 hours after which the planner
	// is told to pull a task's label. Lower is stricter and 0 (the rule
	// off) is the loosest: a lower level can't raise a limit above it or
	// turn it off. A number out of range counts as the default.
	PlannerSkipLimit Setting = "planner_skip_limit"
	// PRChecklist is the pull request checklist on the merge rules check
	// (Settings.PRChecklist, pr_checklist; #6108): its lines and pattern
	// lists, each field inherited from the nearest level that sets it. It
	// only reports, so it has no stricter direction: open or locked. A
	// list Mergepace can't read counts as the default.
	PRChecklist Setting = "pr_checklist"
	// QA and Security are the QA tester's and the security reviewer's
	// settings (launch design, "A ready-made team", part 2): off is the
	// strictest, and a value Mergepace can't read counts as off, as config
	// reads them. QAURL is the app's address the QA tester opens: no
	// stricter direction (open or locked); a value that isn't an https://
	// address is refused when it is set.
	QA       Setting = "qa"
	QAURL    Setting = "qa_url"
	Security Setting = "security"
	// Triage is the triage role's setting (launch design, "Triage"): off
	// is the strictest, and a value Mergepace can't read counts as off,
	// as config reads it.
	Triage Setting = "triage"
	// Ideas says who accepts idea issues (launch design, "A ready-made
	// team" part 4): ask is the strictest, and a value Mergepace can't
	// read counts as ask, as config reads it (settings.IdeasLooser).
	Ideas Setting = "ideas"
	// BranchName and BranchTypes are how the branch Mergepace suggests for
	// a task is named (agents.branch_name and agents.branch_types in
	// .mergepace.yml). They are suggestions only, so they have no stricter
	// direction: open or locked. A value Mergepace can't read counts as the
	// default pattern and no custom types, never as a task without a branch.
	BranchName  Setting = "branch_name"
	BranchTypes Setting = "branch_types"
	// ReviewParallel is "Reviewers at once" (Settings.ReviewParallel): how
	// many reviewer runs may work at the same time. Lower is stricter; a
	// number out of range counts as settings.MinReviewParallel.
	ReviewParallel Setting = "review_parallel"
	// MaxOpenTasks is "Most open tasks" per repository
	// (Settings.MaxOpenTasks) and MaxWaiting "Most waiting workers" per
	// repository (Settings.MaxWaiting). Lower is stricter; a number out of
	// range is refused, never read as looser.
	MaxOpenTasks Setting = "max_open_tasks"
	MaxWaiting   Setting = "max_waiting"
	// MaxOpenPerFolder is "Most open pull requests per folder"
	// (Settings.MaxOpenPerFolder, pace.max_open_per_folder; #6451): how many
	// open agent pull requests plus claims one folder may have before
	// next_task hands out no more tasks there. Lower is stricter; a number
	// out of range is refused, never read as looser.
	MaxOpenPerFolder Setting = "max_open_per_folder"
	// StartBudget is "Agent starts a day" (Settings.DailyStarts,
	// pace.daily_starts): lower is stricter, and the lowest wins; a number
	// out of range counts as 1. It is per repository, inherited: never one
	// pool for a level (projects design, "Questions").
	StartBudget Setting = "start_budget"
	// StartsPaused is "Starting agents paused" (Settings.StartsPaused).
	// Paused wins at every level: the pause in force is any level's
	// (Resolve), and pausing is never blocked, whatever is locked above
	// (projects design, "Pausing is never blocked"): a lock only stops lower
	// levels from un-pausing. A value Mergepace can't read counts as paused.
	StartsPaused Setting = "starts_paused"
	// RepoFiles says for each kind of file a repository should have
	// (internal/repofiles) whether it is required, recommended or off
	// (projects design, "Files a repository should have"). The nearest
	// level wins for each kind, not for the whole list. Required is the
	// strictest, then recommended, then off; a kind or value Mergepace
	// can't read counts as required.
	RepoFiles Setting = "repo_files"
	// OneAtATime is routing.one_at_a_time ("One pull request at a time";
	// stats design, "Suggestions that act"): files or globs only one open
	// agent pull request at a time changes. A longer list is stricter: a
	// "stricter" lock lets lower levels only add, and a list Mergepace
	// can't read is refused rather than dropped for a shorter one from
	// above (fail closed).
	OneAtATime Setting = "routing.one_at_a_time"
	// FoldersFirst is routing.folders_first ("Folders with nothing open
	// first"; #6680): on, the default, is stricter; a value Mergepace can't
	// read is refused, never taken as off.
	FoldersFirst Setting = "routing.folders_first"
	// SkillsOnly is skills_only ("Only these skills"; projects design,
	// "Putting skills in place"): on, the worker starts an agent that can
	// limit skills with only the skills in force. Off, the default, is
	// looser, so on is stricter; a value Mergepace can't read is refused,
	// never taken as off.
	SkillsOnly Setting = "skills_only"
	// RerunFailedOnMain is ci.rerun_failed_on_main ("Run main's failed
	// jobs again once"; #29): off, the default, is stricter (the re-run
	// writes to the repository's CI); a value Mergepace can't read is
	// refused, never taken as on.
	RerunFailedOnMain Setting = "ci.rerun_failed_on_main"
	// AboutCode is prompts.about_code ("What agents know about your
	// code"; docs/design/prompts/README.md, part 2): on, the default (also
	// when no level sets it), builders and reviewers are told a few facts
	// about the repository's code. Off is stricter (agents are sent less):
	// a "stricter" lock lets lower levels only turn it off, and a value
	// Mergepace can't read is refused or counts as off, never as on.
	AboutCode Setting = "prompts.about_code"
	// SuggestionsApply is suggestions.apply ("Apply suggestions"; stats
	// design, "Suggestions that act"; learning design, "Settings"): ask (a
	// person decides each one), auto (Mergepace applies the suggestions
	// that are never looser, with a notice and Undo) or try (that, and
	// Mergepace tries changes inside SuggestionsRanges and keeps what
	// helps), strictest first: a "stricter" lock lets lower levels only
	// move towards ask. A value Mergepace can't read counts as ask (fail
	// closed), never as not set.
	SuggestionsApply Setting = "suggestions.apply"
	// SuggestionsRanges is suggestions.ranges ("How far each number may
	// move"; learning design, "Settings"): for each number a trial may
	// change, the fewest and the most it may use (config.TrialRanges). A
	// narrower range is stricter; a missing, unreadable or upside-down
	// range means that number isn't tried, never the range from above.
	SuggestionsRanges Setting = "suggestions.ranges"
)

// AgentRange is the agents at the same time setting: the fewest and the most
// are set together.
type AgentRange struct {
	Fewest int `json:"fewest"`
	Most   int `json:"most"`
}

// Detection is the setting that says which pull requests come from agents.
type Detection struct {
	BranchPrefixes []string `json:"branch_prefixes,omitempty"`
	Authors        []string `json:"authors,omitempty"`
}

// Def describes one setting: its name on screen, where it comes from today,
// the Go type of its value and its stricter direction, if it has one.
type Def struct {
	Setting Setting
	// Name is the setting's name on screen.
	Name string
	// Today says which field holds it before levels exist.
	Today string
	// StricterWay is the stricter direction in words; empty when the setting
	// has none, and then it can only be open or locked.
	StricterWay string
	// must says what the setting takes in one sentence, where its name and
	// allowed don't read as one (Must).
	must string
	// zero is a value of the setting's Go type.
	zero any
	// ok, if set, checks a value of the right type further.
	ok func(any) bool
	// strict, if set, is what Level.Validate checks on a value that is valid:
	// the limits of today's settings, by the same checks they use (nil when
	// ok already covers them).
	strict func(any) error
	// fix, if set, turns a value of the right type that ok refuses into the
	// nearest usable one, never looser (agents: {3, 2} becomes {2, 2}).
	// Resolve uses it so that a bad value isn't dropped for a looser one
	// from above.
	fix func(any) any
	// combine, if set, applies a floor (the value of a "stricter" level
	// above) to the value in force. Both have the setting's Go type (Resolve
	// only combines usable values); it never changes either. The merge rules
	// leave it nil: their floors are only recorded here, and each is decided
	// with its own facts (Effective.MergeSets, strict.go).
	combine func(floor, v any) any
	// unsetFloor, if set, is the floor of a "stricter" level when nothing at
	// or above it sets a value. Without it such a floor is skipped. Trusted
	// reviewer accounts use an empty list: a "stricter" level that trusts
	// nobody lets nobody be trusted below it (fail closed).
	unsetFloor any
	// refuse, if set, makes Resolve refuse a value that can't be used at any
	// level (not only at a locked one): dropping it would loosen the setting.
	refuse bool
	// why, if set, says in plain words what is wrong with a value of the
	// right type that ok refuses (nil when it is fine); Level.Validate gives
	// it instead of the general sentence.
	why func(any) error
	// allowed, if set, says in plain words what a valid value is ("a whole
	// number from 10 to 1440"); Level.Validate names it when a value is
	// out of range or of the wrong type.
	allowed string
	// layer, if set, makes the nearest level win for each entry of a map
	// instead of the whole value: it puts v (a level's value) over above
	// (the value from the levels above it, nil for none) and gives the
	// result. It never changes either.
	layer func(above, v any) any
	// sum, if set, makes the setting add up across levels instead of the
	// nearest winning (usage budgets, usage.go; rules for agents,
	// agentrules.go): the value in force is total of the levels that count
	// (the usage budgets when nil).
	sum   bool
	total func(ls []at) any
	// keepBelow, if set, keeps the values of a setting that adds up in force
	// below a locked level (also listed in Kept): a lock only stops new ones
	// (BelowLock). A value that can't be used is then refused at every level.
	keepBelow bool
	// named, if set, is Level.Validate's check of a value of the right type,
	// with the level's name (levelName), given in its own words.
	named func(name string, v any) error
	// anyOn, if set, makes a yes/no setting on when any level sets it on
	// (or sets a value that can't be used), whatever the locks: starting
	// agents paused, where paused wins and pausing is never blocked.
	anyOn bool
}

// CanBeStricter reports whether the setting has a stricter direction, so
// that a "stricter" lock is allowed on it.
func (d Def) CanBeStricter() bool { return d.StricterWay != "" }

// Type is the Go type of the setting's value.
func (d Def) Type() reflect.Type { return reflect.TypeOf(d.zero) }

// valid reports whether v is a usable value for the setting.
func (d Def) valid(v any) bool {
	if v == nil || reflect.TypeOf(v) != d.Type() {
		return false
	}
	return d.ok == nil || d.ok(v)
}

// usable is v as Resolve uses it: v itself when valid, else its fixed
// value when the setting has a fix and v has the right type; ok is false
// when neither can be used.
func (d Def) usable(v any) (any, bool) {
	if d.valid(v) {
		return v, true
	}
	if v == nil || d.fix == nil || reflect.TypeOf(v) != d.Type() {
		return nil, false
	}
	v = d.fix(v)
	return v, d.valid(v)
}

// viaSettings runs today's checks (settings.Settings.Validate) on a Settings
// that is valid except for what set changes, so a limit has one home. Text
// is checked as new text a repository saves (settings.Settings.NewHidden):
// no invisible fillers or line separators. This is the check of a value
// being set (Level.Validate); Resolve doesn't run it, so values saved
// before keep loading.
func viaSettings(set func(*settings.Settings)) error {
	st := settings.Settings{Label: "x", MinAgents: 1, MaxAgents: 1, TargetMergeHours: settings.MinMergeHours + 1,
		ClaimMinutes: settings.MinClaimMinutes}
	set(&st)
	if err := st.Validate(); err != nil {
		return err
	}
	return st.NewHidden(settings.Settings{})
}

// lowerWins is the Def of a whole-number setting where lower is stricter:
// lower levels can only lower it, a number out of range counts as the
// least, and one of another type is refused.
func lowerWins(s Setting, name, today string, lo, hi int) Def {
	return Def{Setting: s, Name: name, Today: today,
		StricterWay: "lower: repositories can only lower it", zero: 0,
		allowed: fmt.Sprintf("a whole number from %d to %d", lo, hi),
		ok: func(v any) bool {
			n := v.(int)
			return n >= lo && n <= hi
		},
		fix:     func(any) any { return lo },
		refuse:  true,
		combine: func(floor, v any) any { return min(floor.(int), v.(int)) }}
}

// defs are the settings, in the order of the design's table. To add one,
// add a Setting constant and an entry here.
var defs = append([]Def{
	{Setting: Label, Name: "Task label", Today: "Settings.Label", zero: "",
		allowed: "text",
		strict:  func(v any) error { return viaSettings(func(st *settings.Settings) { st.Label = v.(string) }) }},
	{Setting: Agents, Name: "Agents at the same time", Today: "Settings.MinAgents, Settings.MaxAgents",
		allowed:     "the fewest and the most agents at the same time, both whole numbers, with the most no lower than the fewest",
		StricterWay: "the most can only go down", zero: AgentRange{},
		ok: func(v any) bool {
			r := v.(AgentRange)
			return r.Fewest >= 0 && r.Most >= r.Fewest
		},
		strict: func(v any) error {
			r := v.(AgentRange)
			return viaSettings(func(st *settings.Settings) { st.MinAgents, st.MaxAgents = r.Fewest, r.Most })
		},
		fix: func(v any) any {
			r := v.(AgentRange)
			r.Most = max(r.Most, 0)
			r.Fewest = min(max(r.Fewest, 0), r.Most)
			return r
		},
		combine: func(floor, v any) any {
			f, r := floor.(AgentRange), v.(AgentRange)
			r.Most = min(r.Most, f.Most)
			r.Fewest = min(r.Fewest, r.Most)
			return r
		}},
	{Setting: ReviewParallel, Name: "Reviewers at once", Today: "Settings.ReviewParallel",
		StricterWay: "lower: repositories can only lower it", zero: 0,
		allowed: fmt.Sprintf("a whole number from %d to %d", settings.MinReviewParallel, settings.MaxReviewParallel),
		ok: func(v any) bool {
			n := v.(int)
			return n >= settings.MinReviewParallel && n <= settings.MaxReviewParallel
		},
		// A number out of range counts as the fewest, the strictest, never
		// as not set; one of another type can't be read, and Resolve
		// refuses it rather than use a looser one from above.
		fix:     func(any) any { return settings.MinReviewParallel },
		refuse:  true,
		combine: func(floor, v any) any { return min(floor.(int), v.(int)) }},
	lowerWins(MaxOpenTasks, "Most open tasks", "Settings.MaxOpenTasks", settings.MinMaxOpenTasks, settings.MaxMaxOpenTasks),
	lowerWins(MaxWaiting, "Most waiting workers", "Settings.MaxWaiting", settings.MinMaxWaiting, settings.MaxMaxWaiting),
	lowerWins(MaxOpenPerFolder, "Most open pull requests per folder", "Settings.MaxOpenPerFolder (pace.max_open_per_folder)", settings.MinMaxOpenPerFolder, settings.MaxMaxOpenPerFolder),
	{Setting: AimHours, Name: "Aim to merge within", Today: "Settings.TargetMergeHours", zero: float64(0),
		allowed: fmt.Sprintf("a number of hours from %g to %d", settings.MinMergeHours, settings.MaxMergeHours),
		ok: func(v any) bool {
			h := v.(float64)
			return h >= settings.MinMergeHours && h <= settings.MaxMergeHours && !math.IsNaN(h)
		}},
	{Setting: ClaimMinutes, Name: "Take a task back after", Today: "Settings.ClaimMinutes", zero: 0,
		allowed: fmt.Sprintf("a whole number of minutes from %d to %d", settings.MinClaimMinutes, settings.MaxClaimMinutes),
		must:    fmt.Sprintf("A claim lasts %d to %d minutes.", settings.MinClaimMinutes, settings.MaxClaimMinutes),
		ok: func(v any) bool {
			m := v.(int)
			return m >= settings.MinClaimMinutes && m <= settings.MaxClaimMinutes
		}},
	{Setting: Instructions, Name: "What agents are told with each task", Today: "Settings.Instructions", zero: "",
		allowed: "text without hidden characters",
		strict:  func(v any) error { return viaSettings(func(st *settings.Settings) { st.Instructions = v.(string) }) }},
	{Setting: Merge, Name: "Merge rules", Today: "Settings.Merge without Reviewers, the brake (MaxPerHour, StopAfterBreak, FreshBase), ApprovalCarriesOver and AutoRevert",
		allowed:     "the merge rules, as saved on the Merging page",
		StricterWay: "decided with every stricter set above; the strictest decision wins", zero: mergerule.Policy{},
		strict: func(v any) error { return v.(mergerule.Policy).Validate() }},
	{Setting: RiskyFiles, Name: "Risky files", Today: "the risky files list (\"Which files?\") of the merge rules",
		allowed:     "a list of file patterns",
		StricterWay: "more patterns: repositories can only add", zero: []string(nil),
		combine: func(floor, v any) any { return addFolded(floor.([]string), v.([]string)) }},
	{Setting: RiskyFoundOff, Name: "Found files not treated as risky", Today: "Settings.RiskyFoundOff",
		allowed:     "a short list of the files Mergepace found, written as shown",
		StricterWay: "fewer files: repositories can only turn fewer off", zero: []string(nil),
		ok: func(v any) bool { return settings.ValidFoundOff(v.([]string)) },
		// A list Mergepace can't read turns nothing off (the strictest),
		// never the list from above.
		fix:     func(any) any { return []string{} },
		combine: func(floor, v any) any { return intersect(floor.([]string), v.([]string)) },
		// A "stricter" level that turns nothing off lets nothing be turned
		// off below it.
		unsetFloor: []string{}},
	{Setting: Reviewers, Name: "Trusted reviewer accounts", Today: "Merge.Reviewers",
		allowed:     "a list of GitHub accounts",
		StricterWay: "fewer accounts: repositories can only remove", zero: []string(nil),
		combine:    func(floor, v any) any { return intersect(floor.([]string), v.([]string)) },
		unsetFloor: []string{}},
	{Setting: AgentDetection, Name: "Which pull requests come from agents", Today: "Agents.BranchPrefixes, Agents.Authors",
		allowed:     "a list of branch prefixes and a list of accounts",
		StricterWay: "more prefixes and accounts: repositories can only add", zero: Detection{},
		combine: func(floor, v any) any { return addDetection(floor.(Detection), v.(Detection)) },
		// The prefixes and accounts today's form refused (#1486).
		strict: func(v any) error {
			d := v.(Detection)
			return viaSettings(func(st *settings.Settings) { st.AgentBranchPrefixes, st.AgentAuthors = d.BranchPrefixes, d.Authors })
		}},
	{Setting: Mode, Name: "Mode", Today: "Settings.Mode",
		allowed:     "watch_only, hand_out_work or full",
		StricterWay: "Watch only, then Hand out work, then Full: repositories can only move towards Watch only", zero: "",
		ok: func(v any) bool { return slices.Contains(settings.Modes, v.(string)) },
		// A mode Mergepace can't read counts as Watch only, the strictest
		// (fail closed), never as not set.
		fix:     func(v any) any { return settings.CleanMode(v.(string)) },
		combine: func(floor, v any) any { return settings.StricterMode(floor.(string), v.(string)) }},
	{Setting: MaxPerHour, Name: "Merges per hour", Today: "Settings.Merge.MaxPerHour",
		StricterWay: "lower: repositories can only lower it", zero: 0,
		allowed: fmt.Sprintf("a whole number from 1 to %d", mergerule.MaxMaxPerHour),
		ok:      func(v any) bool { n := v.(int); return n >= 1 && n <= mergerule.MaxMaxPerHour },
		// A number out of range counts as 1, the strictest (as
		// mergerule.Policy.MergesPerHour reads it), never as not set.
		// That includes 0: in Settings.Merge.MaxPerHour 0 means "not
		// set" (the level above's value, else DefaultMaxPerHour), so a
		// level leaves the setting out instead of saving 0; a 0 that is
		// saved at a level anyway counts as 1 (TestBrake, "zero cap is
		// 1"), and Level.Validate refuses it.
		fix:     func(any) any { return 1 },
		combine: func(floor, v any) any { return min(floor.(int), v.(int)) }},
	{Setting: StopAfterBreak, Name: "Stop after a bad merge", Today: "Settings.Merge.StopAfterBreak",
		allowed:     "until_person, until_green or off",
		StricterWay: "until a person resumes, then until main is green, then don't stop: repositories can only move towards until a person resumes", zero: "",
		ok: func(v any) bool { return stopRank(v.(string)) >= 0 },
		// A choice Mergepace can't read counts as until_person, the
		// strictest (as mergerule.Policy.StopAfter reads it).
		fix: func(any) any { return mergerule.StopUntilPerson },
		combine: func(floor, v any) any {
			if stopRank(floor.(string)) > stopRank(v.(string)) {
				return floor
			}
			return v
		}},
	{Setting: FreshBase, Name: "Wait for a fresh base before merging", Today: "Settings.Merge.FreshBase",
		allowed:     "true or false",
		StricterWay: "on: repositories can only turn it on", zero: false,
		// Not set is on (mergerule.Policy.FreshBaseOn). A value that isn't
		// true or false is refused: dropping it could leave it off.
		refuse:  true,
		combine: func(floor, v any) any { return floor.(bool) || v.(bool) }},
	{Setting: ApprovalCarriesOver, Name: "An approval counts after main is merged in", Today: "Settings.Merge.ApprovalCarriesOver",
		allowed:     "true or false",
		StricterWay: "off: repositories can only turn it off", zero: false,
		// Not set is off (mergerule.Policy.CarryOn). A value that isn't
		// true or false is refused: the rules in force then count it as
		// off.
		refuse:  true,
		combine: func(floor, v any) any { return floor.(bool) && v.(bool) }},
	{Setting: AutoRevert, Name: "Undo the merge by itself", Today: "Settings.Merge.AutoRevert",
		allowed:     "true or false",
		StricterWay: "off: repositories can only turn it off", zero: false,
		// Not set is off (mergerule.Policy.AutoRevertOn). A value that
		// isn't true or false is refused: the rules in force then count
		// it as off.
		refuse:  true,
		combine: func(floor, v any) any { return floor.(bool) && v.(bool) }},
	{Setting: Train, Name: "Merge train", Today: "Settings.Train (merge.train)",
		allowed:     "auto or off",
		StricterWay: "off, then auto: repositories can only turn it off", zero: "",
		ok: func(v any) bool { return slices.Contains(trainLevels, v.(string)) },
		// A value Mergepace can't read counts as off, the strictest (as
		// config.Config.TrainOn reads it), never as not set.
		fix:     func(v any) any { return cleanTrain(v.(string)) },
		combine: func(floor, v any) any { return lowerRank(trainLevels, floor.(string), v.(string)) }},
	{Setting: TrainSize, Name: "Most pull requests in a train", Today: "Settings.TrainSize (merge.train_size)", zero: 0,
		allowed: fmt.Sprintf("a whole number from %d to %d", config.MinTrainSize, config.MaxTrainSize),
		ok:      func(v any) bool { return config.TrainSizeError(v.(int)) == nil && v.(int) != 0 },
		// 0 is "not set" in Settings.TrainSize: a level leaves the setting
		// out instead. A number out of range is refused, as config counts
		// the train off with it, never the level above's number.
		refuse: true},
	{Setting: TrainsAtOnce, Name: "Trains at once", Today: "Settings.TrainsAtOnce (merge.trains_at_once)",
		allowed:     fmt.Sprintf("auto or a whole number from 1 to %d", config.MaxTrainsAtOnce),
		StricterWay: "fewer: repositories can only run fewer at once", zero: "",
		ok: func(v any) bool { return slices.Contains(config.TrainsAtOnceValues, v.(string)) },
		// A value Mergepace can't read counts as 1, the strictest, never as
		// not set.
		fix:     func(v any) any { return cleanTrainsAtOnce(v.(string)) },
		combine: func(floor, v any) any { return lowerRank(config.TrainsAtOnceValues, floor.(string), v.(string)) }},
	{Setting: TrustedStatuses, Name: "Trusted CI statuses", Today: "Settings.TrustedStatuses (ci.trusted_statuses)",
		allowed:     fmt.Sprintf("a list of at most %d statuses, each with its name and the account that posts it", config.MaxTrustedStatuses),
		StricterWay: "fewer statuses: repositories can only remove", zero: []config.TrustedStatus(nil),
		ok:  func(v any) bool { return config.TrustedStatusesError(v.([]config.TrustedStatus)) == nil },
		why: func(v any) error { return config.TrustedStatusesError(v.([]config.TrustedStatus)) },
		// A list Mergepace can't read trusts no status, the strictest.
		fix: func(any) any { return []config.TrustedStatus{} },
		combine: func(floor, v any) any {
			return config.NarrowTrustedStatuses(floor.([]config.TrustedStatus), v.([]config.TrustedStatus))
		},
		// A "stricter" level that trusts no status lets none be trusted
		// below it.
		unsetFloor: []config.TrustedStatus{}},
	{Setting: PRChecklist, Name: "Pull request checklist", Today: "Settings.PRChecklist (pr_checklist)",
		allowed: fmt.Sprintf("the checklist's lines (enabled, tests, docs, change_note: true or false) and its file pattern lists (code_files, test_files, docs_files, change_note_files: at most %d patterns each)", prchecks.MaxPatterns),
		zero:    prchecks.Settings{},
		ok:      func(v any) bool { return v.(prchecks.Settings).Problem() == nil },
		why:     func(v any) error { return v.(prchecks.Settings).Problem() },
		// A list Mergepace can't read counts as the default (follows the
		// level above), never as matching nothing.
		fix: func(v any) any { return v.(prchecks.Settings).Clean() },
		// Each field from the nearest level that sets it.
		layer: func(above, v any) any {
			a, _ := above.(prchecks.Settings)
			return a.Over(v.(prchecks.Settings))
		}},
	// A value Mergepace can't read counts as off, the strictest (as
	// config.Config.PlannerLevel reads it), never as not set.
	rankedDef(Planner, "Planner agent", "Settings.Planner", "off, questions, questions_and_plans or all", "off, then questions, then questions and plans, then all: repositories can only move towards off", config.PlannerLevels, config.CleanPlanner),
	{Setting: PlannerSkipLimit, Name: "Planner skip limit", Today: "Settings.PlannerSkipLimit",
		StricterWay: "fewer skips: repositories can only lower it, and can't turn it off while a level above has it on", zero: 0,
		allowed: fmt.Sprintf("a whole number of skips in 24 hours from %d (off) to %d", config.MinPlannerSkipLimit, config.MaxPlannerSkipLimit),
		ok: func(v any) bool {
			n := v.(int)
			return n >= config.MinPlannerSkipLimit && n <= config.MaxPlannerSkipLimit
		},
		// A number Mergepace can't read counts as the default, never as off.
		fix:        func(any) any { return config.DefaultPlannerSkipLimit },
		combine:    func(floor, v any) any { return lowerSkipLimit(floor.(int), v.(int)) },
		unsetFloor: config.DefaultPlannerSkipLimit},
	// A value Mergepace can't read counts as off, the strictest (as
	// config.Config.ImproverLevel reads it), never as not set.
	rankedDef(Improver, "Improver agent", "Settings.Improver", "off, daily or every_6h", "off, then once a day, then every 6 hours: repositories can only move towards off", config.ImproverLevels, config.CleanImprover),
	// A value Mergepace can't read counts as off, the strictest (as
	// config.Config.QALevel reads it), never as not set.
	rankedDef(QA, "QA tester", "qa in the server's .mergepace.yml", "off, after_deploy or daily", "off, then after a deploy, then once a day: repositories can only move towards off", config.QALevels, config.CleanQA),
	{Setting: QAURL, Name: "QA tester's app address", Today: "qa_url in the server's .mergepace.yml", zero: "",
		allowed: "an https:// address, or empty for the address of your deploys",
		ok:      func(v any) bool { return config.QAURLError(v.(string)) == nil },
		why:     func(v any) error { return config.QAURLError(v.(string)) }},
	// A value Mergepace can't read counts as off, the strictest (as
	// config.Config.SecurityLevel reads it), never as not set.
	rankedDef(Security, "Security check after merging", "security in the server's .mergepace.yml", "off, weekly or risky_merges", "off, then once a week, then after risky merges: repositories can only move towards off", config.SecurityLevels, config.CleanSecurity),
	// A value Mergepace can't read counts as off, the strictest (as
	// config.Config.TriageLevel reads it), never as not set.
	rankedDef(Triage, "Triage agent", "triage in the server's .mergepace.yml", "off or on", "off, then on: repositories can only turn it off", config.TriageLevels, config.CleanTriage),
	// A value Mergepace can't read counts as ask, the strictest (as
	// config.Config.IdeasLevel reads it), never as not set.
	rankedDef(Ideas, "Improvement ideas", "Settings.Ideas", "ask or decide", "ask, then decide: repositories can only move towards ask", config.IdeasLevels, config.CleanIdeas),
	{Setting: StartBudget, Name: "Agent starts a day", Today: "Settings.DailyStarts (pace.daily_starts)",
		StricterWay: "lower: repositories can only lower it", zero: 0,
		allowed: "a whole number from 1 to " + wording.Thousands(settings.MaxDailyStarts),
		ok:      func(v any) bool { n := v.(int); return n >= 1 && n <= settings.MaxDailyStarts },
		// A number out of range counts as 1, the strictest, never as not
		// set (0 in Settings.DailyStarts means "the server's": a level
		// leaves the setting out instead). One of another type can't be
		// read, and Resolve refuses it.
		fix:     func(any) any { return 1 },
		refuse:  true,
		combine: func(floor, v any) any { return min(floor.(int), v.(int)) }},
	{Setting: StartsPaused, Name: "Starting agents paused", Today: "Settings.StartsPaused",
		allowed:     "true or false",
		StricterWay: "paused: repositories can only pause", zero: false,
		combine: func(floor, v any) any { return floor.(bool) || v.(bool) },
		anyOn:   true},
	{Setting: RepoFiles, Name: "Repository files", Today: "repo_files in the server's .mergepace.yml",
		allowed:     "a list of repository file kinds, each set to required, recommended or off",
		StricterWay: "required, then recommended, then off: repositories can only move towards required",
		zero:        map[string]string(nil),
		ok:          repoFilesOK, why: repoFilesWhy, fix: repoFilesFix, refuse: true,
		layer: repoFilesLayer, combine: repoFilesCombine},
	{Setting: OneAtATime, Name: "One pull request at a time", Today: "routing.one_at_a_time in the server's .mergepace.yml",
		StricterWay: "more files: repositories can only add", zero: []string(nil),
		allowed: fmt.Sprintf("a list of at most %d files or globs", config.MaxOneAtATime),
		ok:      func(v any) bool { return config.OneAtATimeError(v.([]string)) == nil },
		why:     func(v any) error { return config.OneAtATimeError(v.([]string)) },
		refuse:  true,
		combine: func(floor, v any) any { return addExact(floor.([]string), v.([]string)) }},
	{Setting: FoldersFirst, Name: "Folders with nothing open first", Today: "routing.folders_first in the server's .mergepace.yml",
		allowed:     "true or false",
		StricterWay: "on: repositories can only turn it on", zero: false,
		// Not set is on (config.Config.FoldersFirstOn). A value that isn't
		// true or false is refused: dropping it could leave it off.
		refuse:  true,
		combine: func(floor, v any) any { return floor.(bool) || v.(bool) }},
	{Setting: SkillsOnly, Name: "Only these skills", Today: "skills_only in the server's .mergepace.yml",
		allowed:     "true or false",
		StricterWay: "on: repositories can only turn it on", zero: false,
		// Not set is off. A value that isn't true or false is refused:
		// dropping it could leave it off.
		refuse:  true,
		combine: func(floor, v any) any { return floor.(bool) || v.(bool) }},
	{Setting: RerunFailedOnMain, Name: "Run main's failed jobs again once", Today: "ci.rerun_failed_on_main in the server's .mergepace.yml",
		allowed:     "true or false",
		StricterWay: "off: repositories can only turn it off", zero: false,
		// Not set is off (config.Config.CI.RerunFailedOnMain). A value that
		// isn't true or false is refused: dropping it could leave it on.
		refuse:  true,
		combine: func(floor, v any) any { return floor.(bool) && v.(bool) }},
	aboutCodeDef(),
	// A value Mergepace can't read counts as ask, the strictest (as
	// config.Config.SuggestionsApply reads it), never as not set.
	rankedDef(SuggestionsApply, "Apply suggestions", "suggestions.apply in the server's .mergepace.yml", "ask, auto or try", "ask, then auto, then try: repositories can only move towards ask", config.SuggestionsLevels, config.CleanSuggestions),
	{Setting: SuggestionsRanges, Name: "How far each number may move", Today: "suggestions.ranges in the server's .mergepace.yml",
		allowed:     fmt.Sprintf("for reviewers at once (up to %d), the most agents at once (up to %d) and the most open pull requests per folder (up to %d), the fewest and the most a trial may use, from 1 up, with the most no lower than the fewest", config.MaxTrialReviewParallel, config.MaxTrialAgents, config.MaxMaxOpenPerFolder),
		StricterWay: "narrower: repositories can only narrow each range", zero: config.TrialRanges{},
		ok: func(v any) bool { r := v.(config.TrialRanges); return r == r.Usable() },
		// A range Mergepace can't read, or one upside down, means that
		// number isn't tried (the strictest), never the range from above.
		fix:     func(v any) any { return v.(config.TrialRanges).Usable() },
		combine: func(floor, v any) any { return v.(config.TrialRanges).Narrow(floor.(config.TrialRanges)) },
		// A "stricter" level that sets no range lets no number be tried
		// below it.
		unsetFloor: config.TrialRanges{}},
	{Setting: BranchName, Name: "Branch name", Today: "Agents.BranchName", zero: "",
		allowed: "a branch name pattern Mergepace can read",
		ok:      func(v any) bool { return config.BranchNameError(v.(string)) == nil },
		why:     func(v any) error { return config.BranchNameError(v.(string)) },
		fix:     func(any) any { return config.DefaultBranchName }},
	{Setting: BranchTypes, Name: "Branch types", Today: "Agents.BranchTypes", zero: map[string]string(nil),
		allowed: "a list of branch types, each with its prefix",
		ok:      func(v any) bool { return config.BranchTypesError(v.(map[string]string)) == nil },
		why:     func(v any) error { return config.BranchTypesError(v.(map[string]string)) },
		fix:     func(v any) any { return config.CleanBranchTypes(v.(map[string]string)) }},
}, append(usageDefs, append(rulesDefs, append(recoveryDefs, append(appErrorsDefs, append(plannerTasksDefs, append(mustReadDefs, append(saveWorkDefs, kindsDefs...)...)...)...)...)...)...)...)

// aboutCodeDef is AboutCode's Def: on or off, off the stricter. A value of
// another type is refused rather than dropped for a looser one from above.
func aboutCodeDef() Def {
	d := rankedDef(AboutCode, "What agents know about your code", "prompts.about_code in the server's .mergepace.yml", "on or off",
		"off, then on: repositories can only turn it off", config.AboutCodeChoices, config.CleanAboutCode)
	d.refuse = true
	return d
}

// AboutCodeOn reports whether builders and reviewers of a repository are
// told about its code, eff its settings in force and cfg its config (the
// server file's prompts.about_code, when no level sets it). Not set is on;
// a value Mergepace can't read is off.
func AboutCodeOn(eff Effective, cfg config.Config) bool {
	if r := eff.Get(AboutCode); r.Set {
		v, ok := r.Value.(string)
		return ok && config.CleanAboutCode(v) == config.AboutCodeOn
	}
	return cfg.AboutCodeIn()
}

// trainLevels are merge.train's values, the strictest first.
var trainLevels = []string{config.TrainOff, config.TrainAuto}

// cleanTrain is a merge.train value as config reads it (case and spaces
// ignored); anything else is off (fail closed).
func cleanTrain(v string) string {
	if v = strings.ToLower(strings.TrimSpace(v)); slices.Contains(trainLevels, v) {
		return v
	}
	return config.TrainOff
}

// cleanTrainsAtOnce is a merge.trains_at_once value as config reads it
// (case and spaces ignored); anything else is "1" (fail closed).
func cleanTrainsAtOnce(v string) string {
	if v = strings.ToLower(strings.TrimSpace(v)); slices.Contains(config.TrainsAtOnceValues, v) {
		return v
	}
	return "1"
}

// lowerRank is whichever of a and b comes first in order (strictest first).
// Both are values of order: Resolve only combines usable values.
func lowerRank(order []string, a, b string) string {
	if slices.Index(order, a) < slices.Index(order, b) {
		return a
	}
	return b
}

// stopRank orders the choices of merge.stop_after_break, higher is
// stricter; -1 for a value that isn't one.
func stopRank(v string) int {
	return slices.Index([]string{mergerule.StopOff, mergerule.StopUntilGreen, mergerule.StopUntilPerson}, v)
}

// Defs lists every setting, in the order of the design's table.
func Defs() []Def { return append([]Def(nil), defs...) }

// Must says what the setting takes, for a person who gave it something else:
// "Reviewers at once must be a whole number from 1 to 20."
func (d Def) Must() string {
	if d.must != "" {
		return d.must
	}
	return d.Name + " must be " + d.allowed + "."
}

// Lookup finds a setting's description.
func Lookup(s Setting) (Def, bool) {
	for _, d := range defs {
		if d.Setting == s {
			return d, true
		}
	}
	return Def{}, false
}

// Entry is one setting at one level. A nil Value means "not set": the level
// follows the one above. Lock binds the levels below.
//
// Value holds the setting's Go type (Def.Type). Decoding JSON straight into
// an Entry gives maps and float64s, which can't be used: decode each value
// into its Def.Type() instead.
type Entry struct {
	Value any  `json:"value,omitempty"`
	Lock  Lock `json:"lock,omitempty"`
	// Workspace is, at a repository only, the value and lock the workspace
	// set on it, kept next to the repository's own (workspace.go); nil when
	// it set none.
	Workspace *FromWorkspace `json:"workspace,omitempty"`
	// copiedFrom is, on the level of the values the workspace set
	// (setByWorkspace), the project the value was copied from (namedFrom).
	copiedFrom *Ref
}

// IsSet reports whether the level sets its own value.
func (e Entry) IsSet() bool { return e.Value != nil }

// Level is one level and what it says about each setting. A setting missing
// from Settings is not set and open.
type Level struct {
	Ref      Ref               `json:"ref"`
	Settings map[Setting]Entry `json:"settings,omitempty"`
}

// Chain is a repository's levels below the server. A nil level is missing
// (an organization that was deleted) and resolves as if it set nothing.
// The values the workspace set on the repository are in Repo's entries
// (Entry.Workspace); Resolve walks them between the organization and the
// repository (workspace.go).
type Chain struct {
	Org  *Level
	Repo *Level
}

// Validate says what is wrong with a level: an unknown setting, an unknown
// lock, "stricter" on a setting with no stricter direction, a lock at a
// repository (it has no levels below), or a value of the wrong type or out
// of range, as today's settings are (agents from 1 to settings.MaxAgents, a
// label and instructions within their limits, a merge value that passes
// mergerule.Policy.Validate). It checks the settings in name order, so the same level always
// gives the same message.
func (l Level) Validate() error {
	names := make([]Setting, 0, len(l.Settings))
	for s := range l.Settings {
		names = append(names, s)
	}
	sort.Slice(names, func(i, j int) bool { return names[i] < names[j] })
	for _, s := range names {
		e := l.Settings[s]
		d, ok := Lookup(s)
		if !ok {
			return fmt.Errorf("Unknown setting %q at %s. Known settings: %s.", s, where(l.Ref), known())
		}
		switch e.Lock {
		case "", Open, Locked:
		case Stricter:
			if !d.CanBeStricter() {
				return fmt.Errorf("%s at %s can be open or locked: it has no stricter direction.", s, where(l.Ref))
			}
		default:
			return fmt.Errorf("The lock on %s at %s must be open, locked or stricter, not %q.", s, where(l.Ref), e.Lock)
		}
		if l.Ref.Kind == Repo && e.Lock != "" && e.Lock != Open {
			return fmt.Errorf("%s at %s can't be locked: a repository has no levels below it. Leave it open.", s, where(l.Ref))
		}
		if e.IsSet() && d.named != nil && reflect.TypeOf(e.Value) == d.Type() {
			if err := d.named(levelName(l.Ref), e.Value); err != nil {
				return err
			}
		}
		if e.IsSet() && d.why != nil && reflect.TypeOf(e.Value) == d.Type() {
			if err := d.why(e.Value); err != nil {
				return fmt.Errorf("%s can't be saved: %s", d.Name, err.Error())
			}
		}
		if e.IsSet() && !d.valid(e.Value) {
			return errors.New(d.Must())
		}
		if e.IsSet() && d.strict != nil {
			if err := d.strict(e.Value); err != nil {
				return fmt.Errorf("%s can't be saved: %s Set it again.", d.Name, err.Error())
			}
		}
	}
	if err := checkWorkspaceValues(l); err != nil {
		return err
	}
	if err := checkPrincipleReferences(l); err != nil {
		return err
	}
	return checkRunUsage(l)
}

// Validate checks every level of the chain, and that each sits in its place.
func (c Chain) Validate(server Level) error {
	for _, x := range []struct {
		l    *Level
		kind Kind
	}{{&server, Server}, {c.Org, Org}, {c.Repo, Repo}} {
		if x.l == nil {
			continue
		}
		if x.l.Ref.Kind != x.kind {
			return fmt.Errorf("A %s level is in the %s place. Build the chain from the server down: workspace, repository.", x.l.Ref.Kind, x.kind)
		}
		if err := x.l.Validate(); err != nil {
			return err
		}
	}
	if err := checkKindsChain(c, server); err != nil {
		return err
	}
	return checkRunUsageChain(c, server)
}

func where(r Ref) string {
	if r.Kind == Server {
		return "the server"
	}
	return fmt.Sprintf("%s %s", r.Kind, r.Name)
}

func known() string {
	s := ""
	for i, d := range defs {
		if i > 0 {
			s += ", "
		}
		s += string(d.Setting)
	}
	return s
}

// Held is a value at one level: a floor above the value in force, or a
// value kept below a lock.
type Held struct {
	Level Ref `json:"level"`
	Value any `json:"value"`
	// Unusable is true for a value kept below a lock that can't be used
	// (the wrong type or out of range), so a screen can say "can't be used".
	// It is only ever set in Resolved.Kept.
	Unusable bool `json:"unusable,omitempty"`
}

// Resolved is one setting's value in force for a repository.
type Resolved struct {
	Setting Setting `json:"setting"`
	// Set is false when no level sets the setting, the server included.
	Set bool `json:"set"`
	// Value is the value in force, with the floors applied: the most agents
	// (the lowest wins), risky files (added), trusted reviewer accounts
	// (intersected) and agent detection (added). For the merge rules it is
	// the set in force alone: its floors are in Floors and in
	// Effective.MergeSets, each decided with its own facts.
	Value any `json:"value,omitempty"`
	// From is the level whose value is in force.
	From Ref `json:"from"`
	// LockedBy is the highest level that locks the setting, if any.
	LockedBy *Ref `json:"locked_by,omitempty"`
	// FromLock is Stricter when From locks the setting "only stricter" (a
	// full lock is LockedBy), so it holds its own value against looser ones
	// below it; "" otherwise.
	FromLock Lock `json:"from_lock,omitempty"`
	// Floors are the values of every "stricter" level above From, top first.
	Floors []Held `json:"floors,omitempty"`
	// Kept are the values set below LockedBy: kept, but they don't apply
	// while it locks the setting. Top first. Each is shown as saved (agents
	// {3, 2} stays {3, 2}, not the fixed {2, 2}); one that can't be used is
	// listed too, marked Unusable.
	Kept []Held `json:"kept,omitempty"`
}

// Effective is every setting in force for one repository.
type Effective struct {
	Settings map[Setting]Resolved `json:"settings"`
	// MergeSets are the merge-rule sets a pull request is decided with: every
	// set locked "only stricter" above the set in force, top first, then the
	// set in force, each with its own facts (strict.go). Empty when no level
	// sets merge rules.
	MergeSets []MergeSet `json:"merge_sets,omitempty"`
}

// Get is one setting in force.
func (e Effective) Get(s Setting) Resolved { return e.Settings[s] }

// Resolve works out each setting in force for a repository from its chain
// and the server:
//  1. the highest locked level wins (LockedBy);
//  2. otherwise the nearest set value: repository, the values the
//     workspace set on it (Entry.Workspace), organization, server;
//  3. every "stricter" level above From (the level whose value is in force)
//     is recorded in Floors and combined: the lowest most agents, risky
//     files and agent detection added, trusted reviewers intersected; the
//     merge rules are listed in MergeSets, each set with its own facts.
//
// When the input is off it never loosens a lock:
//   - an unknown lock, or "stricter" on a setting with no stricter
//     direction, counts as locked;
//   - a lock at a level that doesn't set the value locks (or floors with) the
//     value in force there;
//   - a lock at the repository is ignored: it has no levels below;
//   - an agents value out of order is fixed to the nearest usable one, never
//     looser ({3, 2} is used as {2, 2});
//   - any other value that can't be used counts as not set at an open level
//     (or below a locked one, where it would only be kept), but at a locked
//     or "stricter" level that binds Resolve refuses: it returns an error and
//     no Effective, so callers can't fall back to a looser value;
//   - a yes/no setting where on wins (starting agents paused) is on when
//     any level sets it on, or sets a value that can't be used, below a
//     lock too: a lock there only stops lower levels turning it off;
//   - Resolve also refuses when a locked or "stricter" level without its own
//     value would get it from above past such a dropped value (the value it
//     would lock or floor with is the dropped one, not an older one higher
//     up). The error names the level whose value can't be used.
//
// A value the workspace set on the repository is walked as a level of its
// own between the organization and the repository (walk), named after the
// organization: a setter Mergepace doesn't know counts as locked there.
//
// The levels' places come from the chain's fields (Org, Repo), not
// from Ref.Kind; Chain.Validate checks that they agree.
//
// Run Chain.Validate to report such input when it is saved. Effective shares
// values with the chain: don't change them.
func Resolve(chain Chain, server Level) (Effective, error) {
	top := walk(chain, &server)
	eff := Effective{Settings: make(map[Setting]Resolved, len(defs))}
	var errs []error
	var merge place
	for _, d := range defs {
		r, pl, err := resolve(d, top)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		eff.Settings[d.Setting] = r
		if d.Setting == Merge {
			merge = pl
		}
	}
	if len(errs) > 0 {
		return Effective{}, errors.Join(errs...)
	}
	sets, err := mergeSets(top, eff, merge)
	if err != nil {
		return Effective{}, err
	}
	eff.MergeSets = sets
	return eff, nil
}

// place says where a resolved setting's rules come from, as indexes in the
// levels Resolve walks (server 0, organization 1, then the values
// the workspace set on the repository when it has any, then the repository).
type place struct {
	// inForce is the level whose rules decide (LockedBy, else From); -1 when
	// the setting is set nowhere.
	inForce int
	// floors are the "stricter" levels above From that gave a floor, top
	// first, as in Resolved.Floors.
	floors []int
	// between are the "stricter" levels below From and above a lock without
	// its own value (inForce), top first. Their value is From's, so they
	// aren't in Resolved.Floors, but the merge rules decide them with their
	// own facts.
	between []int
}

// at is a level's entry for a setting, with locks normalized, agents values
// fixed and values that can't be used (at an open level) dropped.
type at struct {
	ref   Ref
	pos   int // index in the levels walked
	value any
	set   bool
	lock  Lock
	// dropped is true when the level sets a value that can't be used (only
	// possible at an open level).
	dropped bool
	// saved is the value as the level has it, before fixing.
	saved any
}

func resolve(d Def, top []*Level) (Resolved, place, error) {
	pl := place{inForce: -1}
	var ls []at // present levels, top first
	// underLock is true once a level above locks the setting: the locks and
	// values below it are only kept, so a bad one there can't loosen anything.
	underLock := false
	for i, l := range top {
		if l == nil {
			continue
		}
		e := l.Settings[d.Setting]
		a := at{ref: namedFrom(d, l, e), pos: i, lock: e.Lock}
		switch {
		case i == len(top)-1: // the repository: nothing below to lock
			a.lock = Open
		case a.lock == "" || a.lock == Open:
			a.lock = Open
		case a.lock == Stricter && d.CanBeStricter():
		default:
			a.lock = Locked
		}
		if e.IsSet() {
			v, ok := d.usable(e.Value)
			if !ok && d.keepBelow {
				// In force at every level, below a lock too: dropping it
				// would send less.
				return Resolved{}, place{}, fmt.Errorf("%s at %s has a value that can't be used, so Mergepace won't apply it (fewer of them would be sent). Set it again at %s.",
					d.Name, where(l.Ref), where(l.Ref))
			}
			if !ok && a.lock == Open && d.refuse && !underLock {
				return Resolved{}, place{}, fmt.Errorf("%s at %s has a value that can't be used, so Mergepace won't apply it (a looser value could take its place). Set it again at %s.",
					d.Name, where(l.Ref), where(l.Ref))
			}
			if !ok && a.lock != Open && !underLock {
				return Resolved{}, place{}, fmt.Errorf("%s at %s is %s, but its value can't be used, so Mergepace won't apply it. Set it again at %s.",
					d.Setting, where(l.Ref), a.lock.words(), where(l.Ref))
			}
			a.value, a.set, a.dropped, a.saved = v, ok, !ok, e.Value
		}
		if !a.set && a.lock != Open && !underLock {
			// A lock without its own value locks (or floors with) the value
			// in force at its level. If a value that can't be used was
			// dropped on the way up, that would be an older, looser one.
			if b := droppedAbove(ls); b >= 0 {
				return Resolved{}, place{}, fmt.Errorf("%s at %s is %s without a value of its own, and the value it gets from %s can't be used, so Mergepace won't apply a looser one from higher up. Set it again at %s.",
					d.Setting, where(l.Ref), a.lock.words(), where(ls[b].ref), where(ls[b].ref))
			}
		}
		ls = append(ls, a)
		underLock = underLock || a.lock == Locked
	}

	r := Resolved{Setting: d.Setting}
	if d.anyOn && nearest(ls) < 0 {
		// Nothing usable set anywhere: only a dropped value can pause.
		onAt(&r, ls)
		if r.Set {
			return r, pl, nil
		}
	}
	inForce := -1 // index in ls of the level whose rules (lock or value) decide
	for i, a := range ls {
		if a.lock == Locked {
			ref := a.ref
			r.LockedBy, inForce = &ref, i
			break
		}
	}
	if inForce < 0 {
		inForce = nearest(ls)
	}
	if inForce < 0 {
		return r, pl, nil // set nowhere
	}
	pl.inForce = ls[inForce].pos
	// The value in force is the nearest set at or above inForce (a lock
	// without its own value locks the one it gets from above).
	from := nearest(ls[:inForce+1])
	if from >= 0 {
		r.Set, r.Value, r.From = true, layered(d, ls[:from+1]), ls[from].ref
		if ls[from].lock == Stricter {
			r.FromLock = Stricter
		}
	}
	if from >= 0 && from < inForce {
		for _, a := range ls[from+1 : inForce] {
			if a.lock == Stricter {
				pl.between = append(pl.between, a.pos)
			}
		}
	}
	if r.LockedBy != nil {
		for _, a := range ls[inForce+1:] {
			if a.set || a.dropped {
				r.Kept = append(r.Kept, Held{Level: a.ref, Value: a.saved, Unusable: a.dropped})
			}
		}
	}
	if d.anyOn {
		// On wins at every level, below a lock too; no floors.
		onAt(&r, ls)
		return r, pl, nil
	}
	if d.sum {
		// The settings that add up: every level's value at or above the
		// lock counts (below it too, for those that keep them), and lower
		// levels' stricter locks are no floors.
		counted := ls[:inForce+1]
		if d.keepBelow {
			counted = ls
		}
		n := nearest(counted)
		if n < 0 {
			return r, pl, nil // locked, with nothing set that counts
		}
		r.Set, r.From = true, ls[n].ref
		if d.total != nil {
			r.Value = d.total(counted)
		} else {
			r.Value = sumBudgets(counted)
		}
		r.Floors, pl.floors = nil, nil
		return r, pl, nil
	}
	if !r.Set {
		return r, pl, nil // locked, with nothing set at or above the lock
	}
	// Floors are the "stricter" levels above From. Those between From and a
	// lock without its own value would only repeat From's value.
	for i, a := range ls[:from] {
		if a.lock != Stricter {
			continue
		}
		// A floor without its own value is the value in force at its level.
		var floor any
		if j := nearest(ls[:i+1]); j >= 0 {
			floor = layered(d, ls[:j+1])
		} else if d.unsetFloor != nil {
			floor = d.unsetFloor
		} else {
			continue
		}
		r.Floors = append(r.Floors, Held{Level: a.ref, Value: floor})
		pl.floors = append(pl.floors, a.pos)
		if d.combine != nil {
			r.Value = d.combine(floor, r.Value)
		}
	}
	return r, pl, nil
}

// onAt turns r, a yes/no setting where on wins at every level (Def.anyOn),
// on when any level in ls sets it on or sets a value that can't be used
// (counted as on: the strictest), even one below a lock: a lock only stops
// lower levels turning it off. From is then the highest such level. r is
// left as it is when none does.
func onAt(r *Resolved, ls []at) {
	for _, a := range ls {
		if on, _ := a.value.(bool); a.set && on || a.dropped {
			r.Set, r.Value, r.From = true, true, a.ref
			return
		}
	}
}

// droppedAbove is the index of the lowest level in ls whose value was
// dropped, when no level below it sets one; else -1. It is the value a level
// under ls would have got from above, had it been usable.
func droppedAbove(ls []at) int {
	for i := len(ls) - 1; i >= 0; i-- {
		switch {
		case ls[i].set:
			return -1
		case ls[i].dropped:
			return i
		}
	}
	return -1
}

// layered is the value in force at the last level of ls, which sets one:
// its own, or for a setting that layers (Def.layer) its own over the values
// of the levels above it, entry by entry.
func layered(d Def, ls []at) any {
	last := ls[len(ls)-1].value
	if d.layer == nil {
		return last
	}
	var v any
	for _, a := range ls {
		if a.set {
			v = d.layer(v, a.value)
		}
	}
	return v
}

// nearest is the index of the lowest level in ls that sets a value, or -1.
func nearest(ls []at) int {
	for i := len(ls) - 1; i >= 0; i-- {
		if ls[i].set {
			return i
		}
	}
	return -1
}
