package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
	"gopkg.in/yaml.v3"
)

func TestLoadMissingFileGivesDefaults(t *testing.T) {
	c, err := Load(filepath.Join(t.TempDir(), FileName))
	if err != nil {
		t.Fatal(err)
	}
	if c.Pace.MaxAgents != 8 || !c.CI.BatchMain {
		t.Fatalf("unexpected defaults: %+v", c)
	}
}
func TestLoadFile(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "nope.yml")

	// Named explicitly: a missing file is refused, with what to do.
	_, found, err := LoadFile(missing, true)
	var me *MissingError
	if found || !errors.As(err, &me) || me.Path != missing || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("required missing file: found %v, err %v", found, err)
	}
	if want := missing + " doesn't exist. Check the path, or leave out --config to use .mergepace.yml if present."; err.Error() != want {
		t.Fatalf("message %q, want %q", err, want)
	}

	// The default file may be missing: the defaults, not found.
	c, found, err := LoadFile(missing, false)
	if err != nil || found || c.Merge.Preset != Default().Merge.Preset || c.Pace.MaxAgents != 8 {
		t.Fatalf("optional missing file: found %v, err %v, %+v", found, err, c)
	}

	// A file that's there is read, required or not.
	p := filepath.Join(dir, FileName)
	if err := os.WriteFile(p, []byte("pace:\n  max_agents: 3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, required := range []bool{true, false} {
		c, found, err := LoadFile(p, required)
		if err != nil || !found || c.Pace.MaxAgents != 3 {
			t.Fatalf("required %v: found %v, err %v, max agents %d", required, found, err, c.Pace.MaxAgents)
		}
	}
	// A bad file is still an error, and not a missing one.
	if err := os.WriteFile(p, []byte("pace:\n  max_agents: -1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadFile(p, true); err == nil || errors.As(err, &me) || strings.Contains(err.Error(), "doesn't exist") {
		t.Fatalf("bad file: %v", err)
	}
}
func TestLoadOverridesDefaults(t *testing.T) {
	p := filepath.Join(t.TempDir(), FileName)
	body := "hot_files: [api/openapi.yaml]\npace:\n  max_agents: 4\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Pace.MaxAgents != 4 || c.Pace.MinAgents != 1 || len(c.HotFiles) != 1 {
		t.Fatalf("overrides not applied: %+v", c)
	}
}
func TestLoadRejectsBadValues(t *testing.T) {
	p := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(p, []byte("pace:\n  min_agents: 5\n  max_agents: 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil {
		t.Fatal("expected an error for max_agents below min_agents")
	}
}
func TestExampleFileLoads(t *testing.T) {
	c, err := Load("../../.mergepace.example.yml")
	if err != nil {
		t.Fatal(err)
	}
	if c.CI.SettleSeconds != 120 {
		t.Fatalf("example file doesn't match defaults: %+v", c)
	}
}
func TestEmptyTaskLabelIsRefused(t *testing.T) {
	c := Default()
	c.Tasks.Label = " "
	if err := c.Validate(); err == nil {
		t.Fatal("an empty tasks.label was accepted")
	}
}
func TestLoadKeepsReviewOtherPerson(t *testing.T) {
	for _, body := range []string{
		"merge:\n  review:\n    other_person: true\n",
		"merge:\n  preset: agents_green\n  review:\n    other_person: true\n",
		"merge:\n  default: {kind: people, people: 1}\n  review:\n    other_person: true\n",
	} {
		p := filepath.Join(t.TempDir(), FileName)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(p)
		if err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		if !c.Merge.Review.OtherPerson {
			t.Errorf("%q: review.other_person dropped", body)
		}
	}
}

// Trusted reviewer accounts aren't part of a preset: they're kept with the
// default rules, a preset alone, and the rules of a preset written out, and
// the preset keeps its name (#1086).
func TestLoadKeepsTrustedReviewers(t *testing.T) {
	low, _ := mergerule.Preset("low_risk")
	rules, err := yaml.Marshal(map[string]any{"merge": map[string]any{"preset": "low_risk", "rules": low.Rules, "default": low.Default, "reviewers": []string{"coderabbitai[bot]"}}})
	if err != nil {
		t.Fatal(err)
	}
	for body, preset := range map[string]string{
		"merge:\n  reviewers: [\"coderabbitai[bot]\"]\n":                         mergerule.Default().Preset,
		"merge:\n  preset: agents_green\n  reviewers: [\"coderabbitai[bot]\"]\n": "agents_green",
		string(rules): "low_risk",
	} {
		p := filepath.Join(t.TempDir(), FileName)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(p)
		if err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		if len(c.Merge.Reviewers) != 1 || c.Merge.Reviewers[0] != "coderabbitai[bot]" || c.Merge.Preset != preset {
			t.Errorf("%q: reviewers %v, preset %q (want %q)", body, c.Merge.Reviewers, c.Merge.Preset, preset)
		}
	}
}

// The brake (merge.max_per_hour, merge.stop_after_break, merge.fresh_base
// #3764) isn't part of a
// preset: it's kept with the default rules, a preset alone and rules
// written out, so a stricter brake in the file never silently becomes the
// default (#1014). A value Mergepace doesn't know is refused.
func TestLoadKeepsTheBrake(t *testing.T) {
	low, _ := mergerule.Preset("low_risk")
	rules, err := yaml.Marshal(map[string]any{"merge": map[string]any{"rules": low.Rules, "default": low.Default, "max_per_hour": 5, "stop_after_break": "until_person", "fresh_base": false}})
	if err != nil {
		t.Fatal(err)
	}
	brake := "  max_per_hour: 5\n  stop_after_break: until_person\n  fresh_base: false\n"
	for _, body := range []string{
		"merge:\n" + brake,
		"merge:\n  preset: low_risk\n" + brake,
		"merge:\n  reviewers: [\"coderabbitai[bot]\"]\n" + brake,
		string(rules),
	} {
		p := filepath.Join(t.TempDir(), FileName)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(p)
		if err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		if c.Merge.MaxPerHour != 5 || c.Merge.StopAfterBreak != "until_person" || c.Merge.FreshBaseOn() {
			t.Errorf("%q: max_per_hour %d, stop_after_break %q, fresh base on %v (want 5, until_person, off)", body, c.Merge.MaxPerHour, c.Merge.StopAfterBreak, c.Merge.FreshBaseOn())
		}
	}
	for _, body := range []string{
		"merge:\n  max_per_hour: 0\n  stop_after_break: sometimes\n",
		"merge:\n  preset: low_risk\n  max_per_hour: 5000\n",
		// A value Mergepace can't read is refused, never taken as off.
		"merge:\n  fresh_base: sometimes\n",
	} {
		p := filepath.Join(t.TempDir(), FileName)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(p); err == nil {
			t.Errorf("%q: loaded, want an error", body)
		}
	}
}

// merge.approval_carries_over (#5062) and merge.auto_revert (#5306) aren't
// part of a preset either: kept with the default rules, a preset alone and
// rules written out. Not written is off; a value Mergepace can't read is
// refused, never taken as on; and a server's minimum can't hold them.
func TestLoadKeepsOffSwitches(t *testing.T) {
	t.Parallel()
	low, _ := mergerule.Preset("low_risk")
	load := loadBody(t)
	for _, sw := range []struct {
		key   string
		on    func(mergerule.Policy) bool
		isSet func(mergerule.Policy) bool
	}{
		{"approval_carries_over", mergerule.Policy.CarryOn, func(p mergerule.Policy) bool { return p.ApprovalCarriesOver != nil }},
		{"auto_revert", mergerule.Policy.AutoRevertOn, func(p mergerule.Policy) bool { return p.AutoRevert != nil }},
	} {
		rules, err := yaml.Marshal(map[string]any{"merge": map[string]any{"rules": low.Rules, "default": low.Default, sw.key: true}})
		if err != nil {
			t.Fatal(err)
		}
		for _, body := range []string{
			"merge:\n  " + sw.key + ": true\n",
			"merge:\n  preset: low_risk\n  " + sw.key + ": true\n",
			string(rules),
		} {
			c, err := load(body)
			if err != nil {
				t.Fatalf("%q: %v", body, err)
			}
			if !sw.on(c.Merge) {
				t.Errorf("%q: %s off, want on", body, sw.key)
			}
		}
		if c, err := load("merge:\n  preset: low_risk\n"); err != nil || sw.on(c.Merge) || sw.isSet(c.Merge) {
			t.Errorf("%s not written: %v, want off and not set", sw.key, err)
		}
		for _, body := range []string{
			"merge:\n  " + sw.key + ": sometimes\n",
			"lock:\n  merge:\n    mode: stricter\n    floor: {default: {kind: agent_merges}, " + sw.key + ": true}\n",
		} {
			if _, err := load(body); err == nil {
				t.Errorf("%q: loaded, want an error", body)
			}
		}
	}
}

// merge.agent_checks (#154) isn't part of a preset: it's kept alone, with a
// preset alone, with only review: or reviewers:, and with rules written
// out, so it is never dropped silently (that would loosen the rules).
// lock.merge.floor may turn it on for every repository below.
func TestLoadKeepsAgentChecks(t *testing.T) {
	t.Parallel()
	low, _ := mergerule.Preset("low_risk")
	rules, err := yaml.Marshal(map[string]any{"merge": map[string]any{"rules": low.Rules, "default": low.Default, "agent_checks": true}})
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		"merge:\n  agent_checks: true\n",
		"merge: {agent_checks: true}\n",
		"merge:\n  preset: low_risk\n  agent_checks: true\n",
		"merge:\n  review: {other_person: true}\n  agent_checks: true\n",
		string(rules),
	} {
		c, err := parse(Default(), "x.yml", []byte(body))
		if err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		if !c.Merge.AgentChecks {
			t.Errorf("%q: agent_checks dropped", body)
		}
	}
	c, err := parse(Default(), "x.yml", []byte("merge:\n  preset: low_risk\n"))
	if err != nil || c.Merge.AgentChecks {
		t.Errorf("off by default: %v %v", c.Merge.AgentChecks, err)
	}

	cfg, err := parse(Default(), "x.yml", []byte(`
lock:
  merge:
    mode: stricter
    floor:
      default: {kind: agent_merges}
      agent_checks: true
`))
	if err != nil {
		t.Fatal(err)
	}
	if p, _, ok := cfg.Lock.MergeFloor(cfg.Merge); !ok || !p.AgentChecks {
		t.Fatalf("floor: %v %+v", ok, p)
	}
	// It reads back the same (the Rules page shows the server's file).
	b, err := yaml.Marshal(map[string]Lock{"lock": cfg.Lock})
	if err != nil || !strings.Contains(string(b), "agent_checks: true") {
		t.Fatalf("read back: %s %v", b, err)
	}
}

