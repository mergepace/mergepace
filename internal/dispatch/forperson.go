package dispatch

import (
	"fmt"
	"strings"
)

// HeldForPerson: no builder is started for a pull request that needs a fix
// (changes asked, failing tests, a conflict, missing checks) because its task
// says "For: a person" (#1985, #1986). It is the person's to fix: the hold
// ends when a new commit is pushed, or when the pull request merges or
// closes. Reviewers are still started for it, and it merges by the same
// rules.
const HeldForPerson HoldCode = "for_person"

// ForPersonWhy is the HeldForPerson hold's sentence for pull request pr:
// what it needs (what, e.g. "Changes asked") and that a person does it.
func ForPersonWhy(pr int, what string) string {
	return fmt.Sprintf("%s on #%d. It is yours to fix.", what, pr)
}

// isForPerson reports whether task's text says only a person does it, so no
// fixer is started for its pull request. A fix for a red main (fixMain) never
// is one. While the tasks couldn't be read, a task counts as one (fail
// closed).
func (d *decider) isForPerson(task string, fixMain bool) bool {
	if fixMain || task == "" {
		return false
	}
	return d.f.TaskForPersonUnread || d.f.TaskForPerson[strings.ToLower(task)]
}

// forPerson reports whether no builder is started for pull request pr (its
// task is for a person, or couldn't be read), and adds the hold saying so,
// once per pull request and run; what says what it needs ("Changes asked").
func (d *decider) forPerson(pr int, task string, fixMain bool, what string) bool {
	if !d.isForPerson(task, fixMain) {
		return false
	}
	if d.personHeld[pr] {
		return true
	}
	d.personHeld[pr] = true
	if d.f.TaskForPersonUnread {
		d.holdReason(HeldFactsUnread, pr, task, fmt.Sprintf("Couldn't read whether %s is for a person, so no builder is started for #%d this run; Mergepace reads it again next run.", task, pr))
		return true
	}
	d.holdReason(HeldForPerson, pr, task, ForPersonWhy(pr, what))
	return true
}
