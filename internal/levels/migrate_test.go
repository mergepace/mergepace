package levels

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// serverLevel is base as the server's level: each setting's value, open.
func serverLevel(base config.Config) Level {
	l := Level{Ref: Ref{Kind: Server}, Settings: map[Setting]Entry{}}
	for s, v := range values(base, nil) {
		l.Settings[s] = Entry{Value: v}
	}
	return l
}

var copyRef = Ref{Kind: Repo, ID: "github.com:200", Name: "fabrikam/app"}

// inForce is what a repository's settings come to, written the same way for
// today (settings.Settings.Apply) and for levels (Resolve), so the two can be
// compared.
type inForce struct {
	Label        string
	Agents       AgentRange
	AimHours     float64
	ClaimMinutes int
	Instructions string
	Mode         string
	Planner      string
	Improver     string
	Ideas        string
	FoundOff     []string
	Detection    Detection
	StartBudget  int
	Reviewers    int
	StartsPaused bool
	Train        string
	TrainSize    int
	// Merge is the rules a pull request is decided with: the marker filled
	// with the risky-files list in force, the trusted reviewers and the
	// brake in force.
	Merge mergerule.Policy
}

func nilIfEmpty(l []string) []string {
	if len(l) == 0 {
		return nil
	}
	return l
}

// today is what st over base gives before levels.
func today(st settings.Settings, base config.Config) inForce {
	c := st.Apply(base)
	m := c.Merge
	m.MaxPerHour, m.StopAfterBreak = m.MergesPerHour(), m.StopAfter()
	fresh := m.FreshBaseOn()
	m.FreshBase = &fresh
	carry := m.CarryOn()
	m.ApprovalCarriesOver = &carry
	revert := m.AutoRevertOn()
	m.AutoRevert = &revert
	m = m.WithRiskyFiles(nil)
	m.Reviewers = nilIfEmpty(m.Reviewers)
	train, size := TrainInForce(c)
	return inForce{Train: train, TrainSize: size, Label: c.Tasks.Label, Agents: AgentRange{c.Pace.MinAgents, c.Pace.MaxAgents}, AimHours: c.Pace.TargetMergeHours,
		ClaimMinutes: c.Leases.TTLMinutes, Instructions: st.Instructions, Mode: st.ModeNow(),
		Planner: c.PlannerLevel(), Improver: c.ImproverLevel(), Ideas: c.IdeasLevel(), FoundOff: nilIfEmpty(st.RiskyFoundOff),
		Detection: Detection{BranchPrefixes: nilIfEmpty(c.Agents.BranchPrefixes), Authors: nilIfEmpty(c.Agents.Authors)}, Merge: m,
		StartBudget: c.Pace.DailyStarts, Reviewers: st.Reviewers(), StartsPaused: st.StartsPaused}
}

// after is what the levels resolve to, with the server's agent lists added
// to the agent detection in force, as every reader of levels does.
func after(t *testing.T, eff Effective, base config.Config) inForce {
	t.Helper()
	str := func(s Setting) string { v, _ := eff.Get(s).Value.(string); return v }
	var out inForce
	out.Label, out.Instructions, out.Mode = str(Label), str(Instructions), str(Mode)
	out.Planner, out.Improver, out.Ideas = str(Planner), str(Improver), str(Ideas)
	out.Agents, _ = eff.Get(Agents).Value.(AgentRange)
	out.AimHours, _ = eff.Get(AimHours).Value.(float64)
	out.ClaimMinutes, _ = eff.Get(ClaimMinutes).Value.(int)
	out.StartBudget, _ = eff.Get(StartBudget).Value.(int)
	out.Reviewers, _ = eff.Get(ReviewParallel).Value.(int)
	out.StartsPaused, _ = eff.Get(StartsPaused).Value.(bool)
	out.Train = str(Train)
	out.TrainSize, _ = eff.Get(TrainSize).Value.(int)
	fo, _ := eff.Get(RiskyFoundOff).Value.([]string)
	out.FoundOff = nilIfEmpty(fo)
	det, _ := eff.Get(AgentDetection).Value.(Detection)
	det = Detection{BranchPrefixes: base.Agents.BranchPrefixes, Authors: base.Agents.Authors}.Add(det)
	out.Detection = Detection{BranchPrefixes: nilIfEmpty(det.BranchPrefixes), Authors: nilIfEmpty(det.Authors)}
	if len(eff.MergeSets) != 1 {
		t.Fatalf("merge sets = %d, want 1 (no locks): %+v", len(eff.MergeSets), eff.MergeSets)
	}
	set := eff.MergeSets[0]
	m := set.Policy.WithRiskyFiles(set.RiskyFiles)
	m.Reviewers = nilIfEmpty(m.Reviewers)
	m.MaxPerHour, _ = eff.Get(MaxPerHour).Value.(int)
	m.StopAfterBreak, _ = eff.Get(StopAfterBreak).Value.(string)
	fresh, _ := eff.Get(FreshBase).Value.(bool)
	m.FreshBase = &fresh
	carry, _ := eff.Get(ApprovalCarriesOver).Value.(bool)
	m.ApprovalCarriesOver = &carry
	revert, _ := eff.Get(AutoRevert).Value.(bool)
	m.AutoRevert = &revert
	out.Merge = m
	return out
}

