package web

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/store"
)

// levelStartsDB is startsDB that also knows the launchers in force at the
// repository's organization (LevelLaunchersReader). needIDs makes it ask
// for the repository's IDs first (store.ErrLauncherLevelsUnknown).
type levelStartsDB struct {
	*startsDB
	lmu     sync.Mutex
	inForce []launcher.Launcher
	needIDs bool
	asked   int
}

func (f *levelStartsDB) LaunchersInForce(_ context.Context, r store.LauncherRepo) ([]launcher.Launcher, error) {
	f.lmu.Lock()
	defer f.lmu.Unlock()
	f.asked++
	if f.needIDs && r.RepoID == "" {
		return nil, store.ErrLauncherLevelsUnknown
	}
	return append([]launcher.Launcher(nil), f.inForce...), nil
}

var _ LevelLaunchersReader = (*levelStartsDB)(nil)

// startCheckSite is a connector app whose account octo (ID 1) runs a
// launcher with several roles in the repository (l-multi) and, at the
// organization, a builder and a reviewer launcher in force for it
// (l-org-build, l-org-rev); hubot runs another organization launcher
// (l-org-hubot). Each has an open start: s-00000000b1 and s-00000000a1
// octo's, s-00000000c1 (builder) and s-00000000c2 (reviewer) hubot's.
func startCheckSite(t *testing.T) (*Server, *levelStartsDB, *fakeClock) {
	t.Helper()
	_, app := connectorApp(t, "write")
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	clock := &fakeClock{t: time.Now()}
	app.Now = clock.Now
	start := func(id, lid string, role launcher.Role) launcher.Start {
		st := launcher.Start{ID: id, Repo: "acme/app", LauncherID: lid, Role: role, At: clock.Now().Add(-time.Minute), Result: launcher.ResultSent}
		if role == launcher.RoleReviewer {
			st.Rule, st.PR, st.Head = "review", 7, "abc1234"
		} else {
			st.Rule, st.Task = "new_work", "#5"
		}
		return st
	}
	db := &levelStartsDB{startsDB: newStartsDB(
		start("s-00000000b1", "l-org-build", launcher.RoleBuilder),
		start("s-00000000a1", "l-org-rev", launcher.RoleReviewer),
		start("s-00000000c1", "l-org-hubot", launcher.RoleBuilder),
		start("s-00000000c2", "l-org-hubot", launcher.RoleReviewer),
	)}
	db.saved["l-multi"] = launcher.Launcher{ID: "l-multi", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder,
		Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}, RunsAs: "octo", RunsAsID: 1}
	org := func(id string, role launcher.Role, login string, accID int64) launcher.Launcher {
		return launcher.Launcher{ID: id, Repo: "acme", Level: launcher.LevelOrg, Kind: "webhook", Role: role, RunsAs: login, RunsAsID: accID, Tier: "strong"}
	}
	db.inForce = []launcher.Launcher{
		org("l-org-build", launcher.RoleBuilder, "octo", 1),
		org("l-org-rev", launcher.RoleReviewer, "octo", 1),
		org("l-org-hubot", launcher.RoleBuilder, "hubot", 2),
	}
	app.Launch.Store = db
	return app, db, clock
}

// #4558: a start made by a launcher the caller's account runs at the
// repository's organization is the caller's own, though the account also
// runs a launcher with several roles in the repository: next_task,
// claim_task, add_files and renew_claim accept it all session long (what
// is remembered read again between rounds), and report_checks and
// approve_pr accept its reviewer start. Before, only the repository's own
// launchers were read, so every one of them refused it as another
// launcher's.
func TestStartOfOrgLauncherAcceptedByEveryTool(t *testing.T) {
	t.Parallel()

	app, _, clock := startCheckSite(t)
	octo := connectorCtx("octo", 1)
	call := mcpToolsOf(app)
	if _, err := call(octo, "claim_task", `{"repo":"acme/app","agent":"b-s-00000000b1","task":"#5","paths":["a/x.go"]}`); err != nil {
		t.Fatalf("claim_task: %v", err)
	}
	l, ok := app.Router.Leases.Find("acme/app", "octo/b-s-00000000b1", "#5", clock.Now())
	if !ok {
		t.Fatal("claim_task granted no claim")
	}
	for round := range 3 {
		if _, err := call(octo, "next_task", `{"repo":"acme/app","agent":"b-s-00000000b1"}`); err != nil {
			t.Fatalf("round %d: next_task: %v", round, err)
		}
		if _, err := call(octo, "add_files", `{"lease_id":"`+l.ID+`","paths":["y/f`+string(rune('0'+round))+`.go"]}`); err != nil {
			t.Fatalf("round %d: add_files: %v", round, err)
		}
		if _, err := call(octo, "renew_claim", `{"lease_id":"`+l.ID+`"}`); err != nil {
			t.Fatalf("round %d: renew_claim: %v", round, err)
		}
		clock.Add(multiRoleTTL + startTTL) // what is remembered is read again
	}
	if msg, err := app.reportRoleRefusal(octo, "acme/app", "octo/b-s-00000000b1", "", "octo"); msg != "" || err != nil {
		t.Errorf("report_checks under the organization builder launcher's start: %q %v", msg, err)
	}
	if err := app.mcpRoleCheck(octo, "acme/app", "octo/rev-s-00000000a1", useApprove); err != nil {
		t.Errorf("approve_pr under the organization reviewer launcher's start: %v", err)
	}
}

