package web

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/savework"
	"github.com/mergepace/mergepace/internal/settings"
)

// memHandoffs is route.HandoffStore in memory.
type memHandoffs struct {
	mu   sync.Mutex
	rows []route.Handoff
	fail bool
}

func (m *memHandoffs) SaveHandoff(_ context.Context, _ string, h route.Handoff, _ time.Duration, _ int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return errors.New("database down")
	}
	m.rows = append(m.rows, h)
	return nil
}

func (m *memHandoffs) Handoffs(context.Context, string, int) ([]route.Handoff, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.rows), nil
}

func (m *memHandoffs) EndHandoff(context.Context, string, string, time.Time) error { return nil }

func (m *memHandoffs) saved() []route.Handoff {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.rows)
}

// release_claim with pushed_branch (#6256) saves the branch with the task
// before the claim ends, and only the branch Mergepace named for the task
// (or a numbered one after it): any other, a bad name, one sent with a
// reason, a server that keeps no hand-offs, or a save that fails is
// refused, saves nothing and keeps the claim (fail closed).
func TestAPIReleaseSavesPushedBranch(t *testing.T) {
	t.Parallel()
	srv, app, done := countingAPIServer(t, "secret", nil)
	defer done()
	code, out := post(t, srv.URL+"/api/v1/next", "secret", `{"repo":"acme/app","agent":"builder-1"}`)
	if code != 200 || out["status"] != "assigned" {
		t.Fatalf("next: %d %v", code, out)
	}
	id := out["lease"].(map[string]any)["id"].(string)
	branch, _ := out["branch"].(string)
	if branch == "" {
		t.Fatalf("next named no branch: %v", out)
	}
	release := func(body string) (int, map[string]any) {
		t.Helper()
		return post(t, srv.URL+"/api/v1/release", "secret", `{"lease_id":"`+id+`"`+body+`}`)
	}

	// No store on this server: refused, the claim kept.
	if code, out := release(`,"pushed_branch":"` + branch + `"`); code != http.StatusUnprocessableEntity ||
		!strings.Contains(out["error"].(string), "Your claim is kept") {
		t.Fatalf("release with no store: %d %v", code, out)
	}
	h := &memHandoffs{}
	app.Router.Handoffs = h
	for _, bad := range []string{
		`,"pushed_branch":"other/branch"`,
		`,"pushed_branch":"` + branch + `-x"`,
		`,"pushed_branch":"` + branch + `-1"`,
		`,"pushed_branch":"a..b"`,
		`,"pushed_branch":"` + branch + `","reason":"no_docs_needed"`,
		`,"pushed_branch":"` + branch + `","why":"two\nlines"`,
		`,"why":"two\nlines, no branch"`,
	} {
		if code, out := release(bad); code != http.StatusUnprocessableEntity {
			t.Errorf("release%s: %d %v, want 422", bad, code, out)
		}
	}
	if len(h.saved()) != 0 {
		t.Fatalf("refused releases saved %+v", h.saved())
	}
	h.fail = true
	if code, _ := release(`,"pushed_branch":"` + branch + `"`); code != http.StatusServiceUnavailable || len(h.saved()) != 0 {
		t.Fatalf("release on a failing store: %d", code)
	}
	h.fail = false
	// The claim is still there: a numbered branch after the named one is
	// saved, and the claim given back.
	code, out = release(`,"pushed_branch":"` + branch + `-2","why":"the code host refused the pull request"`)
	if code != 200 || out["status"] != "released" || out["pushed_branch"] != branch+"-2" {
		t.Fatalf("release: %d %v", code, out)
	}
	got := h.saved()
	if len(got) != 1 || got[0].Task != "#6" || got[0].Branch != branch+"-2" || got[0].Why != "the code host refused the pull request" || len(got[0].Paths) == 0 {
		t.Fatalf("saved %+v", got)
	}
	if code, _ := release(""); code != http.StatusNotFound {
		t.Fatalf("second release: %d, want 404", code)
	}
}

