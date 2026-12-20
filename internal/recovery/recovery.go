// Package recovery is the pure core of recovery when work stops
// (docs/design/recovery/README.md): it builds the case a helper reads from
// Mergepace's own facts, lists the safe actions that apply, checks a
// helper's answer and decides what to do with it, and says when the next
// check for a repository is due.
//
// Nothing here reads a database, a code host, a model or a clock: the
// caller passes the facts, the raw answer and the time, so the same inputs
// always give the same result. Acting on a decision (running an action
// through its button's function, telling people, saving tries) is the
// caller's job.
//
// A case never holds outside text (titles, bodies, comments, logs), names
// of people, email addresses or secrets: only kinds, numbered refs, counts,
// durations and Mergepace's own fixed words. The rules' own Why and Fix go
// to people, not to the helper, because they can quote test and account
// names.
package recovery

import (
	"regexp"
	"time"
)

// Mode is what an organization chose for stuck work.
type Mode string

const (
	// ModeOff: rules only, as before recovery.
	ModeOff Mode = "off"
	// ModeTell: tell people; never act. The default.
	ModeTell Mode = "tell"
	// ModeFix: do one safe action when sure, then tell people.
	ModeFix Mode = "fix"
)

// ParseMode reads a saved mode. Anything it doesn't know, an empty value
// included, is ModeTell: an unreadable value never turns acting on (fail
// closed).
func ParseMode(s string) Mode {
	switch Mode(s) {
	case ModeOff, ModeTell, ModeFix:
		return Mode(s)
	}
	return ModeTell
}

// Helper is who works out the cause.
type Helper string

const (
	// HelperRules: no model; the rules' own words.
	HelperRules Helper = "rules"
	// HelperHosted: the hosted service's model.
	HelperHosted Helper = "hosted"
	// HelperModel: the organization's own model connection.
	HelperModel Helper = "model"
	// HelperAgent: the organization's own agent, in the recovery role.
	HelperAgent Helper = "agent"
)

// Action is one action from the safe list.
type Action string

// The safe list (design, "The safe list"). Nothing else is ever done.
const (
	HandOutAgain    Action = "hand_out_again"
	PauseConnection Action = "pause_connection"
	UpdateBranch    Action = "update_branch"
	RunAgain        Action = "run_again"
	EndClaim        Action = "end_claim"
	StartFixer      Action = "start_fixer"
	RecheckMerge    Action = "recheck_merge"
	AskPerson       Action = "ask_person"
)

// SafeList is every action a helper may name, ask_person last.
var SafeList = []Action{HandOutAgain, PauseConnection, UpdateBranch, RunAgain, EndClaim, StartFixer, RecheckMerge, AskPerson}

// perDay marks the actions whose limit is once per target per day rather
// than once per condition (a head, a claim, a connection).
var perDay = map[Action]bool{HandOutAgain: true, StartFixer: true}

// Limits.
const (
	// DefaultRecoverAfter is how long a stuck thing lasts before a check.
	DefaultRecoverAfter = 30 * time.Minute
	MinRecoverAfter     = 10 * time.Minute
	MaxRecoverAfter     = 24 * time.Hour
	// DefaultActionsADay is the most actions a day per repository.
	DefaultActionsADay = 10
	MinActionsADay     = 1
	MaxActionsADay     = 50
	// FastEndsToPause is how many of a connection's last starts in a row
	// must have ended at once, or never called in, before pausing it is
	// offered.
	FastEndsToPause = 3
	// MaxCaseBytes is the most a rendered case may be (about 4,000
	// tokens); the oldest lines are cut first.
	MaxCaseBytes = 12000
	// MaxCauseRunes is the most of a helper's cause that is kept.
	MaxCauseRunes = 300
	// MaxAnswerBytes is the most of a raw answer that is read at all.
	MaxAnswerBytes = 8000
)

// ClampRecoverAfter keeps a Recover after setting in its range; zero is
// the default.
func ClampRecoverAfter(d time.Duration) time.Duration {
	if d == 0 {
		return DefaultRecoverAfter
	}
	return min(max(d, MinRecoverAfter), MaxRecoverAfter)
}

// ClampActionsADay keeps a Most actions a day setting in its range; zero
// is the default.
func ClampActionsADay(n int) int {
	if n == 0 {
		return DefaultActionsADay
	}
	return min(max(n, MinActionsADay), MaxActionsADay)
}

// refRe is the only shape of ref a case carries: numbers, main, a
// connection's number. Anything else (a branch name, a repository, a task
// from another tracker) is outside text and is left out.
var refRe = regexp.MustCompile(`^(PR #[0-9]{1,9}|#[0-9]{1,9}|main|connection [0-9]{1,4})$`)

// cleanRef returns r when it has a ref's shape, "" otherwise.
func cleanRef(r string) string {
	if refRe.MatchString(r) {
		return r
	}
	return ""
}

// CleanRef is r when it has a ref's shape (a number, main, a connection's
// number), "" otherwise: what a case keeps of a ref.
func CleanRef(r string) string { return cleanRef(r) }
