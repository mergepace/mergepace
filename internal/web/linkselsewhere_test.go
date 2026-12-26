package web

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
)

// linkSource is a repository's reader on another host; links makes its own
// pages, or none.
type linkSource struct {
	route.Source
	links bool
}

func (l linkSource) Info() (codehost.Info, bool) {
	return codehost.Info{Title: "Forge", Nouns: codehost.Nouns{Change: "merge request", ChangePrefix: "!"}}, true
}

func (l linkSource) ChangeLink(n int) (string, bool) {
	return "https://forge.example/acme/web/-/merge_requests/" + strconv.Itoa(n), l.links
}

func (l linkSource) IssueLink(n int) (string, bool) {
	return "https://forge.example/acme/web/-/issues/" + strconv.Itoa(n), l.links
}

const awayRepoName = "forge.example:acme/web"

func linksRouter(links bool) func(string) any {
	return (func(repo string) any {
		if repo == awayRepoName {
			return linkSource{links: links}
		}
		return nil
	})
}

// A link to a change or an issue of a repository on another host opens its
// page there; with no such page it opens Mergepace's own, never the main
// host's. On the main host every link stays as it was.
func TestChangeLinksOfAnotherHost(t *testing.T) {
	t.Parallel()
	main := changeLinks{Web: "https://github.com", Elsewhere: linksRouter(true)}
	if got := pullURL(main, "acme/app", 5); got != "https://github.com/acme/app/pull/5" {
		t.Errorf("main host pull = %q", got)
	}
	if got := issueURL(main, "acme/app", 5); got != "https://github.com/acme/app/issues/5" {
		t.Errorf("main host issue = %q", got)
	}
	if got := main.Checks("acme/app", 5); got != "https://github.com/acme/app/pull/5/checks" {
		t.Errorf("main host checks = %q", got)
	}
	if got := pullURL(main, awayRepoName, 5); got != "https://forge.example/acme/web/-/merge_requests/5" {
		t.Errorf("other host pull = %q", got)
	}
	if got := issueURL(main, awayRepoName, 5); got != "https://forge.example/acme/web/-/issues/5" {
		t.Errorf("other host issue = %q", got)
	}
	if got := main.Checks(awayRepoName, 5); strings.HasSuffix(got, "/checks") || strings.Contains(got, "github.com") {
		t.Errorf("other host checks = %q", got)
	}
	none := changeLinks{Web: "https://github.com", Elsewhere: linksRouter(false)}
	full := changeLinks{Web: "https://github.com", Elsewhere: linksRouter(false), Own: "https://mp.example"}
	for _, l := range []string{pullURL(none, awayRepoName, 5), issueURL(none, awayRepoName, 5), none.Checks(awayRepoName, 5), pullURL(full, awayRepoName, 5)} {
		if strings.Contains(l, "github.com") || strings.Contains(l, "forge.example/") || !strings.Contains(l, "/r/"+awayRepoName) {
			t.Errorf("a host with no page links to %q, want Mergepace's own page", l)
		}
	}
	if got := pullURL(full, awayRepoName, 5); !strings.HasPrefix(got, "https://mp.example/r/") {
		t.Errorf("full address = %q", got)
	}
}

// The places that make links from a repository's name give no github.com
// address for one on another host.
func TestPlacesLinkToTheOtherHost(t *testing.T) {
	t.Parallel()
	l := changeLinks{Web: "https://github.com", Elsewhere: linksRouter(true)}
	items := []stuck.Item{
		{Kind: stuck.CIStopped, Ref: "PR #4", Why: "tests stopped"},
		{Kind: stuck.Held, Ref: "#6", Why: "waiting"},
		{Kind: stuck.Held, Ref: "acme/web", Why: "#9 had 3 review rounds (the last on #12), so it is set aside.", Refs: []string{"PR #1"}},
	}
	for _, line := range stuckLines(l, awayRepoName, items) {
		urls := append([]string{line.URL}, line.RefURLs...)
		for _, u := range urls {
			if strings.Contains(u, "github.com") {
				t.Errorf("a stuck row links to %q", u)
			}
		}
	}
	for _, u := range []string{followUIRows(l, []notify.Follow{{Repo: awayRepoName, PR: 4}})[0].Href} {
		if strings.Contains(u, "github.com") {
			t.Errorf("a followed change links to %q", u)
		}
	}
	for _, row := range heldRows(l, awayRepoName, []route.Queued{{Task: route.Task{Ref: "#3", Number: 3}, WaitsFor: "x"}}) {
		if strings.Contains(row.Link, "github.com") {
			t.Errorf("a held task links to %q", row.Link)
		}
	}
	for _, row := range startedRows(l, awayRepoName, []route.RunningAgent{{PR: 2}, {Task: "#8"}}, time.Unix(1_700_000_000, 0)) {
		if strings.Contains(row.URL, "github.com") {
			t.Errorf("a started run links to %q", row.URL)
		}
	}
}
