package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
)

// fakeChanges is a code host in memory for the changes Mergepace opens:
// branches (name → files), open pull requests by branch, and every write.
type fakeChanges struct {
	mu       sync.Mutex
	base     string
	branches map[string]map[string]string
	heads    map[string]string
	open     map[string]github.OpenedPull
	merged   time.Time
	writes   []string
	next     int
	// refuse makes every write answer this status.
	refuse int
	// treeShort makes TreePaths answer an incomplete list.
	treeShort bool
}

func newFakeChanges(files map[string]string) *fakeChanges {
	return &fakeChanges{base: "main", branches: map[string]map[string]string{"main": files}, heads: map[string]string{"main": "c1"},
		open: map[string]github.OpenedPull{}, next: 40}
}

func (f *fakeChanges) write(what string) error {
	f.writes = append(f.writes, what)
	if f.refuse != 0 {
		return &github.Error{Status: f.refuse, Body: `{"message":"Resource not accessible by integration"}`}
	}
	return nil
}

func (f *fakeChanges) DefaultHead(context.Context, string, string) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.base, f.heads[f.base], nil
}

func (f *fakeChanges) BranchRef(_ context.Context, _, _, branch string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.heads[branch]
	return h, ok, nil
}

func (f *fakeChanges) copyOf(from string) map[string]string {
	out := map[string]string{}
	for k, v := range f.branches[from] {
		out[k] = v
	}
	return out
}

func (f *fakeChanges) CreateBranch(_ context.Context, _, _, branch, sha string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.write("create " + branch); err != nil {
		return err
	}
	if _, ok := f.heads[branch]; ok {
		return &github.Error{Status: http.StatusUnprocessableEntity}
	}
	f.branches[branch], f.heads[branch] = f.copyOf(f.base), sha
	return nil
}

func (f *fakeChanges) ResetBranch(_ context.Context, _, _, branch, sha string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.write("reset " + branch); err != nil {
		return err
	}
	f.branches[branch], f.heads[branch] = f.copyOf(f.base), sha
	return nil
}

func (f *fakeChanges) FileAt(_ context.Context, _, _, ref, path string) ([]byte, string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	branch := ref
	if ref == f.heads[f.base] {
		branch = f.base
	}
	b, ok := f.branches[branch][path]
	if !ok {
		return nil, "", false, nil
	}
	return []byte(b), "blob-" + path, true, nil
}

func (f *fakeChanges) PutFile(_ context.Context, _, _, branch, path, _ string, content []byte, sha string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.write("put " + branch + " " + path); err != nil {
		return err
	}
	if _, had := f.branches[branch][path]; had != (sha != "") {
		return &github.Error{Status: http.StatusConflict}
	}
	f.branches[branch][path] = string(content)
	return nil
}

func (f *fakeChanges) OpenPullFrom(_ context.Context, _, _, branch string) (github.OpenedPull, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.open[branch]
	return p, ok, nil
}

func (f *fakeChanges) CreatePull(_ context.Context, _, _, branch, base, _, _ string) (github.OpenedPull, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.write("pull " + branch + " into " + base); err != nil {
		return github.OpenedPull{}, err
	}
	f.next++
	p := github.OpenedPull{Number: f.next, URL: "https://github.com/acme/app/pull/" + string(rune('0'+f.next/10)) + string(rune('0'+f.next%10))}
	f.open[branch] = p
	return p, nil
}

// TreePaths lists the default branch's files (treeHost).
func (f *fakeChanges) TreePaths(context.Context, string, string, string) ([]string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for p := range f.branches[f.base] {
		out = append(out, p)
	}
	return out, !f.treeShort, nil
}

func (f *fakeChanges) LastMergedFrom(context.Context, string, string, string) (time.Time, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.merged, !f.merged.IsZero(), nil
}

func (f *fakeChanges) file(branch, path string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.branches[branch][path]
}

func (f *fakeChanges) written() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.writes...)
}

func changeServer(f *fakeChanges) *Server {
	s := &Server{Log: slog.New(slog.DiscardHandler), Setup: &fakeSetup{ok: true}, Now: time.Now}
	s.ChangeHost = f
	return s
}

