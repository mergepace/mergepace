package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// jsonNotFoundServer answers every address as Mergepace does one it
// doesn't know: a JSON 404.
func jsonNotFoundServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":"There's nothing at this address."}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// gitAccessServer answers POST /api/v1/work/git with answer, for key only,
// counting the calls.
func gitAccessServer(t *testing.T, key string, calls *atomic.Int32, answer func(repo string) (int, any)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls != nil {
			calls.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/work/git" {
			// As Mergepace's own 404 under /api/: JSON.
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"error": "There's nothing at this address."})
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(map[string]string{"error": "no"})
			return
		}
		var req struct{ Repo string }
		json.NewDecoder(r.Body).Decode(&req)
		code, body := answer(req.Repo)
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A run's git settings point git at the helper for the repository's host
// only, and only with a token over https; settings already in the
// environment are kept, and the GitHub CLI's variable follows the host.
func TestGitRunEnv(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "1")
	env := gitRunEnv(gitAccess{URL: "https://github.com/acme/app.git", Token: "ghs_x"}, "/usr/local/bin/mergepace")
	if env["GIT_CONFIG_COUNT"] != "3" || env["GIT_CONFIG_KEY_1"] != "credential.https://github.com.helper" || env["GIT_CONFIG_VALUE_1"] != "" ||
		env["GIT_CONFIG_KEY_2"] != "credential.https://github.com.helper" || env["GIT_CONFIG_VALUE_2"] != "!/usr/local/bin/mergepace git-credential" ||
		env["GIT_CONFIG_KEY_0"] != "" || env["GIT_TERMINAL_PROMPT"] != "0" || env["MERGEPACE_GIT_HOST"] != "github.com" {
		t.Fatalf("env %v", env)
	}
	// The run's token only pushes: the GitHub CLI never gets it, on
	// github.com or on GitHub Enterprise.
	ghe := gitRunEnv(gitAccess{URL: "https://git.corp.example/acme/app.git", Token: "ghs_y"}, "/bin/mergepace")
	if ghe["MERGEPACE_GIT_HOST"] != "git.corp.example" {
		t.Fatalf("enterprise env %v", ghe)
	}
	for _, e := range []map[string]string{env, ghe} {
		for k, v := range e {
			if strings.HasPrefix(k, "GH_") || strings.Contains(v, "ghs_") {
				t.Fatalf("%s=%s in the run's env", k, v)
			}
		}
	}
	for _, a := range []gitAccess{{URL: "https://github.com/acme/app.git"}, {URL: "http://git.example/acme/app.git", Token: "t"}, {URL: "git@github.com:acme/app.git", Token: "t"}} {
		if env := gitRunEnv(a, "/bin/mergepace"); env != nil {
			t.Fatalf("%+v: env %v, want none", a, env)
		}
	}
}

