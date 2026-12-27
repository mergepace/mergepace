package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// smokeSignInWait is how long mergepace smoke waits for the sign-in link to
// be opened and allowed.
const smokeSignInWait = 5 * time.Minute

// smokeStepError is a failed step of mergepace smoke: Step names it, and
// the message says what to do next.
type smokeStepError struct {
	Step string
	Msg  string
}

func (e *smokeStepError) Error() string { return e.Step + ": " + e.Msg }

func stepErr(step, format string, a ...any) error {
	return &smokeStepError{Step: step, Msg: fmt.Sprintf(format, a...)}
}

// smoker runs the reviewer approval-key check against a running server
// (#2975): the flow a reviewer run takes (start, start_info, approval_key,
// approve_pr, can_merge), through the same connector sign-in any MCP client
// uses. It changes nothing on the server but a Test start, an approval of
// the test pull request's head and a sign-in it drops at the end.
type smoker struct {
	server *url.URL
	key    string // the server-wide access key, for the launcher's Test only
	repo   string
	pr     int
	launch string // launcher ID; "" finds the repository's reviewer launcher
	client *http.Client
	out    io.Writer
	wait   time.Duration
	// listen opens the loopback address the sign-in sends the person back
	// to; tests swap it.
	listen func() (net.Listener, error)

	token string // the connector sign-in's access token
}

// line prints one line for a step that went well.
func (m *smoker) ok(step, format string, a ...any) {
	fmt.Fprintf(m.out, "ok    %s: %s\n", step, fmt.Sprintf(format, a...))
}