// #4558: a start of a launcher another account runs, at the organization,
// is refused by every tool that takes a start, with the same words.
func TestStartOfAnotherAccountsOrgLauncherRefusedByEveryTool(t *testing.T) {
	t.Parallel()

	app, _, clock := startCheckSite(t)
	octo := connectorCtx("octo", 1)
	call := mcpToolsOf(app)
	l, err := app.Router.Leases.GrantBy("acme/app", "octo/b-s-00000000c1", "account:1", "#11", []string{"z/**"}, time.Hour, clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	want := "Start s-00000000c1 wasn't made by launchers l-multi, l-org-build and l-org-rev"
	for _, c := range []struct{ name, args string }{
		{"next_task", `{"repo":"acme/app","agent":"b-s-00000000c1"}`},
		{"claim_task", `{"repo":"acme/app","agent":"b-s-00000000c1","task":"#5","paths":["a/x.go"]}`},
		{"add_files", `{"lease_id":"` + l.ID + `","paths":["z2/a.go"]}`},
		{"renew_claim", `{"lease_id":"` + l.ID + `"}`},
		{"report_checks", `{"repo":"acme/app","agent":"b-s-00000000c1","pr":7,"head":"abc1234","checks":[{"name":"go vet","result":"passed"}]}`},
	} {
		_, err := call(octo, c.name, c.args)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want refused with %q", c.name, err, want)
		}
	}
	want = strings.Replace(want, "s-00000000c1", "s-00000000c2", 1)
	if err := app.mcpRoleCheck(octo, "acme/app", "octo/rev-s-00000000c2", useApprove); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("approve_pr: %v, want refused with %q", err, want)
	}
}

// #4558: while the launchers in force can't be told (the organization has
// launchers at a level and the repository's IDs can't be read), a start
// isn't taken as the caller's: renew_claim and add_files refuse, as
// next_task does, saying to try again (fail closed).
func TestStartCheckLevelsUnknownFailsClosed(t *testing.T) {
	t.Parallel()

	app, db, clock := startCheckSite(t)
	db.needIDs = true
	octo := connectorCtx("octo", 1)
	call := mcpToolsOf(app)
	l, err := app.Router.Leases.GrantBy("acme/app", "octo/b-s-00000000b1", "account:1", "#9", []string{"x/**"}, time.Hour, clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, args string }{
		{"next_task", `{"repo":"acme/app","agent":"b-s-00000000b1"}`},
		{"add_files", `{"lease_id":"` + l.ID + `","paths":["x2/a.go"]}`},
		{"renew_claim", `{"lease_id":"` + l.ID + `"}`},
	} {
		_, err := call(octo, c.name, c.args)
		if err == nil || !strings.Contains(err.Error(), errStartUnread.msg) {
			t.Errorf("%s: %v, want refused with %q", c.name, err, errStartUnread.msg)
		}
	}
	db.lmu.Lock()
	asked := db.asked
	db.lmu.Unlock()
	if asked == 0 {
		t.Fatal("the launchers in force were never asked for")
	}
}

// startLaunchers adds only the launchers in force at a level: a
// repository launcher already read isn't listed twice, and without a
// store that knows levels only the repository's own are read.
func TestStartLaunchersAddsLevelLaunchersOnce(t *testing.T) {
	t.Parallel()

	app, db, _ := startCheckSite(t)
	db.inForce = append(db.inForce, db.saved["l-multi"])
	ls, err := app.startLaunchers(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, l := range ls {
		ids = append(ids, l.ID)
	}
	if got := strings.Join(ids, ","); got != "l-multi,l-org-build,l-org-rev,l-org-hubot" {
		t.Errorf("launchers: %s", got)
	}
	app.Launch.Store = db.startsDB
	ls, err = app.startLaunchers(context.Background(), "acme/app")
	if err != nil || len(ls) != 1 || ls[0].ID != "l-multi" {
		t.Errorf("without levels: %v %v, want l-multi only", ls, err)
	}
}
