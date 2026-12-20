package web

import (
	"fmt"
	"io/fs"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/docs/guide"
	"github.com/mergepace/mergepace/internal/settings"
)

// The guide's pages that say what a new repository starts on name the
// server's own starting size (settings.NewRepoUsage) and its numbers, and
// never another size (#290).
func TestGuideNewRepoSize(t *testing.T) {
	t.Parallel()
	p, ok := settings.UsageByKey(settings.NewRepoUsage)
	if !ok {
		t.Fatalf("no preset %q", settings.NewRepoUsage)
	}
	var names []string
	for _, q := range settings.UsagePresets {
		names = append(names, q.Name, q.Key)
	}
	startsOn := regexp.MustCompile(`(?i)starts\s+on\s+(?:\*\*)?(` + strings.Join(names, "|") + `)\b`)
	for _, f := range []string{"getting-started.md", "reference/setup-in-detail.md"} {
		b, err := fs.ReadFile(guide.Files, f)
		if err != nil {
			t.Fatal(err)
		}
		src := strings.Join(strings.Fields(string(b)), " ")
		got := startsOn.FindAllStringSubmatch(src, -1)
		if len(got) == 0 {
			t.Errorf("%s doesn't say what a new repository starts on", f)
		}
		for _, m := range got {
			if m[1] != p.Name {
				t.Errorf("%s says a repository %q; the server starts it on %s", f, m[0], p.Name)
			}
		}
		for _, want := range []string{fmt.Sprintf("**%s** (%d agents at once", p.Name, p.MaxAgents), fmt.Sprintf("%d starts a day", p.DailyStarts), fmt.Sprintf("%d reviewer", p.Reviewers)} {
			if !strings.Contains(src, want) {
				t.Errorf("%s lacks %q", f, want)
			}
		}
	}
}