// The helper answers git's "get" for the run's repository host with a
// fresh token asked with the run's own key, and nothing else: another
// host, plain http, store or erase, or no run; those cost no call. The
// pre-flight's token is answered without a call.
func TestGitCredential(t *testing.T) {
	var calls atomic.Int32
	srv := gitAccessServer(t, "start-key", &calls, func(repo string) (int, any) {
		return http.StatusOK, map[string]string{"url": "https://github.com/acme/app.git", "token": "ghs_fresh"}
	})
	t.Setenv("MERGEPACE_URL", srv.URL)
	t.Setenv("MERGEPACE_TOKEN", "start-key")
	t.Setenv("MERGEPACE_REPO", "acme/app")
	t.Setenv("MERGEPACE_GIT_HOST", "github.com")
	t.Setenv("MERGEPACE_GIT_TOKEN", "")
	ask := func(args []string, in string) string {
		t.Helper()
		var out bytes.Buffer
		if err := runGitCredential(args, strings.NewReader(in), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := ask([]string{"get"}, "protocol=https\nhost=github.com\npath=acme/app.git\n"); got != "username=x-access-token\npassword=ghs_fresh\n" || calls.Load() != 1 {
		t.Fatalf("get: %q after %d calls", got, calls.Load())
	}
	for _, c := range []struct {
		args []string
		in   string
	}{
		{[]string{"get"}, "protocol=https\nhost=evil.example\n"},
		{[]string{"get"}, "protocol=http\nhost=github.com\n"},
		{[]string{"store"}, "protocol=https\nhost=github.com\npassword=x\n"},
		{[]string{"erase"}, "protocol=https\nhost=github.com\n"},
	} {
		if got := ask(c.args, c.in); got != "" {
			t.Fatalf("%v %q: answered %q, want nothing", c.args, c.in, got)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("%d calls to Mergepace, want only the first get's", calls.Load())
	}
	t.Setenv("MERGEPACE_GIT_TOKEN", "ghs_preflight")
	if got := ask([]string{"get"}, "protocol=https\nhost=github.com\n"); got != "username=x-access-token\npassword=ghs_preflight\n" || calls.Load() != 1 {
		t.Fatalf("pre-flight token: %q after %d calls", got, calls.Load())
	}
	t.Setenv("MERGEPACE_GIT_TOKEN", "")
	t.Setenv("MERGEPACE_TOKEN", "")
	if got := ask([]string{"get"}, "protocol=https\nhost=github.com\n"); got != "" {
		t.Fatalf("outside a run: %q", got)
	}
}

// gitRepoWithHead is a bare repository with one commit, so ls-remote has a
// HEAD to list.
func gitRepoWithHead(t *testing.T, dir string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	bare, work := filepath.Join(dir, "good.git"), filepath.Join(dir, "work")
	for _, args := range [][]string{
		{"init", "--quiet", "--bare", bare},
		{"clone", "--quiet", bare, work},
		{"-C", work, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "--quiet", "--allow-empty", "-m", "first"},
		{"-C", work, "push", "--quiet", "origin", "HEAD"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return bare
}

// Without a token from Mergepace the pre-flight checks only the --clone
// address the runs use (skipped as another user, or without --clone); an
// unreachable one is bad, with what to do; a passing failure to ask only
// warns; an older server (its JSON 404) isn't checked at all.
func TestGitPreflight(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	good := gitRepoWithHead(t, dir)
	srv := gitAccessServer(t, "worker-key", nil, func(repo string) (int, any) {
		switch repo {
		case "acme/busy":
			return http.StatusServiceUnavailable, map[string]string{"error": "Try again in a minute."}
		case "acme/refused":
			return http.StatusForbidden, map[string]string{"error": "This key isn't for that repository."}
		}
		return http.StatusOK, map[string]string{"url": "https://github.com/" + repo + ".git"}
	})
	ctx, c := context.Background(), serverClient()
	clone := filepath.Join(dir, "{repo}")
	// acme/good.git exists under dir as good.git: point {repo} there.
	if err := exec.Command("git", "-C", dir, "clone", "--quiet", "--bare", good, filepath.Join(dir, "acme", "good")).Run(); err != nil {
		t.Fatal(err)
	}
	res := gitPreflight(ctx, c, srv.URL, "worker-key", []string{"acme/good", "acme/missing", "acme/busy", "acme/refused"}, clone, false)
	if len(res.Bad) != 2 || !strings.HasPrefix(res.Bad["acme/missing"], "git can't reach") || !strings.Contains(res.Bad["acme/missing"], "check --clone") ||
		!strings.Contains(res.Bad["acme/refused"], "isn't for that repository") || len(res.Warn) != 1 || !strings.HasPrefix(res.Warn[0], "acme/busy") {
		t.Fatalf("result %+v", res)
	}
	if res := gitPreflight(ctx, c, srv.URL, "worker-key", []string{"acme/missing"}, "", false); len(res.Bad) != 0 {
		t.Fatalf("no --clone: %+v", res)
	}
	if res := gitPreflight(ctx, c, srv.URL, "worker-key", []string{"acme/missing"}, clone, true); len(res.Bad) != 0 {
		t.Fatalf("as another user: %+v", res)
	}
	old := jsonNotFoundServer(t) // an older server
	if res := gitPreflight(ctx, c, old.URL, "worker-key", []string{"acme/missing"}, clone, false); len(res.Bad) != 0 || len(res.Warn) != 0 {
		t.Fatalf("older server: %+v", res)
	}
}

// The worker's own clone runs with the run's git settings (here a URL
// rewrite only they carry), so it uses the run's access.
func TestStartDirClonesWithTheRunsGitEnv(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	good := gitRepoWithHead(t, dir)
	w := &workCmd{clone: "mpfake://host/{repo}", dir: filepath.Join(dir, "starts")}
	if _, err := w.startDir(context.Background(), "acme/app", "s-0000abcd"); err == nil {
		t.Fatal("cloned without the run's settings")
	}
	ctx := withGitEnv(context.Background(), map[string]string{
		"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "url." + good + ".insteadOf", "GIT_CONFIG_VALUE_0": "mpfake://host/acme/app",
	})
	d, err := w.startDir(ctx, "acme/app", "s-0000abce")
	if err != nil {
		t.Fatalf("clone with the run's settings: %v", err)
	}
	if out, err := exec.Command("git", "-C", d, "rev-parse", "HEAD").CombinedOutput(); err != nil {
		t.Fatalf("no clone: %v %s", err, out)
	}
}

// agent-run --git: the run's git access, asked with the start key sudo
// kept, reaches the agent's environment after what sudo kept, with what the
// helper needs to ask again; a refusal leaves the agent user's own sign-in.
func TestAgentRunGitEnv(t *testing.T) {
	t.Parallel()
	srv := gitAccessServer(t, "start-key", nil, func(repo string) (int, any) {
		if repo != "acme/app" {
			return http.StatusForbidden, map[string]string{"error": "This key isn't for that repository."}
		}
		return http.StatusOK, map[string]string{"url": "https://github.com/acme/app.git", "token": "ghs_run"}
	})
	var out bytes.Buffer
	git := runGitAccess(context.Background(), serverClient(), srv.URL, "start-key", "acme/app", map[string]string{}, &out)
	env := agentRunEnv([]string{"GH_TOKEN=own", "HOME=/home/a"}, "/p", "/f", "", "", git)
	last := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		last[k] = v
	}
	n, _ := strconv.Atoi(last["GIT_CONFIG_COUNT"])
	if last["GH_TOKEN"] != "own" || last["MERGEPACE_TOKEN"] != "start-key" || last["MERGEPACE_REPO"] != "acme/app" ||
		last["MERGEPACE_URL"] != srv.URL || !strings.HasSuffix(last["GIT_CONFIG_VALUE_"+strconv.Itoa(n-1)], " git-credential") || last["HOME"] != "/home/a" {
		t.Fatalf("env %q", env)
	}
	if strings.Contains(out.String(), "ghs_run") {
		t.Fatalf("token printed: %s", out.String())
	}
	out.Reset()
	if git := runGitAccess(context.Background(), serverClient(), srv.URL, "start-key", "acme/other", map[string]string{}, &out); git != nil || !strings.Contains(out.String(), "own git sign-in") {
		t.Fatalf("refused: %v %q", git, out.String())
	}
}

// With a token but handoff.open_pull_request off, the pre-flight says so
// (a person opens each pull request), and still serves the repository.
func TestGitPreflightSaysWhenNothingOpensPullRequests(t *testing.T) {
	t.Parallel()
	srv := gitAccessServer(t, "worker-key", nil, func(string) (int, any) {
		return http.StatusOK, map[string]any{"url": "https://127.0.0.1:1/acme/app.git", "token": "ghs_x", "note": "handoff.open_pull_request is off"}
	})
	res := gitPreflight(context.Background(), serverClient(), srv.URL, "worker-key", []string{"acme/app"}, "", false)
	if len(res.Warn) != 0 || len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "handoff.open_pull_request is off") {
		t.Fatalf("result %+v", res)
	}
}

// The hand-off line covers what push-only access can't do, with the
// release_claim fields the server takes for each (release_asks.go).
func TestHandOffLineCoversEveryFlow(t *testing.T) {
	for _, want := range []string{"mergepace release --lease <claim ID> --pushed-branch", "mergepace:fix-main", "the branch the task names", "--question", "--after #N"} {
		if !strings.Contains(handOffLine, want) {
			t.Errorf("hand-off line lacks %q", want)
		}
	}
}
