package web

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// moveLevels is the page's fake store with store.DB.MoveRules: it checks
// each repository's fingerprint as the database does, then saves the
// level's change and the repositories' lists.
type moveLevels struct {
	*pageLevels
	st    *settings.Store
	mu    sync.Mutex
	moves []store.RulesMove
}

func (m *moveLevels) MoveRules(ctx context.Context, mv store.RulesMove) error {
	for _, r := range mv.Repos {
		st, _ := m.st.Get(r.Name)
		if store.RulesFingerprint(st.AgentRules, st.AgentReferences) != r.Fingerprint {
			return &store.RepoRulesChangedError{Repo: r.Name}
		}
	}
	if mv.Change.Setting != "" {
		if _, err := m.Save(ctx, mv.Level, mv.Who, []store.Change{mv.Change}); err != nil {
			return err
		}
	}
	for _, r := range mv.Repos {
		if _, _, err := m.st.Update(r.Name, func(st *settings.Settings) { st.AgentRules, st.AgentReferences = r.Rules, r.References }); err != nil {
			return err
		}
	}
	m.mu.Lock()
	m.moves = append(m.moves, mv)
	m.mu.Unlock()
	return nil
}

func (m *moveLevels) moved() []store.RulesMove {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]store.RulesMove(nil), m.moves...)
}

var (
	smallRule = agentrules.Block{Title: "Small PRs", Text: "Keep pull requests small."}
	styleRef  = agentrules.Reference{Source: "web", Address: "https://docs.example.com/style", Title: "Style guide"}
)

// repeatedSite is the organization's page over acme/app, acme/b, acme/c and
// acme/d, each with its own rules set by set, and a store that moves.
func repeatedSite(t *testing.T, set map[string]func(*settings.Settings)) (*levelPageSite, *moveLevels) {
	t.Helper()
	o := newLevelPageSite(t)
	o.app.Settings = &settings.Store{Base: config.Default()}
	all := []string{"acme/app", "acme/b", "acme/c", "acme/d"}
	o.app.listReposFn = func(context.Context, *http.Request) ([]string, error) { return all, nil }
	for repo, edit := range set {
		if _, _, err := o.app.Settings.Update(repo, edit); err != nil {
			t.Fatal(err)
		}
	}
	ml := &moveLevels{pageLevels: o.fl, st: o.app.Settings}
	o.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return ml })
	return o, ml
}

// rules sets blocks as a repository's own rules.
func rules(blocks ...agentrules.Block) func(*settings.Settings) {
	return func(st *settings.Settings) { st.AgentRules = blocks }
}

var repeatedItem = regexp.MustCompile(`name="item" value="([0-9a-f]+)"`)

// previewForm is what Move it's preview sends back, from the page.
func previewForm(t *testing.T, page string) url.Values {
	t.Helper()
	i := strings.Index(page, `id="repeated-preview"`)
	if i < 0 {
		t.Fatalf("no preview:\n%s", page)
	}
	form := url.Values{}
	for _, m := range regexp.MustCompile(`<input type="hidden" name="([a-z_]+)" value="([^"]*)">`).FindAllStringSubmatch(page[i:], -1) {
		form.Add(m[1], m[2])
	}
	return form
}

// A rule in 3 repositories is found (spacing and letter case ignored), one
// in 2 isn't; references are found the same way.
func TestRepeatedFound(t *testing.T) {
	t.Parallel()
	odd := agentrules.Block{Title: "small  prs", Text: "KEEP pull\nrequests small."}
	two := agentrules.Block{Title: "Only two", Text: "Set twice."}
	o, _ := repeatedSite(t, map[string]func(*settings.Settings){
		"acme/app": rules(smallRule, two),
		"acme/b":   rules(odd, two),
		"acme/c": func(st *settings.Settings) {
			st.AgentRules = []agentrules.Block{smallRule}
			st.AgentReferences = []agentrules.Reference{styleRef}
		},
		"acme/d": func(st *settings.Settings) { st.AgentReferences = []agentrules.Reference{styleRef} },
	})
	code, page := o.get("/w/acme/rules")
	if code != http.StatusOK {
		t.Fatalf("got %d\n%s", code, page)
	}
	wantIn(t, "repeated", page, "The same rule is set in 3 repositories of acme. Move it to the organization?", "“Small PRs”", "Move it")
	wantNotIn(t, "two", page, "“Only two”", "The same reference is set")
	// A third repository with the reference makes it repeated too.
	if _, _, err := o.app.Settings.Update("acme/b", func(st *settings.Settings) {
		st.AgentReferences = []agentrules.Reference{{Source: "web", Address: " https://docs.example.com/style ", Title: "Style"}}
	}); err != nil {
		t.Fatal(err)
	}
	_, page = o.get("/w/acme/rules")
	wantIn(t, "reference", page, "The same reference is set in 3 repositories of acme. Move it to the organization?", "“Style”")
}

