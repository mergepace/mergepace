package web

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/workerstate"
)

// worksSite is a site where octo may do perm in acme/app, and approve, which
// makes a setup code for an agent that does roles, uses it on a computer,
// and returns the code and what the page asks.
func worksSite(t *testing.T, perm string) (app *Server, site string, c *http.Client, ask func(roles ...string) (code, part string)) {
	t.Helper()
	srv, app, h, c, _, _ := routineSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	h.mu.Lock()
	h.octo = perm
	h.mu.Unlock()
	forgetPerms(app)
	return app, srv.URL, c, func(roles ...string) (string, string) {
		t.Helper()
		code := makeSetupCode(t, c, srv.URL, url.Values{"repo": {"acme/app"}, "role": roles, "agent": {"codex"}, "tier": {"standard"}})
		if st, out := post(t, srv.URL+"/api/v1/cli/setup", "", `{"code":"`+code+`","machine":"build-box-1"}`); st != http.StatusOK {
			t.Fatalf("use: %d %v", st, out)
		}
		_, part := get(t, c, srv.URL+"/cli/setup/part")
		return code, part
	}
}

func approveWith(t *testing.T, c *http.Client, site, code string, pulls ...string) int {
	t.Helper()
	resp, page := postSetupForm(t, c, site, site+"/cli/setup/approve", url.Values{"code": {code}, "do": {"approve"}, setupPullsField: pulls})
	if resp.StatusCode != http.StatusSeeOther {
		t.Logf("approve: %d\n%s", resp.StatusCode, page)
	}
	return resp.StatusCode
}

// Approving a computer that builds lets Mergepace open its pull requests in
// that repository alone, and says so before the button, with the one
// question its agent answers on the person's own account.
func TestApproveOpensItsPullRequests(t *testing.T) {
	t.Parallel()
	app, site, c, ask := worksSite(t, "admin")
	if app.handoffOpenOn("acme/app") {
		t.Fatal("on before anybody asked")
	}
	code, part := ask("builder")
	has(t, part, "Codex then answers one short question there, on your own account", "Mergepace will also open the pull requests for its finished work in acme/app",
		`<input type="hidden" name="open_pulls" value="acme/app">`)
	lacks(t, part, `type="checkbox" name="open_pulls"`)
	if got := approveWith(t, c, site, code, "acme/app", "acme/other"); got != http.StatusSeeOther {
		t.Fatalf("approve: %d", got)
	}
	st := app.Settings.For("acme/app")
	if !app.handoffOpenOn("acme/app") || !bool(st.OpenPulls) || st.UpdatedBy != "octo" {
		t.Fatalf("after Approve: %+v", st)
	}
	if app.handoffOpenOn("acme/other") {
		t.Fatal("a repository the computer doesn't serve was changed")
	}
	// On already: nothing more to say.
	_, part = ask("builder")
	lacks(t, part, "open_pulls", "open the pull requests")
}

// Only what the page named is turned on, and only for a computer that
// builds.
func TestApproveChangesOnlyWhatItSaid(t *testing.T) {
	t.Parallel()
	app, site, c, ask := worksSite(t, "admin")
	code, _ := ask("builder")
	if got := approveWith(t, c, site, code); got != http.StatusSeeOther || app.handoffOpenOn("acme/app") {
		t.Fatalf("approve %d turned on what the form didn't name", got)
	}
	code, part := ask("reviewer")
	lacks(t, part, "open_pulls")
	if got := approveWith(t, c, site, code, "acme/app"); got != http.StatusSeeOther || app.handoffOpenOn("acme/app") {
		t.Fatalf("approve %d turned it on for a reviewer", got)
	}
}

// Turned off on purpose: a box that isn't ticked, and it stays off unless
// it is.
func TestApproveAsksWhereItWasTurnedOff(t *testing.T) {
	t.Parallel()
	app, site, c, ask := worksSite(t, "admin")
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.OpenPullsOff = true }); err != nil {
		t.Fatal(err)
	}
	code, part := ask("builder")
	has(t, part, `<input type="checkbox" name="open_pulls" value="acme/app">`, "It is turned off there")
	lacks(t, part, "Mergepace will also open")
	if approveWith(t, c, site, code); app.handoffOpenOn("acme/app") {
		t.Fatal("turned on without a tick")
	}
	code, _ = ask("builder")
	if approveWith(t, c, site, code, "acme/app"); !app.handoffOpenOn("acme/app") || bool(app.Settings.For("acme/app").OpenPullsOff) {
		t.Fatal("the tick turned nothing on")
	}
}

// Somebody who may approve a computer and not change settings is told who
// can, and a form that names the repository anyway changes nothing.
func TestApproveWithoutAdminChangesNoSetting(t *testing.T) {
	t.Parallel()
	app, site, c, ask := worksSite(t, "write")
	code, part := ask("builder")
	has(t, part, "waits for a person to open the pull request, until an admin turns on")
	lacks(t, part, "open_pulls")
	if got := approveWith(t, c, site, code, "acme/app"); got != http.StatusSeeOther || app.handoffOpenOn("acme/app") {
		t.Fatalf("approve %d changed a setting without admin", got)
	}
}

