package mergerule

// FalseRed reports whether a stop after a bad merge was a false red: the
// commit that failed on main (red) is the one that then passed (green),
// and no other commit failed on main since the stop began (others: every
// other red commit since then). Only then may a stop with StopUntilGreen
// end at once instead of after BreakGreenFor (launch design, "Merge
// planner", #1167). An empty commit is never one: what can't be read
// keeps the wait (fail closed).
func FalseRed(red, green string, others []string) bool {
	return red != "" && red == green && len(others) == 0
}
