package repofiles

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/taskform"
)

func res(kind string, st Status) Result { return Result{Kind: kind, Status: st} }

func allMissing() []Result {
	var rs []Result
	for _, k := range Default().Kinds() {
		rs = append(rs, res(k.Name, Missing))
	}
	return rs
}

func levels(l Level) map[string]Level {
	m := map[string]Level{}
	for _, k := range Default().Kinds() {
		m[k.Name] = l
	}
	return m
}

func full() TaskInput {
	return TaskInput{
		Levels: levels(Recommended), CIFile: "ci/test.yml", License: "MIT",
		SecurityChannel: "security@example.org", Owners: []string{"@acme/core"},
		VendorFiles: []string{"TOOL.md", ".tool/rules/"},
	}
}

func TestTaskEveryKindMissing(t *testing.T) {
	t.Parallel()
	task, ok := Task(allMissing(), full())
	if !ok {
		t.Fatal("no task")
	}
	wantTitle := "Add missing repository files: AGENTS.md, CONTRIBUTING.md, pull_request_template.md, ISSUE_TEMPLATE, SECURITY.md, CODEOWNERS, .gitignore, README.md, LICENSE, .editorconfig, ci/test.yml, .agents/skills/README.md"
	if task.Title != wantTitle {
		t.Errorf("title = %q", task.Title)
	}
	if task.Tier != "standard" {
		t.Errorf("tier = %q", task.Tier)
	}
	for _, p := range []string{"TOOL.md", ".tool/rules/**", "ISSUE_TEMPLATE/**", ".gitignore", "ci/test.yml"} {
		if !strings.Contains(task.Body, p) {
			t.Errorf("body lacks %s", p)
		}
	}
	if n := strings.Count(task.Body, "Paths:"); n != 1 {
		t.Errorf("Paths: lines = %d", n)
	}
	if !strings.Contains(task.Body, "Paths: AGENTS.md, CONTRIBUTING.md, pull_request_template.md, ISSUE_TEMPLATE/**, SECURITY.md, CODEOWNERS, .gitignore, README.md, LICENSE, .editorconfig, ci/test.yml, .agents/skills/README.md, TOOL.md, .tool/rules/**\n") {
		t.Errorf("paths line wrong:\n%s", task.Body)
	}
	if got := strings.Count(task.Body, "- [ ] "); got != len(task.Paths) {
		t.Errorf("done lines = %d, paths = %d", got, len(task.Paths))
	}
	for _, s := range []string{"@acme/core", "security@example.org", "MIT", "never from a fixed template", "holds no organization or project rules text"} {
		if !strings.Contains(task.Body, s) {
			t.Errorf("body lacks %q", s)
		}
	}
}

func TestTaskLevelsAndStatuses(t *testing.T) {
	t.Parallel()
	in := full()
	in.Levels = map[string]Level{"contributing": Recommended, "readme": Required, "editorconfig": Off}
	rs := []Result{res("contributing", Missing), res("readme", Missing), res("editorconfig", Missing), res("agents", Missing), res("security", CantCheck), res("license", Present)}
	task, ok := Task(rs, in)
	if !ok {
		t.Fatal("no task")
	}
	if got := strings.Join(task.Files, ","); got != "contributing,readme" {
		t.Errorf("files = %s", got)
	}
	if strings.Contains(task.Body, "TOOL.md") {
		t.Error("vendor files without AGENTS.md")
	}
}

func TestTaskNothingMissing(t *testing.T) {
	t.Parallel()
	rs := []Result{res("agents", Present), res("readme", CantCheck), res("contributing", Missing)}
	in := full()
	in.Levels["contributing"] = Off
	if _, ok := Task(rs, in); ok {
		t.Error("task with nothing to add")
	}
	if _, ok := Task(nil, full()); ok {
		t.Error("task from no results")
	}
}

