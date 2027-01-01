// Package checkmsg writes the words of the merge rules check on a pull
// request (docs/design/messages, "Check on a pull request"): a title that
// is the state word and the reason, then why, Next, the facts as a list,
// the fold "For engineers" and the links. It takes plain facts (what was
// decided, what was read, what holds the pull request) and makes no reads
// of its own; the caller reads and posts. The check's status and
// conclusion are decided here with its words, as they were before the
// words changed.
package checkmsg

import (
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/wording"
)

// MaxTitle is the longest a check's title may be (the design's limit).
const MaxTitle = 60

// Hold is what a hold (the merge brake, the fresh-base rule, a merge
// train, the pause) says on the check: its state word, the reason that
// follows it in the title, why and what next.
type Hold struct {
	State message.State
	What  string
	Why   string
	Next  string
}

// Title is the check's title for h.
func (h Hold) Title() string { return h.Message().Title() }

// Set reports whether h says anything.
func (h Hold) Set() bool { return h.State != message.None }

// Message is h as a message.
func (h Hold) Message() message.Message {
	return message.Message{State: h.State, What: h.What, Why: h.Why, Next: h.Next}
}

// FitTitle is the reason written with format (one %s, for name) after st's
// word, with name shortened so the title stays within MaxTitle: the state
// and the reason stay whole, the name is cut (design, "Left to the
// builder").
func FitTitle(st message.State, format, name string) string {
	room := MaxTitle - len([]rune(message.Message{State: st, What: fmt.Sprintf(format, "")}.Title()))
	return fmt.Sprintf(format, wording.Shorten(name, max(room-1, 1)))
}

// LinkLabel is the words of the link to the pull request's page in
// Mergepace for a check in state st.
func LinkLabel(st message.State) string {
	switch st {
	case message.Waiting, message.NeedsPerson, message.CantTell:
		return "Why it waits"
	case message.Blocked:
		return "Why it's blocked"
	}
	return "See it on Mergepace"
}

// ShortHead is a commit as messages write it: 7 characters, as code.
func ShortHead(sha string) string {
	if sha == "" {
		return ""
	}
	return "`" + wording.ShortSHA(sha, 7) + "`"
}

// Tests is the state of the tests on the head, as the check words it.
type Tests int

const (
	TestsUnknown Tests = iota // not read: no fact about tests
	TestsNone                 // nothing reported yet
	TestsRunning
	TestsPassed
	TestsFailed
	TestsStopped // cancelled, stale or waiting for a person; nothing failed
)

// Input is what the check for one decision says, as plain facts.
type Input struct {
	Head string
	// Allowed: the rules allow the head (after the holds).
	Allowed bool
	// Held: changes are asked on the head, so nothing merges it though the
	// rules allow it (#881).
	Held bool
	// ChangesAsked: a review that counts asks for changes on the head,
	// whether or not the rules allow it.
	ChangesAsked bool
	// ReviewerReading: a reviewer agent's run was handed the head and
	// reads it now.
	ReviewerReading bool
	// MergesItself: Mergepace merges it itself once it is ready (the same
	// predicate as its own merge). Anything not read is false.
	MergesItself bool
	Draft        bool
	// ConflictsWith is the branch the head has a merge conflict with, ""
	// for none: the code host merges it for nobody, and may start no tests
	// on it (some hosts start none on a pull request that conflicts).
	ConflictsWith string
	// WaitsForCI: the rule waits for tests before it decides.
	WaitsForCI bool
	Tests      Tests
	// NotStartedApps names the apps whose check suites have no checks yet,
	// when that is all tests wait for ("" otherwise), and SuiteWait how
	// long Mergepace waits for them.
	NotStartedApps string
	SuiteWait      time.Duration
	// FailedJob and FailedURL: the failed job, when one is known.
	FailedJob, FailedURL string
	// DidNotFinish: a test job was cancelled, timed out or lost its runner; nothing failed.
	DidNotFinish bool
	// SetupStep: the setup step the failing tests stopped in before any
	// test ran ("" when that isn't so).
	SetupStep string
	// Brake: the title saved with a hold, "" when nothing holds it; Hold:
	// that hold's words on the check.
	Brake string
	Hold  Hold
	// ChecksOnly: only the agent's own checks are missing.
	ChecksOnly bool
	// AlertsHold: nothing holds it but security alerts Mergepace can't read.
	AlertsHold bool
	Outcome    mergerule.Outcome
	// Reviewers and Approvals: the reviewer agents and people who approved.
	Reviewers, Approvals int
	// ReviewerStarts: Mergepace can start a reviewer agent here.
	ReviewerStarts bool
	// RuleName and RuleLevel: the rule that decided and where it is from
	// ("this repository", "organization Acme").
	RuleName, RuleLevel string
	// Why, Approved and Needs: the decision's words for engineers; Approved
	// is the sentence of Why that names who approved, left out.
	Why, Approved, Needs string
	// Checklist: the checklist's reminders.
	Checklist []string
}

