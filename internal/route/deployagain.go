package route

import "github.com/mergepace/mergepace/internal/codehost"

// failedAgain reports whether one of failing (main's failing runs, newest
// first, from failingRuns) failed more than once: on a re-run of the same run
// (Attempt, whoever asked for it), or on the commit before, too, with no pass
// between. A deploy that fails once may be a hiccup, so it starts no fixer
// (onlyDeploys, #304). One that fails again is most likely the code, and
// waiting for a person to re-run it would hold every merge for nothing.
//
// runs are main's runs as they were read, newest first (failingRuns sorts
// them): no other read is made. A run that neither passed nor failed
// (cancelled, still running) says nothing and is passed over.
func failedAgain(runs, failing []codehost.Run) bool {
	for _, f := range failing {
		if f.Attempt > 1 || failedBefore(runs, f) {
			return true
		}
	}
	return false
}

// failedBefore reports whether the newest finished run of f's workflow on
// another commit than f's, older than f, failed.
func failedBefore(runs []codehost.Run, f codehost.Run) bool {
	for _, r := range runs {
		if runKey(r) != runKey(f) || r.SHA == f.SHA || !r.Created.Before(f.Created) {
			continue
		}
		switch {
		case r.Failing():
			return true
		case r.Result == codehost.RunPassed:
			return false
		}
	}
	return false
}