func copyBase() config.Config {
	base := config.Default()
	base.Merge.Reviewers = []string{"coderabbitai[bot]"}
	base.Merge.MaxPerHour = 6
	return base
}

func ownRules(risky []string) *mergerule.Policy {
	p := mergerule.Answers{AgentsMerge: mergerule.MergeSmall, Rest: mergerule.Outcome{Kind: mergerule.ReviewerAgent},
		Risky: mergerule.Outcome{Kind: mergerule.People, People: 1}, RiskyFiles: risky}.Lines()
	return &p
}

// Every repository's settings in force are the same before and after the
// copy, whatever it saved; only what differs from the server's is copied,
// with merge rules saved on purpose always copied.
func TestCopyKeepsSettingsInForce(t *testing.T) {
	t.Parallel()
	base := copyBase()
	defaults := func() settings.Settings { return settings.From("fabrikam/app", base) }
	preset, _ := mergerule.Preset("balanced")
	cases := []struct {
		name   string
		edit   func(*settings.Settings)
		copied []Setting
		risky  []string // the risky_files copied, if any
	}{
		{name: "the server's settings", edit: func(*settings.Settings) {}},
		{name: "own numbers and text", edit: func(st *settings.Settings) {
			st.Label, st.MinAgents, st.MaxAgents, st.TargetMergeHours, st.ClaimMinutes = "ready", 2, 5, 12, 90
			st.Instructions = "Work on {task}."
		}, copied: []Setting{Label, Agents, AimHours, ClaimMinutes, Instructions}},
		{name: "own start budget, reviewers at once and a pause", edit: func(st *settings.Settings) {
			st.DailyStarts, st.ReviewParallel, st.StartsPaused = 10, 1, true
		}, copied: []Setting{StartBudget, ReviewParallel, StartsPaused}},
		{name: "a start budget and reviewers equal to the server's aren't copied", edit: func(st *settings.Settings) {
			st.DailyStarts, st.ReviewParallel = base.Pace.DailyStarts, settings.DefaultReviewParallel
		}},
		{name: "reviewers at once out of range is the default, as the dispatcher reads it", edit: func(st *settings.Settings) {
			st.ReviewParallel = settings.MaxReviewParallel + 4
		}},
		{name: "mode and team", edit: func(st *settings.Settings) {
			st.Mode, st.Planner, st.Improver, st.Ideas = settings.ModeWatch, config.PlannerQuestions, config.ImproverOnceADay, config.IdeasDecide
		}, copied: []Setting{Mode, Planner, Improver, Ideas}},
		{name: "a mode it can't read is Watch only", edit: func(st *settings.Settings) { st.Mode = "sideways" }, copied: []Setting{Mode}},
		{name: "agent detection is added to the server's", edit: func(st *settings.Settings) {
			st.AgentBranchPrefixes, st.AgentAuthors = []string{"bot/"}, []string{"helper[bot]"}
		}, copied: []Setting{AgentDetection}},
		{name: "agent detection the server already lists isn't copied", edit: func(st *settings.Settings) {
			st.AgentBranchPrefixes = slices.Clone(base.Agents.BranchPrefixes)
		}},
		{name: "only the repository's own additions are copied", edit: func(st *settings.Settings) {
			st.AgentBranchPrefixes = append([]string{"bot/"}, base.Agents.BranchPrefixes...)
		}, copied: []Setting{AgentDetection}},
		{name: "found files turned off", edit: func(st *settings.Settings) { st.RiskyFoundOff = []string{"deploy/**"} }, copied: []Setting{RiskyFoundOff}},
		{name: "merge rules equal to the server's are copied", edit: func(st *settings.Settings) {
			m := base.Merge
			st.Merge = &m
		}, copied: []Setting{Merge}},
		{name: "own rules without reviewers trust none", edit: func(st *settings.Settings) {
			st.Merge = ownRules([]string{mergerule.RiskyMarker})
		}, copied: []Setting{Merge, Reviewers}},
		{name: "own risky files are split out", edit: func(st *settings.Settings) {
			st.Merge = ownRules([]string{"infra/**", "**/secrets/**"})
			st.Merge.Reviewers = []string{"reviewbot[bot]"}
			st.Merge.MaxPerHour, st.Merge.StopAfterBreak = 2, mergerule.StopUntilPerson
		}, copied: []Setting{Merge, RiskyFiles, Reviewers, MaxPerHour, StopAfterBreak}, risky: []string{"infra/**", "**/secrets/**"}},
		// merge.fresh_base (#3764) is a setting of its own, as the brake is.
		{name: "waiting for a fresh base turned off", edit: func(st *settings.Settings) {
			m := base.Merge
			m.FreshBase = mergerule.FreshBaseOff()
			st.Merge = &m
		}, copied: []Setting{Merge, FreshBase}},
		// merge.approval_carries_over (#5062) too.
		{name: "approval carry-over turned on", edit: func(st *settings.Settings) {
			m := base.Merge
			on := true
			m.ApprovalCarriesOver = &on
			st.Merge = &m
		}, copied: []Setting{Merge, ApprovalCarriesOver}},
		// merge.auto_revert (#5306) too.
		{name: "auto-revert turned on", edit: func(st *settings.Settings) {
			m := base.Merge
			on := true
			m.AutoRevert = &on
			st.Merge = &m
		}, copied: []Setting{Merge, AutoRevert}},
		// merge.train and merge.train_size (#5892) are settings of their own.
		{name: "own “Merge changes together”", edit: func(st *settings.Settings) {
			st.Train, st.TrainSize = config.TrainOff, 3
		}, copied: []Setting{Train, TrainSize}},
		{name: "a train size it can't use turns the train off", edit: func(st *settings.Settings) {
			st.TrainSize = config.MaxTrainSize + 1
		}, copied: []Setting{Train}},
		// merge.queue (#723) goes with the merge rules, at every level.
		{name: "own rules with a merge queue", edit: func(st *settings.Settings) {
			st.Merge = ownRules([]string{mergerule.RiskyMarker})
			st.Merge.Reviewers = slices.Clone(base.Merge.Reviewers)
			st.Merge.Queue = "github_merge_queue"
		}, copied: []Setting{Merge}},
		{name: "the server's rules with the merge queue turned off", edit: func(st *settings.Settings) {
			m := base.Merge
			m.Queue = mergerule.QueueOff
			st.Merge = &m
		}, copied: []Setting{Merge}},
		{name: "a preset keeps the marker", edit: func(st *settings.Settings) {
			p := preset
			p.Reviewers = slices.Clone(base.Merge.Reviewers)
			st.Merge = &p
		}, copied: []Setting{Merge}},
		{name: "own lines that aren't the questions stay as they are", edit: func(st *settings.Settings) {
			st.Merge = &mergerule.Policy{Rules: []mergerule.Rule{{When: mergerule.Cond{Touches: []string{"infra/**"}}, Then: mergerule.Outcome{Kind: mergerule.Never}}},
				Default: mergerule.Outcome{Kind: mergerule.AgentMerges}, Reviewers: []string{"coderabbitai[bot]"}}
		}, copied: []Setting{Merge}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := defaults()
			tc.edit(&st)
			lvl, err := Copy(copyRef, st, base)
			if err != nil {
				t.Fatal(err)
			}
			var got []Setting
			for s := range lvl.Settings {
				got = append(got, s)
			}
			slices.Sort(got)
			want := slices.Clone(tc.copied)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("copied %v, want %v", got, want)
			}
			if r, _ := lvl.Settings[RiskyFiles].Value.([]string); !slices.Equal(r, tc.risky) {
				t.Errorf("risky files copied %v, want %v", r, tc.risky)
			}
			if tc.risky != nil {
				if m := lvl.Settings[Merge].Value.(mergerule.Policy); !slices.Equal(m.Rules[1].When.Touches, []string{mergerule.RiskyMarker}) {
					t.Errorf("the Risky files line touches %v, want the marker", m.Rules[1].When.Touches)
				}
			}
			// Overlay is the way back: over a saved row whose held
			// settings are stale (they stay as they were at the copy), it
			// gives the same settings in force, and the same level again.
			stale := defaults()
			stale.Label, stale.MaxAgents, stale.Mode, stale.Instructions = "stale", 9, settings.ModeHandOut, "Old."
			stale.Merge, stale.AgentAuthors, stale.RiskyFoundOff = ownRules([]string{"old/**"}), []string{"old[bot]"}, []string{"old/**"}
			stale.DailyStarts, stale.ReviewParallel = 7, 4
			// The saved row stays the repository's own pause switch: Overlay
			// keeps it, as it keeps the settings levels don't hold.
			stale.StartsPaused = st.StartsPaused
			stale.PlannerDaily = 3 // a setting levels don't hold
			back := Overlay(stale, lvl, base)
			if back.PlannerDaily != 3 {
				t.Errorf("Overlay changed a setting levels don't hold: planner starts a day %d", back.PlannerDaily)
			}
			if b, a := today(st, base), today(back, base); !reflect.DeepEqual(b, a) {
				t.Errorf("in force from the overlay differs:\nsaved   %+v\noverlay %+v", b, a)
			}
			again, err := Copy(copyRef, back, base)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(again.Settings, lvl.Settings) {
				t.Errorf("copy of the overlay = %+v, want %+v", again.Settings, lvl.Settings)
			}
			eff, err := Resolve(Chain{Repo: &lvl}, serverLevel(base))
			if err != nil {
				t.Fatal(err)
			}
			if b, a := today(st, base), after(t, eff, base); !reflect.DeepEqual(b, a) {
				t.Errorf("in force before and after the copy differ:\nbefore %+v\nafter  %+v", b, a)
			}
		})
	}
}

