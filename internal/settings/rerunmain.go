package settings

import "github.com/mergepace/mergepace/internal/config"

// RerunFailedOnMainLooser says what gets looser when ci.rerun_failed_on_main
// goes from off to on (#29): Mergepace then writes to the repository's CI,
// running main's failed jobs again once. Turning it off is never looser. Nil
// when nothing gets looser.
func RerunFailedOnMainLooser(was, now config.Config) []string {
	if !was.CI.RerunFailedOnMain && now.CI.RerunFailedOnMain {
		return []string{"Looser: Mergepace will run main's failed jobs again once before it calls main broken. That writes to the repository's CI and needs the GitHub App's Actions: Read and write permission."}
	}
	return nil
}
