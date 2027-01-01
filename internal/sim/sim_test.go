package sim

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
)

// The long runs (1, 10 and 100 agents over 8 simulated hours): go test
// ./internal/sim -run TestScale -sim.long -v
var long = flag.Bool("sim.long", false, "run the simulator at 1, 10 and 100 agents")

// TestSmoke is the short run every test run makes: a few agents for a few
// hours, through the real server and dispatcher.
// TestMainRedIsFixed: main goes red at the second merge and the fake fixer's
// pull request lands, so main isn't red for long (#3068). Without the
// fixer's branch, its file or the claim events, main stays red for hours.
func TestMainRedIsFixed(t *testing.T) {
	t.Parallel()
	cfg := Defaults()
	cfg.Agents, cfg.Hours = 3, 5
	cfg.MainRedAt, cfg.FailRate, cfg.CI.FailRate, cfg.CI.FlakyRate = 2, 0, 0, 0
	rep, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("main red %.0f minutes, longest %.0f", rep.MainRedMinutes, rep.MainRedLongest)
	if rep.MainRedMinutes == 0 {
		t.Fatalf("main never went red, the test shows nothing:\n%s", rep.Text())
	}
	if rep.MainRedLongest > 120 {
		t.Errorf("main stayed red for %.0f minutes:\n%s", rep.MainRedLongest, rep.Text())
	}
}

func TestSmoke(t *testing.T) {
	cfg := Defaults()
	cfg.Agents, cfg.Hours = 3, 8
	rep, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	text := rep.Text()
	if rep.Merges == 0 || rep.MergesPerHour <= 0 || rep.TimeToMerge.N != rep.Merges {
		t.Errorf("no merges:\n%s", text)
	}
	if rep.AgentRuns["builder task"] == 0 || rep.AgentRuns["reviewer review"] == 0 {
		t.Errorf("the dispatcher started no builder or no reviewer:\n%s", text)
	}
	if rep.NextAnswers["assigned"] == 0 {
		t.Errorf("no task was handed out:\n%s", text)
	}
	// With CI failing on some pushes, someone must be started to fix them
	// (#1833: claims on the real clock made every given-back claim "just
	// given back" for ever, and no run ever started a fixer).
	if rep.AgentRuns["builder fix"] == 0 {
		t.Errorf("pull requests had failing tests and no builder was started to fix one:\n%s", text)
	}
	// A red main is fixed, not left: it must not stay red for over 2
	// simulated hours (a fixer's pull request that can't merge, or a lost
	// fix branch, left it red for the rest of the run, #3068).
	if rep.MainRedLongest > 120 {
		t.Errorf("main stayed red for %.0f minutes in one repository:\n%s", rep.MainRedLongest, text)
	}
	if rep.Starts == 0 || !strings.Contains(text, "refused for no free agent") {
		t.Errorf("the report lacks the refused starts line:\n%s", text)
	}
	// Every call Mergepace makes is one the fake host knows: a 404 here
	// means the server reads something new, and the host needs it too.
	if len(rep.UnknownHost) > 0 {
		t.Errorf("calls the fake host doesn't serve:\n%s", text)
	}
	for e := range rep.Errors {
		if !strings.Contains(e, "/api/v1/release: 404") {
			t.Errorf("error %q:\n%s", e, text)
		}
	}
	if len(rep.Installations) != 1 || rep.Installations[0].Calls == 0 || rep.Installations[0].AgentCalls == 0 {
		t.Errorf("installations: %+v", rep.Installations)
	}
	if rep.DBQueries == 0 || rep.HeapPeakMB <= 0 {
		t.Errorf("no database queries or memory measured:\n%s", text)
	}
	for _, want := range []string{"Merges:", "Time to merge", "Waits by cause:", "CI runs waiting for a runner",
		"Code host calls by Mergepace, per installation:", "Server: CPU", "Database queries:"} {
		if !strings.Contains(text, want) {
			t.Errorf("the report lacks %q:\n%s", want, text)
		}
	}
}

// TestHourlyLimit: with a tiny hourly budget Mergepace is refused, and the
// run still finishes and reports it.
func TestHourlyLimit(t *testing.T) {
	cfg := Defaults()
	cfg.Agents, cfg.Hours = 2, 2
	cfg.Limits.Hourly = 40
	rep, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Mergepace holds its own calls back before the budget is used up,
	// so the host may never have to refuse one.
	in := rep.Installations[0]
	held := in.Limited > 0
	for e := range rep.Errors {
		held = held || strings.Contains(e, "API limit")
	}
	if !held {
		t.Fatalf("Mergepace neither held back nor was refused:\n%s", rep.Text())
	}
	if in.Counted > 3*cfg.Limits.Hourly {
		t.Errorf("%d counted calls in 2 hours over a budget of %d an hour:\n%s", in.Counted, cfg.Limits.Hourly, rep.Text())
	}
}

// TestCodeHostHolds: both code host holds reach the dispatcher (#573).
// HostLimitRate is the share of runs stopped, however many steps a run
// takes: it is rolled once, when the run starts, not on each step
// (#1419). A run that isn't picked is never stopped by it later; one that
// is stops at its first step.
func TestHostLimitRolledOncePerRun(t *testing.T) {
	s := &runState{cfg: Config{HostLimitRate: 0.99, HostLimitReset: time.Hour}, clock: &clock{t: time.Unix(0, 0)},
		store: newMemStore(), rng: rand.New(rand.NewPCG(1, 2))}
	free := &agent{id: "s-free", repo: "acme/app", state: stDone} // stDone: a step that does nothing
	for range 50 {
		s.step(context.Background(), free)
	}
	if s.limited != 0 {
		t.Fatalf("a run not picked at its start was stopped %d times", s.limited)
	}
	picked := &agent{id: "s-picked", repo: "acme/app", state: stDone, hostLimited: true}
	s.step(context.Background(), picked)
	if s.limited != 1 || s.failed != 1 || picked.state != stDone {
		t.Fatalf("picked run: limited %d, failed %d", s.limited, s.failed)
	}
}

