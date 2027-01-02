// Package mergerule decides whether a pull request may be merged, and by
// whom: an agent on its own, after a reviewer agent approves, after people
// approve, or not at all.
//
// A policy is an ordered list of rules. Each rule has conditions (files
// touched, size, labels, CI, security alerts, who opened it) and one
// outcome. The first rule whose conditions all hold decides; when none
// does, the policy's default outcome applies. Presets give a starting
// point that can then be changed rule by rule.
package mergerule

import (
	"fmt"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/match"
	"github.com/mergepace/mergepace/internal/wording"
)

// Outcome kinds.
const (
	AgentMerges   = "agent_merges"   // the agent may merge once the conditions hold
	ReviewerAgent = "reviewer_agent" // a reviewer agent must approve this commit first
	People        = "people"         // this many people must approve this commit first
	Never         = "never"          // nobody merges through Mergepace's check
)

// CI and alert conditions.
const (
	Any        = ""
	Passing    = "passing"     // every check on the commit finished well
	NotPassing = "not_passing" // a check failed or is still running
	NoAlerts   = "none"        // no open security alerts
	HasAlerts  = "some"        // at least one open security alert
	ByAgent    = "agent"
	ByPerson   = "person"
)

// Limits on a policy, so a form can't grow without end.
const (
	MaxRules     = 30
	MaxPatterns  = 150
	MaxPattern   = 200
	MaxLabels    = 20
	MaxLabel     = 50
	MaxPeople    = 10
	MaxReviewers = 5
	MaxRuleName  = 80
	maxLineLimit = 1_000_000
)

// RiskyMarker, written as a pattern in a rule's "touches" list, means the
// risky-files list in force for that set of rules (docs/design/projects,
// "The settings"): the list given with the facts (Facts.RiskyFiles), or
// Sensitive when none is given. It never means "matches nothing". It is the
// only pattern that may start with "@", and only "touches" may hold it.
const RiskyMarker = "@risky"

// Outcome is what a matching rule requires.
type Outcome struct {
	Kind   string `json:"kind" yaml:"kind"`
	People int    `json:"people,omitempty" yaml:"people,omitempty"` // for People: how many approvals
	// Reviewers, for ReviewerAgent: how many different reviewer agents must
	// approve. 0 means 1 (the rules saved before there was a count).
	Reviewers int `json:"reviewers,omitempty" yaml:"reviewers,omitempty"`
}

// ReviewersNeeded is how many different reviewer agents must approve, for a
// ReviewerAgent outcome (0 for the others).
func (o Outcome) ReviewersNeeded() int {
	if o.Kind != ReviewerAgent {
		return 0
	}
	return max(o.Reviewers, 1)
}

// PeopleNeeded is how many people must approve, for a People outcome (0
// for the others): at least 1, so a People outcome saved without a number
// (only Validate refuses one) never lets a commit merge unapproved.
func (o Outcome) PeopleNeeded() int {
	if o.Kind != People {
		return 0
	}
	return max(o.People, 1)
}

// MostReviewers is the largest number of reviewer agents any of p's
// outcomes asks for (at least 1), so approvals can stop being counted there.
func (p Policy) MostReviewers() int {
	n := max(p.Default.ReviewersNeeded(), 1)
	for _, r := range p.Rules {
		n = max(n, r.Then.ReviewersNeeded())
	}
	return n
}

// Cond are a rule's conditions; empty ones always hold, and all set ones
// must hold.
type Cond struct {
	Touches  []string `json:"touches,omitempty" yaml:"touches,omitempty"`     // some changed file matches one of these
	OnlyIn   []string `json:"only_in,omitempty" yaml:"only_in,omitempty"`     // every changed file matches one of these
	MaxLines int      `json:"max_lines,omitempty" yaml:"max_lines,omitempty"` // lines added + deleted, at most
	MaxFiles int      `json:"max_files,omitempty" yaml:"max_files,omitempty"` // files changed, at most
	Labels   []string `json:"labels,omitempty" yaml:"labels,omitempty"`       // has one of these labels
	CI       string   `json:"ci,omitempty" yaml:"ci,omitempty"`               // Passing or NotPassing
	Alerts   string   `json:"alerts,omitempty" yaml:"alerts,omitempty"`       // NoAlerts or HasAlerts
	OpenedBy string   `json:"opened_by,omitempty" yaml:"opened_by,omitempty"` // ByAgent or ByPerson
	// OutsidePaths: it changes files outside its task's Paths (Facts.Task,
	// Facts.Outside). It never holds for a pull request that names no task,
	// and always holds when the task's Paths can't be read or not every
	// changed file could be listed (fail closed).
	OutsidePaths bool `json:"outside_paths,omitempty" yaml:"outside_paths,omitempty"`
}

// Rule is one line of a policy.
type Rule struct {
	Name string  `json:"name,omitempty" yaml:"name,omitempty"`
	When Cond    `json:"when" yaml:"when"`
	Then Outcome `json:"then" yaml:"then"`
}

