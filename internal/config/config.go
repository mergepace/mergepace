// Package config reads a repository's .mergepace.yml.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/prchecks"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/wording"
)

// FileName is where Mergepace looks for its settings in a repository.
const FileName = ".mergepace.yml"

// Config holds a repository's Mergepace settings. Every field has a safe
// default, so an empty file (or no file) works.
type Config struct {
	// Agents says how to tell an agent's pull request from a person's.
	Agents struct {
		BranchPrefixes []string `yaml:"branch_prefixes"`
		Authors        []string `yaml:"authors"`
		// BranchName is the pattern of the branch Mergepace suggests for a
		// task: {type}, {issue}, {slug} and {task} are filled in
		// (BranchNameError). BranchTypes maps a label ("enhancement") or a
		// title prefix ending in a colon ("Polish:") to a branch type,
		// over the built-in rules (BranchTypesError). Both only name a
		// suggestion: which pull requests count as agents' is
		// BranchPrefixes and Authors, as before.
		BranchName  string            `yaml:"branch_name"`
		BranchTypes map[string]string `yaml:"branch_types"`
		// Labels are up to MaxAgentLabels labels that start another agent
		// (one a person starts on the git host by labelling an issue): a
		// task carrying one counts as taken, as one assigned to anyone
		// does. Empty (the default) means only assignees count.
		Labels []string `yaml:"labels"`
	} `yaml:"agents"`
	// SkillsOnly is skills_only (projects design, "Putting skills in
	// place"): on, the worker starts an agent that can limit skills with
	// only the skills in force. Not set is off; on is stricter, so a lock
	// of "stricter" lets lower levels only turn it on.
	SkillsOnly bool `yaml:"skills_only"`
	// HotFiles are shared files that many tasks touch. Mergepace routes work so
	// fewer open pull requests touch them at once. Replay also finds them.
	HotFiles []string `yaml:"hot_files"`
	// Generated are files produced by tools; committing them causes conflicts.
	Generated []string `yaml:"generated"`
	// Routing says how work is handed out beyond each task's Paths.
	Routing struct {
		// OneAtATime are up to MaxOneAtATime files or globs that only one
		// open agent pull request at a time changes
		// (routing.one_at_a_time; stats design, "Suggestions that act"):
		// while one changes a file an entry matches, next_task holds every
		// task whose Paths match that entry. Empty (the default) holds
		// nothing beyond the Paths themselves.
		OneAtATime []string `yaml:"one_at_a_time"`
		// FoldersFirst is routing.folders_first (stats design,
		// "routing.folders_first"): on, next_task hands out tasks in
		// folders with no open agent pull request first. Not set is on
		// (FoldersFirstOn); on is stricter, so a lock of "stricter" lets
		// lower levels only turn it on.
		FoldersFirst *bool `yaml:"folders_first"`
		// First are up to MaxFirst tasks handed out first
		// (routing.first; stats design, "Suggestions that act"): after
		// urgent tasks and the focus order, before the rest. Each ends at
		// its Until, at most MaxFirstDays ahead, or when the task is done.
		// A repository's own saved setting only (Rules › How work is handed
		// out), never read from a file, a server or an organization.
		First []FirstTask `yaml:"-"`
	} `yaml:"routing"`
	// Suggestions says what Mergepace does with its own suggestions.
	Suggestions struct {
		// Apply is suggestions.apply (stats design, "Suggestions that
		// act"; learning design, "Settings"): SuggestionsAsk (a person
		// decides each one), SuggestionsAuto (the default: Mergepace
		// applies the suggestions that are never looser, with a notice and
		// Undo) or SuggestionsTry (that, and Mergepace tries changes inside
		// Ranges and keeps what helps), strictest first. A value Mergepace
		// can't read counts as SuggestionsAsk (SuggestionsApply).
		Apply string `yaml:"apply"`
		// Ranges is suggestions.ranges: for each number a trial may
		// change, the fewest and the most it may use. A number with no
		// usable range isn't tried (TrialRanges.Usable).
		Ranges TrialRanges `yaml:"ranges"`
		// TryOrgs is suggestions.try_orgs: the organizations that are
		// offered SuggestionsTry (TryOffered). Empty, the default, offers
		// it to none.
		TryOrgs []string `yaml:"try_orgs"`
	} `yaml:"suggestions"`
	// Pace tunes how many agents run at once.
	Pace struct {
		TargetMergeHours float64 `yaml:"target_merge_hours"`
		MinAgents        int     `yaml:"min_agents"`
		MaxAgents        int     `yaml:"max_agents"`
		// DailyStarts is how many agents Mergepace may start for a
		// repository in any 24 hours (the daily start budget).
		DailyStarts int `yaml:"daily_starts"`
		// MaxOpenPerFolder is how many open agent pull requests plus
		// claims a folder may have before next_task hands out no more
		// tasks that change it ("Most open pull requests per folder").
		// Lower is stricter; 0 reads as DefaultMaxOpenPerFolder.
		MaxOpenPerFolder int `yaml:"max_open_per_folder"`
	} `yaml:"pace"`
	// CI tunes how pushes reach CI.
	CI struct {
		SettleSeconds int  `yaml:"settle_seconds"`
		BatchMain     bool `yaml:"batch_main"`
		// Runners is how many CI runners take jobs; 0 means unknown, and the
		// CI queue is then left out of the agent count.
		Runners int `yaml:"runners"`
		// RerunFailedOnMain lets Mergepace re-run the failed jobs of a
		// failing run of the default branch's newest commit once, before it
		// calls main red and starts a fixer (docs/design/launch/README.md,
		// "Flaky tests don't stop the team"). It writes to the repository's
		// CI, so it is off unless set: in the server's file (as each
		// repository's settings read it) or in the repository's own
		// .mergepace.yml on its default branch (RepoRerunFailedOnMain).
		RerunFailedOnMain bool `yaml:"rerun_failed_on_main"`
		// RerunFailedOnMainHeldOff is set from the levels (never read from
		// a file): a lock or a stricter off above holds RerunFailedOnMain
		// off, so the repository's own .mergepace.yml can't turn it on.
		RerunFailedOnMainHeldOff bool `yaml:"-"`
		// RerunStoppedOnPulls lets Mergepace re-run once a pull request's
		// workflow run that was cancelled or failed to start on the newest
		// commit (docs/design/launch/README.md, "Re-run a pull request's
		// stopped CI once"). It writes to the repository's CI, so it is
		// off unless set, in the same two places as RerunFailedOnMain
		// (RepoRerunStoppedOnPulls reads the repository's own file).
		RerunStoppedOnPulls bool `yaml:"rerun_stopped_on_pulls"`
		// RerunReportedFlakyOnPulls lets Mergepace re-run once the failed
		// jobs of a pull request's newest commit when its builder reports
		// the failure as a flaky test that isn't its own (report_checks'
		// flaky, #6561): no other builder starts for that commit until the
		// re-run ends. It writes to the repository's CI, so it is off
		// unless set, in the same two places as RerunFailedOnMain
		// (RepoRerunReportedFlakyOnPulls reads the repository's own file).
		RerunReportedFlakyOnPulls bool `yaml:"rerun_reported_flaky_on_pulls"`
		// RerunFailedOnMainSet, RerunStoppedOnPullsSet and
		// RerunReportedFlakyOnPullsSet say somebody chose the value, on
		// or off: in the server's file, at a level or on the repository's
		// page. They are set from those, never read as keys of their own.
		// Mergepace's default (on where agents may take tasks and the code
		// host lets it write to CI: defaults design, #1918) fills only a
		// value nobody chose (RerunDefault).
		RerunFailedOnMainSet         bool `yaml:"-"`
		RerunStoppedOnPullsSet       bool `yaml:"-"`
		RerunReportedFlakyOnPullsSet bool `yaml:"-"`
		// NotMineOtherPRs is ci.not_mine_other_prs (#6266): how many other
		// open pull requests must fail the same test before a failure
		// counts as shared. 0 means not set (3); a value outside 2 to 20,
		// or one that isn't a whole number, reads as not set. The
		// repository's own file is read by RepoNotMineOtherPRs.
		NotMineOtherPRs NotMineOtherPRs `yaml:"not_mine_other_prs"`
		// TrustedStatuses is ci.trusted_statuses (#5884): commit statuses
		// whose success counts even when the account that posted them made
		// commits in the pull request, each by its status name and account.
		// Empty (the default) trusts none. It loosens a rule, so a list
		// Mergepace can't read counts as empty (TrustedStatusesIn), and
		// lock: may keep it to the server's pairs (LockedTrustedStatuses).
		TrustedStatuses []TrustedStatus `yaml:"trusted_statuses"`
		// SetupSteps is ci.setup_steps (#816): the exact names of the
		// repository's own setup steps (a composite action that checks
		// the runner's disk, say), which the client's SetupOnly treats
		// like the code host's own "Set up job": a job that failed there,
		// with no later step run, tested nothing. Empty (the default)
		// names none. A name that isn't text, is empty or too long, or
		// carries a control character is left out (SetupStepsOf).
		SetupSteps SetupSteps `yaml:"setup_steps"`
	} `yaml:"ci"`
	// Prompts says what Mergepace adds to the agents' instructions
	// (docs/design/prompts/README.md).
	Prompts struct {
		// AboutCode is prompts.about_code: AboutCodeOn (the default, also
		// when left out) gives builders and reviewers a few sentences
		// about the repository's code, made from its saved file list and
		// review findings; AboutCodeOff leaves them out. Off is stricter:
		// a value Mergepace can't read counts as off (AboutCodeIn).
		AboutCode string `yaml:"about_code"`
	} `yaml:"prompts"`
	// Tasks says where agents get work from.
	Tasks struct {
		// Label marks open issues that are ready for an agent.
		Label string `yaml:"label"`
		// UrgentLabel, on an issue that also carries Label, hands it out
		// before the others (task priority 3). Empty turns it off.
		UrgentLabel string `yaml:"urgent_label"`
		// StrongLabel and LightLabel set a task's tier by hand (#82, #485):
		// strong for big or risky work, light for small low-risk work.
		StrongLabel string `yaml:"strong_label"`
		LightLabel  string `yaml:"light_label"`
		// QuestionLabel marks an issue whose builder asked a question that
		// isn't answered yet: an issue with it is never handed out, whatever
		// its other labels (launch design, "The question label"). It can't
		// be empty: clearing it would hand those issues out.
		QuestionLabel string `yaml:"question_label"`
		// PlanLabel marks an issue a person wants the planner to turn into
		// tasks (launch design, "The planner role", planner
		// questions_and_plans and up). Same checks as QuestionLabel; it
		// can't be empty, and one Mergepace can't read counts as
		// DefaultPlanLabel.
		PlanLabel string `yaml:"plan_label"`
		// Focus is up to MaxFocus labels, in order: after urgent tasks,
		// tasks with the first label go first, then the second, and so on
		// (launch design, "Focus order"). Empty means no focus.
		Focus []string `yaml:"focus"`
		// CreateLabel lets Mergepace create the task label (Label) in the
		// repository when it is missing (first run, step 2). It writes to
		// the repository, so it is off by default, and like Alerts it is
		// accepted here but only a repository's own .mergepace.yml on its
		// default branch turns it on there (RepoCreateLabel).
		CreateLabel bool `yaml:"create_label"`
		// Sources are the task sources turned on for the repository, by
		// name (SourceGitHub, SourceBuiltin, SourceHook). nil means the
		// default: GitHub issues only. An empty list means none is on. It
		// comes from the repository's saved settings only, never from a
		// .mergepace.yml, so a file in the repository can't turn one on.
		Sources []string `yaml:"-"`
		// PlannerTasks is who writes the planner's tasks (tasks design,
		// "Mergepace writes the planner's tasks"; #626): PlannerTasksPlanner
		// (the default, also for a value Mergepace can't read) or the place
		// Mergepace writes them in (PlannerTasksPlaces). See
		// config_plannertasks.go.
		PlannerTasks string `yaml:"planner_tasks"`
	} `yaml:"tasks"`
	// Leases tunes file claims.
	Leases struct {
		TTLMinutes int `yaml:"ttl_minutes"`
		// QuietMinutes is how long a claim's run may go without calling
		// Mergepace before its claim is given back (#62; QuietAfter). 0,
		// the default, is the claim's full length: nothing is given back
		// before the claim ends on its own.
		QuietMinutes int `yaml:"quiet_minutes"`
	} `yaml:"leases"`
	// Merge decides who may merge a pull request (see internal/mergerule).
	// Without it, low-risk changes are merged by agents.
	Merge mergerule.Policy `yaml:"merge"`
	// MergeWritten: the file writes merge rules of its own (a preset, rules
	// or a default under merge:), rather than leaving the built-in ones.
	// Only the built-in ones may adapt to who can approve (#391): rules
	// someone wrote are never changed.
	MergeWritten bool `yaml:"-"`
	// Train is merge.train and merge.train_size: Mergepace's own merge
	// train while the code host's queue is off (docs/design/launch, "Merge
	// train when the code host has no queue"). They are written under
	// merge: but aren't merge rules: they never change what may merge,
	// only how allowed pull requests are merged (readTrain).
	Train Train `yaml:"-"`
	// Merging lets Mergepace merge, by itself, the agents' pull requests
	// the merge rules allow (on by default, decided 2026-11-05). Besides
	// the merge rules check it is the only thing Mergepace writes to a repository,
	// and it needs the GitHub App's Contents and Pull requests permissions
	// to be "Read and write". A repository's Settings page turns it on or
	// off for that repository.
	Merging struct {
		Enabled bool `yaml:"enabled"`
		// StandaloneFolders is merging.standalone_folders (#498): folders
		// whose new files don't make pull requests wait for each other
		// (mergerule.WithoutStandalone). None by default; more is looser.
		StandaloneFolders []string `yaml:"standalone_folders,omitempty"`
		// LinkedFolders is merging.linked_folders (#920): groups of
		// folders, a line each (`backend/migrations + backend/db`), where
		// a change in one counts as a change in all of them for the
		// fresh-base rule (mergerule.Linked). None by default; more is
		// stricter. A list that can't be read links every folder.
		LinkedFolders []string `yaml:"linked_folders,omitempty"`
		// LandLabel is merging.land_label (#1563): the label that lets
		// Mergepace merge a pull request no agent claimed a task for, once
		// the merge rules allow it (internal/landing). "" (the default) is
		// off; a label is looser.
		LandLabel string `yaml:"land_label,omitempty"`
	} `yaml:"merging"`
	// Launch tunes how Mergepace starts agents.
	Launch struct {
		// StartEvent lets launchers of the start event kind start a CI
		// workflow in the repository through its code host (off by
		// default: it writes to the repository's CI, so it is opt-in).
		StartEvent bool `yaml:"start_event"`
	} `yaml:"launch"`
	// Handoff tunes pending hand-offs (#6213): a builder pushed its work
	// but couldn't open the pull request.
	Handoff struct {
		// OpenPullRequest lets Mergepace open that pull request itself,
		// from the branch it saved for the task: true when somebody turned
		// it on (the server's file, the repository's page or its own
		// file). A file that can't be read counts as off.
		OpenPullRequest bool `yaml:"open_pull_request"`
		// OpenPullRequestOff: somebody turned it off in a settings file
		// (false in the server's or the repository's own), so Mergepace's
		// default (on where agents may take tasks, after the repository
		// was told: defaults design, #1917) doesn't apply. It is set from
		// the file's words, never read as a key of its own.
		OpenPullRequestOff bool `yaml:"-"`
	} `yaml:"handoff"`
	// Conflicts turns on conflict fixes (launch design, "A ready-made
	// team", part 2, rule 6b): "on" (the default) or "off". Off starts no
	// builder for an agent's pull request that conflicts with the default
	// branch; Stuck now still lists it. A value Mergepace can't read counts
	// as "off" (ConflictsOn).
	Conflicts string `yaml:"-"` // a repository setting only, not a file key
	// BranchUpdates lets Mergepace merge the default branch into an agent's
	// pull request itself when only that branch moved under it (#3856):
	// "on", "off", or "" for not set, which is on (owner, 2027-01-01;
	// defaults design, #1916). A value set nowhere is Mergepace's default:
	// the server tells each repository before its first update there
	// (internal/newdefaults). A value Mergepace can't read counts as "off"
	// (BranchUpdatesOn).
	BranchUpdates string `yaml:"branch_updates"`
	// DocsTasks turns on docs tasks (launch design, "A ready-made team",
	// part 2): "on" or "off" (the default). They are made only once
	// Docs.Watch is set; a value Mergepace can't read counts as "off".
	DocsTasks string `yaml:"docs_tasks"`
	// Docs says which files docs tasks are about.
	Docs struct {
		// Paths are the docs: a merge that changed none of them while it
		// changed a watched path gets a docs task, whose Paths they are.
		Paths []string `yaml:"paths"`
		// Watch are the paths whose changes need docs. No default: docs
		// tasks wait until it is set.
		Watch []string `yaml:"watch"`
	} `yaml:"docs"`
	// ReleaseNotes turns on release-notes tasks: "off" (the default),
	// "weekly", or "every_N_merges" with N from MinReleaseEvery to
	// MaxReleaseEvery (e.g. "every_20_merges"). A value Mergepace can't
	// read counts as "off".
	ReleaseNotes string `yaml:"release_notes"`
	// ReleaseNotesPath is the file the release notes go in.
	ReleaseNotesPath string `yaml:"release_notes_path"`
	// Mode is the server's mode (trust design, section 1; #1160): what
	// Mergepace does in every repository that sets none of its own:
	// ModeWatchOnly, ModeHandOutWork or ModeFull. Unset is ModeFull, as
	// before modes existed. Only the server's own file counts, and
	// lock.mode says whether a repository may set its own (ServerMode).
	Mode string `yaml:"mode"`
	// Planner says what the planner role may do (launch design, "The
	// planner role"): PlannerOff (the default), PlannerQuestions,
	// PlannerQuestionsAndPlans or PlannerAll. A value Mergepace can't read
	// counts as PlannerOff (PlannerLevel).
	Planner string `yaml:"planner"`
	// RepoFiles says, for each kind of file a repository should have
	// (internal/repofiles), whether it is required, recommended or off (docs/
	// design/projects, "Files a repository should have"). A kind left out is
	// recommended (RepoFilesInForce). Only the server's own file sets it
	// here; levels carry it below.
	RepoFiles map[string]string `yaml:"repo_files"`
	// PlannerDaily is the most planner runs that wrote no task per
	// repository per day (a run that wrote one doesn't count, #4700),
	// MinPlannerDaily to MaxPlannerDaily, inside the daily start budget.
	// A value outside counts as DefaultPlannerDaily, never higher
	// (PlannerDailyStarts).
	PlannerDaily int `yaml:"planner_daily"`
	// PlannerSkipLimit is how many times in 24 hours a task may be skipped
	// for files or After: before the planner is told to pull its task
	// label (planner_skip_limit): MinPlannerSkipLimit (0, the rule is off)
	// to MaxPlannerSkipLimit. A value outside counts as
	// DefaultPlannerSkipLimit (PlannerSkipLimitValue).
	PlannerSkipLimit int `yaml:"planner_skip_limit"`
	// PRChecklist is pr_checklist (#6108): the pull request checklist on
	// the merge rules check, which only reports. Unset fields are the
	// defaults (PRChecklistInForce); a list Mergepace can't use counts as
	// its default.
	PRChecklist prchecks.Settings `yaml:"pr_checklist"`
	// PlannerFollowUpTasks gives the planner's "Follow-ups from #N" issues
	// the task label, so builders take them without a person (launch
	// design, "The planner role"). Off by default; turning it on is looser.
	PlannerFollowUpTasks bool `yaml:"planner_follow_up_tasks"`
	// Ideas says who accepts idea issues (launch design, "A ready-made
	// team" part 4, "Ideas without the owner"): IdeasAsk (the default:
	// they wait for a person) or IdeasDecide (agents may accept them). A
	// value Mergepace can't read counts as IdeasAsk (IdeasLevel).
	Ideas string `yaml:"ideas"`
	// Design says where the repository keeps its designs (launch design,
	// "Ideas without the owner"). Read it with DesignPaths.
	Design struct {
		// Paths are globs for the design documents; the planner's text
		// names them. Left out, empty or unreadable: DefaultDesignPaths.
		// It never changes a rule: the planner writes no files.
		Paths []string `yaml:"paths"`
	} `yaml:"design"`
	// Improver says how often Mergepace may start the improver role,
	// which files bug and idea issues about how the team works (launch
	// design, "A ready-made team" part 2, "Improver"): ImproverOff (the
	// default), ImproverOnceADay or ImproverEvery6Hours. A value
	// Mergepace can't read counts as ImproverOff (ImproverLevel).
	Improver string `yaml:"improver"`
	// ImproverDaily is the most improver starts per repository per day,
	// MinImproverDaily to MaxImproverDaily, inside the daily start
	// budget. A value outside counts as DefaultImproverDaily, never
	// higher (ImproverDailyStarts).
	ImproverDaily int `yaml:"improver_daily"`
	// QA says when Mergepace may start the QA tester role, which uses the
	// app like a person and files bug issues (launch design, "A ready-made
	// team" part 2, "QA tester"): QAOff (the default), QAAfterDeploy or
	// QADaily. A value Mergepace can't read counts as QAOff (QALevel).
	QA string `yaml:"qa"`
	// QAURL is the app's address the QA tester opens (https:// only, see
	// QAURLError). Empty: the deploy fact's address, when there is one.
	// Mergepace never opens it itself.
	QAURL string `yaml:"qa_url"`
	// Security says when Mergepace may start the security reviewer role,
	// which sends its findings to Mergepace only (launch design, "Security
	// reviewer"): SecurityOff (the default), SecurityWeekly or
	// SecurityRiskyMerges. A value Mergepace can't read counts as
	// SecurityOff (SecurityLevel).
	Security string `yaml:"security"`
	// Recovery is when and how Mergepace unsticks stuck work
	// (docs/design/recovery/README.md; config_recovery.go).
	Recovery Recovery `yaml:"recovery"`
	// HelperUses are the switches of what else the helper may do (the
	// recovery design, "Other uses of the helper"; config_helperuses.go).
	HelperUses HelperUses `yaml:"helper_uses"`
	// AppErrors is what happens with errors from the team's own app
	// (docs/design/errors/README.md, "Settings"; config_apperrors.go).
	AppErrors AppErrors `yaml:"app_errors"`
	// LivePage is the server file's live_page (docs/design/visitors, "The
	// live page"; config_livepage.go).
	LivePage LivePage `yaml:"live_page"`
	// WeakSpots is the server file's weak_spots (docs/design/weakspots;
	// config_weakspots.go).
	WeakSpots WeakSpots `yaml:"weak_spots"`
	// SaveWork is save_work: SaveWorkOff (the default, also when left out)
	// or SaveWorkOn. A value Mergepace can't read counts as SaveWorkOff
	// (savework.go).
	SaveWork string `yaml:"save_work"`
	// LeftoverBranches is leftover_branches (#1647): LeftoverOff (the
	// default, also when left out) or how long after its last push an
	// agent's leftover branch is deleted. A value Mergepace can't read
	// counts as LeftoverOff (branchclean.go).
	LeftoverBranches string `yaml:"leftover_branches"`
	// Triage says whether Mergepace may start the triage role when
	// someone without write access opens an issue (launch design,
	// "Triage"): TriageOff (the default) or TriageOn. A value Mergepace
	// can't read counts as TriageOff (TriageLevel).
	Triage string `yaml:"triage"`
	// TriageDaily is the most triage starts per repository per day,
	// MinTriageDaily to MaxTriageDaily, inside the daily start budget. A
	// value outside counts as DefaultTriageDaily, never higher
	// (TriageDailyStarts).
	TriageDaily int `yaml:"triage_daily"`
	// Usage tunes the one usage number (docs/design/usage, "Usage as one
	// number"); usage.WeightsFor reads it.
	Usage struct {
		// Weights are rows by source (the free name a reporter sends), plus
		// DefaultSource for sources without a row. A weight left out of a
		// row comes from the default row, then from the design's defaults.
		Weights map[string]UsageWeights `yaml:"weights"`
	} `yaml:"usage"`
	// HostList is the server file's hosts: (Hosts reads it): the code
	// hosts Mergepace may use. Not set, github.com only.
	HostList []HostEntry `yaml:"hosts"`
	// DocSignIns is the server file's doc_sign_in: the apps workspace
	// admins connect a doc source with by signing in ("Connect with
	// Google"; docs/design/docsources, "Google Docs: a button first").
	// Not set, none: that source isn't offered with a button.
	DocSignIns []DocSignIn `yaml:"doc_sign_in"`
	// Orgs is the server file's orgs: (ServerOrgs reads it): organizations
	// with their linked code accounts and projects, which win over the
	// screens for what they list. Only the server's own file counts.
	Orgs []OrgEntry `yaml:"orgs"`
	// Alerts is accepted here so one file can serve as both the server's
	// file and a repository's own, but the server never acts on it: only a
	// repository's own .mergepace.yml on its default branch turns the
	// status issue on there (RepoAlerts), so the server's file can't
	// switch it on for every repository.
	Alerts Alerts `yaml:"alerts"`
	// Flaky is accepted here for the same reason as Alerts: only a
	// repository's own file turns flaky.issues on (RepoFlakyIssues).
	Flaky Flaky `yaml:"flaky"`
	// Deploy is accepted here for the same reason as Alerts: only a
	// repository's own file names its deploy workflow (RepoDeploy).
	Deploy Deploy `yaml:"deploy"`
	// OrgLimits caps what one organization may add on a shared server
	// (launch design, "Limits per organization on a shared server"). Only
	// the server's own file counts: a repository's .mergepace.yml may
	// carry it, but the server never reads it from there.
	OrgLimits OrgLimits `yaml:"org_limits"`
	// Plans names the plan provider a shared server sells plans through
	// (config_plans.go). Only the server's own file counts.
	Plans Plans `yaml:"plans"`
	// PrivacyFile and TermsFile are text files the operator provides for
	// the /privacy and /terms pages (trust design, section 13). Only the
	// server's own file counts. Unset means no page and no links; a file
	// that can't be read stops the server at start (internal/web).
	PrivacyFile string `yaml:"privacy_file"`
	TermsFile   string `yaml:"terms_file"`
	// Retention is how long the server keeps what it records (usage
	// design, "Retention"). Only the server's own file counts.
	Retention struct {
		// RawDays is how many days raw history is kept: events, launcher
		// starts, and usage reports, reservations and assumed rows. From
		// MinRawDays to MaxRawDays; DefaultRawDays when left out. Stats
		// rows keep their own limits.
		RawDays int `yaml:"raw_days"`
	} `yaml:"retention"`
	// AgentRules are the server's rules for agents (docs/design/projects,
	// "Rules for agents add up"): sent with every task and merge answer to
	// every repository, before the repository's own. Only the server's own
	// file counts. The default is the starter rules (agentrules.Starter);
	// agent_rules: [] turns them off. A block here can't be a principle
	// yet: a principle key (checked_by, when_fails, …) is refused.
	AgentRules []agentrules.Block `yaml:"agent_rules"`
	// AgentReferences are the server's references: documents its rules
	// point to (docs/design/projects, "References: documents the rules
	// point to"), each a doc source, an address there and a title, at most
	// agentrules.MaxReferences. Mergepace reads and pins each one and keeps
	// it in the database. Only the server's own file counts; none by
	// default.
	AgentReferences []agentrules.Reference `yaml:"agent_references"`
	// Kinds are kinds: the server's kinds of work (docs/design/kinds), each
	// a name, the files and labels that call it, what its reviewer looks
	// for and what builders are told. A level setting that adds up: every
	// repository gets these and its levels' own (levels.Kinds). None by
	// default, and an update never adds one. At most reviewkinds.MaxKinds,
	// each checked by reviewkinds.ValidateList: anything else stops the
	// server at start.
	Kinds []reviewkinds.Kind `yaml:"kinds"`
	// MustRead is must_read: what happens when an agent didn't read a
	// reference marked must-read (docs/design/mustread/README.md; #1226).
	MustRead struct {
		// NotReceived is must_read.not_received, a level setting:
		// block_merge, send_back (the default, also when left out) or
		// warn, strictest first. A value Mergepace can't read counts as
		// block_merge (MustReadNotReceivedIn).
		NotReceived string `yaml:"not_received"`
	} `yaml:"must_read"`
	// Outbound lets a server on a private network call some private
	// addresses, and send its calls through a proxy, for the addresses
	// people type in (launcher URLs, trackers, notifiers; trust design,
	// section 9). Server-only: only the server's own file counts, it is
	// never a level setting, and unset keeps the default (no private
	// addresses, no proxy). OutboundRules reads it.
	Outbound struct {
		// Allow are ranges (10.0.0.0/8), addresses or host names.
		Allow []string `yaml:"allow"`
		// Proxy is an http:// or https:// proxy every such call goes
		// through.
		Proxy string `yaml:"proxy"`
	} `yaml:"outbound"`
	// Lock is the server's locks (docs/design/projects, "The server's
	// floor"): lock.merge's floor decides every pull request with each
	// repository's own rules. Only the server's own file counts. The
	// default has the floor (failing tests block every merge, Alex,
	// 2026-10-31); lock: {merge: {mode: open}} turns it off. The other
	// settings' locks are only read and checked here.
	Lock Lock `yaml:"lock"`
}

