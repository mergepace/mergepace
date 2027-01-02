package extrajobs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
)

const repo = "acme/app"

// facts are a repository just set up: default settings, one routine that
// builds and may take more jobs, the server's own model, a deploy and code
// in two folders.
func facts() Facts {
	return Facts{
		Repo:          repo,
		Config:        config.Default(),
		Server:        levels.Level{Ref: levels.Ref{Kind: levels.Server}},
		Launchers:     []launcher.Launcher{routine()},
		TasksGiven:    true,
		HelperChoices: []string{"rules", "hosted"},
		Deploy:        "https://staging.example.com/",
		Folders:       []string{"internal", "cmd/", "internal/", "web", "docs"},
	}
}

func routine() launcher.Launcher {
	return launcher.Launcher{ID: "routine", Kind: "webhook", Repo: repo, URL: "https://hooks.example.com/x", Role: launcher.RoleBuilder, RunsAs: "octo", Sealed: []byte("sealed")}
}

func rowOf(t *testing.T, rows []Row, id string) Row {
	t.Helper()
	i := slices.IndexFunc(rows, func(r Row) bool { return r.ID == id })
	if i < 0 {
		t.Fatalf("no row %s in %v", id, rows)
	}
	return rows[i]
}

func allPicks() []Pick {
	var out []Pick
	for _, o := range featurelist.Offers() {
		out = append(out, Pick{ID: o.ID, Address: "https://staging.example.com/", Folders: []string{"internal/"}})
	}
	return out
}

func TestRowsOfANewRepository(t *testing.T) {
	t.Parallel()
	rows := Rows(facts())
	if len(rows) != 8 {
		t.Fatalf("%d rows, want 8", len(rows))
	}
	for _, r := range rows {
		if r.On || !r.Offered || r.Locked != "" {
			t.Errorf("%s: on %v, offered %v, locked %q: want offered", r.ID, r.On, r.Offered, r.Locked)
		}
		if r.Name == "" || r.Cost == "" {
			t.Errorf("%s has no name or cost from the feature list", r.ID)
		}
		if r.Feature == "sorter" {
			t.Errorf("the issue sorter is offered")
		}
		// Picked in advance: only what the design names.
		if want := r.ID == featurelist.OfferPlanner || r.ID == featurelist.OfferHelper; r.Picked != want {
			t.Errorf("%s picked in advance %v, want %v", r.ID, r.Picked, want)
		}
	}
	for _, id := range []string{featurelist.OfferPlanner, featurelist.OfferSecurity, featurelist.OfferQA, featurelist.OfferImprover} {
		if r := rowOf(t, rows, id); r.Agent != "routine" || len(r.Looser) == 0 {
			t.Errorf("%s: agent %q, looser %q: want the routine, with its lines", id, r.Agent, r.Looser)
		}
	}
	if r := rowOf(t, rows, featurelist.OfferQA); r.Address != "https://staging.example.com/" || r.Needs != "" || r.Note == "" {
		t.Errorf("QA address %q, needs %q, note %q: want the deploy's, filled in", r.Address, r.Needs, r.Note)
	}
	if r := rowOf(t, rows, featurelist.OfferDocs); !slices.Equal(r.Folders, []string{"internal/", "cmd/", "web/"}) {
		t.Errorf("docs folders %q, want the first three found", r.Folders)
	}
}

func TestRowsOnAlready(t *testing.T) {
	t.Parallel()
	f := facts()
	f.Config.Security, f.Config.Planner, f.Config.Recovery.Helper = config.SecurityWeekly, config.PlannerAll, "hosted"
	rows := Rows(f)
	for _, id := range []string{featurelist.OfferSecurity, featurelist.OfferPlanner, featurelist.OfferHelper} {
		if r := rowOf(t, rows, id); !r.On || r.Offered || r.Picked {
			t.Errorf("%s: on %v, offered %v, picked %v: want on, nothing to save", id, r.On, r.Offered, r.Picked)
		}
	}
	if _, err := Prepare(f, []Pick{{ID: featurelist.OfferSecurity}}); err == nil || !strings.Contains(err.Error(), alreadyOn) {
		t.Errorf("saving a job that is on: %v", err)
	}
}

