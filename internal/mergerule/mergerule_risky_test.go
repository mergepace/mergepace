package mergerule

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/match"
)

// The older preset names resolve to the same or stricter decisions than
// before 2026-10-31, for every sample pull request (#137).
func TestOlderNamesOnlyStricter(t *testing.T) {
	samples := map[string]Facts{
		"risky, tests failing": {Files: []string{"db/migrations/1.sql"}, Lines: 10, CI: NotPassing, Approvals: 2, Reviewers: []string{"rev"}},
		"risky, tests passing": {Files: []string{"db/migrations/1.sql"}, Lines: 10, CI: Passing, Approvals: 1},
		"newly risky":          {Files: []string{".gitlab-ci.yml"}, Lines: 10, CI: Passing, Approvals: 1, Reviewers: []string{"rev"}},
		"docs only":            {Files: []string{"docs/a.md"}, Lines: 10, CI: Passing},
		"docs, tests running":  {Files: []string{"docs/a.md"}, Lines: 10},
		"small":                {Files: []string{"web/app.ts"}, Lines: 40, CI: Passing, Reviewers: []string{"rev"}},
		"large":                {Files: []string{"web/app.ts"}, Lines: 900, CI: Passing, Approvals: 1},
		"alert open":           {Files: []string{"web/app.ts"}, Lines: 40, CI: Passing, Alerts: 1, Approvals: 1},
		"alert, tests failing": {Files: []string{"web/app.ts"}, Lines: 40, CI: NotPassing, Alerts: 1, Approvals: 1},
		"partial list":         {Files: []string{"web/app.ts"}, Partial: true, Lines: 40, CI: Passing, Approvals: 1},
	}
	for _, name := range olderNames {
		before, _ := olderSet(name, oldSensitive)
		now := mustPreset(name)
		if now.Preset != name || !isTestsLine(now.Rules[0]) {
			t.Fatalf("%s: preset %q, line 1 %+v", name, now.Preset, now.Rules[0])
		}
		for what, f := range samples {
			b, n := before.Decide(f), now.Decide(f)
			if strictness(n.Outcome) < strictness(b.Outcome) || (n.Allowed && !b.Allowed) {
				t.Errorf("%s, %s: looser now: %s (allowed %v), was %s (allowed %v)", name, what, n.Outcome.Describe(), n.Allowed, b.Outcome.Describe(), b.Allowed)
			}
		}
		// Failing tests block every pull request now.
		if d := now.Decide(samples["risky, tests failing"]); d.Allowed || d.Outcome.Kind != Never {
			t.Errorf("%s: risky with failing tests: %+v", name, d)
		}
	}
	// agents_green is exactly the tests_pass lines without "Outside its
	// task's Paths" (#1026); people_only is the tests line, then 1 person.
	tp := mustPreset("tests_pass").WithRiskyFiles(nil)
	tp.Rules = slices.DeleteFunc(slices.Clone(tp.Rules), func(r Rule) bool { return r.When.OutsidePaths })
	if !sameLines(mustPreset("agents_green"), tp) {
		t.Error("agents_green isn't the tests_pass lines")
	}
	if p := mustPreset("people_only"); len(p.Rules) != 1 || p.Default != (Outcome{Kind: People, People: 1}) {
		t.Errorf("people_only: %+v", p)
	}
}

// The new ready-made sets are the answers of the design's table, and read
// back as those answers.
func TestReadyMadeSets(t *testing.T) {
	person, reviewer := Outcome{Kind: People, People: 1}, Outcome{Kind: ReviewerAgent}
	for name, want := range map[string]Answers{
		"people_approve": {MergeNothing, person, person, []string{RiskyMarker}},
		"small_changes":  {MergeSmall, reviewer, person, []string{RiskyMarker}},
		"tests_pass":     {MergeEverything, Outcome{}, person, []string{RiskyMarker}},
		"only_docs":      {MergeOnlyDocs, reviewer, person, []string{RiskyMarker}},
	} {
		p := mustPreset(name)
		a, same, ok := ReadBack(p)
		if !ok || len(same) != 0 || !reflect.DeepEqual(a, want) {
			t.Errorf("%s: read back %+v %v %v", name, a, same, ok)
		}
		// tests_pass is also agents_green with the tests line first; it reads
		// back as answers, so the page never names it as an older set.
		if _, older := OlderSet(p); older && name != "tests_pass" {
			t.Errorf("%s reads as an older set", name)
		}
	}
	// people_only has no risky-files line, so it doesn't fit the questions:
	// the page names it as the older "Only people approve" rules.
	if _, _, ok := ReadBack(mustPreset("people_only")); ok {
		t.Error("people_only read back as answers")
	}
}