// A hand-out continuing a pushed branch starts with the line saying so,
// names that branch where it would name another, and answers it as its
// branch.
func TestHandoutContinuesPushedBranch(t *testing.T) {
	t.Parallel()
	s := &Server{Settings: &settings.Store{Base: config.Default()}}
	res := assignedTo("#93", nil)
	res.ContinueBranch = "feat/93-web-2"
	in := s.handoutInstructions("acme/app", res)
	if !strings.HasPrefix(in, "Finish the work on branch feat/93-web-2 and open the pull request from it; don't build it again. Work on #93 in acme/app on a branch named feat/93-web-2,") {
		t.Fatalf("instructions: %q", in)
	}
	if b := s.handoutBranch("acme/app", res); b != "feat/93-web-2" {
		t.Fatalf("branch %q", b)
	}
	// No hand-off: as before.
	res.ContinueBranch = ""
	if in := s.handoutInstructions("acme/app", res); in != s.instructions("acme/app", res) || s.handoutBranch("acme/app", res) != "feat/93" {
		t.Fatalf("without a hand-off: %q", in)
	}
}

// branchHost is a code host that deletes branches, or refuses to.
type branchHost struct {
	reporterHost
	deleted []string // "repo ID branch"
	refuse  bool
}

func (h *branchHost) DeleteBranch(_ context.Context, repoID, branch string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.refuse {
		return errors.New("refused")
	}
	h.deleted = append(h.deleted, repoID+" "+branch)
	return nil
}

// gone is the branches deleted, once nothing in the background is left.
func (h *branchHost) gone(app *Server) []string {
	app.waitBackground()
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.deleted)
}

// While save_work is on, the API's and the connector's hand-outs name the
// claim's saved branch and the files it may save, which is remembered, and
// tell the agent to leave the branch alone. Off, unreadable, with nowhere to
// remember it or no host to delete it on, they name none.
func TestHandoutNamesTheSavedBranch(t *testing.T) {
	t.Parallel()
	granted := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	res := assignedTo("#93", nil)
	res.Lease.Granted = granted
	want := savework.BranchFor("#93", "l1", granted)
	for name, tc := range map[string]struct {
		file string
		set  func(app *Server, fl *fakeLevels, pushes *fakeBranchPushes)
		on   bool
	}{
		"not set":                 {},
		"on in the server's file": {file: "on", on: true},
		"on at the repository": {on: true, set: func(_ *Server, fl *fakeLevels, _ *fakeBranchPushes) {
			fl.set(&fl.repo, levelsRepo, levels.SaveWork, levels.Entry{Value: config.SaveWorkOn})
		}},
		"off at the repository": {file: "on", set: func(_ *Server, fl *fakeLevels, _ *fakeBranchPushes) {
			fl.set(&fl.repo, levelsRepo, levels.SaveWork, levels.Entry{Value: config.SaveWorkOff})
		}},
		"locked off above": {set: func(_ *Server, fl *fakeLevels, _ *fakeBranchPushes) {
			fl.set(&fl.org, levelsOrg, levels.SaveWork, levels.Entry{Value: config.SaveWorkOff, Lock: levels.Locked})
			fl.set(&fl.repo, levelsRepo, levels.SaveWork, levels.Entry{Value: config.SaveWorkOn})
		}},
		"a value Mergepace can't read": {file: "on", set: func(_ *Server, fl *fakeLevels, _ *fakeBranchPushes) {
			fl.set(&fl.repo, levelsRepo, levels.SaveWork, levels.Entry{Value: "sometimes"})
		}},
		"the levels can't be read":  {file: "on", set: func(_ *Server, fl *fakeLevels, _ *fakeBranchPushes) { fl.setFail(true) }},
		"it can't be remembered":    {file: "on", set: func(_ *Server, _ *fakeLevels, p *fakeBranchPushes) { p.fail = true }},
		"no database":               {file: "on", set: func(app *Server, _ *fakeLevels, _ *fakeBranchPushes) { app.BranchPushes = nil }},
		"no host to delete it from": {file: "on", set: func(app *Server, _ *fakeLevels, _ *fakeBranchPushes) { app.RevertHost, app.GitHub = nil, nil }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, fl := aboutCodeApp(t, false, "")
			app.Config.SaveWork, app.Router.Config.SaveWork = tc.file, tc.file
			app.Settings = &settings.Store{Base: app.Config}
			pushes := &fakeBranchPushes{}
			app.BranchPushes, app.RevertHost = pushes, &branchHost{}
			if tc.set != nil {
				tc.set(app, fl, pushes)
			}
			wantBranch, wantPaths := "", []string(nil)
			if tc.on {
				wantBranch, wantPaths = want, []string{"web/**"}
			}
			for from, out := range map[string]any{"API": handout(app, context.Background(), "acme/app", res, ""), "connector": assignedAnswer(app, context.Background(), "acme/app", res, "")} {
				b, err := json.Marshal(out)
				if err != nil {
					t.Fatal(err)
				}
				var got struct {
					SavedBranch  string   `json:"saved_branch"`
					SavePaths    []string `json:"save_paths"`
					Instructions string   `json:"instructions"`
				}
				if err := json.Unmarshal(b, &got); err != nil {
					t.Fatal(err)
				}
				if got.SavedBranch != wantBranch || !slices.Equal(got.SavePaths, wantPaths) {
					t.Errorf("%s: saved branch %q for %q, want %q for %q", from, got.SavedBranch, got.SavePaths, wantBranch, wantPaths)
				}
				if strings.Contains(got.Instructions, savedBranchLine) != tc.on || strings.Contains(string(b), `"saved_branch"`) != tc.on {
					t.Errorf("%s: the answer is %s", from, b)
				}
			}
			if _, ok := pushes.saved()["acme/app "+want]; ok != tc.on {
				t.Errorf("remembered: %v", pushes.saved())
			}
		})
	}
}