func testChange(content string) repoChange {
	return repoChange{Name: "usage-report", Title: "Add it", Body: "Why", Files: []changeFile{{Path: "a.txt", Edit: fileContent(content)}}}
}

// One press: a branch from the default branch, the files on it, and the
// pull request. Nothing is written to the default branch.
func TestOpenRepoChangeOpensOnePullRequest(t *testing.T) {
	t.Parallel()
	f := newFakeChanges(map[string]string{"other.txt": "x"})
	s := changeServer(f)
	got, err := s.openRepoChange(context.Background(), "acme/app", testChange("hello"), "octo")
	if err != nil || got.Number != 41 || got.Updated || got.Same {
		t.Fatalf("got %+v, %v", got, err)
	}
	want := []string{"create mergepace/usage-report", "put mergepace/usage-report a.txt", "pull mergepace/usage-report into main"}
	if w := f.written(); strings.Join(w, "|") != strings.Join(want, "|") {
		t.Fatalf("writes %q, want %q", w, want)
	}
	if f.file("mergepace/usage-report", "a.txt") != "hello" || f.file("main", "a.txt") != "" {
		t.Fatal("the file isn't on the branch only")
	}
	// Again while it is open: the same pull request, nothing written when
	// nothing changed, an update when something did.
	got, err = s.openRepoChange(context.Background(), "acme/app", testChange("hello"), "octo")
	if err != nil || got.Number != 41 || !got.Updated || len(f.written()) != 3 {
		t.Fatalf("again: %+v, %v, writes %q", got, err, f.written())
	}
	got, err = s.openRepoChange(context.Background(), "acme/app", testChange("hello 2"), "octo")
	if err != nil || got.Number != 41 || !got.Updated || f.file("mergepace/usage-report", "a.txt") != "hello 2" {
		t.Fatalf("update: %+v, %v", got, err)
	}
	for _, w := range f.written() {
		if strings.Contains(w, " main ") || strings.HasPrefix(w, "put main") {
			t.Fatalf("wrote to the default branch: %q", w)
		}
	}
}

// A branch left from a merged or closed pull request starts again from
// the default branch; when the default branch already has the change, no
// pull request is opened.
func TestOpenRepoChangeOldBranchAndSame(t *testing.T) {
	t.Parallel()
	f := newFakeChanges(map[string]string{})
	f.branches["mergepace/usage-report"], f.heads["mergepace/usage-report"] = map[string]string{"a.txt": "old"}, "c0"
	s := changeServer(f)
	got, err := s.openRepoChange(context.Background(), "acme/app", testChange("new"), "octo")
	if err != nil || got.Number == 0 || f.written()[0] != "reset mergepace/usage-report" || f.heads["mergepace/usage-report"] != "c1" {
		t.Fatalf("old branch: %+v, %v, %q", got, err, f.written())
	}
	same := newFakeChanges(map[string]string{"a.txt": "new"})
	got, err = changeServer(same).openRepoChange(context.Background(), "acme/app", testChange("new"), "octo")
	if err != nil || !got.Same || len(same.written()) != 0 {
		t.Fatalf("already there: %+v, %v, %q", got, err, same.written())
	}
}