// Policy is a repository's merge rules.
type Policy struct {
	// Preset names the preset the rules came from, if they weren't changed.
	Preset  string  `json:"preset,omitempty" yaml:"preset,omitempty"`
	Rules   []Rule  `json:"rules,omitempty" yaml:"rules,omitempty"`
	Default Outcome `json:"default" yaml:"default"`
	// Reviewers are GitHub accounts (often review bots, e.g.
	// coderabbitai[bot]) whose approval of a commit counts as a reviewer
	// agent's.
	Reviewers []string `json:"reviewers,omitempty" yaml:"reviewers,omitempty"`
	// Review holds the rules for reviewer approvals made through Mergepace.
	Review Review `json:"review,omitzero" yaml:"review,omitempty"`
	// MaxPerHour is merge.max_per_hour (brake.go): at most this many agent
	// pull requests merge an hour; 0 is DefaultMaxPerHour.
	MaxPerHour int `json:"max_per_hour,omitempty" yaml:"max_per_hour,omitempty"`
	// StopAfterBreak is merge.stop_after_break (brake.go): what happens
	// after a merge breaks main; "" is StopUntilGreen.
	StopAfterBreak string `json:"stop_after_break,omitempty" yaml:"stop_after_break,omitempty"`
	// FreshBase is merge.fresh_base (brake.go, #3764): off, an allowed
	// pull request merges without waiting for a fresh base (#3757). nil
	// is on, the default; only an explicit false turns it off.
	FreshBase *bool `json:"fresh_base,omitempty" yaml:"fresh_base,omitempty"`
	// ApprovalCarriesOver is merge.approval_carries_over (#5062): on, an
	// approval through Mergepace on an earlier head counts for a new head
	// that only merges the base branch in, when the pull request's own
	// changes are the same (approvals.Carries). nil is not set: the level
	// above's value, else off, the default and the stricter; only an
	// explicit true turns it on (CarryOn).
	ApprovalCarriesOver *bool `json:"approval_carries_over,omitempty" yaml:"approval_carries_over,omitempty"`
	// AutoRevert is merge.auto_revert (trust design, "Undo after main
	// breaks"; #1018): on, Mergepace may open a pull request that reverts
	// a merge of its own that broke main. nil is not set: the level
	// above's value, else off, the default and the stricter (it writes);
	// only an explicit true turns it on (AutoRevertOn).
	AutoRevert *bool `json:"auto_revert,omitempty" yaml:"auto_revert,omitempty"`
	// Queue is merge.queue (#723; QueueIn): the code host's own merge
	// queue an allowed pull request is added to instead of Mergepace
	// merging it alone, by its registered name (internal/mergequeue), or
	// QueueOff. "" is not set: the level above's value, else off. It never
	// changes what may merge, only how an allowed merge happens, so it
	// isn't part of a preset and is never in a decision.
	Queue string `json:"queue,omitempty" yaml:"queue,omitempty"`
	// AgentChecks is merge.agent_checks (#154): on, a pull request merges
	// only once agents reported the checks they ran on its head commit
	// (report_checks), at least one, and every one passed. It is a setting
	// for the whole set of rules, added to what each line asks (never
	// instead of tests or approvals), so it only ever makes a set stricter.
	// Off by default.
	AgentChecks bool `json:"agent_checks,omitempty" yaml:"agent_checks,omitempty"`
	// NeedsNoTests is merge.needs_no_tests (needsnotests.go; trust design,
	// section 8): path patterns whose changes may merge with no checks at
	// all. A pull request no check ran on whose every changed file matches
	// one (and that touches no risky file) counts as tests passing for the
	// lines' "ci:" conditions; every other condition still applies. A
	// setting for the whole set of rules, like agent_checks: not part of a
	// preset. Empty by default (no checks, no merge). Fewer is stricter.
	NeedsNoTests []string `json:"needs_no_tests,omitempty" yaml:"needs_no_tests,omitempty"`
	// Found are the patterns found in the repository's own files that are
	// in force on top of the lines (WithFound): never saved or read from a
	// file, only joined into the rules in force.
	Found []string `json:"-" yaml:"-"`
}

// Review is review.* in the merge rules.
type Review struct {
	// OtherPerson (review.other_person, #481): an approval through
	// Mergepace counts only when it comes from another person than the one
	// who built the pull request: not through a key made by the person
	// whose key claimed its task (or, for a pull request built outside a
	// claim, its author), nor from that person's connector session. Off by
	// default: a solo owner's reviewer key counts.
	OtherPerson bool `json:"other_person,omitempty" yaml:"other_person,omitempty"`
}

// ReviewChanges says, in the words of the "Start again" confirmation, what
// changes in review.* from saved to now: turning review.other_person off is
// looser, turning it on stricter. It is about review.other_person only (the
// Rules page sends its kind through the address after a save); the trusted
// reviewer accounts are in ChangesLines (ReviewersChanges).
func ReviewChanges(saved, now Policy) []Change {
	switch {
	case saved.Review.OtherPerson && !now.Review.OtherPerson:
		return []Change{{ChangeLooser, "Looser: an approval through Mergepace from the person who built the pull request (another key of theirs) counts again."}}
	case !saved.Review.OtherPerson && now.Review.OtherPerson:
		return []Change{{ChangeStricter, "Stricter: an approval through Mergepace counts only from another person than the one who built the pull request."}}
	}
	return nil
}

// CarryOn is merge.approval_carries_over in force: whether an approval may
// count for a new head that only merges the base branch in (#5062). Only
// an explicit on counts as on: not set is off, the default and the
// stricter.
func (p Policy) CarryOn() bool {
	return p.ApprovalCarriesOver != nil && *p.ApprovalCarriesOver
}

// AutoRevertOn is merge.auto_revert in force: whether Mergepace may open a
// pull request that reverts a merge of its own that broke main (trust
// design, "Undo after main breaks"). Only an explicit on counts as on: not
// set is off, the default and the stricter (it writes to the repository).
// Nothing acts on it yet (#5306; part 2 of #1018 does).
func (p Policy) AutoRevertOn() bool {
	return p.AutoRevert != nil && *p.AutoRevert
}

// CarryLooserText is the "Looser:" line for turning
// merge.approval_carries_over on.
const CarryLooserText = "Looser: An approval counts for a new commit that only merges the base branch in, when the pull request's own changes are the same."

// AutoRevertLooserText is the "Looser:" line for turning merge.auto_revert
// on.
const AutoRevertLooserText = "Looser: Mergepace may open a revert pull request by itself when a merge breaks main."

// offSwitch is a yes-or-no merge.* setting beside the rules whose not set
// is off, the default and the stricter (merge.approval_carries_over,
// merge.auto_revert): field is where Policy holds it, on reads it in
// force, and looser and stricter are the lines for turning it on and off.
type offSwitch struct {
	field            func(*Policy) **bool
	on               func(Policy) bool
	looser, stricter string
}

