package web

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/store"
)

// fakeAnswerStore keeps one awaited answer per start, as the database
// does (AnswerRecoveryCheck).
type fakeAnswerStore struct {
	fakeRecoveryStore
	amu     sync.Mutex
	waiting map[string]bool // repo|start
	got     map[string]string
}

func (f *fakeAnswerStore) AnswerRecoveryCheck(_ context.Context, repo, startID, raw string, _ time.Time) error {
	f.amu.Lock()
	defer f.amu.Unlock()
	k := repo + "|" + startID
	if !f.waiting[k] {
		return store.ErrRecoveryAnswered
	}
	delete(f.waiting, k)
	f.got[k] = raw
	return nil
}

func recoveryKeySite(t *testing.T) (string, *Server, string, *fakeAnswerStore) {
	t.Helper()
	site, app := connectorApp(t, "write")
	db := &fakeAnswerStore{waiting: map[string]bool{"acme/app|s-00000000r1": true}, got: map[string]string{}}
	app.Recovery.Store = db
	now := time.Now()
	key, c, err := app.Tokens.MakeRecoveryStart(agenttoken.Repo{Name: "acme/app", Host: "github.com", ID: "4242"}, "l-1", "s-00000000r1", now)
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(c, now)
	return site.URL, app, key, db
}

// A recovery start's key sees and may call only start_info and
// recovery_answer: claiming, approving, merging, reporting and git access
// are refused on /mcp and on the API.
func TestRecoveryKeyOnlyReadsAndAnswers(t *testing.T) {
	t.Parallel()
	site, _, key, _ := recoveryKeySite(t)
	_, out := keyRPC(t, site, key, "", "tools/list", map[string]any{})
	var names []string
	for _, tl := range out["result"].(map[string]any)["tools"].([]any) {
		names = append(names, tl.(map[string]any)["name"].(string))
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"recovery_answer", "start_info"}) {
		t.Fatalf("tools: %v", names)
	}
	for _, tool := range []string{"next_task", "claim_task", "approve_pr", "can_merge", "report_checks", "release_claim", "pause_everything", "add_task"} {
		code, out := keyRPC(t, site, key, "", "tools/call", map[string]any{"name": tool, "arguments": map[string]any{"repo": "acme/app"}})
		res, _ := out["result"].(map[string]any)
		if code == http.StatusOK && res != nil && res["isError"] != true {
			t.Errorf("%s answered: %v", tool, out)
		}
	}
	for _, path := range []string{"/api/v1/claim", "/api/v1/next", "/api/v1/approve", "/api/v1/can-merge", "/api/v1/checks", "/api/v1/work/git", "/api/v1/pause"} {
		code, out := post(t, site+path, key, `{"repo":"acme/app","agent":"x","task":"#1","pr":1}`)
		if code != http.StatusForbidden || !strings.Contains(strings.ToLower(out["error"].(string)), "recovery run") {
			t.Errorf("%s: %d %v", path, code, out)
		}
	}
}

// recovery_answer keeps the start's one answer, re-encoded as a JSON
// object; a second answer, another start's ID or a malformed answer is
// refused, and nothing else is kept.
func TestRecoveryAnswerOnce(t *testing.T) {
	t.Parallel()
	site, _, key, db := recoveryKeySite(t)
	ans := map[string]any{"cause": "Builds end at once.", "action": "ask_person", "sure": "medium"}
	for name, args := range map[string]map[string]any{
		"other start": {"start_id": "s-00000000x9", "answer": ans},
		"no action":   {"answer": map[string]any{"cause": "x"}},
		"not object":  {"answer": "ask_person"},
	} {
		if _, isErr, text := keyTool(t, site, key, "recovery_answer", args); !isErr {
			t.Errorf("%s accepted: %s", name, text)
		}
	}
	if _, isErr, text := keyTool(t, site, key, "recovery_answer", map[string]any{"answer": ans}); isErr {
		t.Fatalf("refused: %s", text)
	}
	got := db.got["acme/app|s-00000000r1"]
	if !strings.Contains(got, `"action":"ask_person"`) || !strings.HasPrefix(got, "{") {
		t.Fatalf("kept %q", got)
	}
	if _, isErr, text := keyTool(t, site, key, "recovery_answer", map[string]any{"answer": ans}); !isErr || !strings.Contains(text, "isn't waiting") {
		t.Fatalf("second answer: %v %s", isErr, text)
	}
}

// Other keys never get recovery_answer.
func TestRecoveryAnswerOnlyForRecoveryKeys(t *testing.T) {
	t.Parallel()
	site, app, _, _ := recoveryKeySite(t)
	key, kc, err := app.Tokens.Make("acme/app", "octo", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(kc, time.Now())
	_, out := keyRPC(t, site, key, "", "tools/list", map[string]any{})
	for _, tl := range out["result"].(map[string]any)["tools"].([]any) {
		if tl.(map[string]any)["name"] == "recovery_answer" {
			t.Fatal("an access key lists recovery_answer")
		}
	}
	code, out := keyRPC(t, site, key, "", "tools/call", map[string]any{"name": "recovery_answer", "arguments": map[string]any{"answer": map[string]any{"action": "ask_person"}}})
	if res, _ := out["result"].(map[string]any); code == http.StatusOK && res != nil && res["isError"] != true {
		t.Fatalf("answered: %v", out)
	}
}