// With no connected agent that can take a job, its row isn't ticked and
// says what it needs; without the server's own model the AI helper isn't
// ticked either.
func TestRowsWithoutAnAgent(t *testing.T) {
	t.Parallel()
	f := facts()
	f.Launchers = []launcher.Launcher{{ID: "worker", Kind: launcher.KindWorker, Repo: repo, Role: launcher.RoleBuilder}}
	f.HelperChoices = []string{"rules", "model:k1"}
	rows := Rows(f)
	for _, id := range []string{featurelist.OfferPlanner, featurelist.OfferSecurity, featurelist.OfferQA, featurelist.OfferImprover} {
		if r := rowOf(t, rows, id); r.Offered || r.Picked || r.Needs == "" {
			t.Errorf("%s: offered %v, picked %v, needs %q: want what it needs", id, r.Offered, r.Picked, r.Needs)
		}
	}
	if r := rowOf(t, rows, featurelist.OfferHelper); !r.Offered || r.Picked {
		t.Errorf("helper with a model key only: offered %v, picked %v, want offered, not ticked", r.Offered, r.Picked)
	}
	f.HelperChoices = []string{"rules"}
	if r := rowOf(t, Rows(f), featurelist.OfferHelper); r.Offered || r.Needs != noModel {
		t.Errorf("helper with no model: offered %v, needs %q", r.Offered, r.Needs)
	}
}

// Agents that already open pull requests get only the AI helper's rows.
func TestRowsWithoutTasks(t *testing.T) {
	t.Parallel()
	f := facts()
	f.TasksGiven = false
	var ids []string
	for _, r := range Rows(f) {
		ids = append(ids, r.ID)
	}
	if want := []string{featurelist.OfferHelper, featurelist.OfferFix}; !slices.Equal(ids, want) {
		t.Errorf("rows %q, want %q", ids, want)
	}
	if _, err := Prepare(f, []Pick{{ID: featurelist.OfferSecurity}}); err == nil {
		t.Error("a row that isn't offered was saved")
	}
}

func TestPrepareEverything(t *testing.T) {
	t.Parallel()
	p, err := Prepare(facts(), allPicks())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]any{}
	for _, c := range p.Changes {
		got[c.Key] = c.Value
	}
	want := map[string]any{
		"planner": "questions", "recovery.helper": "hosted", "recovery.mode": "fix", "security": "weekly", "qa": "after_deploy",
		"docs_tasks": "on", "release_notes": "weekly", "improver": "daily",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	if _, ok := got["qa_url"]; ok {
		t.Error("the deploy's own address was saved as qa_url: it would stop following the deploys")
	}
	if w, _ := got["docs.watch"].([]string); !slices.Equal(w, []string{"internal/"}) {
		t.Errorf("docs.watch = %v", got["docs.watch"])
	}
	if len(p.Jobs) != 1 || p.Jobs[0].Was.ID != "routine" {
		t.Fatalf("jobs %+v, want the routine once", p.Jobs)
	}
	roles := []launcher.Role{launcher.RoleBuilder, launcher.RolePlanner, launcher.RoleSecurity, launcher.RoleQA, launcher.RoleImprover}
	if !slices.Equal(p.Jobs[0].Now.Serves(), roles) || !slices.Equal(p.Jobs[0].Was.Serves(), []launcher.Role{launcher.RoleBuilder}) {
		t.Errorf("roles %v → %v, want builder → %v", p.Jobs[0].Was.Serves(), p.Jobs[0].Now.Serves(), roles)
	}
	// One ask: every row's lines together, each once.
	var each []string
	for _, r := range Rows(facts()) {
		each = append(each, r.Looser...)
	}
	for _, l := range each {
		if !slices.Contains(p.Looser, l) {
			t.Errorf("the save's lines miss %q", l)
		}
	}
	for i, l := range p.Looser {
		if !strings.HasPrefix(l, "Looser:") || slices.Contains(p.Looser[i+1:], l) {
			t.Errorf("line %q isn't a Looser: line, or is there twice", l)
		}
	}
	for _, l := range []string{"Looser: Agents may answer builders' questions.", "Looser: An agent may open bug and idea issues about how the team works.",
		"Looser: launcher routine also starts the qa agent.", "Looser: launcher routine also starts the security agent."} {
		if !slices.Contains(p.Looser, l) {
			t.Errorf("lines %q miss %q", p.Looser, l)
		}
	}
}