var offSwitches = []offSwitch{
	{func(p *Policy) **bool { return &p.ApprovalCarriesOver }, Policy.CarryOn, CarryLooserText,
		"Stricter: An approval no longer counts for a new commit that merges the base branch in: a reviewer looks at it again."},
	{func(p *Policy) **bool { return &p.AutoRevert }, Policy.AutoRevertOn, AutoRevertLooserText,
		"Stricter: Mergepace no longer opens a revert pull request by itself when a merge breaks main."},
}

// WithSwitches is p with merge.approval_carries_over and merge.auto_revert
// as saved has them, unset when saved is nil: what a save that doesn't
// change them keeps (unset stays unset, so the level above's value is
// inherited), as WithBrake does for the brake.
func (p Policy) WithSwitches(saved *Policy) Policy {
	for _, s := range offSwitches {
		*s.field(&p) = nil
		if saved != nil {
			*s.field(&p) = *s.field(saved)
		}
	}
	return p
}

// KeepSwitchesInForce is p, merge.approval_carries_over and
// merge.auto_revert as picked on a page, each put back as saved has it
// (WithSwitches) when the pick is the one in force (inForce), so a value
// the page only showed stays as saved, unset included.
func (p Policy) KeepSwitchesInForce(saved *Policy, inForce Policy) Policy {
	kept := Policy{}.WithSwitches(saved)
	for _, s := range offSwitches {
		if s.on(p) == s.on(inForce) {
			*s.field(&p) = *s.field(&kept)
		}
	}
	return p
}

// SwitchChanges says what changes in merge.approval_carries_over and
// merge.auto_revert from saved to now: turning one on is looser
// (CarryLooserText, AutoRevertLooserText), off stricter.
func SwitchChanges(saved, now Policy) []Change {
	var out []Change
	for _, s := range offSwitches {
		switch a, b := s.on(saved), s.on(now); {
		case !a && b:
			out = append(out, Change{ChangeLooser, s.looser})
		case a && !b:
			out = append(out, Change{ChangeStricter, s.stricter})
		}
	}
	return out
}

// ReviewersChanges says what changes in Policy.Reviewers, the accounts
// whose approval counts as a reviewer agent's: an account added is looser
// (its approval now counts), one removed stricter. Logins are compared as
// GitHub does, ignoring case and spaces around them; a name that differs
// in any other way counts as a new account (fail closed).
func ReviewersChanges(saved, now Policy) []Change {
	fold := func(list []string) (keys []string, names map[string]string) {
		names = map[string]string{}
		for _, l := range list {
			k := strings.ToLower(strings.TrimSpace(l))
			if k == "" {
				continue
			}
			if _, ok := names[k]; !ok {
				keys = append(keys, k)
				names[k] = strings.TrimSpace(l)
			}
		}
		return keys, names
	}
	was, wasNames := fold(saved.Reviewers)
	is, isNames := fold(now.Reviewers)
	var added, removed []string
	for _, k := range is {
		if _, ok := wasNames[k]; !ok {
			added = append(added, isNames[k])
		}
	}
	for _, k := range was {
		if _, ok := isNames[k]; !ok {
			removed = append(removed, wasNames[k])
		}
	}
	var out []Change
	if len(added) > 0 {
		out = append(out, Change{ChangeLooser, fmt.Sprintf("Looser: an approval from %s now counts as a reviewer agent's.", wording.AndList(added))})
	}
	if len(removed) > 0 {
		out = append(out, Change{ChangeStricter, fmt.Sprintf("Stricter: an approval from %s no longer counts as a reviewer agent's.", wording.AndList(removed))})
	}
	return out
}

// Presets, by name, in the order the Settings page offers them: the
// ready-made sets of the three questions (docs/design/ui/README.md, "Ready-made
// sets and names in `.mergepace.yml`"). Preset also accepts the older names
// (people_only, low_risk, agents_green); they aren't offered any more.
var PresetNames = []string{"people_approve", "small_changes", "tests_pass", "only_docs"}

// PresetTitles are the presets' names on the page, the same as the Rules
// page's answers (one name for each thing). The older names keep a title
// too, for rules saved under them.
var PresetTitles = map[string]string{
	"people_approve": "Only people approve",
	"small_changes":  "Agents merge small changes",
	"tests_pass":     "Agents merge when tests pass",
	"only_docs":      "A reviewer agent checks",
	"people_only":    "People only",
	"low_risk":       "Low-risk by agents",
	"agents_green":   "Agents, when CI is green",
}

