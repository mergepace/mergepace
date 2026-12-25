package config

import (
	"strings"
	"testing"
)

// #1066: the server's file names the repositories with a live page; none
// has one by default, and an entry that isn't owner/name is refused.
func TestLivePageFromTheFile(t *testing.T) {
	t.Parallel()
	if _, ok := Default().LivePageOf("acme/app"); ok {
		t.Error("a live page by default")
	}
	c, err := parse(Default(), ".mergepace.yml", []byte("live_page:\n  repositories: [Acme/App]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if name, ok := c.LivePageOf("acme/app"); !ok || name != "Acme/App" {
		t.Errorf("listed: %q %v", name, ok)
	}
	for _, other := range []string{"", "acme", "acme/app2", "acme/app.json"} {
		if _, ok := c.LivePageOf(other); ok {
			t.Errorf("%q has a live page", other)
		}
	}
	for _, bad := range []string{"acme", "/app", "acme/", "acme/app/x", ""} {
		_, err := parse(Default(), ".mergepace.yml", []byte("live_page:\n  repositories: ['"+bad+"']\n"))
		if err == nil || !strings.Contains(err.Error(), "live_page.repositories") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if LivePageError(LivePage{Repositories: make([]string, MaxLivePages+1)}) == nil {
		t.Error("the list has no end")
	}
}
