package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
)

const (
	hookURL    = "https://mergepace.example/webhooks/gitlab/gl-1"
	hookSecret = "s3cret-0123456789abcdef0123456789abcdef"
)

// fullHook is a hook at hookURL with every event Mergepace needs on.
func fullHook(id int) map[string]any {
	return map[string]any{
		"id": id, "url": hookURL, "push_events": true, "push_events_branch_filter": "",
		"merge_requests_events": true, "pipeline_events": true, "note_events": true,
		"enable_ssl_verification": true,
	}
}

// hookFake answers the hook calls on project 101 with hooks as its list and
// records every call with its body. status, when not 0, is what every hook
// call answers with instead. The adapter logs to the returned buffer.
type hookFake struct {
	a      *Adapter
	logs   *bytes.Buffer
	mu     sync.Mutex
	calls  []string
	bodies []map[string]any
}

func newHookFake(t *testing.T, hooks []any, status int) *hookFake {
	t.Helper()
	f := &hookFake{logs: &bytes.Buffer{}}
	srv, _ := fakeGitLabWith(t, func(w http.ResponseWriter, r *http.Request, p string) bool {
		if !strings.HasPrefix(p, "/projects/101/hooks") {
			return false
		}
		var b map[string]any
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&b)
		}
		f.mu.Lock()
		f.calls = append(f.calls, r.Method+" "+p)
		f.bodies = append(f.bodies, b)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if status != 0 {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "refused " + token + " " + hookSecret})
			return true
		}
		switch {
		case r.Method == http.MethodGet && p == "/projects/101/hooks":
			if r.URL.Query().Get("per_page") == "" {
				t.Errorf("hooks read without per_page")
			}
			_ = json.NewEncoder(w).Encode(hooks)
		case r.Method == http.MethodPost && p == "/projects/101/hooks",
			r.Method == http.MethodPut && strings.HasPrefix(p, "/projects/101/hooks/"):
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 9})
		case r.Method == http.MethodDelete && p == "/projects/101/hooks/3":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
		return true
	})
	f.a = newAdapter(t, srv)
	f.a.http.Log = slog.New(slog.NewTextHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return f
}

func (f *hookFake) made() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// wantBody checks a write's body: the address, the secret as token and
// every event on.
func wantBody(t *testing.T, b map[string]any) {
	t.Helper()
	if b["url"] != hookURL || b["token"] != hookSecret || b["enable_ssl_verification"] != true || b["push_events_branch_filter"] != "" {
		t.Errorf("hook body = %v; want the address, the secret and the certificate check on", b)
	}
	for _, ev := range []string{"push_events", "merge_requests_events", "pipeline_events", "note_events"} {
		if b[ev] != true {
			t.Errorf("hook body %s = %v; want true", ev, b[ev])
		}
	}
}

// Only the hooks at Mergepace's address go; one gone meanwhile (404) is no
// problem, and a refusal is.
func TestRemoveWebhook(t *testing.T) {
	t.Parallel()
	other := fullHook(5)
	other["url"] = "https://ci.example/hook"
	f := newHookFake(t, []any{other, fullHook(3), fullHook(4)}, 0)
	if err := f.a.RemoveWebhook(t.Context(), "101", hookURL); err != nil {
		t.Fatal(err)
	}
	if got := f.made(); len(got) != 3 || got[1] != "DELETE /projects/101/hooks/3" || got[2] != "DELETE /projects/101/hooks/4" {
		t.Errorf("made %v; want the list, then 3 and 4 deleted", got)
	}
	err := newHookFake(t, nil, http.StatusForbidden).a.RemoveWebhook(t.Context(), "101", hookURL)
	if err == nil || strings.Contains(err.Error(), hookSecret) {
		t.Errorf("refused: %v", err)
	}
	if err := f.a.RemoveWebhook(t.Context(), "../x", hookURL); err == nil {
		t.Error("an ID that isn't one")
	}
}