// retention.raw_days: the fewest, the most and the default number of days.
const (
	MinRawDays     = 90
	MaxRawDays     = 730
	DefaultRawDays = 400
)

// OutboundRules reads outbound for safehttp.SetOutbound. Validate already
// refuses a file whose outbound can't be read.
func (c Config) OutboundRules() (safehttp.Outbound, error) {
	return safehttp.ParseOutbound(c.Outbound.Allow, c.Outbound.Proxy)
}

// DocSignIn is one doc source's sign-in app in the server file's
// doc_sign_in: list.
type DocSignIn struct {
	// Source is the doc source's name (googledocs).
	Source string `yaml:"source"`
	// AppID is the OAuth app's client ID. It isn't a secret.
	AppID string `yaml:"app_id"`
	// SecretEnv is the name of the environment variable that holds the
	// app's secret, never the secret itself.
	SecretEnv string `yaml:"secret_env"`
}

// validateDocSignIns refuses an entry with no source, app_id or secret_env
// name, or a source listed twice.
func (c Config) validateDocSignIns() error {
	seen := map[string]bool{}
	for i, e := range c.DocSignIns {
		where := fmt.Sprintf("doc_sign_in entry %d", i+1)
		src := strings.TrimSpace(e.Source)
		switch {
		case src == "":
			return fmt.Errorf("%s needs source: the doc source it signs in to, such as googledocs", where)
		case seen[src]:
			return fmt.Errorf("%s: %s is listed twice. Keep one", where, src)
		case strings.TrimSpace(e.AppID) == "":
			return fmt.Errorf("%s (%s) needs app_id, the client ID of its OAuth app", where, src)
		case !secretEnvName(e.SecretEnv):
			return fmt.Errorf("%s (%s) needs secret_env: the name of the environment variable that holds the app's secret", where, src)
		}
		seen[src] = true
	}
	return nil
}

