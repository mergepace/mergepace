// Package hostlinks makes the addresses of a repository's changes and
// issues on its own code host (docs/design/hosts, "Open on [host]"): the
// main host's from its web address, any other host's from its adapter
// (codehost.ChangeLinker). It knows no host by name.
package hostlinks

import "fmt"

// Links makes the addresses of a repository's changes and issues. A
// repository on another host whose adapter has no such page, or that isn't
// listed any more, links to Mergepace's own page for it, never to the main
// host.
type Links struct {
	// Web is the main host's web address, without a closing slash.
	Web string
	// Own is Mergepace's public address, "" for addresses on its own pages.
	Own string
	// Elsewhere gives the reader of a repository that isn't on the main
	// host (nil for one that is); nil means every repository is on the main
	// host. Its links come from the reader when it is a Linker.
	Elsewhere func(repo string) any
}

// Linker is what a repository's own host offers: pages for its changes and
// issues.
type Linker interface {
	ChangeLink(n int) (string, bool)
	IssueLink(n int) (string, bool)
}

// other reports whether repo is on another host than the main one, and the
// host's links when it makes them.
func (l Links) other(repo string) (Linker, bool) {
	if l.Elsewhere == nil {
		return nil, false
	}
	src := l.Elsewhere(repo)
	if src == nil {
		return nil, false
	}
	lk, _ := src.(Linker)
	return lk, true
}

// Pull is pull request n's page on the repository's host.
func (l Links) Pull(repo string, n int) string {
	lk, other := l.other(repo)
	if !other {
		return fmt.Sprintf("%s/%s/pull/%d", l.Web, repo, n)
	}
	if lk != nil {
		if u, ok := lk.ChangeLink(n); ok {
			return u
		}
	}
	return l.Own + "/r/" + repo + "/changes"
}

// Issue is issue n's page on the repository's host.
func (l Links) Issue(repo string, n int) string {
	lk, other := l.other(repo)
	if !other {
		return fmt.Sprintf("%s/%s/issues/%d", l.Web, repo, n)
	}
	if lk != nil {
		if u, ok := lk.IssueLink(n); ok {
			return u
		}
	}
	return l.Own + "/r/" + repo + "/tasks"
}

// Checks is where the tests of pull request n are shown: the main host's own page
// for it on the main host, else the change's page (the one place its host
// shows them).
func (l Links) Checks(repo string, n int) string {
	if _, other := l.other(repo); other {
		return l.Pull(repo, n)
	}
	return l.Pull(repo, n) + "/checks"
}
