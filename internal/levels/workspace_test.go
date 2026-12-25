package levels

import (
	"reflect"

	"github.com/mergepace/mergepace/internal/agentrules"
	"strings"
	"testing"
)

// fromWS is a repository entry with the workspace's value and lock next to
// the repository's own (own nil: the repository sets none).
func fromWS(own, v any, lock Lock) Entry {
	return Entry{Value: own, Workspace: &FromWorkspace{SetBy: SetByWorkspace, Value: v, Lock: lock}}
}

// A chain without values the workspace set walks exactly the four levels it
// always did, so every value saved today resolves as before.
func TestWalkWithoutWorkspaceValues(t *testing.T) {
	t.Parallel()
	srv := server()
	org := level(orgRef, one(Label, set("org")))
	project := level(projectRef, one(Agents, setLock(AgentRange{Fewest: 1, Most: 3}, Stricter)))
	repo := level(repoRef, one(Label, set("mine")))
	for _, c := range []Chain{
		{Org: org, Project: project, Repo: repo},
		{Org: org, Repo: repo},
		{Repo: repo},
		{Org: org},
		{},
	} {
		got := walk(c, &srv)
		want := []*Level{&srv, c.Org, c.Project, c.Repo}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("walk(%+v) = %d levels, want the four it always walked", c, len(got))
		}
	}
}

// Resolving covers the repository's own value, the workspace's value and
// the Mergepace default (the server), nearest first.
func TestResolveWorkspaceValue(t *testing.T) {
	t.Parallel()
	srv := server()
	org := level(orgRef, nil)
	for _, tc := range []struct {
		name string
		repo map[Setting]Entry
		want any
		from Ref
	}{
		{"repository's own", one(Label, fromWS("mine", "workspace's", Open)), "mine", repoRef},
		{"workspace's", one(Label, fromWS(nil, "workspace's", Open)), "workspace's", orgRef},
		{"Mergepace default", nil, "agent-ready", serverRef},
	} {
		eff := resolveOK(t, Chain{Org: org, Repo: level(repoRef, tc.repo)}, srv)
		got := eff.Get(Label)
		if got.Value != tc.want || got.From != tc.from || got.LockedBy != nil {
			t.Errorf("%s: label = %v from %v (locked by %v), want %v from %v", tc.name, got.Value, got.From, got.LockedBy, tc.want, tc.from)
		}
	}
}

// "Set by the workspace" holds the workspace's value against the
// repository's own, which is kept; "may be made stricter" floors it.
func TestResolveSetByWorkspace(t *testing.T) {
	t.Parallel()
	srv := server()
	org := level(orgRef, nil)
	repo := level(repoRef, map[Setting]Entry{
		Label:  fromWS("mine", "workspace's", Locked),
		Agents: fromWS(AgentRange{Fewest: 1, Most: 6}, AgentRange{Fewest: 1, Most: 3}, Stricter),
	})
	eff := resolveOK(t, Chain{Org: org, Repo: repo}, srv)
	label := eff.Get(Label)
	if label.Value != "workspace's" || label.LockedBy == nil || *label.LockedBy != orgRef {
		t.Fatalf("label = %v locked by %v, want the workspace's, locked by %v", label.Value, label.LockedBy, orgRef)
	}
	if len(label.Kept) != 1 || label.Kept[0].Value != "mine" || label.Kept[0].Level != repoRef {
		t.Fatalf("label kept = %+v, want the repository's own kept", label.Kept)
	}
	agents := eff.Get(Agents)
	if agents.Value != (AgentRange{Fewest: 1, Most: 3}) || agents.From != repoRef {
		t.Fatalf("agents = %v from %v, want {1 3} from the repository (the workspace's floor)", agents.Value, agents.From)
	}
	if len(agents.Floors) != 1 || agents.Floors[0].Level != orgRef {
		t.Fatalf("agents floors = %+v, want the workspace's", agents.Floors)
	}
}

