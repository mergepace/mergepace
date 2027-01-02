package team

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mergerule"
)

// The "Looser:" lines the tests expect.
const (
	plannerQs    = "Looser: Agents may answer builders' questions."
	plannerTasks = "Looser: Agents may write task issues, make existing issues ready and set tier labels, so builders take work you didn't approve one by one."
	improverOn   = "Looser: An agent may open bug and idea issues about how the team works."
)

// settingsFor is config.Default with answer a applied (or, for the custom
// names, a custom set).
func settingsFor(t *testing.T, name string) config.Config {
	t.Helper()
	c := config.Default()
	switch name {
	case "custom": // readable, but no answer's
		c.Merge, _ = mergerule.Preset("tests_pass")
		c.Planner, c.Improver = config.PlannerQuestionsAndPlans, config.ImproverOnceADay
		return c
	case "unreadable": // own rules, planner and improver Mergepace can't read
		c.Merge = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.People, People: 2}}
		c.Planner, c.Improver = "sometimes", "hourly"
		return c
	}
	p, err := Apply(c, nil, Answer(name))
	if err != nil {
		t.Fatal(err)
	}
	return p.Config
}

func TestApplyFromEachAnswer(t *testing.T) {
	t.Parallel()
	cases := []struct {
		from    string
		to      Answer
		changes []string // Setting: was → now
		looser  []string
	}{
		{"just_me", JustMe, nil, nil},
		{"just_me", SmallTeam, []string{`Planner agent: Off → Answer questions`}, []string{plannerQs}},
		{"just_me", FullTeam, []string{
			`Planner agent: Off → Everything`,
			`Improver agent: Off → Every 6 hours`,
		}, []string{plannerQs, plannerTasks, improverOn}},
		{"small_team", JustMe, []string{`Planner agent: Answer questions → Off`}, nil},
		{"small_team", SmallTeam, nil, nil},
		{"small_team", FullTeam, []string{
			`Planner agent: Answer questions → Everything`,
			`Improver agent: Off → Every 6 hours`,
		}, []string{plannerQs, plannerTasks, improverOn}},
		{"full_team", JustMe, []string{
			`Planner agent: Everything → Off`,
			`Improver agent: Every 6 hours → Off`,
		}, nil},
		{"full_team", SmallTeam, []string{
			`Planner agent: Everything → Answer questions`,
			`Improver agent: Every 6 hours → Off`,
		}, nil},
		{"full_team", FullTeam, nil, nil},
		// Custom: planner questions and plans, improver once a day.
		{"custom", JustMe, []string{
			`Planner agent: Questions and plans → Off`,
			`Improver agent: Once a day → Off`,
		}, nil},
		{"custom", SmallTeam, []string{
			`Planner agent: Questions and plans → Answer questions`,
			`Improver agent: Once a day → Off`,
		}, nil},
		{"custom", FullTeam, []string{
			`Planner agent: Questions and plans → Everything`,
			`Improver agent: Once a day → Every 6 hours`,
		}, []string{plannerQs, plannerTasks}},
		// Values Mergepace can't read count as off.
		{"unreadable", JustMe, []string{
			`Planner agent: a value Mergepace can't read (counts as Off) → Off`,
			`Improver agent: a value Mergepace can't read (counts as Off) → Off`,
		}, nil},
		{"unreadable", SmallTeam, []string{
			`Planner agent: a value Mergepace can't read (counts as Off) → Answer questions`,
			`Improver agent: a value Mergepace can't read (counts as Off) → Off`,
		}, []string{plannerQs}},
		{"unreadable", FullTeam, []string{
			`Planner agent: a value Mergepace can't read (counts as Off) → Everything`,
			`Improver agent: a value Mergepace can't read (counts as Off) → Every 6 hours`,
		}, []string{plannerQs, plannerTasks, improverOn}},
	}
	for _, tc := range cases {
		t.Run(tc.from+"_to_"+string(tc.to), func(t *testing.T) {
			t.Parallel()
			c := settingsFor(t, tc.from)
			p, err := Apply(c, nil, tc.to)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, ch := range p.Changes {
				got = append(got, ch.Setting+": "+ch.Was+" → "+ch.Now)
			}
			if !slices.Equal(got, tc.changes) {
				t.Errorf("changes:\n got %q\nwant %q", got, tc.changes)
			}
			if !slices.Equal(p.Looser, tc.looser) {
				t.Errorf("looser:\n got %q\nwant %q", p.Looser, tc.looser)
			}
			if a := InForce(p.Config); a != tc.to {
				t.Errorf("after applying, in force is %s, want %s", a, tc.to)
			}
			// Roles only: no answer changes a merge answer.
			if !reflect.DeepEqual(p.Config.Merge, c.Merge) {
				t.Errorf("merge rules changed:\n got %+v\nwant %+v", p.Config.Merge, c.Merge)
			}
		})
	}
}

