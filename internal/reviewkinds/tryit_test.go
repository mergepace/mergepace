package reviewkinds

import (
	"strings"
	"testing"
)

func tryItMade(t *testing.T) Kind {
	t.Helper()
	for _, k := range ReadyMade() {
		if IsTryIt(k.Name) {
			return k
		}
	}
	t.Fatalf("%s isn't a ready-made kind", TryItName)
	return Kind{}
}

// TestTryItIsAdviceOnlyAndOff: Try the app is ready-made, off until an admin
// turns it on (no files, no labels, nothing offered by itself), and advice
// only (docs/design/kinds/tryit.md, "What it is").
func TestTryItIsAdviceOnlyAndOff(t *testing.T) {
	t.Parallel()
	k := tryItMade(t)
	if k.Needed() || !k.Advice || k.NoReview {
		t.Errorf("Try the app reviews, and is advice only: %+v", k)
	}
	if len(k.Files) != 0 || len(k.Labels) != 0 || k.Every() {
		t.Errorf("nothing calls it until an admin picks its files: %+v", k)
	}
	for _, o := range Offers([]string{"go.mod", "main.go", GuideFile}) {
		if IsTryIt(o.Kind.Name) {
			t.Errorf("Mergepace never offers files for it by itself: %+v", o)
		}
	}
	k.Files = []string{EveryPull}
	if err := k.Validate(); err != nil {
		t.Errorf("turned on for every pull request, it can be saved: %v", err)
	}
	// Advice only: a list that isn't whole doesn't call it (only needed
	// kinds are called then, fail closed).
	if got := Called([]Kind{tryItMade(t)}, Changes{}); len(got) != 0 {
		t.Errorf("an advice-only kind isn't called by a list that isn't known: %v", got)
	}
}

// TestTryItNamesNoLanguageOrCommand: its texts name no language, framework or
// start command (owner, 2026-12-27): the repository's guide says how.
func TestTryItNamesNoLanguageOrCommand(t *testing.T) {
	t.Parallel()
	k := tryItMade(t)
	for _, text := range []string{k.Text, k.Builders.Text} {
		low := strings.ToLower(text)
		for _, w := range []string{"npm", "yarn", "go run", "make ", "docker", "python", "node", "rails", "django", "react", "localhost", "port "} {
			if strings.Contains(low, w) {
				t.Errorf("Try the app names %q: %q", w, text)
			}
		}
	}
}

func TestIsTryIt(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{"Try the app": true, " try THE app ": true, "Tests": false, "": false} {
		if got := IsTryIt(name); got != want {
			t.Errorf("IsTryIt(%q) = %v", name, got)
		}
	}
}

// TestGuideIn: only a whole file list without the guide says its steps are
// missing; anything else is unknown, so no task is offered from a guess.
func TestGuideIn(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		tree  []string
		whole bool
		want  GuideState
	}{
		{"not known", nil, true, GuideUnknown},
		{"cut short", []string{"README.md"}, false, GuideUnknown},
		{"there", []string{"README.md", "docs/qa.md"}, true, GuideUnknown},
		{"there, other case", []string{"/Docs/QA.md"}, true, GuideUnknown},
		{"missing", []string{"README.md", "docs/other.md"}, true, GuideMissing},
		{"empty repository", []string{}, true, GuideMissing},
	} {
		if got := GuideIn(c.tree, c.whole); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