// A repository whose settings resolve to the server's without one copied
// row still gets the server's, and one with no saved settings at all is
// the server's: the copy of a repository that saved nothing is empty.
func TestCopyOfDefaultsIsEmpty(t *testing.T) {
	t.Parallel()
	base := copyBase()
	lvl, err := Copy(copyRef, settings.From("fabrikam/app", base), base)
	if err != nil || len(lvl.Settings) != 0 {
		t.Fatalf("copy = %+v, %v; want nothing copied", lvl.Settings, err)
	}
	if lvl.Ref != copyRef {
		t.Fatalf("ref = %+v", lvl.Ref)
	}
}

// A value a level can't use is refused, never copied to be dropped for the
// server's (fail closed), and a copy is only for a repository level.
func TestCopyRefuses(t *testing.T) {
	t.Parallel()
	base := copyBase()
	st := settings.From("fabrikam/app", base)
	st.ClaimMinutes = 1 // below the least a claim may last
	if _, err := Copy(copyRef, st, base); err == nil || !strings.Contains(err.Error(), "claim_minutes") {
		t.Fatalf("err = %v, want claim_minutes refused", err)
	}
	st = settings.From("fabrikam/app", base)
	st.MinAgents, st.MaxAgents = 4, 2
	if _, err := Copy(copyRef, st, base); err == nil || !strings.Contains(err.Error(), "agents") {
		t.Fatalf("err = %v, want agents refused", err)
	}
	for _, ref := range []Ref{{Kind: Org, ID: "github.com:100"}, {Kind: Repo}} {
		if _, err := Copy(ref, settings.From("fabrikam/app", base), base); err == nil {
			t.Errorf("copy to %+v: no error", ref)
		}
	}
}

