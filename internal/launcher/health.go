package launcher

import (
	"slices"
	"strings"
	"time"
)

// Health: knowing that a start worked. Design: docs/design/launch/README.md
// ("A start counts as working").

const (
	// CallInWindow is how long a started run has to call Mergepace before
	// its start counts as never called in.
	CallInWindow = 10 * time.Minute
	// BrokenAfter is how many starts in a row with no call-in mark a
	// launcher broken.
	BrokenAfter = 3
	// BrokenReason is the reason saved on a launcher Broken finds broken
	// when its starts never called (RefusedReason when start_info refused
	// them).
	BrokenReason = "Its last 3 starts never called Mergepace."
	// startIDMinHex and startIDMaxHex bound the hex part of a start ID read
	// from an agent name. Fewer than 4 characters is too likely to be part
	// of a name (builder-s-a); NewStartID makes 10.
	startIDMinHex = 4
	startIDMaxHex = 32
	// CreditsTryNote ends the reason of the one start Mergepace makes to
	// check whether a held account's credits are back
	// (docs/design/resume/README.md, section 5; #1468). Broken never counts
	// such a start that didn't call in: an account out of credits never
	// marks its launchers as stopped.
	CreditsTryNote = " It checks whether its account's credits are back."
)

// StartIDFromAgent reads the start ID at the end of an agent name: a run
// started by Mergepace ends its agent name with "-s-" and the start ID's
// hex ("builder-a-s-7f3c", or "octo/builder-a-s-7f3c" through the
// connector). Case doesn't matter. base is the name without it and startID
// the start ID in lower case ("s-7f3c"). ok is false when the name doesn't
// end that way (no suffix, "-s-" in the middle, 3 or fewer hex characters
// or more than 32, or nothing before it).
//
// The start ID is read from the lower-case name, but some letters change
// byte length when lowered ("Ⱥ" grows, "İ" shrinks), so an index into the
// lower-case name isn't one into name. The start ID's text is ASCII, so it
// takes the same bytes at the end of name: base is name without that many
// bytes, and only when those bytes lower to the same text.
func StartIDFromAgent(name string) (base, startID string, ok bool) {
	lower := strings.ToLower(name)
	i := strings.LastIndex(lower, "-s-")
	if i <= 0 {
		return "", "", false
	}
	tail := lower[i:] // "-s-" and the hex
	hex := tail[len("-s-"):]
	if len(hex) < startIDMinHex || len(hex) > startIDMaxHex || strings.Trim(hex, "0123456789abcdef") != "" {
		return "", "", false
	}
	cut := len(name) - len(tail)
	if cut <= 0 || strings.ToLower(name[cut:]) != tail {
		return "", "", false
	}
	base = name[:cut]
	if strings.HasSuffix(base, "/") {
		return "", "", false
	}
	return base, "s-" + hex, true
}

// Broken says whether one launcher's starts show it broken at now: its
// last BrokenAfter starts that were sent or pending and are older than
// CallInWindow never called in. A start that called in resets the count.
// Starts that failed or were limited don't count either way (the launcher
// refused them, so no run was expected), and neither do starts still
// within CallInWindow with no call-in yet, nor the tries of an account held
// for credits (CreditsTryNote) that didn't call in. Pass only that launcher's
// starts, in any order.
//
// The reason is BrokenReason, or, when start_info refused every one of
// those starts' runs (#2447), RefusedReason for the newest one's refusal:
// the runs did call, and the refusal says what to fix.
func Broken(starts []Start, now time.Time) (bool, string) {
	ss := slices.Clone(starts)
	slices.SortFunc(ss, func(a, b Start) int { return b.At.Compare(a.At) }) // newest first
	missed, refused := 0, 0
	var newest Start
	for _, s := range ss {
		switch {
		case !s.CalledIn.IsZero():
			return false, ""
		case s.Result != ResultSent && s.Result != ResultPending:
			continue
		case now.Sub(s.At) < CallInWindow:
			continue
		case strings.HasSuffix(s.Reason, CreditsTryNote):
			continue
		}
		if missed == 0 {
			newest = s
		}
		missed++
		if s.Refused.Known() {
			refused++
		}
		if missed >= BrokenAfter {
			if refused == missed {
				return true, RefusedReason(newest.Refused)
			}
			return true, BrokenReason
		}
	}
	return false, ""
}

// refusedLead starts every RefusedReason.
const refusedLead = "Its last 3 starts were refused: "

// RefusedReason is the reason saved on a launcher whose last BrokenAfter
// starts start_info refused for r, with the fix. It names no start ID, key
// or secret, and no repository: a launcher set at an organization or a
// project is shared by its repositories, and its one reason shows in each
// of them, so naming the repository of one start would show it to people
// who can't see that repository. An unknown r gives BrokenReason.
func RefusedReason(r Refusal) string {
	switch r {
	case RefusedNoAccess:
		return refusedLead + "the account the run signs in as has no write access to the repository it was started for. Fix: give that account write access, or sign the run in as one that has it."
	case RefusedClosed:
		return refusedLead + "the run asked for its start more than 3 hours after it was made. Fix: check that the agent runs as soon as it is started."
	case RefusedTaken:
		return refusedLead + "another run had already taken the start. Fix: check that each start goes to one run only."
	}
	return BrokenReason
}

// HasOwnFix says whether a launcher's broken reason already names its fix
// (a RefusedReason), so a page adds only how to check it again.
func HasOwnFix(reason string) bool {
	return strings.HasPrefix(reason, refusedLead)
}

// TestRule is the rule of a Test start (by a person pressing Test, or a
// trial, TrialDue): it checks a launcher without a task.
const TestRule = "test"

// FixedByTest says whether a broken launcher works again: its newest
// start, among starts (only that launcher's, in any order), is a Test
// start (TestRule) that called Mergepace. A broken launcher makes no other
// start, so a newer one that didn't call in yet keeps it broken.
func FixedByTest(starts []Start) bool {
	var newest *Start
	for i := range starts {
		if newest == nil || starts[i].At.After(newest.At) {
			newest = &starts[i]
		}
	}
	return newest != nil && newest.Rule == TestRule && !newest.CalledIn.IsZero()
}
