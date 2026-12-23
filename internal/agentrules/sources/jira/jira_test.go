package jira_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/agentrules/sources/jira"
	"github.com/mergepace/mergepace/internal/agentrules/sources/jira/jiracloud"
	"github.com/mergepace/mergepace/internal/agentrules/sources/sourcetest"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
)

func jiraFor(t *testing.T, f *integrationtest.Fake, projects string) *jira.Jira {
	t.Helper()
	site := f.URL
	if site == "" { // the kit's placeholder, made only to read the Spec
		site = "https://acme.atlassian.net"
	}
	secret := f.Secret
	if secret == "" {
		secret = "placeholder-token"
	}
	j, err := (&jira.Jira{Client: f.Client}).ForConnection(
		map[string]string{"url": site, "email": "bot@example.com"},
		map[string]string{"projects": projects},
		map[string]string{"token": secret})
	if err != nil {
		t.Fatal(err)
	}
	return j
}

// issueJSON is Jira's answer for an issue whose description is one paragraph.
func issueJSON(text string) []byte {
	sum := sha256.Sum256([]byte(text))
	b, _ := json.Marshal(map[string]any{"fields": map[string]any{
		"summary": "Rules",
		"updated": "2026-11-01T10:00:00.000+0000#" + hex.EncodeToString(sum[:4]),
		"description": map[string]any{"type": "doc", "version": 1, "content": []any{
			map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": text}}}}},
	}})
	return b
}

func TestJiraConformance(t *testing.T) {
	t.Parallel()
	sourcetest.Run(t, sourcetest.Fixture{
		Bad: []string{"", "not a key", "proj-123", "PROJ", "PROJ-0", "PROJ-12 x", "https://acme.atlassian.net/browse/PROJ-1"},
		New: func(t *testing.T, f *integrationtest.Fake) sourcetest.Setup {
			return sourcetest.Setup{
				Source:  jiraFor(t, f, "MOB\nPROJ"),
				Address: "PROJ-123",
				Render: func(text string) (string, []byte) {
					return "application/json", issueJSON(text)
				},
			}
		},
	})
}

func TestJiraRegistered(t *testing.T) {
	t.Parallel()
	src, ok := sources.Default.Lookup("jira")
	if !ok {
		t.Fatal("the jira source isn't registered")
	}
	spec := src.Spec()
	if err := spec.Check(); err != nil {
		t.Fatal(err)
	}
	if spec.Title != "Jira" {
		t.Errorf("title %q", spec.Title)
	}
	if src.Changes() != sources.ChangesDaily {
		t.Errorf("Changes() = %q, want daily without a webhook", src.Changes())
	}
	if _, err := src.Read(context.Background(), "PROJ-1"); err == nil || !strings.Contains(err.Error(), "isn't connected") {
		t.Errorf("an unconnected source read: %v", err)
	}
	if got := (&jira.Jira{Event: true}).Changes(); got != sources.ChangesEvent {
		t.Errorf("Changes() with a webhook = %q, want event", got)
	}
}

func TestJiraReachesIsTheProject(t *testing.T) {
	t.Parallel()
	spec := (&jira.Jira{}).Spec()
	r, ok := spec.Reaches(integration.Request{URL: "https://acme.atlassian.net/rest/api/3/issue/FIN-7?fields=summary"})
	if !ok || r.Key != "projects" || r.Entry != "FIN" {
		t.Errorf("reach %+v ok %v", r, ok)
	}
	for _, u := range []string{"https://acme.atlassian.net/rest/api/3/search", "https://acme.atlassian.net/rest/api/3/issue/FIN-7/comment"} {
		if _, ok := spec.Reaches(integration.Request{URL: u}); ok {
			t.Errorf("%s was placed in a project", u)
		}
	}
	if _, ok := spec.Reaches(integration.Request{Method: "PUT", URL: "https://acme.atlassian.net/rest/api/3/issue/FIN-7"}); ok {
		t.Error("a write was placed")
	}
}

func TestJiraStaysInScope(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&jira.Jira{}).Spec())
	f.Serve(func(w http.ResponseWriter, r *http.Request) { w.Write(issueJSON("hi")) })
	j := jiraFor(t, f, "MOB")
	_, err := sources.Fetch(context.Background(), j, "FIN-7")
	if err == nil || !strings.Contains(err.Error(), "can't reach project FIN") {
		t.Fatalf("a project outside the scope was read: %v", err)
	}
	// The shared client's guard refuses it too, whatever the adapter checks.
	g := &integration.Guard{Spec: j.Spec(), Scope: map[string]string{"projects": "MOB"}, MayServe: []string{"acme/app"}, For: "acme/app"}
	_, err = f.Client.Do(integration.WithGuard(context.Background(), g), integration.Request{URL: f.URL + "/rest/api/3/issue/FIN-7"})
	if err == nil {
		t.Error("the guard let a call outside the scope through")
	}
	g.Scope = map[string]string{"projects": "MOB\nFIN"}
	d, err := sources.Fetch(integration.WithGuard(context.Background(), g), jiraFor(t, f, "MOB\nFIN"), "FIN-7")
	if err != nil || d.Text != "hi" {
		t.Errorf("in scope: %q, %v", d.Text, err)
	}
}