// Sensitive are the paths the presets treat as risky (the default
// risky-files list). It includes the files that steer agents, CI and
// Mergepace itself, so an agent can't loosen its own instructions, tests or
// rules without review, and, for every common language, the files that
// change what code gets pulled in or how it runs (dependency files,
// lockfiles, containers, deploy and environment files), and code under a
// docs folder (match.DocsCodeAnywhere, last), so it never merges as docs. Only add
// to it: removing a pattern would loosen every repository's rules.
var Sensitive = append([]string{"**/migrations/**", "**/auth/**", "**/payments/**", "**/billing/**", "**/security/**",
	".github/**", "**/*.sql", "**/secrets/**", "**/infra/**", "**/terraform/**",
	".mergepace.yml", "**/CODEOWNERS", "**/CLAUDE.md", "**/AGENTS.md", "**/GEMINI.md", "**/.claude/**", "**/.cursor/**",
	"**/.codex/**", "**/.cursorrules", "**/.windsurfrules", "**/.github/copilot-instructions.md",
	// Other test and build systems.
	".circleci/**", "**/.gitlab-ci.yml", ".gitlab/**", "**/Jenkinsfile", ".buildkite/**", "**/azure-pipelines.yml",
	"**/bitbucket-pipelines.yml", ".travis.yml", ".drone.yml", ".woodpecker/**",
	// Other agents' instruction files.
	"**/.clinerules", "**/.roo/**", "**/.aider*", "**/.continue/**", "**/.amazonq/**", "**/.junie/**",
	"**/.clinerules/**", "**/.windsurf/**", "**/AGENT.md", "**/.kiro/**", "**/.gemini/**", "**/CONVENTIONS.md",
	"**/.grok/**",
	// Personal agent rules and the MCP servers (the tools) an agent gets,
	// as the task floor holds them (route.NeedsPersonFiles, #2676).
	"**/CLAUDE.local.md", "**/.mcp.json",
	// Dependency files and lockfiles: what code gets pulled in (#1356).
	"**/go.mod", "**/go.sum", "**/package.json", "**/package-lock.json", "**/yarn.lock", "**/pnpm-lock.yaml",
	"**/bun.lock*", "**/Cargo.toml", "**/Cargo.lock", "**/pyproject.toml", "**/requirements*.txt", "**/poetry.lock",
	"**/uv.lock", "**/Pipfile*", "**/Gemfile*", "**/pom.xml", "**/build.gradle*", "**/settings.gradle*", "**/gradle/**",
	"**/*.csproj", "**/packages.lock.json", "**/composer.json", "**/composer.lock", "**/mix.exs", "**/mix.lock",
	"**/go.work*", "**/flake.nix", "**/flake.lock", "**/Package.swift", "**/Package.resolved", "**/Podfile*",
	"**/pubspec.*", "**/deno.*",
	// Submodules (a changed submodule pointer counts as touching
	// .gitmodules: see Facts.Submodules) and where packages come from.
	"**/.gitmodules", "**/.npmrc", "**/.yarnrc*", "**/.cargo/config*", "**/nuget.config", "**/pip.conf",
	// Files that run code on a developer's or agent's machine, or in a
	// build: hooks, editor tasks, dev containers, make and docs builds.
	"**/.devcontainer/**", "**/.devcontainer.json", "**/.vscode/tasks.json", "**/.pre-commit-config.yaml",
	"**/.husky/**", "**/Makefile", "**/docs/conf.py",
	// Containers and deploy: how the code runs.
	"**/Dockerfile*", "**/docker-compose*.yml", "**/compose*.yml", "**/helm/**", "**/charts/**", "**/k8s/**",
	"**/kubernetes/**",
	// Environment files.
	"**/.env*"},
	// Code under docs folders: what docs builds run, scripts and pages a
	// site serves, hidden files (#1653).
	match.DocsCodeAnywhere()...)

// presetAnswers are the ready-made sets as answers to the three questions.
func presetAnswers(name string) (Answers, bool) {
	person := Outcome{Kind: People, People: 1}
	reviewer := Outcome{Kind: ReviewerAgent}
	switch name {
	case "people_approve":
		return Answers{AgentsMerge: MergeNothing, Rest: person, Risky: person}, true
	case "small_changes":
		return Answers{AgentsMerge: MergeSmall, Rest: reviewer, Risky: person}, true
	case "tests_pass":
		return Answers{AgentsMerge: MergeEverything, Risky: person}, true
	case "only_docs":
		return Answers{AgentsMerge: MergeOnlyDocs, Rest: reviewer, Risky: person}, true
	}
	return Answers{}, false
}

// Preset returns a preset by name. Its "Risky files" line touches
// RiskyMarker: the risky-files list in force. The older names (from before
// 2026-10-31) still resolve, to their lines with the tests line first and
// the current risky-files list, so a `.mergepace.yml` naming one only ever
// got stricter.
func Preset(name string) (Policy, bool) {
	if a, ok := presetAnswers(name); ok {
		a.RiskyFiles = []string{RiskyMarker}
		p := a.Lines()
		p.Preset = name
		return p, true
	}
	old, ok := olderSet(name, Sensitive)
	if !ok {
		return Policy{}, false
	}
	return testsFirst(old), true
}

// olderSet is a ready-made set as it was before 2026-10-31, with risky as its
// risky-files list (oldSensitive for the frozen copy). Only Preset (with the
// current list) and OlderSet use it; it must not change.
func olderSet(name string, risky []string) (Policy, bool) {
	sensitive := func(then Outcome) Rule {
		return Rule{Name: "Sensitive files", When: Cond{Touches: slices.Clone(risky)}, Then: then}
	}
	unsafe := []Rule{
		{Name: "Security alerts open", When: Cond{Alerts: HasAlerts}, Then: Outcome{Kind: People, People: 1}},
		{Name: "CI not green", When: Cond{CI: NotPassing}, Then: Outcome{Kind: Never}},
	}
	switch name {
	case "people_only":
		return Policy{Preset: name, Default: Outcome{Kind: People, People: 1}}, true
	case "low_risk":
		rules := append([]Rule{sensitive(Outcome{Kind: People, People: 2})}, unsafe...)
		rules = append(rules,
			Rule{Name: "Small docs or tests", When: Cond{MaxLines: 300, OnlyIn: []string{"docs/**", "**/*.md", "**/*_test.*", "**/test/**", "**/tests/**"}}, Then: Outcome{Kind: AgentMerges}},
			Rule{Name: "Small change", When: Cond{MaxLines: 300, MaxFiles: 15}, Then: Outcome{Kind: ReviewerAgent}},
		)
		return Policy{Preset: name, Rules: rules, Default: Outcome{Kind: People, People: 1}}, true
	case "agents_green":
		rules := append([]Rule{sensitive(Outcome{Kind: People, People: 1})}, unsafe...)
		return Policy{Preset: name, Rules: rules, Default: Outcome{Kind: AgentMerges}}, true
	}
	return Policy{}, false
}

// oldSensitive is the frozen risky-files list of the sets from before
// 2026-10-31 (21 patterns). It must not change.
var oldSensitive = []string{"**/migrations/**", "**/auth/**", "**/payments/**", "**/billing/**", "**/security/**",
	".github/**", "**/*.sql", "**/secrets/**", "**/infra/**", "**/terraform/**",
	".mergepace.yml", "**/CODEOWNERS", "**/CLAUDE.md", "**/AGENTS.md", "**/GEMINI.md", "**/.claude/**", "**/.cursor/**",
	"**/.codex/**", "**/.cursorrules", "**/.windsurfrules", "**/.github/copilot-instructions.md"}

