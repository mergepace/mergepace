package web

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/store"
)

// hookReads counts how many times the usage hook file is read from the
// default branch.
type hookReads struct {
	*mapFiles
	n atomic.Int32
}

func (h *hookReads) ReadFile(ctx context.Context, owner, repo, ref, path string) ([]byte, bool, error) {
	if path == usageHookPath {
		h.n.Add(1)
	}
	return h.mapFiles.ReadFile(ctx, owner, repo, ref, path)
}

// #3899: with the usage hook already on the default branch, "Set up my
// team" doesn't offer "Add the usage report", as Setup doesn't; without
// it the button shows. The hook is read once for Setup and Team together.
func TestTeamNoUsageReportWhenHookInstalled(t *testing.T) {
	t.Parallel()
	installed := map[string]string{
		usageHookPath:     usageHookScript,
		usageSettingsPath: `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":".claude/hooks/mergepace-usage.sh"}]}]}}`,
	}
	for _, c := range []struct {
		name  string
		files map[string]string
		want  bool
	}{
		{"hook installed", installed, false},
		{"no hook", map[string]string{}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			// One old run reported; the 10 runs since it didn't.
			old := store.UsageReport{ReceivedAt: time.Now().Add(-14 * time.Hour)}
			old.Repo, old.StartID, old.Kind = "acme/app", "s-0010", "final"
			site, app, browser := usageSetupApp(t, "admin", nil, "", 20, 0, 0, old)
			app.ChangeHost = newFakeChanges(map[string]string{})
			files := &hookReads{mapFiles: &mapFiles{head: "h", files: c.files}}
			app.RepoFiles = files
			get(t, browser, site.URL+"/settings?repo=acme/app&open=setup")
			_, b := getTeam(t, browser, site.URL+"/r/acme/app/agents?team=small_team")
			if got := strings.Contains(b, ">Add the usage report</button>"); got != c.want {
				t.Errorf("Add the usage report on Agents: %v, want %v\n%s", got, c.want, b)
			}
			if n := files.n.Load(); n != 1 {
				t.Errorf("usage hook read %d times for Setup and Team, want 1", n)
			}
		})
	}
}

// heldHead is a code host whose default branch is read only once let go.
type heldHead struct {
	*mapFiles
	let   chan struct{}
	asked atomic.Int32
}

func (h *heldHead) DefaultHead(ctx context.Context, owner, repo string) (string, string, error) {
	h.asked.Add(1)
	<-h.let
	return h.mapFiles.DefaultHead(ctx, owner, repo)
}

// #1045: a page being built uses the last answer about the usage hook, old
// or not, and one read behind it brings it up to date; anything else, and a
// page with no answer yet, waits for the read.
func TestUsageHookIsReadBehindThePage(t *testing.T) {
	t.Parallel()
	_, app := settingsSite(t)
	now := time.Now()
	app.Now = func() time.Time { return now }
	files := &heldHead{let: closedChan(), mapFiles: &mapFiles{head: "h", files: map[string]string{}}}
	app.RepoFiles = files
	page := onePageChains(context.Background(), app.Now)
	if app.usageHookOnMain(page, "acme/app") || files.asked.Load() != 1 {
		t.Fatalf("with no answer yet: read %d times, want once and no hook", files.asked.Load())
	}
	now = now.Add(usageMergedFor)
	files.files = map[string]string{usageHookPath: usageHookScript, usageSettingsPath: `{"hooks":"mergepace-usage.sh"}`}
	files.let = make(chan struct{})
	for range 3 { // answers although the code host doesn't
		if app.usageHookOnMain(page, "acme/app") {
			t.Fatal("not the last answer")
		}
	}
	close(files.let)
	settleBackground(t, app)
	if n := files.asked.Load(); n != 2 {
		t.Fatalf("read %d times, want one read behind three pages", n)
	}
	if !app.usageHookOnMain(page, "acme/app") {
		t.Fatal("the read behind the page wasn't kept")
	}
	now = now.Add(usageMergedFor)
	files.files = map[string]string{}
	if app.usageHookOnMain(context.Background(), "acme/app") {
		t.Fatal("outside a page the old answer was used")
	}
}

// A visit to Team draws "Add the usage report" from the kept answer about
// the person; it doesn't ask the code host again each time (the press does).
func TestTeamVisitDoesNotAskTheRoleAfresh(t *testing.T) {
	t.Parallel()
	old := store.UsageReport{ReceivedAt: time.Now().Add(-14 * time.Hour)}
	old.Repo, old.StartID, old.Kind = "acme/app", "s-0010", "final"
	site, app, browser := usageSetupApp(t, "admin", nil, "", 20, 0, 0, old)
	app.ChangeHost = newFakeChanges(map[string]string{})
	app.RepoFiles = &mapFiles{head: "h", files: map[string]string{}}
	roles := &roleReads{next: app.GitHub.HTTP.Transport, asked: make(chan struct{}, 50)}
	app.GitHub.HTTP = &http.Client{Transport: roles}
	getTeam(t, browser, site.URL+"/r/acme/app/agents")
	settleBackground(t, app)
	for len(roles.asked) > 0 {
		<-roles.asked
	}
	_, b := getTeam(t, browser, site.URL+"/r/acme/app/agents?team=small_team")
	if !strings.Contains(b, ">Add the usage report</button>") {
		t.Fatalf("the button isn't shown:\n%s", b)
	}
	settleBackground(t, app)
	if n := len(roles.asked); n != 0 {
		t.Errorf("the role was asked %d more times", n)
	}
}