func TestInForce(t *testing.T) {
	t.Parallel()
	daily := settingsFor(t, "small_team")
	daily.Improver = config.ImproverOnceADay
	plannerUnreadable := settingsFor(t, "just_me")
	plannerUnreadable.Planner = "sometimes" // counts as off
	improverUnreadable := settingsFor(t, "small_team")
	improverUnreadable.Improver = "hourly" // counts as off
	fullUnreadable := settingsFor(t, "full_team")
	fullUnreadable.Improver = "hourly" // counts as off: no longer Full team
	// The merge rules never decide it.
	ownRules := settingsFor(t, "small_team")
	ownRules.Merge = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.People, People: 2}}

	for name, tc := range map[string]struct {
		c    config.Config
		want Answer
	}{
		"server default":            {config.Default(), JustMe}, // planner and improver off
		"just me":                   {settingsFor(t, "just_me"), JustMe},
		"small team":                {settingsFor(t, "small_team"), SmallTeam},
		"full team":                 {settingsFor(t, "full_team"), FullTeam},
		"custom":                    {settingsFor(t, "custom"), Custom},
		"improver once a day":       {daily, Custom},
		"own merge rules":           {ownRules, SmallTeam},
		"planner can't be read":     {plannerUnreadable, JustMe},
		"improver can't be read":    {improverUnreadable, SmallTeam},
		"full, improver unreadable": {fullUnreadable, Custom},
	} {
		if got := InForce(tc.c); got != tc.want {
			t.Errorf("%s: in force is %s, want %s", name, got, tc.want)
		}
	}
}

// Who works here sets roles only: whatever the answer, the merge rules, the
// brake and every other setting stay as they were.
func TestApplyChangesNothingElse(t *testing.T) {
	t.Parallel()
	c := settingsFor(t, "custom")
	c.DocsTasks = "off"
	c.ReleaseNotes = "off"
	c.PlannerFollowUpTasks = false
	c.Pace.DailyStarts = 7
	c.Merge.Reviewers = []string{"review-bot[bot]"}
	c.Merge.MaxPerHour, c.Merge.StopAfterBreak = 3, "stop"
	for _, a := range Answers {
		p, err := Apply(c, nil, a)
		if err != nil {
			t.Fatal(err)
		}
		got := p.Config
		got.Planner, got.Improver = c.Planner, c.Improver
		if !reflect.DeepEqual(got, c) {
			t.Errorf("%s changed other settings", a)
		}
	}
}

func TestApplyLaunchers(t *testing.T) {
	t.Parallel()
	ls := []launcher.Launcher{
		{ID: "routine", Kind: "webhook", Role: launcher.RoleBuilder, RunsAs: "octo", CreatedBy: "someone"},
		{ID: "both", Kind: "claude_code", Role: launcher.RoleBuilder, Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}, CreatedBy: "ada"},
		{ID: "nobody", Kind: "webhook", Role: launcher.RoleBuilder},
		{ID: "reviewer-only", Kind: "webhook", Role: launcher.RoleReviewer},
		{ID: "worker", Kind: launcher.KindWorker, Role: launcher.RoleBuilder},
		{ID: "ci", Kind: launcher.KindStartEvent, Role: launcher.RoleBuilder},
	}
	p, err := Apply(settingsFor(t, "just_me"), ls, SmallTeam)
	if err != nil {
		t.Fatal(err)
	}
	roles := map[string][]launcher.Role{}
	for _, l := range p.Launchers {
		roles[l.ID] = l.Roles
		if err := checkFirst(l); err != "" {
			t.Errorf("%s: %s", l.ID, err)
		}
	}
	want := map[string][]launcher.Role{
		"routine": {launcher.RoleBuilder, launcher.RoleReviewer, launcher.RolePlanner},
		"both":    {launcher.RoleBuilder, launcher.RoleReviewer, launcher.RolePlanner},
		"nobody":  {launcher.RoleBuilder, launcher.RoleReviewer, launcher.RolePlanner},
	}
	if !reflect.DeepEqual(roles, want) {
		t.Errorf("roles %v, want %v (worker keys, start events and launchers without builders never change)", roles, want)
	}
	for _, line := range []string{
		"Looser: launcher routine also starts reviewer agents, and their approvals, as octo, would start to count for the merge rules.",
		"Looser: launcher routine also starts the planner agent.",
		"Looser: launcher both also starts the planner agent.",
		"Looser: launcher nobody also starts reviewer agents, and their approvals would start to count for the merge rules.",
	} {
		if !slices.Contains(p.Looser, line) {
			t.Errorf("missing %q in %q", line, p.Looser)
		}
	}
	for _, line := range p.Looser {
		if strings.Contains(line, "launcher both also starts reviewer") || strings.Contains(line, "worker") || strings.Contains(line, "launcher ci") {
			t.Errorf("unexpected %q", line)
		}
	}
	if ls[0].Roles != nil {
		t.Error("Apply changed the launchers it was given")
	}

	// Going back to Just me never takes a role away.
	var after []launcher.Launcher
	for _, l := range ls {
		for _, c := range p.Launchers {
			if c.ID == l.ID {
				l = c
			}
		}
		after = append(after, l)
	}
	back, err := Apply(p.Config, after, JustMe)
	if err != nil {
		t.Fatal(err)
	}
	if len(back.Launchers) != 0 || len(back.Looser) != 0 {
		t.Errorf("Just me changed launchers %v or was looser %q", back.Launchers, back.Looser)
	}

	// Full team adds the improver to them, looser for each.
	full, err := Apply(p.Config, after, FullTeam)
	if err != nil {
		t.Fatal(err)
	}
	if len(full.Launchers) != 3 || !slices.Contains(full.Looser, "Looser: launcher both also starts the improver agent.") {
		t.Errorf("full team launchers %v, looser %q", full.Launchers, full.Looser)
	}
}