// olderNames are the names of the sets from before 2026-10-31.
var olderNames = []string{"people_only", "low_risk", "agents_green"}

// OlderTitles name the sets from before 2026-10-31 in the "These are the
// older "{set}" rules" sentence (docs/design/ui/README.md, "Reading back").
var OlderTitles = map[string]string{
	"people_only":  "Only people approve",
	"low_risk":     "Agents merge small, safe changes",
	"agents_green": "Agents merge when tests pass",
}

// testsFirst moves p's "CI not green: nobody merges it" line first, or adds
// "Tests not passing: nobody merges it" first when p has none.
func testsFirst(p Policy) Policy {
	rules := make([]Rule, 0, len(p.Rules)+1)
	tests := testsLine()
	for _, r := range p.Rules {
		if isTestsLine(r) {
			tests = r
			continue
		}
		rules = append(rules, r)
	}
	p.Rules = append([]Rule{tests}, rules...)
	return p
}

func isTestsLine(r Rule) bool {
	return sameCond(r.When, testsLine().When) && r.Then.normalize() == (Outcome{Kind: Never})
}

// OlderSet reports whether p's lines are one of the ready-made sets as they
// were before 2026-10-31, or that set with the tests line moved (or, for
// people_only, added) first, and which one (its old preset name, see
// OlderTitles). The risky-files line may hold the frozen 21-pattern list or
// the current Sensitive list (compared as sets), or RiskyMarker, which
// stands for Sensitive here. Line names, the preset
// name, the trusted reviewer accounts, review.* and the brake are ignored.
// The tests_pass lines are also agents_green's, so callers try ReadBack
// first: a set that fits the three questions is never called "older".
func OlderSet(p Policy) (string, bool) {
	p = p.WithRiskyFiles(nil) // RiskyMarker reads as the current list
	for _, name := range olderNames {
		for _, list := range [][]string{oldSensitive, Sensitive} {
			old, _ := olderSet(name, list)
			if sameLines(p, old) || sameLines(p, testsFirst(old)) {
				return name, true
			}
		}
	}
	return "", false
}

// sameLines reports whether a and b have exactly the same lines (each
// condition as sameCond compares it, and the same outcome) and the same
// "Anything else", ignoring line names.
func sameLines(a, b Policy) bool {
	if len(a.Rules) != len(b.Rules) || a.Default.normalize() != b.Default.normalize() {
		return false
	}
	for i := range a.Rules {
		if !sameCond(a.Rules[i].When, b.Rules[i].When) || a.Rules[i].Then.normalize() != b.Rules[i].Then.normalize() {
			return false
		}
	}
	return true
}

// Default is the policy of a repository that hasn't chosen one: agents
// merge only docs, a reviewer agent approves everything else, 1 person
// approves risky files, and failing tests block every merge (owner, 31 Oct
// 2026).
func Default() Policy {
	p, _ := Preset("only_docs")
	return p
}

// Normalize writes "1 reviewer agent" as the zero value (as presets and
// older saved rules do), and keeps the preset name only when the rules are
// that preset's (review.*, the trusted reviewer accounts, the brake,
// merge.approval_carries_over, merge.auto_revert, merge.agent_checks,
// merge.needs_no_tests and merge.queue aside: they
// aren't part of a preset).
func (p Policy) Normalize() Policy {
	p.Default = p.Default.normalize()
	if p.Rules != nil {
		rules := make([]Rule, len(p.Rules))
		for i, r := range p.Rules {
			r.Then = r.Then.normalize()
			rules[i] = r
		}
		p.Rules = rules
	}
	pre, ok := Preset(p.Preset)
	if !ok {
		p.Preset = ""
		return p
	}
	a, b := pre, p
	a.Preset, b.Preset = "", ""
	// Not part of a preset: review.*, the trusted reviewer accounts, the
	// brake (merge.fresh_base too), merge.approval_carries_over,
	// merge.auto_revert, merge.agent_checks, merge.needs_no_tests and merge.queue.
	a.Review, b.Review = Review{}, Review{}
	a.Reviewers, b.Reviewers = nil, nil
	a.MaxPerHour, b.MaxPerHour = 0, 0
	a.StopAfterBreak, b.StopAfterBreak = "", ""
	a.FreshBase, b.FreshBase = nil, nil
	a.ApprovalCarriesOver, b.ApprovalCarriesOver = nil, nil
	a.AutoRevert, b.AutoRevert = nil, nil
	a.Queue, b.Queue = "", ""
	a.AgentChecks, b.AgentChecks = false, false
	a.NeedsNoTests, b.NeedsNoTests = nil, nil
	// Presets write RiskyMarker; rules saved before it list Sensitive.
	// Careful saved before #1997 has the older Docs line: still Careful.
	a, b = a.WithRiskyFiles(nil), newDocsLine(b.WithRiskyFiles(nil))
	if fmt.Sprintf("%+v", a) != fmt.Sprintf("%+v", b) {
		p.Preset = ""
	}
	return p
}

// QueueOff is merge.queue's value for no merge queue: Mergepace merges
// each allowed pull request itself (the default).
const QueueOff = "off"

// QueueIn is the merge queue in force: the registered name Queue gives, or
// "" for none. Not set, QueueOff, or a name registered doesn't know (a
// typo, a queue this server doesn't have) are all none: a name Mergepace
// can't use never stands for a queue (fail closed), and merging goes on as
// without one. A nil registered knows no queue.
func (p Policy) QueueIn(registered func(name string) bool) string {
	name := strings.TrimSpace(p.Queue)
	if name == "" || name == QueueOff || registered == nil || !registered(name) {
		return ""
	}
	return name
}

