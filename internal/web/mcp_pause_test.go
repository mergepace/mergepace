package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/orglimits"
)

// #1602: the safety stop gets through. With an organization over its
// calls cap, pause_everything still runs (it isn't counted against the
// organization), while any other tool is still refused; it still counts
// against the person's own limit.
func TestMCPPauseGetsThroughOrgCallsCap(t *testing.T) {
	t.Parallel()

	app := &Server{Now: func() time.Time { return t0 }}
	l := orglimits.From(config.OrgLimits{CallsPerMinute: new(1)})
	app.limits().caps = &l
	ran := map[string]int{}
	tool := func(name string) mcp.Tool {
		return mcp.Tool{Name: name, Call: func(context.Context, json.RawMessage) (any, error) {
			ran[name]++
			return nil, nil
		}}
	}
	tools := app.wrapLimits([]mcp.Tool{tool("next_task"), tool("pause_everything")})
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 7})
	app.perms = permsFrom(map[string]permEntry{permKey("octo", 7, "acme/app", false): {perm: "write", at: t0}})
	args := json.RawMessage(`{"repo":"acme/app","agent":"b1"}`)
	if _, err := tools[0].Call(octo, args); err != nil {
		t.Fatalf("under the cap: %v", err)
	}
	// acme is now at its cap of 1.
	if _, err := tools[0].Call(octo, args); err == nil || err.Error() != msgTooManyOrgCalls("acme") {
		t.Fatalf("another tool over the cap: %v", err)
	}
	for i := range 3 {
		if _, err := tools[1].Call(octo, json.RawMessage(`{"repo":"acme/app"}`)); err != nil {
			t.Fatalf("pause_everything %d over the organization's cap: %v", i+1, err)
		}
	}
	if ran["pause_everything"] != 3 || ran["next_task"] != 1 {
		t.Fatalf("ran %v", ran)
	}
	// Pausing didn't spend the organization's calls, and other tools are
	// still refused.
	if _, err := tools[0].Call(octo, args); err == nil || err.Error() != msgTooManyOrgCalls("acme") {
		t.Fatalf("another tool after pausing: %v", err)
	}
	// The person's own limit still holds for it.
	if _, err := tools[1].Call(context.WithValue(octo, mcpLimitKey{}, msgTooManyCalls), json.RawMessage(`{"repo":"acme/app"}`)); err == nil {
		t.Fatal("pause_everything got past the person's own limit")
	}
}

// noGrants is a connector database that doesn't answer.
type noGrants struct{}

func (noGrants) SpendCode(context.Context, string, time.Time, string, oauth.Grant, time.Time, int, int) error {
	return errors.New("down")
}
func (noGrants) UpdateGrant(context.Context, string, time.Time, func(*oauth.Grant) bool) (bool, error) {
	return false, errors.New("down")
}
func (noGrants) Grant(context.Context, string, time.Time) (oauth.Grant, bool, error) {
	return oauth.Grant{}, false, errors.New("down")
}