// Without write access, or when the code host fails, nothing is opened and
// the person reads one line saying why, then the copy steps. An Edit that
// refuses stops the change before any write.
func TestOpenRepoChangeFallsBack(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		status int
		want   string
	}{{http.StatusForbidden, changeNoWrite}, {http.StatusNotFound, changeNoWrite}, {http.StatusInternalServerError, changeFailed}} {
		f := newFakeChanges(map[string]string{})
		f.refuse = c.status
		_, err := changeServer(f).openRepoChange(context.Background(), "acme/app", testChange("x"), "octo")
		var stop *changeStop
		if !errors.As(err, &stop) || stop.Why != c.want {
			t.Errorf("%d: %v, want %q", c.status, err, c.want)
		}
	}
	f := newFakeChanges(map[string]string{})
	refused := repoChange{Name: "usage-report", Title: "t", Files: []changeFile{
		{Path: "a.txt", Edit: fileContent("x")},
		{Path: "b.json", Edit: func([]byte, bool) ([]byte, error) { return nil, &changeStop{"b.json isn't valid JSON."} }},
	}}
	_, err := changeServer(f).openRepoChange(context.Background(), "acme/app", refused, "octo")
	if err == nil || err.Error() != "b.json isn't valid JSON." || len(f.written()) != 0 {
		t.Fatalf("an Edit refused: %v, writes %q", err, f.written())
	}
	// No GitHub App: the copy steps, nothing tried.
	s := &Server{Log: slog.New(slog.DiscardHandler), ChangeHost: newFakeChanges(nil)}
	if _, err := s.openRepoChange(context.Background(), "acme/app", testChange("x"), "octo"); err == nil || err.Error() != changeNoApp {
		t.Fatalf("no app: %v", err)
	}
	// A default branch named like Mergepace's own is never written.
	f = newFakeChanges(map[string]string{})
	f.base = "mergepace/usage-report"
	f.branches[f.base], f.heads[f.base] = map[string]string{}, "c1"
	if _, err := changeServer(f).openRepoChange(context.Background(), "acme/app", testChange("x"), "octo"); err == nil || len(f.written()) != 0 {
		t.Fatalf("default branch is the change's: %v, %q", err, f.written())
	}
}

