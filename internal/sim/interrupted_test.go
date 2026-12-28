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
	"github.com/mergepace/mergepace/internal/savework"
)

// simStops keeps hand-offs and interrupted tasks in memory, as the database
// does (route.HandoffStore and route.InterruptedStore).
type simStops struct {
	mu       sync.Mutex
	handoffs []route.Handoff
	interrupted.Memory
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
			list := stops.List("acme/app", 10)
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

// simPushes keeps the last push to each branch in memory, as the database
// does (web.BranchPushStore).
type simPushes struct {
	mu   sync.Mutex
	list []savework.Push
}

func (p *simPushes) SaveBranchPush(_ context.Context, repo, branch string, at time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.list = append(slices.DeleteFunc(p.list, func(o savework.Push) bool { return o.Repo == repo && o.Branch == branch }), savework.Push{Repo: repo, Branch: branch, At: at})
	return nil
}

func (p *simPushes) DropBranchPush(_ context.Context, repo, branch string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.list = slices.DeleteFunc(p.list, func(o savework.Push) bool { return o.Repo == repo && o.Branch == branch })
	return nil
}

func (p *simPushes) BranchPushes(context.Context, string, string) (map[string]time.Time, error) {
	return nil, nil
}

func (p *simPushes) PushesUnder(_ context.Context, repo, prefix string, before time.Time, _ int) ([]savework.Push, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := slices.DeleteFunc(slices.Clone(p.list), func(o savework.Push) bool {
		return (repo != "" && o.Repo != repo) || !strings.HasPrefix(o.Branch, prefix) || !o.At.Before(before)
	})
	slices.SortFunc(out, func(a, b savework.Push) int { return a.At.Compare(b.At) })
	return out, nil
}

// A run stopped between two saves (docs/design/resume/README.md, section 7;
// #1473), with a commit of its own pushed before them: the next builder is
// told to go on from the last save, with the files it holds and the ones it
// left out, not from the push or the save before. The run that stopped wakes
// up later and is told its task went on, whichever call it makes first.
func TestStoppedBetweenTwoSaves(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"renew", "add files"} {
		t.Run(first, func(t *testing.T) {
			t.Parallel()
			clk := newClock()
			h := newHost(clk.now, HostLimits{}, CI{RunTime: 10 * time.Minute, Runners: 2}, 1)
			defer h.Close()
			h.addRepo("acme/app", []string{"a"}, 2, "agent-ready")
			ccfg := config.Default()
			ccfg.Tasks.Label = "agent-ready"
			ccfg.SaveWork = config.SaveWorkOn
			app, _, err := newServer(h, clk, ccfg, slog.New(slog.NewTextHandler(io.Discard, nil)), "9f1c2e7a4b6d8053e1a7c9b2d4f60817a3c5e7092b4d6f81c3e5a7092b4d6f81")
			if err != nil {
				t.Fatal(err)
			}
			app.Router.Handoffs = &simStops{}
			app.BranchPushes = &simPushes{}
			app.APIToken = "secret"
			api := httptest.NewServer(app.Handler())
			defer api.Close()

			claim := callSim(t, api.URL+"/api/v1/claim", map[string]any{"repo": "acme/app", "agent": "builder-s-00000000a1", "task": "#2", "paths": []string{"a/**"}})
			named, _ := claim["branch"].(string)
			saved, _ := claim["saved_branch"].(string)
			held, _ := claim["lease"].(map[string]any)
			if claim["status"] != "assigned" || named == "" || saved == "" || held == nil || claim["resume_note"] != nil {
				t.Fatalf("claim: %v, want a saved branch and no resume note", claim)
			}
			// A commit, then two saves. The edits after the second are lost.
			put := func(on, parent, message string, files ...string) string {
				h.mu.Lock()
				defer h.mu.Unlock()
				rp := h.repos["acme/app"]
				if parent == "" {
					parent = rp.mainSHA
				}
				sha := rp.newSHA()
				rp.made[sha] = madeCommit{message: message, parents: []string{parent, rp.mainSHA}, files: files}
				rp.branches[on] = &branch{head: sha}
				return sha
			}
			pushed := put(named, "", "Half of it", "a/one.go")
			put(saved, pushed, "Save 1", "a/one.go", "a/two.go")
			clk.add(5 * time.Minute)
			last := put(saved, pushed, "Save 2\n\n"+savework.LineLeftOut+": a/.env (may hold a secret)", "a/one.go", "a/two.go", "a/three.go")

			clk.add(2*time.Hour + time.Minute)
			app.Router.Leases.Expire(clk.now())
			if err := app.WaitBackground(context.Background()); err != nil {
				t.Fatal(err)
			}
			clk.add(10 * time.Minute)
			app.Router.Invalidate("acme/app")

			got := callSim(t, api.URL+"/api/v1/next", map[string]any{"repo": "acme/app", "agent": "builder-2"})
			task, _ := got["task"].(map[string]any)
			note, _ := got["resume_note"].(string)
			if task == nil || task["ref"] != "#2" {
				t.Fatalf("next: %v, want #2 continued first", got)
			}
			for _, want := range []string{"Start from its saved branch " + saved + " (commit " + last[:12], "a/one.go", "a/three.go", "a/.env (may hold a secret)"} {
				if !strings.Contains(note, want) {
					t.Errorf("the note lacks %q:\n%s", want, note)
				}
			}
			if own, _ := got["saved_branch"].(string); own == "" || own == saved {
				t.Errorf("the next claim saves to %q, want a branch of its own", own)
			}

			// The first run's credits are back: its first call says stop.
			var woke map[string]any
			if first == "renew" {
				woke = callSim(t, api.URL+"/api/v1/renew", map[string]any{"lease_id": held["id"]})
			} else {
				woke = callSim(t, api.URL+"/api/v1/add-files", map[string]any{"lease_id": held["id"], "paths": []string{"b/x.go"}})
			}
			if woke["stop"] != "taken_over" {
				t.Errorf("the run that woke up was told %v, want stop taken_over", woke)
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
