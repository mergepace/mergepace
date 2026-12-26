package web

import "testing"

// #3863: a removed repository's Agents page shows Team as the current tab.
func TestRemovedTab(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]string{
		"/r/acme/app":        tabToday,
		"/r/acme/app/team":   tabAgents,
		"/r/acme/app/agents": tabAgents,
		"/r/acme/app/rules":  tabRules,
		"/r/acme/app/other":  "",
	} {
		if got := removedTab(path, "acme/app"); got != want {
			t.Errorf("removedTab(%q) = %q, want %q", path, got, want)
		}
	}
}