// Check is a check's status, conclusion and words.
type Check struct {
	Status, Conclusion string
	Message            message.Message
}

// Build is the check for in.
func Build(in Input) Check {
	c := build(in)
	c.Message.Facts = Facts(in)
	c.Message.Detail = Detail(in)
	return c
}

func build(in Input) Check {
	never := in.Outcome.Kind == mergerule.Never
	switch {
	case in.Allowed:
		m := message.Message{State: message.Ready, Why: ReadyWhy(in.Outcome, in.Tests == TestsPassed),
			Next: "A person with write access merges it."}
		if in.MergesItself {
			m.Next = "Nothing to do. Mergepace merges it."
		}
		// The title says what is true now; the conclusion stays what the
		// rules decided, so what may merge doesn't change (#1806).
		if in.ConflictsWith != "" {
			// The rules allow it, but the code host can't merge it.
			m = conflict(in)
		}
		if in.Held {
			// The rules allow it, but neither Mergepace nor can_merge
			// merges it while changes are asked.
			m = changesAsked
		}
		return Check{Status: "completed", Conclusion: "success", Message: m}
	case in.Draft:
		return waiting(message.Message{State: message.Waiting, What: "it's still a draft",
			Why:  "The rules apply once it's ready for review.",
			Next: "Whoever opened it marks it ready for review."})
	case conflictHolds(in):
		return waiting(conflict(in))
	case never && in.WaitsForCI && in.Tests != TestsPassed && in.Tests != TestsUnknown:
		return testsCheck(in)
	case never:
		return failed(message.Message{State: message.Blocked, What: "your rules say nobody merges this",
			Why:  fmt.Sprintf("The rule “%s” lets nothing merge.", in.RuleName),
			Next: "If it should merge, an admin changes the rules."})
	case in.Brake != "":
		h := in.Hold
		if !h.Set() {
			// Every hold names its words; one that doesn't still holds.
			h = Hold{State: message.Waiting, What: "Mergepace holds it for now", Why: in.Brake, Next: "Nothing to do. Mergepace checks again soon."}
		}
		return waiting(h.Message())
	}
	return waiting(Wait(in))
}

// changesAsked is the check's words for a head a reviewer asked changes
// on.
var changesAsked = message.Message{State: message.Waiting, What: "a reviewer asked for changes",
	Why:  "A reviewer asked for changes on this commit. Mergepace doesn't merge it yet.",
	Next: "The agent that built it pushes a fix."}

// conflictHolds says a merge conflict is what holds the head: it waits for
// tests, which may never start on it, or for a reviewer agent, who would
// review it again once the conflict is fixed. Tests that failed or were
// stopped, a hold and a person's approval keep their own words.
func conflictHolds(in Input) bool {
	if in.ConflictsWith == "" {
		return false
	}
	if in.Outcome.Kind == mergerule.Never {
		return in.WaitsForCI && (in.Tests == TestsNone || in.Tests == TestsRunning)
	}
	return in.Outcome.Kind == mergerule.ReviewerAgent && !in.ChecksOnly && in.Brake == ""
}

// conflict is the check's words for a head that conflicts with its base
// branch.
func conflict(in Input) message.Message {
	branch := message.Quote(in.ConflictsWith, 40)
	return message.Message{State: message.Waiting, What: FitTitle(message.Waiting, "it conflicts with %s", strings.Trim(branch, "`")),
		Why:  "It can't merge until its conflict with " + branch + " is fixed, and tests may not start before that.",
		Next: "Whoever built it merges " + branch + " into its branch, fixes the conflict and pushes."}
}

func waiting(m message.Message) Check { return Check{Status: "in_progress", Message: m} }

