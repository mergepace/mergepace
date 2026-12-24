package operator

import (
	"slices"

	"github.com/mergepace/mergepace/internal/recovery"
)

// Fixes an operator may press (docs/design/operator/README.md, "What an
// operator may do": Unstick; #826). A fix is one of recovery's safe
// actions (recovery.Candidate) on one stuck thing. It is saved (store's
// operator_fixes), so every server copy shows the same ones, and it runs
// later on the repository's own dispatcher run.

// FixState is where a fix is.
type FixState string

const (
	// FixOffered: the stuck thing is there and nobody pressed the fix yet.
	FixOffered FixState = "offered"
	// FixAsked: an operator (or an admin applying a suggestion) asked for
	// it; it runs on the repository's next dispatcher run.
	FixAsked FixState = "asked"
	// FixSuggested: suggested to the workspace's admins, where the
	// workspace didn't choose "Fix what's safe" (MayRun false).
	FixSuggested FixState = "suggested"
	// FixDone: it ran.
	FixDone FixState = "done"
	// FixRefused: Mergepace's re-check against saved facts refused it.
	FixRefused FixState = "refused"
	// FixGone: the stuck thing went before the fix ran.
	FixGone FixState = "gone"
)

// Live reports whether a fix in s can still be pressed, asked or run.
func (s FixState) Live() bool {
	return s == FixOffered || s == FixAsked || s == FixSuggested
}

// MayAsk reports whether a fix in s may be moved to to by a press: an
// offered fix can be asked or suggested, and a suggested one asked (an
// admin applying it). Anything else, a state it doesn't know included,
// is refused.
func (s FixState) MayAsk(to FixState) bool {
	switch to {
	case FixAsked:
		return s == FixOffered || s == FixSuggested
	case FixSuggested:
		return s == FixOffered
	}
	return false
}

// Ends reports whether s ends a fix that was asked: done, refused or gone.
func (s FixState) Ends() bool {
	return s == FixDone || s == FixRefused || s == FixGone
}

// MayRun reports whether an operator's fix may run in a workspace whose
// recovery mode is mode: only where it chose "Fix what's safe". Elsewhere
// a fix can only be suggested to the workspace's admins.
func MayRun(mode recovery.Mode) bool { return mode == recovery.ModeFix }

// IsFix reports whether c can be a fix: a safe action Mergepace can do,
// with a target. ask_person is never a fix, and an action that isn't on
// recovery's safe list never is either (fail closed).
func IsFix(c recovery.Candidate) bool {
	if c.Action == recovery.AskPerson || c.Target == "" {
		return false
	}
	return slices.Contains(recovery.SafeList, c.Action)
}
