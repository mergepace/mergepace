package main

// mergepace work --once in a CI job (#565). Design: docs/design/launch,
// "CI jobs sign in to Mergepace without a key". With no local
// `mergepace login`, the job signs in with its CI identity token: it asks
// the CI for one whose audience is this Mergepace server (MERGEPACE_URL)
// and trades it at POST /api/v1/ci-login for a start key for the one start
// that started the job. CI systems without identity tokens fall back to a
// repository key saved as a CI secret (MERGEPACE_TOKEN). Neither the
// identity token nor the key is ever printed, logged or put in an error.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/integration"
)

// idTokenSource asks one CI system for the job's identity token. Each CI
// with identity tokens is one entry in idTokenSources; GitLab CI comes
// next (design, build step 9).
type idTokenSource struct {
	// name is the CI's name, for messages.
	name string
	// env are the variables the CI sets for it; none of them reaches the
	// agent (agentEnv), so the agent can't ask for identity tokens.
	env []string
	// ok says whether this job can get an identity token here.
	ok func() bool
	// get returns an identity token for audience.
	get func(ctx context.Context, client *http.Client, audience string) (string, error)
}

// idTokenSources are the CIs whose identity tokens work sends, in order.
var idTokenSources = []idTokenSource{
	{
		// GitHub Actions, with `permissions: id-token: write` on the job.
		name: "GitHub Actions",
		env:  []string{"ACTIONS_ID_TOKEN_REQUEST_URL", "ACTIONS_ID_TOKEN_REQUEST_TOKEN"},
		ok: func() bool {
			return os.Getenv("ACTIONS_ID_TOKEN_REQUEST_URL") != "" && os.Getenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN") != ""
		},
		get: actionsIDToken,
	},
}

// ciTokenEnv are all the variables identity token sources read.
func ciTokenEnv() []string {
	var out []string
	for _, s := range idTokenSources {
		out = append(out, s.env...)
	}
	return out
}