// Default returns the settings used when a repository has no file.
func Default() Config {
	var c Config
	c.Agents.BranchPrefixes = []string{"claude/", "codex/", "copilot/", "cursor/", "agent/"}
	c.Agents.BranchName = DefaultBranchName
	c.Generated = []string{"**/*.gen.*", "**/*_gen.go", "**/*.pb.go", "**/generated/**",
		"**/dist/**", "**/*.min.js", "**/*_pb2.py", "**/*_pb2_grpc.py", "**/__generated__/**", "**/*.generated.*"}
	c.Pace.TargetMergeHours = 2
	c.Pace.MinAgents = 1
	c.Pace.MaxAgents = 8
	c.Pace.DailyStarts = 24
	c.Pace.MaxOpenPerFolder = DefaultMaxOpenPerFolder
	c.CI.SettleSeconds = 120
	c.CI.BatchMain = true
	c.Tasks.Label = "agent-ready"
	c.Tasks.UrgentLabel = "agent-urgent"
	c.Tasks.StrongLabel = "agent-strong"
	c.Tasks.LightLabel = "agent-light"
	c.Tasks.QuestionLabel = DefaultQuestionLabel
	c.Tasks.PlanLabel = DefaultPlanLabel
	c.Leases.TTLMinutes = 120
	c.Retention.RawDays = DefaultRawDays
	c.Merging.Enabled = true          // owner, 2026-11-05: on by default (AGENTS.md, Practice)
	c.Handoff.OpenPullRequest = false // not set: on where agents may take tasks (HandoffOpenDefault)
	c.Merge = mergerule.Default()
	c.Train = Train{Mode: TrainAuto, Size: DefaultTrainSize, AtOnce: TrainsAtOnceAuto}
	c.Conflicts = "on"
	c.DocsTasks = "off"
	c.BranchUpdates = "" // not set: on, Mergepace's default (BranchUpdatesDefault)
	c.Docs.Paths = []string{"docs/**", "README*"}
	c.ReleaseNotes = "off"
	c.ReleaseNotesPath = DefaultReleaseNotesPath
	c.Planner = PlannerOff
	c.PlannerDaily = DefaultPlannerDaily
	c.PlannerSkipLimit = DefaultPlannerSkipLimit
	c.Improver = ImproverOff
	c.ImproverDaily = DefaultImproverDaily
	c.QA = QAOff
	c.Security = SecurityOff
	// recovery.helper is left unset: rules only (RecoveryHelper), except
	// on a server with the hosted model, which defaults to it (the
	// recovery design, "Who works it out"; the web server fills it in).
	c.Recovery.Mode = string(recovery.ModeTell)
	c.Triage = TriageOff
	c.TriageDaily = DefaultTriageDaily
	c.Ideas = IdeasAsk
	c.Suggestions.Apply = SuggestionsAuto
	c.AgentRules = agentrules.Starter()
	c.Lock = DefaultLock()
	return c
}