// Unit: the key ignores spacing and letter case; a principle, or a
// reference a principle of that repository names, isn't counted.
func TestFindRepeated(t *testing.T) {
	t.Parallel()
	principle := agentrules.Block{Title: smallRule.Title, Text: smallRule.Text, Principle: agentrules.Principle{CheckedBy: "reviewer", References: []string{styleRef.Ref()}}}
	own := map[string]repoOwn{
		"a": {rules: []agentrules.Block{smallRule}, refs: []agentrules.Reference{styleRef}},
		"b": {rules: []agentrules.Block{{Title: " SMALL prs ", Text: "keep  pull requests SMALL."}}, refs: []agentrules.Reference{styleRef}},
		"c": {rules: []agentrules.Block{principle}, refs: []agentrules.Reference{styleRef}},
	}
	if got := findRepeated([]string{"a", "b", "c"}, own); len(got) != 0 {
		t.Fatalf("a principle and a reference it names counted: %+v", got)
	}
	own["d"] = repoOwn{rules: []agentrules.Block{smallRule, smallRule}}
	got := findRepeated([]string{"a", "b", "c", "d"}, own)
	if len(got) != 1 || got[0].kind != repeatedRule || strings.Join(got[0].repos, ",") != "a,b,d" {
		t.Fatalf("found %+v", got)
	}
	if ruleKey(agentrules.Block{Title: "T", Text: "x", Roles: []string{"builder"}}) == ruleKey(agentrules.Block{Title: "T", Text: "x"}) {
		t.Error("a block for other roles counted as the same rule")
	}
}

// Move it shows the preview (added here, removed from these repositories);
// its confirmation saves one move: the rule added at the organization and
// removed from each repository, the repositories' other rules kept.
func TestRepeatedMove(t *testing.T) {
	t.Parallel()
	keep := agentrules.Block{Title: "Tests", Text: "Add tests."}
	o, ml := repeatedSite(t, map[string]func(*settings.Settings){
		"acme/app": rules(smallRule, keep),
		"acme/b":   rules(smallRule),
		"acme/c":   rules(smallRule),
	})
	_, page := o.get("/w/acme/rules")
	m := repeatedItem.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no Move it:\n%s", page)
	}
	code, page := o.post("/w/acme/rules", url.Values{"setting": {"agent_rules"}, "repeated": {"1"}, "act": {"preview"}, "item": {m[1]}})
	if code != http.StatusOK {
		t.Fatalf("preview: %d\n%s", code, page)
	}
	wantIn(t, "preview", page, "Move the rule “Small PRs” to organization acme?", "Added here: the rule “Small PRs”.", "Removed from these repositories:", "acme/app", "acme/b", "acme/c", "Keep them")
	if len(ml.moved()) != 0 {
		t.Fatal("the preview moved something")
	}
	code, page = o.post("/w/acme/rules", previewForm(t, page))
	if code != http.StatusOK {
		t.Fatalf("move: %d\n%s", code, page)
	}
	wantIn(t, "moved", page, "Moved: the rule “Small PRs” is now set for organization acme and was removed from 3 repositories.")
	moves := ml.moved()
	if len(moves) != 1 || len(moves[0].Repos) != 3 || moves[0].Change.Setting != levels.AgentRules || moves[0].Level.Kind != levels.Org {
		t.Fatalf("moves: %+v", moves)
	}
	if got, _ := moves[0].Change.Value.([]agentrules.Block); len(got) != 1 || got[0].Title != "Small PRs" {
		t.Errorf("added at the organization: %+v", moves[0].Change.Value)
	}
	if st, _ := o.app.Settings.Get("acme/app"); len(st.AgentRules) != 1 || st.AgentRules[0].Title != "Tests" {
		t.Errorf("acme/app keeps: %+v", st.AgentRules)
	}
	if st, _ := o.app.Settings.Get("acme/b"); len(st.AgentRules) != 0 {
		t.Errorf("acme/b keeps: %+v", st.AgentRules)
	}
	_, page = o.get("/w/acme/rules")
	wantNotIn(t, "after", page, "The same rule is set")
}