// An answer that hands out nothing, or a claim with no files, has no saved
// branch.
func TestNoSavedBranchWithoutWorkToSave(t *testing.T) {
	t.Parallel()
	app, _ := aboutCodeApp(t, false, "")
	app.Config.SaveWork, app.Router.Config.SaveWork = "on", "on"
	app.BranchPushes, app.RevertHost = &fakeBranchPushes{}, &branchHost{}
	bare, waits := assignedTo("#93", nil), assignedTo("#93", nil)
	bare.Lease.Paths, waits.Status = nil, route.Wait
	for name, res := range map[string]route.Result{"no files": bare, "wait": waits, "no task": {Status: route.Assigned}} {
		if got := app.savedWork(context.Background(), "acme/app", res); got.SavedBranch != "" || got.SavePaths != nil {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if got := app.savedWork(context.Background(), "acme/app", assignedTo("#93", nil)); got.SavedBranch == "" {
		t.Error("a task with files got none")
	}
}

// A task's saved branches are deleted when its issue closes and when a pull
// request that finishes it merges into the default branch: not when one is
// closed, merges elsewhere or only names an issue, and never another task's.
func TestWebhookDeletesSavedBranches(t *testing.T) {
	t.Parallel()
	at := time.Now().Add(-time.Hour)
	branch := func(task string) string { return savework.BranchFor(task, "l1", at) }
	pull := func(action, base, body string, merged bool) (string, string) {
		b, _ := json.Marshal(body)
		m := "false"
		if merged {
			m = "true"
		}
		return "pull_request", `{"action":"` + action + `","repository":{"full_name":"acme/app","default_branch":"main"},"pull_request":{"number":12,"state":"closed","merged":` + m +
			`,"closed_at":` + `"` + stamp(time.Now()) + `"` + `,"body":` + string(b) + `,"user":{"login":"octo"},"base":{"ref":"` + base + `"},"head":{"ref":"feat/x","repo":{"full_name":"acme/app"}}}}`
	}
	issue := func(action string) (string, string) {
		return "issues", `{"action":"` + action + `","repository":{"full_name":"acme/app","default_branch":"main"},"issue":{"number":6,"state_reason":"completed","updated_at":` + `"` + stamp(time.Now()) + `"` + `}}`
	}
	for name, tc := range map[string]struct {
		send func() (event, body string)
		want string // the task whose branch goes
	}{
		"the issue closes":           {func() (string, string) { return issue("closed") }, "#6"},
		"the issue is edited":        {func() (string, string) { return issue("edited") }, ""},
		"its pull request merges":    {func() (string, string) { return pull("closed", "main", "Fixes LIN-4", true) }, "LIN-4"},
		"it merges into another":     {func() (string, string) { return pull("closed", "release", "Fixes LIN-4", true) }, ""},
		"it closes without merging":  {func() (string, string) { return pull("closed", "main", "Fixes LIN-4", false) }, ""},
		"a merge only names issue 6": {func() (string, string) { return pull("closed", "main", "Fixes #6", true) }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, url, done := issuesApp(t)
			defer done()
			h, pushes := &branchHost{}, &fakeBranchPushes{}
			app.RevertHost, app.BranchPushes = h, pushes
			for _, task := range []string{"#6", "#66", "LIN-4"} {
				if err := pushes.SaveBranchPush(context.Background(), "acme/app", branch(task), at); err != nil {
					t.Fatal(err)
				}
			}
			event, body := tc.send()
			deliverOK(t, url, event, body)
			var want []string
			if tc.want != "" {
				want = []string{"r-acme/app " + branch(tc.want)}
			}
			if got := h.gone(app); !slices.Equal(got, want) {
				t.Errorf("deleted %q, want %q", got, want)
			}
			if got := len(pushes.saved()); got != 3-len(want) {
				t.Errorf("%d branches are still remembered", got)
			}
		})
	}
}

// The scheduler deletes a saved branch 7 days after its last push, on a
// server with CPU all the time too, whatever save_work is by then; one the
// host refuses to delete is tried again.
func TestSavedBranchesGoAfterSevenDays(t *testing.T) {
	t.Parallel()
	app, _, done := issuesApp(t)
	defer done()
	h, pushes := &branchHost{refuse: true}, &fakeBranchPushes{}
	app.RevertHost, app.BranchPushes = h, pushes
	start := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	now := start
	old, fresh := savework.BranchFor("#6", "l1", start), savework.BranchFor("#7", "l2", start)
	for b, at := range map[string]time.Time{old: start.Add(-savework.KeepBranch - time.Minute), fresh: start.Add(-savework.KeepBranch + 30*time.Minute)} {
		if err := pushes.SaveBranchPush(context.Background(), "acme/app", b, at); err != nil {
			t.Fatal(err)
		}
	}
	due, err := duework.New(newMemDueWork(), duework.Options{Holder: "test-copy", Now: func() time.Time { return now }, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.UseDueWork(due); err != nil {
		t.Fatal(err)
	}
	if !savedBranchesJob(app).Loop {
		t.Error("a server with CPU all the time never runs the job")
	}
	run := func(want ...string) {
		t.Helper()
		if _, err := due.RunJobs(context.Background(), time.Minute, "saved-branches"); err != nil {
			t.Fatal(err)
		}
		if got := h.gone(app); !slices.Equal(got, want) {
			t.Errorf("at %s: deleted %q, want %q", now, got, want)
		}
	}
	run()
	h.mu.Lock()
	h.refuse = false
	h.mu.Unlock()
	run() // not due again yet
	now = now.Add(savedBranchesEvery)
	run("r-acme/app "+old, "r-acme/app "+fresh)
	if got := pushes.saved(); len(got) != 0 {
		t.Errorf("still remembered: %v", got)
	}
}

// A saved branch is never work handed in. A push to it opens no pull request
// and posts no check, and a hand-off from it is refused. A pull request
// someone opens from it, or closes, gets no merge check, and can_merge says
// why it never merges. The same name in a fork is an ordinary pull request.
func TestSavedBranchIsNeverHandedIn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	app, h := checkSite(t, "", "")
	app.WebhookSecret = "s3cret"
	host := &branchHost{}
	app.RevertHost, app.BranchPushes = host, &fakeBranchPushes{}
	saved := savework.BranchFor("#1", "l1", time.Now())
	h.mu.Lock()
	h.ref = saved
	h.mu.Unlock()

	srv := serveApp(t, app)
	defer srv.Close()
	repo := `"repository":{"full_name":"acme/app","default_branch":"main"}`
	deliverOK(t, srv.URL, "push", `{"ref":"refs/heads/`+saved+`","after":"abc123",`+repo+`}`)
	for _, action := range []string{"opened", "synchronize", "closed"} {
		deliverOK(t, srv.URL, "pull_request", `{"action":"`+action+`",`+repo+`,"pull_request":{"number":42,"state":"open","closed_at":`+`"`+stamp(time.Now())+`"`+
			`,"user":{"login":"octo"},"base":{"ref":"main"},"head":{"ref":"`+saved+`","sha":"abc123","repo":{"full_name":"acme/app"}}}}`)
		if !queueIdle(app, 42) {
			t.Errorf("%s: its merge check was queued", action)
		}
	}
	if again, posted := app.postCheck(ctx, "acme/app", 42, 0, true); posted != checkNotTried || again != 0 {
		t.Errorf("its check was posted (%v) or is tried again in %s", posted, again)
	}
	app.waitBackground()
	if got := host.checks(); len(got) != 0 {
		t.Errorf("checks posted: %+v", got)
	}
	h.mu.Lock()
	writes := slices.Clone(h.writes)
	h.mu.Unlock()
	if len(writes) != 0 {
		t.Errorf("written to the host: %q", writes)
	}
	code, out := post(t, srv.URL+"/api/v1/can-merge", "tok", `{"repo":"acme/app","pr":42}`)
	if msg, _ := out["error"].(string); code != http.StatusConflict || !strings.Contains(msg, "opened from a saved branch") {
		t.Errorf("can_merge: %d %v", code, out)
	}
	h.mu.Lock()
	h.headRepo = `{"full_name":"someone/app"}`
	h.mu.Unlock()
	if _, err := app.decideMerge(ctx, "acme/app", 42); errors.Is(err, errSavedBranch) {
		t.Error("a fork's branch of that name counts as a saved branch")
	}
}

// release_claim with the claim's saved branch as pushed_branch is refused,
// saves no hand-off and keeps the claim.
func TestReleaseRefusesTheSavedBranch(t *testing.T) {
	t.Parallel()
	srv, app, done := countingAPIServer(t, "secret", nil)
	defer done()
	hand := &memHandoffs{}
	app.Config.SaveWork, app.Router.Config.SaveWork = "on", "on"
	app.Router.Handoffs, app.BranchPushes, app.RevertHost = hand, &fakeBranchPushes{}, &branchHost{}
	_, out := post(t, srv.URL+"/api/v1/next", "secret", `{"repo":"acme/app","agent":"builder-1"}`)
	saved, _ := out["saved_branch"].(string)
	if !savework.Named(saved) {
		t.Fatalf("next named no saved branch: %v", out)
	}
	id := out["lease"].(map[string]any)["id"].(string)
	code, out := post(t, srv.URL+"/api/v1/release", "secret", `{"lease_id":"`+id+`","pushed_branch":"`+saved+`"}`)
	if code != http.StatusUnprocessableEntity || len(hand.saved()) != 0 {
		t.Errorf("release: %d %v, saved %+v", code, out, hand.saved())
	}
	if _, ok := app.Router.Leases.Get(id, time.Now()); !ok {
		t.Error("the claim is gone")
	}
}

var _ codehost.Host = (*branchHost)(nil)

// A claim handed out before the shorter branch names was told the
// 40-character branch: giving it back with that branch is still accepted,
// the new short one too, and any other name is refused.
func TestReleaseAcceptsTheLegacyBranchName(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	host := &pullHost{t: t, title: "Add the API page and settle every one of the rest"}
	srv, _ := handoffOpenServer(t, host, &triedHandoffs{}, false, &at)
	code, out := post(t, srv.URL+"/api/v1/next", "secret", `{"repo":"acme/app","agent":"builder-1"}`)
	if code != 200 || out["status"] != "assigned" {
		t.Fatalf("next: %d %v", code, out)
	}
	id := out["lease"].(map[string]any)["id"].(string)
	short, _ := out["branch"].(string)
	old, _ := settings.Naming{}.Legacy().Suggest("#5", host.title, []string{"api/openapi.yaml"}, nil, "")
	if old == short || !strings.HasPrefix(old, short) {
		t.Fatalf("old %q and new %q should differ in length", old, short)
	}
	release := func(branch string) int {
		code, _ := post(t, srv.URL+"/api/v1/release", "secret", `{"lease_id":"`+id+`","pushed_branch":"`+branch+`","why":"x"}`)
		return code
	}
	if code := release(old + "x"); code != http.StatusUnprocessableEntity {
		t.Errorf("a made-up branch: %d, want 422", code)
	}
	if code := release(old); code != 200 {
		t.Errorf("the old branch %q: %d, want 200", old, code)
	}
}