// Splitting the risky-files list out only happens when filling the marker
// gives the same lines back.
func TestSplitRisky(t *testing.T) {
	t.Parallel()
	p := *ownRules([]string{"infra/**"})
	out, risky, ok := splitRisky(p)
	if !ok || !slices.Equal(risky, []string{"infra/**"}) || !slices.Equal(out.Rules[1].When.Touches, []string{mergerule.RiskyMarker}) {
		t.Fatalf("split = %v %v %v", out.Rules[1].When.Touches, risky, ok)
	}
	if !slices.Equal(p.Rules[1].When.Touches, []string{"infra/**"}) {
		t.Fatalf("the rules given were changed: %v", p.Rules[1].When.Touches)
	}
	// Two patterns the same but for case read back, but filling the marker
	// keeps one: not split.
	if _, _, ok := splitRisky(*ownRules([]string{"infra/**", "INFRA/**"})); ok {
		t.Fatal("split a list the marker can't give back")
	}
	if _, _, ok := splitRisky(*ownRules([]string{mergerule.RiskyMarker, "infra/**"})); ok {
		t.Fatal("split a list holding the marker")
	}
}

// The copy writes only the repository's own additions to agent detection,
// so a later change to the server's lists still reaches the repository.
func TestCopyAgentDetectionFollowsServer(t *testing.T) {
	t.Parallel()
	base := copyBase()
	st := settings.From("fabrikam/app", base)
	st.AgentBranchPrefixes = append([]string{"bot/"}, base.Agents.BranchPrefixes...)
	st.AgentAuthors = []string{"Helper[bot]", " helper[bot] "}
	lvl, err := Copy(copyRef, st, base)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := lvl.Settings[AgentDetection].Value.(Detection)
	if !slices.Equal(got.BranchPrefixes, []string{"bot/"}) || !slices.Equal(got.Authors, []string{"Helper[bot]"}) {
		t.Fatalf("copied %+v, want the repository's own additions only", got)
	}
	// The server adds a prefix later: the repository gets it too.
	later := Detection{BranchPrefixes: append(slices.Clone(base.Agents.BranchPrefixes), "devin/")}.Add(got)
	if !slices.Contains(later.BranchPrefixes, "devin/") || !slices.Contains(later.BranchPrefixes, "bot/") {
		t.Fatalf("in force after the server's change = %+v, want both the server's new prefix and the repository's own", later)
	}
}