// .claude/settings.json is merged: every key and hook already there kept,
// ours added once, env set for the option; no file gives the snippet;
// invalid JSON or an unknown shape stops with the reason.
func TestMergeUsageSettings(t *testing.T) {
	t.Parallel()
	const server = "https://mp.acme.test"
	got, err := mergeUsageSettings(nil, false, server, true)
	if err != nil || string(got) != usageSettingsFor(server, true) {
		t.Fatalf("new file: %v\n%s", err, got)
	}
	// Running it again on its own result changes nothing.
	if again, err := mergeUsageSettings(got, true, server, true); err != nil || !bytes.Equal(again, got) {
		t.Fatalf("again: %v\n%s", err, again)
	}
	existing := `{
  "model": "opus",
  "permissions": {"allow": ["Bash(go test:*)"]},
  "env": {"FOO": "1", "MERGEPACE_USAGE_MODE": "agent"},
  "hooks": {
    "Stop": [{"hooks": [{"type": "command", "command": "echo stop"}]}],
    "PostToolUse": [{"matcher": "Edit", "hooks": [{"type": "command", "command": "gofmt -w ."}]}]
  },
  "cleanupPeriodDays": 30
}`
	got, err = mergeUsageSettings([]byte(existing), true, server, false)
	if err != nil {
		t.Fatal(err)
	}
	var set struct {
		Model       string                       `json:"model"`
		Permissions map[string][]string          `json:"permissions"`
		Env         map[string]string            `json:"env"`
		Hooks       map[string][]json.RawMessage `json:"hooks"`
		Cleanup     json.Number                  `json:"cleanupPeriodDays"`
	}
	if err := json.Unmarshal(got, &set); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, got)
	}
	if set.Model != "opus" || len(set.Permissions["allow"]) != 1 || set.Cleanup != "30" || set.Env["FOO"] != "1" {
		t.Errorf("an existing key was lost:\n%s", got)
	}
	if set.Env["MERGEPACE_URL"] != server || set.Env["MERGEPACE_USAGE_MODE"] != "" {
		t.Errorf("option A env: %v", set.Env)
	}
	if len(set.Hooks["Stop"]) != 2 || !strings.Contains(string(set.Hooks["Stop"][0]), "echo stop") || len(set.Hooks["PostToolUse"]) != 1 ||
		len(set.Hooks["SessionEnd"]) != 1 || len(set.Hooks["PreToolUse"]) != 1 {
		t.Errorf("hooks: %s", got)
	}
	if strings.Contains(string(got), `&`) || strings.Contains(string(got), `<`) {
		t.Errorf("characters escaped for HTML:\n%s", got)
	}
	if n := strings.Count(string(got), "mergepace-usage.sh"); n != 3 {
		t.Errorf("the hook runs %d times, want 3 (once per event)", n)
	}
	again, err := mergeUsageSettings(got, true, server, false)
	if err != nil || !bytes.Equal(again, got) {
		t.Errorf("merging twice added it twice:\n%s", again)
	}
	// Ours already on one event (an older matcher): that event is kept.
	partial := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"sh .claude/hooks/mergepace-usage.sh"}]}]}}`
	got, _ = mergeUsageSettings([]byte(partial), true, server, true)
	if n := strings.Count(string(got), "mergepace-usage.sh"); n != 3 {
		t.Errorf("partial: the hook runs %d times, want 3\n%s", n, got)
	}
	for name, bad := range map[string]string{
		"not JSON":      `{"hooks": `,
		"a list":        `[1, 2]`,
		"two objects":   `{} {}`,
		"env a string":  `{"env": "x"}`,
		"hooks a list":  `{"hooks": []}`,
		"event a thing": `{"hooks": {"Stop": {"x": 1}}}`,
	} {
		_, err := mergeUsageSettings([]byte(bad), true, server, true)
		var stop *changeStop
		if !errors.As(err, &stop) || !strings.Contains(stop.Why, usageSettingsPath) || !strings.Contains(stop.Why, "by hand") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got, err := mergeUsageSettings([]byte("  \n"), true, server, true); err != nil || string(got) != usageSettingsFor(server, true) {
		t.Errorf("empty file: %v %s", err, got)
	}
}

// The usage report's change: the hook and merged settings on the branch,
// with no secret in any file (option A's key stays a network secret).
func TestUsageReportChange(t *testing.T) {
	t.Parallel()
	f := newFakeChanges(map[string]string{usageSettingsPath: `{"model":"opus"}`})
	s := changeServer(f)
	got, err := s.openRepoChange(context.Background(), "acme/app", usageReportChange("https://mp.acme.test", false, "octo"), "octo")
	if err != nil || got.Number == 0 {
		t.Fatalf("%+v %v", got, err)
	}
	if f.file("mergepace/usage-report", usageHookPath) != usageHookScript {
		t.Error("the hook isn't on the branch")
	}
	settings := f.file("mergepace/usage-report", usageSettingsPath)
	if !strings.Contains(settings, `"model": "opus"`) || !strings.Contains(settings, `"MERGEPACE_URL": "https://mp.acme.test"`) {
		t.Errorf("settings:\n%s", settings)
	}
	if strings.Contains(settings, "MERGEPACE_TOKEN") {
		t.Error("an access key went into a file")
	}
	// Invalid JSON on the default branch: nothing written, the reason.
	bad := newFakeChanges(map[string]string{usageSettingsPath: `{"hooks":`})
	_, err = changeServer(bad).openRepoChange(context.Background(), "acme/app", usageReportChange("", true, "octo"), "octo")
	if err == nil || !strings.Contains(err.Error(), "isn't valid JSON") || len(bad.written()) != 0 {
		t.Fatalf("invalid JSON: %v, %q", err, bad.written())
	}
}

// Expect asks about the branch before anything is written: an error stops
// the change with no write, for a new branch and for one with a pull request
// open.
func TestOpenRepoChangeExpectStopsBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	stop := &changeStop{"moved"}
	ch := testChange("hello")
	var got []string
	ch.Expect = func(head string, open bool) error {
		got = append(got, fmt.Sprintf("%q %v", head, open))
		return stop
	}
	f := newFakeChanges(map[string]string{})
	if _, err := changeServer(f).openRepoChange(context.Background(), "acme/app", ch, "octo"); err != stop || len(f.written()) != 0 {
		t.Fatalf("no branch: %v, writes %q", err, f.written())
	}
	// With a pull request open, Expect sees the branch's commit.
	if _, err := changeServer(f).openRepoChange(context.Background(), "acme/app", testChange("hello"), "octo"); err != nil {
		t.Fatal(err)
	}
	before := len(f.written())
	if _, err := changeServer(f).openRepoChange(context.Background(), "acme/app", ch, "octo"); err != stop || len(f.written()) != before {
		t.Fatalf("open: %v, writes %q", err, f.written())
	}
	if want := []string{`"" false`, `"c1" true`}; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("Expect saw %q, want %q", got, want)
	}
}