// A repository whose rules changed between the preview and the save, or
// one that joined the rule meanwhile, refuses the move with a new preview;
// nothing is moved.
func TestRepeatedMoveRefusedWhenChanged(t *testing.T) {
	t.Parallel()
	o, ml := repeatedSite(t, map[string]func(*settings.Settings){
		"acme/app": rules(smallRule), "acme/b": rules(smallRule), "acme/c": rules(smallRule),
	})
	_, page := o.get("/w/acme/rules")
	item := repeatedItem.FindStringSubmatch(page)[1]
	preview := url.Values{"setting": {"agent_rules"}, "repeated": {"1"}, "act": {"preview"}, "item": {item}}
	_, page = o.post("/w/acme/rules", preview)
	form := previewForm(t, page)
	if _, _, err := o.app.Settings.Update("acme/b", rules(smallRule, agentrules.Block{Title: "New", Text: "Meanwhile."})); err != nil {
		t.Fatal(err)
	}
	code, page := o.post("/w/acme/rules", form)
	if code != http.StatusConflict {
		t.Fatalf("changed repository: %d\n%s", code, page)
	}
	wantIn(t, "changed", page, "The rules of acme/b changed since this preview, so nothing was moved.", `id="repeated-preview"`)
	// A fourth repository with the rule: the list changed.
	_, page = o.post("/w/acme/rules", preview)
	form = previewForm(t, page)
	if _, _, err := o.app.Settings.Update("acme/d", rules(smallRule)); err != nil {
		t.Fatal(err)
	}
	if code, page = o.post("/w/acme/rules", form); code != http.StatusConflict {
		t.Fatalf("joined meanwhile: %d\n%s", code, page)
	}
	wantIn(t, "joined", page, repeatedChangedText)
	// The level's rules changed meanwhile.
	_, page = o.post("/w/acme/rules", preview)
	form = previewForm(t, page)
	if code, page := o.post("/w/acme/rules", levelRulesForm("0", "new_title", "T", "new_text", "x")); code != http.StatusOK {
		t.Fatalf("saving a rule: %d\n%s", code, page)
	}
	if code, page = o.post("/w/acme/rules", form); code != http.StatusConflict {
		t.Fatalf("level changed: %d\n%s", code, page)
	}
	wantIn(t, "level", page, repeatedStaleText)
	if n := len(ml.moved()); n != 0 {
		t.Errorf("%d moves made; want none", n)
	}
}

// Only the level's admins (the code host role) may move; a writer sees the
// rule, counted among the repositories they can push to only, with who
// may move it, and their post is refused.
func TestRepeatedOnlyAdminsMove(t *testing.T) {
	t.Parallel()
	site := func(writes ...string) (*levelPageSite, *moveLevels) {
		o, ml := repeatedSite(t, map[string]func(*settings.Settings){
			"acme/app": rules(smallRule), "acme/b": rules(smallRule), "acme/c": rules(smallRule), "acme/d": rules(smallRule),
		})
		o.role(acmeMember, http.StatusOK)
		o.perm("write")
		for _, repo := range writes {
			o.gh("/repos/acme/"+repo+"/installation", `{"id":7,"account":{"login":"acme","id":50}}`)
			o.gh("/repos/acme/"+repo+"/collaborators/octo/permission", `{"permission":"write","user":{"login":"octo","id":1}}`)
		}
		return o, ml
	}
	// Write on acme/app only: the rule isn't repeated among those.
	o, _ := site()
	_, page := o.get("/w/acme/rules")
	wantNotIn(t, "one repository", page, "The same rule is set")
	o, ml := site("b", "c")
	_, page = o.get("/w/acme/rules")
	wantIn(t, "writer", page, "The same rule is set in 3 repositories of acme.", "Only an owner of acme on GitHub can move rules here.")
	if sec := page[strings.Index(page, `id="repeated"`):]; strings.Contains(sec[:strings.Index(sec, "</section>")], "acme/d") {
		t.Error("a repository the writer can't push to is listed")
	}
	wantNotIn(t, "writer", page, `name="act" value="preview"`)
	item := repeatedFind{key: ruleKey(smallRule)}.id()
	code, page := o.post("/w/acme/rules", url.Values{"setting": {"agent_rules"}, "repeated": {"1"}, "act": {"preview"}, "item": {item}})
	if code != http.StatusForbidden {
		t.Fatalf("a writer's Move it: %d\n%s", code, page)
	}
	wantIn(t, "refused", page, "Nothing was moved.")
	if len(ml.moved()) != 0 {
		t.Error("a writer moved a rule")
	}
}