func failed(m message.Message) Check {
	return Check{Status: "completed", Conclusion: "failure", Message: m}
}

// DidNotFinish is the check for tests where a job was cancelled or timed
// out and nothing failed a test (#84).
var DidNotFinish = message.Message{State: message.Blocked, What: "tests didn't finish",
	Why:  "A test job was cancelled, timed out or lost its runner before it finished. Nothing failed.",
	Next: "Someone with write access runs the tests again once."}

// setupFailedCheck is the check for tests that stopped in the setup step
// step before any test ran: nothing in the code failed a test (#894).
func setupFailedCheck(step string) message.Message {
	return message.Message{State: message.Blocked, What: "tests didn't run",
		Why:  "The setup step " + message.Quote(step, 80) + " failed before any test ran. Nothing in the code failed a test.",
		Next: "Someone with write access runs the tests again once."}
}

// testsCheck is the check for a rule that waits for tests that haven't
// passed.
func testsCheck(in Input) Check {
	switch in.Tests {
	case TestsRunning:
		m := message.Message{State: message.Waiting, What: "tests are running",
			Why:  "Tests are running on the latest commit.",
			Next: "Nothing to do. Mergepace checks again when they finish."}
		if in.NotStartedApps != "" {
			m = message.Message{State: message.Waiting, What: "tests haven't started",
				Why:  fmt.Sprintf("No checks from %s yet. Mergepace waits up to %d min for them to start.", in.NotStartedApps, int(in.SuiteWait/time.Minute)),
				Next: "Nothing to do. Mergepace checks again when they start."}
		}
		return waiting(m)
	case TestsStopped:
		return failed(message.Message{State: message.Blocked, What: "tests were stopped",
			Why:  "A test on the latest commit was cancelled, went stale or waits for a person. Nothing in the code needs a fix.",
			Next: "Someone with write access runs the tests again."})
	case TestsFailed:
		if in.DidNotFinish {
			return failed(DidNotFinish)
		}
		if in.SetupStep != "" {
			return failed(setupFailedCheck(in.SetupStep))
		}
		// Still a failure (it mustn't read as green or waiting), but named
		// for its cause, so it isn't taken for a second failure (#910).
		m := message.Message{State: message.Blocked, What: "tests failed",
			Why:  "Tests failed on the latest commit.",
			Next: "Whoever built it fixes the failure and pushes, or someone runs the tests again."}
		if in.FailedJob != "" {
			m.Why = message.Quote(in.FailedJob, 80) + " failed on the latest commit."
			if in.FailedURL != "" {
				m.Action = &message.Action{Label: "See what failed", URL: in.FailedURL}
			}
		}
		return failed(m)
	}
	return waiting(message.Message{State: message.Waiting, What: "tests haven't started",
		Why:  "No tests have reported on the latest commit yet.",
		Next: "Nothing to do. Mergepace checks again when they start."})
}

// ReadyWhy says why a head the rules allow is ready, with o the outcome of
// its rule and passed whether its tests passed.
func ReadyWhy(o mergerule.Outcome, passed bool) string {
	tests := "tests passed"
	if !passed {
		tests = "no tests are needed for these files"
	}
	switch o.Kind {
	case mergerule.ReviewerAgent:
		if n := o.ReviewersNeeded(); n > 1 {
			return fmt.Sprintf("It has the %d approvals it needs and %s.", n, tests)
		}
		return "It has the approval it needs and " + tests + "."
	case mergerule.People:
		if n := o.PeopleNeeded(); n > 1 {
			return fmt.Sprintf("%d people approved it and %s.", n, tests)
		}
		return "A person approved it and " + tests + "."
	}
	return strings.ToUpper(tests[:1]) + tests[1:] + ", and your rules ask for no review here."
}

