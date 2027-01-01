package main

// Git access for machine builders (#6510). A builder run gets its access to
// the git host from Mergepace (POST /api/v1/work/git) instead of a token
// someone makes and keeps on this computer: before it waits for work, the
// worker checks it can reach each repository (gitPreflight), and each
// builder run gets git settings, through its environment only, that ask
// `mergepace git-credential` for a token when git needs one. The helper asks
// Mergepace with the run's own start key, so git and --open-pr have a fresh
// token however long the run is, and nothing is written to the person's git
// settings or to disk. When the server gives no token (no GitHub App),
// nothing changes: the computer's own git sign-in is used.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// gitAccess is the answer of POST /api/v1/work/git.
type gitAccess struct {
	URL               string `json:"url"`
	Token             string `json:"token"`
	OpensPullRequests bool   `json:"opens_pull_requests"`
	Note              string `json:"note"`
}

// handOffLine ends a builder's start text when its run has Mergepace's
// access, which can push but never open a pull request or comment (#6510):
// the run hands its branch back and Mergepace opens the pull request. It
// comes after commandsLine, which says how the run calls Mergepace.
const handOffLine = "\n\nThis run's GitHub access can push branches but can't open pull requests, comment, or change issues and labels. Mergepace does the rest when you give the claim back with the claim ID from this text: for a task, push its branch and at once run mergepace release --lease <claim ID> --pushed-branch <that branch>, and Mergepace opens the pull request; for mergepace:fix-main, push to the branch the task names and give it back the same way; for a question, run mergepace release --lease <claim ID> --question \"<one line>\" instead of commenting; for an After: line, mergepace release --lease <claim ID> --after #N. Renew a long claim with mergepace renew --lease <claim ID>. When you fixed an open pull request (changes, ci_failing, conflict, checks), push to its branch and skip the comment. Don't wait for your claim to run out."

// commandsLine ends every worker run's start text (#6587): the run talks
// to Mergepace through the mergepace command, with its own start key, never
// through a Mergepace connector, which acts as the person whose agent setup
// runs it (Mergepace refuses a run's claims through it).
const commandsLine = "\n\nThis run's Mergepace tools are the mergepace command, which uses this run's own key (MERGEPACE_TOKEN; MERGEPACE_REPO and MERGEPACE_AGENT are set too): mergepace start-info, next, claim, add-files, renew, release, can-merge, report-checks and approve do what start_info, next_task, claim_task, add_files, renew_claim, release_claim, can_merge, report_checks and approve_pr do (mergepace <command> -h lists its options). Don't use a Mergepace connector or app: it acts as a person, so Mergepace refuses this run's work through it. A tool with no command here is left out."

// gitAccessWait bounds one ask for git access, and one pre-flight check.
const gitAccessWait = 30 * time.Second

// errNoGitEndpoint: the server is older than POST /api/v1/work/git (it
// answers 404; the endpoint's own refusals are 403), so it gives no git
// access and the computer's own sign-in is used unchecked.
var errNoGitEndpoint = errors.New("this Mergepace server gives no git access")

// fetchGitAccess asks server, with key (a worker key or a start key), for
// repo's git access: a token that can only push. The token is never
// printed or logged.
func fetchGitAccess(ctx context.Context, client *http.Client, server, key, repo string) (gitAccess, int, error) {
	ctx, cancel := context.WithTimeout(ctx, gitAccessWait)
	defer cancel()
	var a gitAccess
	code, err := postServer(ctx, client, server, "/api/v1/work/git", key, map[string]string{"repo": repo}, &a)
	if code == http.StatusNotFound {
		return gitAccess{}, code, errNoGitEndpoint
	}
	if err != nil {
		return gitAccess{}, code, err
	}
	return a, code, nil
}

// credentialContext is the scheme and host of a repository address, the
// part git matches credential settings on ("https://github.com"); "" when
// the address isn't https.
func credentialContext(repoURL string) string {
	u, err := url.Parse(repoURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return ""
	}
	return "https://" + u.Host
}

