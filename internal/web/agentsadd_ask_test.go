package web

import (
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/launcher"
)

// twoOptions is a kind whose Spec asks for more than the address.
type twoOptions struct{ *launcher.Fake }

func (k twoOptions) Spec() integration.Spec {
	return integration.Spec{Name: k.Name(), Title: "Two", Area: integration.AreaLauncher, Docs: "docs/launchers/webhook.md",
		Options: []integration.Option{{Key: "url", Label: "Address", Kind: integration.OptionURL}, {Key: "project", Label: "Project", Kind: integration.OptionText}}}
}

// An open "ask first" question in an agent row takes its own full-width line,
// so it doesn't squeeze the row's details into a narrow column (#2906).
func TestAgentRowAskFirstFullWidth(t *testing.T) {
	t.Parallel()
	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`\.agent-row\s*>\s*details\.ask-first\[open\]\s*\{[^}]*flex-basis:\s*100%`).Match(css) {
		t.Error("app.css: an open details.ask-first in .agent-row must have flex-basis: 100%")
	}
	tpl, err := os.ReadFile("templates/agents.html")
	if err != nil {
		t.Fatal(err)
	}
	// Every ask-first inside a row sits directly in .agent-row, where the rule reaches it.
	if n := strings.Count(string(tpl), `<details class="ask-first">`); n < 2 {
		t.Errorf("agents.html has %d ask-first questions, want the keys' and launchers' ones", n)
	}
}

// An open "ask first" question shows one red button, the one that does it:
// the button that opened it now reads "Keep the key", plain outlined, and
// still closes it (#2905).
func TestAskFirstOpenShowsKeepNotASecondRedButton(t *testing.T) {
	t.Parallel()

	site, _, app := signinApp(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	withPermission(t, app, "write")
	c, _ := signIn(t, site, "good")
	if code, _ := tokenForm(t, c, site.URL+"/connect/tokens", site.URL, url.Values{"repo": {"acme/app"}, "name": {"reviewer-2"}}); code != http.StatusOK {
		t.Fatalf("make: %d", code)
	}
	_, page := getTeam(t, c, site.URL+"/r/acme/app/agents")
	i := strings.Index(page, `action="/connect/tokens/cancel"`)
	if i < 0 {
		t.Fatalf("no Cancel for the key:\n%s", page)
	}
	row := page[strings.LastIndex(page[:i], `<details class="ask-first">`):]
	row = row[:strings.Index(row, "</details>")]
	summary := row[strings.Index(row, "<summary"):strings.Index(row, "</summary>")]
	for _, want := range []string{
		`<span class="ask-go">Cancel this key<span class="sr-only"> reviewer-2</span></span>`,
		`<span class="ask-back">Keep the key<span class="sr-only"> reviewer-2</span></span>`,
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("the opening button lacks %q:\n%s", want, summary)
		}
	}
	if strings.Contains(summary, "aria-label") {
		t.Errorf("an aria-label would hide the Keep wording from screen readers:\n%s", summary)
	}
	if !strings.Contains(row, `<button type="submit" class="danger">Cancel the key</button>`) {
		t.Errorf("the question lacks its red Cancel the key button:\n%s", row)
	}

	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	for what, re := range map[string]string{
		"Keep hidden while closed":     `details\.ask-first\s*>\s*summary\s+\.ask-back\s*\{\s*display:\s*none;?\s*\}`,
		"the action hidden while open": `details\.ask-first\[open\]\s*>\s*summary\s+\.ask-go\s*\{\s*display:\s*none;?\s*\}`,
		"Keep shown while open":        `details\.ask-first\[open\]\s*>\s*summary\s+\.ask-back\s*\{\s*display:\s*inline;?\s*\}`,
		"not red while open":           `details\.ask-first\[open\]\s*>\s*summary\.button\.danger\s*\{[^}]*color:\s*var\(--accent\)[^}]*border-color:\s*currentColor`,
	} {
		if !regexp.MustCompile(re).Match(css) {
			t.Errorf("app.css lacks the rule for %s", what)
		}
	}
	if regexp.MustCompile(`details\.ask-first[^{]*:has\(`).Match(css) {
		t.Error("app.css: ask-first must work without :has()")
	}
}

// Every page's ask-first red button has both labels: what it does, and the
// "Keep …" or "Not now" way back it reads while the question is open (#2905).
func TestEveryAskFirstButtonHasAWayBack(t *testing.T) {
	t.Parallel()
	open := regexp.MustCompile(`<summary class="button danger"[^>]*>(.*?)</summary>`)
	n := 0
	for _, name := range []string{"agents.html", "admin.html", "setup.html", "stopusing.html"} {
		tpl, err := os.ReadFile("templates/" + name)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range open.FindAllStringSubmatch(string(tpl), -1) {
			n++
			back := regexp.MustCompile(`<span class="ask-back">(Keep [^<]+|Not now)`).FindStringSubmatch(m[1])
			if !strings.Contains(m[1], `<span class="ask-go">`) || back == nil {
				t.Errorf("%s: ask-first button lacks its two labels: %s", name, m[0])
			}
		}
	}
	if n < 7 {
		t.Errorf("found %d ask-first red buttons, want every one", n)
	}
}