// On a project's page the sentence names the project; under the
// organization's lock, which refuses new rules there, the rule shows
// without Move it, saying why.
func TestRepeatedProjectLockedAbove(t *testing.T) {
	t.Parallel()
	o, pl := newProjectPageSite(t)
	o.app.Settings = &settings.Store{Base: config.Default()}
	all := []string{"acme/app", "acme/b", "acme/c"}
	pl.setRepos(all...)
	o.app.listReposFn = func(context.Context, *http.Request) ([]string, error) { return all, nil }
	for _, repo := range all {
		if _, _, err := o.app.Settings.Update(repo, rules(smallRule)); err != nil {
			t.Fatal(err)
		}
	}
	_, page := o.get(projectPage + "/rules")
	wantIn(t, "project", page, "The same rule is set in 3 repositories of Mobile app. Move it to the project?", `name="act" value="preview"`)
	o.fl.put(apiOrg, levels.AgentRules, levels.Entry{Value: []agentrules.Block{{Title: "Org rule", Text: "From acme."}}, Lock: levels.Locked})
	_, page = o.get(projectPage + "/rules")
	wantIn(t, "locked", page, "The same rule is set in 3 repositories of Mobile app.", "🔒 acme locked rules for agents, so this can't be moved to the project.")
	wantNotIn(t, "locked", page, `name="act" value="preview"`)
}

// The Move it preview says a rule moved up reaches only callers with write
// on public repositories, naming those repositories: not when every
// repository is known to be private, and a repository whose visibility
// isn't kept counts as public. It reads the visibility already kept, so
// the page makes no code host call.
func TestRepeatedPreviewPublicNote(t *testing.T) {
	t.Parallel()
	const note = "people and agents with read access only won't see this rule once it moves"
	for _, tc := range []struct {
		name    string
		private map[string]bool // kept answers; a missing repository is unknown
		want    string          // the repositories named, "" for no line
	}{
		{"all private", map[string]bool{"acme/app": true, "acme/b": true, "acme/c": true}, ""},
		{"one public", map[string]bool{"acme/app": true, "acme/b": false, "acme/c": true}, "(acme/b)"},
		{"one unknown", map[string]bool{"acme/app": true, "acme/b": true}, "(acme/c)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o, _ := repeatedSite(t, map[string]func(*settings.Settings){
				"acme/app": rules(smallRule), "acme/b": rules(smallRule), "acme/c": rules(smallRule),
			})
			for repo, private := range tc.private {
				o.app.keepVisibility(repo, private)
			}
			_, page := o.get("/w/acme/rules")
			m := repeatedItem.FindStringSubmatch(page)
			if m == nil {
				t.Fatalf("no Move it:\n%s", page)
			}
			code, page := o.post("/w/acme/rules", url.Values{"setting": {"agent_rules"}, "repeated": {"1"}, "act": {"preview"}, "item": {m[1]}})
			if code != http.StatusOK {
				t.Fatalf("preview: %d\n%s", code, page)
			}
			if tc.want == "" {
				wantNotIn(t, "preview", page, "On public repositories", note)
				return
			}
			wantIn(t, "preview", page, "On public repositories "+tc.want, note, "those with write still get it")
		})
	}
}