// OlderSet recognises the sets from before 2026-10-31 as saved then and as
// their names resolve today, with the frozen or the current risky-files
// list, ignoring names, order of patterns and case.
func TestOlderSet(t *testing.T) {
	if len(oldSensitive) != 21 || len(Sensitive) != 123 {
		t.Fatalf("lists: %d frozen, %d current", len(oldSensitive), len(Sensitive))
	}
	for _, name := range olderNames {
		for listName, list := range map[string][]string{"frozen": oldSensitive, "current": Sensitive} {
			old, _ := olderSet(name, list)
			for form, p := range map[string]Policy{"as saved": old, "tests first": testsFirst(old)} {
				if got, ok := OlderSet(p); !ok || got != name {
					t.Errorf("%s, %s list, %s: got %q %v", name, listName, form, got, ok)
				}
			}
		}
		if got, ok := OlderSet(mustPreset(name)); !ok || got != name {
			t.Errorf("%s by name today: got %q %v", name, got, ok)
		}
		if OlderTitles[name] == "" {
			t.Errorf("%s: no title", name)
		}
	}
	// Names, pattern order and case don't matter.
	p := mustPreset("low_risk")
	p.Rules = slices.Clone(p.Rules)
	p.Rules[1].Name = "Whatever"
	p.Rules[1].When.Touches = slices.Clone(oldSensitive)
	slices.Reverse(p.Rules[1].When.Touches)
	p.Rules[1].When.Touches[0] = strings.ToUpper(p.Rules[1].When.Touches[0])
	if got, ok := OlderSet(p); !ok || got != "low_risk" {
		t.Errorf("renamed, reordered: %q %v", got, ok)
	}
	// Anything else changed: not an older set.
	for what, change := range map[string]func(*Policy){
		"other outcome": func(p *Policy) { p.Rules[1].Then = Outcome{Kind: People, People: 3} },
		"other list":    func(p *Policy) { p.Rules[1].When.Touches = []string{"secret/**"} },
		"mixed list":    func(p *Policy) { p.Rules[1].When.Touches = append(slices.Clone(oldSensitive), ".travis.yml") },
		"line added": func(p *Policy) {
			p.Rules = append(p.Rules, Rule{When: Cond{Labels: []string{"hold"}}, Then: Outcome{Kind: Never}})
		},
		"other default":      func(p *Policy) { p.Default = Outcome{Kind: ReviewerAgent} },
		"tests line moved 2": func(p *Policy) { p.Rules[0], p.Rules[1] = p.Rules[1], p.Rules[0] },
	} {
		q := mustPreset("low_risk")
		q.Rules = slices.Clone(q.Rules)
		change(&q)
		if got, ok := OlderSet(q); ok {
			t.Errorf("%s: read as %q", what, got)
		}
	}
	if _, ok := OlderSet(Default()); ok {
		t.Error("the default reads as an older set")
	}
	// The frozen copies don't follow the current list.
	if old, _ := olderSet("low_risk", oldSensitive); len(old.Rules[0].When.Touches) != 21 {
		t.Error("frozen list changed")
	}
}

// The risky-files list covers the files that change what code gets pulled in
// or how it runs, for every common language (#1356), ignoring case.
func TestSensitiveCoversCommonEcosystems(t *testing.T) {
	risky := []string{
		// Dependency files and lockfiles.
		"go.mod", "svc/go.sum", "package.json", "web/package-lock.json", "yarn.lock", "pnpm-lock.yaml",
		"bun.lockb", "bun.lock", "Cargo.toml", "crates/x/Cargo.lock", "pyproject.toml", "requirements.txt",
		"requirements-dev.txt", "poetry.lock", "uv.lock", "Pipfile", "Pipfile.lock", "Gemfile", "Gemfile.lock",
		"pom.xml", "app/build.gradle", "build.gradle.kts", "settings.gradle.kts", "gradle/wrapper/gradle-wrapper.properties",
		"src/App/App.csproj", "packages.lock.json", "composer.json", "composer.lock", "mix.exs", "mix.lock",
		// Containers and deploy.
		"Dockerfile", "build/Dockerfile.prod", "docker-compose.yml", "docker-compose.dev.yml", "compose.yml",
		"deploy/helm/values.yaml", "charts/app/Chart.yaml", "k8s/deploy.yaml", "ops/kubernetes/svc.yaml",
		// Environment files.
		".env", "web/.env.local", ".env.example",
		// Case is ignored.
		"DOCKERFILE", "Package.JSON",
	}
	for _, f := range risky {
		if !anyFold(Sensitive, f) {
			t.Errorf("%s: not in the risky-files list", f)
		}
	}
	for _, f := range []string{"internal/web/api.go", "docs/setup.md", "src/main.rs", "app/models.py", "README.md"} {
		if anyFold(Sensitive, f) {
			t.Errorf("%s: risky, want ordinary", f)
		}
	}
	// Only added to: the frozen list is still all there.
	for _, pat := range oldSensitive {
		if !slices.Contains(Sensitive, pat) {
			t.Errorf("%s dropped from the risky-files list", pat)
		}
	}
	p := Default()
	if !p.Risky(Facts{Files: []string{"go.mod"}}) || !p.Risky(Facts{Files: []string{"Dockerfile"}}) {
		t.Error("the default rules don't treat dependency or container files as risky")
	}
}

