package integration

import (
	"strings"
	"testing"
)

func TestCleanSiteRoot(t *testing.T) {
	t.Parallel()
	w := URLWords{Address: "the Jira site address", Example: "https://acme.atlassian.net"}
	for _, c := range []struct{ in, want, err string }{
		{"https://acme.atlassian.net", "https://acme.atlassian.net", ""},
		{" https://acme.atlassian.net/ ", "https://acme.atlassian.net", ""},
		{"https://acme.atlassian.net/wiki", "", "with nothing after the name"},
		{"https://acme.atlassian.net/?a=b", "", "with nothing after the name"},
		{"http://acme.atlassian.net", "", "https"},
		{"", "", "full https"},
	} {
		got, err := CleanSiteRoot(c.in, "your Jira site", w)
		if c.err == "" && (err != nil || got != c.want) {
			t.Errorf("%q: got %q, %v; want %q", c.in, got, err, c.want)
		}
		if c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err) || got != "") {
			t.Errorf("%q: got %q, %v; want an error saying %q", c.in, got, err, c.err)
		}
	}
}
