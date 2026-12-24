package operator

import (
	"slices"
	"strconv"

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

// Team is who an operator's fix is done by, as the repository's activity
// names it (#827).
const Team = "Mergepace's team"

// TryKey is the try a fix is saved and counted under (#827): its own, once
// per fix, so a person's press may repeat an action recovery already tried,
// while it still counts in the day's actions.
func TryKey(id int64) string { return "operator_fix|" + strconv.FormatInt(id, 10) }

// Asked is a fix a run took to run: the action, and who asked for it and
// why. Suggested is true when it was suggested to the workspace's admins
// first, and one of them applied it (AskedBy is that person).
type Asked struct {
	ID                int64
	Fix               recovery.Candidate
	AskedBy, AskedWhy string
	Suggested         bool
	SuggestedWhy      string
}

// MayRunAsked reports whether a fix may run now, in a workspace whose
// recovery mode, read just before, is mode: an operator's press only while
// the workspace is on "Fix what's safe" (MayRun). A suggestion one of the
// workspace's own admins applied is that person's own press.
func MayRunAsked(a Asked, mode recovery.Mode) bool { return a.Suggested || MayRun(mode) }

// By is who did a, for the repository's activity, and the reason the
// activity shows: Team and the operator's reason, or, for a suggestion an
// admin applied, that person and the reason the suggestion gave.
func By(a Asked) (who, why string) {
	if a.Suggested {
		return a.AskedBy, a.SuggestedWhy
	}
	return Team, a.AskedWhy
}

// DoneText is the activity's words after who, for a that did did: "handed
// #12 out again. Reason: the task waited all day", with "as Mergepace's
// team suggested" for a suggestion an admin applied.
func DoneText(a Asked, did string) string {
	_, why := By(a)
	if a.Suggested {
		did += ", as " + Team + " suggested"
	}
	if why == "" {
		return did
	}
	return did + ". Reason: " + why
}
