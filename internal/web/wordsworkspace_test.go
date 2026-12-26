package web

import (
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
)

// hostOrgWords are the places a page may say organization: the code host's
// own, always with the host's name.
var hostOrgWords = regexp.MustCompile(`GitHub organizations?`)

// A page says workspace for a team's place in Mergepace, never organization
// (#665): organization is only the code host's, named with it.
func TestPagesSayWorkspace(t *testing.T) {
	t.Parallel()
	says := func(name, page string) {
		t.Helper()
		main := mainOf(page)
		if len(main) < 200 {
			t.Fatalf("%s: nothing to read: %q", name, main)
		}
		text := hostOrgWords.ReplaceAllString(main, "")
		if i := strings.Index(strings.ToLower(text), "organization"); i >= 0 {
			t.Errorf("%s says organization: …%s…", name, text[max(0, i-80):min(len(text), i+80)])
		}
	}
	site := newLevelPageSite(t)
	site.fl.put(apiOrg, levels.RunMinutes, levels.Entry{Value: 60, Lock: levels.Stricter})
	site.fl.put(apiOrg, levels.ReviewRounds, levels.Entry{Value: 3, Lock: levels.Locked})
	site.app.LevelsChanged()
	for _, p := range []string{"/w/acme?open=group", "/w/acme/people", "/w/acme/defaults", "/w/acme/defaults?open=limits"} {
		_, b := site.get(p)
		says(p, b)
	}
	o, _ := moveSite(t)
	_, b := o.get(moveSettings + "?open=ws2")
	says("settings", b)
	_, b = o.post(moveSettings, moveForm())
	says("the move's question", b)
	u, fl := limitsLevelsSite(t)
	fl.put(apiOrg, levels.ReviewRounds, levels.Entry{Value: 3, Lock: levels.Locked})
	u.app.LevelsChanged()
	says("a repository's Team", u.page())
	srv, _, _, _, _ := levelsSite(t)
	says("a repository's Rules", getPage(t, srv.URL))
}