func TestDetectionWithout(t *testing.T) {
	t.Parallel()
	d := Detection{BranchPrefixes: []string{"a/", "A/", "a/", ""}, Authors: []string{"Bot", "bot", "other", " "}}
	got := d.Without(Detection{BranchPrefixes: []string{"a/"}, Authors: []string{"BOT"}})
	if !slices.Equal(got.BranchPrefixes, []string{"A/"}) || !slices.Equal(got.Authors, []string{"other"}) {
		t.Fatalf("Without = %+v", got)
	}
}

// KeepHeld puts back every setting levels hold and keeps the rest of the
// edit: what a save writes to the saved row once levels are on.
func TestKeepHeld(t *testing.T) {
	t.Parallel()
	base := copyBase()
	kept := settings.From("fabrikam/app", base)
	edited := kept
	edited.Label, edited.MinAgents, edited.MaxAgents, edited.TargetMergeHours, edited.ClaimMinutes = "new", 0, 1, 3, 45
	edited.Instructions, edited.Mode, edited.Planner, edited.Improver, edited.Ideas = "New.", settings.ModeWatch, config.PlannerAll, config.ImproverOnceADay, config.IdeasDecide
	edited.RiskyFoundOff, edited.AgentBranchPrefixes, edited.AgentAuthors = []string{"x/**"}, []string{"bot/"}, []string{"b[bot]"}
	edited.Merge = ownRules(nil)
	edited.DailyStarts, edited.ReviewParallel = 4, 1
	edited.StartsPaused, edited.PlannerDaily, edited.OnlyKnownAgents = true, 3, true
	got := KeepHeld(edited, kept)
	want := kept
	// Starting agents paused stays as edited: the row is the repository's
	// own switch.
	want.StartsPaused, want.PlannerDaily, want.OnlyKnownAgents = true, 3, true
	if !reflect.DeepEqual(got, want) {
		t.Errorf("KeepHeld = %+v\nwant %+v", got, want)
	}
	// Every setting levels hold is put back: the copy of the result is the
	// copy of kept.
	a, errA := Copy(copyRef, got, base)
	paused := kept
	paused.StartsPaused = true
	b, errB := Copy(copyRef, paused, base)
	if errA != nil || errB != nil || !reflect.DeepEqual(a, b) {
		t.Errorf("copy after KeepHeld = %+v (%v), want %+v (%v)", a, errA, b, errB)
	}
}