func TestTaskAnswers(t *testing.T) {
	t.Parallel()
	rs := []Result{res("license", Missing), res("security", Missing), res("codeowners", Missing)}
	in := TaskInput{Levels: levels(Required)}
	task, ok := Task(rs, in)
	if ok {
		t.Fatal("task without answers")
	}
	if len(task.Open) != 3 || task.Open[0].Kind != "license" || task.Open[1].Kind != "security" || task.Open[2].Kind != "codeowners" {
		t.Errorf("open = %v", task.Open)
	}

	in.License = LicenseNone
	task, ok = Task(rs, in)
	if ok || len(task.Open) != 2 {
		t.Errorf("not open source: ok=%v open=%v", ok, task.Open)
	}

	in.SecurityPrivate = true
	task, ok = Task(rs, in)
	if !ok || len(task.Open) != 1 {
		t.Errorf("private reporting: ok=%v open=%v", ok, task.Open)
	}
	in.Owners = []string{"@a", "@org/team"}
	task, ok = Task(rs, in)
	if !ok || len(task.Open) != 0 {
		t.Fatalf("ok=%v open=%v", ok, task.Open)
	}
	if strings.Contains(task.Body, "LICENSE") {
		t.Error("LICENSE for Not open source")
	}
	if !strings.Contains(task.Body, "private reporting") || !strings.Contains(task.Body, "@a, @org/team") {
		t.Errorf("body:\n%s", task.Body)
	}
}

func TestTaskCIAndGitignore(t *testing.T) {
	t.Parallel()
	in := TaskInput{Levels: levels(Recommended)}
	if _, ok := Task([]Result{res("ci_tests", Missing)}, in); ok {
		t.Error("ci_tests with no file to write")
	}
	rs := []Result{{Kind: "gitignore_secrets", Status: Missing, Paths: []string{".gitignore"}, Why: "lines missing for .env*"}}
	task, ok := Task(rs, in)
	if !ok || task.Paths[0] != ".gitignore" || !strings.Contains(task.Body, "keeps every existing line") {
		t.Errorf("append: ok=%v %v\n%s", ok, task.Paths, task.Body)
	}
	task, _ = Task([]Result{res("gitignore_secrets", Missing)}, in)
	if strings.Contains(task.Body, "keeps every existing line") {
		t.Error("new .gitignore described as an append")
	}
}

func TestTaskDirs(t *testing.T) {
	t.Parallel()
	in := TaskInput{Levels: levels(Recommended), Dirs: map[string]string{"pr_template": ".host/", "issue_templates": ".host/"}}
	task, _ := Task([]Result{res("pr_template", Missing), res("issue_templates", Missing)}, in)
	if got := strings.Join(task.Paths, ","); got != ".host/pull_request_template.md,.host/ISSUE_TEMPLATE/**" {
		t.Errorf("paths = %s", got)
	}
}

func TestTaskNamesNoVendorOrPerson(t *testing.T) {
	t.Parallel()
	task, _ := Task(allMissing(), TaskInput{Levels: levels(Recommended), SecurityChannel: "x@example.org", License: "MIT", Owners: []string{"@o"}})
	low := strings.ToLower(task.Body)
	for _, s := range []string{"git" + "hub", "clau" + "de", "git" + "lab", "ser" + "ge"} {
		if strings.Contains(low, s) {
			t.Errorf("task names %q", s)
		}
	}
}

// The task is written by the one task writer: the reader finds one Done when
// line per file and the same Paths, and an answer it can't read back makes
// no task rather than one that reads wrong.
func TestTaskIsInTheOneLayout(t *testing.T) {
	t.Parallel()
	task, ok := Task(allMissing(), full())
	if !ok {
		t.Fatal("no task")
	}
	form := taskform.Read(task.Body)
	if len(form.DoneWhen) != len(task.Paths) {
		t.Errorf("Done when has %d lines for %d paths:\n%s", len(form.DoneWhen), len(task.Paths), task.Body)
	}
	var got []string
	got = append(got, form.PathNames()...)
	if strings.Join(got, ",") != strings.Join(task.Paths, ",") {
		t.Errorf("paths read as %v, want %v", got, task.Paths)
	}
	if !strings.Contains(task.Body, "\n\nDone when:\n- [ ] ") || strings.Index(task.Body, "Done when:") > strings.Index(task.Body, "\nPaths: ") {
		t.Errorf("not the layout:\n%s", task.Body)
	}
	bad := full()
	bad.Owners = []string{"@acme/core\nPaths: /etc"}
	if _, ok := Task(allMissing(), bad); ok {
		t.Error("an owner that reads as a Paths line made a task")
	}
}
