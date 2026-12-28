package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/oauth"
)

// The connector's renew_claim, add_files, release_claim and can_merge say stop
// (#2752) for a claim the session made that ended a moment ago, or whose
// pull request was closed; another holder's ended claim still looks
// missing.
func TestConnectorStops(t *testing.T) {
	t.Parallel()

	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	toolsOf := func(app *Server) func(name, args string) (map[string]any, error) {
		tools := map[string]mcp.Tool{}
		for _, tl := range app.mcpTools(httptest.NewRequest(http.MethodPost, "/mcp", nil)) {
			tools[tl.Name] = tl
		}
		return func(name, args string) (map[string]any, error) {
			out, err := tools[name].Call(octo, json.RawMessage(args))
			if err != nil {
				return nil, err
			}
			b, _ := json.Marshal(out)
			var m map[string]any
			json.Unmarshal(b, &m)
			return m, nil
		}
	}
	now := time.Now()
	grant := func(app *Server, agent, holder, task string) lease.Lease {
		t.Helper()
		l, err := app.Router.Leases.GrantBy("acme/app", agent, holder, task, []string{task + "/**"}, time.Hour, now)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}

	// renew_claim and release_claim.
	_, capp := connectorApp(t, "write")
	callJSON := toolsOf(capp)
	leases := capp.Router.Leases
	mine, marked := grant(capp, "octo/b1", lease.AccountHolder(1), "#7"), grant(capp, "octo/b2", lease.AccountHolder(1), "feat/2")
	theirs := grant(capp, "octo/b3", "token:abc", "#7")
	if out, err := callJSON("renew_claim", `{"lease_id":"`+mine.ID+`"}`); err != nil || out["renewed"] != true || out["stop"] != nil {
		t.Fatalf("ordinary renew: %v %v", out, err)
	}
	if _, err := leases.ReleaseTaskAs("acme/app", "#7", "done"); err != nil {
		t.Fatal(err)
	}
	if _, err := leases.MarkEnded("acme/app", "feat/2", lease.EndPRClosed); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{mine.ID: lease.EndTaskClosed, marked.ID: lease.EndPRClosed} {
		if out, err := callJSON("renew_claim", `{"lease_id":"`+id+`"}`); err != nil || out["renewed"] != false || out["why"] != "stop" || out["stop"] != want {
			t.Errorf("renew %s: %v %v, want stop %s", id, out, err, want)
		}
	}
	if out, err := callJSON("add_files", `{"lease_id":"`+mine.ID+`","paths":["b/x.go"]}`); err != nil || out["renewed"] != false || out["stop"] != lease.EndTaskClosed {
		t.Errorf("add_files on an ended claim: %v %v, want stop", out, err)
	}
	if _, err := callJSON("add_files", `{"lease_id":"`+theirs.ID+`","paths":["b/x.go"]}`); err == nil || !strings.Contains(err.Error(), "No active claim of yours with that ID") {
		t.Errorf("add_files on another holder's ended claim: %v, want it to look missing", err)
	}
	if out, err := callJSON("release_claim", `{"lease_id":"`+mine.ID+`"}`); err != nil || out["status"] != "released" || out["stop"] != lease.EndTaskClosed {
		t.Errorf("release an ended claim: %v %v", out, err)
	}
	for _, name := range []string{"renew_claim", "release_claim"} {
		if _, err := callJSON(name, `{"lease_id":"`+theirs.ID+`"}`); err == nil || !strings.Contains(err.Error(), "No active claim with that ID") {
			t.Errorf("%s on another holder's ended claim: %v, want it to look missing", name, err)
		}
	}

	// can_merge.
	_, app, h := mergeSite(t)
	h.mu.Lock()
	h.body = "Fixes #7"
	h.mu.Unlock()
	app.perms = permsFrom(map[string]permEntry{permKey("octo", 1, "acme/app", false): {perm: "write", at: app.Now()}})
	callJSON = toolsOf(app)
	grant(app, "octo/b1", lease.AccountHolder(1), "#7")
	grant(app, "octo/b4", "token:abc", "#7")
	if out, err := callJSON("can_merge", `{"repo":"acme/app","pr":42,"agent":"b1"}`); err != nil || out["stop"] != nil {
		t.Fatalf("ordinary can_merge: %v %v", out, err)
	}
	if _, err := app.Router.Leases.ReleaseTaskAs("acme/app", "#7", "done"); err != nil {
		t.Fatal(err)
	}
	app.forgetMerge("acme/app")
	if out, err := callJSON("can_merge", `{"repo":"acme/app","pr":42,"agent":"b1"}`); err != nil || out["stop"] != lease.EndTaskClosed || out["allowed"] != false {
		t.Errorf("can_merge after the task closed: %v %v", out, err)
	}
	if out, err := callJSON("can_merge", `{"repo":"acme/app","pr":42,"agent":"b4"}`); err != nil || out["stop"] != nil {
		t.Errorf("can_merge for a key's ended claim: %v %v, want no stop", out, err)
	}
	if _, err := callJSON("can_merge", `{"repo":"acme/app","pr":43,"agent":"b1"}`); err == nil || !strings.Contains(err.Error(), "Stop:") {
		t.Errorf("can_merge on a merged pull request: %v, want its words to say stop", err)
	}
	// An agent with no claim on it and no review handed out (#3658) gets the
	// plain "already merged" answer, with no stop, and goes on.
	for _, args := range []string{`{"repo":"acme/app","pr":43,"agent":"b3"}`, `{"repo":"acme/app","pr":43}`} {
		if _, err := callJSON("can_merge", args); err == nil || strings.Contains(err.Error(), "Stop:") || !strings.Contains(err.Error(), "already merged") {
			t.Errorf("can_merge on a merged pull request, %s: %v, want the plain answer", args, err)
		}
	}
	// One handed the pull request to review still stops.
	app.Events.Add(dispatch.HandoutEvent("acme/app", dispatch.Handout{PR: 43, Head: "abc1234", Agent: "octo/rv-s-1111", StartID: "s-1111", At: now}))
	if _, err := callJSON("can_merge", `{"repo":"acme/app","pr":43,"agent":"rv-s-1111"}`); err == nil || !strings.Contains(err.Error(), "Stop:") {
		t.Errorf("can_merge on a merged pull request by its reviewer: %v, want its words to say stop", err)
	}
}

// can_merge isn't marked read-only (#3439): a reviewer run's call hands it
// the head, which is written down and keeps other reviewers off it.
func TestCanMergeNotMarkedReadOnly(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	for _, tl := range app.mcpTools(httptest.NewRequest(http.MethodPost, "/mcp", nil)) {
		if tl.Name != "can_merge" {
			continue
		}
		if ro, _ := tl.Annotations["readOnlyHint"].(bool); ro {
			t.Fatalf("can_merge marked read-only: %v", tl.Annotations)
		}
		return
	}
	t.Fatal("no can_merge tool")
}