// Describe says what c checks, in words.
func (c Cond) Describe() string {
	var parts []string
	if len(c.Touches) > 0 {
		parts = append(parts, "it touches "+list(touchesNames(c.Touches)))
	}
	if len(c.OnlyIn) > 0 {
		parts = append(parts, "it only touches "+list(c.OnlyIn))
	}
	if c.MaxLines > 0 {
		parts = append(parts, count(c.MaxLines, "line")+" or fewer")
	}
	if c.MaxFiles > 0 {
		parts = append(parts, count(c.MaxFiles, "file")+" or fewer")
	}
	if len(c.Labels) > 0 {
		// Labels match ignoring case, so each is named once (as condText).
		parts = append(parts, "labelled "+list(missing(c.Labels, nil)))
	}
	switch c.CI {
	case Passing:
		parts = append(parts, "CI is green")
	case NotPassing:
		parts = append(parts, "CI isn't green")
	}
	switch c.Alerts {
	case NoAlerts:
		parts = append(parts, "no security alerts")
	case HasAlerts:
		parts = append(parts, "a security alert is open (or alerts can't be read)")
	}
	switch c.OpenedBy {
	case ByAgent:
		parts = append(parts, "opened by an agent")
	case ByPerson:
		parts = append(parts, "opened by a person")
	}
	if c.OutsidePaths {
		parts = append(parts, "it changes files outside its task's Paths")
	}
	if len(parts) == 0 {
		return "Any pull request"
	}
	s := "If " + strings.Join(parts, ", and ")
	return s
}

func (o Outcome) normalize() Outcome {
	if o.Kind == ReviewerAgent && o.Reviewers == 1 {
		o.Reviewers = 0
	}
	return o
}

// Describe says what o requires, in words.
func (o Outcome) Describe() string {
	switch o.Kind {
	case AgentMerges:
		return "Agent merges"
	case ReviewerAgent:
		return countText(o.ReviewersNeeded(), "Reviewer agent approves", "%d reviewer agents approve")
	case People:
		return countText(o.PeopleNeeded(), "1 person approves", "%d people approve")
	}
	return "Don't merge"
}

// countText is one when n is 1 or less, else many with n in it
// (many holds one %d).
func countText(n int, one, many string) string {
	if n > 1 {
		return fmt.Sprintf(many, n)
	}
	return one
}

// UnreadablePattern reports whether Mergepace can't read the file pattern g
// (an unclosed "[", a trailing "\\"): the check Decide and Validate use, for
// pages that point at such a pattern. It changes no rule.
func UnreadablePattern(g string) bool { return !readablePattern(g) }

// unreadable is the first file pattern of r's touches or only-in lists
// that Mergepace can't read, or "" when there is none.
func (r Rule) unreadable() string {
	for _, set := range [][]string{r.When.Touches, r.When.OnlyIn} {
		for _, g := range set {
			if !readablePattern(g) {
				return g
			}
		}
	}
	return ""
}

// Decide applies p to f. A rule holding a file pattern Mergepace can't read
// (only possible in rules saved before such patterns were refused) can't
// say which pull requests it is for, so it counts as the strictest: it
// matches every pull request that reaches it and lets none merge, and its
// reason names the pattern to fix.
// NeedsTests is a decision's Needs while its tests are still running and
// the rules would let it merge (or ask for more) once they pass (#3063).
const NeedsTests = "Waiting for tests to finish."

// NeedsFailedTests is a decision's Needs when its tests failed and the
// rules would let it merge (or ask for more) once they pass (#849): the
// next step is the agent's own, not a person changing the rules.
const NeedsFailedTests = "Its tests fail. Fix them on its branch, then ask again when they have finished."

// NeedsNoTests is a decision's Needs when no check at all ran on its
// commit and the rules would let it merge (or ask for more) once tests
// pass (#1805): the next step is a test run, not a person changing the
// rules.
const NeedsNoTests = "No tests have run on this commit. Start them, or add a test run, then ask again."

// NeedsStoppedTests is a decision's Needs when its tests were stopped or
// cancelled and the rules would let it merge (or ask for more) once they
// pass (#1805).
const NeedsStoppedTests = "Its tests were stopped. Run them again."

// NeedsRuleChange is a decision's Needs when the rules let nothing merge
// it, whatever its tests say.
const NeedsRuleChange = "These rules don't allow merging it. A person can change the rules."

// ciStatePending is Facts.CIState while the checks are still running.
const ciStatePending = "pending"

// ciStateFailing is Facts.CIState when a check failed.
const ciStateFailing = "failing"

// ciStateStopped is Facts.CIState when nothing failed but a check was
// stopped or cancelled and needs running again.
const ciStateStopped = "stopped"

// neverNeeds is the Needs of a decision that lets nothing merge f under p.
// When with f's tests passing the rules would give another outcome than
// "nothing merges", it says what the tests need: to finish (#3063), to be
// fixed (#849), to be started or run again (#1805). Otherwise, or for a
// state of the tests it doesn't know, it says a person can change the
// rules. Only the words: the outcome stays "nothing merges".
func neverNeeds(p Policy, f Facts) string {
	needs := ""
	switch f.CIState {
	case ciStatePending:
		needs = NeedsTests
	case ciStateFailing:
		needs = NeedsFailedTests
	case ciStateNone:
		needs = NeedsNoTests
	case ciStateStopped:
		needs = NeedsStoppedTests
	}
	if needs == "" || !passingWouldMerge(p, f) {
		return NeedsRuleChange
	}
	return needs
}

// passingWouldMerge reports whether, with f's tests passing, p would give
// another outcome than "nothing merges". False when they already pass.
func passingWouldMerge(p Policy, f Facts) bool {
	if f.CI == Passing {
		return false
	}
	f.CI, f.CIState = Passing, "passing"
	return p.Decide(f).Outcome.Kind != Never
}

