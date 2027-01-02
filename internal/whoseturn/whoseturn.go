// Package whoseturn decides, from saved facts, whose turn it is on a change
// that is open: Mergepace, an agent that is coming, its author, a person,
// or nobody (docs/design/app, "Today: needs you, then the line"). It reads
// nothing itself: the pages give it the facts and draw its answer, so
// Needs you, Work and the change's own page use one decision and one set of
// words. It decides nothing about what may merge.
package whoseturn

import "github.com/mergepace/mergepace/internal/stats"

// Who has the turn.
type Who string

const (
	// Mergepace: it acts next (it merges, or checks).
	Mergepace Who = "mergepace"
	// Agent: an agent is coming, or is on it.
	Agent Who = "agent"
	// Author: the person who opened it has to act, and no agent is coming.
	Author Who = "author"
	// Person: a person with access has to act (merge it, approve it).
	Person Who = "person"
	// Nobody: it waits for something that isn't anyone's turn (a draft,
	// main's tests).
	Nobody Who = "nobody"
)

// Facts are what the decision is made from.
type Facts struct {
	// Phase is a stats.Phase… constant, or anything else when not known.
	Phase string
	// Unclaimed: it is green, but names no task an agent took, so Mergepace
	// doesn't merge it by itself.
	Unclaimed bool
	// YouMerge: people merge here (the repository's mode) and it is ready.
	YouMerge bool
	// ByAgent: an agent opened it. AgentComing: a builder is on it or will
	// be started for it (false when none will, for a person's pull request
	// or after the dispatcher stopped starting builders for it).
	ByAgent, AgentComing bool
	// Host is how people name the code host, as its adapter gives it; "" says "the code
	// host". Only the page knows it: this package names no vendor.
	Host string
	// Asked is the first line of what the reviewer asked, when it is known.
	Asked string
	// GaveUp, when a page has it, is what a change whose agent stopped
	// says on every page (gaveup.go); without it the words are "Yours".
	GaveUp *GaveUp
}

// Turn is the answer.
type Turn struct {
	Who Who
	// Words is the long text for the change's own page; Short the one line
	// for a card on Work. Action is the button's label ("" for none).
	Words, Short, Action string
	// NeedsYou: it counts in Needs you.
	NeedsYou bool
}

// Words of the answers that have a person act, in one place so the pages
// and their tests read the same.
const (
	UnclaimedWords = "Green, but it names no task that an agent took, so Mergepace doesn't merge it by itself."
	UnclaimedShort = "Names no task, so Mergepace won't merge it."
	SeeAction      = "See it"
)

// host is how the words name the code host.
func host(f Facts) string {
	if f.Host == "" {
		return "the code host"
	}
	return f.Host
}

// MergeAction is the button's label for a change a person merges.
func MergeAction(f Facts) string { return "Merge it on " + host(f) }

// Decide is whose turn it is.
func Decide(f Facts) Turn {
	switch f.Phase {
	case stats.PhaseReady:
		switch {
		case f.YouMerge:
			return Turn{Who: Person, Words: "Ready to merge. People merge here.", Short: "ready for you to merge", Action: MergeAction(f), NeedsYou: true}
		case f.Unclaimed:
			return Turn{Who: Person, Words: UnclaimedWords + " Merge it on " + host(f) + ", or write \"Part of #N\" or \"Fixes #N\" for its task in the description and Mergepace takes it from there.", Short: UnclaimedShort, Action: MergeAction(f), NeedsYou: true}
		}
		return Turn{Who: Mergepace}
	case stats.PhaseChangesAsked, stats.PhaseTestsFailed:
		if f.AgentComing {
			return Turn{Who: Agent}
		}
		if f.GaveUp != nil && f.Phase == stats.PhaseTestsFailed && f.ByAgent {
			return Turn{Who: Author, Words: f.GaveUp.Words(), Short: "can't merge yet, nobody is on it", Action: SeeFailingAction, NeedsYou: true}
		}
		return Turn{Who: Author, Words: yours(f), Short: "waits for its author", Action: SeeAction, NeedsYou: true}
	case stats.PhaseReviewPeople:
		return Turn{Who: Person, NeedsYou: true}
	case stats.PhaseDraft:
		return Turn{Who: Nobody}
	}
	return Turn{Who: Mergepace}
}

func yours(f Facts) string {
	if f.Phase == stats.PhaseTestsFailed {
		return "Yours: its tests fail, and no agent is coming to fix them."
	}
	if f.Asked != "" {
		return "Yours: the reviewer asks you to " + f.Asked
	}
	return "Yours: the reviewer asks for changes, and no agent is coming to make them."
}
