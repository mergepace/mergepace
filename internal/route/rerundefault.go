package route

import "context"

// The three re-runs on by default (defaults design,
// docs/design/defaults/README.md, sections 1 and 2; #1918):
// ci.rerun_failed_on_main, ci.rerun_stopped_on_pulls and
// ci.rerun_reported_flaky_on_pulls are on where nobody chose them, agents
// may take tasks, and the code host already lets Mergepace write to CI.
// RerunDefault is the one answer the three share; the server fills its
// facts (Router.RerunByDefault) and tells the repository before the first
// re-run (internal/newdefaults). Each keeps its limits: a run or a commit
// is run again at most once, as when a person turns it on.

// RerunDefault are the facts that decide whether one re-run setting is on
// in a repository only by Mergepace's default. Every fact that can't be
// read is false, or true for the ones that keep it off, so the answer is
// off (fail closed).
type RerunDefault struct {
	// Left: the setting isn't on, nobody chose it (the server's file, a
	// level, the repository's page) and no lock or "only stricter" above
	// holds it off (config.Config.RerunDefault).
	Left bool
	// FileOff: the repository's own .mergepace.yml keeps it off, or the
	// file couldn't be read (config.RepoRerunOff).
	FileOff bool
	// OffBefore: the repository's list of changes shows that a person
	// turned it off last, when an "off" was still saved as nothing.
	OffBefore bool
	// TakesTasks: the repository's mode is known to be Hand out work or
	// Full. Watch only, or a mode that can't be read, is false.
	TakesTasks bool
	// CIWrite: the code host lets Mergepace write to CI in the
	// repository, as it says with each access token or in its
	// "permissions accepted" event. False when that can't be read: nobody
	// is asked for it because of the default.
	CIWrite bool
}

// On reports whether f leaves the setting on by Mergepace's default. The
// caller still checks that the repository was told before the first
// re-run.
func (f RerunDefault) On() bool {
	return f.Left && !f.FileOff && !f.OffBefore && f.TakesTasks && f.CIWrite
}

// rerunByDefault reports whether the re-run setting key is on in repo only
// by Mergepace's default, through RerunByDefault; act says a re-run is
// about to be asked for (the repository is then told first, if it wasn't).
// Without RerunByDefault the default is off.
func (r *Router) rerunByDefault(ctx context.Context, repo, key string, act bool) bool {
	return r.RerunByDefault != nil && r.RerunByDefault(ctx, repo, key, act)
}
