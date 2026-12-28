package looser

import "github.com/mergepace/mergepace/internal/mergerule"

// Merge is the question before a change of the merge rules from was to now
// that lets more through: what will merge with less than now.
func Merge(was, now mergerule.Policy) Question {
	a, _, ok1 := mergerule.ReadBack(was)
	b, _, ok2 := mergerule.ReadBack(now)
	all := mergerule.MergeEverything
	switch {
	case !ok1 || !ok2:
		if less(was.Default, now.Default) {
			return mergeWords("Most changes", was.Default, now.Default)
		}
	case b.AgentsMerge != a.AgentsMerge && a.AgentsMerge != all && b.AgentsMerge != mergerule.MergeNothing:
		what := "Most changes"
		switch b.AgentsMerge {
		case mergerule.MergeSmall:
			what = "Small changes"
		case mergerule.MergeOnlyDocs:
			what = "Changes to docs"
		}
		return mergeWords(what, a.Rest, mergerule.Outcome{Kind: mergerule.AgentMerges})
	case a.AgentsMerge != all && b.AgentsMerge != all && less(a.Rest, b.Rest):
		return mergeWords("Most changes", a.Rest, b.Rest)
	case less(a.Risky, b.Risky):
		return mergeWords("Changes to risky files", a.Risky, b.Risky)
	}
	return Of("merge")
}

// less reports whether now asks for less than was.
func less(was, now mergerule.Outcome) bool {
	return was != now && mergerule.Stricter(now, was) == was
}

// mergeWords says that what (a plural) needs now in place of was.
func mergeWords(what string, was, now mergerule.Outcome) Question {
	q := Of("merge")
	switch {
	case now.Kind == mergerule.AgentMerges:
		q.Says, q.Do = what+" will merge with nobody reading them.", "Let agents merge"
	case now.Kind == mergerule.ReviewerAgent && was.Kind != mergerule.ReviewerAgent:
		q.Says, q.Do = what+" will merge after an agent reads them, not a person.", "Let agents approve"
	default:
		q.Says, q.Do = what+" will merge with fewer approvals.", "Ask for fewer"
	}
	return q
}