func TestEnsureWebhookAddsAMissingHook(t *testing.T) {
	t.Parallel()
	other := fullHook(5)
	other["url"] = "https://ci.example/hook" // someone else's hook stays theirs
	f := newHookFake(t, []any{other}, 0)
	added, err := f.a.EnsureWebhook(context.Background(), "101", hookURL, []byte(hookSecret), false)
	if err != nil || !added {
		t.Fatalf("EnsureWebhook = %v, %v; want added", added, err)
	}
	if got := f.made(); len(got) != 2 || got[1] != "POST /projects/101/hooks" {
		t.Fatalf("made %v; want the list, then one POST", got)
	}
	wantBody(t, f.bodies[1])
}

func TestEnsureWebhookLeavesACompleteHookAlone(t *testing.T) {
	t.Parallel()
	f := newHookFake(t, []any{fullHook(7)}, 0)
	added, err := f.a.EnsureWebhook(context.Background(), "101", hookURL, []byte(hookSecret), false)
	if err != nil || added {
		t.Fatalf("EnsureWebhook = %v, %v; want nothing to do", added, err)
	}
	if got := f.made(); len(got) != 1 || got[0] != "GET /projects/101/hooks" {
		t.Errorf("made %v; want only the list", got)
	}
}

func TestEnsureWebhookFixesAHookWithSomethingOff(t *testing.T) {
	t.Parallel()
	for _, off := range []struct {
		key string
		v   any
	}{
		{"push_events", false}, {"merge_requests_events", false}, {"pipeline_events", false},
		{"note_events", false}, {"enable_ssl_verification", false}, {"push_events_branch_filter", "main"},
	} {
		h := fullHook(7)
		h[off.key] = off.v
		f := newHookFake(t, []any{h}, 0)
		added, err := f.a.EnsureWebhook(context.Background(), "101", hookURL, []byte(hookSecret), false)
		if err != nil || !added {
			t.Fatalf("%s off: EnsureWebhook = %v, %v; want it fixed", off.key, added, err)
		}
		got := f.made()
		if len(got) != 2 || got[1] != "PUT /projects/101/hooks/7" {
			t.Fatalf("%s off: made %v; want the list, then a PUT of hook 7 and no new hook", off.key, got)
		}
		wantBody(t, f.bodies[1])
	}
}

func TestEnsureWebhookNeverMakesASecondHook(t *testing.T) {
	t.Parallel()
	// Two hooks at the address already (made by hand): one complete means
	// nothing to do; none complete fixes the first and adds nothing.
	broken := fullHook(3)
	broken["note_events"] = false
	f := newHookFake(t, []any{broken, fullHook(4)}, 0)
	if added, err := f.a.EnsureWebhook(context.Background(), "101", hookURL, []byte(hookSecret), false); err != nil || added {
		t.Errorf("with a complete second hook: EnsureWebhook = %v, %v; want nothing to do", added, err)
	}
	again := fullHook(4)
	again["pipeline_events"] = false
	f = newHookFake(t, []any{broken, again}, 0)
	if _, err := f.a.EnsureWebhook(context.Background(), "101", hookURL, []byte(hookSecret), false); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.made() {
		if c == "POST /projects/101/hooks" {
			t.Errorf("made %v; want no new hook at an address that has one", f.made())
		}
	}
	if got := f.made(); len(got) != 2 || got[1] != "PUT /projects/101/hooks/3" {
		t.Errorf("made %v; want hook 3 fixed", got)
	}
}

func TestEnsureWebhookTooManyHooksAddsNone(t *testing.T) {
	t.Parallel()
	hooks := []any{}
	for i := 1; i <= 3; i++ {
		h := fullHook(i)
		h["url"] = fmt.Sprintf("https://ci.example/%d", i)
		hooks = append(hooks, h)
	}
	f := newHookFake(t, hooks, 0)
	f.a.http.MaxItems = 2
	added, err := f.a.EnsureWebhook(context.Background(), "101", hookURL, []byte(hookSecret), false)
	if err == nil || added {
		t.Fatalf("EnsureWebhook past the cap = %v, %v; want an error and no hook added", added, err)
	}
	if got := f.made(); len(got) != 1 {
		t.Errorf("made %v; want only the list", got)
	}
}