// The risky-files list covers submodules, where packages come from, files
// that run code on a machine or in a build, and the other agents'
// instruction files (#1635, #1659), ignoring case.
func TestSensitiveCoversOutsideCode(t *testing.T) {
	t.Parallel()
	risky := []string{
		// Submodules and package sources.
		".gitmodules", "lib/.gitmodules", ".npmrc", "web/.npmrc", ".yarnrc.yml", ".yarnrc",
		".cargo/config.toml", "crates/x/.cargo/config", "nuget.config", "NuGet.Config", "pip.conf",
		// More dependency files and lockfiles.
		"go.work", "go.work.sum", "flake.nix", "flake.lock", "Package.swift", "Package.resolved",
		"Podfile", "ios/Podfile.lock", "pubspec.yaml", "app/pubspec.lock", "deno.json", "deno.jsonc", "deno.lock",
		// Files that run code.
		".devcontainer/devcontainer.json", ".devcontainer/Dockerfile", ".devcontainer.json", ".vscode/tasks.json",
		".pre-commit-config.yaml", ".husky/pre-commit", "Makefile", "tools/Makefile", "docs/conf.py",
		// Other agents' instructions.
		".clinerules/rules.md", ".clinerules", ".windsurf/rules/x.md", "AGENT.md", "pkg/AGENT.md",
		".kiro/steering/x.md", ".gemini/settings.json", "CONVENTIONS.md",
	}
	for _, f := range risky {
		if !anyFold(Sensitive, f) {
			t.Errorf("%s: not in the risky-files list", f)
		}
	}
	for _, f := range []string{"docs/setup.md", "docs/guide/conf.md", ".vscode/settings.json", "src/make.go", "deno/x.ts", "flake.go"} {
		if anyFold(Sensitive, f) {
			t.Errorf("%s: risky, want ordinary", f)
		}
	}
	if len(Sensitive) > MaxPatterns {
		t.Errorf("the risky-files list has %d patterns, over the limit of %d", len(Sensitive), MaxPatterns)
	}
	for _, name := range PresetNames {
		if err := mustPreset(name).Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Code under docs/ (what docs builds run, scripts and pages a site serves,
// hidden files) lands on the Risky files line under the default rules, not
// Docs; documents and pictures stay docs (#1653).
func TestDocsCodeIsRisky(t *testing.T) {
	t.Parallel()
	p := Default()
	for _, file := range []string{"docs/conf.py", "docs/.vitepress/config.ts", "docs/assets/app.js", "docs/index.html",
		"docs/_config.yml", "docs/x.mdx", "site/docs/hooks/build.sh", "docs/a/b.wasm", "docs/.nojekyll", "Docs/Theme.VUE"} {
		f := Facts{Number: 1, Head: "abc", Files: []string{file}, Lines: 5, CI: Passing, CIState: "passing", ByAgent: true}
		if d := p.Decide(f); d.Name != LineRisky || d.Allowed {
			t.Errorf("%s: decided by %q (allowed %v), want %q, not allowed", file, d.Name, d.Allowed, LineRisky)
		}
	}
	for _, file := range []string{"docs/guide.md", "docs/img/a.png", "README.md", "docs/img/logo.svg"} {
		f := Facts{Number: 1, Head: "abc", Files: []string{file}, Lines: 5, CI: Passing, CIState: "passing", ByAgent: true}
		if d := p.Decide(f); d.Name != LineDocs || !d.Allowed {
			t.Errorf("%s: decided by %q (allowed %v), want %q, allowed", file, d.Name, d.Allowed, LineDocs)
		}
	}
	for _, pat := range match.DocsCode {
		if !slices.Contains(Sensitive, "**/docs/"+pat) {
			t.Errorf("**/docs/%s: not in the risky-files list", pat)
		}
	}
}

// Under a saved risky-files list of the repository's own, code under a docs
// folder is risky whether or not the repository has that docs folder yet:
// the found entries list each docs-code pattern once, at any depth (#1858).
// MkDocs settings are risky under both lists; pictures stay docs. Under the
// default list, found adds no docs-code entry.
func TestDocsCodeFoundUnderSavedList(t *testing.T) {
	t.Parallel()
	found := func(tree ...string) []string {
		var out []string
		for _, e := range match.Find(match.Input{Tree: tree}).Risky {
			out = append(out, e.Pattern)
		}
		return out
	}
	reviewer, person := Outcome{Kind: ReviewerAgent}, Outcome{Kind: People, People: 1}
	saved := Answers{AgentsMerge: MergeOnlyDocs, Rest: reviewer, Risky: person, RiskyFiles: []string{"**/migrations/**"}}.Lines()
	lists := map[string]Policy{
		"saved, no docs folder":       saved.WithFound(found("README.md", "src/app.go")),
		"saved, three docs folders":   saved.WithFound(found("docs/a.md", "site/docs/b.md", "a/b/docs/c.md")),
		"default, no docs folder":     Default().WithFound(found("README.md")),
		"default, three docs folders": Default().WithFound(found("docs/a.md", "site/docs/b.md", "a/b/docs/c.md")),
	}
	decide := func(p Policy, file string) Decision {
		return p.Decide(Facts{Number: 1, Head: "abc", Files: []string{file}, Lines: 5, CI: Passing, CIState: "passing", ByAgent: true})
	}
	for name, p := range lists {
		for _, file := range []string{"docs/conf.py", "tools/docs/hooks.js", "docs/mkdocs.yml", "site/docs/mkdocs.yml",
			"Docs/Theme.VUE", "docs/.vitepress/config.ts", "a/b/docs/c/x.html"} {
			if d := decide(p, file); d.Name != LineRisky || d.Allowed {
				t.Errorf("%s: %s decided by %q (allowed %v), want %q, not allowed", name, file, d.Name, d.Allowed, LineRisky)
			}
			if !p.Risky(Facts{Files: []string{file}}) {
				t.Errorf("%s: %s isn't in the risky-files list in force", name, file)
			}
		}
		for _, file := range []string{"docs/guide.md", "docs/img/a.png", "docs/img/logo.svg"} {
			if d := decide(p, file); d.Name != LineDocs || !d.Allowed {
				t.Errorf("%s: %s decided by %q (allowed %v), want %q, allowed", name, file, d.Name, d.Allowed, LineDocs)
			}
		}
	}
	// Under the default list the docs-code entries are already there.
	for _, name := range []string{"default, no docs folder", "default, three docs folders"} {
		p := lists[name]
		if len(p.Found) != 0 || !slices.Equal(p.Rules[1].When.Touches, Default().Rules[1].When.Touches) {
			t.Errorf("%s: found added %v, line %d patterns", name, p.Found, len(p.Rules[1].When.Touches))
		}
	}
	// Under a saved list each is added once, whatever the docs folders.
	for _, name := range []string{"saved, no docs folder", "saved, three docs folders"} {
		touches := lists[name].Rules[1].When.Touches
		if want := 1 + len(match.DocsCode); len(touches) != want {
			t.Errorf("%s: Risky files line has %d patterns, want %d: %v", name, len(touches), want, touches)
		}
	}
	if !slices.Contains(Sensitive, "**/docs/**/mkdocs.yml") {
		t.Error("**/docs/**/mkdocs.yml isn't in the default risky-files list")
	}
}

// A changed submodule pointer counts as touching .gitmodules, so the
// ready-made sets treat it as risky whatever its path, and it is never
// "only docs" (#1635).
func TestSubmoduleIsRisky(t *testing.T) {
	t.Parallel()
	f := Facts{Number: 1, Head: "abc", Files: []string{"docs/theme"}, Submodules: []string{"docs/theme"},
		Lines: 2, CI: Passing, CIState: "passing", ByAgent: true}
	plain := f
	plain.Submodules = nil
	for _, name := range PresetNames {
		p := mustPreset(name)
		if !p.Risky(f) {
			t.Errorf("%s: a submodule change isn't risky", name)
		}
		if d := p.Decide(f); d.Name != LineRisky || d.Allowed {
			t.Errorf("%s: submodule change decided by %q (allowed %v), want %q, not allowed", name, d.Name, d.Allowed, LineRisky)
		}
		if p.Risky(plain) {
			t.Errorf("%s: the same path as a plain file is risky", name)
		}
	}
	// "Only touches" doesn't hold, even under a list the path matches.
	if ok, why := (Cond{OnlyIn: []string{"docs/**"}}).Match(f); ok || why != "the submodule docs/theme changed" {
		t.Errorf("only in docs: %v %q", ok, why)
	}
	if ok, _ := (Cond{OnlyIn: []string{"docs/**"}}).Match(plain); !ok {
		t.Error("only in docs: a plain file under docs/ doesn't match")
	}
	// A "touches" list without .gitmodules matches by path only.
	if ok, _ := (Cond{Touches: []string{"src/**"}}).Match(f); ok {
		t.Error("touches src/**: a submodule under docs/ matched")
	}
	if ok, _ := (Cond{Touches: []string{".GitModules"}}).Match(f); !ok {
		t.Error("touches .GitModules: a submodule change didn't match")
	}
	if len(f.Files) != 1 {
		t.Errorf("Files changed: %v", f.Files)
	}
}

// UnreadablePattern is the check Validate refuses with: true exactly for
// the patterns it can't read (#1769).
func TestUnreadablePatternExported(t *testing.T) {
	t.Parallel()
	for _, g := range []string{"secrets/[x", "a/[", `a\`, "[a-", `docs/x\`} {
		if !UnreadablePattern(g) {
			t.Errorf("UnreadablePattern(%q) = false, want true", g)
		}
		p := Policy{Rules: []Rule{{When: Cond{Touches: []string{g}}, Then: Outcome{Kind: People, People: 1}}}, Default: Outcome{Kind: AgentMerges}}
		var ue *UnreadablePatternError
		if !errors.As(p.Validate(), &ue) {
			t.Errorf("%q: Validate doesn't refuse it", g)
		}
	}
	for _, g := range []string{"migrations/**", "*.sql", "[a-z]*.go", "docs/**", RiskyMarker} {
		if UnreadablePattern(g) {
			t.Errorf("UnreadablePattern(%q) = true, want false", g)
		}
	}
}

// A file pattern Mergepace can't read is refused when rules are saved, and
// a saved rule holding one lets nothing merge (#1672).
func TestUnreadablePattern(t *testing.T) {
	t.Parallel()
	for _, g := range []string{"secrets/[x", "a/[", `a\`, "[a-"} {
		for _, c := range []Cond{{Touches: []string{"docs/**", g}}, {OnlyIn: []string{g}}} {
			p := Policy{Rules: []Rule{
				{When: Cond{Labels: []string{"x"}}, Then: Outcome{Kind: People, People: 1}},
				{When: c, Then: Outcome{Kind: People, People: 2}},
			}, Default: Outcome{Kind: AgentMerges}}
			err := p.Validate()
			var ue *UnreadablePatternError
			if !errors.As(err, &ue) || ue.Rule != 2 || ue.Pattern != g {
				t.Fatalf("%q: Validate = %v", g, err)
			}
			want := fmt.Sprintf("Rule 2: this file pattern can't be read: %q. Check its [ ] brackets and \\ characters, or remove it.", g)
			if err.Error() != want {
				t.Errorf("%q: message %q, want %q", g, err, want)
			}
			if err := p.ValidateSaved(); err != nil {
				t.Errorf("%q: ValidateSaved = %v", g, err)
			}
			// Saved anyway (before the check): every pull request reaching
			// the rule is refused, never passed on to looser lines.
			d := p.Decide(Facts{Files: []string{"web/app.ts"}, CI: Passing, Approvals: 5})
			if d.Allowed || d.Rule != 2 || d.Outcome.Kind != Never || !strings.Contains(d.Why, g) || !strings.Contains(d.Needs, g) {
				t.Errorf("%q: Decide = %+v", g, d)
			}
			// A rule above it still decides what it matches.
			if d := p.Decide(Facts{Files: []string{"a"}, Labels: []string{"x"}, Approvals: 1}); !d.Allowed || d.Rule != 1 {
				t.Errorf("%q: rule above: %+v", g, d)
			}
		}
		risky := Policy{Rules: []Rule{{When: Cond{Touches: []string{g}}, Then: Outcome{Kind: Never}}}, Default: Outcome{Kind: AgentMerges}}
		if !risky.Risky(Facts{Files: []string{"README.md"}}) {
			t.Errorf("%q: not risky", g)
		}
	}
	for _, g := range []string{"migrations/**", "*.sql", "[a-z]*.go"} {
		p := Policy{Rules: []Rule{{When: Cond{Touches: []string{g}, OnlyIn: []string{g}}, Then: Outcome{Kind: Never}}}, Default: Outcome{Kind: AgentMerges}}
		if err := p.Validate(); err != nil {
			t.Errorf("%q: %v", g, err)
		}
	}
}

// #1859: a "people approve" outcome without a number (only Validate
// refuses one) still needs 1 person: Decide fails closed.
func TestDecidePeopleWithoutNumber(t *testing.T) {
	t.Parallel()
	for _, n := range []int{0, -1} {
		p := Policy{Default: Outcome{Kind: People, People: n}}
		if p.Validate() == nil {
			t.Errorf("%d people: Validate allowed it", n)
		}
		d := p.Decide(Facts{Files: []string{"a.go"}, CI: Passing})
		if d.Allowed || d.Outcome.People != 1 || !strings.Contains(d.Needs, "1 person must approve") || !strings.Contains(d.Why, "1 person approves") {
			t.Errorf("%d people, no approvals: %+v", n, d)
		}
		if d := p.Decide(Facts{Files: []string{"a.go"}, CI: Passing, Approvals: 1}); !d.Allowed {
			t.Errorf("%d people, 1 approval: %+v", n, d)
		}
	}
}

// #1931: on a draft, Decide still raises a "people approve" outcome
// without a number to 1 person, so whoever reads the outcome sees 1.
func TestDecidePeopleWithoutNumberDraft(t *testing.T) {
	t.Parallel()
	p := Policy{Default: Outcome{Kind: People, People: 0}}
	d := p.Decide(Facts{Files: []string{"a.go"}, CI: Passing, Draft: true})
	if d.Allowed || d.Outcome.People != 1 || strings.Contains(d.Why, "0 people") {
		t.Errorf("draft, 0 people: %+v", d)
	}
}

// #1931: Expect says a "people approve" outcome without a number waits for
// one person ("Waits for you to approve").
func TestExpectPeopleWithoutNumber(t *testing.T) {
	t.Parallel()
	p := Policy{Default: Outcome{Kind: People, People: 0}}
	e := p.Expect(Facts{Files: []string{"a.go"}, CI: Passing})
	if !e.Waits || e.Text != "Waits for you to approve" {
		t.Errorf("0 people: %+v", e)
	}
	risky := Policy{Rules: []Rule{{Name: "Risky files", When: Cond{Touches: []string{"auth/**"}}, Then: Outcome{Kind: People, People: 0}}}, Default: Outcome{Kind: AgentMerges}}
	if e := risky.Expect(Facts{Files: []string{"auth/a.go"}, CI: Passing}); e.Text != "Risky files: waits for you" {
		t.Errorf("0-people risky line: %+v", e)
	}
}

// A pull request changing only an agent's personal rules (CLAUDE.local.md)
// or its MCP servers (.mcp.json), in any folder and any case, is risky
// under every set and never merged by an agent alone (#2676).
func TestAgentLocalRulesAndToolsAreRisky(t *testing.T) {
	t.Parallel()
	for _, name := range append(slices.Clone(PresetNames), olderNames...) {
		p := mustPreset(name)
		for _, file := range []string{"CLAUDE.local.md", "web/CLAUDE.local.md", "claude.LOCAL.md", ".mcp.json", "tools/.mcp.json", ".MCP.json"} {
			f := Facts{Number: 1, Head: "abc", Files: []string{file}, Lines: 1, CI: Passing, CIState: "passing", ByAgent: true}
			if !p.Risky(f) {
				t.Errorf("%s: %s isn't risky", name, file)
			}
			if d := p.Decide(f); d.Allowed {
				t.Errorf("%s: %s may merge by an agent alone (%q)", name, file, d.Name)
			}
		}
	}
	for _, file := range []string{"CLAUDE.local.md.bak", "docs/mcp.json", "local.md"} {
		if anyFold(Sensitive, file) {
			t.Errorf("%s: risky, want ordinary", file)
		}
	}
}

// @risky (#204): a "touches" line with the marker matches the risky-files
// list given with the facts, and the presets' list (Sensitive) when none is
// given, never nothing.
func TestRiskyMarkerMatches(t *testing.T) {
	t.Parallel()
	p := Default()
	if !slices.Equal(p.Rules[1].When.Touches, []string{RiskyMarker}) {
		t.Fatalf("the default Risky files line touches %q, want the marker", p.Rules[1].When.Touches)
	}
	decide := func(file string, list []string) Decision {
		return p.Decide(Facts{Number: 1, Head: "abc", Files: []string{file}, Lines: 5, CI: Passing, ByAgent: true, RiskyFiles: list})
	}
	// No list given: the presets' list.
	for _, file := range []string{"db/migrations/1.sql", "go.mod", ".github/workflows/ci.yml", "docs/conf.py"} {
		if d := decide(file, nil); d.Name != LineRisky || d.Allowed {
			t.Errorf("%s, no list: decided by %q (allowed %v), want %q", file, d.Name, d.Allowed, LineRisky)
		}
	}
	if d := decide("ledger/books.md", nil); d.Name != LineDocs || !d.Allowed {
		t.Errorf("ledger/books.md, no list: decided by %q, want %q", d.Name, LineDocs)
	}
	// A list given: that list, not the presets'.
	list := []string{"ledger/**"}
	if d := decide("ledger/books.md", list); d.Name != LineRisky || d.Allowed {
		t.Errorf("ledger/books.md with %v: decided by %q (allowed %v), want %q", list, d.Name, d.Allowed, LineRisky)
	}
	if ok, _ := p.Rules[1].When.Match(Facts{Files: []string{"go.mod"}, RiskyFiles: list}); ok {
		t.Error("go.mod matches a marker line whose list in force is ledger/** only")
	}
	if ok, _ := p.Rules[1].When.Match(Facts{Files: []string{"LEDGER/a.go"}, RiskyFiles: list}); !ok {
		t.Error("the marker doesn't match the list in force (ignoring case)")
	}
	// Risky (tiers, strong reviews) counts the list given too.
	if f := (Facts{Files: []string{"ledger/a.go"}}); p.Risky(f) {
		t.Error("ledger/a.go risky with no list given")
	}
	if !p.Risky(Facts{Files: []string{"ledger/a.go"}, RiskyFiles: list}) {
		t.Error("ledger/a.go not risky with the list given")
	}
	// RiskyPaths lists patterns, never the marker.
	if slices.Contains(p.RiskyPaths(), RiskyMarker) || len(p.RiskyPaths()) != len(Sensitive) {
		t.Errorf("RiskyPaths has %d entries (marker: %v)", len(p.RiskyPaths()), slices.Contains(p.RiskyPaths(), RiskyMarker))
	}
	// The marker with patterns of its own: both.
	both := Cond{Touches: []string{RiskyMarker, "web/**"}}
	for _, file := range []string{"web/a.ts", "go.mod"} {
		if ok, _ := both.Match(Facts{Files: []string{file}}); !ok {
			t.Errorf("%s doesn't match %v", file, both.Touches)
		}
	}
}

// A line written by hand with its own patterns is used as written:
// WithRiskyFiles and Decide don't touch it, whatever list is given.
func TestHandWrittenLineKeepsItsPatterns(t *testing.T) {
	t.Parallel()
	p := Policy{Rules: []Rule{{Name: "Web", When: Cond{Touches: []string{"web/**"}}, Then: Outcome{Kind: AgentMerges}}}, Default: Outcome{Kind: People, People: 1}}
	got := p.WithRiskyFiles([]string{"ledger/**"})
	if !reflect.DeepEqual(got, p) {
		t.Errorf("changed: %+v", got)
	}
	f := Facts{Files: []string{"ledger/a.go"}, CI: Passing, RiskyFiles: []string{"ledger/**"}}
	if d := p.Decide(f); d.Rule != 0 {
		t.Errorf("ledger/a.go decided by rule %d, want Everything else", d.Rule)
	}
	if d := p.Decide(Facts{Files: []string{"web/a.ts"}, CI: Passing, RiskyFiles: []string{"ledger/**"}}); d.Rule != 1 || !d.Allowed {
		t.Errorf("web/a.ts: %+v", d)
	}
	// The marker is replaced, the policy given isn't changed.
	m := Default()
	if x := m.WithRiskyFiles([]string{"a/**", "A/**"}); !slices.Equal(x.Rules[1].When.Touches, []string{"a/**"}) || !slices.Equal(m.Rules[1].When.Touches, []string{RiskyMarker}) {
		t.Errorf("expanded %v, original %v", x.Rules[1].When.Touches, m.Rules[1].When.Touches)
	}
	if x := m.WithRiskyFiles(nil); !slices.Equal(x.Rules[1].When.Touches, Sensitive) {
		t.Errorf("no list: %d patterns", len(x.Rules[1].When.Touches))
	}
}

// Validate takes @risky in "touches" only, and no other pattern starting
// with "@"; ValidateSaved keeps rules saved with one.
func TestValidateRiskyMarker(t *testing.T) {
	t.Parallel()
	line := func(c Cond) Policy {
		return Policy{Rules: []Rule{{Name: "x", When: c, Then: Outcome{Kind: People, People: 1}}}, Default: Outcome{Kind: ReviewerAgent}}
	}
	for _, c := range []Cond{{Touches: []string{RiskyMarker}}, {Touches: []string{RiskyMarker, "web/**"}}} {
		if err := line(c).Validate(); err != nil {
			t.Errorf("%v refused: %v", c.Touches, err)
		}
	}
	for _, n := range PresetNames {
		if err := mustPreset(n).Validate(); err != nil {
			t.Errorf("preset %s: %v", n, err)
		}
	}
	for name, c := range map[string]struct {
		cond Cond
		want string
	}{
		"marker in only touches": {Cond{OnlyIn: []string{RiskyMarker}}, `Rule 1: @risky (the risky files list) can only be used in "touches", not in "only touches".`},
		"another marker":         {Cond{Touches: []string{"@secret"}}, `Rule 1: "@secret" isn't a file pattern Mergepace knows`},
		"marker in another case": {Cond{Touches: []string{"@Risky"}}, `Rule 1: "@Risky" isn't a file pattern Mergepace knows`},
		"@ in only touches":      {Cond{OnlyIn: []string{"@types/**"}}, `Rule 1: "@types/**" isn't a file pattern Mergepace knows`},
	} {
		err := line(c.cond).Validate()
		if err == nil || !strings.HasPrefix(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q…", name, err, c.want)
		}
		if err := line(c.cond).ValidateSaved(); err != nil {
			t.Errorf("%s: saved rules refused: %v", name, err)
		}
	}
}

// Trusted reviewer accounts come from their own setting when it is set
// (an empty list trusts none); without it the saved accounts keep working.
func TestWithReviewers(t *testing.T) {
	t.Parallel()
	p := Default()
	p.Reviewers = []string{"coderabbitai[bot]"}
	if got := p.WithReviewers(nil, false); !slices.Equal(got.Reviewers, []string{"coderabbitai[bot]"}) {
		t.Errorf("not set: %v", got.Reviewers)
	}
	if got := p.WithReviewers([]string{"rev[bot]"}, true); !slices.Equal(got.Reviewers, []string{"rev[bot]"}) {
		t.Errorf("set: %v", got.Reviewers)
	}
	if got := p.WithReviewers([]string{}, true); len(got.Reviewers) != 0 {
		t.Errorf("set to none: %v", got.Reviewers)
	}
	if !slices.Equal(p.Reviewers, []string{"coderabbitai[bot]"}) {
		t.Error("the policy given changed")
	}
}

// Rules saved before the marker, with the presets' patterns, still count as
// that preset and as the older sets.
func TestSavedPatternsStillThePreset(t *testing.T) {
	t.Parallel()
	saved := Default().WithRiskyFiles(nil)
	if saved.Normalize().Preset != "only_docs" {
		t.Error("only_docs saved with its patterns lost its name")
	}
	old, _ := olderSet("agents_green", Sensitive)
	if name, ok := OlderSet(testsFirst(old)); !ok || name != "agents_green" {
		t.Errorf("older set: %q %v", name, ok)
	}
	withMarker := testsFirst(old)
	withMarker.Rules = slices.Clone(withMarker.Rules)
	for i, r := range withMarker.Rules {
		if len(r.When.Touches) > 0 {
			withMarker.Rules[i].When.Touches = []string{RiskyMarker}
		}
	}
	if name, ok := OlderSet(withMarker); !ok || name != "agents_green" {
		t.Errorf("older set with the marker: %q %v", name, ok)
	}
}

// A change in a .grok folder (Grok Build's rules, hooks and settings), in
// any folder and any case, is risky under every set, as .cursor is; the
// frozen list of the older sets keeps its 21 patterns, and a saved copy of
// the default list is told it lacks the new pattern (#1871).
func TestGrokFolderIsRisky(t *testing.T) {
	t.Parallel()
	for _, name := range append(slices.Clone(PresetNames), olderNames...) {
		p := mustPreset(name)
		for _, file := range []string{".grok/rules.md", "web/.grok/hooks/pre.sh", ".GROK/settings.json"} {
			f := Facts{Number: 1, Head: "abc", Files: []string{file}, Lines: 1, CI: Passing, CIState: "passing", ByAgent: true}
			if !p.Risky(f) {
				t.Errorf("%s: %s isn't risky", name, file)
			}
			if d := p.Decide(f); d.Allowed {
				t.Errorf("%s: %s may merge by an agent alone (%q)", name, file, d.Name)
			}
		}
	}
	for _, file := range []string{"grok/rules.md", "src/grok.go", ".grokrc", "docs/grok.md"} {
		if anyFold(Sensitive, file) {
			t.Errorf("%s: risky, want ordinary", file)
		}
	}
	if slices.Contains(oldSensitive, "**/.grok/**") {
		t.Error("the frozen list changed: it has **/.grok/**")
	}
	copied := slices.DeleteFunc(slices.Clone(Sensitive), func(g string) bool { return g == "**/.grok/**" })
	if missing, ok := RiskyCopy(copied); !ok || !slices.Equal(missing, []string{"**/.grok/**"}) {
		t.Errorf("copy without .grok: missing %v, ok %v", missing, ok)
	}
}
