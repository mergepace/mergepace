package web

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/githubhost"
	"github.com/mergepace/mergepace/internal/codehost/gitlab"
)

// The empty Today and the old-base step name the repository's own host.
func TestTodayAndOldBaseWordsElsewhere(t *testing.T) {
	t.Parallel()
	lab := (&gitlab.Adapter{}).Info()
	gh := (&githubhost.Adapter{}).Info()
	v := freshVerdict{wait: true, commits: []string{"c1"}, ahead: 1, all: true}

	_, _, needs := freshWords(v, "main", &lab)
	if !strings.Contains(needs, "Rebase source branch") || strings.Contains(needs, "GitHub") {
		t.Errorf("on GitLab the next step is %q", needs)
	}
	_, _, needs = freshWords(v, "main", &gh)
	_, _, same := freshWords(v, "main", nil)
	if needs != same || !strings.Contains(needs, "Update branch on GitHub, or merge main") {
		t.Errorf("on GitHub it reads %q, then %q", needs, same)
	}
	_, _, needs = freshWords(v, "main", &codehost.Info{Title: "Forge", Nouns: codehost.Nouns{Change: "change"}})
	if strings.Contains(needs, "GitHub") || !strings.Contains(needs, "(merge main into it") {
		t.Errorf("on a host with no button of its own: %q", needs)
	}

	for name, in := range map[string]overviewIn{
		"own list on": {NoTasks: true, Host: &lab, BuiltinOn: true, Repo: "gl:acme/web", Web: "https://github.com"},
		"no source":   {NoTasks: true, Host: &lab, Repo: "gl:acme/web", Web: "https://github.com"},
	} {
		c := overviewStatus(in)
		if all := c.Text + c.Link + c.LinkText; strings.Contains(all, "GitHub") || strings.Contains(all, "/issues") {
			t.Errorf("%s: names GitHub: %+v", name, c)
		}
	}
	if c := overviewStatus(overviewIn{NoTasks: true, Host: &lab, BuiltinOn: true, Repo: "gl:acme/web"}); !strings.HasSuffix(c.Link, "/tasks") {
		t.Errorf("own list: link %q", c.Link)
	}
	c := overviewStatus(overviewIn{NoTasks: true, Repo: "acme/web", Web: "https://github.com"})
	if !strings.Contains(c.Text, "issue on GitHub") || c.LinkText != "Open issues on GitHub ↗" {
		t.Errorf("on GitHub it changed: %+v", c)
	}
}
