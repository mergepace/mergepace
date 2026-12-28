package web

import (
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/docs/guide"
	"github.com/mergepace/mergepace/internal/web/wspages"
)

var (
	// "the **Agents** tab", "its Defaults tab".
	docTab = regexp.MustCompile(`\*{0,2}([A-Z][a-z]+)\*{0,2}\s+tab\b`)
	// Tabs there were: in bold they send a person to something that is gone.
	// "**Rules**" stays in the code host's own Settings, then Rules.
	goneTab = regexp.MustCompile(`\*\*(Team|Overview|Board|Activity)\*\*|(?:^|[^,n] )\*\*Rules\*\* (?:tab|holds|page)`)
)

// README and the guide name only tabs the app has, so a tab that gets another
// name takes them along.
func TestDocsNameTabsTheAppHas(t *testing.T) {
	t.Parallel()
	var tabs []string
	for _, tab := range repoTabs {
		tabs = append(tabs, tab.Name)
	}
	for _, tab := range wspages.Tabs("/w/acme", "", 2) {
		tabs = append(tabs, tab.Text)
	}
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	pages := map[string]string{"README.md": string(readme)}
	err = fs.WalkDir(guide.Files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path.Dir(name) == "whats-new" {
			return err
		}
		b, err := fs.ReadFile(guide.Files, name)
		pages[name] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range pages {
		for _, m := range docTab.FindAllStringSubmatch(text, -1) {
			if !slices.Contains(tabs, m[1]) {
				t.Errorf("%s names a tab the app doesn't have: %q", name, m[0])
			}
		}
		if m := goneTab.FindString(text); m != "" {
			t.Errorf("%s names a tab that is gone: %q", name, m)
		}
	}
	for _, want := range tabs[:len(repoTabs)] {
		if !strings.Contains(pages["getting-started.md"], "**"+want+"**") {
			t.Errorf("Getting started's tour doesn't name %s", want)
		}
	}
}
