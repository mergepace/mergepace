package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// With the server's built-in rules and nothing saved, risky files need a
// reviewer agent while nobody besides the opener can approve, and 1 person
// once someone can or while that can't be read (fail closed). Rules saved
// for the repository, or written in the server's file, are never changed
// (#391; ui design, "Rules: who can approve").
func TestCanMergeRiskyFilesWhereNobodyElseCanApprove(t *testing.T) {
	t.Parallel()

	var (
		mu    sync.Mutex
		clock = time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
		list  []string
		fail  error
		reads int
	)
	srv, app, h := mergeSite(t)
	app.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	app.approversFn = func(context.Context, string, string) ([]string, error) {
		mu.Lock()
		defer mu.Unlock()
		reads++
		return slices.Clone(list), fail
	}
	set := func(f func()) { mu.Lock(); f(); mu.Unlock(); app.forgetMerge("acme/app") }
	h.mu.Lock()
	h.files = `[{"filename":"internal/auth/login.go"}]`
	h.mu.Unlock()
	ask := func(name string, kind string, people float64, why string) {
		t.Helper()
		code, out := canMerge(t, srv.URL, 42)
		o, _ := out["outcome"].(map[string]any)
		if code != http.StatusOK || out["rule_name"] != "Risky files" || out["allowed"] != false || o["kind"] != kind {
			t.Fatalf("%s: %d %v", name, code, out)
		}
		if p, _ := o["people"].(float64); p != people {
			t.Errorf("%s: people %v, want %v", name, o["people"], people)
		}
		if w, _ := out["why"].(string); !strings.Contains(w, why) {
			t.Errorf("%s: why %q, want it to say %q", name, w, why)
		}
	}

	// Only the opener can approve: a reviewer agent.
	set(func() { list = []string{"octo"} })
	ask("count 0", mergerule.ReviewerAgent, 0, soloAgentWhy)
	// Someone else can, read once the kept count is older than its 15
	// minutes: 1 person again.
	set(func() { list, clock = []string{"octo", "alice"}, clock.Add(approversTTL) })
	ask("count 1", mergerule.People, 1, soloPeopleWhy)
	// The count can't be read: 1 person (fail closed).
	set(func() { list, fail, clock = []string{"octo"}, errors.New("down"), clock.Add(approversTTL) })
	ask("failed read", mergerule.People, 1, soloUnknownWhy)
	// The list is too long to count: unknown, never 0.
	set(func() { fail, clock = github.ErrApproversUnknown, clock.Add(approversTTL) })
	ask("too many to count", mergerule.People, 1, soloUnknownWhy)
	set(func() { fail, clock = nil, clock.Add(approversTTL) })
	ask("count 0 again", mergerule.ReviewerAgent, 0, soloAgentWhy)

	// A change that touches no risky file doesn't read the count.
	set(func() { reads, clock = 0, clock.Add(approversTTL) })
	h.mu.Lock()
	h.files = `[{"filename":"web/app.ts"}]`
	h.mu.Unlock()
	app.forgetMerge("acme/app")
	if _, out := canMerge(t, srv.URL, 42); out["rule_name"] == "Risky files" || strings.Contains(out["why"].(string), "Risky files and open") {
		t.Errorf("not risky: %v", out)
	}
	mu.Lock()
	if reads != 0 {
		t.Errorf("not risky: %d reads of who can approve, want 0", reads)
	}
	mu.Unlock()
	h.mu.Lock()
	h.files = `[{"filename":"internal/auth/login.go"}]`
	h.mu.Unlock()

	// The server's file writes its rules (the same preset): never changed.
	app.Config.MergeWritten = true
	app.forgetMerge("acme/app")
	if _, out := canMerge(t, srv.URL, 42); out["outcome"].(map[string]any)["kind"] != mergerule.People || strings.Contains(out["why"].(string), "Risky files and open") {
		t.Errorf("rules in the server's file: %v", out)
	}
	app.Config.MergeWritten = false

	// Rules saved for the repository (the same as the built-in ones):
	// never changed, count 0 or not.
	saved := mergerule.Default()
	st := settings.From("acme/app", app.Settings.Base)
	st.Merge, st.UpdatedAt = &saved, time.Now()
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	app.forgetMerge("acme/app")
	if _, out := canMerge(t, srv.URL, 42); out["outcome"].(map[string]any)["kind"] != mergerule.People || strings.Contains(out["why"].(string), "Risky files and open") {
		t.Errorf("saved rules: %v", out)
	}
}

// A decision kept is never older than the count it read, so a change in
// who can approve reaches the next decision within the count's own 15
// minutes (#391).
func TestMergeCacheNoLongerThanTheApproverCount(t *testing.T) {
	t.Parallel()
	if mergeCacheFor > approversTTL {
		t.Fatalf("decisions kept %v, longer than the count of who can approve (%v)", mergeCacheFor, approversTTL)
	}
}
