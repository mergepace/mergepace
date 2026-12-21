package web

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/approvals"
)

// #4555: POST /api/v1/approve takes the reviewer's principle answers as
// approve_pr does (#3723): checked whole before anything is recorded (a
// list it can't keep is refused with what to fix, and records nothing),
// stored with the approval, and on a second approval of the same commit
// the first answers stay and principles_note says so.
func TestAPIApproveStoresPrincipleAnswers(t *testing.T) {
	t.Parallel()
	srv, app, _ := mergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	call := func(principles string) (int, map[string]any) {
		return post(t, srv.URL+"/api/v1/approve", "tok", `{"repo":"acme/app","pr":42,"agent":"reviewer","head":"abc123","principles":`+principles+`}`)
	}
	for _, bad := range []string{
		`[{"id":"repo:p1","result":"maybe"}]`,
		`[{"id":"","result":"pass"}]`,
		`[{"id":"repo p1","result":"pass"}]`,
		`[{"id":"repo:p1","result":"fail","reason":"` + strings.Repeat("x", approvals.MaxAnswerReason+1) + `"}]`,
		`[` + strings.TrimSuffix(strings.Repeat(`{"id":"repo:p1","result":"pass"},`, approvals.MaxAnswers+1), ",") + `]`,
	} {
		code, out := call(bad)
		if msg, _ := out["error"].(string); code != http.StatusUnprocessableEntity || !strings.Contains(msg, "principle") {
			t.Fatalf("%.60s: %d %v", bad, code, out)
		}
	}
	// Not a list: refused as a wrong field.
	if code, out := call(`"repo:p1 pass"`); code != http.StatusBadRequest {
		t.Fatalf("principles as text: %d %v", code, out)
	}
	if got := app.Approvals.For("acme/app", 42, "abc123"); len(got) != 0 {
		t.Fatalf("a refused list recorded %+v", got)
	}
	code, out := call(`[{"id":"repo:p1","result":"Pass","reason":"dropped on a pass"},{"id":"org:p1","result":"fail","reason":"calls\nout"}]`)
	if code != http.StatusOK || out["status"] == nil || out["principles_note"] != nil {
		t.Fatalf("approve: %d %v", code, out)
	}
	want := []approvals.Answer{{ID: "repo:p1", Result: "pass"}, {ID: "org:p1", Result: "fail", Reason: "calls out"}}
	got := app.Approvals.For("acme/app", 42, "abc123")
	if len(got) != 1 || !reflect.DeepEqual(got[0].Principles, want) {
		t.Fatalf("recorded %+v, want answers %+v", got, want)
	}
	// Again with other answers: the first stay, and the answer says so.
	code, out = call(`[{"id":"repo:p1","result":"fail","reason":"on second look"}]`)
	if code != http.StatusOK || out["principles_note"] != principlesKeptNote {
		t.Fatalf("again: %d %v", code, out)
	}
	if got := app.Approvals.For("acme/app", 42, "abc123"); len(got) != 1 || !reflect.DeepEqual(got[0].Principles, want) {
		t.Fatalf("after approving again %+v", got)
	}
	// The same answers again, or none, say nothing more.
	for _, same := range []string{`[{"id":"repo:p1","result":"pass"},{"id":"org:p1","result":"fail","reason":"calls out"}]`, `[]`} {
		if code, out := call(same); code != http.StatusOK || out["principles_note"] != nil {
			t.Fatalf("%s: %d %v", same, code, out)
		}
	}
}

// approve_pr through /mcp with an access key goes through the same handler
// (mcpKeyTools): its principle answers are now kept and checked too.
func TestKeyApprovePRPrincipleAnswers(t *testing.T) {
	t.Parallel()
	_, app, _ := mergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.Tokens, _ = agenttoken.NewSigner(testKey) // /mcp takes keys once they can be made
	srv := serveApp(t, app)
	key, _, err := listed(t, app)(app.Tokens.MakeBy("acme/app", "rev", 5, time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	args := func(res string) map[string]any {
		return map[string]any{"repo": "acme/app", "agent": "reviewer", "pr": 42, "head": "abc123", "principles": []any{map[string]any{"id": "repo:p1", "result": res}}}
	}
	if _, isErr, text := keyTool(t, srv.URL, key, "approve_pr", args("maybe")); !isErr || !strings.Contains(text, "pass or fail") {
		t.Fatalf("a bad answer: %v %s", isErr, text)
	}
	if _, isErr, text := keyTool(t, srv.URL, key, "approve_pr", args("pass")); isErr {
		t.Fatalf("approve_pr: %s", text)
	}
	got := app.Approvals.For("acme/app", 42, "abc123")
	if want := []approvals.Answer{{ID: "repo:p1", Result: "pass"}}; len(got) != 1 || !reflect.DeepEqual(got[0].Principles, want) {
		t.Fatalf("recorded %+v, want answers %+v", got, want)
	}
}