func (p Policy) Decide(f Facts) Decision {
	p = p.WithRiskyFiles(f.RiskyFiles)
	// merge.needs_no_tests: no check ran and every changed file needs none,
	// so the lines see tests as passing.
	noTests := p.needsNoTests(f)
	// Whether CI really passed, before needs_no_tests counts it as passing:
	// a check not run here counts only when CI ran it (#6096).
	ciPassed := f.CI == Passing
	if noTests {
		f.CI = Passing
	}
	d := Decision{Name: "Everything else", Outcome: p.Default}
	broken, notAgent := "", ""
	folder := -1 // the strictest line passed over that holds as a folder
	for i, r := range p.Rules {
		if g := r.unreadable(); g != "" {
			d.Rule, d.Name, d.Outcome = i+1, r.Name, Outcome{Kind: Never}
			if d.Name == "" {
				d.Name = fmt.Sprintf("Rule %d", i+1)
			}
			broken = g
			break
		}
		if ok, _ := r.When.Match(f); ok {
			if why, risky := p.riskyNotAgent(i, f); why != "" {
				// #1896, #1913: risky files never merge as docs, nor
				// found entries and docs code as small changes. They get
				// what "Risky files" or "Everything else" asks, whichever
				// is stricter. #1997: other files the Docs line mustn't
				// merge unread get what "Everything else" asks.
				notAgent = why
				if risky && atLeastAsStrict(p.Rules[1].Then, p.Default) {
					d.Rule, d.Name, d.Outcome = 2, p.Rules[1].Name, p.Rules[1].Then
				}
				break
			}
			d.Rule, d.Name, d.Outcome = i+1, r.Name, r.Then
			if d.Name == "" {
				d.Name = fmt.Sprintf("Rule %d", i+1)
			}
			break
		}
		if r.When.matchFolders(f) && (folder < 0 || !atLeastAsStrict(p.Rules[folder].Then, r.Then)) {
			folder = i
		}
	}
	// A line that names a folder without "/**" matched nothing when it was
	// saved (#1770). It counts where that is stricter than what decides
	// without it, so no saved rule lets more merge than it did.
	if folder >= 0 && broken == "" && !atLeastAsStrict(d.Outcome, p.Rules[folder].Then) {
		r := p.Rules[folder]
		d.Rule, d.Name, d.Outcome, notAgent = folder+1, r.Name, r.Then, ""
		if d.Name == "" {
			d.Name = fmt.Sprintf("Rule %d", folder+1)
		}
	}
	got := f.ReviewerCount()
	where := "No rule matches, so the default applies"
	if d.Rule > 0 {
		where = fmt.Sprintf("%s matches: %s", ruleLabel(d.Rule, d.Name), lower(p.Rules[d.Rule-1].When.Describe()))
	}
	setup, errFix := f.floors(&d, &where, broken)
	if notAgent != "" && !setup && !errFix {
		if d.Rule > 0 && d.Name == "" {
			d.Name = "Rule 2"
		}
		where = notAgent
	} else if d.Rule > 0 && p.Rules[d.Rule-1].When.OutsidePaths {
		// The check lists the files (docs/design/trust, section 3).
		if t := f.outsideText(); t != "" {
			where += ". " + t
		}
	}
	if noTests {
		where += ". " + noTestsText(p, f)
	}
	// Fail closed: "people approve" without a number is 1 person, in the
	// reason and for whoever reads the outcome, drafts included (#1859).
	if d.Outcome.Kind == People {
		d.Outcome.People = d.Outcome.PeopleNeeded()
	}
	switch {
	case f.Draft:
		d.Needs = "Mark the pull request ready for review."
	case d.Outcome.Kind == AgentMerges:
		d.Allowed = true
	case d.Outcome.Kind == ReviewerAgent:
		need := d.Outcome.ReviewersNeeded()
		d.Allowed = got >= need
		switch {
		case d.Allowed:
		case need == 1:
			d.Needs = "Waiting for a review of this commit, by a reviewer session that never claims tasks here (through approve_pr), " +
				"a trusted reviewer account, or a person with write access. The agent that built it must not approve it."
		default:
			d.Needs = fmt.Sprintf("Waiting for %d reviewer agents to approve (%d so far): each a different reviewer session that never claims tasks here (through approve_pr), "+
				"trusted reviewer account, or person with write access. The agent that built it must not approve it.", need, got)
		}
	case d.Outcome.Kind == People:
		need := d.Outcome.People
		d.Allowed = f.Approvals >= need
		switch {
		case d.Allowed:
		case setup && !f.Setup && f.needsPersonNoTask():
			d.Needs = NeedsPersonNoTaskNeeds
		case setup && !f.Setup:
			d.Needs = NeedsPersonNeeds
		default:
			d.Needs = fmt.Sprintf("%s on GitHub (%d so far). An agent must not merge it.", approvalsText(need), f.Approvals)
		}
	default:
		d.Needs = neverNeeds(p, f)
	}
	// merge.agent_checks (#154): an extra condition on every outcome that
	// can merge, never instead of what the line asks.
	checks := p.AgentChecks && oneOf(d.Outcome.Kind, AgentMerges, ReviewerAgent, People)
	if checks && !f.Draft {
		if need := f.agentChecksNeedCI(ciPassed); need != "" {
			if d.Allowed || d.Needs == "" {
				d.Needs = need
			} else {
				d.Needs += " " + need
			}
			d.ChecksOnly = d.Allowed
			d.Allowed = false
		}
	}
	verdict := "It can be merged now."
	if !d.Allowed {
		verdict = "It can't be merged yet."
	}
	what := d.Outcome.Describe()
	if checks {
		what += ", and agent checks pass"
	}
	if d.Outcome.Kind == ReviewerAgent {
		if need := d.Outcome.ReviewersNeeded(); need > 1 && got < need {
			what = reviewersText(need, got)
			if checks {
				what += ", and agent checks pass"
			}
		}
		if got > 0 {
			d.Approved = "Approved by " + strings.Join(distinct(f.Reviewers), ", ") + ". "
			verdict = d.Approved + verdict
		}
	}
	if broken != "" {
		d.Allowed, d.Approved = false, ""
		d.Needs = fmt.Sprintf("Fix the file pattern %q of rule %d on Merging: check its [ ] brackets and \\ characters, or remove it.", broken, d.Rule)
		d.Why = fmt.Sprintf("%s has a file pattern Mergepace can't read: %q, so it lets no pull request merge. It can't be merged yet.", ruleLabel(d.Rule, d.Name), broken)
		return d
	}
	d.Why = where + ". " + what + ". " + verdict
	return d
}

