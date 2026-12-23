package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// Skills a repository lists (docs/design/projects, "Skills: references
// agents follow"): one for builders, one for reviewers, one for every role.
var (
	skillBuild  = agentrules.Reference{Source: "git", Address: "acme/skills:debugging", Kind: agentrules.KindSkill, Name: "debugging", When: "Before fixing a failing test.", Roles: []string{"builder"}}
	skillReview = agentrules.Reference{Source: "git", Address: "acme/skills:review", Kind: agentrules.KindSkill, Name: "review", When: "Before you approve.", Roles: []string{"reviewer"}}
	skillAll    = agentrules.Reference{Source: "git", Address: "acme/skills:style", Kind: agentrules.KindSkill, Name: "style", When: "Always."}
)

// skillText is a skill folder's pinned text: its SKILL.md and a script.
func skillText(name string) string {
	return sources.EncodeSkill([]sources.SkillFile{
		{Path: "SKILL.md", Text: "# " + name + "\n\nDo it step by step."},
		{Path: "scripts/check.sh", Text: "#!/bin/sh\necho ok\n"},
	})
}

// skillsApp is refsApp (octo with write on acme/app, private, owned by 7)
// whose repository also lists the three skills, all pinned.
func skillsApp(t *testing.T) (*Server, *refsDB) {
	t.Helper()
	app, db := refsApp(t, "write")
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentReferences = append(st.AgentReferences, skillBuild, skillReview, skillAll)
	}); err != nil {
		t.Fatal(err)
	}
	db.mu.Lock()
	for i, r := range []agentrules.Reference{skillBuild, skillReview, skillAll} {
		db.repo = append(db.repo, store.StoredReference{ID: int64(40 + i), Level: store.RefLevelRepository, Repo: "acme/app", Org: "acme", Reference: r,
			Pinned: agentrules.Pinned{Pin: "s" + r.Name, PinnedText: skillText(r.Name), State: agentrules.StatePinned}})
	}
	db.mu.Unlock()
	app.keepRepoFacts("acme/app", true, 7)
	return app, db
}

func skillNames(skills []skillOut) []string {
	var out []string
	for _, s := range skills {
		out = append(out, s.Name)
	}
	return out
}

func skillsInOrder(got []string, want ...string) bool {
	return strings.Join(got, ",") == strings.Join(want, ",")
}

// answerJSON is an answer as the caller reads it.
func answerJSON(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// listedSkills are the skill names an answer lists under skills.
func listedSkills(out map[string]any) []string {
	var names []string
	list, _ := out["skills"].([]any)
	for _, s := range list {
		m, _ := s.(map[string]any)
		name, _ := m["name"].(string)
		names = append(names, name)
	}
	return names
}

// A builder's next_task lists only the skills for builders (and those for
// every role), with name, when, id, pin and from and never their text; a
// reviewer's can_merge and approve_pr answers only the reviewer's. No skill
// is listed among the references.
func TestSkillsForTheCallersRole(t *testing.T) {
	t.Parallel()
	app, db := skillsApp(t)
	app.Launch.Store = skillStartsDB{newStartsDB(), db} // next_task reads the repository's launchers too
	ctx := connectorCtx("octo", 1)

	var next mcp.Tool
	for _, tl := range app.mcpTools(nil) {
		if tl.Name == "next_task" {
			next = tl
		}
	}
	res, err := next.Call(ctx, json.RawMessage(`{"repo":"acme/app","agent":"b1"}`))
	if err != nil {
		t.Fatal(err)
	}
	out := answerJSON(t, res)
	if out["status"] != "assigned" {
		t.Fatalf("next_task: %v", out)
	}
	if got := listedSkills(out); !skillsInOrder(got, "debugging", "style") {
		t.Fatalf("next_task skills %v, want the builder's and every role's", got)
	}
	first := out["skills"].([]any)[0].(map[string]any)
	if first["when"] != skillBuild.When || first["id"] != float64(40) || first["pin"] != "sdebugging" || first["from"] == nil {
		t.Fatalf("skill listed as %v", first)
	}
	if b, _ := json.Marshal(out); strings.Contains(string(b), "step by step") {
		t.Fatalf("an answer carries a skill's text: %s", b)
	}

	rp := app.rulesFor(ctx, "acme/app") // what can_merge answers
	if !skillsInOrder(skillNames(rp.Skills), "review", "style") {
		t.Fatalf("can_merge skills %v, want the reviewer's and every role's", skillNames(rp.Skills))
	}
	if !sameIDs(refIDs(rp.References), 7, 8) {
		t.Fatalf("references %v, want no skill among them", refIDs(rp.References))
	}
	approved := app.approveAnswerRules(ctx, approvals.Approval{Repo: "acme/app", PR: 3, SHA: "abc", Agent: "r1"}, rp, "")
	if got := listedSkills(answerJSON(t, approved)); !skillsInOrder(got, "review", "style") {
		t.Fatalf("approve_pr skills %v", got)
	}
	if unchanged := rp.unlessSent(rp.RulesVersion); unchanged.Skills != nil {
		t.Fatalf("an unchanged answer repeats the skills: %v", skillNames(unchanged.Skills))
	}
}

// A private skill (a repository folder) is left out, name too, of every
// answer for a public repository, and isn't served there; a reader without
// write gets none.
func TestPrivateSkillNotForPublicRepo(t *testing.T) {
	t.Parallel()
	app, _ := skillsApp(t)
	ctx := connectorCtx("octo", 1)
	app.keepRepoFacts("acme/app", false, 7)
	rp := app.rulesFor(ctx, "acme/app")
	if len(rp.Skills) != 0 {
		t.Fatalf("public repository: skills %v", skillNames(rp.Skills))
	}
	if b, _ := json.Marshal(rp); strings.Contains(string(b), "debugging") || strings.Contains(string(b), "review\"") {
		t.Fatalf("a skill's name reached a public repository's answer: %s", b)
	}
	var re *refError
	if _, err := app.serveReference(ctx, "acme/app", 40, "", "", true); !errors.As(err, &re) || re.code != http.StatusNotFound {
		t.Fatalf("a private skill was served for a public repository: %v", err)
	}

	reader, _ := refsApp(t, "read")
	if _, _, err := reader.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentReferences = []agentrules.Reference{skillAll}
	}); err != nil {
		t.Fatal(err)
	}
	reader.keepRepoFacts("acme/app", true, 7)
	if got := reader.rulesFor(ctx, "acme/app").Skills; len(got) != 0 {
		t.Fatalf("a reader got skills %v", skillNames(got))
	}
}

