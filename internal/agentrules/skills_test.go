package agentrules

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

// debugging is a good skill reference.
var debugging = Reference{Source: "git", Address: "acme/skills:skills/systematic-debugging", Kind: KindSkill,
	Name: "systematic-debugging", When: "Before fixing any bug or failing test", Roles: []string{"builder"}}

// A skill is cleaned as saves keep it: kind, name and roles in lower case,
// roles without repeats, and its name as its title when it has none.
func TestCleanSkill(t *testing.T) {
	t.Parallel()
	got := CleanReferences([]Reference{{Source: " GIT", Address: " acme/skills:x ", Kind: " Skill ", Name: " Systematic-Debugging ",
		When: " Before fixing a bug ", Roles: []string{"Builder", "builder ", "reviewer"}}})
	want := []Reference{{Source: "git", Address: "acme/skills:x", Title: "systematic-debugging", Kind: KindSkill,
		Name: "systematic-debugging", When: "Before fixing a bug", Roles: []string{"builder", "reviewer"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cleaned %+v, want %+v", got, want)
	}
	if got := CleanReferences([]Reference{{Kind: KindSkill, Name: "x", Title: "Debugging"}}); got[0].Title != "Debugging" {
		t.Errorf("a typed title was replaced: %q", got[0].Title)
	}
}

// Each skill check refuses with plain words that say what to do: a skill
// is a git folder (not a page, not its SKILL.md), with a name in the
// format's letters (at most 64), a one-line when (at most 200), known
// roles, and a name of its own at its level; a document sets none of the
// skill fields, and the kind is skill or nothing.
func TestCheckSkills(t *testing.T) {
	t.Parallel()
	if err := CheckReferences("acme/app", []Reference{handbook, debugging}); err != nil {
		t.Fatalf("a good skill refused: %v", err)
	}
	with := func(f func(*Reference)) []Reference {
		r := debugging
		r.Roles = append([]string(nil), r.Roles...)
		f(&r)
		return []Reference{r}
	}
	for _, c := range []struct {
		name string
		refs []Reference
		want string
	}{
		{"web page", with(func(r *Reference) { r.Source, r.Address = "web", "https://docs.example.com/skill" }),
			"is a skill, so it must be a folder in a repository (git), not web: a skill is a folder."},
		{"its SKILL.md", with(func(r *Reference) { r.Address = "acme/skills:skills/debugging/SKILL.md@main" }),
			"points to the skill's SKILL.md. Point to the folder it is in instead."},
		{"no name", with(func(r *Reference) { r.Name, r.Title = "", "Debugging" }), "is a skill with no name. Give it its folder's name, like systematic-debugging."},
		{"capitals kept out", with(func(r *Reference) { r.Name = "debug_it" }), `has the skill name "debug_it". Use lowercase letters, digits and hyphens only, at most 64 characters`},
		{"name too long", with(func(r *Reference) { r.Name = strings.Repeat("a", MaxSkillNameChars+1) }), "at most 64 characters"},
		{"no when", with(func(r *Reference) { r.When = "" }), "is a skill with no when. Say in one line when agents should use it"},
		{"two-line when", with(func(r *Reference) { r.When = "a\nb" }), "a line break in its when. Type it again on one line."},
		{"long when", with(func(r *Reference) { r.When = strings.Repeat("w", MaxSkillWhenChars+1) }), "has a when of 201 characters; the most is 200. Shorten it."},
		{"unknown role", with(func(r *Reference) { r.Roles = []string{"tester"} }), `names the role "tester", which isn't one of builder, reviewer, planner or improver (or reviewer/<kind> or builder/<kind>, for one kind of work).`},
		{"unknown kind", with(func(r *Reference) { r.Kind, r.Title = "plugin", "Plugin" }), `names the kind "plugin". Use kind: skill for a skill, or leave kind out for a document.`},
		{"document with skill fields", []Reference{{Source: "web", Address: "https://docs.example.com", Title: "Doc", When: "Always"}},
			"has a name, when or roles, which only skills have. Add kind: skill, or leave them out."},
		{"same name twice", []Reference{debugging, {Source: "git", Address: "acme/other:debugging", Kind: KindSkill, Name: "systematic-debugging", When: "Always"}},
			"has the same skill name, systematic-debugging, as reference 1. Give each skill its own name."},
	} {
		err := CheckReferences("acme/app", c.refs)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v; want %q", c.name, err, c.want)
		}
	}
	if err := CheckReferences("acme/app", with(func(r *Reference) { r.Name = strings.Repeat("a", MaxSkillNameChars) })); err != nil {
		t.Errorf("a 64-character name refused: %v", err)
	}
}

// Skills count in the level's ten references.
func TestSkillsCountInLevelReferences(t *testing.T) {
	t.Parallel()
	refs := []Reference{debugging}
	for i := range MaxReferences - 1 {
		refs = append(refs, Reference{Source: "web", Address: fmt.Sprintf("https://docs.example.com/%d", i), Title: fmt.Sprint("Doc ", i)})
	}
	if err := CheckReferences("acme/app", refs); err != nil {
		t.Fatalf("nine documents and a skill refused: %v", err)
	}
	refs = append(refs, Reference{Source: "git", Address: "acme/skills:review", Kind: KindSkill, Name: "review", When: "When reviewing"})
	if err := CheckReferences("acme/app", refs); err == nil || !strings.Contains(err.Error(), "References at acme/app are 11; the most is 10.") {
		t.Fatalf("a skill past ten: %v; want it refused like any reference", err)
	}
}

// Changing a skill's when or roles is a change of the level's references.
func TestSkillChanged(t *testing.T) {
	t.Parallel()
	other := debugging
	other.Roles = []string{"reviewer"}
	if !ReferencesChanged([]Reference{debugging}, []Reference{other}) {
		t.Error("new roles count as unchanged")
	}
	other = debugging
	other.When = "Always"
	if !ReferencesChanged([]Reference{debugging}, []Reference{other}) {
		t.Error("a new when counts as unchanged")
	}
	if ReferencesChanged([]Reference{debugging}, []Reference{debugging}) {
		t.Error("the same skill counts as changed")
	}
}

// HasScripts lists every file beside SKILL.md and Markdown, sorted.
func TestHasScripts(t *testing.T) {
	t.Parallel()
	got := HasScripts([]string{"SKILL.md", "scripts/check.sh", "notes/more.MD", "README.md", "templates/form.txt", "scripts/check.sh", "run.py"})
	if want := []string{"run.py", "scripts/check.sh", "templates/form.txt"}; !reflect.DeepEqual(got, want) {
		t.Errorf("HasScripts = %q, want %q", got, want)
	}
	if got := HasScripts([]string{"SKILL.md", "guide.md"}); got != nil {
		t.Errorf("only Markdown: %q, want none", got)
	}
}

// On a name clash across levels the higher level's skill is kept and the
// lower one is marked, in the design's words; documents are left out, and
// a skill's roles say whom it is for.
func TestSkillsInForce(t *testing.T) {
	t.Parallel()
	org := debugging
	org.Address = "fabrikam/skills:debugging"
	got := SkillsInForce([]LevelSkill{
		{Reference: Reference{Source: "web", Address: "https://docs.example.com", Title: "Doc"}, Where: "this server"},
		{Reference: org, Where: "organization fabrikam"},
		{Reference: debugging, Where: "repository fabrikam/app"},
		{Reference: Reference{Source: "git", Address: "fabrikam/app:review", Kind: KindSkill, Name: "review", When: "x"}, Where: "repository fabrikam/app"},
	})
	if len(got) != 3 || got[0].NotSent != "" || got[2].NotSent != "" {
		t.Fatalf("in force: %+v", got)
	}
	if got[1].NotSent != "Same name as organization fabrikam's skill; not sent" {
		t.Errorf("the lower one: %q", got[1].NotSent)
	}
	if !debugging.ForRole(RoleBuilder) || debugging.ForRole(RoleReviewer) || !got[2].ForRole(RolePlanner) {
		t.Error("roles: a skill naming builder is for builders only; one naming none is for every role")
	}
}

// A skill's read problems name it by its name, as "Can't send <skill>".
func TestPinnedApplyNamesSkill(t *testing.T) {
	t.Parallel()
	now0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	p := Pinned{Pin: "c1", State: StatePinned}.Apply(debugging, Read{Err: fmt.Errorf("it's private now"), Stop: true}, false, MaxReferenceBytes, "acme", now0, now0)
	if p.Problem != "Can't send systematic-debugging: it's private now" || p.Served() != "" {
		t.Errorf("stopped skill: %+v", p)
	}
}