// floors puts in d what f needs whatever the rules say, when the rules
// asked for less, and says why in where: a person approves a setup change
// (#2993) or a task no person allowed that reached the files that steer
// agents, Mergepace or CI (#4630), and a fix for an error in the team's
// app needs an approval (ErrorFixLine). A rule with a pattern Mergepace
// can't read (broken) already lets nothing merge. setup reports the first
// two, errFix the last.
func (f Facts) floors(d *Decision, where *string, broken string) (setup, errFix bool) {
	if broken != "" {
		return false, false
	}
	setup = (f.Setup || f.NeedsPerson) && !atLeastAsStrict(d.Outcome, setupOutcome)
	switch {
	case setup && f.Setup:
		d.Rule, d.Name, d.Outcome = 0, "Setup change", setupOutcome
		*where = "Mergepace opened this pull request to change the setup, so a person approves and merges it, whatever the rules say for agents"
	case setup:
		d.Rule, d.Name, d.Outcome = 0, NeedsPersonLine, setupOutcome
		*where = f.needsPersonText()
	case f.errorFix(*d):
		d.Rule, d.Name, d.Outcome = 0, ErrorFixLine, errorFixOutcome
		*where = f.errorFixText()
		errFix = true
	}
	return setup, errFix
}

// riskyNotAgent says why rule i of p, which f matches, doesn't decide for
// f: it is the "Docs" or "Small change" line of rules from the three
// questions (ReadBack) and f touches a risky file the line mustn't let the
// agent merge:
//   - the "Docs" line: any risky file (Risky: RiskyPaths, found entries
//     included), so a found entry in a docs folder (docs/conf.py) never
//     merges as docs (#1896);
//   - the "Small change" line: a found entry (Found) or code in a docs
//     folder (match.DocsCodeAnywhere), so a found go.mod under a saved list
//     that leaves it out doesn't merge as a small change (#1913). Only
//     those, not all of RiskyPaths: a list a person trimmed on purpose stays
//     as they set it.
//
// A found entry stays out of the "Risky files" line when that line is
// looser than "Everything else" (WithFound), which is how such a file could
// reach these lines.
//
// The "Docs" line, as written now or before #1997, also never merges a
// file that steers agents, nor one outside docs/ that isn't a well-known
// project file (notUnread): those get what "Everything else" asks, and
// risky is false for them. It is "" when rule i decides as written.
func (p Policy) riskyNotAgent(i int, f Facts) (why string, risky bool) {
	if p.Rules[i].Then.normalize() != (Outcome{Kind: AgentMerges}) {
		return "", false
	}
	a, _, agentLine, ok := readBack(p)
	if !ok || i != agentLine {
		return "", false
	}
	var pats []string
	switch {
	case a.AgentsMerge == MergeOnlyDocs && isDocsCond(p.Rules[i].When):
		if !p.Risky(f) {
			if _, why := notUnread(f); why != "" {
				return fmt.Sprintf("%s, so %s doesn't apply: \"Everything else\" does", why, ruleLabel(i+1, p.Rules[i].Name)), false
			}
			return "", false
		}
		pats = p.RiskyPaths()
	case a.AgentsMerge == MergeSmall && sameCond(p.Rules[i].When, smallCond()):
		pats = append(slices.Clone(p.Found), match.DocsCodeAnywhere()...)
		if !touchesAny(pats, f) {
			return "", false
		}
	default:
		return "", false
	}
	// Code in a docs folder is on the risky-files list in force through
	// the presets' list, which the Risky files line need not show: then
	// say what it is (#1859).
	shown := append(slices.Clone(p.Rules[1].When.Touches), p.Found...)
	what := "It touches a risky file"
	for _, file := range f.touched() {
		if coversFold(pats, file) {
			what = file + " is a risky file"
			if !coversFold(shown, file) && anyFold(match.DocsCodeAnywhere(), file) {
				what = file + " is code in a docs folder"
			}
			break
		}
	}
	return fmt.Sprintf("%s, so %s doesn't apply: the stricter of \"Risky files\" and \"Everything else\" does", what, ruleLabel(i+1, p.Rules[i].Name)), true
}

// ruleLabel names rule n (from 1) with its name once: "Rule 3 (Docs)", or
// "Rule 3" when it has no name of its own (none, or just "Rule 3").
func ruleLabel(n int, name string) string {
	label := fmt.Sprintf("Rule %d", n)
	if name = strings.TrimSpace(name); name == "" || strings.EqualFold(name, label) {
		return label
	}
	return label + " (" + name + ")"
}

// touchesAny reports whether f touches a path of pats. A pattern that
// can't be read counts as touched (the strictest), and a folder's name is
// everything in it (coversFold).
func touchesAny(pats []string, f Facts) bool {
	for _, pat := range pats {
		if !readablePattern(pat) {
			return true
		}
	}
	for _, file := range f.touched() {
		if coversFold(pats, file) {
			return true
		}
	}
	return false
}

// reviewersText is "2 reviewer agents approve (1 so far)".
func reviewersText(need, got int) string {
	return fmt.Sprintf("%d reviewer agents approve (%d so far)", need, got)
}

func approvalsText(n int) string {
	if n == 1 {
		return "1 person must approve this commit"
	}
	return fmt.Sprintf("%d people must approve this commit", n)
}

func list(s []string) string {
	if len(s) > 4 {
		return strings.Join(s[:4], ", ") + fmt.Sprintf(" (and %d more)", len(s)-4)
	}
	return strings.Join(s, ", ")
}

func lower(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}