func runSmoke(args []string) (int, error) {
	fs := flag.NewFlagSet("smoke", flag.ExitOnError)
	repo := fs.String("repo", os.Getenv("MERGEPACE_REPO"), "the test repository, as owner/name")
	pr := fs.Int("pr", 0, "the number of an open test pull request in it")
	launch := fs.String("launcher", "", "the test launcher's ID (default: the repository's only reviewer launcher)")
	_ = fs.Parse(args)
	if err := noExtraArgs(fs); err != nil {
		return 2, err
	}
	name, err := repoName(*repo)
	if err != nil {
		return 2, err
	}
	if *pr <= 0 {
		return 2, errors.New("say which open test pull request to approve with --pr 12.")
	}
	u, err := serverURL()
	if err != nil {
		return 2, err
	}
	key := strings.TrimSpace(os.Getenv("MERGEPACE_TOKEN"))
	if key == "" {
		return 2, errors.New("set MERGEPACE_TOKEN to the server-wide access key (it starts the test run).")
	}
	m := &smoker{server: u, key: key, repo: name, pr: *pr, launch: strings.TrimSpace(*launch),
		client: &http.Client{Timeout: time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		out:    stdout, wait: smokeSignInWait,
		listen: func() (net.Listener, error) { return net.Listen("tcp", "127.0.0.1:0") }}
	if err := m.run(context.Background()); err != nil {
		var se *smokeStepError
		if errors.As(err, &se) {
			fmt.Fprintf(m.out, "FAIL  %s: %s\n", se.Step, se.Msg)
			return 1, nil
		}
		return 1, err
	}
	fmt.Fprintln(m.out, "Smoke test passed: the reviewer approval key works.")
	return 0, nil
}

func (m *smoker) run(ctx context.Context) error {
	if err := m.signIn(ctx); err != nil {
		return err
	}
	// Whatever happens next, the sign-in is only in memory: dropping it is
	// the cleanup. The Test start ends by itself (a start answers once and
	// its key lives only StartInfoWindow).
	defer func() { m.token = "" }()
	launcherID, err := m.findLauncher(ctx)
	if err != nil {
		return err
	}
	startID, err := m.startReviewer(ctx, launcherID)
	if err != nil {
		return err
	}
	approvalKey, err := m.startInfo(ctx, startID)
	if err != nil {
		return err
	}
	head, before, err := m.canMerge(ctx, "", "can_merge before")
	if err != nil {
		return err
	}
	if err := m.approve(ctx, approvalKey, head); err != nil {
		return err
	}
	return m.counted(ctx, approvalKey, before)
}

// ---- Sign-in (the connector's own: OAuth 2.1 with PKCE) -------------------

func (m *smoker) signIn(ctx context.Context) error {
	const step = "sign in"
	var meta struct {
		Issuer string `json:"issuer"`
		Auth   string `json:"authorization_endpoint"`
		Token  string `json:"token_endpoint"`
		Reg    string `json:"registration_endpoint"`
	}
	if err := m.getJSON(ctx, m.server.String()+"/.well-known/oauth-authorization-server", &meta); err != nil || meta.Auth == "" || meta.Token == "" || meta.Reg == "" {
		return stepErr(step, "the server's sign-in isn't set up (or MERGEPACE_URL is wrong). Turn on GitHub sign-in in the server's settings, then run this again.")
	}
	ln, err := m.listen()
	if err != nil {
		return stepErr(step, "couldn't open a local address to be sent back to: %v. Free a port and run this again.", err)
	}
	defer ln.Close()
	redirect := "http://" + ln.Addr().String() + "/callback"
	var reg struct {
		ClientID string `json:"client_id"`
	}
	if err := m.postJSON(ctx, meta.Reg, map[string]any{"redirect_uris": []string{redirect}, "client_name": "mergepace smoke",
		"token_endpoint_auth_method": "none"}, &reg); err != nil || reg.ClientID == "" {
		return stepErr(step, "the server wouldn't register this command as an app. Check that MERGEPACE_URL is the server's own address.")
	}
	verifier, state := randomString(48), randomString(24)
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{"response_type": {"code"}, "client_id": {reg.ClientID}, "redirect_uri": {redirect}, "state": {state},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
		"resource": {m.server.String() + "/mcp"}}
	link := meta.Auth + "?" + q.Encode()

	got := make(chan url.Values, 1)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/callback" || r.URL.Query().Get("state") != state {
			http.Error(w, "Not the sign-in this command started.", http.StatusBadRequest)
			return
		}
		select {
		case got <- r.URL.Query():
		default:
		}
		fmt.Fprintln(w, "Signed in. You can close this tab and go back to the terminal.")
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	fmt.Fprintf(m.out, "Open this link, sign in as the account the test launcher runs as, and press Allow:\n%s\n", link)
	var cb url.Values
	select {
	case cb = <-got:
	case <-time.After(m.wait):
		return stepErr(step, "the link wasn't opened and allowed in time. Run this again and open the link it prints.")
	case <-ctx.Done():
		return stepErr(step, "stopped.")
	}
	if e := cb.Get("error"); e != "" || cb.Get("code") == "" {
		return stepErr(step, "the sign-in was cancelled or refused. Run this again and press Allow.")
	}
	var tok struct {
		Access string `json:"access_token"`
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {cb.Get("code")}, "client_id": {reg.ClientID},
		"redirect_uri": {redirect}, "code_verifier": {verifier}, "resource": {m.server.String() + "/mcp"}}
	if err := m.postForm(ctx, meta.Token, form, &tok); err != nil || tok.Access == "" {
		return stepErr(step, "the server wouldn't give a sign-in for that approval. Run this again.")
	}
	m.token = tok.Access
	m.ok(step, "signed in through the connector's sign-in")
	return nil
}

// ---- The steps ------------------------------------------------------------

