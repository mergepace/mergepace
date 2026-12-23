package dispatch

// next_task keeps one place of the pace target for a fix for an open pull
// request (#5720). The dispatcher tells it which fixes (Decision.FixWaits)
// and counts the same place itself, so it never starts a builder for new
// work that next_task would then tell to wait. Only a fix that can go on
// counts: one that is out of tries, or waits for files or a person, would
// keep a place nobody takes.

// fixUnclaimed reports whether s is a running fixer that hasn't had its
// claim yet and wasn't refused one: it takes a place as soon as it claims.
func (d *decider) fixUnclaimed(s Start) bool {
	return s.Role == RoleBuilder && fixRule(s.Rule) && d.running(s) && !d.claiming(s) && !s.ClaimGranted && !s.ClaimRefused()
}

// fixWaits is Decision.FixWaits: the tasks of the fixes started this run,
// those running without a claim yet, and those held only because enough
// agents are working (fixHeld).
func (d *decider) fixWaits() []string {
	tasks := append([]string(nil), d.fixHeld...)
	for _, s := range d.f.Starts {
		if d.fixUnclaimed(s) {
			tasks = append(tasks, s.Task)
		}
	}
	for _, s := range d.out.Starts {
		if s.Role == RoleBuilder && fixRule(s.Rule) {
			tasks = append(tasks, s.Task)
		}
	}
	return tasks
}

// placeKeptForFix reports whether the last free place, with working
// builders working or starting, is kept for a fix that buildersWorking
// doesn't count: its fixer called in and holds no claim yet. It says so in
// Held.
func (d *decider) placeKeptForFix(working int) bool {
	if d.f.PaceTarget > working+1 {
		return false
	}
	for _, s := range d.f.Starts {
		if d.fixUnclaimed(s) && !d.pending(s) {
			d.holdReason(HeldWaiting, 0, "", "The next free place is kept for a fix for an open pull request: new work starts once it has one.")
			return true
		}
	}
	return false
}
