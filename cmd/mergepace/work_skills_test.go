package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
)

// skillServer answers GET /api/v1/references/{id} for skills by id: 1 has
// a script, 2 is the repository's own name, 3 is refused, 4 names a path
// outside its folder.
func skillServer(t *testing.T) *httptest.Server {
	t.Helper()
	return skillServerWith(t, nil)
}

// skillServerWith is skillServer, with POST /api/v1/work/skills answered by
// report (nil: not found, as a server older than that route).
func skillServerWith(t *testing.T, report http.HandlerFunc) *httptest.Server {
	t.Helper()
	files := map[string]map[string]string{
		"1": {"SKILL.md": "# debug\nstep by step\n", "scripts/check.sh": "#!/bin/sh\necho ok\n"},
		"2": {"SKILL.md": "# server copy\n"},
		"4": {"SKILL.md": "x", "../evil": "x"},
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/work/skills" && report != nil {
			report(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok" || r.URL.Query().Get("repo") != "acme/app" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		fs, ok := files[strings.TrimPrefix(r.URL.Path, "/api/v1/references/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		doc := r.URL.Query().Get("doc")
		if doc == "" {
			names := []string{"SKILL.md"}
			for n := range fs {
				if n != "SKILL.md" {
					names = append(names, n)
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"pin": "pin" + path.Base(r.URL.Path), "doc": "SKILL.md", "docs": names, "text": fs["SKILL.md"]})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"pin": "pin" + path.Base(r.URL.Path), "doc": doc, "text": fs[doc]})
	}))
}

func skillGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "x"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return dir
}

func skillGitStatus(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "status", "--porcelain", "-uall").CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func skillWorker(t *testing.T, srv *httptest.Server, agent string) *workCmd {
	return &workCmd{key: workerKey{Server: srv.URL}, client: srv.Client(), agent: agent, out: &bytes.Buffer{}}
}

