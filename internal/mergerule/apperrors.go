package mergerule

import (
	"strings"

	"github.com/mergepace/mergepace/internal/apperrors"
)

// ErrorFixLine is the name of the decision a pull request for a task made
// from an error in the team's app gets when the rules asked for less than
// an approval (docs/design/errors, "An error message can be an attack").
const ErrorFixLine = "Fix for an app error"

// errorFixOutcome is what such a pull request needs at least: one
// approval, by a reviewer agent, a trusted reviewer account or a person
// with write access. Anyone who uses the app can cause an error and choose
// part of its text, so its fix never merges with nobody looking.
var errorFixOutcome = Outcome{Kind: ReviewerAgent, Reviewers: 1}

// fromError reports whether f's task came from an error in the team's app:
// the caller said so (Facts.FromError), its ref is an error task's
// (apperrors.RefPrefix, any case), or the caller couldn't tell
// (Facts.FromErrorUnread), which counts as one that did (fail closed).
func (f Facts) fromError() bool {
	return f.FromError || f.FromErrorUnread || errorRef(f.Task)
}

// errorRef reports whether task is the ref of a task made from an error.
func errorRef(task string) bool {
	p := apperrors.RefPrefix
	return len(task) > len(p) && strings.EqualFold(task[:len(p)], p)
}

// errorFixText says, in one sentence, why f needs an approval whatever the
// rules say.
func (f Facts) errorFixText() string {
	if f.FromError || errorRef(f.Task) {
		return "Its task came from an error in the app, which anyone using the app can cause, so it needs an approval, whatever the rules say for agents"
	}
	return "Mergepace can't tell whether its task came from an error in the app, so it counts as one and needs an approval, whatever the rules say for agents"
}

// errorFix reports whether d, the decision the rules made for f, must
// become ErrorFixLine: f's task came from an error and d asks for less
// than errorFixOutcome. A stricter outcome stays.
func (f Facts) errorFix(d Decision) bool {
	return f.fromError() && !atLeastAsStrict(d.Outcome, errorFixOutcome)
}