// actionsIDToken asks the GitHub Actions runner for the job's identity
// token with audience.
func actionsIDToken(ctx context.Context, client *http.Client, audience string) (string, error) {
	u, err := url.Parse(os.Getenv("ACTIONS_ID_TOKEN_REQUEST_URL"))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", errors.New("ACTIONS_ID_TOKEN_REQUEST_URL isn't an address; check the job has `permissions: id-token: write`")
	}
	q := u.Query()
	q.Set("audience", audience)
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", errors.New("couldn't ask the runner for an identity token")
	}
	req.Header.Set("Authorization", "bearer "+os.Getenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN"))
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", errors.New("couldn't reach the runner for an identity token; try the job again")
	}
	defer resp.Body.Close()
	var got struct {
		Value string `json:"value"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&got)
	if resp.StatusCode != http.StatusOK || got.Value == "" {
		return "", fmt.Errorf("the runner gave no identity token (it answered %d); check the job has `permissions: id-token: write`", resp.StatusCode)
	}
	return got.Value, nil
}

// ciStart is a start key from POST /api/v1/ci-login.
type ciStart struct {
	Token   string `json:"token"`
	StartID string `json:"start_id"`
	Repo    string `json:"repo"`
	Role    string `json:"role"`
	Tier    string `json:"tier"`
	// Rule and PR: why the start was made (start_info's why.rule and
	// why.pr), so it goes the right way when start_info can't answer; ""
	// and 0 from a server that doesn't say.
	Rule string `json:"rule"`
	PR   int    `json:"pr"`
}

// ciSleep waits for a busy server; tests swap it.
var ciSleep = sleepCtx

// ciLogin trades the identity token for a start key at server. A busy
// server (429 or 503 with Retry-After) is asked once more after the wait
// it names, when that fits in ctx.
func ciLogin(ctx context.Context, client *http.Client, server *url.URL, idToken string) (ciStart, error) {
	b, _ := json.Marshal(map[string]string{"token": idToken})
	for try := 0; ; try++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.String()+"/api/v1/ci-login", bytes.NewReader(b))
		if err != nil {
			return ciStart{}, errors.New("couldn't sign in to Mergepace; check MERGEPACE_URL")
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return ciStart{}, fmt.Errorf("couldn't reach Mergepace at %s; check MERGEPACE_URL and that the server is running", shown(server))
		}
		var got struct {
			ciStart
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&got)
		resp.Body.Close()
		if wait, ok := busyWait(resp); ok && try == 0 && fitsIn(ctx, wait) {
			if !ciSleep(ctx, wait) {
				return ciStart{}, errors.New("signing in with the CI identity token: Mergepace was busy and the time to sign in ran out; try the job again")
			}
			continue
		}
		if resp.StatusCode != http.StatusOK {
			msg := serverText(got.Error)
			if msg == "" {
				msg = fmt.Sprintf("Mergepace answered %d; check MERGEPACE_URL is the server's address.", resp.StatusCode)
			}
			return ciStart{}, errors.New("signing in with the CI identity token: " + msg)
		}
		if got.Token == "" || got.StartID == "" || !validRepoName(got.Repo) || !(workerRole(got.Role) || got.Role == recoveryRole) {
			return ciStart{}, fmt.Errorf("Mergepace at %s gave no usable start key; check MERGEPACE_URL", shown(server))
		}
		return got.ciStart, nil
	}
}

// busyWait is the wait a 429 or 503 answer asks for (integration.RetryAfter);
// ok is false for any other answer, one without a wait that can be read, or
// one that asks for more than an hour.
func busyWait(resp *http.Response) (time.Duration, bool) {
	if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode != http.StatusServiceUnavailable {
		return 0, false
	}
	d, ok := integration.RetryAfter(resp.Header, time.Now())
	if !ok || d > time.Hour {
		return 0, false
	}
	return d, true
}

// fitsIn says whether waiting d still leaves ctx time for another try.
func fitsIn(ctx context.Context, d time.Duration) bool {
	end, ok := ctx.Deadline()
	return !ok || time.Until(end) > d+time.Second
}

// ciServer is MERGEPACE_URL for CI sign-in: without any user:password@
// (it would go into the identity token's audience and every request), and
// https:// unless the server is on this machine.
func ciServer() (*url.URL, error) {
	u, err := serverURL()
	if err != nil {
		return nil, err
	}
	c := *u
	c.User = nil
	if c.Scheme != "https" && !auth.ThisMachine(c.Hostname()) {
		return nil, fmt.Errorf("MERGEPACE_URL is %s: a CI job sends its key to Mergepace, so use the server's https:// address", shown(&c))
	}
	return &c, nil
}

func validRepoName(s string) bool {
	owner, name, ok := strings.Cut(s, "/")
	return ok && validRepoPart(owner, true) && validRepoPart(name, false)
}

// validRepoPart is GitHub's own spelling: letters, digits, "-", "_" and "."
// (an owner has no "." and neither starts nor ends with "-", but may have "_",
// as Enterprise Managed Users logins do, e.g. name_corp; a name isn't "." or
// ".."). Checked here so a bad name fails before anything runs.
func validRepoPart(p string, owner bool) bool {
	if p == "" || len(p) > 100 || p == "." || p == ".." {
		return false
	}
	for _, r := range p {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
		case !owner && r == '.':
		default:
			return false
		}
	}
	return !owner || (p[0] != '-' && p[len(p)-1] != '-' && len(p) <= 39)
}

// errNoCICredentials: neither a local login nor anything a CI job signs in
// with. Its text says what to set.
var errNoCICredentials = errors.New("no worker is signed in here and there is nothing to sign in with. " +
	"On your own computer, run mergepace login. In GitHub Actions, give the job `permissions: id-token: write` and set MERGEPACE_URL to the server's address. " +
	"In a CI without identity tokens, set MERGEPACE_URL and MERGEPACE_TOKEN (a key for one repository, saved as a CI secret) and run with --role and --repo")

// ciRun runs one start in a CI job with no local login (--once): with the
// job's identity token when the CI gives one, otherwise with the key in
// MERGEPACE_TOKEN. w has the agent and tiers; its key is filled in here.
func (w *workCmd) ciRun(ctx context.Context, role, repo string) error {
	server, err := ciServer()
	if err != nil {
		if os.Getenv("MERGEPACE_TOKEN") == "" && !anyIDTokenSource() {
			return errNoCICredentials
		}
		return err
	}
	for _, src := range idTokenSources {
		if !src.ok() {
			continue
		}
		tctx, cancel := context.WithTimeout(ctx, time.Minute)
		idToken, err := src.get(tctx, w.client, server.String())
		if err == nil {
			var sk ciStart
			sk, err = ciLogin(tctx, w.client, server, idToken)
			cancel()
			if err != nil {
				return err
			}
			// The start key is made by now: on a mismatch it goes unused,
			// so it is ended at once rather than left until it expires.
			// A recovery start goes through a connection of any role (#171).
			if role != "" && role != sk.Role && sk.Role != recoveryRole {
				w.endUnused(ctx, server, sk.Token)
				return fmt.Errorf("this start is for a %s, not a %s, so its start key (start %s) went unused and was ended: drop --role or pass --role %s", sk.Role, role, sk.StartID, sk.Role)
			}
			if repo != "" && !strings.EqualFold(repo, sk.Repo) {
				w.endUnused(ctx, server, sk.Token)
				return fmt.Errorf("this start is for %s, not %s, so its start key (start %s) went unused and was ended: drop --repo or pass --repo %s", sk.Repo, repo, sk.StartID, sk.Repo)
			}
			w.key = workerKey{Server: server.String(), Role: sk.Role, Repos: []string{sk.Repo}}
			fmt.Fprintf(w.out, "Signed in with the %s identity token as a %s for %s (start %s).\n", src.name, sk.Role, sk.Repo, sk.StartID)
			tier := cmpOrStr(sk.Tier, "standard")
			if !slices.Contains(w.served(), tier) {
				fmt.Fprintf(w.out, "Warning: this start is for a %s agent, but this worker serves only %s, so it runs with the arguments of the nearest tier it serves. Serve %s in this job (--tiers or --%s) to run it as asked.\n",
					tier, strings.Join(w.served(), ", "), tier, tier)
			}
			// Mergepace made this start, so start_info knows why (a builder
			// for changes, ci_failing or conflict fixes that pull request
			// rather than taking new work); when it can't answer, the sign-in's
			// own rule and pull request say it. With no worker key here, the
			// start key ends itself when the run is over.
			why := startWhy{rule: sk.Rule, lookup: true, endSelf: true}
			if sk.PR > 0 {
				why.prs = []int{sk.PR}
			}
			return w.runStartWhy(ctx, sk.Repo, sk.Token, sk.StartID, tier, why)
		}
		cancel()
		return fmt.Errorf("%s: %w", src.name, err)
	}
	key := strings.TrimSpace(os.Getenv("MERGEPACE_TOKEN"))
	if key == "" {
		return errNoCICredentials
	}
	if !workerRole(role) {
		return errors.New("MERGEPACE_TOKEN serves one role: say which with " + roleFlags(workerRoles))
	}
	if strings.TrimSpace(repo) == "" {
		// An access key for one repository names it: no --repo needed.
		if keyRepo, ok := agenttoken.RepoOf(key); ok {
			repo = keyRepo
		}
	}
	if !validRepoName(repo) {
		return errors.New("say which repository MERGEPACE_TOKEN is for with --repo owner/name")
	}
	w.key = workerKey{Server: server.String(), Role: role, Repos: []string{repo}}
	fmt.Fprintf(w.out, "Working as a %s on %s with the key in MERGEPACE_TOKEN.\n", role, repo)
	return w.runStart(ctx, repo, key, newStartID(), nil, w.top())
}

// endUnused ends a CI start key this job won't use: the key ends itself
// (/api/v1/work/end), so its start doesn't look like a run going on until
// the key expires. A failure is left alone: the key still expires.
func (w *workCmd) endUnused(ctx context.Context, server *url.URL, token string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	w.key = workerKey{Server: server.String()}
	_, _ = w.call(ctx, "/api/v1/work/end", token, map[string]string{"token": token}, nil)
}

func anyIDTokenSource() bool {
	for _, s := range idTokenSources {
		if s.ok() {
			return true
		}
	}
	return false
}