// checkFirst says what is wrong with l's roles: its first role must stay
// first, and each role must be listed once.
func checkFirst(l launcher.Launcher) string {
	if len(l.Roles) == 0 || l.Roles[0] != l.Role {
		return "first role moved"
	}
	seen := map[launcher.Role]bool{}
	for _, r := range l.Roles {
		if seen[r] {
			return "role listed twice"
		}
		seen[r] = true
	}
	return ""
}

func TestApplyRefusesCustomAndUnknown(t *testing.T) {
	t.Parallel()
	c := settingsFor(t, "full_team")
	for _, a := range []Answer{Custom, "", "everything", "Just me"} {
		if _, err := Apply(c, nil, a); err == nil {
			t.Errorf("Apply(%q) gave no error", a)
		}
	}
}

func TestTitlesAndRoles(t *testing.T) {
	t.Parallel()
	for a, want := range map[Answer]string{JustMe: "Just me", SmallTeam: "Small team", FullTeam: "Full team", Custom: "Custom", "other": "Custom"} {
		if got := a.Title(); got != want {
			t.Errorf("%q.Title() = %q, want %q", a, got, want)
		}
	}
	if Known(Custom) || !Known(FullTeam) {
		t.Error("Known is wrong")
	}
	if r := Roles(Custom); r != nil {
		t.Errorf("Roles(Custom) = %v", r)
	}
	if r := Roles(JustMe); !slices.Equal(r, []launcher.Role{launcher.RoleBuilder}) {
		t.Errorf("Roles(JustMe) = %v", r)
	}
}

// Give turns the planner or the improver on alone: only that one changes,
// only its role is given, and its "Looser:" lines are the same as Apply's.
func TestGive(t *testing.T) {
	t.Parallel()
	ls := []launcher.Launcher{
		{ID: "routine", Kind: "webhook", Role: launcher.RoleBuilder, RunsAs: "octo"},
		{ID: "worker", Kind: launcher.KindWorker, Role: launcher.RoleBuilder},
		{ID: "reviewer-only", Kind: "webhook", Role: launcher.RoleReviewer},
	}
	c := settingsFor(t, "just_me")
	p, err := Give(c, ls, config.PlannerQuestions, "")
	if err != nil {
		t.Fatal(err)
	}
	if p.Config.Planner != config.PlannerQuestions || p.Config.Improver != c.Improver || p.Answer != SmallTeam {
		t.Errorf("planner %q, improver %q, answer %s", p.Config.Planner, p.Config.Improver, p.Answer)
	}
	if len(p.Launchers) != 1 || p.Launchers[0].ID != "routine" || !slices.Equal(p.Launchers[0].Roles, []launcher.Role{launcher.RoleBuilder, launcher.RolePlanner}) {
		t.Errorf("launchers %+v, want routine with builder and planner", p.Launchers)
	}
	want := []string{plannerQs, "Looser: launcher routine also starts the planner agent."}
	if !slices.Equal(p.Looser, want) {
		t.Errorf("looser %q, want %q", p.Looser, want)
	}

	p, err = Give(c, ls, "", config.ImproverOnceADay)
	if err != nil {
		t.Fatal(err)
	}
	if p.Config.Planner != c.Planner || p.Config.Improver != config.ImproverOnceADay || p.Answer != Custom {
		t.Errorf("planner %q, improver %q, answer %s", p.Config.Planner, p.Config.Improver, p.Answer)
	}
	if len(p.Launchers) != 1 || !slices.Equal(p.Launchers[0].Roles, []launcher.Role{launcher.RoleBuilder, launcher.RoleImprover}) {
		t.Errorf("launchers %+v, want routine with builder and improver", p.Launchers)
	}
	if !slices.Contains(p.Looser, improverOn) {
		t.Errorf("looser %q, want %q", p.Looser, improverOn)
	}

	// Turning one off gives nobody a role and is never looser.
	p, err = Give(settingsFor(t, "small_team"), ls, config.PlannerOff, "")
	if err != nil || len(p.Launchers) != 0 || len(p.Looser) != 0 {
		t.Errorf("planner off: launchers %+v, looser %q, err %v", p.Launchers, p.Looser, err)
	}
	for _, bad := range [][2]string{{"sometimes", ""}, {"", "hourly"}} {
		if _, err := Give(c, ls, bad[0], bad[1]); err == nil {
			t.Errorf("Give(%q, %q) took a value config doesn't know", bad[0], bad[1])
		}
	}
}