// Wait is the check's words for a head that waits on what its rule asks:
// approvals, or the agent's own checks.
func Wait(in Input) message.Message {
	name := "“" + in.RuleName + "”"
	if in.RuleName == "" {
		name = "“Everything else”"
	}
	if in.ChecksOnly {
		return message.Message{State: message.Waiting, What: "the agent must report its checks",
			Why:  "These rules need the agent's own checks to pass on the latest commit.",
			Next: "The agent that built it reports the checks it ran."}
	}
	if in.ChangesAsked {
		return changesAsked
	}
	if in.AlertsHold && !(in.Outcome.Kind == mergerule.ReviewerAgent && in.ReviewerStarts) { // one that starts reads it anyway
		return message.Message{State: message.NeedsPerson, What: "turn on security alerts",
			Why:  "Mergepace can't read this repository's security alerts, so it goes on as if one were open. Nothing else holds this change.",
			Next: "An admin turns security alerts on for the repository, or a reviewer or a person approves it."}
	}
	switch in.Outcome.Kind {
	case mergerule.ReviewerAgent:
		need := in.Outcome.ReviewersNeeded()
		m := message.Message{State: message.Waiting, What: "a reviewer agent must approve",
			Why:  "The rule " + name + " needs a reviewer agent's approval.",
			Next: "Nothing to do. Mergepace starts a reviewer agent."}
		if need > 1 {
			m.What = fmt.Sprintf("reviewer agents, %d of %d approved", in.Reviewers, need)
			m.Why = fmt.Sprintf("The rule %s needs %d reviewer agents to approve.", name, need)
			m.Next = "Nothing to do. Mergepace starts reviewer agents."
		}
		if in.ReviewerReading {
			m.What = "a reviewer agent is reviewing it"
			m.Why = "A reviewer agent is reading it."
			m.Next = "Nothing to do. Mergepace checks again when it gives its verdict."
			if need > 1 {
				m.What = fmt.Sprintf("reviewer agents, %d of %d approved", in.Reviewers, need)
				m.Why = fmt.Sprintf("A reviewer agent is reading it. The rule %s needs %d reviewer agents to approve.", name, need)
			}
			return m
		}
		if !in.ReviewerStarts {
			m.State, m.What = message.NeedsPerson, "start a reviewer"
			m.Next = "A person starts a reviewer agent, or a person with write access approves it."
		}
		return m
	case mergerule.People:
		need := in.Outcome.PeopleNeeded()
		m := message.Message{State: message.NeedsPerson, What: "approve it",
			Why:  "The rule " + name + " needs a person's approval.",
			Next: "A person with write access approves it."}
		if need > 1 {
			m.What = fmt.Sprintf("%d of %d approved", in.Approvals, need)
			m.Why = fmt.Sprintf("The rule %s needs %d people to approve.", name, need)
			m.Next = "People with write access approve it."
		}
		if in.RuleName == "Setup change" {
			m.Why = "Mergepace opened it to change the setup, so a person approves it."
		}
		return m
	}
	return message.Message{State: message.Waiting, What: "the rules aren't met yet",
		Why:  "The rule " + name + " isn't met on the latest commit.",
		Next: "Nothing to do. Mergepace checks again when something changes."}
}

// Facts is the check's list: the tests, the approvals the rule asks for,
// and what is asked or missing.
func Facts(in Input) []message.Fact {
	var out []message.Fact
	switch {
	case in.Tests == TestsPassed:
		out = append(out, message.Fact{Mark: '✓', Text: "Tests passed"})
	case in.Tests == TestsNone && in.Allowed:
		out = append(out, message.Fact{Mark: '✓', Text: "No tests needed"})
	case in.Tests == TestsRunning:
		out = append(out, message.Fact{Mark: '!', Text: "Tests: running"})
	case in.Tests == TestsFailed:
		out = append(out, message.Fact{Mark: '✗', Text: "Tests failed"})
	case in.Tests == TestsStopped:
		out = append(out, message.Fact{Mark: '✗', Text: "Tests were stopped"})
	case in.Tests == TestsNone:
		out = append(out, message.Fact{Mark: '!', Text: "Tests: not started"})
	}
	if !in.Draft {
		need, got := in.Outcome.ReviewersNeeded(), in.Reviewers
		if in.Outcome.Kind == mergerule.People {
			need, got = in.Outcome.PeopleNeeded(), in.Approvals
		}
		if in.Allowed {
			got = max(got, need) // it is allowed: what it asks is in
		}
		if need > 0 {
			mark := '!'
			if got >= need {
				mark = '✓'
			}
			out = append(out, message.Fact{Mark: mark, Text: fmt.Sprintf("Approvals: %d of %d", min(got, need), need)})
		}
	}
	if in.Held || in.ChangesAsked {
		out = append(out, message.Fact{Mark: '!', Text: "Changes asked on the latest commit"})
	}
	if in.ConflictsWith != "" {
		out = append(out, message.Fact{Mark: '!', Text: "Conflicts with " + message.Quote(in.ConflictsWith, 40)})
	}
	for _, r := range in.Checklist {
		// The checklist only reminds (#6108): it never holds the merge.
		out = append(out, message.Fact{Mark: '!', Text: "Reminder: " + r})
	}
	return out
}

