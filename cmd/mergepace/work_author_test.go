package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// cleanGitEnv is an environment with a home folder of its own and no git
// settings: nothing of the machine running the test reaches git.
func cleanGitEnv(t *testing.T, extra ...string) []string {
	t.Helper()
	home := t.TempDir()
	env := []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + filepath.Join(home, ".gitconfig")}
	return append(env, extra...)
}

func commitIdentity(t *testing.T, env []string, vars map[string]string, dir string) string {
	t.Helper()
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = agentEnv(env, vars)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("commit", "--quiet", "--allow-empty", "-m", "x")
	return run("log", "-1", "--format=%an <%ae> / %cn <%ce>")
}

func newRepo(t *testing.T, env []string) string {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.Command("git", "init", "--quiet")
	cmd.Dir, cmd.Env = dir, env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	return dir
}

func TestAuthorEnvNothingSet(t *testing.T) {
	t.Parallel()
	env := cleanGitEnv(t)
	dir := newRepo(t, env)
	vars := map[string]string{}
	ctx := withAuthor(context.Background(), env, vars, dir, "Codex (Mergepace)")
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		if vars[k] != authorEmail || gitEnvFrom(ctx)[k] != authorEmail {
			t.Fatalf("%s = %q in the run, %q for the worker's git", k, vars[k], gitEnvFrom(ctx)[k])
		}
	}
	// The variables are enough to commit without any git setting.
	got := commitIdentity(t, env, vars, dir)
	want := "Codex (Mergepace) <agent@mergepace.invalid> / Codex (Mergepace) <agent@mergepace.invalid>"
	if got != want {
		t.Fatalf("commit by %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", "config")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, ".git", "config")); strings.Contains(string(b), "user") {
		t.Fatalf("the run's git settings were written: %s", b)
	}
}

func TestAuthorEnvKeepsWhatIsSet(t *testing.T) {
	t.Parallel()
	// Name only, in git's own settings: only the email is added.
	env := cleanGitEnv(t)
	dir := newRepo(t, env)
	cmd := exec.Command("git", "config", "--global", "user.name", "Pat Jones")
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	got, noEmail := authorEnv(context.Background(), env, dir, "Codex (Mergepace)")
	if !noEmail || got["GIT_AUTHOR_EMAIL"] != authorEmail || got["GIT_AUTHOR_NAME"] != "" {
		t.Fatalf("name set, email missing: %v", got)
	}
	// Email only, in the environment: only the name is added.
	env = cleanGitEnv(t, "GIT_AUTHOR_EMAIL=me@example.com", "GIT_COMMITTER_EMAIL=me@example.com")
	got, noEmail = authorEnv(context.Background(), env, newRepo(t, env), "Codex (Mergepace)")
	if noEmail || got["GIT_AUTHOR_NAME"] != "Codex (Mergepace)" || got["GIT_AUTHOR_EMAIL"] != "" {
		t.Fatalf("email set, name missing: %v", got)
	}
	// Both set in the folder's own settings (a copy the agent made): nothing.
	env = cleanGitEnv(t)
	dir = newRepo(t, env)
	for _, kv := range [][2]string{{"user.name", "A"}, {"user.email", "a@example.com"}} {
		cmd := exec.Command("git", "config", kv[0], kv[1])
		cmd.Dir, cmd.Env = dir, env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	if got, noEmail = authorEnv(context.Background(), env, dir, "x"); len(got) != 0 || noEmail {
		t.Fatalf("all set: %v", got)
	}
	// The EMAIL variable counts as set, as git reads it.
	env = cleanGitEnv(t, "EMAIL=me@example.com")
	if got, _ = authorEnv(context.Background(), env, "", "x"); got["GIT_AUTHOR_EMAIL"] != "" {
		t.Fatalf("EMAIL set: %v", got)
	}
}

func TestAuthorStartLineAndNames(t *testing.T) {
	t.Parallel()
	if got := authorName(nil); got != "Agent (Mergepace)" {
		t.Fatal(got)
	}
	if got := authorNameForArgv([]string{"codex", "exec"}); got != "Codex (Mergepace)" {
		t.Fatal(got)
	}
	if l := authorLine("Codex (Mergepace)"); !strings.Contains(l, "git has no email on this computer, so its agents' commits say Codex (Mergepace). To use yours: git config --global user.email") {
		t.Fatal(l)
	}
}