// gitRunEnv is the environment a builder run gets for a with Mergepace's
// token: git asks self's git-credential for that host alone (other
// credential helpers for it are left out, so a stale saved password can't
// answer first) and never prompts. The token can only push, so the GitHub
// CLI doesn't get it: the agent's own gh, if signed in, stays as it is.
// Settings already in the environment (GIT_CONFIG_COUNT) are kept, ours
// after them. Empty when a has no token: the computer's own sign-in is used.
func gitRunEnv(a gitAccess, self string) map[string]string {
	host := credentialContext(a.URL)
	if a.Token == "" || host == "" || self == "" {
		return nil
	}
	n, _ := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT"))
	n = max(n, 0)
	key := "credential." + host + ".helper"
	env := map[string]string{
		"GIT_CONFIG_COUNT":                      strconv.Itoa(n + 2),
		"GIT_CONFIG_KEY_" + strconv.Itoa(n):     key,
		"GIT_CONFIG_VALUE_" + strconv.Itoa(n):   "",
		"GIT_CONFIG_KEY_" + strconv.Itoa(n+1):   key,
		"GIT_CONFIG_VALUE_" + strconv.Itoa(n+1): "!" + shellQuote(self) + " git-credential",
		"GIT_TERMINAL_PROMPT":                   "0",
		"MERGEPACE_GIT_HOST":                    strings.TrimPrefix(host, "https://"),
	}
	return env
}

// runGitAccess gives vars (a builder run's environment) Mergepace's git
// access for repo, asked with the run's start key, and returns what it
// added (for the worker's own git commands, withGitEnv); the run's start
// text then ends with handOffLine. A refusal or an error leaves vars as
// they are (the computer's own sign-in is used), is written to out, and
// returns nil; an older server says nothing.
func runGitAccess(ctx context.Context, client *http.Client, server, startKey, repo string, vars map[string]string, out io.Writer) map[string]string {
	a, _, err := fetchGitAccess(ctx, client, server, startKey, repo)
	if errors.Is(err, errNoGitEndpoint) {
		return nil
	}
	if err != nil {
		fmt.Fprintf(out, "No git access from Mergepace for %s (%v); this run uses this computer's own git sign-in.\n", serverText(repo), err)
		return nil
	}
	self, _ := os.Executable()
	env := gitRunEnv(a, self)
	if env == nil {
		return nil
	}
	env["MERGEPACE_URL"], env["MERGEPACE_TOKEN"], env["MERGEPACE_REPO"] = server, startKey, repo
	for k, v := range env {
		vars[k] = v
	}
	return env
}

// runGitCredential is `mergepace git-credential`, the credential helper
// git runs inside a builder run (gitRunEnv): for "get" over https on the
// run's repository host (MERGEPACE_GIT_HOST) it prints a token: the one in
// MERGEPACE_GIT_TOKEN (the pre-flight's), or else a fresh one from
// Mergepace, asked with the run's start key. Anything else (store, erase,
// another host, plain http, no run) gets no answer and costs no call, so git
// goes on as it would without it.
func runGitCredential(args []string, in io.Reader, out io.Writer) error {
	if len(args) != 1 || args[0] != "get" {
		return nil
	}
	host := os.Getenv("MERGEPACE_GIT_HOST")
	asked := map[string]string{}
	sc := bufio.NewScanner(io.LimitReader(in, 64<<10))
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok {
			asked[k] = v
		}
	}
	if host == "" || asked["protocol"] != "https" || !strings.EqualFold(asked["host"], host) {
		return nil
	}
	tok := os.Getenv("MERGEPACE_GIT_TOKEN")
	if tok == "" {
		server, key, repo := os.Getenv("MERGEPACE_URL"), os.Getenv("MERGEPACE_TOKEN"), os.Getenv("MERGEPACE_REPO")
		if server == "" || key == "" || repo == "" {
			return nil
		}
		a, _, err := fetchGitAccess(context.Background(), serverClient(), server, key, repo)
		if err != nil {
			fmt.Fprintf(os.Stderr, "mergepace git-credential: %v\n", err)
			return nil
		}
		// Never for an address other than the repository's own host.
		if credentialContext(a.URL) != "https://"+host {
			return nil
		}
		tok = a.Token
	}
	if tok != "" {
		fmt.Fprintf(out, "username=x-access-token\npassword=%s\n", tok)
	}
	return nil
}

