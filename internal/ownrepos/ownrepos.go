// Package ownrepos picks the repositories an agent's my_repos lists for the
// person it works for. A server holds many organizations'
// repositories, and a code host lets anyone read a public one: being able to
// read a repository doesn't make it theirs.
package ownrepos

import "strings"

// ToCheck is which of installed (every repository Mergepace is installed
// on) to ask the code host about for a person, those most likely theirs
// first. mine is their own list as the code host last gave it, and login
// their account.
//
// With recent, mine is fresh enough to go by: only the repositories in it,
// others of the same owners (one made since) and the person's own account's
// are asked about, so one person's call doesn't use up the hourly limit of
// organizations they have nothing to do with. Without it, the rest follow.
//
// It only orders and narrows: what a person may do in each is still asked.
func ToCheck(installed, mine []string, login string, recent bool) []string {
	listed, owners := map[string]bool{}, map[string]bool{}
	if login != "" {
		owners[strings.ToLower(login)] = true
	}
	for _, repo := range mine {
		repo = strings.ToLower(repo)
		listed[repo] = true
		owners[ownerOf(repo)] = true
	}
	var first, near, rest []string
	for _, repo := range installed {
		low := strings.ToLower(repo)
		switch {
		case listed[low]:
			first = append(first, repo)
		case owners[ownerOf(low)]:
			near = append(near, repo)
		case !recent:
			rest = append(rest, repo)
		}
	}
	return append(append(first, near...), rest...)
}

// Theirs reports whether a repository belongs on a person's list, by their
// permission there as the code host gave it ("admin", "write", "read" or
// "none"). One they may only read counts when it is in mine, or is private:
// anyone may read a public one. private is asked only then; not knowing
// must answer false.
func Theirs(repo, permission string, mine []string, private func() bool) bool {
	switch permission {
	case "admin", "write":
		return true
	case "read":
		for _, m := range mine {
			if strings.EqualFold(m, repo) {
				return true
			}
		}
		return private()
	}
	return false
}

func ownerOf(repo string) string {
	owner, _, _ := strings.Cut(repo, "/")
	return owner
}
