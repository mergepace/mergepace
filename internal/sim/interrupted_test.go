package sim

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/route"
)

// simStops keeps hand-offs and interrupted tasks in memory, as the database
// does (route.HandoffStore and route.InterruptedStore).
type simStops struct {
	mu       sync.Mutex
	handoffs []route.Handoff
	stops    interrupted.Memory
}

func (m *simStops) SaveHandoff(_ context.Context, _ string, h route.Handoff, _ time.Duration, _ int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.handoffs = append(slices.DeleteFunc(m.handoffs, func(o route.Handoff) bool { return strings.EqualFold(o.Task, h.Task) }), h)
	return nil
}

func (m *simStops) Handoffs(context.Context, string, int) ([]route.Handoff, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.handoffs), nil
}

func (m *simStops) EndHandoff(_ context.Context, _, task string, through time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.handoffs = slices.DeleteFunc(m.handoffs, func(h route.Handoff) bool { return strings.EqualFold(h.Task, task) && !h.SavedAt.After(through) })
	return nil
}

func (m *simStops) SaveInterrupted(_ context.Context, repo string, s interrupted.Stop, keep time.Duration, most int) (interrupted.Stop, error) {
	return m.stops.Save(repo, s, keep, most), nil
}

func (m *simStops) InterruptedTasks(_ context.Context, repo string, most int) ([]interrupted.Stop, error) {
	return m.stops.List(repo, most), nil
}

func (m *simStops) EndInterrupted(_ context.Context, repo, task string, through time.Time) error {
	m.stops.End(repo, task, through)
	return nil
}

// A run stopped at each step of its work (docs/design/resume/README.md,
// section 7; #1467) with its claim still held, on the real server against
// the fake code host: nothing edited, edited, committed (nothing reaches
// the host), pushed, and with its pull request open. Each time the task is
// continued: the next builder gets it first (before #1, which comes first
// otherwise) with the stop saved and its push seen, or, with its pull
// request open, the pull request still holds it (its fixes go on there)
// and nothing is saved.
func TestStoppedRunIsContinued(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"nothing edited", "edited", "committed", "pushed", "pull request open"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			clk := newClock()
			h := newHost(clk.now, HostLimits{}, CI{RunTime: 10 * time.Minute, Runners: 2}, 1)
			defer h.Close()
			h.addRepo("acme/app", []string{"a"}, 2, "agent-ready")
			ccfg := config.Default()
			ccfg.Tasks.Label = "agent-ready"
			app, _, err := newServer(h, clk, ccfg, slog.New(slog.NewTextHandler(io.Discard, nil)), "9f1c2e7a4b6d8053e1a7c9b2d4f60817a3c5e7092b4d6f81c3e5a7092b4d6f81")
			if err != nil {
				t.Fatal(err)
			}
			stops := &simStops{}
			app.Router.Handoffs = stops
			app.APIToken = "secret"
			api := httptest.NewServer(app.Handler())
			defer api.Close()

			claim := callSim(t, api.URL+"/api/v1/claim", map[string]any{"repo": "acme/app", "agent": "builder-s-00000000a1", "task": "#2", "paths": []string{"a/**"}})
			named, _ := claim["branch"].(string)
			if claim["status"] != "assigned" || named == "" {
				t.Fatalf("claim: %v", claim)
			}
			var head string
			switch step {
			case "pushed", "pull request open":
				h.mu.Lock()
				rp := h.repos["acme/app"]
				head = rp.newSHA()
				rp.branches[named] = &branch{head: head}
				h.mu.Unlock()
			}
			if step == "pull request open" {
				pr := map[string]any{"title": "Task 2", "body": "Fixes #2", "head": named, "sim_files": []string{"a/main.go"}}
				if code := hostPost(t, h, "/repos/acme/app/pulls", pr); code != http.StatusCreated {
					t.Fatalf("opening the pull request: %d", code)
				}
			}
			// The run stops: its claim runs out with no word from it.
			clk.add(2*time.Hour + time.Minute)
			app.Router.Leases.Expire(clk.now())
			if err := app.WaitBackground(ctx); err != nil {
				t.Fatal(err)
			}
			clk.add(10 * time.Minute) // past the hold after a release
			app.Router.Invalidate("acme/app")

			got := callSim(t, api.URL+"/api/v1/next", map[string]any{"repo": "acme/app", "agent": "builder-2"})
			task, _ := got["task"].(map[string]any)
			list := stops.stops.List("acme/app", 10)
			if step == "pull request open" {
				if len(list) != 0 || (task != nil && task["ref"] == "#2") {
					t.Fatalf("with its pull request open: next %v, stops %+v; want #2 left to its pull request and nothing saved", got, list)
				}
				return
			}
			if task == nil || task["ref"] != "#2" {
				t.Fatalf("next: %v, want #2 continued first", got)
			}
			if len(list) != 1 || list[0].Task != "#2" || list[0].Why != interrupted.WhyQuiet || list[0].Head != head || list[0].Start != "s-00000000a1" {
				t.Fatalf("stops %+v, want #2 stopped quiet with head %q", list, head)
			}
		})
	}
}

// callSim posts body to the server's agent API with its access key and
// returns the answer.
func callSim(t *testing.T, url string, body any) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("%s: %d, %v", url, resp.StatusCode, err)
	}
	return out
}

// hostPost posts body to the fake code host as Mergepace and returns the
// status.
func hostPost(t *testing.T, h *Host, path string, body any) int {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, h.URL()+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+serverToken)
	resp, err := h.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}