func TestEnsureWebhookSendsNothingItCantUse(t *testing.T) {
	t.Parallel()
	f := newHookFake(t, nil, 0)
	ctx := context.Background()
	for _, c := range []struct {
		name, repo, url, secret string
		notFound                bool
	}{
		{"no secret", "101", hookURL, "", false},
		{"short secret", "101", hookURL, "short-secret", false},
		{"secret with a space", "101", hookURL, strings.Repeat("a", 31) + " ", false},
		{"secret with a newline", "101", hookURL, strings.Repeat("a", 40) + "\n", false},
		{"http address", "101", "http://mergepace.example/hook", hookSecret, false},
		{"no host", "101", "https:///hook", hookSecret, false},
		{"not an address", "101", "mergepace.example/hook", hookSecret, false},
		{"address with a login", "101", "https://u:p@mergepace.example/hook", hookSecret, false},
		{"no project", "", hookURL, hookSecret, true},
		{"a path, not an ID", "top%2Fapp", hookURL, hookSecret, true},
		{"another path", "101/../102", hookURL, hookSecret, true},
	} {
		added, err := f.a.EnsureWebhook(ctx, c.repo, c.url, []byte(c.secret), false)
		if err == nil || added {
			t.Errorf("%s: EnsureWebhook = %v, %v; want refused", c.name, added, err)
			continue
		}
		if errors.Is(err, codehost.ErrNotFound) != c.notFound {
			t.Errorf("%s: error %v; ErrNotFound should be %v", c.name, err, c.notFound)
		}
		if c.secret != "" && strings.Contains(err.Error(), c.secret) {
			t.Errorf("%s: error holds the secret: %v", c.name, err)
		}
	}
	if got := f.made(); len(got) != 0 {
		t.Errorf("made %v; want nothing sent", got)
	}
}

func TestEnsureWebhookRefusalSaysWhatToDo(t *testing.T) {
	t.Parallel()
	for _, status := range []int{401, 403, 404, 400, 422, 500} {
		f := newHookFake(t, nil, status)
		added, err := f.a.EnsureWebhook(context.Background(), "101", hookURL, []byte(hookSecret), false)
		if err == nil || added {
			t.Fatalf("answered %d: EnsureWebhook = %v, %v; want an error, never added", status, added, err)
		}
		msg := err.Error()
		if strings.Contains(msg, hookSecret) || strings.Contains(msg, token) || strings.Contains(msg, "refused") {
			t.Errorf("answered %d: error %q holds a secret or GitLab's text", status, msg)
		}
		refusal := status == 401 || status == 403 || status == 404
		if refusal && (!strings.Contains(msg, "Connect the group again with a Maintainer account") || !errors.Is(err, codehost.ErrNotFound)) {
			t.Errorf("answered %d: error %q; want it to say to connect again with a Maintainer account", status, msg)
		}
		if logs := f.logs.String(); strings.Contains(logs, hookSecret) || strings.Contains(logs, token) {
			t.Errorf("answered %d: a log line holds a secret: %s", status, logs)
		}
	}
}

func TestEnsureWebhookWriteRefusedSaysWhatToDo(t *testing.T) {
	t.Parallel()
	for _, status := range []int{403, 422} {
		var mu sync.Mutex
		var calls []string
		srv, _ := fakeGitLabWith(t, func(w http.ResponseWriter, r *http.Request, p string) bool {
			if p != "/projects/101/hooks" {
				return false
			}
			mu.Lock()
			calls = append(calls, r.Method)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodGet {
				_ = json.NewEncoder(w).Encode([]any{})
				return true
			}
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "no " + hookSecret})
			return true
		})
		a := newAdapter(t, srv)
		logs := &bytes.Buffer{}
		a.http.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		added, err := a.EnsureWebhook(context.Background(), "101", hookURL, []byte(hookSecret), false)
		if err == nil || added || strings.Contains(err.Error(), hookSecret) || strings.Contains(err.Error(), token) {
			t.Errorf("add answered %d: EnsureWebhook = %v, %v; want a plain error, never added", status, added, err)
		}
		if err != nil && !strings.Contains(err.Error(), "connect the group again") && !strings.Contains(err.Error(), "Connect the group again") {
			t.Errorf("add answered %d: error %q doesn't say what to do", status, err)
		}
		if len(calls) != 2 {
			t.Errorf("add answered %d: made %v; want the list and one POST, never sent again", status, calls)
		}
		if strings.Contains(logs.String(), hookSecret) || strings.Contains(logs.String(), token) {
			t.Errorf("add answered %d: a log line holds a secret: %s", status, logs)
		}
	}
}