// preflightResult is what gitPreflight found.
type preflightResult struct {
	// Bad are the repositories a run couldn't reach, each with what to do.
	Bad map[string]string
	// Warn are those not checked because asking failed for now (Mergepace
	// or the git host busy): they are served, as before the check.
	Warn []string
	// Notes are what the server says of the access it gives, for one whose
	// pull requests nobody opens.
	Notes []string
}

// gitPreflight checks, before a builder waits for work, that a run could
// reach each of repos (`git ls-remote`): with Mergepace's token when it
// gives one; without one, only the --clone address (clone), with this
// computer's own sign-in, and only when the runs use it (not ownUnchecked,
// runs as another user whose sign-in this user can't try). Without a
// token or a clone address the run fetches the code itself, from an address
// this check can't know, so it isn't checked; nor is anything on a server
// older than the git access.
func gitPreflight(ctx context.Context, client *http.Client, server, workerKey string, repos []string, clone string, ownUnchecked bool) preflightResult {
	self, _ := os.Executable()
	res := preflightResult{Bad: map[string]string{}}
	for _, repo := range repos {
		a, code, err := fetchGitAccess(ctx, client, server, workerKey, repo)
		if errors.Is(err, errNoGitEndpoint) {
			return preflightResult{}
		}
		if err != nil {
			if code == 0 || code >= 500 {
				res.Warn = append(res.Warn, fmt.Sprintf("%s: %v", serverText(repo), err))
			} else {
				res.Bad[repo] = err.Error()
			}
			continue
		}
		addr, vars := a.URL, map[string]string{"GIT_TERMINAL_PROMPT": "0"}
		how := "check that the GitHub App can read and write its code"
		if a.Token != "" && !a.OpensPullRequests {
			res.Notes = append(res.Notes, fmt.Sprintf("%s: %s", serverText(repo), serverText(a.Note)))
		}
		if a.Token != "" {
			// The pre-flight's token goes to the helper through the
			// environment: no key reaches git.
			for k, v := range gitRunEnv(a, self) {
				vars[k] = v
			}
			vars["MERGEPACE_GIT_TOKEN"] = a.Token
		} else {
			if clone == "" || ownUnchecked {
				continue
			}
			addr = strings.ReplaceAll(clone, "{repo}", repo)
			how = "sign this computer's git in to it, or check --clone"
		}
		cctx, cancel := context.WithTimeout(ctx, gitAccessWait)
		cmd := exec.CommandContext(cctx, "git", "ls-remote", "--exit-code", "--", addr, "HEAD")
		cmd.Env = agentEnv(os.Environ(), vars)
		outb, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			res.Bad[repo] = fmt.Sprintf("git can't reach %s (%s): %s", serverText(addr), serverText(firstLine(string(outb))), how)
		}
	}
	return res
}

// firstLine is s's first non-empty line, trimmed.
func firstLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}

// gitEnvKey carries a run's git environment (runGitAccess) to the git
// commands the worker runs for it: the clone (startDir) and --open-pr.
type gitEnvKey struct{}

// withGitEnv is ctx carrying env, the run's git environment (nil: none).
func withGitEnv(ctx context.Context, env map[string]string) context.Context {
	if len(env) == 0 {
		return ctx
	}
	return context.WithValue(ctx, gitEnvKey{}, env)
}

// gitEnvFrom is the run's git environment in ctx; nil when the run has
// none. Git asks the helper for a fresh token itself.
func gitEnvFrom(ctx context.Context) map[string]string {
	env, _ := ctx.Value(gitEnvKey{}).(map[string]string)
	return env
}
