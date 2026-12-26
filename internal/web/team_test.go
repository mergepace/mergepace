package web

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/team"
)

// The recommended answer: Small team once a reviewer whose approvals count
// can serve the repository, else Just me; with review.other_person on and
// every reviewer running as a builder's person, Just me with why.
func TestRecommendTeam(t *testing.T) {
	t.Parallel()

	routine := func(id, runsAs string, roles ...launcher.Role) launcher.Launcher {
		return launcher.Launcher{ID: id, Repo: "acme/app", Kind: "claude_code", Role: roles[0], Roles: roles, RunsAs: runsAs}
	}
	worker := func(id string, role launcher.Role, by string, byID int64) launcher.Launcher {
		return launcher.Launcher{ID: id, Repo: "acme/app", Kind: launcher.KindWorker, Role: role, CreatedBy: by, CreatedByID: byID}
	}
	keyed := func(launcher.Launcher) bool { return true }
	noKey := func(launcher.Launcher) bool { return false }
	paused := routine("p", "octo", launcher.RoleBuilder, launcher.RoleReviewer)
	paused.Paused = true
	broken := worker("b", launcher.RoleReviewer, "alice", 7)
	broken.Broken = "never called in"
	for _, c := range []struct {
		name     string
		other    bool
		ls       []launcher.Launcher
		givesKey func(launcher.Launcher) bool
		want     team.Answer
		why      bool
		solo     bool // nobody but whoever opens a pull request can approve it
	}{
		{"nothing connected", false, nil, keyed, team.JustMe, false, false},
		{"one routine with approval keys", false, []launcher.Launcher{routine("r", "octo", launcher.RoleBuilder, launcher.RoleReviewer)}, keyed, team.SmallTeam, false, false},
		{"a routine whose reviewers get no key", false, []launcher.Launcher{routine("r", "octo", launcher.RoleBuilder, launcher.RoleReviewer)}, noKey, team.JustMe, false, false},
		{"a builder routine that would gain the reviewer", false, []launcher.Launcher{routine("r", "octo", launcher.RoleBuilder)}, keyed, team.SmallTeam, false, false},
		{"a paused routine", false, []launcher.Launcher{paused}, keyed, team.JustMe, false, false},
		{"a stopped reviewer worker", false, []launcher.Launcher{broken}, keyed, team.JustMe, false, false},
		{"a reviewer worker", false, []launcher.Launcher{worker("w", launcher.RoleReviewer, "Mergepace (a worker waited)", 0)}, noKey, team.SmallTeam, false, false},
		{"a builder worker only", false, []launcher.Launcher{worker("w", launcher.RoleBuilder, "octo", 1)}, keyed, team.JustMe, false, false},
		{"other person: a solo owner's routine", true, []launcher.Launcher{routine("r", "octo", launcher.RoleBuilder, launcher.RoleReviewer)}, keyed, team.JustMe, true, false},
		{"other person: a reviewer nobody is known to run", true, []launcher.Launcher{routine("r", "octo", launcher.RoleBuilder), worker("w", launcher.RoleReviewer, "Mergepace (a worker waited)", 0)}, noKey, team.JustMe, true, false},
		{"other person: someone else's reviewer", true, []launcher.Launcher{routine("r", "octo", launcher.RoleBuilder), worker("w", launcher.RoleReviewer, "alice", 7)}, noKey, team.SmallTeam, false, false},
		// #2760: Just me's "I'll approve" can't be met when nobody but the
		// pull request's opener can approve, so it is never recommended.
		{"solo: nothing connected", false, nil, keyed, team.SmallTeam, true, true},
		{"solo: a routine whose reviewers get no key", false, []launcher.Launcher{routine("r", "octo", launcher.RoleBuilder, launcher.RoleReviewer)}, noKey, team.SmallTeam, true, true},
		{"solo: one routine with approval keys", false, []launcher.Launcher{routine("r", "octo", launcher.RoleBuilder, launcher.RoleReviewer)}, keyed, team.SmallTeam, false, true},
		{"solo, other person: a solo owner's routine", true, []launcher.Launcher{routine("r", "octo", launcher.RoleBuilder, launcher.RoleReviewer)}, keyed, team.SmallTeam, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Merge.Review.OtherPerson = c.other
			got, why := recommendTeam(cfg, c.ls, c.givesKey, c.solo)
			if got != c.want || (why != "") != c.why || (c.solo && c.why && !strings.Contains(why, noApproversSentence)) {
				t.Fatalf("got %s, why %q; want %s (why: %v)", got, why, c.want, c.why)
			}
		})
	}
}

