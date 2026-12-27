package web

import (
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
)

// ---- The one-choice Rules page (#282) ----

var answerVersion = regexp.MustCompile(`(?:data-version=|name="v" value=)"([0-9a-f]+)"`)

// rulesVersionOn is the version the page's answers carry.
func rulesVersionOn(t *testing.T, page string) string {
	t.Helper()
	m := answerVersion.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no version on the page:\n%s", page)
	}
	return m[1]
}

func savedMerge(app *Server) *mergerule.Policy {
	st, _ := app.Settings.Get("acme/app")
	return st.Merge
}

func mustPreset(t *testing.T, name string) mergerule.Policy {
	t.Helper()
	p, ok := mergerule.Preset(name)
	if !ok {
		t.Fatal(name)
	}
	return p
}

func TestAnswerOf(t *testing.T) {
	t.Parallel()

	for _, n := range answerNames {
		if got, rr := answerOf(mustPreset(t, n)); got != n || rr {
			t.Errorf("%s read back as %q %v", n, got, rr)
		}
		p, _ := answerPolicy(n, mergerule.Default(), nil, true)
		if got, rr := answerOf(p); got != n || !rr {
			t.Errorf("%s with a reviewer for risky files read back as %q %v", n, got, rr)
		}
	}
	if got, _ := answerOf(mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.AgentMerges}}); got != "" {
		t.Errorf("no tests line read back as %q", got)
	}
}

// #1228: one name for each thing: the answers' titles are the presets'
// own (answerTitles is mergerule.PresetTitles), so Start from and the
// answers can't differ. #1296: what can still go wrong is an answer with
// no preset title (a name missing from PresetTitles), which would show a
// card with no name, or two answers with the same name.
func TestPresetTitlesMatchAnswers(t *testing.T) {
	t.Parallel()

	seen := map[string]string{}
	for _, n := range answerNames {
		title := strings.TrimSpace(answerTitles[n])
		if title == "" {
			t.Errorf("answer %s has no title", n)
			continue
		}
		if other, ok := seen[title]; ok {
			t.Errorf("answers %s and %s are both called %q", other, n, title)
		}
		seen[title] = n
	}
}
