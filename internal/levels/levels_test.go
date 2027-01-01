package levels

import (
	"reflect"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/prchecks"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/settings"
)

var (
	serverRef  = Ref{Kind: Server, Name: "this server"}
	orgRef     = Ref{Kind: Org, ID: "host:100", Name: "fabrikam"}
	projectRef = Ref{Kind: Group, ID: "0192f0a0-0000-7000-8000-000000000001", Name: "Mobile app"}
	repoRef    = Ref{Kind: Repo, ID: "host:200", Name: "fabrikam/app"}
)

func level(ref Ref, es map[Setting]Entry) *Level { return &Level{Ref: ref, Settings: es} }

// wsRef names the values the workspace set on a repository in a chain
// without an organization (workspaceRef).
var wsRef = Ref{Kind: Org, Name: "workspace"}

// onRepo is the repository's level with the values the workspace set on it
// (ws, each a value and a lock: the place a project's level sat before
// projects held no settings) next to its own (own).
func onRepo(ws, own map[Setting]Entry) *Level {
	return withWS(Chain{Repo: level(repoRef, own)}, Ref{}, ws).Repo
}

// withWS is c with a new repository level: c's repository's own values
// (repoRef when c has none) and ws as the values the workspace set on it
// (nil: none), copied from project from when it has an ID. c itself is left
// as it is, so a test can change one side of a move.
func withWS(c Chain, from Ref, ws map[Setting]Entry) Chain {
	repo := level(repoRef, map[Setting]Entry{})
	if c.Repo != nil {
		repo.Ref = c.Repo.Ref
		for s, e := range c.Repo.Settings {
			if e.Value == nil && e.Lock == "" {
				continue
			}
			repo.Settings[s] = Entry{Value: e.Value, Lock: e.Lock}
		}
	}
	for s, e := range ws {
		x := repo.Settings[s]
		x.Workspace = &FromWorkspace{SetBy: SetByWorkspace, Value: e.Value, Lock: e.Lock}
		if from.ID != "" {
			x.Workspace.CopiedFrom = &from
		}
		repo.Settings[s] = x
	}
	c.Repo = repo
	return c
}

func set(v any) Entry                          { return Entry{Value: v} }
func setLock(v any, lock Lock) Entry           { return Entry{Value: v, Lock: lock} }
func one(s Setting, e Entry) map[Setting]Entry { return map[Setting]Entry{s: e} }

// server sets every setting, as the server's file does.
func server() Level {
	l := Level{Ref: serverRef, Settings: map[Setting]Entry{
		Label:               set("agent-ready"),
		Agents:              set(AgentRange{Fewest: 1, Most: 8}),
		ReviewParallel:      set(settings.DefaultReviewParallel),
		MaxOpenTasks:        set(settings.DefaultMaxOpenTasks),
		MaxWaiting:          set(settings.DefaultMaxWaiting),
		MaxOpenPerFolder:    set(settings.DefaultMaxOpenPerFolder),
		PlannerSkipLimit:    set(config.DefaultPlannerSkipLimit),
		AimHours:            set(2.0),
		ClaimMinutes:        set(120),
		Instructions:        set(""),
		Merge:               set(mergerule.Default()),
		RiskyFiles:          set([]string{"**/migrations/**"}),
		RiskyFoundOff:       set([]string(nil)),
		Reviewers:           set([]string(nil)),
		AgentDetection:      set(Detection{BranchPrefixes: []string{"claude/"}}),
		Mode:                set(settings.ModeFull),
		MaxPerHour:          set(mergerule.DefaultMaxPerHour),
		StopAfterBreak:      set(mergerule.StopUntilGreen),
		FreshBase:           set(true),
		ApprovalCarriesOver: set(false),
		AutoRevert:          set(false),
		Train:               set(config.TrainAuto),
		TrainSize:           set(config.DefaultTrainSize),
		TrainsAtOnce:        set(config.TrainsAtOnceAuto),
		TrustedStatuses:     set([]config.TrustedStatus{}),
		PRChecklist:         set(prchecks.Settings{}),
		Planner:             set(config.PlannerOff),
		Improver:            set(config.ImproverOff),
		QA:                  set(config.QAOff),
		QAURL:               set(""),
		Security:            set(config.SecurityOff),
		Triage:              set(config.TriageOff),
		Ideas:               set(config.IdeasAsk),
		StartBudget:         set(24),
		StartsPaused:        set(false),
		RepoFiles:           set(map[string]string{"agents": "recommended", "readme": "recommended"}),
		OneAtATime:          set([]string(nil)),
		FoldersFirst:        set(true),
		SkillsOnly:          set(false),
		RerunFailedOnMain:   set(false),
		SuggestionsApply:    set(config.SuggestionsAuto),
		SuggestionsRanges:   set(config.TrialRanges{}),
		BranchName:          set(config.DefaultBranchName),
		BranchTypes:         set(map[string]string(nil)),
		AgentRules:          set(agentrules.Starter()),
		References:          set([]agentrules.Reference(nil)),
		RecoveryMode:        set(string(recovery.ModeTell)),
		RecoveryHelper:      set(string(recovery.HelperRules)),
		RecoveryAfter:       set(config.DefaultRecoveryAfter),
		RecoveryActions:     set(recovery.DefaultActionsADay),
		RecoveryChecks:      set(config.DefaultRecoveryChecksAMonth),
		AppErrorsAct:        set(config.AppErrorsOff),
		AppErrorsHelperSees: set(config.AppErrorsNames),
		AppErrorsTasksIn:    set(config.AppErrorsList),
		PlannerTasks:        set(config.PlannerTasksPlanner),
		AboutCode:           set(config.AboutCodeOn),
		SaveWork:            set(config.SaveWorkOff),
		LeftoverBranches:    set(config.LeftoverOff),
		MustReadNotReceived: set(config.MustReadNotReceivedDefault),
		Kinds:               set([]reviewkinds.Kind(nil)),
	}}
	for s, v := range usageSample {
		l.Settings[s] = set(v)
	}
	return l
}

