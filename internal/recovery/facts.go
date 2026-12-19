package recovery

import (
	"regexp"
	"time"
)

// Facts is what Mergepace knows about one repository, as the caller reads
// it from saved state. Only these fields reach a case, and each is cleaned
// first: refs must have a ref's shape, kinds and reasons must be plain
// tokens. Nothing in Facts is read as an instruction.
type Facts struct {
	Now time.Time

	// Items are the stuck items (stuck.Find), most urgent first: kind
	// (a stuck kind), ref and since. Their Why and Fix are for people and
	// are not passed here.
	Items []Item
	// Findings are the watchdog's findings; Tried is set when the finding
	// carries a NeedsYou line (its self-heal was tried and didn't help).
	Findings []Finding

	MainRed      bool
	MainRedSince time.Time
	MergeStop    bool

	// Target, Working: agents the pace wants and agents working now.
	Target, Working int
	// StartsToday, StartBudget: starts today and the day's budget.
	StartsToday, StartBudget int

	Connections []Connection
	// Starts are the last starts, newest first.
	Starts []Start
	Claims []Claim
	Holds  []Hold

	// Targets the safe actions may name, as saved facts say they are now.
	SetAside   []string // tasks set aside: hand_out_again
	Behind     []string // pull requests red only from a stale base: update_branch
	RunAgainOn []string // pull requests with a cancelled or flaky check: run_again
	// EndClaimOn: ending a dead claim is available (#120 shipped).
	EndClaimOn bool
	// FixerLeft are the targets ("main", "PR #12") whose head still
	// has a fixer try left: start_fixer uses one of those tries and never
	// adds one, so it is offered only for these.
	FixerLeft map[string]bool

	// Conds names the condition each target is in now (a head commit, a
	// claim ID, a connection's pause count), so an action is tried once
	// per condition. A target with no condition counts as one condition.
	Conds map[string]string
	// Tried holds the keys (TryKey) of actions already tried.
	Tried map[string]bool
	// ActionsToday is how many actions ran today; ActionsADay the cap
	// (0: the default).
	ActionsToday, ActionsADay int
}

// Item is one stuck item.
type Item struct {
	Kind  string
	Ref   string
	Since time.Time
}

// Finding is one watchdog finding.
type Finding struct {
	Invariant string
	Ref       string
	Since     time.Time
	Tried     bool
}

// Connection is one agent connection, by number (never its name).
type Connection struct {
	Num    int
	Kind   string // the adapter's kind, a plain token
	Paused bool
	Silent bool
	// LastEnds are how its last starts ended, newest first.
	LastEnds []End
}

// End is how a start ended.
type End string

const (
	EndRunning  End = "running"
	EndDone     End = "done"
	EndGaveBack End = "gave_back"
	EndFast     End = "ended_at_once"
	EndNoCallIn End = "never_called_in"
	EndRefused  End = "refused"
)

// Start is one recent start.
type Start struct {
	Role string
	Conn int
	Ref  string
	End  End
	Ran  time.Duration
	At   time.Time
}

// Claim is one claim on a task.
type Claim struct {
	Ref      string
	Conn     int
	LastCall time.Time
	Quiet    bool
}

// Hold is one hold on a task or pull request, with its reason as a plain
// token (a holds kind, not a sentence).
type Hold struct {
	Ref    string
	Reason string
}

var tokenRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

// cleanToken returns s when it is a plain lower-case token, "" otherwise.
func cleanToken(s string) string {
	if tokenRe.MatchString(s) {
		return s
	}
	return ""
}

func cleanEnd(e End) End {
	switch e {
	case EndRunning, EndDone, EndGaveBack, EndFast, EndNoCallIn, EndRefused:
		return e
	}
	return ""
}
