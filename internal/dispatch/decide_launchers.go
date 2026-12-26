package dispatch

import (
	"context"
	"errors"

	"github.com/mergepace/mergepace/internal/launcher"
)

// RepoIDReader is a Store that reads a repository's current code host and
// ID (kept for a while, so most runs read nothing new): both "" when they
// can't be read now. The dispatcher's store in cmd/mergepace is one.
type RepoIDReader interface {
	RepoIDOf(ctx context.Context, repo string) (host, id string)
}

// ReplacedWhy is the hold's words for a launcher saved for an earlier
// repository of the same name (launcher.ErrReplaced, #56): it starts
// nothing until an admin presses "Use for this repository" on its row.
const ReplacedWhy = "from the replaced repository, so it starts nothing: an admin presses Use for this repository on its row on the Agents page"

// replacedLaunchers is gone (Runner.AddersGone's answer, may be nil) with
// each of repo's own launchers that belongs to an earlier repository of
// the same name (launcher.Launcher.UsableFor gives launcher.ErrReplaced)
// added with ReplacedWhy (#56): the Today page already says such
// launchers aren't used, so they start nothing either, and their reviewer
// runs never get approval keys bound to the old repository. Launchers at
// an organization or a project are found by the repository's ID already
// (store.LaunchersInForce) and aren't checked here.
//
// Only a known current ID that differs counts. While the ID can't be read
// (both ""), or the store can't read it, nothing is added: that is no sign
// of a replaced repository, and the run reads the repository's facts from
// the code host next, which stops it when the code host can't be reached.
func (r *Runner) replacedLaunchers(ctx context.Context, repo string, launchers []launcher.Launcher, gone map[string]string) map[string]string {
	ids, ok := r.Store.(RepoIDReader)
	if !ok {
		return gone
	}
	var host, id string
	read := false
	for _, l := range launchers {
		if l.Shared() || l.RepoID == "" || gone[l.ID] != "" {
			continue
		}
		if !read {
			host, id = ids.RepoIDOf(ctx, repo)
			read = true
			if host == "" || id == "" {
				return gone
			}
		}
		if !errors.Is(l.UsableFor(repo, host, id), launcher.ErrReplaced) {
			continue
		}
		if gone == nil {
			gone = map[string]string{}
		}
		gone[l.ID] = ReplacedWhy
	}
	return gone
}