func refPtr(r Ref) *Ref { return &r }

func resolveOK(t *testing.T, c Chain, srv Level) Effective {
	t.Helper()
	eff, err := Resolve(c, srv)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	return eff
}

func TestNearestWinsRemovedFromTheBottom(t *testing.T) {
	c := Chain{
		Org:  level(orgRef, one(Label, set("org-label"))),
		Repo: onRepo(one(Label, set("workspace-label")), one(Label, set("repo-label"))),
	}
	steps := []struct {
		remove func()
		want   string
		from   Ref
	}{
		{func() {}, "repo-label", repoRef},
		{func() { c.Repo.Settings[Label] = Entry{Workspace: c.Repo.Settings[Label].Workspace} }, "workspace-label", orgRef},
		{func() { delete(c.Repo.Settings, Label) }, "org-label", orgRef},
		{func() { delete(c.Org.Settings, Label) }, "agent-ready", serverRef},
	}
	for _, s := range steps {
		s.remove()
		got := resolveOK(t, c, server()).Get(Label)
		if !got.Set || got.Value != s.want || got.From != s.from || got.LockedBy != nil || got.Floors != nil || got.Kept != nil {
			t.Errorf("want %q from %v, got %+v", s.want, s.from, got)
		}
	}
}

func TestMissingLevelsSetNothing(t *testing.T) {
	srv := server()
	for name, c := range map[string]Chain{
		"no levels":           {},
		"no workspace values": {Org: level(orgRef, nil), Repo: level(repoRef, nil)},
		"deleted org":         {Repo: level(repoRef, map[Setting]Entry{})},
		"repository only":     {Repo: level(repoRef, nil)},
		"empty settings map":  {Org: &Level{Ref: orgRef}},
	} {
		eff := resolveOK(t, c, srv)
		for _, d := range Defs() {
			got := eff.Get(d.Setting)
			if d.Setting == UsageBudgets {
				// Budgets add up: the server's is listed, with its level.
				if b := eff.Budgets(); len(b) != 1 || b[0].Level != serverRef {
					t.Errorf("%s: budgets %v, want the server's", name, b)
				}
				continue
			}
			if d.Setting == AgentRules || d.Setting == References {
				// They add up too: the server's blocks, from the server.
				if r := eff.Rules(); !got.Set || got.From != serverRef || len(r) != len(agentrules.Starter()) || r[0].From.Level != agentrules.LevelServer {
					t.Errorf("%s: %s = %+v, want the server's", name, d.Setting, got)
				}
				continue
			}
			if !got.Set || got.From != serverRef || !reflect.DeepEqual(got.Value, srv.Settings[d.Setting].Value) {
				t.Errorf("%s: %s = %+v, want the server's value", name, d.Setting, got)
			}
		}
	}
	// A value the workspace set applies with no organization above it.
	c := Chain{Repo: onRepo(one(ClaimMinutes, set(30)), nil)}
	if got := resolveOK(t, c, server()).Get(ClaimMinutes); got.Value != 30 || got.From != wsRef {
		t.Errorf("workspace value with no organization: %+v", got)
	}
}