// The Agents page and the last step say how the agent on the computer is,
// and "connected" only once it can work.
func TestAgentsPageSaysHowTheAgentIs(t *testing.T) {
	t.Parallel()
	app, site, c, ask := worksSite(t, "admin")
	code, _ := ask("builder")
	approveWith(t, c, site, code)
	// The computer gets its keys.
	app.setupCodes.mu.Lock()
	for _, v := range app.setupCodes.byCode {
		v.state = setupDone
	}
	app.setupCodes.mu.Unlock()

	wait := func(query, why string) (shown func() (page, step string), stop func()) {
		t.Helper()
		tok, _, err := listed(t, app)(app.Tokens.MakeWorker([]string{"acme/app"}, agenttoken.RoleBuilder, "octo", 1, app.Now()))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, site+"/api/v1/work/wait?tiers=standard&agent_name=codex&machine=build-box-1"+query, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set(workerstate.WhyHeader, workerstate.Why(why))
		done := make(chan bool)
		go func() {
			defer close(done)
			if resp, err := http.DefaultClient.Do(req); err == nil {
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
		}()
		waitUntil(t, "the wait", func() bool { return waitingNow(app) == 1 })
		return func() (string, string) {
				_, page := get(t, c, site+"/r/acme/app/agents?open=connections")
				_, step := getHX(t, c, site+"/r/acme/app/agents/seen?agent=codex&how=computer&since=0")
				return page, step
			}, func() {
				cancel()
				<-done
				waitUntil(t, "the wait's end", func() bool { return waitingNow(app) == 0 })
			}
	}

	shown, stop := wait("&agent_state=trying", "")
	page, step := shown()
	has(t, page, "Codex on build-box-1: octo", "Mergepace is trying Codex there once", "on the account it is signed in with")
	lacks(t, page, "Nothing is connected yet")
	has(t, step, "Codex on build-box-1: Mergepace is trying Codex there once", `hx-trigger="every 8s"`)
	lacks(t, step, "is connected.")
	stop()

	shown, stop = wait("&agent_state=failed&agent_next=300", `<b>Not inside a trusted directory</b>`)
	page, step = shown()
	has(t, page, "It can&#39;t work yet: Codex stopped", "&lt;b&gt;Not inside a trusted directory&lt;/b&gt;", "It is tried again")
	lacks(t, page, "Nothing is connected yet", "<b>Not inside")
	has(t, step, "Not inside a trusted directory", `hx-trigger="every 8s"`)
	lacks(t, step, "is connected.", "<b>")
	if app.WorkerKind().(workerKind).Available("acme/app", "builder", "standard") {
		t.Error("an agent that can't work counts as there")
	}
	stop()

	shown, stop = wait("&agent_state=not_signed_in", "")
	_, step = shown()
	has(t, step, "Agent not signed in", "On that computer, run codex login.")
	stop()

	shown, stop = wait("", "")
	page, step = shown()
	lacks(t, page, "Nothing is connected yet", "no work until")
	has(t, step, "Codex on build-box-1 is connected.")
	lacks(t, step, "hx-get")
	stop()
	// Once its wait ended the computer is listed only as one that left,
	// with how to start it again, and the step no longer says connected.
	page, step = shown()
	has(t, page, "Codex on build-box-1, last here", "Start it again on that computer with")
	lacks(t, step, "is connected.")
}

// waitingNow is how many computers wait for work on acme/app now, not
// counting those listed because they left.
func waitingNow(app *Server) int {
	n := 0
	for _, l := range app.waitingWorkers("acme/app") {
		if !l.Left {
			n++
		}
	}
	return n
}

// A wait of an agent that is being tried ends soon, so the next one says
// how it went.
func TestTryingWaitIsShort(t *testing.T) {
	t.Parallel()
	s := &Server{}
	if got := s.waitLengthOf(&waiter{agentState: workerstate.Trying}); got != tryingWait {
		t.Errorf("trying: %s", got)
	}
	if got := s.waitLengthOf(&waiter{agentState: workerstate.Failed}); got != waitLengthMax {
		t.Errorf("failed: %s", got)
	}
	s.WaitLength = time.Second
	if got := s.waitLengthOf(&waiter{agentState: workerstate.Trying}); got != time.Second {
		t.Errorf("a server with shorter waits: %s", got)
	}
}

// issueWorkerKey records a worker's access key for acme/app as issued an hour ago.
func issueWorkerKey(app *Server, nonce string) {
	now := app.Now()
	app.Issued.Add(agenttoken.Claims{Nonce: nonce, By: "octo", Kind: agenttoken.KindWorker, Role: "builder", Repos: []string{"acme/app"},
		Issued: now.Add(-time.Hour).Unix(), Expires: now.Add(time.Hour).Unix()}, now)
}

// #1860: the Agents page's Connections list a computer that left as the
// database keeps it (another server copy's, or from before a restart),
// with the command that starts it again, and "Nothing is connected yet"
// is gone.
func TestAgentsPageListsSavedComputers(t *testing.T) {
	t.Parallel()
	app, site, c, _ := worksSite(t, "admin")
	book := shareComputers(t, app, nil)
	now := app.Now()
	issueWorkerKey(app, "n1")
	book.set([]workerstate.Computer{{KeyID: "n1", Repo: "acme/app", Role: "builder", Machine: "build-9", Agent: "codex", Start: "/opt/mp/mergepace work", At: now.Add(-time.Hour)}}, nil)
	_, page := get(t, c, site+"/r/acme/app/agents?open=connections")
	has(t, page, "Codex on build-9, last here", "Start it again on that computer with <code>/opt/mp/mergepace work</code>.")
	lacks(t, page, "Nothing is connected yet")
}