// A skill pin that moves changes rules_version, for the role it is listed
// to; a skill for another role leaves that role's version as it was.
func TestSkillPinMoveChangesRulesVersion(t *testing.T) {
	t.Parallel()
	app, db := skillsApp(t)
	ctx := connectorCtx("octo", 1)
	builder, reviewer := app.rulesForPaths(ctx, "acme/app", nil, false).RulesVersion, app.rulesFor(ctx, "acme/app").RulesVersion
	if builder == reviewer {
		t.Fatal("the builder's and reviewer's versions are the same, with different skills")
	}
	db.mu.Lock()
	db.repo[2].Pin = "moved" // debugging, the builder's
	db.mu.Unlock()
	if got := app.rulesForPaths(ctx, "acme/app", nil, false).RulesVersion; got == builder {
		t.Fatal("rules_version didn't change when a builder skill's pin moved")
	}
	if got := app.rulesFor(ctx, "acme/app").RulesVersion; got != reviewer {
		t.Fatal("the reviewer's rules_version changed with a builder skill's pin")
	}
}

// get_reference on a skill answers the skill note, its SKILL.md and the
// list of its files; doc picks one file, kept as it is; a file it doesn't
// have is refused.
func TestGetReferenceOnSkill(t *testing.T) {
	t.Parallel()
	app, _ := skillsApp(t)
	ctx := connectorCtx("octo", 1)
	res, err := app.mcpGetReference(ctx, json.RawMessage(`{"repo":"acme/app","id":40}`))
	if err != nil {
		t.Fatal(err)
	}
	got := res.(referenceAnswer)
	if got.Note != skillNote || got.Doc != "SKILL.md" || !strings.Contains(got.Text, "step by step") ||
		strings.Join(got.Docs, ",") != "SKILL.md,scripts/check.sh" || got.Pin != "sdebugging" {
		t.Fatalf("get_reference on a skill: %+v", got)
	}
	script, err := app.serveReference(ctx, "acme/app", 40, "scripts/check.sh", "b1", true)
	if err != nil || script.Text != "#!/bin/sh\necho ok\n" || script.Note != skillNote {
		t.Fatalf("one file: %+v, %v", script, err)
	}
	var re *refError
	if _, err := app.serveReference(ctx, "acme/app", 40, "nope.md", "", true); !errors.As(err, &re) || re.code != http.StatusNotFound {
		t.Fatalf("a missing file: %v", err)
	}
	// A document keeps the reference note.
	if doc, err := app.serveReference(ctx, "acme/app", 7, "", "", true); err != nil || doc.Note != referenceNote {
		t.Fatalf("a document: %+v, %v", doc, err)
	}
}