func TestSetNowhere(t *testing.T) {
	got := resolveOK(t, Chain{}, Level{Ref: serverRef}).Get(Label)
	if got.Set || got.Value != nil || got.From != (Ref{}) {
		t.Errorf("want not set, got %+v", got)
	}
}

func TestLockAtOrgHoldsForWorkspaceValueAndRepo(t *testing.T) {
	c := Chain{
		Org:  level(orgRef, one(Instructions, setLock("org text", Locked))),
		Repo: onRepo(one(Instructions, set("workspace text")), one(Instructions, set("repo text"))),
	}
	got := resolveOK(t, c, server()).Get(Instructions)
	want := Resolved{Setting: Instructions, Set: true, Value: "org text", From: orgRef, LockedBy: refPtr(orgRef),
		Kept: []Held{{Level: orgRef, Value: "workspace text"}, {Level: repoRef, Value: "repo text"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestWorkspaceValueCantUnlockTheHighestLockWins(t *testing.T) {
	for _, lock := range []Lock{Open, "", Locked} {
		c := Chain{
			Org:  level(orgRef, one(ClaimMinutes, setLock(60, Locked))),
			Repo: onRepo(one(ClaimMinutes, setLock(30, lock)), one(ClaimMinutes, set(15))),
		}
		got := resolveOK(t, c, server()).Get(ClaimMinutes)
		if got.Value != 60 || got.From != orgRef || got.LockedBy == nil || *got.LockedBy != orgRef || len(got.Kept) != 2 {
			t.Errorf("workspace lock %q: got %+v, want 60 locked by the organization", lock, got)
		}
	}
	// A lock at the server wins over one at the organization.
	srv := server()
	srv.Settings[Label] = setLock("agent-ready", Locked)
	c := Chain{Org: level(orgRef, one(Label, setLock("org", Locked))), Repo: level(repoRef, one(Label, set("repo")))}
	got := resolveOK(t, c, srv).Get(Label)
	if got.Value != "agent-ready" || *got.LockedBy != serverRef ||
		!reflect.DeepEqual(got.Kept, []Held{{Level: orgRef, Value: "org"}, {Level: repoRef, Value: "repo"}}) {
		t.Errorf("server lock: got %+v", got)
	}
}

func TestKeptValueAppliesAgainAfterUnlock(t *testing.T) {
	c := Chain{
		Org:  level(orgRef, one(AimHours, setLock(4.0, Locked))),
		Repo: level(repoRef, one(AimHours, set(1.0))),
	}
	locked := resolveOK(t, c, server()).Get(AimHours)
	if locked.Value != 4.0 || !reflect.DeepEqual(locked.Kept, []Held{{Level: repoRef, Value: 1.0}}) {
		t.Fatalf("locked: %+v", locked)
	}
	if c.Repo.Settings[AimHours].Value != 1.0 {
		t.Fatal("the repository's own value must be kept in the chain")
	}
	c.Org.Settings[AimHours] = setLock(4.0, Open)
	unlocked := resolveOK(t, c, server()).Get(AimHours)
	if unlocked.Value != 1.0 || unlocked.From != repoRef || unlocked.LockedBy != nil || unlocked.Kept != nil {
		t.Errorf("unlocked: %+v", unlocked)
	}
}

func TestLockWithoutItsOwnValueLocksTheValueFromAbove(t *testing.T) {
	c := Chain{
		Org:  level(orgRef, one(Label, set("org"))),
		Repo: onRepo(one(Label, Entry{Lock: Locked}), one(Label, set("repo"))),
	}
	got := resolveOK(t, c, server()).Get(Label)
	if got.Value != "org" || got.From != orgRef || *got.LockedBy != orgRef || !reflect.DeepEqual(got.Kept, []Held{{Level: repoRef, Value: "repo"}}) {
		t.Errorf("got %+v", got)
	}
	// Locked with nothing set at or above: not set, and lower values still don't apply.
	got = resolveOK(t, Chain{Org: level(orgRef, one(Label, Entry{Lock: Locked})), Repo: level(repoRef, one(Label, set("repo")))},
		Level{Ref: serverRef}).Get(Label)
	if got.Set || *got.LockedBy != orgRef || len(got.Kept) != 1 {
		t.Errorf("locked with no value: %+v", got)
	}
}

// A level that locks with an agents value out of order keeps a value no
// looser than its own: it isn't dropped for the looser one from above.
func TestLockWithAgentsOutOfOrderIsFixedNotDropped(t *testing.T) {
	// "stricter" {3, 2} over a repository's {1, 6}: the cap of 2 holds.
	c := Chain{
		Org:  level(orgRef, one(Agents, setLock(AgentRange{3, 2}, Stricter))),
		Repo: level(repoRef, one(Agents, set(AgentRange{1, 6}))),
	}
	got := resolveOK(t, c, server()).Get(Agents)
	if got.Value != (AgentRange{1, 2}) || got.From != repoRef || !reflect.DeepEqual(got.Floors, []Held{{Level: orgRef, Value: AgentRange{2, 2}}}) {
		t.Errorf("stricter {3, 2}: got %+v", got)
	}
	// "locked" {3, 2} over a repository's {1, 2}: the organization locks {2, 2}.
	c.Org.Settings[Agents] = setLock(AgentRange{3, 2}, Locked)
	c.Repo.Settings[Agents] = set(AgentRange{1, 2})
	got = resolveOK(t, c, server()).Get(Agents)
	if got.Value != (AgentRange{2, 2}) || got.From != orgRef || got.LockedBy == nil || *got.LockedBy != orgRef ||
		!reflect.DeepEqual(got.Kept, []Held{{Level: repoRef, Value: AgentRange{1, 2}}}) {
		t.Errorf("locked {3, 2}: got %+v", got)
	}
	// Negative numbers become 0, never more.
	c.Org.Settings[Agents] = setLock(AgentRange{-1, -3}, Locked)
	if got := resolveOK(t, c, server()).Get(Agents); got.Value != (AgentRange{0, 0}) {
		t.Errorf("negative: got %+v", got)
	}
}

// A locked or "stricter" level whose value can't be used at all makes
// Resolve refuse, instead of locking with a looser value from above.
func TestLockWithUnusableValueRefuses(t *testing.T) {
	cases := []struct {
		name string
		org  Entry
		want string
	}{
		{"stricter agents from JSON", setLock(map[string]any{"fewest": 1.0, "most": 2.0}, Stricter), "agents at org fabrikam is set to only stricter"},
		{"locked agents from JSON", setLock(map[string]any{"most": 2.0}, Locked), "agents at org fabrikam is locked"},
		{"stricter risky files from JSON", setLock([]any{"**/auth/**"}, Stricter), "risky_files at org fabrikam is set to only stricter"},
		{"locked label of the wrong type", setLock(7, Locked), "label at org fabrikam is locked"},
		{"locked claim out of range", setLock(0, Locked), "claim_minutes at org fabrikam is locked"},
		{"unknown lock counts as locked", setLock(2, "frozen"), "claim_minutes at org fabrikam is locked"},
	}
	for _, tc := range cases {
		s := Agents
		switch {
		case strings.Contains(tc.want, "risky_files"):
			s = RiskyFiles
		case strings.Contains(tc.want, "label"):
			s = Label
		case strings.Contains(tc.want, "claim_minutes"):
			s = ClaimMinutes
		}
		c := Chain{Org: level(orgRef, one(s, tc.org)), Repo: level(repoRef, nil)}
		eff, err := Resolve(c, server())
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "Set it again at org fabrikam.") {
			t.Errorf("%s: err %v, want %q", tc.name, err, tc.want)
		}
		if eff.Settings != nil {
			t.Errorf("%s: an Effective came back with the error: %+v", tc.name, eff)
		}
	}
	// At an open level the same value counts as not set.
	c := Chain{Org: level(orgRef, one(Agents, set(map[string]any{"most": 2.0})))}
	if got := resolveOK(t, c, server()).Get(Agents); got.Value != (AgentRange{1, 8}) || got.From != serverRef {
		t.Errorf("open level: got %+v", got)
	}
}

func TestFloorChangesTheValueOfALockWithoutItsOwnValue(t *testing.T) {
	srv := server()
	srv.Settings[Agents] = setLock(AgentRange{1, 4}, Stricter)
	c := Chain{
		Org:  level(orgRef, one(Agents, setLock(AgentRange{2, 6}, Stricter))),
		Repo: onRepo(one(Agents, Entry{Lock: Locked}), one(Agents, set(AgentRange{1, 1}))),
	}
	got := resolveOK(t, c, srv).Get(Agents)
	// The organization is From, so its own "stricter" lock isn't a floor.
	want := Resolved{Setting: Agents, Set: true, Value: AgentRange{2, 4}, From: orgRef, FromLock: Stricter, LockedBy: refPtr(orgRef),
		Floors: []Held{{Level: serverRef, Value: AgentRange{1, 4}}},
		Kept:   []Held{{Level: repoRef, Value: AgentRange{1, 1}}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestRepositoryLockIsIgnored(t *testing.T) {
	c := Chain{Repo: level(repoRef, one(Label, setLock("repo", Locked)))}
	got := resolveOK(t, c, server()).Get(Label)
	if got.Value != "repo" || got.From != repoRef || got.LockedBy != nil {
		t.Errorf("got %+v", got)
	}
	err := c.Validate(server())
	if err == nil || !strings.Contains(err.Error(), "label at repo fabrikam/app can't be locked") {
		t.Errorf("Validate: %v", err)
	}
	// Open, or no lock, is fine at a repository.
	c.Repo.Settings[Label] = setLock("repo", Open)
	if err := c.Validate(server()); err != nil {
		t.Errorf("open: %v", err)
	}
}

// A locked or "stricter" level without its own value, under a value that
// can't be used, refuses instead of taking an older, looser one from higher
// up, for agents and for a list setting.
func TestLockWithoutValueOverUnusableValueRefuses(t *testing.T) {
	cases := []struct {
		name string
		s    Setting
		bad  any
		lock Lock
	}{
		{"stricter agents", Agents, map[string]any{"fewest": 1.0, "most": 2.0}, Stricter},
		{"locked agents", Agents, map[string]any{"fewest": 1.0, "most": 2.0}, Locked},
		{"stricter risky files", RiskyFiles, []any{"**/auth/**"}, Stricter},
		{"locked risky files", RiskyFiles, []any{"**/auth/**"}, Locked},
	}
	for _, tc := range cases {
		c := Chain{
			Org:  level(orgRef, one(tc.s, set(tc.bad))),
			Repo: onRepo(one(tc.s, Entry{Lock: tc.lock}), nil),
		}
		eff, err := Resolve(c, server())
		words := "locked"
		if tc.lock == Stricter {
			words = "set to only stricter"
		}
		if err == nil || !strings.Contains(err.Error(), string(tc.s)+" at org fabrikam is "+words+" without a value of its own") ||
			!strings.Contains(err.Error(), "Set it again at org fabrikam.") {
			t.Errorf("%s: err %v", tc.name, err)
		}
		if eff.Settings != nil {
			t.Errorf("%s: an Effective came back with the error: %+v", tc.name, eff)
		}
	}

	// Nothing set on the server either: the lock still refuses.
	srv := server()
	delete(srv.Settings, Agents)
	c := Chain{
		Org:  level(orgRef, one(Agents, set(map[string]any{"most": 2.0}))),
		Repo: onRepo(one(Agents, Entry{Lock: Locked}), nil),
	}
	if _, err := Resolve(c, srv); err == nil || !strings.Contains(err.Error(), "Set it again at org fabrikam.") {
		t.Errorf("empty server: err %v", err)
	}

	// A usable value between the dropped one and the lock is what the lock
	// gets: no error.
	c = Chain{
		Org:  level(orgRef, one(Agents, set(map[string]any{"most": 2.0}))),
		Repo: onRepo(one(Agents, set(AgentRange{1, 3})), one(Agents, set(AgentRange{1, 6}))),
	}
	if got := resolveOK(t, c, server()).Get(Agents); got.Value != (AgentRange{1, 6}) || got.From != repoRef {
		t.Errorf("usable value in between: got %+v", got)
	}
	c.Repo.Settings[Agents].Workspace.Lock = Stricter
	if got := resolveOK(t, c, server()).Get(Agents); got.Value != (AgentRange{1, 3}) {
		t.Errorf("stricter with its own value: got %+v", got)
	}

	// Locked with nothing set anywhere and nothing dropped: no value, no error.
	c = Chain{Org: level(orgRef, one(Agents, Entry{Lock: Locked}))}
	if got := resolveOK(t, c, srv).Get(Agents); got.Set || got.LockedBy == nil || *got.LockedBy != orgRef {
		t.Errorf("locked over nothing: got %+v", got)
	}
}

// Below a level that locks the setting, locks and values are only kept: one
// that can't be used there doesn't refuse, and the higher lock holds.
func TestUnusableValueBelowAHigherLockIsOnlyKept(t *testing.T) {
	srv := server()
	srv.Settings[Agents] = setLock(AgentRange{1, 4}, Locked)
	c := Chain{
		Org:  level(orgRef, one(Agents, set(map[string]any{"most": 9.0}))),
		Repo: onRepo(one(Agents, Entry{Lock: Stricter}), one(Agents, set(AgentRange{1, 6}))),
	}
	got := resolveOK(t, c, srv).Get(Agents)
	if got.Value != (AgentRange{1, 4}) || got.From != serverRef || got.LockedBy == nil || *got.LockedBy != serverRef {
		t.Errorf("lock without value below: got %+v", got)
	}
	*c.Repo.Settings[Agents].Workspace = FromWorkspace{SetBy: SetByWorkspace, Value: map[string]any{"most": 9.0}, Lock: Locked}
	got = resolveOK(t, c, srv).Get(Agents)
	if got.Value != (AgentRange{1, 4}) || got.LockedBy == nil || *got.LockedBy != serverRef ||
		!reflect.DeepEqual(got.Kept, []Held{
			{Level: orgRef, Value: map[string]any{"most": 9.0}, Unusable: true},
			{Level: orgRef, Value: map[string]any{"most": 9.0}, Unusable: true},
			{Level: repoRef, Value: AgentRange{1, 6}}}) {
		t.Errorf("unusable lock below: got %+v", got)
	}
}

func TestKeptShowsValuesAsSaved(t *testing.T) {
	c := Chain{
		Org:  level(orgRef, one(Agents, setLock(AgentRange{1, 4}, Locked))),
		Repo: level(repoRef, one(Agents, set(AgentRange{3, 2}))),
	}
	got := resolveOK(t, c, server()).Get(Agents)
	if want := []Held{{Level: repoRef, Value: AgentRange{3, 2}}}; !reflect.DeepEqual(got.Kept, want) {
		t.Errorf("got %+v, want %+v", got.Kept, want)
	}
}

func TestDroppedValueAndValuelessStricterLockRefuses(t *testing.T) {
	srv := server() // open, with a value that can't be used
	srv.Settings[Agents] = set(map[string]any{"most": 2.0})
	c := Chain{
		Org:  level(orgRef, nil), // present but unset
		Repo: onRepo(one(Agents, Entry{Lock: Stricter}), nil),
	}
	if _, err := Resolve(c, srv); err == nil || !strings.Contains(err.Error(), "agents at org fabrikam is set to only stricter without a value of its own") {
		t.Errorf("err %v", err)
	}
}

func TestStricterFloorAboveALockWithABadValueBelow(t *testing.T) {
	srv := server()
	srv.Settings[Agents] = setLock(AgentRange{1, 4}, Stricter)
	c := Chain{
		Org:  level(orgRef, one(Agents, setLock(AgentRange{1, 9}, Locked))),
		Repo: onRepo(one(Agents, set(map[string]any{"most": 2.0})), nil),
	}
	got := resolveOK(t, c, srv).Get(Agents)
	if got.Value != (AgentRange{1, 4}) || got.LockedBy == nil || *got.LockedBy != orgRef {
		t.Errorf("got %+v", got)
	}
}

// routing.folders_first (#6680) locks and levels like merge.fresh_base: on
// is stricter, a "stricter" or locked floor keeps it on, and a value that
// isn't a yes or no is refused, never taken as off.
func TestFoldersFirstLevels(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		c    Chain
		want bool
	}{
		{"server's", Chain{}, true},
		{"repository turns it off", Chain{Repo: level(repoRef, one(FoldersFirst, set(false)))}, false},
		{"stricter floor keeps it on", Chain{Org: level(orgRef, one(FoldersFirst, setLock(true, Stricter))),
			Repo: level(repoRef, one(FoldersFirst, set(false)))}, true},
		{"locked level keeps it on", Chain{Org: level(orgRef, one(FoldersFirst, setLock(true, Locked))),
			Repo: level(repoRef, one(FoldersFirst, set(false)))}, true},
		{"stricter floor that is off lets it be on", Chain{Org: level(orgRef, one(FoldersFirst, setLock(false, Stricter))),
			Repo: level(repoRef, one(FoldersFirst, set(true)))}, true},
	} {
		if got := resolveOK(t, tc.c, server()).Get(FoldersFirst).Value; got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	if _, err := Resolve(Chain{Repo: level(repoRef, one(FoldersFirst, set("off")))}, server()); err == nil {
		t.Error("unreadable value: resolved, want refused")
	}
}

func TestRerunFailedOnMainLevels(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		c    Chain
		want any
	}{
		{"off unless a level turns it on", Chain{}, false},
		{"organization turns it on", Chain{Org: level(orgRef, one(RerunFailedOnMain, set(true)))}, true},
		{"repository turns it on", Chain{Repo: level(repoRef, one(RerunFailedOnMain, set(true)))}, true},
		{"repository turns it off again", Chain{Org: level(orgRef, one(RerunFailedOnMain, set(true))),
			Repo: level(repoRef, one(RerunFailedOnMain, set(false)))}, false},
		{"stricter floor that is off keeps it off", Chain{Org: level(orgRef, one(RerunFailedOnMain, setLock(false, Stricter))),
			Repo: level(repoRef, one(RerunFailedOnMain, set(true)))}, false},
		{"locked on stays on", Chain{Org: level(orgRef, one(RerunFailedOnMain, setLock(true, Locked))),
			Repo: level(repoRef, one(RerunFailedOnMain, set(false)))}, true},
	} {
		if got := resolveOK(t, tc.c, server()).Get(RerunFailedOnMain).Value; got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
	// A value that isn't true or false is refused, never read as on or off.
	if _, err := Resolve(Chain{Repo: level(repoRef, one(RerunFailedOnMain, set("on")))}, server()); err == nil {
		t.Error("a text value was accepted")
	}
}

// A value out of a setting's range is refused with its name on the pages and
// what it takes, never its code name or the level it was saved at.
func TestRangeRefusalsArePlain(t *testing.T) {
	t.Parallel()
	n := 0
	for _, d := range Defs() {
		var bad any
		switch d.zero.(type) {
		case int:
			bad = 1 << 30
		case float64:
			bad = 1e9
		case AgentRange:
			bad = AgentRange{Fewest: 3, Most: 2}
		default:
			continue
		}
		for _, ref := range []Ref{repoRef, orgRef, serverRef} {
			err := (Level{Ref: ref, Settings: one(d.Setting, set(bad))}).Validate()
			if err == nil {
				continue // a setting without a highest value
			}
			n++
			said := err.Error()
			if strings.Contains(said, "_") || strings.Contains(said, " at repo") || strings.Contains(said, ref.Name) && ref.Name != "" || strings.Contains(said, "The value of") {
				t.Errorf("%s: %q names it as the code does", d.Setting, said)
			}
			if !strings.Contains(said, d.Name) && said != d.must {
				t.Errorf("%s: %q doesn't name %q", d.Setting, said, d.Name)
			}
		}
	}
	if n < 20 {
		t.Errorf("%d refusals, want every setting with a range at three levels", n)
	}
	if d, _ := Lookup(ClaimMinutes); d.Must() != "A claim lasts 10 to 1440 minutes." {
		t.Errorf("claims: %q", d.Must())
	}
}