func (m *smoker) findLauncher(ctx context.Context) (string, error) {
	const step = "launcher"
	var ans struct {
		Launchers []struct {
			ID     string   `json:"id"`
			Roles  []string `json:"roles"`
			RunsAs string   `json:"runs_as"`
			Paused bool     `json:"paused"`
			Broken string   `json:"broken"`
		} `json:"launchers"`
	}
	if err := m.keyJSON(ctx, http.MethodGet, "/api/v1/launchers?repo="+url.QueryEscape(m.repo), nil, &ans); err != nil {
		return "", stepErr(step, "%v", err)
	}
	var found []string
	for _, l := range ans.Launchers {
		if m.launch != "" && l.ID != m.launch {
			continue
		}
		reviewer := false
		for _, r := range l.Roles {
			reviewer = reviewer || r == "reviewer"
		}
		if !reviewer || l.RunsAs == "" || l.Paused || l.Broken != "" {
			if m.launch != "" {
				return "", stepErr(step, "connection %s must start reviewers, be switched on, and run as an account (its runs_as). Fix it on the repository's Agents page.", l.ID)
			}
			continue
		}
		found = append(found, l.ID)
	}
	switch {
	case len(found) == 1:
		m.ok(step, "%s", found[0])
		return found[0], nil
	case len(found) == 0 && m.launch != "":
		return "", stepErr(step, "%s has no connection %s. See its Agents page for the IDs.", m.repo, m.launch)
	case len(found) == 0:
		return "", stepErr(step, "%s has no reviewer connection that runs as an account. Add a test connection on its Agents page (webhook, run as the account you sign in with).", m.repo)
	}
	return "", stepErr(step, "%s has %d reviewer connections. Name the test one with --launcher <id>.", m.repo, len(found))
}

func (m *smoker) startReviewer(ctx context.Context, launcherID string) (string, error) {
	const step = "start"
	var ans struct {
		StartID string `json:"start_id"`
		Result  string `json:"result"`
		Detail  string `json:"detail"`
	}
	if err := m.keyJSON(ctx, http.MethodPost, "/api/v1/launchers/"+url.PathEscape(launcherID)+"/test",
		map[string]string{"repo": m.repo, "role": "reviewer"}, &ans); err != nil {
		return "", stepErr(step, "%v", err)
	}
	if ans.StartID == "" || ans.Result == "failed" {
		return "", stepErr(step, "the connection refused the test start (%s). Press Test on its Agents page to see why.", plain(ans.Detail))
	}
	m.ok(step, "reviewer start %s through connection %s", ans.StartID, launcherID)
	return ans.StartID, nil
}

// startInfo asks start_info for the start through the connector and
// returns the approval key it gives (a secret: never printed).
func (m *smoker) startInfo(ctx context.Context, startID string) (string, error) {
	const step = "approval key"
	var ans struct {
		Role        string `json:"role"`
		ApprovalKey string `json:"approval_key"`
	}
	if err := m.tool(ctx, "start_info", map[string]any{"start_id": startID, "repo": m.repo}, &ans); err != nil {
		return "", stepErr(step, "start_info failed: %v", err)
	}
	if ans.ApprovalKey == "" {
		return "", stepErr(step, "start_info gave no approval_key. Signed in as the account the launcher runs as? Does the server keep keys (database, MERGEPACE_TOKEN_KEY)? Reviewer runs get no key either.")
	}
	m.ok(step, "start_info gave an approval key for %s", startID)
	return ans.ApprovalKey, nil
}

// canMerge asks can_merge about the test pull request, with key when set.
// It returns the head and the "needs" sentence ("" when it may merge).
func (m *smoker) canMerge(ctx context.Context, key, step string) (head, needs string, err error) {
	args := map[string]any{"repo": m.repo, "pr": m.pr}
	if key != "" {
		args["key"] = key
	}
	var ans struct {
		Head    string `json:"head"`
		Allowed bool   `json:"allowed"`
		Needs   string `json:"needs"`
	}
	if err := m.tool(ctx, "can_merge", args, &ans); err != nil {
		return "", "", stepErr(step, "%v. Is #%d an open pull request in %s?", err, m.pr, m.repo)
	}
	if ans.Head == "" {
		return "", "", stepErr(step, "can_merge named no commit for #%d.", m.pr)
	}
	if ans.Allowed {
		return ans.Head, "", nil
	}
	if ans.Needs == draftNeeds {
		return "", "", stepErr(step, "#%d is a draft: mark it ready for review, or pick another pull request.", m.pr)
	}
	return ans.Head, ans.Needs, nil
}

