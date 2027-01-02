// Package duework is the one scheduler every background loop moves onto
// (#4895: safe to run where CPU is given only during requests). A loop
// registers a Job (a name, the repositories it runs for, and its work for
// one repository, which says when that repository is next due, at its own
// pace: Pace); Scheduler.RunDue runs the due (job, repository) pairs, the
// one due longest first, within a time budget. Each pair is a saved row
// (internal/store, due_work) with its last run, next due time and a short
// lease, so a restart resumes from what is saved and two server copies
// never run the same pair at once. Events bring a pair forward
// (Scheduler.Wake); a failing pair backs off for its repository only, and
// one a service's rate limit refused waits for the reset, which is no
// failure.
//
// The Mode (MERGEPACE_BACKGROUND: always, the default, or requests) says
// what drives the scheduler:
//   - always: Scheduler.Loop, on every server copy, runs the jobs marked
//     Job.Loop. These are the jobs one copy at a time does: the clean-ups,
//     the sweeps over repositories, the digests and the status issues. What
//     each copy does for itself, at once on an event (the dispatcher, the
//     statistics, the check queue, the leader's handoffs, the waiting
//     workers, saving), is a loop of its own there, and takes a lock
//     (internal/store, claims.go) where two copies could meet;
//   - requests: every job, that work's included, runs from a tick
//     (POST /internal/tick) or a slice of a request (#4895), and no loop
//     is started.
//
// A new job that one copy at a time should do is a Job with Loop set, never
// a loop of its own.
package duework
