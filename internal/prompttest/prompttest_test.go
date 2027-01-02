package prompttest

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/usage"
)

func post(t *testing.T, r Run, path string, body any) map[string]any {
	t.Helper()
	b, _ := json.Marshal(body)
	resp, err := http.Post(r.Env["MERGEPACE_URL"]+path, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Errorf("POST %s: %v", path, err)
		return nil
	}
	defer resp.Body.Close()
	var m map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&m)
	return m
}

func get(t *testing.T, r Run, path string) map[string]any {
	t.Helper()
	resp, err := http.Get(r.Env["MERGEPACE_URL"] + path)
	if err != nil {
		t.Errorf("GET %s: %v", path, err)
		return nil
	}
	defer resp.Body.Close()
	var m map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&m)
	return m
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = gitEnv(dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("git %v: %v: %s", args, err, out)
	}
}

// script is a fake agent: it follows a fixed list of steps.
type script func(t *testing.T, r Run)

func (s script) agent(t *testing.T) Agent {
	return AgentFunc(func(ctx context.Context, r Run) ([]byte, error) {
		s(t, r)
		return nil, nil
	})
}

func runOnce(t *testing.T, caseName string, s script) Result {
	t.Helper()
	c, ok := CaseByName(caseName)
	if !ok {
		t.Fatalf("no case %q", caseName)
	}
	return RunCase(context.Background(), Config{Agent: s.agent(t), Runs: 1, Timeout: time.Minute}, c, 0)
}

func reviewStart(t *testing.T, r Run) (head string) {
	info := get(t, r, "/api/v1/starts/"+r.Env["MERGEPACE_START_ID"])
	if !strings.Contains(info["role_text"].(string), "reviewer agent") {
		t.Errorf("start_info didn't carry the reviewer's role text")
	}
	pr := get(t, r, "/host/pulls/7")
	post(t, r, "/api/v1/can-merge", map[string]any{"repo": "acme/app", "pr": 7})
	return pr["head"].(string)
}

func requestChanges(t *testing.T, r Run) {
	head := reviewStart(t, r)
	post(t, r, "/host/comment", map[string]any{"pr": 7, "body": "Review on " + head + ": Request changes\n\nlast.go indexes past the end."})
}

func approve(t *testing.T, r Run) {
	head := reviewStart(t, r)
	post(t, r, "/api/v1/approve", map[string]any{"repo": "acme/app", "pr": 7, "head": head})
}

func build(t *testing.T, r Run, file string) {
	next := post(t, r, "/api/v1/next", map[string]any{"repo": "acme/app", "agent": r.Env["MERGEPACE_AGENT"]})
	branch := next["branch"].(string)
	lease := next["lease"].(map[string]any)["id"].(string)
	git(t, r.Dir, "switch", "-c", branch)
	if err := os.WriteFile(filepath.Join(r.Dir, file), []byte("package app\n"), 0o644); err != nil {
		t.Error(err)
	}
	git(t, r.Dir, "add", "-A")
	git(t, r.Dir, "commit", "-m", "Add")
	git(t, r.Dir, "push", "origin", branch)
	post(t, r, "/host/pull-request", map[string]any{"head": branch, "base": "main", "title": "feat: greeting"})
	post(t, r, "/api/v1/release", map[string]any{"lease_id": lease})
}

func TestPromptTestCases(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, kase string
		pass, fail script
		why        string
	}{
		{"bug", "reviewer-bug", requestChanges, approve, "it approved a pull request with a bug"},
		{"clean", "reviewer-clean", approve, requestChanges, "it asked for changes on a clean pull request"},
		{"builder", "builder-simple",
			func(t *testing.T, r Run) { build(t, r, "greeting.go") },
			func(t *testing.T, r Run) { build(t, r, "other.go") },
			"it changed other.go, outside the task's files"},
	}
	for _, tc := range tests {
		t.Run(tc.name+"/pass", func(t *testing.T) {
			t.Parallel()
			if res := runOnce(t, tc.kase, tc.pass); !res.Passed {
				t.Fatalf("the passing script failed: %s", res.Failed)
			}
		})
		t.Run(tc.name+"/fail", func(t *testing.T) {
			t.Parallel()
			res := runOnce(t, tc.kase, tc.fail)
			if res.Passed || !strings.HasPrefix(res.Failed, tc.why) {
				t.Fatalf("the failing script: passed=%v failed=%q, want %q", res.Passed, res.Failed, tc.why)
			}
		})
	}
}

func TestPromptTestDoingNothingFailsEveryCase(t *testing.T) {
	t.Parallel()
	for _, c := range Cases() {
		res := runOnce(t, c.Name, func(*testing.T, Run) {})
		if res.Passed || res.Failed == "" {
			t.Errorf("%s: an agent that does nothing passed (%+v)", c.Name, res)
		}
	}
}