// draftNeeds is can_merge's answer for a draft pull request (the sentence
// internal/mergerule gives).
const draftNeeds = "Mark the pull request ready for review."

func (m *smoker) approve(ctx context.Context, key, head string) error {
	const step = "approve"
	var ans struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	args := map[string]any{"repo": m.repo, "agent": "smoke-" + randomString(6), "pr": m.pr, "head": head, "key": key}
	if err := m.tool(ctx, "approve_pr", args, &ans); err != nil {
		return stepErr(step, "approve_pr failed: %v", err)
	}
	if ans.Status != "approved" {
		return stepErr(step, "approve_pr answered %q, not approved: %s", plain(ans.Status), plain(ans.Message))
	}
	m.ok(step, "approved #%d at %.7s with the approval key", m.pr, head)
	return nil
}

// counted checks that can_merge counts the approval: it now allows the
// merge, or no longer asks for what it asked for before.
func (m *smoker) counted(ctx context.Context, key, before string) error {
	const step = "can_merge"
	_, after, err := m.canMerge(ctx, key, step)
	if err != nil {
		return err
	}
	switch {
	case before == "" && after == "":
		return stepErr(step, "the rules already let #%d merge without a reviewer, so this can't show the approval counts. Use a test pull request the rules hold for a reviewer agent.", m.pr)
	case after != "" && after == before:
		return stepErr(step, "can_merge still says: %s The approval wasn't counted.", plain(after))
	}
	m.ok(step, "can_merge counts the approval")
	return nil
}

// ---- Calls ----------------------------------------------------------------

// tool calls an MCP tool as the signed-in connector session and reads its
// JSON answer into out.
func (m *smoker) tool(ctx context.Context, name string, args map[string]any, out any) error {
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": args}})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, m.server.String()+"/mcp", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-11-25")
	req.Header.Set("Authorization", "Bearer "+m.token)
	resp, err := m.client.Do(req)
	if err != nil {
		return errors.New("couldn't reach the server")
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized {
		return errors.New("the server refused the sign-in; run this again")
	}
	var rpc struct {
		Result struct {
			IsError           bool            `json:"isError"`
			StructuredContent json.RawMessage `json:"structuredContent"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(b, &rpc); err != nil {
		return fmt.Errorf("the server answered %d", resp.StatusCode)
	}
	if rpc.Error != nil {
		return errors.New(plain(rpc.Error.Message))
	}
	if rpc.Result.IsError {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(rpc.Result.StructuredContent, &e)
		return errors.New(plain(e.Error))
	}
	if err := json.Unmarshal(rpc.Result.StructuredContent, out); err != nil {
		return errors.New("its answer couldn't be read")
	}
	return nil
}

// keyJSON calls the server's API with the server-wide access key.
func (m *smoker) keyJSON(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequestWithContext(ctx, method, m.server.String()+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+m.key)
	resp, err := m.client.Do(req)
	if err != nil {
		return errors.New("couldn't reach the server")
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return serverError(b, resp.StatusCode)
	}
	if err := json.Unmarshal(b, out); err != nil {
		return errors.New("the server's answer couldn't be read")
	}
	return nil
}

func (m *smoker) getJSON(ctx context.Context, target string, out any) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	return m.doJSON(req, out)
}

func (m *smoker) postJSON(ctx context.Context, target string, body, out any) error {
	b, _ := json.Marshal(body)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	return m.doJSON(req, out)
}

func (m *smoker) postForm(ctx context.Context, target string, form url.Values, out any) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return m.doJSON(req, out)
}

func (m *smoker) doJSON(req *http.Request, out any) error {
	resp, err := m.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("answered %d", resp.StatusCode)
	}
	return json.Unmarshal(b, out)
}

func randomString(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)[:n]
}
