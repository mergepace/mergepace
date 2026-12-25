package mergerule

import (
	"fmt"
)

// Deciding a chain of rule sets (docs/design/projects/README.md, "Only
// stricter"). A level can lock the merge rules "only stricter": a pull
// request is then decided by every set in its chain, each with its own
// facts, and the decisions are combined. Everything here is pure: building
// each set's facts from the levels is done elsewhere.

// unknownRank is above every known outcome: an outcome kind Mergepace doesn't
// know (added later, or from a newer server copy) counts as the strictest.
const unknownRank = 4_000

// rank orders outcomes, higher is stricter: strictness, with an unknown kind
// above "nobody merges it".
func rank(o Outcome) int {
	switch o.Kind {
	case AgentMerges, ReviewerAgent, People, Never:
		return strictness(o)
	}
	return unknownRank
}

// Stricter returns the stricter of a and b, in the Rules design's order:
// nobody merges it, then more people before fewer, then a reviewer agent
// (more before fewer), then the agent merges it. An outcome kind Mergepace
// doesn't know counts as the strictest. When they are equally strict it
// returns a.
func Stricter(a, b Outcome) Outcome {
	if rank(b) > rank(a) {
		return b
	}
	return a
}

// Set is one rule set in a chain, decided with its own facts.
type Set struct {
	// Level says where the set comes from, in the words that follow "from"
	// in the decision: "this server's minimum", "project Mobile app".
	Level string
	// Policy is the set's rules.
	Policy Policy
	// Facts are the pull request's facts as this set sees them: its risky
	// files, trusted reviewers and agent detection are those in force at
	// its level.
	Facts Facts
}

// ChainDecision is the combined decision of a chain.
type ChainDecision struct {
	// Decision is the one the strictest set that doesn't allow the pull
	// request made (when every set allows it, the strictest set's). Allowed
	// is true only when every set allows it.
	Decision
	// Set is the index in the chain of the set that decided; -1 for an
	// empty chain.
	Set int `json:"set"`
	// Level is that set's Level.
	Level string `json:"level,omitempty"`
	// Says names the line and the level that decided: "Rule 1 (Tests not
	// passing), from this server's minimum", "Everything else, from project
	// Mobile app".
	Says string `json:"says,omitempty"`
	// WaitsForCI: the decision would change once tests pass, with tests
	// counted as passing for every set.
	WaitsForCI bool `json:"waits_for_ci,omitempty"`
}

// DecideChain decides a pull request with every set of chain and combines
// the decisions: it may merge only if every set allows it; otherwise the
// decision is the strictest set that doesn't allow it. The chain is ordered
// from the highest level (the server's) down to the one in force, and when
// sets are equally strict the highest level decides. An empty chain allows
// nothing; the set in force is always in the chain, so callers never pass
// one.
func DecideChain(chain []Set) ChainDecision {
	cd := decideChain(chain)
	waits := false
	for _, s := range chain {
		if s.Facts.CI != Passing {
			waits = true
		}
	}
	if waits {
		green := make([]Set, len(chain))
		for i, s := range chain {
			s.Facts.CI = Passing
			green[i] = s
		}
		// Each set has its own facts, so the outcome can stay the same
		// while Allowed changes: compare both.
		g := decideChain(green)
		cd.WaitsForCI = g.Outcome != cd.Outcome || g.Allowed != cd.Allowed
	}
	return cd
}

func decideChain(chain []Set) ChainDecision {
	if len(chain) == 0 {
		return ChainDecision{
			Decision: Decision{
				Name:    "Everything else",
				Outcome: Outcome{Kind: Never},
				Why:     "There are no merge rules to decide with. It can't be merged yet.",
				Needs:   NeedsRuleChange,
			},
			Set: -1,
		}
	}
	ds := make([]Decision, len(chain))
	all := true
	for i, s := range chain {
		ds[i] = s.Policy.Decide(s.Facts)
		all = all && ds[i].Allowed
	}
	pick := -1
	for i, d := range ds {
		if !all && d.Allowed {
			continue
		}
		if pick < 0 || rank(d.Outcome) > rank(ds[pick].Outcome) {
			pick = i
		}
	}
	out := ChainDecision{Decision: ds[pick], Set: pick, Level: chain[pick].Level}
	out.Allowed = all
	out.Says = says(chain[pick], ds[pick])
	return out
}