// Skill names are unique among the skills in force: a server skill and a
// repository skill of the same name send the server's, and the
// repository's is neither listed nor served.
func TestSkillNameClashSendsTheHigher(t *testing.T) {
	t.Parallel()
	app, db := skillsApp(t)
	ctx := connectorCtx("octo", 1)
	server := agentrules.Reference{Source: "git", Address: "acme/shared:skills/style", Kind: agentrules.KindSkill, Name: "style", When: "On every task."}
	app.Settings.Base.AgentReferences = []agentrules.Reference{server}
	db.mu.Lock()
	db.server = []store.StoredReference{{ID: 12, Level: store.RefLevelServer, Reference: server,
		Pinned: agentrules.Pinned{Pin: "srv", PinnedText: skillText("style"), State: agentrules.StatePinned},
		Target: store.ReferenceTarget{Host: app.GitHub.Host(), RepoID: "47", OwnerID: "7"}}}
	db.mu.Unlock()
	rp := app.rulesFor(ctx, "acme/app")
	var ids []int64
	for _, s := range rp.Skills {
		ids = append(ids, s.ID)
	}
	if !sameIDs(ids, 12, 41) || rp.Skills[0].From.Level != agentrules.LevelServer {
		t.Fatalf("skills %v (%v), want the server's style then review", skillNames(rp.Skills), ids)
	}
	var re *refError
	if _, err := app.serveReference(ctx, "acme/app", 42, "", "", true); !errors.As(err, &re) || re.code != http.StatusNotFound {
		t.Fatalf("the repository's style, not sent, was served: %v", err)
	}
}

// skillStartsDB is startInfoApp's starts with skillsApp's saved
// references.
type skillStartsDB struct {
	*startsDB
	refs *refsDB
}

func (d skillStartsDB) References(ctx context.Context, level, at string) ([]store.StoredReference, error) {
	return d.refs.References(ctx, level, at)
}

func (d skillStartsDB) ReferencesHeld(ctx context.Context, level, at string) (int64, string, error) {
	return d.refs.ReferencesHeld(ctx, level, at)
}

func (d skillStartsDB) AcceptReference(ctx context.Context, id int64, pin string, by store.Who, level levels.Ref) (store.StoredReference, bool, error) {
	return d.refs.AcceptReference(ctx, id, pin, by, level)
}

// start_info lists the start's role's skills, in its role text (one line
// each, with the id to read it by) and as skills.
func TestStartInfoListsRoleSkills(t *testing.T) {
	t.Parallel()
	_, app, db, ask := startInfoApp(t)
	db.starts = append(db.starts, launcher.Start{ID: "s-00000000e7", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "new_work", At: time.Now().Add(-time.Minute), Result: launcher.ResultPending})
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentReferences = []agentrules.Reference{skillBuild, skillReview}
	}); err != nil {
		t.Fatal(err)
	}
	refs := &refsDB{repo: []store.StoredReference{
		{ID: 40, Level: store.RefLevelRepository, Repo: "acme/app", Org: "acme", Reference: skillBuild,
			Pinned: agentrules.Pinned{Pin: "p1", PinnedText: skillText("debugging"), State: agentrules.StatePinned}},
		{ID: 41, Level: store.RefLevelRepository, Repo: "acme/app", Org: "acme", Reference: skillReview,
			Pinned: agentrules.Pinned{Pin: "p2", PinnedText: skillText("review"), State: agentrules.StatePinned}},
	}}
	app.Launch.Store = skillStartsDB{db, refs}
	app.keepRepoFacts("acme/app", true, 7)
	ctx := connectorCtx("octo", 1)
	got, err := ask(ctx, `{"start_id":"s-00000000e7"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !skillsInOrder(skillNames(got.Skills), "debugging") || !strings.Contains(got.RoleText, "\n- debugging (id 40): Before fixing a failing test.\n") {
		t.Fatalf("builder start: skills %v\n%s", skillNames(got.Skills), got.RoleText)
	}
	if strings.Contains(got.RoleText, "review (id 41)") {
		t.Fatalf("a builder was told the reviewer's skill:\n%s", got.RoleText)
	}
	rev, err := ask(ctx, `{"start_id":"s-00000000d3"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !skillsInOrder(skillNames(rev.Skills), "review") || !strings.Contains(rev.RoleText, "- review (id 41): Before you approve.") {
		t.Fatalf("reviewer start: skills %v\n%s", skillNames(rev.Skills), rev.RoleText)
	}
}