// A setter or lock Mergepace doesn't know counts as the strictest: locked.
func TestResolveUnknownSetterOrLock(t *testing.T) {
	t.Parallel()
	srv := server()
	for name, w := range map[string]FromWorkspace{
		"setter":       {SetBy: "someone-else", Value: "workspace's", Lock: Open},
		"empty setter": {Value: "workspace's"},
		"lock":         {SetBy: SetByWorkspace, Value: "workspace's", Lock: "half"},
		"stricter":     {SetBy: SetByWorkspace, Value: "workspace's", Lock: Stricter}, // label has no stricter way
	} {
		repo := level(repoRef, one(Label, Entry{Value: "mine", Workspace: &w}))
		got := resolveOK(t, Chain{Org: level(orgRef, nil), Repo: repo}, srv).Get(Label)
		if got.Value != "workspace's" || got.LockedBy == nil {
			t.Errorf("unknown %s: label = %v locked by %v, want the workspace's, locked", name, got.Value, got.LockedBy)
		}
		if err := RepoSaveHeld(*repo, Label, "other"); err == nil {
			t.Errorf("unknown %s: a repository save was allowed, want it refused", name)
		}
	}
}

// A workspace value that can't be used under its lock refuses to resolve,
// never falling back to a looser one.
func TestResolveUnusableWorkspaceValue(t *testing.T) {
	t.Parallel()
	repo := level(repoRef, one(ClaimMinutes, fromWS(30, "not a number", Locked)))
	if _, err := Resolve(Chain{Org: level(orgRef, nil), Repo: repo}, server()); err == nil {
		t.Fatal("Resolve took a locked workspace value it can't use, want an error")
	}
}

// The workspace's values are resolved where a project's sit today: the same
// values as a project give the same values in force, locks, floors and
// kept values, named after the workspace instead of the project.
func TestWorkspaceValuesSitWhereProjectsDid(t *testing.T) {
	t.Parallel()
	srv := server()
	org := level(orgRef, one(MaxPerHour, set(6)))
	projectValues := map[Setting]Entry{
		Label:      setLock("project's", Locked),
		Agents:     setLock(AgentRange{Fewest: 1, Most: 3}, Stricter),
		MaxPerHour: setLock(4, Stricter),
		AimHours:   set(5.0),
		RiskyFiles: setLock([]string{"secrets/**"}, Stricter),
	}
	own := map[Setting]any{Label: "mine", Agents: AgentRange{Fewest: 1, Most: 6}, MaxPerHour: 10, ClaimMinutes: 30}
	withProject := level(repoRef, map[Setting]Entry{})
	withCopies := level(repoRef, map[Setting]Entry{})
	for s, v := range own {
		withProject.Settings[s] = set(v)
		withCopies.Settings[s] = set(v)
	}
	for s, e := range projectValues {
		c := withCopies.Settings[s]
		c.Workspace = &FromWorkspace{SetBy: SetByWorkspace, Value: e.Value, Lock: e.Lock}
		withCopies.Settings[s] = c
	}
	before := resolveOK(t, Chain{Org: org, Project: level(projectRef, projectValues), Repo: withProject}, srv)
	after := resolveOK(t, Chain{Org: org, Repo: withCopies}, srv)
	rename := func(r Ref) Ref {
		if r == projectRef {
			return orgRef
		}
		return r
	}
	for _, d := range Defs() {
		b, a := before.Get(d.Setting), after.Get(d.Setting)
		if b.Set != a.Set || !reflect.DeepEqual(b.Value, a.Value) || rename(b.From) != a.From || b.FromLock != a.FromLock {
			t.Errorf("%s: %v from %v, want %v from %v as with the project", d.Setting, a.Value, a.From, b.Value, rename(b.From))
		}
		if (b.LockedBy == nil) != (a.LockedBy == nil) || b.LockedBy != nil && rename(*b.LockedBy) != *a.LockedBy {
			t.Errorf("%s: locked by %v, want %v", d.Setting, a.LockedBy, b.LockedBy)
		}
		if len(b.Floors) != len(a.Floors) || len(b.Kept) != len(a.Kept) {
			t.Errorf("%s: %d floors and %d kept, want %d and %d", d.Setting, len(a.Floors), len(a.Kept), len(b.Floors), len(b.Kept))
			continue
		}
		for i := range b.Floors {
			if rename(b.Floors[i].Level) != a.Floors[i].Level || !reflect.DeepEqual(b.Floors[i].Value, a.Floors[i].Value) {
				t.Errorf("%s: floor %d = %+v, want %+v", d.Setting, i, a.Floors[i], b.Floors[i])
			}
		}
	}
	if len(before.MergeSets) != len(after.MergeSets) {
		t.Errorf("%d merge sets, want %d", len(after.MergeSets), len(before.MergeSets))
	}
}