// HandoffOpenDefault reports whether handoff.open_pull_request is left to
// Mergepace's default: nobody turned it on or off in a settings file (a
// person's "off" on the repository's page is settings.Settings'
// OpenPullsOff, which the caller checks). The default is on where agents
// may take tasks, and waits until the repository was told
// (internal/newdefaults; defaults design, #1917).
func (c Config) HandoffOpenDefault() bool {
	return !c.Handoff.OpenPullRequest && !c.Handoff.OpenPullRequestOff
}

// The three re-run settings that are on by default where agents may take
// tasks and the code host lets Mergepace write to CI (defaults design,
// #1918).
const (
	RerunFailedOnMainKey         = "ci.rerun_failed_on_main"
	RerunStoppedOnPullsKey       = "ci.rerun_stopped_on_pulls"
	RerunReportedFlakyOnPullsKey = "ci.rerun_reported_flaky_on_pulls"
)

// RerunKeys are the three re-run settings, in the order Merging shows them.
var RerunKeys = []string{RerunFailedOnMainKey, RerunStoppedOnPullsKey, RerunReportedFlakyOnPullsKey}

// rerunOf is the value of the re-run setting key in c and whether
// somebody chose it; ok is false for another key.
func (c Config) rerunOf(key string) (on, set, ok bool) {
	switch key {
	case RerunFailedOnMainKey:
		return c.CI.RerunFailedOnMain, c.CI.RerunFailedOnMainSet || c.CI.RerunFailedOnMainHeldOff, true
	case RerunStoppedOnPullsKey:
		return c.CI.RerunStoppedOnPulls, c.CI.RerunStoppedOnPullsSet, true
	case RerunReportedFlakyOnPullsKey:
		return c.CI.RerunReportedFlakyOnPulls, c.CI.RerunReportedFlakyOnPullsSet, true
	}
	return false, false, false
}

