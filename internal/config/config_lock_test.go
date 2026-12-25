package config

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
	"gopkg.in/yaml.v3"
)

// lock: (#205): the default has the server's minimum (failing tests block
// every merge); a section without merge keeps it; mode: open turns it off.
func TestLockFloor(t *testing.T) {
	t.Parallel()

	floorOf := func(c Config) (mergerule.Policy, bool) {
		p, _, ok := c.Lock.MergeFloor(c.Merge)
		return p, ok
	}
	isDefault := func(p mergerule.Policy) bool {
		return len(p.Rules) == 1 && p.Rules[0].Name == "Tests not passing" && p.Rules[0].When.CI == mergerule.NotPassing &&
			p.Rules[0].Then.Kind == mergerule.Never && p.Default.Kind == mergerule.AgentMerges
	}
	for _, c := range []struct {
		name, body string
		on         bool
	}{
		{"no file", "", true},
		{"no lock", "pace:\n  max_agents: 3\n", true},
		{"lock without merge", "lock:\n  label: {mode: locked}\n  agents: {mode: stricter}\n", true},
		{"empty lock", "lock:\n", true},
		{"stricter without a floor", "lock:\n  merge: {mode: stricter}\n", true},
		{"turned off", "lock: {merge: {mode: open}}\n", false},
	} {
		cfg, err := parse(Default(), "x.yml", []byte(c.body))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		p, on := floorOf(cfg)
		if on != c.on || (on && !isDefault(p)) {
			t.Errorf("%s: floor %v %+v", c.name, on, p)
		}
	}
	// A zero Lock (settings built without Default) keeps the minimum.
	if p, ok := floorOf(Config{}); !ok || !isDefault(p) {
		t.Errorf("zero lock: %v %+v", ok, p)
	}

	cfg, err := parse(Default(), "x.yml", []byte(`
lock:
  merge:
    mode: stricter
    floor:
      rules:
        - name: Big changes
          when: {max_lines: 2000}
          then: {kind: reviewer_agent}
      default: {kind: people, people: 1}
  label: {mode: locked}
  agents: {mode: stricter}
`))
	if err != nil {
		t.Fatal(err)
	}
	p, ok := floorOf(cfg)
	if !ok || len(p.Rules) != 1 || p.Rules[0].Name != "Big changes" || p.Default.Kind != mergerule.People {
		t.Fatalf("own floor: %v %+v", ok, p)
	}
	if cfg.Lock.Mode("label") != LockLocked || cfg.Lock.Mode("agents") != LockStricter || cfg.Lock.Mode("sources") != LockOpen {
		t.Errorf("modes: %+v", cfg.Lock.Modes)
	}
	// What the file says reads back the same (the Rules page shows it).
	b, err := yaml.Marshal(map[string]Lock{"lock": cfg.Lock})
	if err != nil {
		t.Fatal(err)
	}
	again, err := parse(Default(), "x.yml", b)
	if err != nil {
		t.Fatalf("read back: %v\n%s", err, b)
	}
	if q, _ := floorOf(again); q.Rules[0].Name != "Big changes" || again.Lock.Mode("label") != LockLocked || again.Lock.Mode("agents") != LockStricter {
		t.Errorf("read back: %+v %+v", q, again.Lock)
	}
	// With merge locked, the server's own rules are the set every
	// repository's rules are decided with, so locking is never looser.
	cfg, err = parse(Default(), "x.yml", []byte("lock: {merge: {mode: locked}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if p, level, ok := cfg.Lock.MergeFloor(cfg.Merge); !ok || level != "this server's rules" || p.Preset != cfg.Merge.Preset || len(p.Rules) != len(cfg.Merge.Rules) {
		t.Errorf("locked: %v %q %+v", ok, level, p)
	}
}

// lock: refuses what it doesn't know, saying what it knows.
func TestLockRefused(t *testing.T) {
	t.Parallel()

	for _, c := range []struct{ body, want string }{
		{"lock:\n  agent: {mode: locked}\n", `Unknown setting under lock: "agent". Known settings: label, sources, agents, aim_hours,`},
		{"lock:\n  label: {mode: stricter}\n", "lock.label can be open or locked."},
		{"lock:\n  references: {mode: stricter}\n", "lock.references can be open or locked."},
		{"lock:\n  label: {mode: lockd}\n", `lock.label.mode is "lockd": it can be open or locked`},
		{"lock:\n  agents: {mode: strict}\n", `lock.agents.mode is "strict": it can be open, locked or stricter`},
		{"lock:\n  label: {}\n", "lock.label needs a mode"},
		{"lock:\n  label: locked\n", "lock.label must be written {mode: open}"},
		{"lock:\n  label: {mode: locked, floor: {}}\n", `Unknown field under lock.label: "floor"`},
		{"lock:\n  label: {mode: open}\n  label: {mode: locked}\n", "lock names label twice"},
		{"lock: [merge]\n", "lock must list settings"},
		{"lock:\n  merge:\n    mode: open\n    floor: {default: {kind: never}}\n", "lock.merge.floor is used only with mode: stricter"},
		{"lock:\n  merge:\n    mode: stricter\n    floor:\n      rules: [{name: x, when: {ci_: not_passing}, then: {kind: never}}]\n      default: {kind: agent_merges}\n", "field ci_ not found"},
		{"lock:\n  merge:\n    mode: stricter\n    floor: {preset: only_docs}\n", "lock.merge.floor takes only rules, default, agent_checks and needs_no_tests"},
		{"lock:\n  merge:\n    mode: stricter\n    floor: {default: {kind: agent_merges}, fresh_base: false}\n", "lock.merge.floor takes only rules, default, agent_checks and needs_no_tests"},
		{"lock:\n  merge:\n    mode: stricter\n    floor: {rules: [{name: x, when: {ci: not_passing}, then: {kind: never}}]}\n", "lock.merge.floor needs a default"},
		{"lock:\n  merge:\n    mode: stricter\n    floor: {default: {kind: agent_merges}, queue: github_merge_queue}\n", "lock.merge.floor takes only rules, default, agent_checks and needs_no_tests"},
	} {
		_, err := parse(Default(), "x.yml", []byte(c.body))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: %v, want %q", c.body, err, c.want)
		}
	}
}

// lock.tasks.planner_tasks (#965): the server's file can lock who writes
// the planner's tasks, or lock it only stricter; before, it was refused as
// an unknown setting.
func TestLockPlannerTasks(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{LockLocked, LockStricter} {
		c, err := parse(Default(), "x.yml", []byte("lock:\n  tasks.planner_tasks: {mode: "+mode+"}\n"))
		if err != nil {
			t.Fatalf("mode %s: %v", mode, err)
		}
		if got := c.Lock.Mode("tasks.planner_tasks"); got != mode {
			t.Errorf("mode %s: read %q", mode, got)
		}
	}
}
