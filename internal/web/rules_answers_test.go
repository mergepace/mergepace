package web

import (
	"io"
	"net/http"
	"net/url"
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

// pressed reports whether answer name is shown as the one in force on
// Change who may merge.
func pressed(page, name string) bool {
	return strings.Contains(page, `class="answer on" for="answer-`+name+`"`)
}

// pick posts a pick of answer name with version v, plus extra fields.
func pick(t *testing.T, site, name, v string, extra ...string) (*http.Response, string) {
	t.Helper()
	f := url.Values{"action": {"answer:" + name}, "v": {v}}
	for i := 0; i+1 < len(extra); i += 2 {
		f.Set(extra[i], extra[i+1])
	}
	return sendMerge(t, noFollow(), site, f)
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

// sendMergeHX posts the rules form as htmx does.
func sendMergeHX(t *testing.T, c *http.Client, site string, v url.Values) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+"/r/acme/app/settings/merge", strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	req.Header.Set("HX-Request", "true")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// answersCard is Change who may merge's #change-merge, the part htmx swaps
// in after a pick.
func answersCard(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `id="change-merge"`)
	if i < 0 {
		t.Fatalf("no answers card:\n%s", page)
	}
	return page[i:]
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