// The server file's mode: (#1160) at the server's level: the copy never
// writes Full for a repository that never set a mode (that would cover a
// stricter server mode), and the lock decides what a saved mode does:
// stricter keeps the stricter of both, open keeps the repository's own.
func TestCopyServerMode(t *testing.T) {
	t.Parallel()
	base := copyBase()
	base.Mode = config.ModeHandOutWork
	cases := []struct {
		name  string
		saved string // the repository's saved mode, "" for none
		lock  Lock
		want  string
	}{
		{"stricter, saved Full", settings.ModeFull, Stricter, settings.ModeHandOut},
		{"stricter, saved Watch only", settings.ModeWatch, Stricter, settings.ModeWatch},
		{"stricter, none saved", "", Stricter, settings.ModeHandOut},
		{"open, none saved", "", Open, settings.ModeHandOut},
		{"open, saved Full", settings.ModeFull, Open, settings.ModeFull},
		{"open, saved Watch only", settings.ModeWatch, Open, settings.ModeWatch},
		{"locked, saved Full", settings.ModeFull, Locked, settings.ModeHandOut},
		{"stricter, saved one it can't read", "sideways", Stricter, settings.ModeWatch},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := settings.From("fabrikam/app", base)
			st.Mode = tc.saved
			lvl, err := Copy(copyRef, st, base)
			if err != nil {
				t.Fatal(err)
			}
			e, copied := lvl.Settings[Mode]
			if copied != (tc.saved != "") {
				t.Errorf("mode copied = %v (%v), want %v", copied, e.Value, tc.saved != "")
			}
			server := serverLevel(base)
			if v := server.Settings[Mode].Value; v != settings.ModeHandOut {
				t.Fatalf("server's mode = %v, want hand_out_work", v)
			}
			se := server.Settings[Mode]
			se.Lock = tc.lock
			server.Settings[Mode] = se
			eff, err := Resolve(Chain{Repo: &lvl}, server)
			if err != nil {
				t.Fatal(err)
			}
			if got := eff.Get(Mode).Value; got != tc.want {
				t.Errorf("mode in force = %v, want %v", got, tc.want)
			}
		})
	}
	// Without a mode: in the file the server's is Full, as before.
	if v := serverLevel(copyBase()).Settings[Mode].Value; v != settings.ModeFull {
		t.Errorf("server's mode unset = %v, want full", v)
	}
}

// A repository's own branch naming is copied to its level, read back the
// same, and a repository that sets none stays on the server's.
func TestCopyBranchNaming(t *testing.T) {
	t.Parallel()
	base := config.Default()
	st := settings.From("fabrikam/app", base)
	st.AgentBranchName, st.AgentBranchTypes = "{issue}-{slug}", map[string]string{"enhancement": "feat"}
	lvl, err := Copy(repoRef, st, base)
	if err != nil {
		t.Fatal(err)
	}
	if lvl.Settings[BranchName].Value != "{issue}-{slug}" || !reflect.DeepEqual(lvl.Settings[BranchTypes].Value, map[string]string{"enhancement": "feat"}) {
		t.Errorf("copied %+v", lvl.Settings)
	}
	back := Overlay(settings.Settings{}, lvl, base)
	if back.AgentBranchName != "{issue}-{slug}" || back.AgentBranchTypes["enhancement"] != "feat" {
		t.Errorf("read back %q %v", back.AgentBranchName, back.AgentBranchTypes)
	}
	lvl, err = Copy(repoRef, settings.From("fabrikam/app", base), base)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := lvl.Settings[BranchName]; ok {
		t.Error("a repository with no naming of its own copied one")
	}
}

// A repository whose saved settings were moved to levels before Agent
// starts a day and Reviewers at once joined them keeps its own values
// (#3700): with 1000 and 4 saved, the level resolves to 24 and 2, the
// server's, until CopyLater copies them, and to 1000 and 4 after.
func TestCopyLaterKeepsSavedStarts(t *testing.T) {
	t.Parallel()
	for _, serverBudget := range []int{24, 0} {
		base := copyBase()
		base.Pace.DailyStarts = serverBudget
		st := settings.From("fabrikam/app", base)
		st.MinAgents, st.MaxAgents = 2, 8
		st.DailyStarts, st.ReviewParallel = 1000, 4
		lvl, err := Copy(copyRef, st, base)
		if err != nil {
			t.Fatal(err)
		}
		// The copy as it ran before the two settings joined levels.
		delete(lvl.Settings, StartBudget)
		delete(lvl.Settings, ReviewParallel)
		eff, err := Resolve(Chain{Repo: &lvl}, serverLevel(base))
		if err != nil {
			t.Fatal(err)
		}
		if n, _ := eff.Get(ReviewParallel).Value.(int); n != settings.DefaultReviewParallel {
			t.Fatalf("server %d: reviewers at once before = %d, want the server's %d", serverBudget, n, settings.DefaultReviewParallel)
		}
		if r := eff.Get(StartBudget); serverBudget > 0 && r.Value != serverBudget || serverBudget == 0 && r.Set {
			t.Fatalf("server %d: agent starts a day before = %+v, want the server's", serverBudget, r)
		}
		later := CopyLater(copyRef, st, base, func(Setting) bool { return true })
		want := map[Setting]Entry{StartBudget: {Value: 1000}, ReviewParallel: {Value: 4}}
		if !reflect.DeepEqual(later.Settings, want) || later.Ref != copyRef {
			t.Fatalf("server %d: CopyLater = %+v, want %v", serverBudget, later, want)
		}
		for s, e := range later.Settings {
			lvl.Settings[s] = e
		}
		eff, err = Resolve(Chain{Repo: &lvl}, serverLevel(base))
		if err != nil {
			t.Fatal(err)
		}
		if n, _ := eff.Get(StartBudget).Value.(int); n != 1000 {
			t.Errorf("server %d: agent starts a day after = %d, want 1000", serverBudget, n)
		}
		if n, _ := eff.Get(ReviewParallel).Value.(int); n != 4 {
			t.Errorf("server %d: reviewers at once after = %d, want 4", serverBudget, n)
		}
	}
}

