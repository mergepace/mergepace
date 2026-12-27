package levels

import (
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

func TestValidate(t *testing.T) {
	cases := []struct {
		l    Level
		want string
	}{
		{Level{Ref: orgRef, Settings: one("agent", set(1))}, `Unknown setting "agent" at org fabrikam. Known settings: label, agents,`},
		{Level{Ref: orgRef, Settings: one(Label, setLock("x", "frozen"))}, "must be open, locked or stricter"},
		{Level{Ref: repoRef, Settings: one(ClaimMinutes, set("60"))}, "The value of claim_minutes at repo fabrikam/app must be a whole number of minutes from 10 to 1440"},
		{Level{Ref: repoRef, Settings: one(Agents, set(AgentRange{3, 2}))}, "must be the fewest and the most agents at the same time"},
		{Level{Ref: serverRef, Settings: one(Label, setLock("x", Stricter))}, "label at the server can be open or locked"},
	}
	for _, tc := range cases {
		err := tc.l.Validate()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("got %v, want %q", err, tc.want)
		}
	}
	if err := server().Validate(); err != nil {
		t.Errorf("server: %v", err)
	}
	if err := (Chain{Org: level(projectRef, nil)}).Validate(server()); err == nil || !strings.Contains(err.Error(), "A project level is in the org place") {
		t.Errorf("misplaced level: %v", err)
	}
	if err := (Chain{Org: level(orgRef, nil), Repo: level(repoRef, one(Label, set("x")))}).Validate(server()); err != nil {
		t.Errorf("good chain: %v", err)
	}
}

func TestWrongTypeCountsAsNotSet(t *testing.T) {
	c := Chain{Org: level(orgRef, one(ClaimMinutes, set(45))), Repo: level(repoRef, one(ClaimMinutes, set("15")))}
	if got := resolveOK(t, c, server()).Get(ClaimMinutes); got.Value != 45 || got.From != orgRef {
		t.Errorf("got %+v", got)
	}
}

