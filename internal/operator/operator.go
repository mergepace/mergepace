// Package operator holds the rules for what becomes an operator case
// (docs/design/operator/README.md, "What becomes a case"). It has the
// rules only: no pages, no store and no clock of its own, so every
// function takes the time it needs.
package operator

import "time"

// Source is where a case comes from.
type Source string

const (
	Stuck  Source = "stuck"
	Error  Source = "error"
	Report Source = "report"
	Plan   Source = "plan"
)

// Found is one thing that is due to become a case.
type Found struct {
	Kind  string
	Ref   string
	Since time.Time
}

const (
	// StuckAfter is how long a thing stays stuck after recovery's turn
	// came before it becomes a case.
	StuckAfter = 2 * time.Hour
	// RecoverAfterOff is recovery's turn when recovery is off.
	RecoverAfterOff = 30 * time.Minute
	// QuietFor is how long an error must stay away, on a newer version,
	// before its case closes.
	QuietFor = 48 * time.Hour
)

// ErrorOver reports whether a server error's case may close: the error
// was last seen at least QuietFor ago, on another version than the one
// running now. An unknown time or version never ends it.
func ErrorOver(lastSeen time.Time, seenOn, running string, now time.Time) bool {
	if lastSeen.IsZero() || running == "" || running == seenOn {
		return false
	}
	return now.Sub(lastSeen) >= QuietFor
}
