package dispatch

import "fmt"

// WaitsForTaskWhy is the held line for pull request pr, whose description
// says "After: …": waits is what it waits for ("#129", "#129, #131"). The
// words say there is nothing to do (#132); Stuck reads this sentence's code,
// not its text.
func WaitsForTaskWhy(pr int, waits string) string {
	return fmt.Sprintf("Waiting for %s to merge: no builder or reviewer is started for #%d until then.", waits, pr)
}

// waitsForAfter reports whether no builder or reviewer may be started for
// pull request pr because its description says "After: #N" and #N is still
// open (Facts.AfterPRs, #132). Once #N merges or closes the pull request is
// left out of Facts.AfterPRs and its starts resume on the next run, a
// conflict start first when main moved, as for any pull request. The first
// time per pull request it adds the hold saying so.
func (d *decider) waitsForAfter(pr int) bool {
	waits, ok := d.f.AfterPRs[pr]
	if !ok {
		return false
	}
	if !d.askedHeld[pr] && !d.quiet {
		d.askedHeld[pr] = true
		d.holdReason(HeldWaitsForTask, pr, "", WaitsForTaskWhy(pr, waits))
	}
	return true
}
