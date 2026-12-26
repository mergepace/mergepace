package web

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
)

func notMineHeld(why string, pr int) func(string) []dispatch.HeldReason {
	return func(string) []dispatch.HeldReason {
		return []dispatch.HeldReason{{Why: why, Since: time.Now().Add(-time.Hour), Code: dispatch.HeldWaiting, PR: pr, Task: "#5"}}
	}
}

// Stuck's ci_not_its_own item, per reason route.NotMine gives, and none for
// a waiting hold whose words aren't one of them.
func TestStuckNowNotItsOwn(t *testing.T) {
	t.Parallel()
	app := newDispatchHost(t).app
	for _, why := range []route.NotMineReason{route.NotMineMainBroken, route.NotMineShared, route.NotMineFlaky, route.NotMineUnfinished} {
		app.Launch.Held = notMineHeld(string(why), 11)
		items := app.stuckNow(context.Background(), "acme/app", route.Status{}, nil)
		if len(items) != 1 || items[0].Kind != stuck.CINotItsOwn || items[0].Ref != "PR #11" || items[0].Fix == "" {
			t.Fatalf("%q: %+v", why, items)
		}
		// Today shows it through stuckLines, linked to the pull request.
		lines := stuckLines(changeLinks{}, "acme/app", items)
		if len(lines) != 1 || !strings.HasSuffix(lines[0].URL, "/pull/11") {
			t.Fatalf("%q: today line %+v", why, lines)
		}
	}
	// The pull request's own failure: the dispatcher's other words, or no
	// pull request, stay what they were.
	for _, held := range []func(string) []dispatch.HeldReason{
		notMineHeld("Fails on a new test.", 11), notMineHeld(string(route.NotMineFlaky), 0),
	} {
		app.Launch.Held = held
		for _, it := range app.stuckNow(context.Background(), "acme/app", route.Status{}, nil) {
			if it.Kind == stuck.CINotItsOwn {
				t.Fatalf("not marked, but listed: %+v", it)
			}
		}
	}
}

// repo_status shows the same item under stuck.
func TestRepoStatusNotItsOwn(t *testing.T) {
	t.Parallel()
	_, app := connectorApp(t, "read")
	app.Launch.Held = notMineHeld(string(route.NotMineMainBroken), 11)
	ctx := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	var status *mcp.Tool
	tools := app.mcpTools(httptest.NewRequest("POST", "/mcp", nil))
	for i := range tools {
		if tools[i].Name == "repo_status" {
			status = &tools[i]
		}
	}
	out, err := status.Call(ctx, json.RawMessage(`{"repo":"acme/app"}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	if !strings.Contains(string(b), `"kind":"ci_not_its_own"`) || !strings.Contains(string(b), "Fails because main is broken") {
		t.Fatalf("repo_status stuck: %s", b)
	}
}
