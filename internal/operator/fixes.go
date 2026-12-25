package operator

import (
	"slices"
	"strconv"
	"strings"
	"time"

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

// labels are the safe actions as a fix's button reads, on the operator's
// pages and in a workspace's Needs you. An action that isn't here is never
// offered (fail closed).
var labels = map[recovery.Action]string{
	recovery.HandOutAgain:    "Hand out again",
	recovery.PauseConnection: "Pause the connection",
	recovery.UpdateBranch:    "Update the branch",
	recovery.RunAgain:        "Run the check again",
	recovery.EndClaim:        "End the claim",
	recovery.StartFixer:      "Start a fixer",
	recovery.RecheckMerge:    "Check the merge again",
}

// Label is a's button, or "" for an action that can't be pressed.
func Label(a recovery.Action) string { return labels[a] }

// SuggestFor is how long a suggestion waits for the workspace's admins
// (#828): after it, nobody answered, and it ends by itself.
const SuggestFor = 3 * 24 * time.Hour

// Unanswered is how a suggestion nobody answered within SuggestFor ends,
// in words.
const Unanswered = "Nobody answered the suggestion in 3 days, so it ended"

// SuggestionOpen reports whether a fix in state, suggested at at, still
// waits for the workspace's admins at now: suggested, with a time, less
// than SuggestFor ago. Anything else (no time saved included) is not
// shown and can't be applied (fail closed).
func SuggestionOpen(state FixState, at, now time.Time) bool {
	return state == FixSuggested && !at.IsZero() && now.Sub(at) < SuggestFor
}

// SameThing reports whether a fix with target and forRef is about one of
// refs (a stuck thing's refs, such as #12), so it joins that thing's item
// instead of making a second one.
func SameThing(target, forRef string, refs []string) bool {
	for _, r := range refs {
		r = strings.TrimSpace(r)
		if r != "" && (strings.EqualFold(r, target) || strings.EqualFold(r, forRef)) {
			return true
		}
	}
	return false
}
