package levels

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/settings"
)

func TestFewestClampedToLoweredMost(t *testing.T) {
	cases := []struct {
		name   string
		org    Entry
		repo   AgentRange
		want   AgentRange
		floors int
	}{
		{"2 to 4 under a cap of 1", setLock(AgentRange{1, 1}, Stricter), AgentRange{2, 4}, AgentRange{1, 1}, 1},
		{"2 to 4 under a cap of 3", setLock(AgentRange{1, 3}, Stricter), AgentRange{2, 4}, AgentRange{2, 3}, 1},
		{"the most only goes down", setLock(AgentRange{1, 5}, Stricter), AgentRange{1, 3}, AgentRange{1, 3}, 1},
		{"the floor's fewest doesn't raise it", setLock(AgentRange{3, 5}, Stricter), AgentRange{1, 2}, AgentRange{1, 2}, 1},
		{"open: no floor", setLock(AgentRange{1, 1}, Open), AgentRange{2, 4}, AgentRange{2, 4}, 0},
	}
	for _, tc := range cases {
		c := Chain{Org: level(orgRef, one(Agents, tc.org)), Repo: level(repoRef, one(Agents, set(tc.repo)))}
		got := resolveOK(t, c, server()).Get(Agents)
		if got.Value != tc.want || got.From != repoRef || len(got.Floors) != tc.floors || got.LockedBy != nil {
			t.Errorf("%s: got %+v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestEveryFloorAboveTheLevelInForce(t *testing.T) {
	srv := server()
	srv.Settings[Agents] = setLock(AgentRange{1, 6}, Stricter)
	c := Chain{
		Org: level(orgRef, one(Agents, setLock(AgentRange{1, 3}, Stricter))),
		// Below a floor, the workspace's value on the repository may lock.
		Repo: onRepo(one(Agents, setLock(AgentRange{2, 5}, Locked)), one(Agents, set(AgentRange{4, 4}))),
	}
	got := resolveOK(t, c, srv).Get(Agents)
	want := Resolved{Setting: Agents, Set: true, Value: AgentRange{2, 3}, From: orgRef, LockedBy: refPtr(orgRef),
		Floors: []Held{{Level: serverRef, Value: AgentRange{1, 6}}, {Level: orgRef, Value: AgentRange{1, 3}}},
		Kept:   []Held{{Level: repoRef, Value: AgentRange{4, 4}}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	// A "stricter" lock at the level in force isn't its own floor.
	c = Chain{Org: level(orgRef, one(Agents, setLock(AgentRange{1, 3}, Stricter)))}
	got = resolveOK(t, c, server()).Get(Agents)
	if got.From != orgRef || got.Floors != nil || got.Value != (AgentRange{1, 3}) {
		t.Errorf("own stricter lock: %+v", got)
	}
}

func TestFloorWithoutItsOwnValue(t *testing.T) {
	srv := server() // most 8
	c := Chain{
		Org:  level(orgRef, one(Agents, Entry{Lock: Stricter})),
		Repo: level(repoRef, one(Agents, set(AgentRange{2, 10}))),
	}
	got := resolveOK(t, c, srv).Get(Agents)
	if got.Value != (AgentRange{2, 8}) || !reflect.DeepEqual(got.Floors, []Held{{Level: orgRef, Value: AgentRange{1, 8}}}) {
		t.Errorf("got %+v", got)
	}
}

// Lists are combined with their floors; the merge rules keep the set in
// force as Value, and their floors are decided set by set (strict_test.go).
func TestFloorsRecordedForListsAndMergeRules(t *testing.T) {
	for _, tc := range []struct {
		s                Setting
		floor, own, want any
	}{
		{RiskyFiles, []string{"**/auth/**"}, []string{"docs/**"}, []string{"**/auth/**", "docs/**"}},
		{OneAtATime, []string{"api/openapi.yaml"}, []string{"go.sum", "api/openapi.yaml"}, []string{"api/openapi.yaml", "go.sum"}},
		{Reviewers, []string{"1", "2"}, []string{"2", "3"}, []string{"2"}},
		{RiskyFoundOff, []string{"db/migrate/**", "go.mod"}, []string{"go.mod", "CODEOWNERS"}, []string{"go.mod"}},
		{AgentDetection, Detection{BranchPrefixes: []string{"claude/"}}, Detection{Authors: []string{"bot"}},
			Detection{BranchPrefixes: []string{"claude/"}, Authors: []string{"bot"}}},
		{Merge, mergerule.Default(), mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.AgentMerges}},
			mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.AgentMerges}}},
	} {
		c := Chain{Org: level(orgRef, one(tc.s, setLock(tc.floor, Stricter))), Repo: level(repoRef, one(tc.s, set(tc.own)))}
		got := resolveOK(t, c, server()).Get(tc.s)
		if !reflect.DeepEqual(got.Value, tc.want) || got.From != repoRef || !reflect.DeepEqual(got.Floors, []Held{{Level: orgRef, Value: tc.floor}}) {
			t.Errorf("%s: got %+v", tc.s, got)
		}
	}
}

// One change at a time: the nearest level's list wins while open, a
// lock keeps the list above, and a list that can't be used is refused at
// any level (fail closed), never dropped for a shorter one from above.
func TestOneAtATimeLevels(t *testing.T) {
	t.Parallel()

	c := Chain{Org: level(orgRef, one(OneAtATime, set([]string{"go.sum"}))), Repo: level(repoRef, one(OneAtATime, set([]string{"api/*.yaml"})))}
	if got := resolveOK(t, c, server()).Get(OneAtATime); !reflect.DeepEqual(got.Value, []string{"api/*.yaml"}) || got.From != repoRef {
		t.Errorf("open: got %+v", got)
	}
	c.Org.Settings[OneAtATime] = setLock([]string{"go.sum"}, Locked)
	if got := resolveOK(t, c, server()).Get(OneAtATime); !reflect.DeepEqual(got.Value, []string{"go.sum"}) || got.From != orgRef {
		t.Errorf("locked: got %+v", got)
	}
	c.Org.Settings[OneAtATime] = setLock([]string{"go.sum"}, Open)
	c.Repo.Settings[OneAtATime] = set([]string{"/etc/passwd"})
	if _, err := Resolve(c, server()); err == nil {
		t.Error("a list that can't be used resolved")
	}
	err := Level{Ref: repoRef, Settings: one(OneAtATime, set([]string{"a.go", "a.go"}))}.Validate()
	if err == nil || !strings.Contains(err.Error(), "listed twice") {
		t.Errorf("Validate twice: %v", err)
	}
	many := make([]string, config.MaxOneAtATime+1)
	for i := range many {
		many[i] = fmt.Sprintf("f%d", i)
	}
	if err := (Level{Ref: repoRef, Settings: one(OneAtATime, set(many))}).Validate(); err == nil {
		t.Error("Validate: more than the most allowed")
	}
}

func TestStricterWithoutDirection(t *testing.T) {
	for _, d := range Defs() {
		l := Level{Ref: orgRef, Settings: one(d.Setting, setLock(reflect.Zero(d.Type()).Interface(), Stricter))}
		if d.Setting == Agents {
			l.Settings[Agents] = setLock(AgentRange{1, 2}, Stricter)
		}
		if d.Setting == Merge {
			l.Settings[Merge] = setLock(mergerule.Default(), Stricter)
		}
		if d.Setting == Mode {
			l.Settings[Mode] = setLock(settings.ModeHandOut, Stricter)
		}
		if d.Setting == MaxPerHour {
			l.Settings[MaxPerHour] = setLock(10, Stricter)
		}
		if d.Setting == StopAfterBreak {
			l.Settings[StopAfterBreak] = setLock(mergerule.StopUntilGreen, Stricter)
		}
		if d.Setting == Planner {
			l.Settings[Planner] = setLock(config.PlannerQuestions, Stricter)
		}
		if d.Setting == Improver {
			l.Settings[Improver] = setLock(config.ImproverOnceADay, Stricter)
		}
		if d.Setting == QA {
			l.Settings[QA] = setLock(config.QAAfterDeploy, Stricter)
		}
		if d.Setting == Security {
			l.Settings[Security] = setLock(config.SecurityWeekly, Stricter)
		}
		if d.Setting == Triage {
			l.Settings[Triage] = setLock(config.TriageOn, Stricter)
		}
		if d.Setting == Ideas {
			l.Settings[Ideas] = setLock(config.IdeasAsk, Stricter)
		}
		if d.Setting == SuggestionsApply {
			l.Settings[SuggestionsApply] = setLock(config.SuggestionsAuto, Stricter)
		}
		if d.Setting == SuggestionsRanges {
			l.Settings[SuggestionsRanges] = setLock(config.TrialRanges{ReviewParallel: config.TrialRange{Fewest: 1, Most: 3}}, Stricter)
		}
		if d.Setting == Train {
			l.Settings[Train] = setLock(config.TrainAuto, Stricter)
		}
		if d.Setting == ReviewParallel || d.Setting == StartBudget || d.Setting == MaxOpenTasks || d.Setting == MaxWaiting || d.Setting == MaxOpenPerFolder || d.Setting == PlannerSkipLimit {
			l.Settings[d.Setting] = setLock(1, Stricter)
		}
		if d.Setting == StartsPaused {
			l.Settings[d.Setting] = setLock(false, Stricter)
		}
		if d.Setting == RecoveryMode {
			l.Settings[d.Setting] = setLock(string(recovery.ModeTell), Stricter)
		}
		if d.Setting == RecoveryActions || d.Setting == RecoveryChecks {
			l.Settings[d.Setting] = setLock(1, Stricter)
		}
		if order := appErrorsOrder(d.Setting); order != nil {
			l.Settings[d.Setting] = setLock(order[0], Stricter)
		}
		if d.Setting == PlannerTasks {
			l.Settings[d.Setting] = setLock(config.PlannerTasksPlanner, Stricter)
		}
		if d.Setting == MustReadNotReceived {
			l.Settings[d.Setting] = setLock(config.MustReadNotReceivedDefault, Stricter)
		}
		if d.Setting == TrainsAtOnce {
			l.Settings[d.Setting] = setLock("1", Stricter)
		}
		if d.Setting == SaveWork {
			l.Settings[d.Setting] = setLock(config.SaveWorkOff, Stricter)
		}
		if d.Setting == LeftoverBranches {
			l.Settings[d.Setting] = setLock(config.LeftoverOff, Stricter)
		}
		if d.Setting == AboutCode {
			l.Settings[d.Setting] = setLock(config.AboutCodeOff, Stricter)
		}
		if v, ok := usageSample[d.Setting]; ok {
			l.Settings[d.Setting] = setLock(v, Stricter)
		}
		err := l.Validate()
		if d.CanBeStricter() != (err == nil) {
			t.Errorf("%s: stricter allowed %v, Validate: %v", d.Setting, d.CanBeStricter(), err)
		}
		if err != nil && !strings.Contains(err.Error(), "can be open or locked") {
			t.Errorf("%s: %v", d.Setting, err)
		}
	}
	// Resolve fails closed: such a lock counts as locked.
	c := Chain{Org: level(orgRef, one(Label, setLock("org", Stricter))), Repo: level(repoRef, one(Label, set("repo")))}
	got := resolveOK(t, c, server()).Get(Label)
	if got.Value != "org" || got.LockedBy == nil || *got.LockedBy != orgRef {
		t.Errorf("stricter label: %+v", got)
	}
	// So does an unknown lock.
	c.Org.Settings[Label] = setLock("org", "frozen")
	if got := resolveOK(t, c, server()).Get(Label); got.Value != "org" || got.LockedBy == nil {
		t.Errorf("unknown lock: %+v", got)
	}
}

// The start budget and Reviewers at once: the nearest value wins when
// nothing locks them, a lock above wins over a lower value (kept, not
// applied), and under "only stricter" a lower value below is kept while a
// higher one is held to the level's (the lowest wins).
func TestLowerWinsLimits(t *testing.T) {
	t.Parallel()
	for _, s := range []Setting{StartBudget, ReviewParallel} {
		cases := []struct {
			name      string
			org       Entry
			repo      int
			want      int
			from      Ref
			locked    bool
			floored   bool
			keptValue int
		}{
			{name: "open: the repository's higher value", org: set(2), repo: 3, want: 3, from: repoRef},
			{name: "open: the repository's lower value", org: set(3), repo: 1, want: 1, from: repoRef},
			{name: "locked: the organization's, the repository's kept", org: setLock(2, Locked), repo: 1, want: 2, from: orgRef, locked: true, keptValue: 1},
			{name: "stricter: a lower value is kept", org: setLock(3, Stricter), repo: 1, want: 1, from: repoRef, floored: true},
			{name: "stricter: a higher value is held to the floor", org: setLock(2, Stricter), repo: 4, want: 2, from: repoRef, floored: true},
		}
		for _, tc := range cases {
			c := Chain{Org: level(orgRef, one(s, tc.org)), Repo: level(repoRef, one(s, set(tc.repo)))}
			got := resolveOK(t, c, server()).Get(s)
			if !got.Set || got.Value != tc.want || got.From != tc.from {
				t.Errorf("%s, %s: %+v, want %d from %v", s, tc.name, got, tc.want, tc.from)
			}
			if (got.LockedBy != nil) != tc.locked || tc.locked && *got.LockedBy != orgRef {
				t.Errorf("%s, %s: locked by %v", s, tc.name, got.LockedBy)
			}
			if tc.locked && (len(got.Kept) != 1 || got.Kept[0].Value != tc.keptValue) {
				t.Errorf("%s, %s: kept %+v", s, tc.name, got.Kept)
			}
			if (len(got.Floors) == 1) != tc.floored {
				t.Errorf("%s, %s: floors %+v", s, tc.name, got.Floors)
			}
		}
		// Raising past a "stricter" level is looser; lowering isn't.
		if !LooserThan(s, 2, 3) || LooserThan(s, 2, 1) {
			t.Errorf("%s: LooserThan doesn't say higher is looser", s)
		}
	}
}

// A number Mergepace can't use counts as the strictest (1), never as not
// set, and one of another type is refused rather than dropped for a looser
// value from above (fail closed).
func TestLimitsOutOfRangeAreStrictest(t *testing.T) {
	t.Parallel()
	for _, s := range []Setting{StartBudget, ReviewParallel} {
		for _, bad := range []int{0, -3, settings.MaxDailyStarts + 1} {
			c := Chain{Org: level(orgRef, one(s, set(4))), Repo: level(repoRef, one(s, set(bad)))}
			if got := resolveOK(t, c, server()).Get(s); got.Value != 1 || got.From != repoRef {
				t.Errorf("%s = %d at the repository: %+v, want 1", s, bad, got)
			}
			if err := (Level{Ref: repoRef, Settings: one(s, set(bad))}).Validate(); err == nil {
				t.Errorf("%s = %d: Validate took it", s, bad)
			}
		}
		c := Chain{Org: level(orgRef, one(s, set(4))), Repo: level(repoRef, one(s, set("10")))}
		if _, err := Resolve(c, server()); err == nil || !strings.Contains(err.Error(), "can't be used") {
			t.Errorf("%s of another type: %v, want refused", s, err)
		}
	}
	if err := (Level{Ref: orgRef, Settings: one(StartBudget, set(settings.MaxDailyStarts))}).Validate(); err != nil {
		t.Errorf("the most starts a day: %v", err)
	}
	if err := (Level{Ref: orgRef, Settings: one(ReviewParallel, set(settings.MaxReviewParallel+1))}).Validate(); err == nil {
		t.Error("reviewers at once above the server's range: Validate took it")
	}
}