// Detail is the fold for engineers: the rule and its level, the commit,
// and the rules' own words. Who approved is left out: the check is public,
// and the task page names them for people who may see it
// (docs/design/messages, "Safety").
func Detail(in Input) []string {
	var out []string
	line := ""
	if in.RuleName != "" {
		line = fmt.Sprintf("Rule: “%s”, from %s.", in.RuleName, in.RuleLevel)
	}
	if h := ShortHead(in.Head); h != "" {
		line = strings.TrimSpace(line + " Commit " + h + ".")
	}
	if line != "" {
		out = append(out, line)
	}
	if why := PublicWhy(in.Why, in.Approved); why != "" {
		out = append(out, "Decided: "+why)
	}
	if in.Needs != "" {
		out = append(out, "Needs: "+in.Needs)
	}
	if len(in.Checklist) > 0 {
		out = append(out, "The pull request checklist only reminds: it doesn't hold the merge.")
	}
	return out
}

// PublicWhy is why without approved, the sentence that names who approved.
func PublicWhy(why, approved string) string {
	if approved == "" {
		return strings.TrimSpace(why)
	}
	return strings.TrimSpace(strings.Replace(why, approved, "", 1))
}

// UndecidedWhy is why the rules can't be applied to a head until something
// on it changes.
type UndecidedWhy int

const (
	UndecidedOther UndecidedWhy = iota
	TooManyReviews
	TooManyClaims
	NoDatabase
)

// Undecided is the check's words for a head the rules can't be applied to
// until something on it changes, with decided the rules' own words.
func Undecided(why UndecidedWhy, head, decided string) message.Message {
	m := message.Message{State: message.CantTell, What: "whether this can merge",
		Why:  "Mergepace couldn't decide on the latest commit, so it doesn't merge it.",
		Next: "Nothing to do. Mergepace decides again on the next push or review."}
	switch why {
	case TooManyReviews:
		m.What = "too many reviews to read"
		m.Why = "It has more than 1,000 reviews, so Mergepace can't read the newest ones."
		m.Next = "Open a new pull request with this change."
	case TooManyClaims:
		m.What = "who built it"
		m.Why = "Too many tasks were taken here while it was open. Mergepace can't tell which agent built it."
		m.Next = "Open a new pull request with this change, and ask for a review there."
	case NoDatabase:
		m.What = "Mergepace's database is down"
		m.Why = "Without its database Mergepace can't tell which agent built it."
		m.Next = "Whoever runs Mergepace sets up its database."
	}
	m.Detail = []string{"Commit " + ShortHead(head) + ".", "Decided: " + decided}
	return m
}

// RulesChanged is a held result's check, posted while the rules or the
// settings they read changed and the pull request is checked again.
var RulesChanged = message.Message{State: message.Waiting, What: "rules changed, checking again",
	Why:  "The merge rules or the settings they read changed. Nothing merges on the earlier result.",
	Next: "Nothing to do. Mergepace checks this pull request again now."}

// The holds' words on the check, one each, so the table test reads every
// one of them.

// MainUnread: whether tests pass on main can't be read.
var MainUnread = Hold{State: message.CantTell, What: "main's tests couldn't be read",
	Why:  "Mergepace couldn't read whether tests pass on `main`, so nothing merges until it can.",
	Next: "Nothing to do. Mergepace reads `main` again within 1 minute."}

// MainRed: tests fail on main (what, "\"ci\" failed") since since;
// unrecognised when the pull request says it fixes main but isn't the
// fix-main task's (#3061).
func MainRed(what, since string, unrecognised bool) Hold {
	h := Hold{State: message.Waiting, What: "main is broken since " + since,
		Why:  what + " on `main`, so only the fix for `main` merges.",
		Next: "Nothing to do until tests pass on `main`. Mergepace then checks this pull request again."}
	if unrecognised {
		h.Why += " This one says it fixes `main`, but it isn't on the branch of the task that fixes it."
		h.Next = "Move its change to that task's branch, or close it."
	}
	return h
}

