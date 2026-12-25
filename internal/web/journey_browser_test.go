package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/oauth"
)

// TestJourneyBrowser follows a person through the two things a new team does
// first, in a real browser (e2e/journey.mjs): a first run to done, then a task
// added, taken by an agent, its pull request's tests passing and its merge,
// with Today and Work showing each step; a second pass signs in as someone who
// may only read and finds nothing that changes anything. It runs only with
// MERGEPACE_E2E=1 (e2e/README.md).
//
// The script asks this test, by name, for each thing the agent and the code
// host do (E2E_STEPS): the browser never touches them.
func TestJourneyBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()

	first, firstApp, firstH, _, _ := firstApp(t)
	person, _ := signIn(t, first, "good")
	tp := newTaskPageTest(t, "admin")
	tp.app.WebhookSecret = "s3cret" // before the first request: the merge arrives as a webhook
	// The reader's site has a task and a pull request to look at, and octo may only read.
	reader := newTaskPageTest(t, "admin")
	if code, _, body := reader.post("add", url.Values{"title": {"Add a footer"}, "paths": {"docs/**"}}, ""); code != http.StatusSeeOther {
		t.Fatalf("add a task for the reader's site: %d\n%s", code, body)
	}
	reader.perm("read")

	agentKey, _, _ := listed(t, firstApp)(firstApp.Tokens.Make("acme/app", "octo", time.Now()))

	var mu sync.Mutex
	var ref string // the task the agent took
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	steps := map[string]func() error{
		// First run: GitHub's App is installed, then an agent connects.
		"first task": func() error {
			firstApp.Events.Add(events.Event{Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-1", Task: "#12"})
			return nil
		},
		"install": func() error { firstH.installed.Store(true); return nil },
		"connect": func() error {
			req, _ := http.NewRequest(http.MethodPost, first.URL+"/api/v1/next", strings.NewReader(`{"repo":"acme/app","agent":"octo/builder-1"}`))
			req.Header.Set("Authorization", "Bearer "+agentKey)
			resp, err := webhookClient.Do(req)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return stepError("connect", resp.StatusCode, "")
			}
			return nil
		},
		// The agent asks for work and gets the task that was added.
		"agent": func() error {
			for _, tl := range tp.app.mcpTools(nil) {
				if tl.Name != "next_task" {
					continue
				}
				out, err := tl.Call(octo, json.RawMessage(`{"repo":"acme/app","agent":"builder-1"}`))
				if err != nil {
					return err
				}
				b, _ := json.Marshal(out)
				var r struct{ Task struct{ Ref string } }
				if err := json.Unmarshal(b, &r); err != nil || r.Task.Ref == "" {
					return stepError("agent", 0, string(b))
				}
				mu.Lock()
				ref = r.Task.Ref
				mu.Unlock()
				tp.app.forgetLive()
				return nil
			}
			return stepError("agent", 0, "no next_task tool")
		},
		// The agent's pull request is open and its tests are still running.
		"pull request": func() error { return journeyPull(tp, &mu, &ref, "pending", "") },
		// Its tests pass and a reviewer with write access approves that commit.
		"tests pass": func() error {
			return journeyPull(tp, &mu, &ref, "success",
				`[{"state":"APPROVED","commit_id":"abc123","user":{"login":"rev"},"submitted_at":"2026-11-01T10:00:00Z"}]`)
		},
		// It merges: the code host says so by webhook, as it does.
		"merge": func() error {
			mu.Lock()
			task := ref
			mu.Unlock()
			at := `"` + time.Now().UTC().Format(time.RFC3339) + `"`
			body := `{"action":"closed","repository":{"full_name":"acme/app","default_branch":"main"},"pull_request":{"number":42,"closed_at":` + at +
				`,"title":"Add a footer","body":"Fixes ` + task + `","merged":true,"base":{"ref":"main"},"head":{"ref":"` + task + `","repo":{"full_name":"acme/app"}}}}`
			if code := deliver(t, tp.srv.URL, "pull_request", body, sign("s3cret", body)); code != http.StatusNoContent {
				return stepError("merge", code, "")
			}
			settleBackground(t, tp.app)
			tp.app.forgetLive()
			return nil
		},
	}
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		do, ok := steps[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if err := do(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(control.Close)

	runE2E(t, "journey.mjs", "E2E_STEPS="+control.URL,
		"E2E_FIRST_BASE="+first.URL, "E2E_FIRST_COOKIE="+cookieLine(first.URL, person),
		"E2E_BASE="+tp.srv.URL, "E2E_COOKIE="+cookieLine(tp.srv.URL, tp.c),
		"E2E_READER_BASE="+reader.srv.URL, "E2E_READER_COOKIE="+cookieLine(reader.srv.URL, reader.c))
}

// journeyPull sets pull request 42 to the agent's branch for the task it took,
// with CI at ci and reviews as the code host lists them, and has the cards
// read again.
func journeyPull(tp *taskPageTest, mu *sync.Mutex, ref *string, ci, reviews string) error {
	mu.Lock()
	task := *ref
	mu.Unlock()
	tp.h.mu.Lock()
	tp.h.ref, tp.h.body, tp.h.ci = task, "Fixes "+task+"\n\nTests: none\nDocs: none", ci
	if reviews != "" {
		tp.h.reviews = reviews
	}
	tp.h.mu.Unlock()
	tp.app.forgetMerge("acme/app")
	tp.app.forgetPR("acme/app", 42)
	tp.app.forgetLive()
	return nil
}

// stepError is why a step the script asked for failed, in words the script
// prints beside the step's name.
func stepError(step string, code int, out string) error {
	return &journeyError{step: step, code: code, out: out}
}

type journeyError struct {
	step string
	code int
	out  string
}

func (e *journeyError) Error() string {
	return "step " + e.step + " failed (" + http.StatusText(e.code) + "): " + e.out
}