// When the database can't say whether a connector's sign-in is still on,
// the call is refused with 503 and "try again", not 401 (which makes the
// connector sign in again for nothing), and isn't counted as a failed
// sign-in (#1703).
func TestConnectorTokenUncheckedAnswers503(t *testing.T) {
	t.Parallel()

	site, app := connectorApp(t, "write")
	access := connectorAccess(t, site)
	init := map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test"}}
	if code, out := rpc(t, site.URL, access, "initialize", init); code != http.StatusOK {
		t.Fatalf("initialize: %d %v", code, out)
	}
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, db := range []oauth.Backend{noGrants{}, nil} { // not answering, not connected
		app.OAuth.UseDatabase(func() oauth.Backend { return db }, sealer)
		for range rateFails + 1 { // more than the failed sign-ins an address may make
			body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": init})
			req, _ := http.NewRequest(http.MethodPost, site.URL+"/mcp", strings.NewReader(string(body)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("Authorization", "Bearer "+access)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			var answer struct{ Error string }
			if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "60" ||
				resp.Header.Get("WWW-Authenticate") != "" || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") ||
				json.Unmarshal(b, &answer) != nil || answer.Error != "Mergepace couldn't check your sign-in just now. Try again in a minute." {
				t.Fatalf("database down (%T): %d %q %v", db, resp.StatusCode, b, resp.Header)
			}
		}
	}
}

// #1737: while GitHub can't answer, a connector read uses a kept answer up
// to makerOutage old, as access keys do; a write is refused at once.
func TestConnectorReadsKeepAnswerDuringOutage(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	set, _ := permSwitch(t, app, "write")
	now := time.Now()
	app.Now = func() time.Time { return now }
	ctx := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	if err := app.need(ctx, "acme/app", false); err != nil { // keeps "write"
		t.Fatalf("read with write access: %v", err)
	}
	set("outage")
	now = now.Add(30 * time.Minute)
	if err := app.need(ctx, "acme/app", false); err != nil {
		t.Errorf("read during the outage with a 30-minute-old answer: %v", err)
	}
	if err := app.need(ctx, "acme/app", true); userErr(err) != accessCheckFailed {
		t.Errorf("write during the outage: %v, want %q", err, accessCheckFailed)
	}
	now = now.Add(makerOutage - 30*time.Minute)
	if err := app.need(ctx, "acme/app", false); err == nil {
		t.Error("read during the outage with an answer makerOutage old: allowed, want refused")
	}
}

// #1720: every connector tool that changes anything asks GitHub for the
// caller's access again (#1677): while GitHub can't answer, it is refused
// with what to do next even though a kept answer says write. Tools that
// only look (or, for follow_pr, need only read access) are listed in
// reads; a new tool must be put in one list or the other.
func TestConnectorWriteToolsNeedAFreshAnswer(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	set, _ := permSwitch(t, app, "write")
	app.Usage = &fakeUsage{ids: map[string]bool{}}
	app.Launch.Store = roleStarts(time.Now().Add(-time.Minute))
	ctx := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	if err := app.need(ctx, "acme/app", true); err != nil { // keeps "write"
		t.Fatalf("write access: %v", err)
	}
	l, err := app.Router.Leases.Grant("acme/app", "octo/b1", "#6", nil, time.Minute, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	reads := map[string]bool{"my_repos": true, "repo_status": true, "can_merge": true, "follow_pr": true, "get_reference": true}
	writes := map[string]string{
		"mark_follow_ups":   `{"start_id":"s-00000000b1","ids":[1],"state":"filed"}`,
		"check_done":        `{"start_id":"s-00000000b1","agent":"r1"}`,
		"next_task":         `{"repo":"acme/app","agent":"b2"}`,
		"claim_task":        `{"repo":"acme/app","agent":"b2","task":"#7","paths":["web/**"]}`,
		"renew_claim":       `{"lease_id":"` + l.ID + `"}`,
		"release_claim":     `{"lease_id":"` + l.ID + `"}`,
		"add_files":         `{"lease_id":"` + l.ID + `","paths":["web/x.go"]}`,
		"approve_pr":        `{"repo":"acme/app","agent":"r1","pr":42,"head":"abc123"}`,
		"request_changes":   `{"repo":"acme/app","agent":"r1","pr":42,"head":"abc123","findings":"x"}`,
		"start_info":        `{"start_id":"s-00000000b1"}`,
		"report_usage":      `{"repo":"acme/app","report_id":"r-1","kind":"snapshot","tokens":{"read":10}}`,
		"pause_everything":  `{"repo":"acme/app"}`,
		"propose_change":    `{"start_id":"s-00000000b1","title":"t","change":{"kind":"issue","issue_title":"x"}}`,
		"security_finding":  `{"start_id":"s-00000000b1","title":"t","severity":"high"}`,
		"triage_note":       `{"start_id":"s-00000000b1","summary":"s","kind":"bug"}`,
		"add_task":          `{"repo":"acme/app","title":"t"}`,
		"edit_task":         `{"repo":"acme/app","ref":"ENG-1","title":"t"}`,
		"remove_task":       `{"repo":"acme/app","ref":"ENG-1"}`,
		"hand_out_again":    `{"repo":"acme/app","task":"#50"}`,
		"report_flaky_main": `{"repo":"acme/app","agent":"b2","lease_id":"` + l.ID + `","test":"TestRace"}`,
		"report_checks":     `{"repo":"acme/app","agent":"b2","pr":42,"head":"0123456789abcdef0123456789abcdef01234567","checks":[{"name":"vet","result":"passed"}]}`,
	}

	// Tools only a run's own start key may call: a person's call is
	// refused before anything, with or without an outage.
	keyOnly := map[string]bool{"recovery_answer": true}

	set("outage")
	for _, tool := range app.mcpTools(nil) {
		if reads[tool.Name] {
			continue
		}
		if keyOnly[tool.Name] {
			if _, err := tool.Call(ctx, json.RawMessage(`{"answer":{"action":"ask_person"}}`)); userErr(err) != msgRecoveryOnly {
				t.Errorf("%s from a person: %v, want %q", tool.Name, err, msgRecoveryOnly)
			}
			continue
		}
		args, ok := writes[tool.Name]
		if !ok {
			t.Errorf("%s: say whether it changes anything (add it to writes or reads)", tool.Name)
			continue
		}
		if tool.Name == "add_files" {
			// The one exception (#3486): the claim's holder, with write
			// access confirmed a moment ago (above). Fail-closed cases are
			// in TestConnectorAddFilesGitHubLimited.
			if _, err := tool.Call(ctx, json.RawMessage(args)); err != nil {
				t.Errorf("add_files during the outage with write confirmed just now: %v, want it allowed", err)
			}
			continue
		}
		if _, err := tool.Call(ctx, json.RawMessage(args)); userErr(err) != accessCheckFailed {
			t.Errorf("%s during the outage: %v, want %q", tool.Name, err, accessCheckFailed)
		}
	}
	if _, ok := app.Router.Leases.Get(l.ID, time.Now()); !ok {
		t.Error("the claim was released during the outage")
	}
	if st := app.pauseViewOf("acme/app"); st.Paused {
		t.Error("paused during the outage")
	}
}