// CopyLater copies a setting only where the level never had it, and only a
// value of the repository's own.
func TestCopyLaterOnlyOnce(t *testing.T) {
	t.Parallel()
	base := copyBase()
	base.Pace.DailyStarts = 24
	own := settings.From("fabrikam/app", base)
	own.DailyStarts, own.ReviewParallel = 1000, 4
	cases := []struct {
		name  string
		st    settings.Settings
		never func(Setting) bool
		want  map[Setting]Entry
	}{
		{name: "set or used the level above's at the level since: left alone", st: own,
			never: func(Setting) bool { return false }, want: map[Setting]Entry{}},
		{name: "only the one the level never had", st: own,
			never: func(s Setting) bool { return s == ReviewParallel }, want: map[Setting]Entry{ReviewParallel: {Value: 4}}},
		{name: "the server's values: nothing", st: settings.From("fabrikam/app", base),
			never: func(Setting) bool { return true }, want: map[Setting]Entry{}},
		{name: "a stricter own value is copied too", st: func() settings.Settings {
			st := settings.From("fabrikam/app", base)
			st.DailyStarts, st.ReviewParallel = 5, 1
			return st
		}(), never: func(Setting) bool { return true }, want: map[Setting]Entry{StartBudget: {Value: 5}, ReviewParallel: {Value: 1}}},
		{name: "reviewers at once out of range is the default, as the dispatcher reads it", st: func() settings.Settings {
			st := settings.From("fabrikam/app", base)
			st.ReviewParallel = settings.MaxReviewParallel + 4
			return st
		}(), never: func(Setting) bool { return true }, want: map[Setting]Entry{}},
		{name: "a start budget past the most counts as the strictest", st: func() settings.Settings {
			st := settings.From("fabrikam/app", base)
			st.DailyStarts = settings.MaxDailyStarts + 1
			return st
		}(), never: func(Setting) bool { return true }, want: map[Setting]Entry{StartBudget: {Value: 1}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := CopyLater(copyRef, tc.st, base, tc.never)
			if !reflect.DeepEqual(got.Settings, tc.want) {
				t.Errorf("CopyLater = %v, want %v", got.Settings, tc.want)
			}
		})
	}
}

// A repository's own rules that don't set merge.queue keep the server's
// (#723), before and after the copy, and the repository's QueueOff keeps
// it off.
func TestCopyInheritsServerQueue(t *testing.T) {
	t.Parallel()
	base := copyBase()
	base.Merge.Queue = "github_merge_queue"
	for _, c := range []struct{ own, want string }{{"", "github_merge_queue"}, {mergerule.QueueOff, mergerule.QueueOff}} {
		st := settings.From("fabrikam/app", base)
		st.Merge = ownRules([]string{mergerule.RiskyMarker})
		st.Merge.Queue = c.own
		if got := st.Apply(base).Merge.Queue; got != c.want {
			t.Fatalf("own %q: in force before the copy %q, want %q", c.own, got, c.want)
		}
		lvl, err := Copy(copyRef, st, base)
		if err != nil {
			t.Fatal(err)
		}
		eff, err := Resolve(Chain{Repo: &lvl}, serverLevel(base))
		if err != nil {
			t.Fatal(err)
		}
		if got := eff.MergeSets[len(eff.MergeSets)-1].Policy.Queue; got != c.want {
			t.Errorf("own %q: in force after the copy %q, want %q", c.own, got, c.want)
		}
	}
}