func TestDefs(t *testing.T) {
	want := []Setting{Label, Agents, ReviewParallel, MaxOpenTasks, MaxWaiting, MaxOpenPerFolder, AimHours, ClaimMinutes, Instructions, Merge, RiskyFiles, RiskyFoundOff, Reviewers, AgentDetection, Mode, MaxPerHour, StopAfterBreak, FreshBase, ApprovalCarriesOver, AutoRevert, Train, TrainSize, TrainsAtOnce, TrustedStatuses, PRChecklist, Planner, PlannerSkipLimit, Improver, QA, QAURL, Security, Triage, Ideas, StartBudget, StartsPaused, RepoFiles, OneAtATime, FoldersFirst}
	want = append(want, SkillsOnly, RerunFailedOnMain, AboutCode, SuggestionsApply, SuggestionsRanges, BranchName, BranchTypes,
		UsageBudgets, RunMinutes, RunUsage, RunReviews, RunTasks, ReviewRounds, QuietHours, BiggestTask, PlanLimit, UseLeftover,
		AgentRules, References,
		RecoveryMode, RecoveryHelper, RecoveryAfter, RecoveryActions, RecoveryChecks,
		AppErrorsAct, AppErrorsHelperSees, AppErrorsTasksIn, PlannerTasks, MustReadNotReceived, SaveWork, Kinds)
	var got []Setting
	for _, d := range Defs() {
		got = append(got, d.Setting)
		if d.Name == "" || d.Today == "" || d.Type() == nil {
			t.Errorf("%s: incomplete %+v", d.Setting, d)
		}
		if l, ok := Lookup(d.Setting); !ok || l.Setting != d.Setting {
			t.Errorf("Lookup(%s)", d.Setting)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("settings %v, want %v", got, want)
	}
	stricter := map[Setting]bool{Agents: true, Merge: true, RiskyFiles: true, RiskyFoundOff: true, Reviewers: true, AgentDetection: true, Mode: true, MaxPerHour: true, StopAfterBreak: true, FreshBase: true, ApprovalCarriesOver: true, AutoRevert: true, Train: true, TrainsAtOnce: true, TrustedStatuses: true, Planner: true, PlannerSkipLimit: true, Improver: true, QA: true, Security: true, Triage: true, Ideas: true,
		ReviewParallel: true, MaxOpenTasks: true, MaxWaiting: true, MaxOpenPerFolder: true, StartBudget: true, StartsPaused: true, RepoFiles: true, OneAtATime: true, FoldersFirst: true, SkillsOnly: true, RerunFailedOnMain: true, AboutCode: true, SuggestionsApply: true, SuggestionsRanges: true,
		UsageBudgets: true, RunMinutes: true, RunUsage: true, RunReviews: true, RunTasks: true, ReviewRounds: true, QuietHours: true, BiggestTask: true, PlanLimit: true, UseLeftover: true,
		RecoveryMode: true, RecoveryActions: true, RecoveryChecks: true,
		AppErrorsAct: true, AppErrorsHelperSees: true, AppErrorsTasksIn: true, PlannerTasks: true, MustReadNotReceived: true, SaveWork: true}
	for _, d := range Defs() {
		if d.CanBeStricter() != stricter[d.Setting] {
			t.Errorf("%s: CanBeStricter = %v", d.Setting, d.CanBeStricter())
		}
	}
	if _, ok := Lookup("sources"); ok {
		t.Error("sources isn't built yet")
	}
	// Defs is a copy.
	Defs()[0].Name = "changed"
	if d, _ := Lookup(Label); d.Name != "Task label" {
		t.Error("Defs must return a copy")
	}
	// Every setting is resolved.
	if n := len(resolveOK(t, Chain{}, server()).Settings); n != len(want) {
		t.Errorf("resolved %d settings, want %d", n, len(want))
	}
}

func TestValidateRanges(t *testing.T) {
	for _, tc := range []struct {
		s Setting
		v any
	}{
		{ClaimMinutes, 0}, {ClaimMinutes, -5}, {ClaimMinutes, 25 * 60},
		{AimHours, -1.0}, {AimHours, 0.0}, {AimHours, math.Inf(1)}, {AimHours, math.NaN()},
	} {
		err := Level{Ref: orgRef, Settings: one(tc.s, set(tc.v))}.Validate()
		if err == nil || !(strings.Contains(err.Error(), "isn't a valid") || strings.Contains(err.Error(), "must be a")) {
			t.Errorf("%s = %v: %v", tc.s, tc.v, err)
		}
	}
}

func TestValidateGivesTheSameMessageEveryTime(t *testing.T) {
	l := Level{Ref: orgRef, Settings: map[Setting]Entry{
		Label: set(1), Agents: set("x"), ClaimMinutes: set("y"), Reviewers: set(2), Merge: set(3),
	}}
	first := l.Validate()
	if first == nil || !strings.Contains(first.Error(), "agents") {
		t.Fatalf("want the first setting by name (agents), got %v", first)
	}
	for range 50 {
		if err := l.Validate(); err == nil || err.Error() != first.Error() {
			t.Fatalf("got %v, then %v", first, err)
		}
	}
}

func TestValidateLimitsOfTodaysSettings(t *testing.T) {
	long := strings.Repeat("x", settings.MaxLabel+1)
	policy := mergerule.Default()
	policy.Rules = make([]mergerule.Rule, mergerule.MaxRules+1)
	for _, tc := range []struct {
		name string
		s    Setting
		v    any
	}{
		{"fewest below 1", Agents, AgentRange{0, 2}},
		{"most above the cap", Agents, AgentRange{1, settings.MaxAgents + 1}},
		{"empty label", Label, ""},
		{"long label", Label, long},
		{"label with a comma", Label, "a,b"},
		{"label with a control character", Label, "a\x00b"},
		{"long instructions", Instructions, strings.Repeat("x", settings.MaxInstructions+1)},
		{"merge that fails its check", Merge, policy},
	} {
		err := Level{Ref: orgRef, Settings: one(tc.s, set(tc.v))}.Validate()
		if err == nil || !strings.Contains(err.Error(), "can't be saved") {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	good := Level{Ref: orgRef, Settings: map[Setting]Entry{
		Label: set("agent-ready"), Agents: set(AgentRange{1, settings.MaxAgents}),
		Instructions: set("Line one.\nLine two."), Merge: set(mergerule.Default())}}
	if err := good.Validate(); err != nil {
		t.Errorf("good level: %v", err)
	}
}

// Organization labels and instructions refuse new text with an
// invisible filler or a line separator, as a repository's do; accents,
// emoji and the instructions' line breaks pass, and a value saved before
// the stricter check still resolves (#1992).
func TestValidateRefusesHiddenText(t *testing.T) {
	t.Parallel()
	for _, ref := range []Ref{orgRef} {
		for name, h := range map[string]string{"hangul filler": "\u3164", "braille blank": "\u2800", "line separator": "\u2028", "zero width space": "\u200b"} {
			for _, tc := range []struct {
				s Setting
				v string
			}{{Label, "rea" + h + "dy"}, {Instructions, "Do this." + h + "Then that."}} {
				err := Level{Ref: ref, Settings: one(tc.s, set(tc.v))}.Validate()
				if err == nil || !strings.Contains(err.Error(), "invisible or control character") {
					t.Errorf("%s: %s in %s: %v", ref.Kind, name, tc.s, err)
				}
			}
		}
	}
	ok := Level{Ref: orgRef, Settings: map[Setting]Entry{
		Label: set("prêt 🚀"), Instructions: set("Line one\n\tLine two, é, 👩\u200d💻")}}
	if err := ok.Validate(); err != nil {
		t.Errorf("accents, emoji and line breaks: %v", err)
	}
	old := Chain{Org: level(orgRef, map[Setting]Entry{Label: set("rea\u3164dy"), Instructions: set("Do this.\u3164")})}
	eff, err := Resolve(old, Level{Ref: Ref{Kind: Server}})
	if err != nil {
		t.Fatalf("saved values no longer resolve: %v", err)
	}
	if got := eff.Get(Label).Value; got != "rea\u3164dy" {
		t.Errorf("saved label resolved to %q", got)
	}
}

// Every setting says what values work, so a refused value never answers
// with a Go type name.
func TestEveryDefSaysWhatIsAllowed(t *testing.T) {
	t.Parallel()
	for _, d := range Defs() {
		if d.allowed == "" {
			t.Errorf("%s has no allowed text", d.Setting)
		}
	}
}

// The branch prefixes and accounts of agent_detection are checked as today's
// settings check them: one Mergepace can't use is refused, at every level.
func TestValidateAgentDetection(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		d    Detection
		want string
	}{
		{Detection{BranchPrefixes: []string{"bot/", "/bad"}}, `The branch prefix "/bad" can't be used`},
		{Detection{BranchPrefixes: []string{"has space/"}}, `The branch prefix "has space/" can't be used`},
		{Detection{Authors: []string{"not a name"}}, `The account "not a name" can't be used`},
	} {
		for _, ref := range []Ref{orgRef, repoRef} {
			err := (Level{Ref: ref, Settings: one(AgentDetection, set(c.d))}).Validate()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%+v at %v: %v, want %q", c.d, ref, err, c.want)
			}
		}
	}
	good := Detection{BranchPrefixes: []string{"bot/"}, Authors: []string{"my-agent[bot]"}}
	if err := (Level{Ref: repoRef, Settings: one(AgentDetection, set(good))}).Validate(); err != nil {
		t.Errorf("%+v: %v", good, err)
	}
}