// merge.queue (#723) isn't part of a preset: it's kept alone, with a
// preset, with review: and with rules written out, never dropped, and
// doesn't change the preset's name. Unset by default (off). A value that
// can't be a queue's name is refused; a well-formed name no queue has is
// read, and counts as off (mergerule.Policy.QueueIn).
func TestLoadKeepsMergeQueue(t *testing.T) {
	t.Parallel()
	low, _ := mergerule.Preset("low_risk")
	rules, err := yaml.Marshal(map[string]any{"merge": map[string]any{"rules": low.Rules, "default": low.Default, "queue": "github_merge_queue"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		"merge:\n  queue: github_merge_queue\n",
		"merge:\n  preset: small_changes\n  queue: github_merge_queue\n",
		"merge:\n  review: {other_person: true}\n  queue: github_merge_queue\n",
		string(rules),
	} {
		c, err := parse(Default(), "x.yml", []byte(body))
		if err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		if c.Merge.Queue != "github_merge_queue" {
			t.Errorf("%q: queue dropped: %q", body, c.Merge.Queue)
		}
	}
	c, err := parse(Default(), "x.yml", []byte("merge:\n  preset: small_changes\n  queue: github_merge_queue\n"))
	if err != nil || c.Merge.Preset != "small_changes" {
		t.Errorf("the queue changed the preset: %q %v", c.Merge.Preset, err)
	}
	if q := Default().Merge.Queue; q != "" {
		t.Errorf("default queue %q, want unset", q)
	}
	if c, err := parse(Default(), "x.yml", []byte("merge:\n  queue: off\n")); err != nil || c.Merge.Queue != mergerule.QueueOff {
		t.Errorf("queue: off read as %q, %v", c.Merge.Queue, err)
	}
	if _, err := parse(Default(), "x.yml", []byte("merge:\n  queue: \"GitHub merge queue!\"\n")); err == nil || !strings.Contains(err.Error(), "merge.queue is off or the name of a merge queue") {
		t.Errorf("a value that can't be a name: %v", err)
	}
}

// merge.needs_no_tests (#3361) isn't part of a preset either: it's kept
// alone, with a preset, with review: and with rules written out, never
// dropped. Empty by default. A broad pattern is refused with the reason,
// and lock.merge.floor may list it.
func TestLoadKeepsNeedsNoTests(t *testing.T) {
	t.Parallel()
	low, _ := mergerule.Preset("low_risk")
	rules, err := yaml.Marshal(map[string]any{"merge": map[string]any{"rules": low.Rules, "default": low.Default, "needs_no_tests": []string{"docs/**"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		"merge:\n  needs_no_tests: [docs/**]\n",
		"merge:\n  preset: small_changes\n  needs_no_tests: [docs/**]\n",
		"merge:\n  review: {other_person: true}\n  needs_no_tests: [docs/**]\n",
		string(rules),
	} {
		c, err := parse(Default(), "x.yml", []byte(body))
		if err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		if len(c.Merge.NeedsNoTests) != 1 || c.Merge.NeedsNoTests[0] != "docs/**" {
			t.Errorf("%q: needs_no_tests dropped: %v", body, c.Merge.NeedsNoTests)
		}
	}
	if c, err := parse(Default(), "x.yml", []byte("merge:\n  preset: small_changes\n")); err != nil || c.Merge.NeedsNoTests != nil || c.Merge.Preset != "small_changes" {
		t.Errorf("empty by default: %v %v", c.Merge.NeedsNoTests, err)
	}
	if len(Default().Merge.NeedsNoTests) != 0 {
		t.Error("the default lists patterns")
	}
	for _, body := range []string{
		"merge:\n  needs_no_tests: ['**']\n",
		"merge:\n  needs_no_tests: ['*.md']\n",
		"merge:\n  needs_no_tests: [.github/**]\n",
	} {
		if _, err := parse(Default(), "x.yml", []byte(body)); err == nil || !strings.Contains(err.Error(), "Pick a narrower folder") {
			t.Errorf("%q: %v", body, err)
		}
	}

	cfg, err := parse(Default(), "x.yml", []byte(`
lock:
  merge:
    mode: stricter
    floor:
      rules: [{name: Tests not passing, when: {ci: not_passing}, then: {kind: never}}]
      default: {kind: agent_merges}
      needs_no_tests: [docs/**]
`))
	if err != nil {
		t.Fatal(err)
	}
	if p, _, ok := cfg.Lock.MergeFloor(cfg.Merge); !ok || len(p.NeedsNoTests) != 1 {
		t.Fatalf("floor: %v %+v", ok, p)
	}
	b, err := yaml.Marshal(map[string]Lock{"lock": cfg.Lock})
	if err != nil || !strings.Contains(string(b), "needs_no_tests:") {
		t.Fatalf("read back: %s %v", b, err)
	}
	if _, err := parse(Default(), "x.yml", []byte("lock:\n  merge:\n    mode: stricter\n    floor: {default: {kind: agent_merges}, needs_no_tests: ['**']}\n")); err == nil || !strings.Contains(err.Error(), "Pick a narrower folder") {
		t.Fatalf("a broad floor pattern: %v", err)
	}
	if f, _, _ := DefaultLock().MergeFloor(mergerule.Policy{}); len(f.NeedsNoTests) != 0 {
		t.Fatal("the default floor lists patterns")
	}
}

// MergeWritten tells a file that writes merge rules of its own (a preset,
// rules or a default) from one that leaves the built-in ones, even with
// review:, reviewers:, the brake or agent_checks: under merge: (#391).
func TestLoadSaysWhetherMergeRulesAreWritten(t *testing.T) {
	t.Parallel()
	if Default().MergeWritten {
		t.Fatal("the built-in defaults count as written")
	}
	for body, want := range map[string]bool{
		"pace:\n  max_agents: 4\n":                            false,
		"merge:\n  review:\n    other_person: true\n":         false,
		"merge:\n  reviewers: [rev-bot]\n  max_per_hour: 3\n": false,
		"merge:\n  preset: only_docs\n":                       true,
		"merge:\n  default: {kind: people, people: 1}\n":      true,
		"merge:\n  rules:\n    - when: {ci: not_passing}\n      then: {kind: never}\n  default: {kind: reviewer_agent}\n": true,
	} {
		c, err := parse(Default(), FileName, []byte(body))
		if err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		if c.MergeWritten != want {
			t.Errorf("%q: MergeWritten %v, want %v", body, c.MergeWritten, want)
		}
	}
}

// An old file with a revert: section keeps loading, whatever is in the
// section, and its other settings count. revert.enabled never turns on
// merge.auto_revert. Another unknown key is still refused.
func TestLoadIgnoresOldRevertSection(t *testing.T) {
	t.Parallel()
	for _, rev := range []string{"revert:\n  enabled: true\n  max_age_minutes: 5\n", "revert:\n  anything: [1, 2]\n", "revert: yes\n", "revert:\n"} {
		p := filepath.Join(t.TempDir(), FileName)
		if err := os.WriteFile(p, []byte("pace:\n  max_agents: 4\n"+rev), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(p)
		if err != nil {
			t.Fatalf("%q: %v", rev, err)
		}
		if c.Pace.MaxAgents != 4 || c.Merge.AutoRevert != nil {
			t.Fatalf("%q: pace %d, auto_revert %v", rev, c.Pace.MaxAgents, c.Merge.AutoRevert)
		}
	}
	p := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(p, []byte("revert:\n  enabled: true\nreverts: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil {
		t.Fatal("an unknown key was accepted")
	}
}
