package stuck

import "cmp"

// waitsForTaskFix is what a person does about pull request pr (e.g. "#12")
// whose description says "After: #N" while #N is open
// (dispatch.HeldWaitsForTask, #132): nothing, as a builder and a reviewer
// are started for it once that task has merged or closed. It is a held
// item, never needs_answer.
func waitsForTaskFix(pr string) string {
	pr = cmp.Or(pr, "the pull request")
	return "Nothing to do: once the task it waits for has merged or closed, a builder and a reviewer are started for " + pr + " as usual."
}