// The QA tester can't be picked without an address, nor the docs writer
// without folders.
func TestPrepareAsksWhatItNeeds(t *testing.T) {
	t.Parallel()
	f := facts()
	f.Deploy = ""
	if r := rowOf(t, Rows(f), featurelist.OfferQA); !r.Offered || r.Address != "" || r.Needs == "" {
		t.Errorf("QA without a deploy: offered %v, address %q, needs %q", r.Offered, r.Address, r.Needs)
	}
	var re *RowError
	if _, err := Prepare(f, []Pick{{ID: featurelist.OfferQA}}); !errors.As(err, &re) || re.Row != featurelist.OfferQA || re.Why != needAddress {
		t.Errorf("QA without an address: %v", err)
	}
	if _, err := Prepare(f, []Pick{{ID: featurelist.OfferQA, Address: "http://x"}}); err == nil {
		t.Error("QA with an address that isn't https:// was taken")
	}
	p, err := Prepare(f, []Pick{{ID: featurelist.OfferQA, Address: "https://test.example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(p.Changes, Change{Row: "qa", Key: "qa", Value: "daily"}) || !slices.Contains(p.Changes, Change{Row: "qa", Key: "qa_url", Value: "https://test.example.com"}) {
		t.Errorf("changes %+v, want daily and the address typed", p.Changes)
	}

	f.Folders = nil
	if r := rowOf(t, Rows(f), featurelist.OfferDocs); !r.Offered || len(r.Folders) != 0 || r.Needs == "" {
		t.Errorf("docs with no folders found: offered %v, folders %q, needs %q", r.Offered, r.Folders, r.Needs)
	}
	if _, err := Prepare(f, []Pick{{ID: featurelist.OfferDocs}}); !errors.As(err, &re) || re.Why != needFolders {
		t.Errorf("docs without folders: %v", err)
	}
	if _, err := Prepare(f, []Pick{{ID: featurelist.OfferDocs, Folders: []string{"../up"}}}); !errors.As(err, &re) || re.Why != badFolders {
		t.Errorf("docs outside the repository: %v", err)
	}
	for _, bad := range [][]Pick{{{ID: "sorter"}}, {{ID: "fix"}, {ID: "fix"}}} {
		if _, err := Prepare(f, bad); err == nil {
			t.Errorf("%v was taken", bad)
		}
	}
}

// A lock or a stricter level above leaves that row out, with the reason,
// and its lines aren't asked.
func TestLocksLeaveARowOut(t *testing.T) {
	t.Parallel()
	f := facts()
	f.Server.Settings = map[levels.Setting]levels.Entry{levels.Security: {Value: "off", Lock: levels.Locked}}
	f.Chain.Org = &levels.Level{Ref: levels.Ref{Kind: levels.Org, Name: "acme"}, Settings: map[levels.Setting]levels.Entry{levels.QA: {Value: "off", Lock: levels.Stricter}}}
	rows := Rows(f)
	sec, qa := rowOf(t, rows, featurelist.OfferSecurity), rowOf(t, rows, featurelist.OfferQA)
	if sec.Offered || !strings.Contains(sec.Locked, "this Mergepace server locked") || len(sec.Looser) != 0 {
		t.Errorf("security under a server lock: offered %v, locked %q, looser %q", sec.Offered, sec.Locked, sec.Looser)
	}
	if qa.Offered || !strings.Contains(qa.Locked, "acme allows only stricter") {
		t.Errorf("QA under a stricter workspace: offered %v, locked %q", qa.Offered, qa.Locked)
	}
	if r := rowOf(t, rows, featurelist.OfferFix); !r.Offered {
		t.Errorf("fix is left out too: %q", r.Locked)
	}
	var re *RowError
	if _, err := Prepare(f, []Pick{{ID: "fix"}, {ID: "security"}}); !errors.As(err, &re) || !re.Locked() || re.Row != "security" {
		t.Errorf("saving a locked row: %v", err)
	}
	// Levels that can't be read leave everything out.
	f.Server.Settings = map[levels.Setting]levels.Entry{levels.Security: {Value: 7, Lock: levels.Locked}}
	if _, err := Prepare(f, []Pick{{ID: "fix"}}); !errors.As(err, &re) || re.Why != levelsUnread {
		t.Errorf("levels Mergepace can't read: %v", err)
	}
}

// fakeSaver keeps roles and settings in memory; fail makes a part fail.
type fakeSaver struct {
	roles    map[string][]launcher.Role
	settings []Change
	failRole string        // this connection's first save fails
	failSet  *SettingError // the settings' save fails so
	calls    int
}

func (s *fakeSaver) SetLauncherRoles(_ context.Context, _, id string, was, now []launcher.Role) (bool, error) {
	s.calls++
	if id == s.failRole {
		s.failRole = ""
		return false, nil
	}
	if !slices.Equal(s.roles[id], was) {
		return false, nil
	}
	s.roles[id] = slices.Clone(now)
	return true, nil
}

func (s *fakeSaver) SaveSettings(_ context.Context, _ string, changes []Change) error {
	if s.failSet != nil {
		return s.failSet
	}
	s.settings = slices.Clone(changes)
	return nil
}

func twoAgents() (Facts, *fakeSaver) {
	f := facts()
	other := routine()
	other.ID = "other"
	f.Launchers = append(f.Launchers, other)
	return f, &fakeSaver{roles: map[string][]launcher.Role{"routine": {launcher.RoleBuilder}, "other": {launcher.RoleBuilder}}}
}

func TestSaveAllOrNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, s := twoAgents()
	p, err := Prepare(f, allPicks())
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Jobs) != 2 {
		t.Fatalf("jobs %+v, want both routines (the planner and improver go to each, as Who works here gives them)", p.Jobs)
	}
	if err := Save(ctx, s, repo, p); err != nil {
		t.Fatal(err)
	}
	if len(s.settings) != len(p.Changes) || !slices.Contains(s.roles["other"], launcher.RoleQA) || !slices.Contains(s.roles["routine"], launcher.RolePlanner) {
		t.Errorf("saved %v and roles %v", s.settings, s.roles)
	}

	// The settings can't be saved: nothing is, and it says which row.
	f, s = twoAgents()
	s.failSet = &SettingError{Key: "qa", Err: errors.New("the address is taken")}
	p, _ = Prepare(f, allPicks())
	var re *RowError
	if err := Save(ctx, s, repo, p); !errors.As(err, &re) || re.Row != "qa" || re.Name != "Test the app like a person" || re.Why != "the address is taken" {
		t.Errorf("settings refused: %v", err)
	}
	for id, roles := range s.roles {
		if !slices.Equal(roles, []launcher.Role{launcher.RoleBuilder}) {
			t.Errorf("%s kept roles %v after the save failed", id, roles)
		}
	}

	// The second agent changed meanwhile: the first gets its roles back, and
	// no setting is saved.
	f, s = twoAgents()
	s.failRole = "other"
	p, _ = Prepare(f, allPicks())
	if err := Save(ctx, s, repo, p); !errors.As(err, &re) || re.Why != agentChanged || re.Row != "planner" {
		t.Errorf("agent changed: %v", err)
	}
	if len(s.settings) != 0 || !slices.Equal(s.roles["routine"], []launcher.Role{launcher.RoleBuilder}) {
		t.Errorf("settings %v, roles %v after a failed save", s.settings, s.roles)
	}
}
