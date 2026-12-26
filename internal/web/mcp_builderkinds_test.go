package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/builderkinds"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/prompts"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/settings"
)

// memClaimKinds is a launcher store that keeps each claim's kinds in
// memory, as store.DB.SaveClaimKinds does.
type memClaimKinds struct {
	*fakeLaunchers
	mu   sync.Mutex
	kept map[string][]builderkinds.Given // repo + " " + claim
	down bool
}

func newMemClaimKinds() *memClaimKinds {
	return &memClaimKinds{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, kept: map[string][]builderkinds.Given{}}
}

func (m *memClaimKinds) SaveClaimKinds(_ context.Context, repo, lease string, kinds []builderkinds.Given) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return errors.New("the database is down")
	}
	m.kept[repo+" "+lease] = append([]builderkinds.Given{}, kinds...)
	return nil
}

func (m *memClaimKinds) ClaimKinds(_ context.Context, repo, lease string) ([]builderkinds.Given, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return nil, false, errors.New("the database is down")
	}
	k, ok := m.kept[repo+" "+lease]
	return k, ok, nil
}

// builderKindsTools is the connector's tools for octo, with write access
// to acme/app, on a server whose settings app's test changes, and the
// claim kinds kept in memory.
func builderKindsTools(t *testing.T) (*Server, *memClaimKinds, func(name string, args map[string]any) map[string]any) {
	t.Helper()
	_, app := connectorApp(t, "write")
	app.Settings = &settings.Store{Base: app.Router.Config}
	st := newMemClaimKinds()
	app.Launch.Store = st
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	tools := map[string]mcp.Tool{}
	for _, tool := range app.mcpTools(httptest.NewRequest("POST", "/mcp", nil)) {
		tools[tool.Name] = tool
	}
	call := func(name string, args map[string]any) map[string]any {
		t.Helper()
		b, _ := json.Marshal(args)
		out, err := tools[name].Call(octo, b)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		j, _ := json.Marshal(out)
		var m map[string]any
		if err := json.Unmarshal(j, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	return app, st, call
}

// setBuilderKinds sets acme/app's kinds: Database and Design on for
// builders (Database's text says dbText), Tests on for reviewers only.
func setBuilderKinds(t *testing.T, app *Server, dbText string) {
	t.Helper()
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.Kinds = []reviewkinds.Kind{
			{Name: "Database", Files: []string{"**/migrations/**"}, Text: "Locks.", Size: reviewkinds.SizeStrong, Builders: &reviewkinds.Builders{On: true, Text: dbText}},
			{Name: "Design", Files: []string{"**/templates/**"}, Text: "Words.", Size: reviewkinds.SizeStandard, Builders: &reviewkinds.Builders{On: true, Text: "Use the design's words."}},
			{Name: "Tests", Files: []string{"**/*_test.go"}, Text: "Refusals.", Size: reviewkinds.SizeStandard},
		}
	}); err != nil {
		t.Fatal(err)
	}
}

// kindsOf is an answer's kinds, as name: text.
func kindsOf(t *testing.T, out map[string]any) []string {
	t.Helper()
	list, _ := out["kinds"].([]any)
	var got []string
	for _, k := range list {
		m := k.(map[string]any)
		got = append(got, m["name"].(string)+": "+m["text"].(string))
	}
	return got
}

func claimArgs(agent, task string, paths ...string) map[string]any {
	ps := make([]any, len(paths))
	for i, p := range paths {
		ps[i] = p
	}
	return map[string]any{"repo": "acme/app", "agent": agent, "task": task, "paths": ps}
}

// A claim is given the kinds its files call, with what builders are told,
// and told to read them; the kinds are kept with the claim, so a kind
// changed later doesn't change the answer for work under way; files added
// bring their kind's text in add_files' answer, once. A fix's claim, which
// holds its pull request's files, gets every kind they call, in the list's
// order (#1248).
func TestConnectorClaimGetsBuilderKinds(t *testing.T) {
	t.Parallel()
	app, st, call := builderKindsTools(t)
	setBuilderKinds(t, app, "Add first, remove later.")

	got := call("claim_task", claimArgs("b1", "db-work", "store/migrations/0001.sql", "store/x_test.go"))
	if got["status"] != "assigned" || strings.Join(kindsOf(t, got), "|") != "Database: Add first, remove later." {
		t.Fatalf("claim_task's kinds: %v", got)
	}
	if in, _ := got["instructions"].(string); !strings.Contains(in, prompts.BuilderKinds([]string{"Database"})) {
		t.Fatalf("instructions don't say to read the kinds: %q", in)
	}
	lease := got["lease"].(map[string]any)["id"].(string)
	if k := st.kept["acme/app "+lease]; len(k) != 1 || k[0].Name != "Database" {
		t.Fatalf("not kept with the claim: %v", st.kept)
	}

	// The kind changes: the claim keeps what it was given.
	setBuilderKinds(t, app, "Something else now.")
	again := call("claim_task", claimArgs("b1", "db-work", "store/migrations/0001.sql", "store/x_test.go"))
	if again["lease"].(map[string]any)["id"] != lease || strings.Join(kindsOf(t, again), "|") != "Database: Add first, remove later." {
		t.Fatalf("a renewal's kinds changed: %v", again)
	}

	// Files added bring their kind, only the new one, once.
	added := call("add_files", map[string]any{"lease_id": lease, "paths": []any{"web/templates/page.html", "store/migrations/0002.sql"}})
	if strings.Join(kindsOf(t, added), "|") != "Design: Use the design's words." {
		t.Fatalf("add_files' kinds: %v", added)
	}
	if again := call("add_files", map[string]any{"lease_id": lease, "paths": []any{"web/templates/other.html"}}); again["kinds"] != nil {
		t.Fatalf("a kind the claim has is given again: %v", again)
	}
	if k := st.kept["acme/app "+lease]; len(k) != 2 || k[1].Name != "Design" {
		t.Fatalf("the added kind isn't kept: %v", k)
	}

	// A fix claims its pull request's files: every kind they call.
	fix := call("claim_task", claimArgs("fixer", "feat/42-page", "web/templates/fix.html", "store/migrations/0003.sql"))
	if strings.Join(kindsOf(t, fix), "|") != "Database: Something else now.|Design: Use the design's words." {
		t.Fatalf("a fix's kinds: %v", fix)
	}
}

