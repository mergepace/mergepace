package route

import "github.com/mergepace/mergepace/internal/github"

// The router finds the optional parts of a code host by asking whether it
// has them, so a part whose types no longer match is silently off. GitHub's
// client has every one of these: a change to either side fails to build.
var (
	_ Source           = (*github.Client)(nil)
	_ IssueList        = (*github.Client)(nil)
	_ PatchSource      = (*github.Client)(nil)
	_ TeamSource       = (*github.Client)(nil)
	_ checkReader      = (*github.Client)(nil)
	_ commitRunner     = (*github.Client)(nil)
	_ runnerReader     = (*github.Client)(nil)
	_ MainRerunner     = (*github.Client)(nil)
	_ pullGetter       = (*github.Client)(nil)
	_ JobAttempts      = (*github.Client)(nil)
	_ JobAttemptFiles  = (*github.Client)(nil)
	_ JobAttemptRunner = (*github.Client)(nil)
	_ JobLogLines      = (*github.Client)(nil)
	_ CommitPulls      = (*github.Client)(nil)
	_ PullEntries      = (*github.Client)(nil)
	_ UpToDateReader   = (*github.Client)(nil)
	_ RunnerWaiter     = (*github.Client)(nil)
	_ commitChecker    = (*github.Client)(nil)
)