// "Set by the workspace" refuses any repository save, "may be made
// stricter" a looser one, each saying why; a stricter value, removing the
// repository's own and pausing are allowed.
func TestRepoSaveHeld(t *testing.T) {
	t.Parallel()
	repo := Level{Ref: repoRef, Settings: map[Setting]Entry{
		Label:        fromWS("mine", "workspace's", Locked),
		Agents:       fromWS(nil, AgentRange{Fewest: 1, Most: 3}, Stricter),
		AimHours:     fromWS(nil, 5.0, Open),
		StartsPaused: fromWS(nil, false, Locked),
		MaxOpenTasks: fromWS(nil, nil, Stricter),
	}}
	for _, tc := range []struct {
		name string
		s    Setting
		v    any
		want string // "" for allowed
	}{
		{"locked", Label, "other", "Task label is set by the workspace, so this repository can't change it. Only workspace admins can change it."},
		{"locked, removed", Label, nil, "can't change it"},
		{"looser", Agents, AgentRange{Fewest: 1, Most: 5}, "Agents at the same time is set by the workspace, and this repository may only make it stricter: the most can only go down."},
		{"stricter", Agents, AgentRange{Fewest: 1, Most: 2}, ""},
		{"same", Agents, AgentRange{Fewest: 1, Most: 3}, ""},
		{"stricter, removed", Agents, nil, ""},
		{"open", AimHours, 1.0, ""},
		{"pausing", StartsPaused, true, ""},
		{"un-pausing", StartsPaused, false, "can't change it"},
		{"stricter without a value", MaxOpenTasks, 3, "can't be read"},
		{"not set by the workspace", MaxPerHour, 99, ""},
	} {
		err := RepoSaveHeld(repo, tc.s, tc.v)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: refused (%v), want allowed", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %v, want a refusal saying %q", tc.name, err, tc.want)
		}
	}
}

// Saving checks the values the workspace set as any level's: only at a
// repository, by a setter Mergepace knows, a lock with its value, and the
// value and lock valid for the setting.
func TestValidateWorkspaceValues(t *testing.T) {
	t.Parallel()
	ok := Level{Ref: repoRef, Settings: map[Setting]Entry{
		Label:  fromWS(nil, "workspace's", Locked),
		Agents: fromWS(AgentRange{Fewest: 1, Most: 2}, AgentRange{Fewest: 1, Most: 3}, Stricter),
	}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("Validate = %v, want nil", err)
	}
	for _, tc := range []struct {
		name string
		l    Level
		want string
	}{
		{"at an organization", Level{Ref: orgRef, Settings: one(Label, fromWS(nil, "x", Locked))}, "only a repository carries those"},
		{"unknown setter", Level{Ref: repoRef, Settings: one(Label, Entry{Workspace: &FromWorkspace{SetBy: "someone", Value: "x"}})}, "which Mergepace doesn't know"},
		{"lock without value", Level{Ref: repoRef, Settings: one(Label, fromWS(nil, nil, Locked))}, "without a value"},
		{"stricter without a stricter way", Level{Ref: repoRef, Settings: one(Label, fromWS(nil, "x", Stricter))}, "no stricter direction"},
		{"unknown lock", Level{Ref: repoRef, Settings: one(Label, fromWS(nil, "x", "half"))}, "must be open, locked or stricter"},
		{"wrong type", Level{Ref: repoRef, Settings: one(ClaimMinutes, fromWS(nil, "x", Locked))}, "must be"},
	} {
		if err := tc.l.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Validate = %v, want it to say %q", tc.name, err, tc.want)
		}
	}
}

