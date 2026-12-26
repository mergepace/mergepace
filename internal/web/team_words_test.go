package web

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// teamWordFiles are the files of Agents and its connections whose texts
// follow docs/design/messages (#371): pages, errors, answers to agents and
// the terminal.
var teamWordFiles = []string{
	"agents*.go", "launchers*.go", "launchertrial*.go", "callin*.go", "cioffer*.go", "stoprun*.go",
	"serverkeys*.go", "setupcode*.go", "team*.go", "agentspage/*.go", "templates/agents.html",
	"../launcher/*.go", "../launcher/*/*.go", "../settings/agentpause.go", "../agenttoken/names.go",
	"../../cmd/mergepace/smoke.go",
}

// oldTeamWords are what no text for a person says any more: the old names
// of Agents, "just now" and "just then", and "This address is for the pages"
// (docs/design/messages, "Words" and "Error").
var oldTeamWords = regexp.MustCompile(`\bTeam (page|tab|screen|›)|\bon Team\b|(?i)\bjust (now|then)\b|address is for the pages`)

// teamTexts are the string literals of the Go files and the text outside
// {{/* comments */}} of the templates, by where they are.
func teamTexts(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	comment := regexp.MustCompile(`(?s)\{\{/\*.*?\*/\}\}`)
	fs := token.NewFileSet()
	for _, g := range teamWordFiles {
		files, err := filepath.Glob(g)
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: no files (%v)", g, err)
		}
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			if strings.HasSuffix(f, ".html") {
				b, err := os.ReadFile(f)
				if err != nil {
					t.Fatal(err)
				}
				out[f] = comment.ReplaceAllString(string(b), "")
				continue
			}
			af, err := parser.ParseFile(fs, f, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(af, func(n ast.Node) bool {
				if b, ok := n.(*ast.BasicLit); ok && b.Kind == token.STRING {
					if s, err := strconv.Unquote(b.Value); err == nil {
						out[fs.Position(b.Pos()).String()] = s
					}
				}
				return true
			})
		}
	}
	return out
}

func TestAgentsTextsSayAgentsAndNoJustNow(t *testing.T) {
	t.Parallel()
	for at, s := range teamTexts(t) {
		if w := oldTeamWords.FindString(s); w != "" {
			t.Errorf("%s says %q: write Agents, drop the time word, give one plain instruction (docs/design/messages): %q", at, w, s)
		}
	}
}

func TestTryAgainTextIsTheSharedError(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ what, state, want string }{
		{"Couldn't read this connection", "Nothing changed", "Couldn't read this connection. Nothing changed. Try again in 1 minute."},
		{"Couldn't pause this agent's connection", "Nothing was paused: ", "Couldn't pause this agent's connection. Nothing was paused. Try again in 1 minute."},
	} {
		if got := tryAgainText(c.what, c.state); got != c.want {
			t.Errorf("tryAgainText(%q, %q) = %q, want %q", c.what, c.state, got, c.want)
		}
	}
	if got, want := launcherGone("acme/app"), "The list of acme/app's connections has changed since you opened this page. Reload to see it as it is."; got != want {
		t.Errorf("launcherGone = %q, want %q", got, want)
	}
}

// Old notifications and links to /agents still land on Agents, with their
// query.
func TestOldAgentsLinksLandOnTeam(t *testing.T) {
	t.Parallel()
	srv := appServer(t, "mergepace-x")
	c := srv.Client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Get(srv.URL + "/r/acme/app/team?launcher=paused")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/r/acme/app/agents?launcher=paused" {
		t.Fatalf("GET /agents: %d to %q, want 302 to /r/acme/app/agents?launcher=paused", resp.StatusCode, resp.Header.Get("Location"))
	}
}