// says is "Rule 1 (Tests not passing), from this server's minimum".
func says(s Set, d Decision) string {
	what := "Everything else"
	if d.Rule > 0 {
		what = ruleLabel(d.Rule, s.Policy.Rules[d.Rule-1].Name)
	}
	if s.Level == "" {
		return what
	}
	return what + ", from " + s.Level
}

// Answer 1 compared: what the agent may merge on its own. "Nothing" is the
// strictest and "Everything" the loosest; "Only docs" and "Small changes"
// are each looser than the other (a docs change over 15 files; a small
// change outside docs).

// answer1 is a if it is one of the four answers; anything else counts as
// "Nothing", the strictest.
func answer1(a string) string {
	if oneOf(a, MergeOnlyDocs, MergeSmall, MergeEverything) {
		return a
	}
	return MergeNothing
}

// looser1 reports whether answer 1 now lets the agent merge a pull request
// that old doesn't.
func looser1(old, now string) bool {
	old, now = answer1(old), answer1(now)
	switch {
	case old == now, old == MergeEverything, now == MergeNothing:
		return false
	}
	return true // now is "Everything", or old is "Nothing", or docs against small
}

func answer1Label(a string) string {
	switch answer1(a) {
	case MergeOnlyDocs:
		return "Only docs"
	case MergeSmall:
		return "Small changes"
	case MergeEverything:
		return "Everything"
	}
	return "Nothing"
}

// unknownLabel names an outcome kind Mergepace doesn't know. It still counts
// as the strictest (rank), but isn't called "Nobody merges it", so a reader
// isn't misled about what it is.
const unknownLabel = "An outcome Mergepace doesn't know"

// outcomeLabel is an outcome as an answer to question 2 or 3.
func outcomeLabel(o Outcome) string {
	switch o.Kind {
	case AgentMerges:
		return "The agent merges it"
	case ReviewerAgent:
		if n := o.ReviewersNeeded(); n > 1 {
			return fmt.Sprintf("%d reviewer agents", n)
		}
		return "A reviewer agent"
	case People:
		return capital(peopleText(o.PeopleNeeded()))
	case Never:
		return "Nobody merges it"
	}
	return unknownLabel
}

// Looser lists, in the Rules design's words, what is looser in the answers
// now than in old, for the three questions: answer 1 is looser when it
// lets the agent merge a pull request old doesn't; answers 2 and 3 compare
// by the outcome order. from says where old comes from ("organization
// fabrikam"); leave it empty to say nothing about that. It returns nothing when
// nothing is looser. Answer 2 isn't compared when either side is
// "Everything", where it isn't asked: when answer 1 goes to "Everything",
// question 1's line already covers question 2.
func Looser(old, now Answers, from string) []string {
	var out []string
	line := func(q int, was, is string) {
		src := ""
		if from != "" {
			src = " (" + from + ")"
		}
		out = append(out, fmt.Sprintf("Looser: question %d was %s%s, now %s.", q, quoted(was), src, quoted(is)))
	}
	if looser1(old.AgentsMerge, now.AgentsMerge) {
		line(1, answer1Label(old.AgentsMerge), answer1Label(now.AgentsMerge))
	}
	if answer1(old.AgentsMerge) != MergeEverything && answer1(now.AgentsMerge) != MergeEverything &&
		rank(now.Rest) < rank(old.Rest) {
		line(2, outcomeLabel(old.Rest), outcomeLabel(now.Rest))
	}
	if rank(now.Risky) < rank(old.Risky) {
		line(3, outcomeLabel(old.Risky), outcomeLabel(now.Risky))
	}
	return out
}