// RerunDefault reports whether the re-run setting key is left to
// Mergepace's default in c: it isn't on, nobody chose it (the server's
// file, a level, the repository's page), and no lock or "only stricter"
// above holds it off. A false in the repository's own file is the
// caller's to check (RepoRerunOff). An unknown key is never left to the
// default (fail closed).
func (c Config) RerunDefault(key string) bool {
	on, set, ok := c.rerunOf(key)
	return ok && !on && !set
}

// markRerunsSet marks the re-run settings the settings file b names, with
// any value, as chosen: a false there turns Mergepace's default off.
func (c *Config) markRerunsSet(b []byte) {
	named := ciKeysIn(b)
	c.CI.RerunFailedOnMainSet = c.CI.RerunFailedOnMainSet || named["rerun_failed_on_main"]
	c.CI.RerunStoppedOnPullsSet = c.CI.RerunStoppedOnPullsSet || named["rerun_stopped_on_pulls"]
	c.CI.RerunReportedFlakyOnPullsSet = c.CI.RerunReportedFlakyOnPullsSet || named["rerun_reported_flaky_on_pulls"]
}

// The planner setting's values (launch design, "The planner role"), each

// Load reads path over the defaults. A missing file is not an error.
func Load(path string) (Config, error) {
	c, _, err := LoadFile(path, false)
	return c, err
}

