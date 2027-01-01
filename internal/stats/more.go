package stats

import (
	"strconv"
	"time"
)

// More are the Report's "More" lines (design, "Headline numbers (amendment,
// 2026-12-18)", "Under More"): one line each with its numbers and a Why.
// They read stored rows only, the same rows Headline reads, and a line whose
// numbers are not known is left out, never shown as 0.

// UndoWindow is how long after a merge a revert still counts it as undone.
const UndoWindow = 7 * 24 * time.Hour

// TokensKnownPct is the share of the period's runs that must report usage
// before tokens per merged shows a number.
const TokensKnownPct = 70

// Keys of the More lines.
const (
	MoreUndone  = "undone"
	MorePerson  = "person"
	MoreBusy    = "busy"
	MoreMinutes = "minutes"
	MoreTokens  = "tokens"
)

// Revert is one merged revert: Undone is the pull request it undid, At when
// the revert merged (for Mergepace's own revert, when it was made).
type Revert struct {
	Undone int
	At     time.Time
}

// MoreInput is the stored rows More reads. A nil pointer or map is "not
// known".
type MoreInput struct {
	Pulls   []Pull
	Reverts []Revert
	// RevertsUnread: the period's reverts couldn't be read.
	RevertsUnread bool
	// People holds the pull requests with a commit or review from an account
	// that isn't an agent's; nil when that isn't recorded.
	People map[int]bool
	// MostAgents is "Most agents at once"; 0 when not known.
	MostAgents int
	// FreeTasksLeft is the free tasks at the period's end; nil when not
	// known.
	FreeTasksLeft *int
	// TestMinutes is the period's test run minutes, stopped runs included;
	// nil where they are not known.
	TestMinutes *float64
	// RunsReported of Runs reported usage; Tiers is the tokens per merged
	// pull request of each tier, already worded.
	RunsReported, Runs int
	Tiers              []MoreTier
}

// MoreTier is one tier's tokens per merged, as words ("about 210k").
type MoreTier struct{ Name, PerMerged string }

// MoreLine is one line: Label, Value, the numbers it comes from (Of) and the
// Why that says how it is counted. Unknown is set on a line that has no
// number; SetupButton then names the setup it needs.
type MoreLine struct {
	Key, Label, Value, Of, Why string
	Unknown, SetupButton       bool
}

// More makes the lines for [from, to). Lines that can't be told are left out,
// except tokens, which says how many runs report.
func More(in MoreInput, from, to time.Time) []MoreLine {
	var merged []Pull
	var working float64
	for _, p := range in.Pulls {
		if !p.ended() || !inPeriod(p.Ended, from, to) {
			continue
		}
		working += p.Seconds[PartWorking]
		if p.Outcome == OutcomeMerged {
			merged = append(merged, p)
		}
	}
	var out []MoreLine
	if len(merged) > 0 {
		out = append(out, undoneLine(in, merged), personLine(in, merged))
	}
	if l, ok := busyLine(in, working, from, to); ok {
		out = append(out, l)
	}
	if in.TestMinutes != nil && len(merged) > 0 {
		per := *in.TestMinutes / float64(len(merged))
		out = append(out, MoreLine{Key: MoreMinutes, Label: "Test minutes per merged pull request",
			Value: strconv.FormatFloat(per, 'f', 1, 64) + " min",
			Of:    strconv.FormatFloat(*in.TestMinutes, 'f', 0, 64) + " min over " + strconv.Itoa(len(merged)) + " merged",
			Why:   "The minutes the tests ran in the period, stopped runs included, divided by the pull requests merged."})
	}
	if in.Runs > 0 {
		out = append(out, tokensLine(in))
	}
	return out
}

func undoneLine(in MoreInput, merged []Pull) MoreLine {
	n := 0
	for _, p := range merged {
		for _, r := range in.Reverts {
			if r.Undone == p.PR && !r.At.Before(p.Ended) && r.At.Sub(p.Ended) <= UndoWindow {
				n++
				break
			}
		}
	}
	l := MoreLine{Key: MoreUndone, Label: "Undone within 7 days", Value: strconv.Itoa(n),
		Of:  "of " + strconv.Itoa(len(merged)) + " merged",
		Why: "Merged agent pull requests that a revert undid within 7 days: Mergepace's own reverts, and merged pull requests that revert one. A bad merge that got past tests and review."}
	if in.RevertsUnread {
		l.Value, l.Of, l.Unknown = "Not known", "Mergepace couldn't read this period's events", true
	}
	return l
}

func personLine(in MoreInput, merged []Pull) MoreLine {
	n := 0
	for _, p := range merged {
		if p.Started[PartReviewPeople] > 0 || in.People[p.PR] {
			n++
		}
	}
	why := "Merged agent pull requests that waited for people to approve"
	if in.People != nil {
		why += ", or had a commit or review from someone who isn't an agent"
	}
	return MoreLine{Key: MorePerson, Label: "Waited for a person to approve", Value: strconv.Itoa(n*100/len(merged)) + "%",
		Of: strconv.Itoa(n) + " of " + strconv.Itoa(len(merged)) + " merged", Why: why + "."}
}

func busyLine(in MoreInput, working float64, from, to time.Time) (MoreLine, bool) {
	span := to.Sub(from).Seconds()
	if in.MostAgents <= 0 || span <= 0 {
		return MoreLine{}, false
	}
	avg := working / span
	l := MoreLine{Key: MoreBusy, Label: "Agents busy",
		Value: strconv.FormatFloat(avg, 'f', 1, 64) + " of " + strconv.Itoa(in.MostAgents),
		Of:    "on average, of the most agents at once",
		Why:   "The time agents spent working on pull requests that ended in the period, over the period, against Most agents at once. Low, with free tasks left: your agents aren't being started often enough. High, with no tasks left: you're running out of tasks."}
	if in.FreeTasksLeft != nil {
		l.Of += " · " + plural(*in.FreeTasksLeft, "free task", "free tasks") + " left at the end"
	}
	return l, true
}

// TokensKnown says whether enough runs reported usage (TokensKnownPct or
// more) for a tokens number to show.
func TokensKnown(reported, runs int) bool {
	return runs > 0 && reported*100 >= runs*TokensKnownPct
}

func tokensLine(in MoreInput) MoreLine {
	l := MoreLine{Key: MoreTokens, Label: "Usage of a merged pull request",
		Why: "Usage is a weighted count of tokens. A number shows only when at least 70% of the period's runs reported usage."}
	of := strconv.Itoa(in.RunsReported) + " of " + strconv.Itoa(in.Runs) + " runs reported usage"
	if !TokensKnown(in.RunsReported, in.Runs) || len(in.Tiers) == 0 {
		l.Value, l.Of, l.Unknown, l.SetupButton = "Not known", of, true, true
		l.Of = "only " + of
		return l
	}
	l.Of = of
	for i, t := range in.Tiers {
		if i > 0 {
			l.Value += " · "
		}
		l.Value += t.Name + " " + t.PerMerged
	}
	return l
}