// skills_only moves between a repository's saved settings and its level
// both ways, and what the server's file turned on is never turned off by
// the repository's own false (#965).
func TestSkillsOnlyCopiedBothWays(t *testing.T) {
	t.Parallel()
	on, off := true, false

	base := config.Config{}
	if !(settings.Settings{SkillsOnly: &on}).Apply(base).SkillsOnly {
		t.Error("the repository's true doesn't turn it on")
	}
	served := config.Config{SkillsOnly: true}
	if !(settings.Settings{SkillsOnly: &off}).Apply(served).SkillsOnly {
		t.Error("the repository's false turned off what the server's file turned on")
	}
	v := values(base, &settings.Settings{SkillsOnly: &on})
	if v[SkillsOnly] != true {
		t.Errorf("values: skills_only %v", v[SkillsOnly])
	}
}

// startedRow is the saved row Mergepace starts a new repository with
// (settings.Store.StartNew with its approval carrying over, #1319) over base.
func startedRow(t *testing.T, base config.Config) settings.Settings {
	t.Helper()
	s := &settings.Store{Base: base}
	if done, err := s.StartNew(copyRef.Name, settings.StartedBy, time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC), settings.WithCarryOver()); err != nil || !done {
		t.Fatalf("start: %v, %v", done, err)
	}
	st, _ := s.Get(copyRef.Name)
	return st
}

// #1359: a new repository's level holds only its own approval carrying
// over, never a copy of the merge rules, so a stricter or a looser change
// to them at a level above reaches it. So does a row Mergepace started
// before the marker existed. Merge rules a person saved are copied as they
// are, and a level's own merge rules stay its own.
func TestCopyStartedRepoFollowsMergeRulesAbove(t *testing.T) {
	t.Parallel()
	base := copyBase()
	srv := serverLevel(base)
	started := startedRow(t, base)
	legacy := started
	legacy.MergeFollows = nil // saved before the marker: by Mergepace, nobody since
	for name, st := range map[string]settings.Settings{"started": started, "started before the marker": legacy} {
		lvl, err := Copy(copyRef, st, base)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, ok := lvl.Settings[Merge]; ok {
			t.Errorf("%s: the merge rules were copied, so changes above never reach it: %+v", name, lvl.Settings[Merge])
		}
		if got := lvl.Settings[ApprovalCarriesOver].Value; got != true {
			t.Errorf("%s: carry-over at the level = %v, want true", name, got)
		}
		for _, preset := range []string{"people_approve", "tests_pass"} { // stricter, then looser
			above, _ := mergerule.Preset(preset)
			eff := resolveOK(t, Chain{Org: level(orgRef, one(Merge, set(above))), Repo: &lvl}, srv)
			if len(eff.MergeSets) != 1 || eff.MergeSets[0].Policy.Preset != preset {
				t.Errorf("%s, %s above: merge sets in force %+v", name, preset, eff.MergeSets)
			}
			if eff.Get(ApprovalCarriesOver).Value != true {
				t.Errorf("%s, %s above: carry-over lost", name, preset)
			}
		}
	}
	// A person saved the merge rules: they are the repository's own, and
	// nothing above that isn't locked changes them.
	person := legacy
	person.UpdatedBy = "octo"
	lvl, err := Copy(copyRef, person, base)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := lvl.Settings[Merge]; !ok {
		t.Fatal("merge rules a person saved weren't copied")
	}
	looser, _ := mergerule.Preset("tests_pass")
	eff := resolveOK(t, Chain{Org: level(orgRef, one(Merge, set(looser))), Repo: &lvl}, srv)
	if len(eff.MergeSets) != 1 || eff.MergeSets[0].Policy.Preset != base.Merge.Preset {
		t.Errorf("a person's merge rules got the looser ones from above: %+v", eff.MergeSets)
	}
	// A level's own “How careful”, read back over a started row, stay the
	// level's own: never replaced by the server's.
	own := Level{Ref: copyRef, Settings: map[Setting]Entry{Merge: set(*ownRules([]string{mergerule.RiskyMarker}))}}
	back := Overlay(legacy, own, base)
	if got := back.Apply(base).Merge.Preset; got == base.Merge.Preset {
		t.Errorf("the level's own merge rules became the server's (%q)", got)
	}
	if lvl, err := Copy(copyRef, back, base); err != nil || lvl.Settings[Merge].Value == nil {
		t.Errorf("the level's own merge rules weren't copied back: %v, %+v", err, lvl.Settings)
	}
}
