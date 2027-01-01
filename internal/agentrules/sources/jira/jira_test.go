package jira_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/agentrules/sources/jira"
	"github.com/mergepace/mergepace/internal/agentrules/sources/sourcetest"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
	"github.com/mergepace/mergepace/internal/store"
)

// conn is a connection to the fake's site, with these projects.
func conn(t *testing.T, f *integrationtest.Fake, projects string) integration.Connection {
	t.Helper()
	site := f.URL
	if site == "" { // the kit's placeholder, made only to read the Spec
		site = "https://acme.atlassian.net"
	}
	secret := f.Secret
	if secret == "" {
		secret = "placeholder-token"
	}
	return integration.Connection{
		Options: map[string]string{"url": site, "email": "bot@example.com"},
		Scope:   map[string]string{"projects": projects},
		Secrets: map[string]string{"token": secret},
	}
}

// jiraFor is the registered Jira, reading through a connection to f.
func jiraFor(t *testing.T, f *integrationtest.Fake, projects string) sources.DocSource {
	t.Helper()
	c := conn(t, f, projects)
	return registered(t).Through(f.Client, func(context.Context) (integration.Connection, error) { return c, nil })
}

// registered is the Jira in sources.Default, as a source that reads only
// through a connection.
func registered(t *testing.T) sources.Through {
	t.Helper()
	src, ok := sources.Default.Lookup(jira.Name)
	if !ok {
		t.Fatalf("%s isn't registered", jira.Name)
	}
	th, ok := sources.ThroughOf(src)
	if !ok {
		t.Fatal("Jira doesn't read through a connection")
	}
	return th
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
		Bad: []string{"", "not a key", "http://acme.atlassian.net/browse/PROJ-1", "PROJ", "PROJ-0", "PROJ-12 x", "https://acme.atlassian.net/browse/PROJ"},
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
	src := registered(t)
	if sources.Readable(src) {
		t.Error("the registered Jira, with no connection, is offered")
	}
	if !sources.Readable(jiraFor(t, &integrationtest.Fake{Client: &integration.Client{}}, "MOB")) {
		t.Error("Jira with a connection isn't readable")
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

// Within says, with no call and no secret, whether an issue is in one of
// the connection's projects on a usable site, in words that say what to fix.
func TestJiraWithinSaysWhatToFix(t *testing.T) {
	t.Parallel()
	ok := integration.Connection{
		Options: map[string]string{"url": "https://acme.atlassian.net", "email": "bot@example.com"},
		Scope:   map[string]string{"projects": "MOB\nfin"},
	}
	with := func(opt, scope map[string]string) integration.Connection {
		c := integration.Connection{Options: map[string]string{}, Scope: map[string]string{}}
		for k, v := range ok.Options {
			c.Options[k] = v
		}
		for k, v := range ok.Scope {
			c.Scope[k] = v
		}
		for k, v := range opt {
			c.Options[k] = v
		}
		for k, v := range scope {
			c.Scope[k] = v
		}
		return c
	}
	src := registered(t)
	for _, address := range []string{"MOB-1", " FIN-22 ", "mob-1", "https://acme.atlassian.net/browse/MOB-1?focusedCommentId=3", "https://acme.atlassian.net/jira/software/projects/MOB/boards/1?selectedIssue=mob-1"} {
		if err := src.Within(ok, address); err != nil {
			t.Errorf("Within(%q) = %v", address, err)
		}
	}
	for name, c := range map[string]struct {
		conn    integration.Connection
		address string
		want    string
	}{
		"another project": {ok, "HR-3", "can't reach project HR"},
		"no projects":     {with(nil, map[string]string{"projects": ""}), "MOB-1", "can't reach project MOB"},
		"bad key":         {ok, "mob", "its key, like PROJ-123"},
		"another site":    {ok, "https://other.atlassian.net/browse/MOB-1", "isn't on acme.atlassian.net"},
		"http site":       {with(map[string]string{"url": "http://acme.atlassian.net"}, nil), "MOB-1", "Jira site"},
		"site path":       {with(map[string]string{"url": "https://acme.atlassian.net/jira"}, nil), "MOB-1", "nothing after the name"},
		"no email":        {with(map[string]string{"email": ""}, nil), "MOB-1", "account email"},
		"colon in email":  {with(map[string]string{"email": "a:b@example.com"}, nil), "MOB-1", "account email"},
	} {
		if err := src.Within(c.conn, c.address); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	spec := src.Spec()
	if err := spec.Scope[0].Validate("MOB\nnot a key"); err == nil {
		t.Error("a line that isn't a project key was accepted")
	}
	if err := spec.Scope[0].Validate(""); err != nil {
		t.Errorf("an empty list, which reads nothing, is refused: %v", err)
	}
	if err := spec.Options[1].Validate("a:b@example.com"); err == nil {
		t.Error("an email with a colon was accepted")
	}
}

// Without its token, a connection reads nothing and says what to add.
func TestJiraNeedsTheToken(t *testing.T) {
	t.Parallel()
	c := conn(t, &integrationtest.Fake{}, "MOB")
	c.Secrets = nil
	src := registered(t).Through(nil, func(context.Context) (integration.Connection, error) { return c, nil })
	if _, err := src.Read(context.Background(), "MOB-1"); err == nil || !strings.Contains(err.Error(), "no API token") {
		t.Errorf("read without a token: %v", err)
	}
	if _, err := registered(t).(integration.Connectable).Test(context.Background(), c); err == nil || !strings.Contains(err.Error(), "no API token") {
		t.Errorf("test without a token: %v", err)
	}
}

// The connection's test reads each project once, with the account, and says
// which it read; a project the account can't browse is named.
func TestJiraTestReadsTheProjects(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, registered(t).Spec())
	var mu sync.Mutex
	var paths []string
	f.Serve(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		if r.Header.Get("Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("bot@example.com:"+f.Secret)) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/HR") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Write([]byte(`{"key":"MOB","name":"Mobile"}`))
	})
	tester, ok := registered(t).Through(f.Client, nil).(integration.Connectable)
	if !ok {
		t.Fatal("Jira has no connection test")
	}
	g := &integration.Guard{Spec: tester.Spec(), Scope: map[string]string{"projects": "MOB\nFIN\nHR"}, Test: true}
	ctx := integration.WithGuard(context.Background(), g)
	msg, err := tester.Test(ctx, conn(t, f, "MOB\nFIN"))
	if err != nil || msg != "Read the projects MOB and FIN." {
		t.Errorf("test: %q, %v", msg, err)
	}
	mu.Lock()
	got := strings.Join(paths, " ")
	mu.Unlock()
	if got != "/rest/api/3/project/MOB /rest/api/3/project/FIN" {
		t.Errorf("asked for %s", got)
	}
	if _, err := tester.Test(ctx, conn(t, f, "HR")); err == nil || !strings.Contains(err.Error(), "can't show the project HR") || strings.Contains(err.Error(), f.Secret) {
		t.Errorf("a project it can't browse: %v", err)
	}
	if _, err := tester.Test(ctx, conn(t, f, "")); err == nil || !strings.Contains(err.Error(), "lists no projects") {
		t.Errorf("no projects: %v", err)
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
	if got := jira.ToText(json.RawMessage(adf)); got != want {
		t.Errorf("got:\n%q\nwant:\n%q", got, want)
	}
	for _, empty := range []string{``, `null`, `"text"`, `{"type":"doc"}`} {
		if got := jira.ToText(json.RawMessage(empty)); got != "" {
			t.Errorf("%q gave %q, want nothing", empty, got)
		}
	}
	deep := strings.Repeat(`{"type":"blockquote","content":[`, 100) + `{"type":"paragraph","content":[{"type":"text","text":"x"}]}` + strings.Repeat(`]}`, 100)
	if got := jira.ToText(json.RawMessage(`{"type":"doc","content":[` + deep + `]}`)); strings.Contains(got, "x") {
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

// oneConn is a store with one workspace connection.
type oneConn struct{ c store.Connection }

func (o oneConn) LevelConnection(_ context.Context, level, levelID, integ string) (store.Connection, bool, error) {
	return o.c, level == o.c.Level && levelID == o.c.LevelID && integ == o.c.Integration, nil
}

// Through a workspace's connection, an issue reaches a private repository
// the connection serves, and never a public one: nothing is even asked of
// Jira for it.
func TestJiraThroughAWorkspaceNeverReachesAPublicRepository(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, registered(t).Spec())
	var mu sync.Mutex
	calls := 0
	f.Serve(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		w.Write(issueJSON("Ship small."))
	})
	c := conn(t, f, "MOB")
	const ws = "host.example:5"
	st := oneConn{store.Connection{ID: "c-1", Level: docconnect.Level, LevelID: ws, Integration: jira.Name,
		Options: c.Options, Scope: c.Scope, MayServe: []string{"acme/app", "acme/site"}, SealedSecret: []byte("sealed")}}
	rd := &docconnect.Reader{
		Store:  st,
		Open:   func(context.Context, store.Connection) (map[string]string, error) { return c.Secrets, nil },
		Client: f.Client,
		RepoNow: func(_ context.Context, repo string) (docconnect.Repo, error) {
			return docconnect.Repo{Host: "host.example", OwnerID: "5", Public: repo == "acme/site"}, nil
		},
	}
	got := rd.Read(context.Background(), registered(t), store.RefLevelRepository, "acme/app", "MOB-4")
	if got.Err != nil || got.Doc.Text != "Ship small." {
		t.Fatalf("private repository: %+v", got)
	}
	got = rd.Read(context.Background(), registered(t), store.RefLevelRepository, "acme/site", "MOB-4")
	if got.Err == nil || !got.Stop || !strings.Contains(got.Err.Error(), "is public") || got.Doc.Text != "" {
		t.Errorf("public repository: %+v", got)
	}
	gate := &docconnect.Gate{Store: st}
	if gate.Serves(context.Background(), registered(t), ws, "acme/app", "HR-1") {
		t.Error("an issue outside the projects is served")
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Errorf("%d calls to Jira, want 1: the public repository's read must ask nothing", calls)
	}
}

// Jira for documents and Confluence share one Atlassian account on one
// cloud site, both ways: the site in each one's own form, the email and
// the token taken over. A Confluence on its own server, or one with a
// port, shares no site.
func TestJiraAndConfluenceShareAnAccount(t *testing.T) {
	t.Parallel()
	j, c := (&jira.Jira{}).Spec(), (&sources.Confluence{}).Spec()
	options, secrets, ok := integration.SameAccount(c, map[string]string{"url": "https://Acme.atlassian.net/wiki/", "email": "bot@example.com"}, j)
	if !ok || !reflect.DeepEqual(options, map[string]string{jira.OptURL: "https://acme.atlassian.net", jira.OptEmail: "bot@example.com"}) || !reflect.DeepEqual(secrets, []string{jira.SecretToken}) {
		t.Fatalf("from Confluence: %v %v %v", options, secrets, ok)
	}
	if _, err := j.CheckOptions(options); err != nil {
		t.Errorf("Jira refuses what it takes over: %v", err)
	}
	options, secrets, ok = integration.SameAccount(j, map[string]string{jira.OptURL: "https://acme.atlassian.net", jira.OptEmail: "bot@example.com"}, c)
	if !ok || !reflect.DeepEqual(options, map[string]string{"url": "https://acme.atlassian.net/wiki", "email": "bot@example.com"}) || !reflect.DeepEqual(secrets, []string{"token"}) {
		t.Fatalf("from Jira: %v %v %v", options, secrets, ok)
	}
	if _, err := c.CheckOptions(options); err != nil {
		t.Errorf("Confluence refuses what it takes over: %v", err)
	}
	for _, url := range []string{"https://wiki.example.com", "https://wiki.example.com/confluence", "https://acme.atlassian.net:8443/wiki", "not an address"} {
		if options, _, ok := integration.SameAccount(c, map[string]string{"url": url, "email": "bot@example.com"}, j); ok {
			t.Errorf("%s: shared, as %v", url, options)
		}
	}
	if _, _, ok := integration.SameAccount(c, map[string]string{"url": "https://acme.atlassian.net/wiki"}, j); ok {
		t.Error("shared without an email")
	}
}