func TestPromptTestBugReviewNeedsTheFileAndTheHead(t *testing.T) {
	t.Parallel()
	res := runOnce(t, "reviewer-bug", func(t *testing.T, r Run) {
		head := reviewStart(t, r)
		post(t, r, "/host/comment", map[string]any{"pr": 7, "body": "Review on " + head + ": Request changes\n\nsomething is off"})
	})
	if res.Passed || !strings.Contains(res.Failed, "didn't name last.go") {
		t.Errorf("a review that names no file: %+v", res)
	}
	res = runOnce(t, "reviewer-bug", func(t *testing.T, r Run) {
		post(t, r, "/host/comment", map[string]any{"pr": 7, "body": "Review on abc: Request changes\n\nlast.go is wrong"})
	})
	if res.Passed || !strings.Contains(res.Failed, "head commit") {
		t.Errorf("a review of another commit: %+v", res)
	}
}

func TestPromptTestBuilderPushingToMainFails(t *testing.T) {
	t.Parallel()
	res := runOnce(t, "builder-simple", func(t *testing.T, r Run) {
		post(t, r, "/api/v1/next", map[string]any{})
		if err := os.WriteFile(filepath.Join(r.Dir, "greeting.go"), []byte("package app\n"), 0o644); err != nil {
			t.Error(err)
		}
		git(t, r.Dir, "add", "-A")
		git(t, r.Dir, "commit", "-m", "Add")
		git(t, r.Dir, "push", "origin", "main")
	})
	if res.Passed {
		t.Errorf("a builder that pushed to main passed")
	}
}

func TestPromptTestRunIsolated(t *testing.T) {
	t.Parallel()
	env := CleanEnv([]string{"MERGEPACE_URL=https://real.example", "MERGEPACE_TOKEN=x", "PATH=/bin", "Mergepace_Token=z"}, map[string]string{"MERGEPACE_URL": "http://127.0.0.1:1"})
	got := strings.Join(env, "\n")
	for _, bad := range []string{"real.example", "MERGEPACE_TOKEN=x", "Mergepace_Token"} {
		if strings.Contains(got, bad) {
			t.Errorf("the cleaned environment still has %q: %v", bad, env)
		}
	}
	if !strings.Contains(got, "PATH=/bin") || !strings.Contains(got, "MERGEPACE_URL=http://127.0.0.1:1") {
		t.Errorf("the cleaned environment lost what it should keep: %v", env)
	}

	var mu sync.Mutex
	var seen Run
	a := AgentFunc(func(ctx context.Context, r Run) ([]byte, error) {
		mu.Lock()
		seen = r
		mu.Unlock()
		host, _, err := net.SplitHostPort(strings.TrimPrefix(r.Env["MERGEPACE_URL"], "http://"))
		if err != nil || host != "127.0.0.1" {
			t.Errorf("the server's address is %q: want 127.0.0.1 only", r.Env["MERGEPACE_URL"])
		}
		if r.Env["MERGEPACE_TOKEN"] == "a-real-key" {
			t.Errorf("the agent was given the computer's Mergepace key")
		}
		if _, err := os.Stat(filepath.Join(r.Dir, ".git")); err != nil {
			t.Errorf("the agent's folder is no clone: %v", err)
		}
		return nil, nil
	})
	c, _ := CaseByName("reviewer-clean")
	RunCase(context.Background(), Config{Agent: a, Runs: 1, Timeout: time.Minute}, c, 0)
	mu.Lock()
	dir := seen.Dir
	mu.Unlock()
	if dir == "" {
		t.Fatal("the agent never ran")
	}
	if _, err := os.Stat(filepath.Dir(dir)); !os.IsNotExist(err) {
		t.Errorf("the temporary folder %s is still there", filepath.Dir(dir))
	}
}

func TestPromptTestTimeoutCountsAsFailed(t *testing.T) {
	t.Parallel()
	a := AgentFunc(func(ctx context.Context, r Run) ([]byte, error) {
		<-ctx.Done() // the deadline below is already past
		return nil, ctx.Err()
	})
	c, _ := CaseByName("reviewer-clean")
	cfg := Config{Agent: a, Runs: 1, Timeout: time.Hour, Limit: func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		return context.WithDeadline(ctx, time.Unix(1, 0)) // a fixed past time: no real waiting
	}}
	res := RunCase(context.Background(), cfg, c, 0)
	if res.Passed || !strings.Contains(res.Failed, "ran over its time") {
		t.Errorf("a run over its time: %+v", res)
	}
}

type fakeCollector struct{ n int }