// A role the team in force needs that no launcher starts joins "What this
// repository needs" with its Add: "Your team" again when a launcher would
// take it from the answer, else "Add agents".
func TestTeamMissing(t *testing.T) {
	t.Parallel()

	full, err := team.Apply(config.Default(), nil, team.FullTeam)
	if err != nil {
		t.Fatal(err)
	}
	cfg := full.Config
	if got := teamMissing("acme/app", cfg, nil); len(got) != 2 || got[0].Add != "/r/acme/app/agents?open=addagent&role=planner" ||
		!strings.HasPrefix(got[0].Text, "Planner agent") || !strings.HasPrefix(got[1].Text, "Improver agent") {
		t.Fatalf("nothing connected: %+v", got)
	}
	r := launcher.Launcher{ID: "r", Repo: "acme/app", Kind: "claude_code", Role: launcher.RoleBuilder,
		Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer, launcher.RolePlanner}, RunsAs: "octo"}
	if got := teamMissing("acme/app", cfg, []launcher.Launcher{r}); len(got) != 1 || got[0].Add != "/r/acme/app/agents?team=full_team#team" ||
		!strings.HasPrefix(got[0].Text, "Improver agent") {
		t.Fatalf("a routine without the improver: %+v", got)
	}
	r.Paused = true
	if got := teamMissing("acme/app", cfg, []launcher.Launcher{r}); len(got) != 2 {
		t.Fatalf("a paused routine starts nothing: %+v", got)
	}
	just, _ := team.Apply(config.Default(), nil, team.JustMe)
	if got := teamMissing("acme/app", just.Config, nil); len(got) != 0 {
		t.Fatalf("Just me needs no planner or improver: %+v", got)
	}
}

// The version changes with what an answer reads: the rules, the planner,
// the improver and each launcher's roles.
func TestTeamVersion(t *testing.T) {
	t.Parallel()

	cfg := config.Default()
	l := launcher.Launcher{ID: "r", Role: launcher.RoleBuilder}
	v := teamVersion(cfg, []launcher.Launcher{l})
	l2 := l
	l2.Roles = []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}
	cfg2 := cfg
	cfg2.Planner = config.PlannerQuestions
	for name, got := range map[string]string{
		"roles":   teamVersion(cfg, []launcher.Launcher{l2}),
		"planner": teamVersion(cfg2, []launcher.Launcher{l}),
		"removed": teamVersion(cfg, nil),
	} {
		if got == v {
			t.Errorf("%s: same version", name)
		}
	}
	if teamVersion(cfg, []launcher.Launcher{l}) != v {
		t.Error("not stable")
	}
}

// #2784: a routine whose reviewers get no approval key is named as the
// problem, with the fix, not "A reviewer agent approves them instead".
func TestRecommendTeamSoloNoKey(t *testing.T) {
	t.Parallel()

	r := launcher.Launcher{ID: "r", Repo: "acme/app", Kind: "claude_code", Role: launcher.RoleBuilder,
		Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}}
	got, why := recommendTeam(config.Default(), []launcher.Launcher{r}, func(launcher.Launcher) bool { return false }, true)
	if got != team.SmallTeam || why != teamWhySoloNoKey || strings.Contains(why, "approves them instead") || !strings.Contains(why, "account the routine runs as") {
		t.Fatalf("got %s, %q", got, why)
	}
	if _, why = recommendTeam(config.Default(), nil, nil, true); why != teamWhySolo {
		t.Fatalf("nothing connected: %q", why)
	}
}

// The normal view's ranges (#23): most agents 1–50, reviewers 1–5, starts
// 1–1,000, fewest never past most; a value set above a range stays in
// reach, and server admins keep the full ranges.
func TestTeamNarrowRanges(t *testing.T) {
	t.Parallel()
	rows := func() *usageView {
		v := &usageView{}
		for _, r := range settings.UsageRows {
			v.Rows = append(v.Rows, usageRow{Key: r.Key, Max: r.Max, Value: 3})
		}
		return v
	}
	v := rows()
	narrowRanges(v, false)
	want := map[string]int{settings.UsageMost: 50, settings.UsageFewest: 3, settings.UsageReviewers: 5, settings.UsageStarts: 1000}
	for _, r := range v.Rows {
		if r.Max != want[r.Key] {
			t.Errorf("%s: max %d, want %d", r.Key, r.Max, want[r.Key])
		}
	}
	v = rows()
	v.Rows[1].Value = 80 // most, set by a server admin
	narrowRanges(v, false)
	if v.Rows[1].Max != 80 {
		t.Errorf("most set at 80 keeps 80 in reach, max %d", v.Rows[1].Max)
	}
	v = rows()
	narrowRanges(v, true)
	for _, r := range v.Rows {
		if top, _ := settings.UsageRowByKey(r.Key); r.Key != settings.UsageFewest && r.Max != top.Max {
			t.Errorf("server admin: %s max %d, want %d", r.Key, r.Max, top.Max)
		}
	}
}

// The budget bar: this repository's budget and what is used of it; none
// when there is no budget or its amounts aren't shown.
func TestTeamBudgetBar(t *testing.T) {
	t.Parallel()
	d := pageData{RepoPage: &repoData{Budget: &budgetBlock{Lines: []budgetLine{{Text: "other", Shown: true, Used: 1, Amount: 9}, {Mine: true, Shown: true, Used: 3_100_000, Amount: 5_000_000, Text: "Each week: 3.1M of 5M used"}}}}}
	b := d.TeamBudgetBar()
	if b == nil || b.To != 3_100_000 || b.Max != 5_000_000 || b.Width() != "62%" || b.Text != "Each week: 3.1M of 5M used" {
		t.Errorf("bar = %+v", b)
	}
	for _, blk := range []*budgetBlock{{None: true}, {Hidden: true}, {Lines: []budgetLine{{Mine: true, Text: "amounts shown to admins"}}}} {
		if b := (pageData{RepoPage: &repoData{Budget: blk}}).TeamBudgetBar(); b != nil {
			t.Errorf("%+v: bar %+v, want none", blk, b)
		}
	}
}