// Skills are written at their pins into the adapter's folder, kept out of
// git, removed after, and the repository's own copy is never touched.
func TestPutSkillsWritesExcludesAndRemoves(t *testing.T) {
	t.Parallel()
	srv := skillServer(t)
	defer srv.Close()
	dir := skillGitRepo(t)
	own := filepath.Join(dir, ".claude", "skills", "mine")
	os.MkdirAll(own, 0o755)
	os.WriteFile(filepath.Join(own, "SKILL.md"), []byte("repo copy"), 0o644)
	w := skillWorker(t, srv, "claude")
	var out bytes.Buffer
	remove := w.putSkills(context.Background(), dir, "acme/app", "tok",
		[]startSkill{{"debugging", 1}, {"mine", 2}}, &out)
	b, err := os.ReadFile(filepath.Join(dir, ".claude/skills/debugging/SKILL.md"))
	if err != nil || string(b) != "# debug\nstep by step\n" {
		t.Fatalf("SKILL.md: %q, %v", b, err)
	}
	if st, err := os.Stat(filepath.Join(dir, ".claude/skills/debugging/scripts/check.sh")); err != nil || st.Mode()&0o100 == 0 {
		t.Fatalf("the script isn't kept runnable: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(own, "SKILL.md")); string(b) != "repo copy" {
		t.Fatalf("the repository's copy was overwritten: %q", b)
	}
	if !strings.Contains(out.String(), "Skill mine: using the repository's copy") {
		t.Fatalf("start line: %q", out.String())
	}
	if st := skillGitStatus(t, dir); strings.Contains(st, "debugging") {
		t.Fatalf("a written skill shows in git status: %q", st)
	}
	remove()
	if _, err := os.Stat(filepath.Join(dir, ".claude/skills/debugging")); !os.IsNotExist(err) {
		t.Fatalf("the skill is left behind: %v", err)
	}
	if _, err := os.Stat(filepath.Join(own, "SKILL.md")); err != nil {
		t.Fatalf("the repository's copy was removed: %v", err)
	}
	if ex, _ := os.ReadFile(filepath.Join(dir, ".git/info/exclude")); strings.Contains(string(ex), "debugging") {
		t.Fatalf("exclude keeps the skill: %q", ex)
	}
}

// An agent without a folder of its own gets the shared one.
func TestPutSkillsSharedFolder(t *testing.T) {
	t.Parallel()
	srv := skillServer(t)
	defer srv.Close()
	dir := skillGitRepo(t)
	w := skillWorker(t, srv, "codex")
	remove := w.putSkills(context.Background(), dir, "acme/app", "tok", []startSkill{{"debugging", 1}}, &bytes.Buffer{})
	defer remove()
	if _, err := os.Stat(filepath.Join(dir, agentpkg.SharedSkillsFolder, "debugging", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
}

// A crash leaves skills behind: the next start removes them first.
func TestPutSkillsRemovesLeftovers(t *testing.T) {
	t.Parallel()
	srv := skillServer(t)
	defer srv.Close()
	dir := skillGitRepo(t)
	w := skillWorker(t, srv, "claude")
	w.putSkills(context.Background(), dir, "acme/app", "tok", []startSkill{{"debugging", 1}}, &bytes.Buffer{}) // never removed
	w.putSkills(context.Background(), dir, "acme/app", "tok", nil, &bytes.Buffer{})
	if _, err := os.Stat(filepath.Join(dir, ".claude/skills/debugging")); !os.IsNotExist(err) {
		t.Fatalf("the leftover stays: %v", err)
	}
}

// A skill that can't be fetched, or has a path outside its folder, is
// said on the start line and left out; the other skills still go in.
func TestPutSkillsFailureGoesOn(t *testing.T) {
	t.Parallel()
	srv := skillServer(t)
	defer srv.Close()
	dir := skillGitRepo(t)
	w := skillWorker(t, srv, "claude")
	var out bytes.Buffer
	remove := w.putSkills(context.Background(), dir, "acme/app", "tok",
		[]startSkill{{"gone", 3}, {"escape", 4}, {"debugging", 1}}, &out)
	defer remove()
	for _, n := range []string{"gone", "escape"} {
		if !strings.Contains(out.String(), "Skill "+n+": couldn't be fetched") {
			t.Fatalf("no start line for %s: %q", n, out.String())
		}
		if _, err := os.Stat(filepath.Join(dir, ".claude/skills", n)); !os.IsNotExist(err) {
			t.Fatalf("%s was left half-written", n)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude/skills/debugging/SKILL.md")); err != nil {
		t.Fatalf("the good skill is missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude/evil")); !os.IsNotExist(err) {
		t.Fatal("a file escaped the skill folder")
	}
}

// A skill name that isn't a plain folder name is never written.
func TestPutSkillsRefusesBadNames(t *testing.T) {
	t.Parallel()
	srv := skillServer(t)
	defer srv.Close()
	dir := skillGitRepo(t)
	w := skillWorker(t, srv, "claude")
	w.putSkills(context.Background(), dir, "acme/app", "tok", []startSkill{{"../up", 1}, {"A b", 1}}, &bytes.Buffer{})
	if _, err := os.Stat(filepath.Join(dir, ".claude")); !os.IsNotExist(err) {
		t.Fatalf("something was written: %v", err)
	}
}

// A run sees the skills while the agent runs and none after it ends.
func TestRunOnePutsSkillsInPlace(t *testing.T) {
	t.Parallel()
	srv := skillServer(t)
	defer srv.Close()
	w := skillWorker(t, srv, "claude")
	w.tiers = map[string]string{"standard": ""}
	w.dir = t.TempDir()
	var seen, dir string
	w.run = func(ctx context.Context, _, _ []string, _ string, _ io.Writer) error {
		dir, _ = ctx.Value(dirKey{}).(string)
		b, _ := os.ReadFile(filepath.Join(dir, ".claude/skills/debugging/SKILL.md"))
		seen = string(b)
		return nil
	}
	ctx := withSkills(context.Background(), []startSkill{{"debugging", 1}})
	if err := w.runOne(ctx, "acme/app", "w-s-1", "tok", "s-0000abcd", "standard", "do it", "#1", ""); err != nil {
		t.Fatal(err)
	}
	if seen != "# debug\nstep by step\n" {
		t.Fatalf("the agent saw %q", seen)
	}
}

// A worker reports the skills it put in place, with the version served: one
// it couldn't fetch is never reported, and the start line says it isn't
// counted. The repository's own copy counts only when its text is the same.
func TestPutSkillsReportsWhatIsInPlace(t *testing.T) {
	t.Parallel()
	srv := skillServer(t)
	defer srv.Close()
	dir := skillGitRepo(t)
	for name, text := range map[string]string{"same": "# server copy\n", "other": "# edited\n"} {
		os.MkdirAll(filepath.Join(dir, ".claude", "skills", name), 0o755)
		os.WriteFile(filepath.Join(dir, ".claude", "skills", name, "SKILL.md"), []byte(text), 0o644)
	}
	w := skillWorker(t, srv, "claude")
	words := &endWords{}
	ctx := context.WithValue(context.Background(), endWordsKey{}, words)
	var out bytes.Buffer
	remove := w.putSkills(ctx, dir, "acme/app", "tok",
		[]startSkill{{"debugging", 1}, {"same", 2}, {"other", 2}, {"gone", 3}, {"evil", 4}}, &out)
	defer remove()
	want := []inPlaceSkill{{1, "pin1"}, {2, "pin2"}}
	if !slices.Equal(words.inPlace, want) {
		t.Fatalf("reported %v, want %v (the edited copy and the failed puts are not)", words.inPlace, want)
	}
	if !strings.Contains(out.String(), "Skill gone: couldn't be fetched") || !strings.Contains(out.String(), "isn't counted as received") ||
		!strings.Contains(out.String(), "Skill other: using the repository's copy; its text differs") {
		t.Fatalf("start line: %q", out.String())
	}
	b, _ := json.Marshal(words.body("tok"))
	if !strings.Contains(string(b), `"skills_in_place":[{"id":1,"version":"pin1"},{"id":2,"version":"pin2"}]`) {
		t.Fatalf("end body: %s", b)
	}
	if got := (&endWords{}).body("tok"); got["skills_in_place"] != nil {
		t.Fatalf("an end with nothing in place reports %v", got)
	}
}

// #1365: the worker reports the skills it put in place, with the start's
// own key, before the agent starts. A report that fails (a server older
// than the route, or one that errs) doesn't stop the run, and the end
// still reports them.
func TestRunOneReportsSkillsBeforeTheAgent(t *testing.T) {
	t.Parallel()
	for _, code := range []int{http.StatusOK, http.StatusNotFound, http.StatusInternalServerError} {
		var mu sync.Mutex
		var reports []string
		srv := skillServerWith(t, func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			reports = append(reports, r.Method+" "+r.Header.Get("Authorization")+" "+strings.TrimSpace(string(b)))
			mu.Unlock()
			w.WriteHeader(code)
			io.WriteString(w, `{"status":"noted"}`)
		})
		w := skillWorker(t, srv, "claude")
		w.tiers = map[string]string{"standard": ""}
		w.dir = t.TempDir()
		var before []string
		ran := false
		w.run = func(context.Context, []string, []string, string, io.Writer) error {
			mu.Lock()
			before = slices.Clone(reports)
			mu.Unlock()
			ran = true
			return nil
		}
		words := &endWords{}
		ctx := context.WithValue(withSkills(context.Background(), []startSkill{{"debugging", 1}}), endWordsKey{}, words)
		if err := w.runOne(ctx, "acme/app", "w-s-1", "tok", "s-0000abcd", "standard", "do it", "#1", ""); err != nil || !ran {
			t.Fatalf("%d: the run stopped: %v (agent ran %v)", code, err, ran)
		}
		srv.Close()
		want := `POST Bearer tok {"skills_in_place":[{"id":1,"version":"pin1"}]}`
		if len(before) != 1 || before[0] != want {
			t.Fatalf("%d: reported before the agent started %q, want %q", code, before, want)
		}
		if !slices.Equal(words.inPlace, []inPlaceSkill{{1, "pin1"}}) {
			t.Fatalf("%d: the end reports %v", code, words.inPlace)
		}
	}
}

// Nothing put in place: nothing is reported.
func TestReportSkillsInPlaceNone(t *testing.T) {
	t.Parallel()
	var called atomic.Bool
	srv := skillServerWith(t, func(http.ResponseWriter, *http.Request) { called.Store(true) })
	defer srv.Close()
	w := skillWorker(t, srv, "claude")
	w.reportSkillsInPlace(context.Background(), "tok", nil)
	if called.Load() {
		t.Fatal("reported an empty list")
	}
}
