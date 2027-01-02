package web

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/events"
)

// #1948: a review event keeps the first line of the review's text, cut as
// a merged pull request's title is, and the link to that exact review; an
// empty text or a link that isn't this pull request's review still records
// the event, as before, without them.
func TestWebhookReviewKeepsFirstLineAndLink(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	const link = "https://github.com/acme/app/pull/7#pullrequestreview-123456"
	review := func(login, body, url string) string {
		return `{"action":"submitted","repository":{"full_name":"acme/app","default_branch":"main"},` +
			`"review":{"state":"approved","commit_id":"aaaaaaaaaaaaaaaa","body":` + jsonString(body) + `,"html_url":` + jsonString(url) + `,"user":{"login":"` + login + `"}},` +
			`"pull_request":{"number":7,"state":"open","user":{"login":"octo"},"head":{"ref":"claude/x","sha":"ffffffffffffffff"}}}`
	}
	long := strings.Repeat("é", events.TitleMax+20)
	cases := []struct {
		login, body, url string
		title, link      string
	}{
		{"a", "\n  \r\n  Looks   good,\tmerge it  \r\nSecond line\n", link, "Looks good, merge it", link},
		{"b", "", "", "", ""},
		{"c", long, "https://github.com/acme/app/pull/8#pullrequestreview-1", string([]rune(long)[:events.TitleMax-1]) + "…", ""},
		{"d", "ok", "javascript:alert(1)//github.com/acme/app/pull/7#pullrequestreview-1", "ok", ""},
		{"e", "ok", "https://github.com/other/app/pull/7#pullrequestreview-1", "ok", ""},
		{"f", "ok", "https://github.com/acme/app/pull/7?x=1#pullrequestreview-1", "ok", ""},
		{"g", "ok", "https://user@github.com/acme/app/pull/7#pullrequestreview-1", "ok", ""},
		{"h", "ok", "https://github.com/acme/app/pull/7#issuecomment-1", "ok", ""},
		{"i", "ok", "http://github.com/acme/app/pull/7#pullrequestreview-1", "ok", ""},
		{"j", "ok", "https://ghe.example.com/ACME/App/pull/7#pullrequestreview-9", "ok", "https://ghe.example.com/ACME/App/pull/7#pullrequestreview-9"},
	}
	for _, c := range cases {
		deliverOK(t, srv.URL, "pull_request_review", review(c.login, c.body, c.url))
	}
	got := kindEvents(app, events.Review)
	if len(got) != len(cases) {
		t.Fatalf("%d review events, want %d: %+v", len(got), len(cases), got)
	}
	for i, c := range cases {
		e := got[i]
		if e.Agent != c.login || e.PR != 7 || e.Detail != "approved aaaaaaaaaaaa" {
			t.Errorf("review %s recorded as %+v; want it recorded as before", c.login, e)
		}
		if e.Title != c.title {
			t.Errorf("review %s's title = %q; want %q", c.login, e.Title, c.title)
		}
		if e.Link != c.link {
			t.Errorf("review %s's link = %q; want %q", c.login, e.Link, c.link)
		}
	}
}