// Mergepace's own budget running low holds new work; agent runs stopped by
// the code host's limit hold their launchers until the reset.
func TestCodeHostHolds(t *testing.T) {
	low := Defaults()
	low.Agents, low.Hours, low.FailRate = 2, 2, 0
	// Well under the ~39 counted calls an hour the scenario makes, so the
	// budget is too small in every hour window (40 was flaky, #1419).
	low.Limits.Hourly = 25
	rep, err := Run(context.Background(), low)
	if err != nil {
		t.Fatal(err)
	}
	if rep.HeldCodes["code_host_limit"] == 0 {
		t.Errorf("a low budget held no new work:\n%s", rep.Text())
	}
	found := false
	for why := range rep.Held {
		found = found || strings.HasPrefix(why, "The code host is limiting Mergepace's requests until")
	}
	if !found {
		t.Errorf("no hold says the budget is low:\n%s", rep.Text())
	}

	// Builders start side by side (MinAgents), and most runs are stopped
	// by the code host's limit: every launcher ends up waiting.
	lim := Defaults()
	lim.Agents, lim.Hours, lim.FailRate, lim.MinAgents = 3, 2, 0, 3
	lim.HostLimitRate, lim.HostLimitReset = 0.9, time.Hour
	rep, err = Run(context.Background(), lim)
	if err != nil {
		t.Fatal(err)
	}
	if rep.HostLimited == 0 || !strings.Contains(rep.Text(), "stopped by the code host's limit") {
		t.Fatalf("no run was stopped by the code host's limit:\n%s", rep.Text())
	}
	if rep.HeldCodes["code_host_limit"] == 0 {
		t.Errorf("launchers whose runs hit the limit weren't held:\n%s", rep.Text())
	}
	// A launcher waits an hour after a limited run: over 2 hours, each of
	// the 3 launchers runs at most 3 times (at the start, after 1 h, 2 h).
	if rep.HostLimited > 3*3 {
		t.Errorf("%d limited runs, at most 9 expected while launchers wait:\n%s", rep.HostLimited, rep.Text())
	}
	// Without the option nothing is held for it.
	if rep, err = Run(context.Background(), func() Config { c := lim; c.HostLimitRate = 0; return c }()); err != nil {
		t.Fatal(err)
	} else if rep.HostLimited != 0 || rep.HeldCodes["code_host_limit"] != 0 {
		t.Errorf("held for the code host without a limit:\n%s", rep.Text())
	}
}

func TestOrgs(t *testing.T) {
	cfg := Defaults()
	cfg.Agents, cfg.Repos, cfg.Orgs, cfg.Hours = 4, 4, 2, 1
	rep, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Installations) != 2 || rep.Installations[0].Owner != "org1" || rep.Installations[1].Owner != "org2" {
		t.Fatalf("installations: %+v", rep.Installations)
	}
}