// A lock the workspace set on rules for agents stops the repository adding
// one, as a lock above does (BelowLock).
func TestBelowLockSetByWorkspace(t *testing.T) {
	t.Parallel()
	srv := server()
	repo := level(repoRef, one(AgentRules, fromWS(nil, srv.Settings[AgentRules].Value, Locked)))
	chain := Chain{Org: level(orgRef, nil), Repo: repo}
	saved := srv.Settings[AgentRules].Value.([]agentrules.Block)
	now := append(append([]agentrules.Block(nil), saved...), agentrules.Block{Title: "Extra", Text: "Do more."})
	if err := BelowLock(chain, srv, repoRef, AgentRules, nil, now); err == nil {
		t.Fatal("BelowLock allowed adding a rule under the workspace's lock, want it refused")
	}
	if err := BelowLock(Chain{Org: level(orgRef, nil), Repo: level(repoRef, nil)}, srv, repoRef, AgentRules, nil, now); err != nil {
		t.Fatalf("BelowLock without the workspace's lock = %v, want nil", err)
	}
}

// A project's rules for agents and references copied onto a repository
// (CopiedFrom, #326) are still named after the project, so their
// principles keep their ids (project:pN) and their references are found
// where the project's were saved; any other value it set is named after
// the workspace, as one the workspace set itself.
func TestCopiedFromProjectKeepsItsNames(t *testing.T) {
	t.Parallel()
	srv := server()
	from := &Ref{Kind: Project, ID: projectRef.ID, Name: projectRef.Name}
	rule := agentrules.Block{Title: "Style", Text: "Follow the style guide.", Principle: agentrules.Principle{ID: "p1", CheckedBy: "reviewer"}}
	style := agentrules.Reference{Source: "web", Address: "https://example.com/style", Title: "Style guide"}
	repo := &Level{Ref: repoRef, Settings: map[Setting]Entry{
		AgentRules: {Workspace: &FromWorkspace{SetBy: SetByWorkspace, Value: []agentrules.Block{rule}, Lock: Locked, CopiedFrom: from}},
		References: {Workspace: &FromWorkspace{SetBy: SetByWorkspace, Value: []agentrules.Reference{style}, CopiedFrom: from}},
		Label:      {Workspace: &FromWorkspace{SetBy: SetByWorkspace, Value: "mobile", Lock: Locked, CopiedFrom: from}},
	}}
	eff, err := Resolve(Chain{Org: level(orgRef, nil), Repo: repo}, srv)
	if err != nil {
		t.Fatal(err)
	}
	rules := eff.Rules() // the server's starter rules, then the project's
	if r := rules[len(rules)-1]; r.ID != "project:p1" || r.From.Level != agentrules.LevelProject || r.From.ID != projectRef.ID {
		t.Errorf("rule: %+v, want the project's principle project:p1", r)
	}
	if refs := eff.References(); len(refs) != 1 || refs[0].Level != *from {
		t.Errorf("references: %+v, want listed at the project", refs)
	}
	if got := eff.Get(Label); got.Value != "mobile" || got.LockedBy == nil || got.LockedBy.Kind != Org || got.LockedBy.ID != orgRef.ID {
		t.Errorf("label: %+v, want locked by the workspace", got)
	}
	// Without a project it came from, the rules are the workspace's.
	e := repo.Settings[AgentRules]
	e.Workspace = &FromWorkspace{SetBy: SetByWorkspace, Value: []agentrules.Block{rule}}
	repo.Settings[AgentRules] = e
	if eff, err = Resolve(Chain{Org: level(orgRef, nil), Repo: repo}, srv); err != nil {
		t.Fatal(err)
	}
	if rules := eff.Rules(); rules[len(rules)-1].ID != "org:p1" {
		t.Errorf("rules the workspace set itself: %+v, want org:p1", rules[len(rules)-1])
	}
}