func TestJiraSendsAccountAndAsksForOnlyTheDescription(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&jira.Jira{}).Spec())
	var auth, path, fields string
	f.Serve(func(w http.ResponseWriter, r *http.Request) {
		auth, path, fields = r.Header.Get("Authorization"), r.URL.Path, r.URL.Query().Get("fields")
		w.Write(issueJSON("hi"))
	})
	d, err := sources.Fetch(context.Background(), jiraFor(t, f, "PROJ"), " PROJ-9 ")
	if err != nil {
		t.Fatal(err)
	}
	if want := "Basic " + base64.StdEncoding.EncodeToString([]byte("bot@example.com:"+f.Secret)); auth != want {
		t.Errorf("Authorization %q", auth)
	}
	if path != "/rest/api/3/issue/PROJ-9" || fields != "summary,description,updated" {
		t.Errorf("asked for %s?fields=%s: only the summary, description and update time may be read", path, fields)
	}
	if d.Title != "PROJ-9: Rules" || !strings.HasPrefix(d.Version, "2026-11-01T10:00:00.000+0000") {
		t.Errorf("title %q, version %q: the version is the issue's last update", d.Title, d.Version)
	}
}

func TestJiraForConnectionSaysWhatToFix(t *testing.T) {
	t.Parallel()
	ok := map[string]string{"url": "https://acme.atlassian.net", "email": "bot@example.com"}
	scope, sec := map[string]string{"projects": "MOB"}, map[string]string{"token": "x"}
	with := func(k, v string) map[string]string {
		m := map[string]string{}
		for a, b := range ok {
			m[a] = b
		}
		m[k] = v
		return m
	}
	cases := map[string]struct {
		opts, scope, sec map[string]string
	}{
		"http site":    {with("url", "http://acme.atlassian.net"), scope, sec},
		"site path":    {with("url", "https://acme.atlassian.net/jira"), scope, sec},
		"no email":     {with("email", ""), scope, sec},
		"no token":     {ok, scope, nil},
		"no projects":  {ok, map[string]string{}, sec},
		"colon in key": {with("email", "a:b@example.com"), scope, sec},
	}
	for name, c := range cases {
		if _, err := (&jira.Jira{}).ForConnection(c.opts, c.scope, c.sec); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := (&jira.Jira{}).ForConnection(ok, scope, sec); err != nil {
		t.Error(err)
	}
}

func TestToText(t *testing.T) {
	t.Parallel()
	const adf = `{"type":"doc","version":1,"content":[
 {"type":"heading","attrs":{"level":2},"content":[{"type":"text","text":"Rules"}]},
 {"type":"paragraph","content":[{"type":"text","text":"Be "},{"type":"text","text":"kind","marks":[{"type":"strong"}]},{"type":"hardBreak"},{"type":"mention","attrs":{"text":"@sam"}}]},
 {"type":"bulletList","content":[
   {"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"one"}]},
     {"type":"orderedList","content":[{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"inner"}]}]}]}]},
   {"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"two"}]}]}]},
 {"type":"mediaSingle","content":[{"type":"media","attrs":{"id":"img-1","type":"file"}}]},
 {"type":"codeBlock","content":[{"type":"text","text":"go test"}]},
 {"type":"table","content":[
   {"type":"tableRow","content":[{"type":"tableHeader","content":[{"type":"paragraph","content":[{"type":"text","text":"A"}]}]},{"type":"tableHeader","content":[{"type":"paragraph","content":[{"type":"text","text":"B|C"}]}]}]},
   {"type":"tableRow","content":[{"type":"tableCell","content":[{"type":"paragraph","content":[{"type":"text","text":"1"}]}]},{"type":"tableCell","content":[{"type":"paragraph","content":[{"type":"text","text":"2"}]}]}]}]},
 {"type":"somethingNew","content":[{"type":"paragraph","content":[{"type":"text","text":"dropped"}]}]}
]}`
	want := "## Rules\n\nBe kind\n@sam\n\n- one\n  1. inner\n- two\n\n```\ngo test\n```\n\n| A | B\\|C |\n| --- | --- |\n| 1 | 2 |"
	if got := jiracloud.Text(json.RawMessage(adf)); got != want {
		t.Errorf("got:\n%q\nwant:\n%q", got, want)
	}
	for _, empty := range []string{``, `null`, `"text"`, `{"type":"doc"}`} {
		if got := jiracloud.Text(json.RawMessage(empty)); got != "" {
			t.Errorf("%q gave %q, want nothing", empty, got)
		}
	}
	deep := strings.Repeat(`{"type":"blockquote","content":[`, 100) + `{"type":"paragraph","content":[{"type":"text","text":"x"}]}` + strings.Repeat(`]}`, 100)
	if got := jiracloud.Text(json.RawMessage(`{"type":"doc","content":[` + deep + `]}`)); strings.Contains(got, "x") {
		t.Error("a document nested without end was read to the bottom")
	}
}

// #4849: the Jira site goes through the shared public https check: localhost
// is refused as everywhere else, and each refusal names the Jira site and
// says what to do next.
func TestJiraSiteSaysWhatToDoNext(t *testing.T) {
	t.Parallel()
	validate := (&jira.Jira{}).Spec().Options[0].Validate
	if err := validate("https://acme.atlassian.net/"); err != nil {
		t.Errorf("a public site is refused: %v", err)
	}
	for raw, want := range map[string]string{
		"http://acme.atlassian.net":       "Give the full https:// address, e.g. https://acme.atlassian.net.",
		"https://192.168.1.4":             "The Jira site address points to a private or local address (192.168.1.4); give a public one, or ask whoever runs this Mergepace server to allow it.",
		"https://localhost":               "The Jira site address points to this computer (localhost); give a public one, or ask whoever runs this Mergepace server to allow it.",
		"https://acme.atlassian.net#x":    "Take the #part off the end of the Jira site address; it is never sent.",
		"https://acme.atlassian.net/jira": "with nothing after the name",
	} {
		if err := validate(raw); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Validate(%q) = %v, want %q", raw, err, want)
		}
	}
}