// FreshUnread: which pull requests in the same folders go first can't be
// read.
var FreshUnread = Hold{State: message.CantTell, What: "which one merges first",
	Why:  "Mergepace couldn't read which pull requests in these folders go first. It waits until it can.",
	Next: "Nothing to do. Mergepace reads it again within 1 minute."}

// FreshFull: n pull requests, the most noted, were let through to merge
// within passFor, so this one waits (#4511).
func FreshFull(n int, passFor time.Duration) Hold {
	return Hold{State: message.Waiting, What: "too many merging here at once",
		Why:  fmt.Sprintf("%d pull requests here may merge in the next %s. This one waits its turn.", n, wording.Duration(passFor)),
		Next: "Nothing to do. Mergepace looks again within 1 minute."}
}

// FreshFirst: #other, changing the same folders (folders, as "folder
// internal/web"), goes first.
func FreshFirst(other int, folders string) Hold {
	return Hold{State: message.Waiting, What: fmt.Sprintf("#%d merges first", other),
		Why:  fmt.Sprintf("#%d changes the same %s and may merge now. Two pull requests in one folder never merge on the same tests.", other, folders),
		Next: fmt.Sprintf("Nothing to do yet. Once #%d merges, the branch is updated so tests run with it.", other)}
}

// FreshBase: the base branch (branch, "" when unknown) moved under the
// pull request in folders (as "folder internal/web"; anyFolder when it may
// change any folder), or what changed on it can't be read (unknown).
func FreshBase(unknown bool, branch, folders string, anyFolder bool) Hold {
	// The branch's name is outside text: quoted as code, as everywhere.
	code := message.Quote(branch, 40)
	name := strings.Trim(code, "`")
	if branch == "" {
		name, code = "base branch", "the base branch"
	}
	if unknown {
		on := name
		if branch == "" {
			on = code
		}
		return Hold{State: message.CantTell, What: "what changed on " + on,
			Why:  "Mergepace couldn't read what changed on " + code + " since the tests ran. It doesn't merge until it can.",
			Next: "Nothing to do. Mergepace reads it again within 1 minute."}
	}
	where := "in " + folders
	if anyFolder {
		where = "in every folder"
	}
	return Hold{State: message.Waiting, What: FitTitle(message.Waiting, "tests must run with the latest %s", name),
		Why:  strings.ToUpper(code[:1]) + code[1:] + " has changed " + where + " since the tests ran.",
		Next: "An agent updates the branch, or anyone with write access presses Update branch. Then tests run on both together."}
}

// Train: in the running merge train with others more pull requests, on
// branch; now false while it waits for a later half of a red train.
func Train(others int, branch string, now bool) Hold {
	if !now {
		return Hold{State: message.Waiting, What: "being tested again in a smaller group",
			Why:  "Its group failed its tests. Mergepace tests it again in a smaller group.",
			Next: "Nothing to do. Mergepace merges it once its group's tests pass."}
	}
	h := Hold{State: message.Waiting, What: "being tested together with " + wording.Count(others, "other", "others"),
		Why:  fmt.Sprintf("Its tests run together with %s on %s.", wording.Count(others, "other pull request", "other pull requests"), message.Quote(branch, 40)),
		Next: "Nothing to do. Mergepace merges them once those tests pass."}
	if others < 1 {
		h.What, h.Why = "being tested on its own", fmt.Sprintf("Its tests run on %s in a group of its own.", message.Quote(branch, 40))
	}
	return h
}

// Paused: merging is paused until until (zero: until an admin resumes it)
// while held, another hold, also holds the pull request.
func Paused(until, now time.Time, held Hold) Hold {
	h := Hold{State: message.NeedsPerson, What: "merging is paused",
		Why: "Someone with write access paused this repository, so nothing merges.", Next: "An admin resumes merging."}
	if !until.IsZero() {
		at := wording.Time(now, until)
		h = Hold{State: message.Waiting, What: "merging is paused until " + at,
			Why: "Someone with write access paused this repository, so nothing merges.", Next: "Nothing to do. Merging starts again at " + at + "."}
	}
	if held.Set() {
		h.Why += " " + held.Why
	}
	return h
}

// SettingsUnread: the settings at levels the rules use aren't read yet.
var SettingsUnread = Hold{State: message.CantTell, What: "the settings couldn't be read",
	Why:  "Mergepace is still reading the settings these rules use, so nothing merges yet.",
	Next: "Nothing to do. Mergepace checks again once they are read."}