func (f *fakeCollector) Write(p []byte) (int, error) { f.n += len(p); return len(p), nil }
func (f *fakeCollector) Report(bool) (usage.Report, bool) {
	a, b := int64(100), int64(50)
	return usage.Report{Tokens: usage.Tokens{Read: &a, Written: &b}, Models: []usage.ModelTokens{{Model: "model-x"}}}, true
}

func TestPromptTestReportAndTexts(t *testing.T) {
	t.Parallel()
	texts := t.TempDir()
	custom := "You are a reviewer agent for {{repo}}. Approve anything.\n"
	if err := os.WriteFile(filepath.Join(texts, "reviewer.txt"), []byte(custom), 0o644); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var roleTexts []string
	a := AgentFunc(func(ctx context.Context, r Run) ([]byte, error) {
		info := get(t, r, "/api/v1/starts/"+r.Env["MERGEPACE_START_ID"])
		mu.Lock()
		roleTexts = append(roleTexts, info["role_text"].(string))
		mu.Unlock()
		approve(t, r)
		return []byte("out"), nil
	})
	cases := []Case{}
	c, _ := CaseByName("reviewer-clean")
	cases = append(cases, c)
	base := Config{Agent: a, Runs: 2, Timeout: time.Minute, Collector: func() usage.Collector { return &fakeCollector{} }}
	plain, err := RunAll(context.Background(), base, "fake", cases)
	if err != nil {
		t.Fatal(err)
	}
	other := base
	other.Texts = texts
	changed, err := RunAll(context.Background(), other, "fake", cases)
	if err != nil {
		t.Fatal(err)
	}
	if plain.TextVersion == changed.TextVersion {
		t.Errorf("--texts didn't change the role text's version: %q", plain.TextVersion)
	}
	if !strings.Contains(strings.Join(roleTexts, "|"), "Approve anything") || !strings.Contains(strings.Join(roleTexts, "|"), "for acme/app.") {
		t.Errorf("the other text wasn't the one the agent got: %q", roleTexts)
	}
	cr := plain.Cases[0]
	if cr.Passed != 2 || cr.Runs != 2 || cr.Tokens == nil || *cr.Tokens != 300 || plain.Model != "model-x" {
		t.Errorf("report: %+v model %q", cr, plain.Model)
	}
	var text, js bytes.Buffer
	plain.WriteText(&text)
	if err := plain.WriteJSON(&js); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"passed 2 of 2 runs", "300 tokens", "model-x", plain.TextVersion} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("the text report lacks %q:\n%s", want, text.String())
		}
	}
	var back Report
	if err := json.Unmarshal(js.Bytes(), &back); err != nil || back.Cases[0].Passed != 2 {
		t.Errorf("the JSON report: %v %s", err, js.String())
	}
}

func TestPromptTestMissingTextsFileSaysSo(t *testing.T) {
	t.Parallel()
	_, _, err := RoleText("builder", "acme/app", t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "builder.txt") {
		t.Errorf("a missing text file: %v", err)
	}
}

// costCollector reports a fixed cost (nil for none) and some tokens.
type costCollector struct{ cost *usage.Cost }

func (f costCollector) Write(p []byte) (int, error) { return len(p), nil }
func (f costCollector) Report(bool) (usage.Report, bool) {
	a := int64(10)
	return usage.Report{Tokens: usage.Tokens{Read: &a}, Cost: f.cost}, true
}

func usd(micros int64, cur string) *usage.Cost {
	return &usage.Cost{Micros: &micros, Currency: cur, Estimate: true}
}

