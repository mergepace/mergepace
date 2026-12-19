package dispatch

// runwayWaitsForChange reports whether the runway planner waits, and says so
// in a hold: the newest runway start (zero when none is known) wrote no task
// and nothing a planner could plan from changed since it ended. Only saved
// facts are read (start records, saved events), so a restart or a second
// server copy decides the same. A run that wrote a task, or no earlier
// runway start, waits for nothing. Changes that could not be read count as
// none (fail closed).
func (d *decider) runwayWaitsForChange(last Start) bool {
	f := d.f
	if last.At.IsZero() || !d.plannerCounts(last) {
		return false
	}
	end := last.EndedAt
	if end.IsZero() {
		end = last.At
	}
	if !f.PlannerChangesUnread {
		for _, at := range f.PlannerChanges {
			if at.After(end) {
				return false
			}
		}
	}
	d.holdReason(HeldWaiting, 0, "", "The last planner run found nothing to plan; Mergepace starts it again when an issue or pull request changes.")
	return true
}
