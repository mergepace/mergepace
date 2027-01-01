package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/branchclean"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

// memLeftovers is the database's part for leftover branches, in memory,
// over the saved pushes.
type memLeftovers struct {
	fakeBranchPushes
	mu    sync.Mutex
	heads map[string]string
	since map[string]time.Time
	look  *branchclean.Look
}

func (m *memLeftovers) SeenHead(_ context.Context, _, branch, head string, now time.Time) (time.Time, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.heads == nil {
		m.heads, m.since = map[string]string{}, map[string]time.Time{}
	}
	was, ok := m.heads[branch]
	if ok && was == head {
		return m.since[branch], false, nil
	}
	m.heads[branch], m.since[branch] = head, now
	return now, ok, nil
}

func (m *memLeftovers) ForgetBranches(context.Context, string, []string) error { return nil }

func (m *memLeftovers) SaveLook(_ context.Context, _ string, l branchclean.Look) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.look = &l
	return nil
}

func (m *memLeftovers) LeftoverLook(context.Context, string) (branchclean.Look, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.look == nil {
		return branchclean.Look{}, false, nil
	}
	return *m.look, true, nil
}

// leftoverApp is a server whose code host has an agent's leftover branch
// (feat/12-x, its issue closed), a branch whose issue is open (feat/13-y),
// a claimed one (feat/14-z), a person's branch and the default branch, all
// last pushed 8 days before now, with each head saved as seen since then.
func leftoverApp(t *testing.T, setting string) (*Server, *codehosttest.Fake, *memLeftovers, time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	issues := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state := map[string]string{"/repos/acme/app/issues/12": "closed", "/repos/acme/app/issues/13": "open", "/repos/acme/app/issues/14": "closed"}[r.URL.Path]
		if state == "" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `{"number":`+strings.TrimPrefix(r.URL.Path, "/repos/acme/app/issues/")+`,"state":"`+state+`"}`)
	}))
	t.Cleanup(issues.Close)
	gh := &github.Client{BaseURL: issues.URL, HTTP: githubtest.HTTP(issues)}
	host := codehosttest.NewFake()
	host.AddRepo("r1", "acme/app")
	st := &memLeftovers{}
	for _, b := range []string{"main", "feat/12-x", "feat/13-y", "feat/14-z", "someone/notes"} {
		if err := host.CreateBranch(context.Background(), "r1", b, "sha-"+b); err != nil {
			t.Fatal(err)
		}
		if err := st.SaveBranchPush(context.Background(), "acme/app", b, now.Add(-8*24*time.Hour)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := st.SeenHead(context.Background(), "acme/app", b, "sha-"+b, now.Add(-8*24*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	leases, _ := lease.Open("")
	cfg := config.Default()
	cfg.LeftoverBranches = setting
	app, err := New(gh, cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	app.Now = func() time.Time { return now }
	app.Router = &route.Router{Src: gh, Leases: leases, Config: cfg, Now: app.Now}
	app.RevertHost, app.BranchPushes = host, st
	app.Events = &events.Log{}
	if _, err := leases.Grant("acme/app", "builder-1", "#14", []string{"a.go"}, time.Hour, now); err != nil {
		t.Fatal(err)
	}
	return app, host, st, now
}

func hasBranch(h *codehosttest.Fake, b string) bool {
	_, _, ok := h.Branch("r1", b)
	return ok
}

// On, the job deletes only the agent's leftover branch whose issue is
// closed and that nothing holds, and puts the delete in the history with
// its last commit.
func TestLeftoverJobDeletesLeftovers(t *testing.T) {
	t.Parallel()
	app, host, st, now := leftoverApp(t, "7 days")
	job := app.LeftoverJob(func(context.Context) ([]string, error) { return []string{"acme/app"}, nil })
	if !job.Loop {
		t.Error("a server with CPU all the time never runs the job")
	}
	next, err := job.Run(context.Background(), "acme/app", now)
	if err != nil || !next.Equal(now.Add(branchclean.LookEvery)) {
		t.Fatalf("next %v, %v", next, err)
	}
	if hasBranch(host, "feat/12-x") {
		t.Error("the leftover branch is still there")
	}
	for _, b := range []string{"main", "feat/13-y", "feat/14-z", "someone/notes"} {
		if !hasBranch(host, b) {
			t.Errorf("%s was deleted", b)
		}
	}
	var deleted []string
	for _, e := range app.Events.Recent("acme/app", 100) {
		if e.Kind == events.BranchDeleted {
			deleted = append(deleted, e.Task+" "+e.Detail)
		}
	}
	if want := []string{"#12 sha-feat/12-x never_merged feat/12-x"}; !slices.Equal(deleted, want) {
		t.Errorf("history: %q, want %q", deleted, want)
	}
	if st.look == nil || !st.look.On || st.look.Deleted != 1 {
		t.Errorf("saved look: %+v", st.look)
	}
}

// Off (the default), nothing is deleted and the look is saved, so turning
// it on shows what it would delete; it looks once a day then.
func TestLeftoverJobOffOnlyLooks(t *testing.T) {
	t.Parallel()
	app, host, st, now := leftoverApp(t, "")
	next, err := app.LeftoverJob(nil).Run(context.Background(), "acme/app", now)
	if err != nil || !next.Equal(now.Add(branchclean.LookEveryOff)) {
		t.Fatalf("next %v, %v", next, err)
	}
	if !hasBranch(host, "feat/12-x") {
		t.Error("off deleted a branch")
	}
	if st.look == nil || st.look.On || st.look.Count != 1 || st.look.Branches[0].Branch != "feat/12-x" {
		t.Fatalf("saved look: %+v", st.look)
	}
	lines := app.leftoverLines(context.Background(), "acme/app")
	if len(lines) != 1 || !strings.Contains(lines[0], "would delete 1 leftover branch now") || !strings.Contains(lines[0], "feat/12-x (has commits that never merged)") {
		t.Errorf("the confirmation's lines: %q", lines)
	}
}

// A code host that can't list branches deletes nothing, and the setting
// says so.
func TestLeftoverJobHostWithoutBranches(t *testing.T) {
	t.Parallel()
	app, _, st, now := leftoverApp(t, "7 days")
	app.RevertHost = noBranches{codehosttest.NewFake()}
	if _, err := app.LeftoverJob(nil).Run(context.Background(), "acme/app", now); err != nil {
		t.Fatal(err)
	}
	if st.look == nil || !st.look.NoHost {
		t.Fatalf("saved look: %+v", st.look)
	}
	if lines := app.leftoverLines(context.Background(), "acme/app"); len(lines) != 1 || !strings.Contains(lines[0], "can't list or delete branches") {
		t.Errorf("the confirmation's lines: %q", lines)
	}
}

// noBranches is a host without codehost.BranchLister.
type noBranches struct{ codehost.Host }

// Turning it on at a repository answers what it would delete, from the
// saved look, among its "Looser:" lines; turning it off adds nothing.
func TestLeftoverConfirmationListsBranches(t *testing.T) {
	t.Parallel()
	st := &memLeftovers{}
	at := time.Now().Add(-2 * time.Hour)
	st.look = &branchclean.Look{At: at, Count: 1, Branches: []branchclean.Leftover{{Branch: "feat/12-x", NeverMerged: branchclean.Yes}}}
	app := &Server{Log: slog.New(slog.DiscardHandler), Now: time.Now, BranchPushes: st}
	h, _ := levelsAPIServer(t, app)
	const url = "/api/v1/levels/settings/leftover_branches?repo=acme/app"
	code, out, _ := levelsCall(t, h, http.MethodPut, url, putBody(t, config.Leftover7, 0))
	if code != http.StatusOK {
		t.Fatalf("turning it on: %d %v", code, out)
	}
	got := looserOf(out)
	if len(got) != 2 || !strings.HasPrefix(got[0], "Looser: Mergepace deletes agents' branches") ||
		!strings.Contains(got[1], "would delete 1 leftover branch now") || !strings.Contains(got[1], "feat/12-x (has commits that never merged)") {
		t.Errorf("turning it on: looser %q", got)
	}
	if code, out, _ := levelsCall(t, h, http.MethodPut, url, putBody(t, config.LeftoverOff, 1)); code != http.StatusOK || out["looser"] != nil {
		t.Errorf("turning it off: %d %v", code, out)
	}
}