// MissingError is a settings file that was named explicitly (--config) but
// doesn't exist. Its message says what to do.
type MissingError struct{ Path string }

func (e *MissingError) Error() string {
	return fmt.Sprintf("%s doesn't exist. Check the path, or leave out --config to use %s if present.", e.Path, FileName)
}

func (e *MissingError) Unwrap() error { return fs.ErrNotExist }

// LoadFile reads path over the defaults and reports whether the file was
// there. A missing file gives the defaults, unless required: a file named
// explicitly must exist (a typo in its path would otherwise silently run
// the default merge rules), and its absence is a *MissingError.
func LoadFile(path string, required bool) (c Config, found bool, err error) {
	c = Default()
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if required {
			return c, false, &MissingError{Path: path}
		}
		return c, false, nil
	}
	if err != nil {
		return c, false, err
	}
	c, err = parse(c, path, b)
	return c, true, err
}

// parse reads b, the contents of path, over c (the defaults).
func parse(c Config, path string, b []byte) (Config, error) {
	c.Merge = mergerule.Policy{} // read as a whole, not over the default rules
	// Unknown keys are refused: a typo in a merge rule (only: instead of
	// only_in:) would otherwise leave a condition out and match everything.
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	// merge.train and merge.train_size sit under merge: without being
	// merge rules: read on their own, and only their "not found" dropped.
	train := readTrain(b)
	// An old file may still have a revert: section (two settings that were
	// planned and never used). It is read and ignored, whatever is in it:
	// merge.auto_revert is the setting that undoes a merge.
	w := struct {
		Config `yaml:",inline"`
		Revert yaml.Node `yaml:"revert"`
	}{Config: c}
	err := train.drop(dec.Decode(&w))
	c = w.Config
	if err != nil && !errors.Is(err, io.EOF) {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	if err := train.apply(&c); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	if _, off := handoffOpenIn(b); off {
		c.Handoff.OpenPullRequestOff = true
	}
	c.markRerunsSet(b)
	c.Tasks.QuestionLabel = strings.TrimSpace(c.Tasks.QuestionLabel)
	c.Tasks.PlanLabel = strings.TrimSpace(c.Tasks.PlanLabel)
	c.AgentRules = agentrules.Clean(c.AgentRules)
	c.AgentReferences = agentrules.CleanReferences(c.AgentReferences)
	c.MergeWritten = c.Merge.Preset != "" || len(c.Merge.Rules) > 0 || c.Merge.Default.Kind != ""
	switch m := c.Merge; {
	case m.Preset == "" && len(m.Rules) == 0 && m.Default.Kind == "":
		c.Merge = mergerule.Default() // no merge section, or only review:, reviewers:, the brake, approval_carries_over:, auto_revert:, agent_checks:, needs_no_tests: or queue:
		// Not part of a preset (#481): review.*, the trusted accounts,
		// the brake, agent_checks (#154), needs_no_tests (#3361) and queue
		// (#723). One written here is never dropped: that would loosen it
		// silently, or (needs_no_tests, queue) change it without a word.
		c.Merge.Review, c.Merge.Reviewers = m.Review, m.Reviewers
		c.Merge.MaxPerHour, c.Merge.StopAfterBreak, c.Merge.FreshBase = m.MaxPerHour, m.StopAfterBreak, m.FreshBase
		c.Merge.ApprovalCarriesOver, c.Merge.AutoRevert = m.ApprovalCarriesOver, m.AutoRevert
		c.Merge.AgentChecks = m.AgentChecks
		c.Merge.NeedsNoTests = m.NeedsNoTests
		c.Merge.Queue = m.Queue
	case len(m.Rules) == 0 && m.Default.Kind == "":
		p, ok := mergerule.Preset(m.Preset) // "preset: name" alone means that preset
		if !ok {
			return c, fmt.Errorf("%s: merge.preset must be one of %v", path, mergerule.PresetNames)
		}
		p.Review, p.Reviewers = m.Review, m.Reviewers // not part of a preset
		p.MaxPerHour, p.StopAfterBreak, p.FreshBase = m.MaxPerHour, m.StopAfterBreak, m.FreshBase
		p.ApprovalCarriesOver, p.AutoRevert = m.ApprovalCarriesOver, m.AutoRevert
		p.AgentChecks = m.AgentChecks
		p.NeedsNoTests = m.NeedsNoTests
		p.Queue = m.Queue
		c.Merge = p
	default:
		c.Merge = m.Normalize() // a preset name only when the rules are that preset's
	}
	return c, c.Validate()
}

// Validate checks values that would make Mergepace misbehave.
func (c Config) Validate() error {
	if err := BranchNameError(c.Agents.BranchName); err != nil {
		return fmt.Errorf("agents.branch_name: %w", err)
	}
	if err := BranchTypesError(c.Agents.BranchTypes); err != nil {
		return fmt.Errorf("agents.branch_types: %w", err)
	}
	if strings.TrimSpace(c.Tasks.Label) == "" {
		return errors.New("tasks.label can't be empty")
	}
	if err := c.validateQuestionLabel(); err != nil {
		return err
	}
	if err := c.validateFocus(); err != nil {
		return err
	}
	if err := c.validateHosts(); err != nil {
		return err
	}
	if err := c.validateDocSignIns(); err != nil {
		return err
	}
	if err := c.validateOrgs(); err != nil {
		return err
	}
	if err := c.validateAgentLabels(); err != nil {
		return err
	}
	if err := OneAtATimeError(c.Routing.OneAtATime); err != nil {
		return fmt.Errorf("routing.one_at_a_time: %w", err)
	}
	if err := TrustedStatusesError(c.CI.TrustedStatuses); err != nil {
		return fmt.Errorf("ci.trusted_statuses: %w", err)
	}
	if err := c.validateTeamTasks(); err != nil {
		return err
	}
	if err := c.Deploy.validate(); err != nil {
		return err
	}
	if !KnownMode(c.Mode) {
		return fmt.Errorf("mode must be one of %s, not %q. Leave it out for full", strings.Join(ModeLevels, ", "), c.Mode)
	}
	if err := RepoFilesError(c.RepoFiles); err != nil {
		return fmt.Errorf("repo_files: %w", err)
	}
	if !KnownPlanner(c.Planner) {
		return fmt.Errorf("planner must be one of %s, not %q", strings.Join(PlannerLevels, ", "), c.Planner)
	}
	if c.PlannerDaily < MinPlannerDaily || c.PlannerDaily > MaxPlannerDaily {
		return fmt.Errorf("planner_daily must be from %d to %d (the default is %d)", MinPlannerDaily, MaxPlannerDaily, DefaultPlannerDaily)
	}
	if c.PlannerSkipLimit < MinPlannerSkipLimit || c.PlannerSkipLimit > MaxPlannerSkipLimit {
		return fmt.Errorf("planner_skip_limit must be from %d to %d (the default is %d, 0 turns it off)", MinPlannerSkipLimit, MaxPlannerSkipLimit, DefaultPlannerSkipLimit)
	}
	if err := c.validateMergeLists(); err != nil {
		return err
	}
	if !KnownIdeas(c.Ideas) {
		return fmt.Errorf("ideas must be one of %s, not %q", strings.Join(IdeasLevels, ", "), c.Ideas)
	}
	if !KnownSuggestions(c.Suggestions.Apply) {
		return fmt.Errorf("suggestions.apply must be one of %s, not %q. Leave it out for %s", strings.Join(SuggestionsLevels, ", "), c.Suggestions.Apply, SuggestionsAuto)
	}
	if !KnownImprover(c.Improver) {
		return fmt.Errorf("improver must be one of %s, not %q", strings.Join(ImproverLevels, ", "), c.Improver)
	}
	if c.ImproverDaily < MinImproverDaily || c.ImproverDaily > MaxImproverDaily {
		return fmt.Errorf("improver_daily must be from %d to %d (the default is %d)", MinImproverDaily, MaxImproverDaily, DefaultImproverDaily)
	}
	if !KnownQA(c.QA) {
		return fmt.Errorf("qa must be one of %s, not %q", strings.Join(QALevels, ", "), c.QA)
	}
	if err := QAURLError(c.QAURL); err != nil {
		return err
	}
	if !KnownSecurity(c.Security) {
		return fmt.Errorf("security must be one of %s, not %q", strings.Join(SecurityLevels, ", "), c.Security)
	}
	if err := RecoveryError(c.Recovery); err != nil {
		return err
	}
	if err := HelperUsesError(c.HelperUses); err != nil {
		return err
	}
	if err := AppErrorsError(c.AppErrors); err != nil {
		return err
	}
	if err := LivePageError(c.LivePage); err != nil {
		return err
	}
	if err := WeakSpotsError(c.WeakSpots); err != nil {
		return err
	}
	if err := PlannerTasksError(c.Tasks.PlannerTasks); err != nil {
		return err
	}
	if err := SaveWorkError(c.SaveWork); err != nil {
		return err
	}
	if err := LeftoverError(c.LeftoverBranches); err != nil {
		return err
	}
	if err := AboutCodeError(c.Prompts.AboutCode); err != nil {
		return err
	}
	if err := MustReadNotReceivedError(c.MustRead.NotReceived); err != nil {
		return err
	}
	if !KnownTriage(c.Triage) {
		return fmt.Errorf("triage must be one of %s, not %q", strings.Join(TriageLevels, ", "), c.Triage)
	}
	if c.TriageDaily < MinTriageDaily || c.TriageDaily > MaxTriageDaily {
		return fmt.Errorf("triage_daily must be from %d to %d (the default is %d)", MinTriageDaily, MaxTriageDaily, DefaultTriageDaily)
	}
	if c.Pace.MinAgents < 1 {
		return errors.New("pace.min_agents must be at least 1")
	}
	if c.Pace.MaxAgents < c.Pace.MinAgents {
		return errors.New("pace.max_agents must be at least pace.min_agents")
	}
	if c.Pace.DailyStarts < 1 || c.Pace.DailyStarts > MaxDailyStarts {
		return fmt.Errorf("pace.daily_starts must be from 1 to %s", wording.Thousands(MaxDailyStarts))
	}
	if c.Pace.MaxOpenPerFolder < MinMaxOpenPerFolder || c.Pace.MaxOpenPerFolder > MaxMaxOpenPerFolder {
		return fmt.Errorf("pace.max_open_per_folder must be from %d to %d", MinMaxOpenPerFolder, MaxMaxOpenPerFolder)
	}
	if c.Pace.TargetMergeHours <= 0 {
		return errors.New("pace.target_merge_hours must be more than 0")
	}
	if c.Leases.TTLMinutes < 1 {
		return errors.New("leases.ttl_minutes must be at least 1")
	}
	if q := c.Leases.QuietMinutes; q != 0 && q < MinQuietMinutes {
		return fmt.Errorf("leases.quiet_minutes must be at least %d, or 0 for the claim's full length", MinQuietMinutes)
	}
	if c.CI.Runners < 0 {
		return errors.New("ci.runners can't be negative")
	}
	if c.CI.SettleSeconds < 0 {
		return errors.New("ci.settle_seconds can't be negative")
	}
	if err := c.Merge.Validate(); err != nil {
		return fmt.Errorf("merge: %w", err)
	}
	if err := c.OrgLimits.validate(); err != nil {
		return err
	}
	if err := PlansError(c.Plans); err != nil {
		return err
	}
	if d := c.Retention.RawDays; d < MinRawDays || d > MaxRawDays {
		return fmt.Errorf("retention.raw_days is %d: give a whole number of days from %d to %d, or leave it out for %d", d, MinRawDays, MaxRawDays, DefaultRawDays)
	}
	for _, f := range []struct{ key, v string }{{"privacy_file", c.PrivacyFile}, {"terms_file", c.TermsFile}} {
		if f.v != "" && strings.TrimSpace(f.v) == "" {
			return fmt.Errorf("%s is only spaces: give the path of a file, or leave it out for no page", f.key)
		}
	}
	if _, err := c.OutboundRules(); err != nil {
		return err
	}
	if err := agentrules.Check("this server (agent_rules)", c.AgentRules); err != nil {
		return err
	}
	if err := checkServerPrinciples(c.AgentRules); err != nil {
		return err
	}
	if err := agentrules.CheckReferences("this server (agent_references)", c.AgentReferences); err != nil {
		return err
	}
	if err := agentrules.CheckPrincipleReferences("this server (agent_rules)", c.AgentRules, c.AgentReferences); err != nil {
		return err
	}
	if err := reviewkinds.ValidateList(c.Kinds); err != nil {
		return fmt.Errorf("kinds: %w", err)
	}
	return validateUsageWeights(c.Usage.Weights)
}

// checkServerPrinciples needs a hand-written id on each principle in the
// server file: Mergepace doesn't write that file, so it can't number them.
// agentrules.Check already refuses an id that isn't p and a number and a
// repeated one; ids are shown with the level ("server:p1"), so they can't
// collide with a repository's own.
func checkServerPrinciples(blocks []agentrules.Block) error {
	for i, b := range blocks {
		if b.IsPrinciple() && strings.TrimSpace(b.ID) == "" {
			return fmt.Errorf("Rule %d (%q) in agent_rules is a principle but has no id. Add an id: line, p and a number no other principle in this file has, like id: p1.", i+1, b.Title)
		}
	}
	return nil
}

// Task source names (tasks design, "Screens": the Sources field).
const (
	SourceGitHub  = "github"
	SourceBuiltin = "builtin"
	SourceHook    = "hook"
)

// SourceOn says whether the task source called name is on: GitHub issues
// alone when Tasks.Sources isn't set.
func (c Config) SourceOn(name string) bool {
	if c.Tasks.Sources == nil {
		return name == SourceGitHub
	}
	for _, s := range c.Tasks.Sources {
		if s == name {
			return true
		}
	}
	return false
}

// OpenPerFolder is "Most open pull requests per folder" in force: the value
// set, DefaultMaxOpenPerFolder when none is set (0), and MinMaxOpenPerFolder,
// the strictest, for a value out of range (fail closed).
func (c Config) OpenPerFolder() int {
	switch n := c.Pace.MaxOpenPerFolder; {
	case n == 0:
		return DefaultMaxOpenPerFolder
	case n >= MinMaxOpenPerFolder && n <= MaxMaxOpenPerFolder:
		return n
	}
	return MinMaxOpenPerFolder
}

// MinQuietMinutes is the shortest leases.quiet_minutes: a run that works
// for a few minutes between calls keeps its claim.
const MinQuietMinutes = 10

// QuietAfter is how long a claim's run may go without calling Mergepace
// before its claim is given back (leases.quiet_minutes, #62), or 0 when no
// claim is given back before it ends on its own: the default (0), and any
// value Mergepace can't read (below MinQuietMinutes, or longer than the
// claim, leases.ttl_minutes) count as the claim's full length, never as a
// shorter time (fail closed: a working run keeps its claim).
func (c Config) QuietAfter() time.Duration {
	q := c.Leases.QuietMinutes
	if q < MinQuietMinutes || q >= c.Leases.TTLMinutes {
		return 0
	}
	return time.Duration(q) * time.Minute
}

// SetupSteps are the names ci.setup_steps lists (Config.CI.SetupSteps).
type SetupSteps []string

// Limits of ci.setup_steps: the most names kept, and the longest name.
const (
	MaxSetupSteps    = 20
	MaxSetupStepName = 200
)

// UnmarshalYAML keeps the names SetupStepsOf keeps; anything else counts
// as not named, never as an error, so one bad entry can't break the file.
func (v *SetupSteps) UnmarshalYAML(n *yaml.Node) error {
	*v = SetupStepsOf(n)
	return nil
}

// SetupStepsOf is the step names n, ci.setup_steps as written, lists:
// only plain text entries of a list (a number, a true or false, a map or
// a null counts as not named: fail closed), each kept exactly as written,
// without empty, too long (MaxSetupStepName bytes) or invalid text or
// one with a control character, without repeats, at most MaxSetupSteps.
func SetupStepsOf(n *yaml.Node) SetupSteps {
	if n == nil || n.Kind != yaml.SequenceNode {
		return nil
	}
	var out SetupSteps
	for _, e := range n.Content {
		if len(out) == MaxSetupSteps {
			break
		}
		if e.Kind != yaml.ScalarNode || e.Tag != "!!str" || !setupStepName(e.Value) || slices.Contains(out, e.Value) {
			continue
		}
		out = append(out, e.Value)
	}
	return out
}

// setupStepName reports whether s may be a setup step's name: text with
// something in it besides spaces, no longer than MaxSetupStepName, valid
// UTF-8, and no control character.
func setupStepName(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= MaxSetupStepName && utf8.ValidString(s) &&
		!strings.ContainsFunc(s, unicode.IsControl)
}

// With is v with more's names added after its own (no repeats), at most
// MaxSetupSteps; neither is changed.
func (v SetupSteps) With(more SetupSteps) SetupSteps {
	out := slices.Clone(v)
	for _, s := range more {
		if len(out) == MaxSetupSteps {
			break
		}
		if setupStepName(s) && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// prompts.about_code's values, strictest first (AboutCodeChoices).
const (
	AboutCodeOff = "off"
	AboutCodeOn  = "on"
)

// AboutCodeChoices are prompts.about_code's values, strictest first: off
// sends agents less.
var AboutCodeChoices = []string{AboutCodeOff, AboutCodeOn}

// CleanAboutCode reads v as one of AboutCodeChoices, ignoring case and
// spaces: left out is on (the default), and a value Mergepace can't read
// is off, the stricter (fail closed).
func CleanAboutCode(v string) string {
	if strings.TrimSpace(v) == "" {
		return AboutCodeOn
	}
	return cleanChoice(AboutCodeChoices, v)
}

// AboutCodeIn reports whether prompts.about_code is on in c.
func (c Config) AboutCodeIn() bool { return CleanAboutCode(c.Prompts.AboutCode) == AboutCodeOn }

// AboutCodeError says what is wrong with v as prompts.about_code, or nil:
// on, off, or left out.
func AboutCodeError(v string) error {
	if v == "" || knownChoice(AboutCodeChoices, v) {
		return nil
	}
	return fmt.Errorf("prompts.about_code must be on or off, not %q. Leave it out for on", v)
}