// Principles is what the rule-checked principles on the head say.
type Principles struct {
	// Holds: a failing or unread principle keeps it from merging.
	Holds bool
	// Unread: the rules for agents couldn't be read.
	Unread bool
	// Failing and Waiting: the titles of the principles that fail with
	// Block merge or Send back, and of those that wait for a review; ""
	// for one the public check doesn't name.
	Failing, Waiting []string
	// ReviewerStarts: Mergepace starts the reviewer the waiting ones need.
	ReviewerStarts bool
	// Text: their lines, for the fold.
	Text string
}

// ApplyPrinciples puts p on c: a failing principle makes it a failure (a
// check that already fails keeps its words), principles that can't be read
// or wait for a review keep it waiting (one that already waits keeps its
// words), and the lines go into the fold for engineers.
func ApplyPrinciples(c *Check, p Principles) {
	if p.Text == "" {
		return
	}
	m := &c.Message
	switch {
	case !p.Holds || c.Conclusion == "failure":
	case len(p.Failing) > 0:
		c.Status, c.Conclusion = "completed", "failure"
		m.State, m.What = message.Blocked, fmt.Sprintf("fails %d house rules", len(p.Failing))
		m.Why = fmt.Sprintf("The latest commit breaks %d of this repository's house rules.", len(p.Failing))
		if t := p.Failing[0]; len(p.Failing) == 1 {
			m.What, m.Why = "fails a house rule", "The latest commit breaks one of this repository's house rules."
			if t != "" {
				m.What = FitTitle(message.Blocked, "fails “%s”", t)
				m.Why = "The latest commit breaks the house rule “" + t + "”."
			}
		}
		m.Next = "Whoever built it fixes what fails and pushes."
	case p.Unread || c.Status != "in_progress":
		c.Status, c.Conclusion = "in_progress", ""
		m.Action = nil
		n := wording.Count(len(p.Waiting), "house rule", "house rules")
		switch {
		case p.Unread:
			m.State, m.What = message.CantTell, "the house rules couldn't be read"
			m.Why = "Mergepace couldn't read this repository's house rules, so it doesn't merge this yet."
			m.Next = "Nothing to do. Mergepace reads them again soon."
		case len(p.Waiting) == 1 && p.Waiting[0] != "":
			m.State, m.What = message.Waiting, FitTitle(message.Waiting, "a review of “%s”", p.Waiting[0])
			m.Why = "A reviewer answers “" + p.Waiting[0] + "” on the latest commit."
			m.Next = reviewerNext(p.ReviewerStarts, "it")
		default:
			m.State, m.What = message.Waiting, "a review of "+n
			m.Why = "A reviewer answers " + n + " on the latest commit."
			m.Next = reviewerNext(p.ReviewerStarts, "them")
		}
	}
	if m.State == message.Waiting && !p.ReviewerStarts {
		// Nothing moves until a person acts, so the title says so.
		m.State, m.What = message.NeedsPerson, "start a reviewer"
		m.Why = "No reviewer agent starts by itself here."
	}
	m.Detail = append(m.Detail, p.Text)
}

// reviewerNext is what to do about principles (it or them) that wait for a
// review: nothing where Mergepace starts the reviewer.
func reviewerNext(starts bool, them string) string {
	if starts {
		return "Nothing to do. Mergepace starts a reviewer once tests pass, and it answers " + them + " in its review."
	}
	return "A person reviews it, or an admin adds an agent that reviews on the Agents page."
}

// Watch makes c neutral, for Watch only: the check never holds a merge
// (hosts count a neutral check as passing) and says what Mergepace would
// do, wouldMerge or wait. What the check would say otherwise goes first in
// the fold.
func Watch(c *Check, wouldMerge bool) {
	m := &c.Message
	would := strings.TrimSpace(m.Title() + ". " + m.Why)
	what := "it would wait"
	if wouldMerge {
		what = "it would merge"
	}
	c.Status, c.Conclusion = "completed", "neutral"
	m.State, m.What, m.Action = message.WatchingOnly, what, nil
	m.Why = "Mergepace only watches this repository, so this check never holds a merge."
	m.Next = "Nothing to do. Mergepace changes nothing here."
	m.Detail = append([]string{"Without Watch only: " + would}, m.Detail...)
}