// No kind on, or none matching: the answers are as before, with no kinds
// and nothing more in the instructions. Without a store to keep them, the
// kinds are still given; a store that can't be read gives them without
// writing over what it kept.
func TestConnectorClaimNoBuilderKinds(t *testing.T) {
	t.Parallel()
	app, st, call := builderKindsTools(t)
	plain := call("claim_task", claimArgs("b1", "db-work", "store/migrations/0001.sql"))
	if plain["status"] != "assigned" || plain["kinds"] != nil {
		t.Fatalf("no kinds on: %v", plain)
	}
	if in, _ := plain["instructions"].(string); strings.Contains(in, "builders are told") {
		t.Fatalf("no kinds on, yet the instructions say: %q", in)
	}
	lease := plain["lease"].(map[string]any)["id"].(string)
	if added := call("add_files", map[string]any{"lease_id": lease, "paths": []any{"web/templates/a.html"}}); added["kinds"] != nil {
		t.Fatalf("add_files with no kinds on: %v", added)
	}

	setBuilderKinds(t, app, "Add first.")
	none := call("claim_task", claimArgs("b2", "docs", "README.md"))
	if none["status"] != "assigned" || none["kinds"] != nil {
		t.Fatalf("no kind matches: %v", none)
	}
	if in, _ := none["instructions"].(string); strings.Contains(in, "builders are told") {
		t.Fatalf("no kind matches, yet the instructions say: %q", in)
	}

	st.mu.Lock()
	st.down = true
	st.mu.Unlock()
	down := call("claim_task", claimArgs("b3", "db-2", "db/migrations/1.sql"))
	if strings.Join(kindsOf(t, down), "|") != "Database: Add first." {
		t.Fatalf("with the store down: %v", down)
	}

	app.Launch.Store = &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	mem := call("claim_task", claimArgs("b4", "db-3", "db/migrations/2.sql"))
	if strings.Join(kindsOf(t, mem), "|") != "Database: Add first." {
		t.Fatalf("with no store: %v", mem)
	}
}

// Through the API too: /api/v1/claim and /api/v1/add-files give the kinds
// as the connector does.
func TestAPIClaimGetsBuilderKinds(t *testing.T) {
	t.Parallel()
	srv, app, done := countingAPIServer(t, "secret", nil)
	defer done()
	app.Settings = &settings.Store{Base: app.Router.Config}
	app.Launch.Store = newMemClaimKinds()
	setBuilderKinds(t, app, "Add first.")
	code, out := post(t, srv.URL+"/api/v1/claim", "secret", `{"repo":"acme/app","agent":"builder-1","task":"db","paths":["db/migrations/1.sql"]}`)
	if code != 200 || strings.Join(kindsOf(t, out), "|") != "Database: Add first." {
		t.Fatalf("claim: %d %v", code, out)
	}
	if in, _ := out["instructions"].(string); !strings.Contains(in, prompts.BuilderKinds([]string{"Database"})) {
		t.Fatalf("instructions: %q", in)
	}
	id := out["lease"].(map[string]any)["id"].(string)
	code, out = post(t, srv.URL+"/api/v1/add-files", "secret", `{"lease_id":"`+id+`","paths":["web/templates/a.html"]}`)
	if code != 200 || strings.Join(kindsOf(t, out), "|") != "Design: Use the design's words." {
		t.Fatalf("add files: %d %v", code, out)
	}
}

// next_task gives the kinds the handed-out task's Paths call, as
// claim_task does.
func TestConnectorNextTaskGetsBuilderKinds(t *testing.T) {
	t.Parallel()
	app, _, call := builderKindsTools(t)
	useAttachedIssues(t, app) // #902 is the first free, with Paths: docs/a.md
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.Kinds = []reviewkinds.Kind{{Name: "Docs", Files: []string{"docs/**"}, Text: "Plain words.", Size: reviewkinds.SizeStandard,
			Builders: &reviewkinds.Builders{On: true, Text: "Say what to do next."}}}
	}); err != nil {
		t.Fatal(err)
	}
	got := call("next_task", map[string]any{"repo": "acme/app", "agent": "b1"})
	if got["status"] != "assigned" || got["task"].(map[string]any)["ref"] != "#902" || strings.Join(kindsOf(t, got), "|") != "Docs: Say what to do next." {
		t.Fatalf("next_task's kinds: %v", got)
	}
	if in, _ := got["instructions"].(string); !strings.Contains(in, prompts.BuilderKinds([]string{"Docs"})) {
		t.Fatalf("instructions: %q", in)
	}
}
