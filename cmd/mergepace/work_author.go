package main

// Who an agent's commits say they are (#1904). An agent on a computer whose
// git has no name or email commits with an address git makes up from the
// account and the computer ("user@computer.local"): in a public repository
// the computer's own name is then in the history for good. For a run whose
// git has no email (or no name), the worker gives that run, through its
// environment only, the agent's name with "(Mergepace)" behind it and an
// address that belongs to nobody. A name or an email that is set, in git's
// files or in the environment, is never changed, and nothing is written to
// anyone's git settings. The address belongs to no account, as the made-up
// one did, so who may approve and whose statuses count stay the same.

import (
	"context"
	"os"
	"os/exec"
	"strings"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
)

// authorEmail is the address of a run's commits when git has none: it
// belongs to nobody (.invalid never resolves) and says nothing about a
// person or a computer.
const authorEmail = "agent@mergepace.invalid"

// authorName is the name a run's commits carry when git has none: the
// agent's own title, "Codex (Mergepace)"; "Agent (Mergepace)" for a command
// that isn't a known agent.
func authorName(a agentpkg.Adapter) string {
	if a == nil {
		return "Agent (Mergepace)"
	}
	return agentTitle(a) + " (Mergepace)"
}

// authorLine is said once when the worker starts, for a git with no email.
func authorLine(name string) string {
	return "git has no email on this computer, so its agents' commits say " + name + ". To use yours: git config --global user.email \"<your email>\""
}

// authorEnv is what a run whose environment is base (as the user it runs
// as) gets so its commits carry name and authorEmail: the author and
// committer variables that git has no value for, found by looking at the
// environment and at git's own settings from dir (the run's folder, "" for
// none). noEmail says git has no email at all for the run's commits. nil
// when git can't be asked: nothing is changed then.
func authorEnv(ctx context.Context, base []string, dir, name string) (env map[string]string, noEmail bool) {
	have, ok := gitIdentityConfig(ctx, base, dir)
	if !ok {
		return nil, false
	}
	get := func(k string) string {
		for i := len(base) - 1; i >= 0; i-- {
			if n, v, _ := strings.Cut(base[i], "="); n == k {
				return v
			}
		}
		return ""
	}
	env = map[string]string{}
	for _, who := range []string{"author", "committer"} {
		upper := strings.ToUpper(who)
		if get("GIT_"+upper+"_EMAIL") == "" && get("EMAIL") == "" && !have["user.email"] && !have[who+".email"] {
			env["GIT_"+upper+"_EMAIL"] = authorEmail
			noEmail = true
		}
		if get("GIT_"+upper+"_NAME") == "" && !have["user.name"] && !have[who+".name"] {
			env["GIT_"+upper+"_NAME"] = name
		}
	}
	return env, noEmail
}

// gitIdentityConfig says which of git's name and email settings hold a
// value (user., author. and committer.) for a git run with env in dir. It
// is false when git can't be asked (not installed, a broken file).
func gitIdentityConfig(ctx context.Context, env []string, dir string) (map[string]bool, bool) {
	cmd := exec.CommandContext(ctx, "git", "config", "--get-regexp", `^(user|author|committer)\.(name|email)$`)
	cmd.Env = env
	if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
		cmd.Dir = dir
	}
	out, err := cmd.Output()
	if ee, isExit := err.(*exec.ExitError); isExit && ee.ExitCode() == 1 {
		return map[string]bool{}, true // none is set
	}
	if err != nil {
		return nil, false
	}
	have := map[string]bool{}
	for _, l := range strings.Split(string(out), "\n") {
		if k, v, _ := strings.Cut(l, " "); k != "" && strings.TrimSpace(v) != "" {
			have[strings.ToLower(k)] = true
		}
	}
	return have, true
}

// withAuthor gives a run its commit identity: the variables authorEnv finds
// missing go into vars (the agent's environment) and into ctx's git
// environment (the worker's own git commands: --open-pr's commit). base is
// the environment the run would get without them.
func withAuthor(ctx context.Context, base []string, vars map[string]string, dir, name string) context.Context {
	env, _ := authorEnv(ctx, agentEnv(base, vars), dir, name)
	if len(env) == 0 {
		return ctx
	}
	merged := map[string]string{}
	for k, v := range gitEnvFrom(ctx) {
		merged[k] = v
	}
	for k, v := range env {
		vars[k] = v
		merged[k] = v
	}
	return withGitEnv(ctx, merged)
}

// authorStartLine is the line the worker says once, at its start, as the
// account it runs as (agents as separate users are not looked at here): ""
// when git has an email or can't be asked.
func authorStartLine(ctx context.Context, a agentpkg.Adapter) string {
	name := authorName(a)
	if _, noEmail := authorEnv(ctx, os.Environ(), "", name); noEmail {
		return authorLine(name)
	}
	return ""
}

// authorNameForArgv is the commit name for the agent whose command argv is
// (found by its program name, as runnerAdapterEnv does).
func authorNameForArgv(argv []string) string {
	for _, a := range agentpkg.All() {
		if c := a.Command(nil, ""); len(argv) > 0 && c[0] == argv[0] {
			return authorName(a)
		}
	}
	return authorName(nil)
}