func TestEnsureWebhookNoConnectionSendsNothing(t *testing.T) {
	t.Parallel()
	f := newHookFake(t, nil, 0)
	f.a.token = func(context.Context) (string, error) { return "", errors.New("refresh failed for " + token) }
	added, err := f.a.EnsureWebhook(context.Background(), "101", hookURL, []byte(hookSecret), false)
	if !errors.Is(err, errToken) || added {
		t.Errorf("EnsureWebhook without a token = %v, %v; want errToken", added, err)
	}
	if got := f.made(); len(got) != 0 {
		t.Errorf("made %v; want nothing sent", got)
	}
}

// keptHook is one webhook the stateful fake keeps, with the token GitLab
// never shows back.
type keptHook struct {
	projectHook
	token string
}

// hookStore is a fake GitLab that keeps project 101's webhooks: it lists
// them without their tokens, adds them and updates them in place, and
// sends each event with the hook's own token in TokenHeader.
type hookStore struct {
	a     *Adapter
	logs  *bytes.Buffer
	mu    sync.Mutex
	hooks []keptHook
	puts  []string
}

func newHookStore(t *testing.T) *hookStore {
	t.Helper()
	s := &hookStore{logs: &bytes.Buffer{}}
	srv, _ := fakeGitLabWith(t, func(w http.ResponseWriter, r *http.Request, p string) bool {
		if !strings.HasPrefix(p, "/projects/101/hooks") {
			return false
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		var b hookBody
		if r.Method != http.MethodGet {
			if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return true
			}
		}
		set := func(h *keptHook) {
			id := h.ID
			h.projectHook = projectHook{ID: id, URL: b.URL, PushEvents: b.PushEvents, PushEventsBranchFilter: b.PushEventsBranchFilter,
				MergeRequestsEvents: b.MergeRequestsEvents, PipelineEvents: b.PipelineEvents, NoteEvents: b.NoteEvents,
				EnableSSLVerification: b.EnableSSLVerification}
			h.token = b.Token
		}
		switch {
		case r.Method == http.MethodGet && p == "/projects/101/hooks":
			out := []projectHook{}
			for _, h := range s.hooks {
				out = append(out, h.projectHook)
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodPost && p == "/projects/101/hooks":
			h := keptHook{projectHook: projectHook{ID: int64(len(s.hooks) + 1)}}
			set(&h)
			s.hooks = append(s.hooks, h)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(h.projectHook)
		case r.Method == http.MethodPut:
			for i := range s.hooks {
				if p == fmt.Sprintf("/projects/101/hooks/%d", s.hooks[i].ID) {
					set(&s.hooks[i])
					s.puts = append(s.puts, p)
					_ = json.NewEncoder(w).Encode(s.hooks[i].projectHook)
					return true
				}
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
		return true
	})
	s.a = newAdapter(t, srv)
	s.a.http.Log = slog.New(slog.NewTextHandler(s.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return s
}

// deliver is what GitLab sends from each hook at addr: its token in
// TokenHeader.
func (s *hookStore) deliver(addr string) []http.Header {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []http.Header
	for _, h := range s.hooks {
		if h.URL == addr {
			out = append(out, http.Header{TokenHeader: {h.token}})
		}
	}
	return out
}

func TestGitLabPassesTheWebhookKit(t *testing.T) {
	t.Parallel()
	codehosttest.RunHooker(t, func(t *testing.T) codehosttest.HookFixture {
		s := newHookStore(t)
		return codehosttest.HookFixture{
			Hooker: s.a, RepoID: "101", HookURL: hookURL,
			Deliver: func([]byte) []http.Header { return s.deliver(hookURL) },
		}
	})
}

func TestEnsureWebhookReplaceRewritesACompleteHookOnce(t *testing.T) {
	t.Parallel()
	const newSecret = "n3w-secret-fedcba9876543210fedcba98765432"
	for _, replace := range []bool{false, true} {
		s := newHookStore(t)
		ctx := context.Background()
		if wrote, err := s.a.EnsureWebhook(ctx, "101", hookURL, []byte(hookSecret), false); err != nil || !wrote {
			t.Fatalf("first EnsureWebhook = %v, %v; want the hook added", wrote, err)
		}
		wrote, err := s.a.EnsureWebhook(ctx, "101", hookURL, []byte(newSecret), replace)
		if err != nil || wrote != replace {
			t.Fatalf("replace %v: EnsureWebhook = %v, %v; want wrote %v", replace, wrote, err, replace)
		}
		want, wantPuts := hookSecret, 0
		if replace {
			want, wantPuts = newSecret, 1
		}
		if len(s.hooks) != 1 || s.hooks[0].token != want || !s.hooks[0].complete() {
			t.Errorf("replace %v: hooks %+v; want one complete hook with the %s secret", replace, s.hooks, map[bool]string{false: "old", true: "new"}[replace])
		}
		if len(s.puts) != wantPuts || (replace && s.puts[0] != "/projects/101/hooks/1") {
			t.Errorf("replace %v: updates %v; want %d of hook 1", replace, s.puts, wantPuts)
		}
		if logs := s.logs.String(); strings.Contains(logs, hookSecret) || strings.Contains(logs, newSecret) || strings.Contains(logs, token) {
			t.Errorf("replace %v: a log line holds a secret: %s", replace, logs)
		}
	}
}

func TestEnsureWebhookReplaceRewritesTheCompleteOneOfTwo(t *testing.T) {
	t.Parallel()
	// Two hooks at the address (made by hand): replacing rewrites the
	// complete one, the one sending events, and adds none.
	broken := fullHook(3)
	broken["note_events"] = false
	f := newHookFake(t, []any{broken, fullHook(4)}, 0)
	wrote, err := f.a.EnsureWebhook(context.Background(), "101", hookURL, []byte(hookSecret), true)
	if err != nil || !wrote {
		t.Fatalf("EnsureWebhook = %v, %v; want hook 4 updated", wrote, err)
	}
	if got := f.made(); len(got) != 2 || got[1] != "PUT /projects/101/hooks/4" {
		t.Fatalf("made %v; want the list, then a PUT of hook 4", got)
	}
	wantBody(t, f.bodies[1])
}

func TestEnsureWebhookReplaceRefusedSaysWhatToDo(t *testing.T) {
	t.Parallel()
	for _, status := range []int{403, 422} {
		srv, _ := fakeGitLabWith(t, func(w http.ResponseWriter, r *http.Request, p string) bool {
			if !strings.HasPrefix(p, "/projects/101/hooks") {
				return false
			}
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodGet {
				_ = json.NewEncoder(w).Encode([]any{fullHook(7)})
				return true
			}
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "no " + hookSecret})
			return true
		})
		a := newAdapter(t, srv)
		wrote, err := a.EnsureWebhook(context.Background(), "101", hookURL, []byte(hookSecret), true)
		if err == nil || wrote {
			t.Fatalf("update answered %d: EnsureWebhook = %v, %v; want an error, never wrote", status, wrote, err)
		}
		if msg := err.Error(); strings.Contains(msg, hookSecret) || strings.Contains(msg, token) || !strings.Contains(strings.ToLower(msg), "connect the group again") {
			t.Errorf("update answered %d: error %q; want plain words that say what to do", status, msg)
		}
	}
}

func TestCheckEventIsCheckWebhook(t *testing.T) {
	t.Parallel()
	var a *Adapter
	h := http.Header{TokenHeader: {hookSecret}}
	if err := a.CheckEvent(h, []byte("any body"), []byte(hookSecret)); err != nil {
		t.Errorf("CheckEvent with the hook's token = %v", err)
	}
	if err := a.CheckEvent(h, nil, []byte(hookSecret+"x")); !errors.Is(err, ErrBadToken) {
		t.Errorf("CheckEvent with another secret = %v; want ErrBadToken", err)
	}
}