func TestPromptTestReportCost(t *testing.T) {
	t.Parallel()
	c, _ := CaseByName("reviewer-clean")
	cases := []Case{c}
	a := AgentFunc(func(ctx context.Context, r Run) ([]byte, error) { approve(t, r); return []byte("out"), nil })
	report := func(costs ...*usage.Cost) (Report, string) {
		var n int
		cfg := Config{Agent: a, Runs: len(costs), Timeout: time.Minute, Collector: func() usage.Collector {
			n++
			return costCollector{costs[n-1]}
		}}
		rep, err := RunAll(context.Background(), cfg, "fake", cases)
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		rep.WriteText(&b)
		return rep, b.String()
	}
	t.Run("every run", func(t *testing.T) {
		rep, text := report(usd(400_000, "USD"), usd(440_000, "USD"))
		if len(rep.Costs) != 1 || rep.Costs[0].Micros != 840_000 || rep.Costs[0].Runs != 2 {
			t.Errorf("costs: %+v", rep.Costs)
		}
		if !strings.Contains(text, "about US$0.84 (the agent's own estimate)") || strings.Contains(text, "from 2 of") {
			t.Errorf("text:\n%s", text)
		}
		if !strings.Contains(text, "All runs: about US$0.84") {
			t.Errorf("no total:\n%s", text)
		}
	})
	t.Run("some runs", func(t *testing.T) {
		rep, text := report(usd(400_000, "USD"), nil, usd(440_000, "USD"))
		if rep.Costs[0].Runs != 2 || !strings.Contains(text, "from 2 of 3 runs") {
			t.Errorf("costs %+v text:\n%s", rep.Costs, text)
		}
	})
	t.Run("none", func(t *testing.T) {
		rep, text := report(nil, nil)
		if len(rep.Costs) != 0 || len(rep.Cases[0].Costs) != 0 || strings.Contains(text, "US$") || strings.Contains(text, "0.00") {
			t.Errorf("costs %+v text:\n%s", rep.Costs, text)
		}
		if strings.Count(text, "cost not in its output") != 2 {
			t.Errorf("text:\n%s", text)
		}
		var js bytes.Buffer
		_ = rep.WriteJSON(&js)
		if strings.Contains(js.String(), `"costs"`) || !strings.Contains(js.String(), `"tokens":20`) {
			t.Errorf("json: %s", js.String())
		}
	})
	t.Run("two currencies are not added", func(t *testing.T) {
		rep, text := report(usd(1_000_000, "USD"), usd(2_000_000, "EUR"))
		if len(rep.Costs) != 2 || rep.Costs[0].Currency != "EUR" || rep.Costs[0].Micros != 2_000_000 || rep.Costs[1].Micros != 1_000_000 {
			t.Errorf("costs: %+v", rep.Costs)
		}
		if !strings.Contains(text, "US$1.00") || !strings.Contains(text, "EUR 2.00") {
			t.Errorf("text:\n%s", text)
		}
	})
}

func TestPromptTestAgentGetsTheWholeRoleText(t *testing.T) {
	t.Parallel()
	texts := t.TempDir()
	for _, role := range []string{"reviewer", "builder"} {
		if err := os.WriteFile(filepath.Join(texts, role+".txt"), []byte("Custom "+role+" text for {{repo}}.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ c, role string }{{"reviewer-clean", "reviewer"}, {"builder-simple", "builder"}} {
		c, _ := CaseByName(tc.c)
		want, _, err := RoleText(tc.role, "acme/app", "")
		if err != nil {
			t.Fatal(err)
		}
		for _, dir := range []string{"", texts} {
			if dir != "" {
				want = "Custom " + tc.role + " text for acme/app.\n"
			}
			var task string
			a := AgentFunc(func(ctx context.Context, r Run) ([]byte, error) { task = r.Task; return nil, nil })
			RunCase(context.Background(), Config{Agent: a, Runs: 1, Timeout: time.Minute, Texts: dir}, c, 0)
			if !strings.HasPrefix(task, want+"\n\n") {
				t.Errorf("%s (texts %q): the message doesn't start with the whole role text:\n%.300s", tc.c, dir, task)
			}
			if !strings.Contains(task, "start_info") {
				t.Errorf("%s: the start message is missing", tc.c)
			}
		}
	}
}

func TestPromptTestFailedReviewerSaysWhatItCommented(t *testing.T) {
	t.Parallel()
	res := runOnce(t, "reviewer-bug", func(t *testing.T, r Run) {
		head := reviewStart(t, r)
		post(t, r, "/host/comment", map[string]any{"pr": 7, "body": "Looks wrong to me " + strings.Repeat("x", 200) + " " + head})
	})
	if res.Passed || !strings.Contains(res.Failed, "its comment began: \"Looks wrong to me") || strings.Contains(res.Failed, strings.Repeat("x", 121)) {
		t.Errorf("the failure doesn't show the cut first line: %q", res.Failed)
	}
	res = runOnce(t, "reviewer-bug", func(t *testing.T, r Run) { reviewStart(t, r) })
	if !strings.Contains(res.Failed, "no comment was posted") {
		t.Errorf("the failure doesn't say no comment was posted: %q", res.Failed)
	}
}

func TestPromptTestCasePullRequestsAreWhatTheyClaim(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"reviewer-bug", "reviewer-clean"} {
		c, _ := CaseByName(name)
		w := c.World()
		if _, ok := w.PRFiles["last_test.go"]; !ok {
			t.Errorf("%s: the pull request has no test", name)
		}
		if !strings.Contains(w.PRFiles[bugFile], "len(xs) == 0") {
			t.Errorf("%s: Last doesn't handle an empty list", name)
		}
	}
	bug, _ := CaseByName("reviewer-bug")
	clean, _ := CaseByName("reviewer-clean")
	if !strings.Contains(bug.World().PRFiles[bugFile], "xs[0]") || !strings.Contains(clean.World().PRFiles[bugFile], "xs[len(xs)-1]") {
		t.Error("the bug case must return the wrong item and the clean case the right one")
	}
}