func TestConfigCheck(t *testing.T) {
	for name, change := range map[string]func(*Config){
		"no agents":   func(c *Config) { c.Agents = 0 },
		"no repos":    func(c *Config) { c.Repos = 0 },
		"orgs":        func(c *Config) { c.Orgs = 2 },
		"hours":       func(c *Config) { c.Hours = 0 },
		"too long":    func(c *Config) { c.Hours = 200 },
		"step":        func(c *Config) { c.Step = time.Millisecond },
		"rate":        func(c *Config) { c.CI.FlakyRate = 1 },
		"limit rate":  func(c *Config) { c.HostLimitRate = 1 },
		"workers":     func(c *Config) { c.Workers = -1 },
		"task time":   func(c *Config) { c.TaskTime = -time.Minute },
		"tasks a run": func(c *Config) { c.TasksPerRun = -1 },
	} {
		cfg := Defaults()
		change(&cfg)
		if _, err := Run(context.Background(), cfg); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// hostCall calls the fake host as Mergepace (or, with tok, someone else).
func hostCall(t *testing.T, h *Host, method, path, tok, etag string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(method, h.URL()+path, strings.NewReader(`{}`))
	req.Header.Set("Authorization", "token "+tok)
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := h.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

func TestHostLimits(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	h := newHost(func() time.Time { return now }, HostLimits{Hourly: 5, WritesPerMinute: 2}, CI{RunTime: time.Minute}, 1)
	defer h.Close()
	h.addRepo("acme/app", []string{"a"}, 1, "agent-ready")

	// A read answered again with its ETag is a 304, not counted.
	r := hostCall(t, h, http.MethodGet, "/repos/acme/app/issues", serverToken, "")
	etag := r.Header.Get("ETag")
	if r.StatusCode != 200 || etag == "" || r.Header.Get("X-RateLimit-Remaining") != "4" {
		t.Fatalf("first read: %d, ETag %q, remaining %q", r.StatusCode, etag, r.Header.Get("X-RateLimit-Remaining"))
	}
	if r = hostCall(t, h, http.MethodGet, "/repos/acme/app/issues", serverToken, etag); r.StatusCode != http.StatusNotModified {
		t.Fatalf("read with its ETag: %d", r.StatusCode)
	}
	// Writes: two a minute, then the secondary limit.
	for i := range 3 {
		r = hostCall(t, h, http.MethodPost, "/repos/acme/app/issues/1/comments", serverToken, "")
		if want := []int{201, 201, 403}[i]; r.StatusCode != want {
			t.Fatalf("write %d: %d, want %d", i+1, r.StatusCode, want)
		}
	}
	if r.Header.Get("Retry-After") == "" {
		t.Error("a secondary limit answer without Retry-After")
	}
	// The agents' token isn't counted against Mergepace's limits.
	if r = hostCall(t, h, http.MethodPost, "/repos/acme/app/issues/1/comments", agentToken, ""); r.StatusCode != 201 {
		t.Fatalf("agent's write: %d", r.StatusCode)
	}
	// The hourly budget: 5 counted calls (the 304 isn't one), then refused.
	hostCall(t, h, http.MethodGet, "/repos/acme/app", serverToken, "")
	if r = hostCall(t, h, http.MethodGet, "/repos/acme/app/pulls", serverToken, ""); r.StatusCode != 403 || r.Header.Get("X-RateLimit-Remaining") != "0" {
		t.Fatalf("over the hourly budget: %d, remaining %q", r.StatusCode, r.Header.Get("X-RateLimit-Remaining"))
	}
	in := h.installs["acme"]
	if in.calls != 7 || in.notModified != 1 || in.limited != 2 || in.secondary != 1 || in.agentCalls != 1 {
		t.Fatalf("counts: %+v", *in)
	}
}

func TestHostCI(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	h := newHost(clock, HostLimits{}, CI{RunTime: 10 * time.Minute, Runners: 1}, 1)
	defer h.Close()
	h.addRepo("acme/app", []string{"a"}, 0, "agent-ready")
	h.mu.Lock()
	rp := h.repos["acme/app"]
	h.pushLocked(rp, "s1", "b1", true)
	h.pushLocked(rp, "s2", "b2", false)
	h.mu.Unlock()
	if rp.runs[0].started.IsZero() || !rp.runs[1].started.IsZero() {
		t.Fatal("one runner: the first run starts, the second waits")
	}
	now = now.Add(20 * time.Minute)
	h.tick()
	if rp.runs[0].conclude != "failure" || rp.runs[1].started.IsZero() {
		t.Fatalf("after the first run: %+v, %+v", *rp.runs[0], *rp.runs[1])
	}
	if len(h.waits) != 2 || h.waits[1] != 20*time.Minute {
		t.Fatalf("runner waits: %v", h.waits)
	}
}

// TestScale runs 1, 10 and 100 agents, each within 5 minutes.
func TestScale(t *testing.T) {
	if !*long {
		t.Skip("the long runs need -sim.long")
	}
	for _, c := range []struct{ agents, repos int }{{1, 1}, {10, 2}, {100, 10}} {
		cfg := Defaults()
		cfg.Agents, cfg.Repos = c.agents, c.repos
		start := time.Now()
		rep, err := Run(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); took > 5*time.Minute {
			t.Errorf("%d agents took %s, over 5 minutes", c.agents, took)
		}
		if rep.Merges == 0 {
			t.Errorf("%d agents: no merges", c.agents)
		}
		t.Logf("\n%s", rep.Text())
	}
}

// TestFirstRunFails: a new repository whose first builder run ends without a
// pull request still gets more builders and merges (#1417).
func TestFirstRunFails(t *testing.T) {
	cfg := Defaults()
	cfg.Agents, cfg.Hours, cfg.Seed = 2, 3, 1
	cfg.FailFirst, cfg.FailRate = true, 0
	rep, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.AgentRuns["builder task"] < 2 || rep.Merges == 0 {
		t.Errorf("a failed first builder stopped the repository:\n%s", rep.Text())
	}
}

// Mergepace's calls in flight at once are capped per installation (a
// secondary limit); the agents' own calls and other installations aren't
// counted against it.
func TestHostCallsAtOnce(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	h := newHost(func() time.Time { return now }, HostLimits{Concurrent: 2}, CI{RunTime: time.Minute}, 1)
	defer h.Close()
	h.addRepo("acme/app", []string{"a"}, 1, "agent-ready")
	h.addRepo("other/app", []string{"a"}, 1, "agent-ready")
	hostCall(t, h, http.MethodGet, "/repos/acme/app", serverToken, "")
	// setInFlight checks that the calls made ended on the host's side
	// before their answers arrived (a client's next call at once isn't
	// counted twice), then sets how many are in flight.
	setInFlight := func(n int) {
		t.Helper()
		h.mu.Lock()
		defer h.mu.Unlock()
		in := h.installs["acme"]
		if in.inFlight != 0 {
			t.Fatalf("%d calls still in flight after their answers arrived", in.inFlight)
		}
		in.inFlight = n
	}
	// Two more of Mergepace's calls to acme are in flight.
	setInFlight(2)
	r := hostCall(t, h, http.MethodGet, "/repos/acme/app/issues", serverToken, "")
	if r.StatusCode != http.StatusForbidden || r.Header.Get("Retry-After") == "" {
		t.Fatalf("a third call at once: %d, Retry-After %q", r.StatusCode, r.Header.Get("Retry-After"))
	}
	if r = hostCall(t, h, http.MethodGet, "/repos/acme/app/issues", agentToken, ""); r.StatusCode != 200 {
		t.Fatalf("an agent's call: %d", r.StatusCode)
	}
	if r = hostCall(t, h, http.MethodGet, "/repos/other/app", serverToken, ""); r.StatusCode != 200 {
		t.Fatalf("another installation's call: %d", r.StatusCode)
	}
	h.mu.Lock()
	secondary := h.installs["acme"].secondary
	h.installs["acme"].inFlight -= 2 // the two set above end
	h.mu.Unlock()
	if secondary != 1 {
		t.Fatalf("%d secondary-limit answers, want 1", secondary)
	}
	setInFlight(1)
	if r = hostCall(t, h, http.MethodGet, "/repos/acme/app/issues", serverToken, ""); r.StatusCode != 200 {
		t.Fatalf("with a call free: %d", r.StatusCode)
	}
}

// #1450: agents started through waiting workers. A run the code host's
// limit stops holds only its own key until the reset, or, held for its
// account, every key of the repository; with every waiting key of a role
// held, the dispatcher's hold names the code host's limit and its reset
// (never "no launcher"), and the keys get work again after it.
func TestWaitingWorkersHeldForTheCodeHost(t *testing.T) {
	t.Parallel()

	for _, account := range []bool{false, true} {
		cfg := Defaults()
		cfg.Agents, cfg.Hours, cfg.FailRate, cfg.MinAgents = 3, 3, 0, 3
		cfg.Workers, cfg.HostLimitAccount = 2, account
		cfg.HostLimitRate, cfg.HostLimitReset = 0.9, time.Hour
		rep, err := Run(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		text := rep.Text()
		if rep.HostLimited == 0 {
			t.Fatalf("account %v: no run was stopped by the code host's limit:\n%s", account, text)
		}
		if rep.HeldCodes["code_host_limit"] == 0 {
			t.Errorf("account %v: the held workers weren't held for the code host's limit:\n%s", account, text)
		}
		// Held keys name the limit; "no launcher" is only while every
		// key is busy.
		if rep.HeldCodes["code_host_limit"] <= rep.HeldCodes["no_launcher"] {
			t.Errorf("account %v: held mostly as if no worker waited: %v\n%s", account, rep.HeldCodes, text)
		}
		// Every such hold says when it resets (the run checks each).
		for e := range rep.Errors {
			if strings.Contains(e, "code_host_limit") {
				t.Errorf("account %v: %s:\n%s", account, e, text)
			}
		}
		// Each key waits an hour after a limited run: over 3 hours, each
		// of the 4 keys (2 per role) runs at most 4 times (at the start,
		// after 1 h, 2 h and 3 h); held for the account, fewer.
		if rep.HostLimited > 4*4 {
			t.Errorf("account %v: %d limited runs, at most 16 expected while keys wait:\n%s", account, rep.HostLimited, text)
		}
		// After the reset the keys get work again.
		if rep.AgentRuns["builder task"] <= 2 {
			t.Errorf("account %v: the keys got no work after the reset:\n%s", account, text)
		}
	}

	// Without the limit, nothing is held for it and work merges.
	cfg := Defaults()
	cfg.Agents, cfg.Hours, cfg.FailRate, cfg.Workers = 3, 3, 0, 2
	rep, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.HeldCodes["code_host_limit"] != 0 || rep.Merges == 0 {
		t.Errorf("waiting workers without a limit:\n%s", rep.Text())
	}
}

// TestNoisyShort is the short version of the load test for limits per
// organization: a large organization over its calls cap next to a small
// one (fixed seed, fake code host, no real API calls). It checks refusals
// only: answer times from about 20 calls swing too much on a busy CI
// machine, so the nightly TestNoisyLong checks those.
func TestNoisyShort(t *testing.T) {
	n := NoisyDefaults()
	n.Large, n.Small, n.CallsPerMinute = 80, 3, 5
	n.WaitSlots, n.Waiters = 6, 2
	n.SkipTimes = true
	n.Base.Hours, n.Base.TasksPerRun = 2, 2
	res, err := n.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Problems) > 0 {
		t.Fatalf("%s", res.Text())
	}
	// Waits are covered: the small organization's are never refused, the
	// large one's are.
	if s := res.SharedSmall; s.Waits == 0 || s.WaitsRefused != 0 || res.Shared.Orgs[0].WaitsRefused == 0 {
		t.Errorf("waits:\n%s", res.Text())
	}
	t.Log(res.Text())
}

// The noisy scenario fails when the small organization's waits are refused
// (and when the large one's never are, or the small one made none).
func TestNoisyFailsOnRefusedWaits(t *testing.T) {
	t.Parallel()
	n := NoisyDefaults()
	n.SkipTimes = true
	result := func(small, large OrgReport) *NoisyResult {
		large.Refused, large.Calls = 1, 1
		return &NoisyResult{Shared: &Report{Orgs: []OrgReport{large, small}}, SharedSmall: small}
	}
	for _, c := range []struct {
		name         string
		small, large OrgReport
		want         string
	}{
		{"small refused", OrgReport{Waits: 10, WaitsRefused: 1}, OrgReport{Waits: 10, WaitsRefused: 5}, "small organization's 10 waits were refused"},
		{"large never refused", OrgReport{Waits: 10}, OrgReport{Waits: 10}, "never reached its cap of 20 waiting"},
		{"small made none", OrgReport{}, OrgReport{Waits: 10, WaitsRefused: 5}, "made no waits"},
	} {
		r := result(c.small, c.large)
		n.judge(r)
		if len(r.Problems) != 1 || !strings.Contains(r.Problems[0], c.want) {
			t.Errorf("%s: %q", c.name, r.Problems)
		}
	}
	r := result(OrgReport{Waits: 10}, OrgReport{Waits: 10, WaitsRefused: 5})
	n.judge(r)
	if len(r.Problems) != 0 {
		t.Errorf("a good run failed: %q", r.Problems)
	}
}

// TestNoisyLong is the nightly load test: 1,000 agents next to 5.
// go test ./internal/sim -run TestNoisyLong -sim.long -v
func TestNoisyLong(t *testing.T) {
	if !*long {
		t.Skip("needs -sim.long")
	}
	res, err := NoisyDefaults().Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Log(res.Text())
	if len(res.Problems) > 0 {
		t.Fatalf("%s", res.Text())
	}
}

func TestOrgAgents(t *testing.T) {
	cfg := Defaults()
	cfg.OrgAgents, cfg.Hours = []int{45, 2}, 1
	rep, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	// 45 agents get 3 repositories, 2 agents get 1.
	if rep.Agents != 47 || rep.Repos != 4 || len(rep.Orgs) != 2 || len(rep.Installations) != 2 {
		t.Fatalf("agents %d, repos %d, orgs %+v", rep.Agents, rep.Repos, rep.Orgs)
	}
	cfg.OrgAgents = []int{2, 0}
	if _, err := Run(context.Background(), cfg); err == nil {
		t.Error("an organization with no agents was accepted")
	}
}

// scenario is the real server on the fake host, with one pull request
// open in acme/app and an access key for a reviewer agent, for the tests
// that walk one pull request through it.
type scenario struct {
	t     *testing.T
	clk   *clock
	host  *Host
	api   string
	token string
	agent string
	pr    struct {
		Number int `json:"number"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
}

// newScenario opens the pull request with the extra fields of open (the
// fake host's sim_ fields), and lets its CI pass.
func newScenario(t *testing.T, agent string, open map[string]any) *scenario {
	t.Helper()
	clk := &clock{t: time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)}
	h := newHost(clk.now, HostLimits{}, CI{RunTime: time.Minute}, 1)
	t.Cleanup(h.Close)
	h.addRepo("acme/app", []string{"a"}, 0, "agent-ready")
	app, _, err := newServer(h, clk, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)),
		"0123456789abcdef0123456789abcdeffedcba9876543210fedcba9876543210")
	if err != nil {
		t.Fatal(err)
	}
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.KeyClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	api := httptest.NewServer(app.Handler())
	t.Cleanup(api.Close)
	tok, c, err := app.Tokens.Make("acme/app", "", clk.now())
	if err == nil {
		err = app.Issued.Add(c, clk.now())
	}
	if err != nil {
		t.Fatal(err)
	}
	sc := &scenario{t: t, clk: clk, host: h, api: api.URL, token: tok, agent: agent}
	body := map[string]any{"title": "Task", "body": "Closes #1", "head": "claude/1-task", "base": "main", "sim_files": []string{"a/main.go"}}
	for k, v := range open {
		body[k] = v
	}
	if st := sc.call(http.MethodPost, h.URL()+"/repos/acme/app/pulls", "", body, &sc.pr); st != 201 {
		t.Fatalf("opening the pull request: %d", st)
	}
	clk.add(2 * time.Minute)
	h.tick() // CI passes
	return sc
}

// call posts body to Mergepace's agent API (path) or, with no token, the
// fake host as the agents, and reads the answer into out.
func (sc *scenario) call(method, url, token string, body, out any) int {
	t := sc.t
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, url, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	} else {
		req.Header.Set("Authorization", "token "+agentToken)
	}
	resp, err := sc.host.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if out != nil {
		json.Unmarshal(raw, out)
	}
	if resp.StatusCode/100 != 2 {
		t.Logf("%s %s: %d %s", method, url, resp.StatusCode, raw)
	}
	return resp.StatusCode
}

// hostPath is path on the fake host's acme/app.
func (sc *scenario) hostPath(path string) string { return sc.host.URL() + "/repos/acme/app/" + path }

func (sc *scenario) canMerge() canMergeAnswer {
	sc.t.Helper()
	var ans canMergeAnswer
	if st := sc.call(http.MethodPost, sc.api+"/api/v1/can-merge", sc.token, map[string]any{"repo": "acme/app", "agent": sc.agent, "pr": sc.pr.Number}, &ans); st != 200 {
		sc.t.Fatalf("can_merge: %d", st)
	}
	return ans
}

// approve is approve_pr on the pull request's head: its status and error.
func (sc *scenario) approve() (int, string) {
	sc.t.Helper()
	var e struct {
		Error string `json:"error"`
	}
	st := sc.call(http.MethodPost, sc.api+"/api/v1/approve", sc.token, map[string]any{"repo": "acme/app", "agent": sc.agent, "pr": sc.pr.Number, "head": sc.pr.Head.SHA}, &e)
	return st, e.Error
}

// #2291: a pull request's base changes after a reviewer agent approved it
// (#1836, #1837). Through the real server and the fake host: the approval
// counts until the base changes (a PATCH of base, which the timeline shows
// as base_ref_changed), then no longer does, and approve_pr doesn't take a
// new approval from the same run without a review against the new base.
func TestBaseChangeDropsApproval(t *testing.T) {
	t.Parallel()
	sc := newScenario(t, "sim-reviewer-s-base", nil)
	canMerge, approve, pr := sc.canMerge, sc.approve, &sc.pr
	if ans := canMerge(); ans.Allowed {
		t.Fatalf("allowed before any approval: %+v", ans)
	}
	if st, msg := approve(); st != 200 {
		t.Fatalf("approve_pr: %d %s", st, msg)
	}
	if ans := canMerge(); !ans.Allowed || ans.Head != pr.Head.SHA {
		t.Fatalf("not allowed after the approval: %+v", ans)
	}

	// The base changes a minute later, as on GitHub.
	sc.clk.add(time.Minute)
	if st := sc.call(http.MethodPatch, sc.hostPath("pulls/"+strconv.Itoa(pr.Number)), "", map[string]any{"base": "release"}, nil); st != 200 {
		t.Fatalf("changing the base: %d", st)
	}
	if ans := canMerge(); ans.Allowed {
		t.Fatalf("the approval still counts after the base changed: %+v", ans)
	}
	if st, msg := approve(); st == 200 || !strings.Contains(msg, "base branch changed") {
		t.Fatalf("approve_pr after the base changed: %d %q; want a refusal naming the base change", st, msg)
	}
	if ans := canMerge(); ans.Allowed {
		t.Fatalf("allowed after a refused approval: %+v", ans)
	}
}

// #2301: as on GitHub, a closed pull request's base can't be changed: the
// fake host answers 422 and keeps the base and its timeline as they were.
func TestHostRefusesBaseChangeWhenClosed(t *testing.T) {
	t.Parallel()
	clk := &clock{t: time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)}
	h := newHost(clk.now, HostLimits{}, CI{RunTime: time.Minute}, 1)
	defer h.Close()
	h.addRepo("acme/app", []string{"a"}, 0, "agent-ready")
	send := func(method, path, body string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(method, h.URL()+path, strings.NewReader(body))
		req.Header.Set("Authorization", "token "+agentToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := h.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	st, pr := send(http.MethodPost, "/repos/acme/app/pulls", `{"title":"Task","body":"Closes #1","head":"claude/1-task","base":"main","sim_files":["a/main.go"]}`)
	if st != 201 {
		t.Fatalf("opening the pull request: %d", st)
	}
	path := "/repos/acme/app/pulls/" + strconv.Itoa(int(pr["number"].(float64)))
	if st, _ := send(http.MethodPut, path+"/merge", `{}`); st != 200 {
		t.Fatalf("merging: %d", st)
	}
	if st, _ := send(http.MethodPatch, path, `{"base":"release"}`); st != 422 {
		t.Fatalf("changing a closed pull request's base: %d, want 422", st)
	}
	st, got := send(http.MethodGet, path, "")
	base, _ := got["base"].(map[string]any)
	if st != 200 || base["ref"] != "main" {
		t.Fatalf("after the refusal: %d, base %v; want main", st, got["base"])
	}
	h.mu.Lock()
	changes := len(h.repos["acme/app"].pulls[int(pr["number"].(float64))].BaseChanges)
	h.mu.Unlock()
	if changes != 0 {
		t.Errorf("%d base changes on the timeline, want none", changes)
	}
}

// #2339: a "success" status from someone who made an earlier commit of the
// pull request (not its head) doesn't make CI green (#2046), through the
// real server and the fake host's commit people; the same status from the
// outside CI that failed does.
func TestEarlierCommitterStatusDoesntMakeCIGreen(t *testing.T) {
	t.Parallel()
	const early, outsideCI = "early-dev", "outside-ci"
	// early-dev writes the first commit; the agent pushes the head.
	sc := newScenario(t, "sim-reviewer-s-people", map[string]any{"sim_author": early})
	if st := sc.call(http.MethodPatch, sc.hostPath("pulls/"+strconv.Itoa(sc.pr.Number)), "", map[string]any{"sim_push": true}, &sc.pr); st != 200 {
		t.Fatalf("pushing the head: %d", st)
	}
	sc.clk.add(2 * time.Minute)
	sc.host.tick() // the head's CI run passes
	var commits []struct {
		Author struct {
			Login string `json:"login"`
		} `json:"author"`
	}
	sc.call(http.MethodGet, sc.hostPath(fmt.Sprintf("pulls/%d/commits", sc.pr.Number)), "", nil, &commits)
	if len(commits) != 2 || commits[0].Author.Login != early || commits[1].Author.Login != agentLogin {
		t.Fatalf("the pull request's commits: %+v; want %s's, then %s's", commits, early, agentLogin)
	}
	status := func(state, by string) {
		t.Helper()
		sc.clk.add(time.Minute)
		if st := sc.call(http.MethodPost, sc.hostPath("statuses/"+sc.pr.Head.SHA), "", map[string]any{"state": state, "context": "outside/ci", "sim_creator": by}, nil); st != 201 {
			t.Fatalf("posting a status: %d", st)
		}
	}
	status("failure", outsideCI)
	if st, msg := sc.approve(); st != 200 {
		t.Fatalf("approve_pr: %d %s", st, msg)
	}
	if ans := sc.canMerge(); ans.Allowed {
		t.Fatalf("allowed with a failing status: %+v", ans)
	}
	status("success", early)
	if ans := sc.canMerge(); ans.Allowed {
		t.Fatalf("a success from %s, who wrote an earlier commit, made CI green: %+v", early, ans)
	}
	status("success", outsideCI)
	if ans := sc.canMerge(); !ans.Allowed || ans.Head != sc.pr.Head.SHA {
		t.Fatalf("not allowed once the outside CI passed: %+v", ans)
	}
}

// #2339: one scenario run twice with the same seed gives the same report
// (what the wall clock and the machine measured left out), waits of
// waiting workers and the code host's limits included.
func TestSameSeedSameReport(t *testing.T) {
	t.Parallel()
	cfg := Defaults()
	cfg.Hours, cfg.TasksPerRun, cfg.HostLimitRate = 1.5, 2, 0.1
	cfg.OrgAgents, cfg.OrgCalls = []int{12, 2}, 20
	cfg.OrgWaits, cfg.OrgWaitSlots = []int{4, 1}, 2
	var reps []Report
	for range 2 {
		rep, err := Run(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		reps = append(reps, rep.Repeatable())
	}
	a, b := reps[0], reps[1]
	if a.Merges == 0 || a.Orgs[0].WaitsRefused == 0 || a.HostLimited == 0 {
		t.Fatalf("the scenario shows too little (merges, refused waits, limited runs):\n%s", a.Text())
	}
	if !reflect.DeepEqual(a, b) {
		ja, _ := json.Marshal(a)
		jb, _ := json.Marshal(b)
		t.Errorf("the same seed gave different reports:\n%s\n%s", ja, jb)
	}
}

// #4585: the report doesn't depend on how many goroutines run at once. It
// isn't parallel: it changes GOMAXPROCS for the whole process.
func TestSameSeedSameReportWhateverGOMAXPROCS(t *testing.T) {
	cfg := Defaults()
	cfg.Hours, cfg.TasksPerRun, cfg.HostLimitRate = 1, 2, 0.1
	cfg.OrgAgents, cfg.OrgCalls = []int{8, 2}, 20
	cfg.OrgWaits, cfg.OrgWaitSlots = []int{4, 1}, 2
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(0))
	var reps []Report
	for _, procs := range []int{1, 4} {
		runtime.GOMAXPROCS(procs)
		rep, err := Run(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		reps = append(reps, rep.Repeatable())
	}
	if !reflect.DeepEqual(reps[0], reps[1]) {
		ja, _ := json.Marshal(reps[0])
		jb, _ := json.Marshal(reps[1])
		t.Errorf("GOMAXPROCS 1 and 4 gave different reports for one seed:\n%s\n%s", ja, jb)
	}
}

// #4585: a wait that doesn't settle in time fails the run with a plain
// error instead of adding one more error to a report that then differs from
// the same seed's other runs.
func TestSlowWaitFailsTheRun(t *testing.T) {
	t.Parallel()
	s := &runState{apiErrs: map[string]int{}}
	s.noteSlow("neither answered nor open in time")
	s.noteSlow("still open after the round ended")
	if !strings.Contains(s.slow, "neither answered") || strings.Contains(s.slow, "still open") {
		t.Errorf("slow = %q, want the first one only", s.slow)
	}
	if len(s.apiErrs) != 0 {
		t.Errorf("errors %v, want none in the report", s.apiErrs)
	}
}

// #2354: every run's clock starts on the same date at midnight, whatever
// the wall clock says, so runs on either side of midnight see the same
// daily windows.
func TestClockStartsOnAFixedDate(t *testing.T) {
	t.Parallel()
	a, b := newClock().now(), newClock().now()
	if !a.Equal(simStart) || !b.Equal(simStart) {
		t.Fatalf("clocks start at %v and %v, want %v", a, b, simStart)
	}
	if a.Location() != time.UTC || !a.Equal(a.Truncate(24*time.Hour)) {
		t.Errorf("start %v isn't midnight UTC", a)
	}
}

// #2354: a wait still open when its round ended counts as held (200) only
// when the round's end cut it off; one the server refused first counts as
// refused, and another error is noted as an error.
func TestNoteEndedCountsTheAnswer(t *testing.T) {
	t.Parallel()
	s := &runState{apiErrs: map[string]int{}}
	cut := fmt.Errorf("Get %q: %w", "/api/v1/work/wait", context.Canceled)
	s.noteEnded("org1", waitAnswer{err: cut}, nil)
	s.noteEnded("org1", waitAnswer{status: http.StatusTooManyRequests}, nil)
	s.noteEnded("org1", waitAnswer{status: http.StatusOK}, nil)
	s.noteEnded("org1", waitAnswer{err: errors.New("connection reset")}, nil)
	o := s.orgs["org1"]
	if o == nil || o.waits != 3 || o.waitsRefused != 1 {
		t.Fatalf("org stats %+v, want 3 waits, 1 refused", o)
	}
	if len(s.apiErrs) != 1 || s.apiErrs["mergepace wait: connection reset"] != 1 {
		t.Errorf("errors %v, want the connection reset only", s.apiErrs)
	}
}

// #2370: a wait the run's own stop cut off (its parent context ended, not
// only the round) counts neither as held nor as an error.
func TestNoteEndedSkipsTheRunsOwnStop(t *testing.T) {
	t.Parallel()
	s := &runState{apiErrs: map[string]int{}}
	cut := fmt.Errorf("Get %q: %w", "/api/v1/work/wait", context.Canceled)
	s.noteEnded("org1", waitAnswer{err: cut}, context.Canceled)
	s.noteEnded("org1", waitAnswer{err: context.DeadlineExceeded}, context.DeadlineExceeded)
	if o := s.orgs["org1"]; o != nil && o.waits != 0 {
		t.Fatalf("org stats %+v, want no waits counted", o)
	}
	if len(s.apiErrs) != 0 {
		t.Errorf("errors %v, want none", s.apiErrs)
	}
	// An answer the server gave first still counts.
	s.noteEnded("org1", waitAnswer{status: http.StatusTooManyRequests}, context.Canceled)
	if o := s.orgs["org1"]; o == nil || o.waits != 1 || o.waitsRefused != 1 {
		t.Fatalf("org stats %+v, want 1 refused wait", o)
	}
}

// #2370: two runs with the same seed make the same start IDs (and so the
// same agent and branch names), not only the same report.
func TestSameSeedSameStartIDs(t *testing.T) {
	t.Parallel()
	cfg := Defaults()
	cfg.Hours, cfg.TasksPerRun = 1, 2
	var runs [][]string
	for range 2 {
		var logs syncBuf
		cfg.Log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		if _, err := Run(context.Background(), cfg); err != nil {
			t.Fatal(err)
		}
		runs = append(runs, startIDs(logs.String()))
	}
	if len(runs[0]) == 0 {
		t.Fatal("the run made no starts")
	}
	if !slices.Equal(runs[0], runs[1]) {
		t.Errorf("the same seed gave different start IDs:\n%v\n%v", runs[0], runs[1])
	}
}

// startIDs lists the distinct start IDs the logs name, sorted.
func startIDs(logs string) []string {
	ids := regexp.MustCompile(`\bstart=(s-[0-9a-f]{10})\b`).FindAllStringSubmatch(logs, -1)
	var out []string
	for _, m := range ids {
		out = append(out, m[1])
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// syncBuf is a bytes.Buffer safe for the logger's goroutines.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// TestHostJobsAndCreatedFilter: the fake host lists a run's job with the
// queued and started times the runner wait is read from, and only the runs
// created since the time asked for.
func TestHostJobsAndCreatedFilter(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	h := newHost(clock, HostLimits{}, CI{RunTime: 10 * time.Minute, Runners: 1}, 1)
	defer h.Close()
	h.addRepo("acme/app", []string{"a"}, 0, "agent-ready")
	h.mu.Lock()
	rp := h.repos["acme/app"]
	h.pushLocked(rp, "s1", "b1", true)
	h.pushLocked(rp, "s2", "b2", true)
	h.mu.Unlock()
	now = now.Add(15 * time.Minute)
	h.tick() // the first run is done, the second took the runner at 12:15
	h.mu.Lock()
	rp.runs = append(rp.runs, &ciRun{id: 99, sha: "s3", branch: "b3", queued: now.Add(-20 * time.Minute)}) // still queued
	h.mu.Unlock()

	get := func(path string, v any) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, h.URL()+path, nil)
		req.Header.Set("Authorization", "token "+agentToken)
		resp, err := h.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
			t.Fatal(err)
		}
	}
	var jobs struct {
		Jobs []struct {
			Status    string     `json:"status"`
			CreatedAt time.Time  `json:"created_at"`
			StartedAt *time.Time `json:"started_at"`
		} `json:"jobs"`
	}
	get(fmt.Sprintf("/repos/acme/app/actions/runs/%d/jobs", rp.runs[1].id), &jobs)
	if len(jobs.Jobs) != 1 || jobs.Jobs[0].StartedAt == nil || jobs.Jobs[0].StartedAt.Sub(jobs.Jobs[0].CreatedAt) != 15*time.Minute {
		t.Fatalf("the second run's job: %+v, want one started 15 minutes after it was queued", jobs.Jobs)
	}
	get("/repos/acme/app/actions/runs/99/jobs", &jobs)
	if len(jobs.Jobs) != 1 || jobs.Jobs[0].Status != "queued" || jobs.Jobs[0].StartedAt != nil {
		t.Fatalf("a queued run's job: %+v, want queued with no start", jobs.Jobs)
	}
	var runs struct {
		WorkflowRuns []struct {
			ID int64 `json:"id"`
		} `json:"workflow_runs"`
	}
	get("/repos/acme/app/actions/runs?created=%3E%3D"+now.Add(-25*time.Minute).Format(time.RFC3339), &runs)
	if len(runs.WorkflowRuns) != 3 {
		t.Fatalf("runs created in the last 25 minutes: %+v, want 3", runs.WorkflowRuns)
	}
	get("/repos/acme/app/actions/runs?created=%3E%3D"+now.Add(-5*time.Minute).Format(time.RFC3339), &runs)
	if len(runs.WorkflowRuns) != 0 {
		t.Fatalf("runs created in the last 5 minutes: %+v, want none", runs.WorkflowRuns)
	}
}

// TestRunnerWaitHoldsNewBuilders: CI with one slow runner makes jobs wait
// over 10 minutes, so the dispatcher holds new builders and says so; with
// plenty of runners nothing is held for it.
func TestRunnerWaitHoldsNewBuilders(t *testing.T) {
	slow := Defaults()
	slow.Agents, slow.Hours, slow.MinAgents, slow.FailRate = 4, 2, 4, 0
	slow.CI = CI{RunTime: 40 * time.Minute, Runners: 1}
	rep, err := Run(context.Background(), slow)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for why := range rep.Held {
		found = found || strings.HasPrefix(why, "No new builder: CI jobs wait about")
	}
	if !found {
		t.Errorf("a long wait for a runner held no new builder:\n%s", rep.Text())
	}
	fast := slow
	fast.CI = CI{RunTime: 5 * time.Minute, Runners: 50}
	fast.Hours = 1
	if rep, err = Run(context.Background(), fast); err != nil {
		t.Fatal(err)
	}
	for why := range rep.Held {
		if strings.HasPrefix(why, "No new builder: CI jobs wait") {
			t.Errorf("held for a runner wait with plenty of runners: %q", why)
		}
	}
}

// With the code host requiring pull requests to be up to date, the pace
// target is capped by how fast pull requests can merge once 20 have merged,
// and held builders say merging is the limit. (Without the rule nothing is
// capped: pace and route tests.)
func TestMergeCeilingCapsTarget(t *testing.T) {
	cfg := Defaults()
	cfg.Agents, cfg.Hours, cfg.FailRate, cfg.UpToDate = 14, 5, 0, true
	cfg.CI = CI{RunTime: 20 * time.Minute, Runners: 100}
	rep, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Merges < 20 {
		t.Fatalf("only %d merges: too few to measure a ceiling:\n%s", rep.Merges, rep.Text())
	}
	found := false
	for why := range rep.Held {
		found = found || strings.Contains(why, "more agents would only wait to merge")
	}
	if !found {
		t.Errorf("merging was the limit, but no hold says so:\n%s", rep.Text())
	}
}

// TestFixersNeedEachOthersFiles: two pull requests each change a file of
// their own (a file and its test) and one they share, and both fail CI, so
// each needs a fixer that needs the other's files. Both must get a fixer
// (#3847: the older goes first). With that tie-break reverted in
// internal/route (skipOwnOrNewer and FilesBusyAmong) each fixer waits for
// the other and no fix run starts, so this fails; checked on a scratch copy.
func TestFixersNeedEachOthersFiles(t *testing.T) {
	t.Parallel()
	cfg := Defaults()
	cfg.Agents, cfg.Hours = 3, 8
	cfg.SharedFilePulls = 2
	cfg.FailRate, cfg.CI.FailRate, cfg.CI.FlakyRate = 0, 0, 0
	rep, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := rep.AgentRuns["builder fix"]; got < cfg.SharedFilePulls {
		t.Errorf("%d fix runs, want one for each of the %d broken pull requests:\n%s", got, cfg.SharedFilePulls, rep.Text())
	}
}

// #4631: a repository whose only ready tasks wait for another issue gets no
// builder: the dispatcher counts free tasks with the check next_task makes,
// so no run starts to be told "wait" (43 empty starts in 24 hours before).
func TestNoBuilderStartsWhenEveryTaskIsHeld(t *testing.T) {
	t.Parallel()
	cfg := Defaults()
	cfg.Agents, cfg.Hours = 3, 2
	cfg.HeldTasks, cfg.MainRedAt = 3, 0
	rep, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Starts != 0 || len(rep.AgentRuns) != 0 {
		t.Fatalf("%d starts, runs %v; want none while every task waits:\n%s", rep.Starts, rep.AgentRuns, rep.Text())
	}
}

// #4700: only a planner run that wrote no task counts toward planner_daily.
// With builders idle for lack of tasks and a ceiling of 2, the runway
// planner is started again and again while each run writes tasks; had runs
// that wrote tasks counted, the third would be held.
func TestPlannerCeilingCountsOnlyEmptyRuns(t *testing.T) {
	t.Parallel()
	cfg := Defaults()
	cfg.Agents, cfg.Hours, cfg.PlannerDaily = 3, 8, 2
	cfg.FailRate, cfg.CI.FailRate, cfg.CI.FlakyRate = 0, 0, 0
	rep, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := rep.AgentRuns["planner plan"]; got <= cfg.PlannerDaily {
		t.Errorf("%d planner runs, want more than the ceiling of %d while each wrote tasks:\n%s", got, cfg.PlannerDaily, rep.Text())
	}
}
