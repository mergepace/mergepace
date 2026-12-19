package dispatch

// RecoveryFixMark ends the start text of a builder the dispatcher started
// because recovery asked for a fixer on a pull request's head.
const RecoveryFixMark = " (asked by recovery)"

// recoveryFixLeft reports whether recovery asked for a fixer on c's head
// and the head still has a try left in all. The ask uses one of the
// head's remaining tries; it never adds one. Every other hold on the pull
// request still applies where this is used.
func (d *decider) recoveryFixLeft(c CIFailure) bool {
	if d.f.RecoveryFix[c.PR] != c.Head {
		return false
	}
	_, all := d.fixTries(RuleCIFailing, c.PR, c.Head)
	return all < MaxFixTriesPerHead
}
