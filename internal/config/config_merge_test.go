package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/mergerule"
	"gopkg.in/yaml.v3"
)

func TestMergeSection(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) string {
		p := dir + "/m.yml"
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// No merge section: the only_docs set since #137 (it was low_risk).
	c, err := Load(write("pace:\n  max_agents: 3\n"))
	if err != nil || c.Merge.Preset != "only_docs" || len(c.Merge.Rules) == 0 {
		t.Fatalf("no merge section: %+v %v", c.Merge, err)
	}
	// An older name still works, with "Tests not passing: nobody merges it"
	// added first since #137 (failing tests block every merge).
	c, err = Load(write("merge:\n  preset: people_only\n"))
	if err != nil || c.Merge.Preset != "people_only" || len(c.Merge.Rules) != 1 || c.Merge.Rules[0].When.CI != mergerule.NotPassing ||
		c.Merge.Rules[0].Then.Kind != mergerule.Never || c.Merge.Default.Kind != "people" {
		t.Fatalf("preset only: %+v %v", c.Merge, err)
	}
	for _, name := range mergerule.PresetNames {
		c, err = Load(write("merge:\n  preset: " + name + "\n"))
		if want, _ := mergerule.Preset(name); err != nil || c.Merge.Preset != name || len(c.Merge.Rules) != len(want.Rules) {
			t.Errorf("preset %s: %+v %v", name, c.Merge, err)
		}
	}
	c, err = Load(write("merge:\n  rules:\n    - when: {max_lines: 50}\n      then: {kind: agent_merges}\n  default: {kind: never}\n"))
	if err != nil || len(c.Merge.Rules) != 1 || c.Merge.Default.Kind != "never" {
		t.Fatalf("custom: %+v %v", c.Merge, err)
	}
	// The error lists only the new names (#137).
	if _, err := Load(write("merge:\n  preset: nope\n")); err == nil || !strings.Contains(err.Error(), "[people_approve small_changes tests_pass only_docs]") {
		t.Fatalf("unknown preset: %v", err)
	}
	if _, err := Load(write("merge:\n  rules:\n    - then: {kind: maybe}\n  default: {kind: never}\n")); err == nil {
		t.Fatal("unknown outcome accepted")
	}
	for name, body := range map[string]string{
		"typo in a condition": "merge:\n  rules:\n    - when: {only: [docs/**]}\n      then: {kind: agent_merges}\n  default: {kind: never}\n",
		"typo in merge":       "merge:\n  presets: people_only\n",
		"typo at the top":     "pace:\n  max_agent: 3\n",
	} {
		if _, err := Load(write(body)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	c, err = Load(write("merge:\n  preset: people_only\n  default: {kind: agent_merges}\n"))
	if err != nil || c.Merge.Preset != "" || c.Merge.Default.Kind != "agent_merges" {
		t.Fatalf("a changed preset kept its name: %+v %v", c.Merge, err)
	}
	if _, err := Load(write("")); err != nil {
		t.Fatalf("empty file: %v", err)
	}
}

// Mergepace merging is on by default (owner, 2026-11-05), and
// `merging: {enabled: false}` turns it off (#698).
func TestMergingDefaultAndOff(t *testing.T) {
	if !Default().Merging.Enabled {
		t.Fatal("merging is off by default")
	}
	p := t.TempDir() + "/m.yml"
	for body, want := range map[string]bool{
		"merging: {enabled: false}\n": false,
		"merging:\n  enabled: true\n": true,
		"pace:\n  max_agents: 3\n":    true,
	} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(p)
		if err != nil || c.Merging.Enabled != want {
			t.Errorf("%q: enabled %v (%v), want %v", body, c.Merging.Enabled, err, want)
		}
	}
}

// routing.one_at_a_time loads from the server's file, is empty by default,
// and refuses lists Mergepace can't use, naming the key.
func TestOneAtATime(t *testing.T) {
	t.Parallel()

	if c := Default(); len(c.Routing.OneAtATime) != 0 || c.Validate() != nil {
		t.Fatalf("default: %v, err %v", c.Routing.OneAtATime, c.Validate())
	}
	p := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(p, []byte("routing:\n  one_at_a_time: [api/openapi.yaml, \"internal/web/*.go\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Routing.OneAtATime; len(got) != 2 || got[0] != "api/openapi.yaml" || got[1] != "internal/web/*.go" {
		t.Fatalf("one_at_a_time = %v", got)
	}
	many := make([]string, MaxOneAtATime+1)
	for i := range many {
		many[i] = "f" + strconv.Itoa(i) + ".go"
	}
	for name, l := range map[string][]string{
		"twice":    {"a.go", "a.go"},
		"comma":    {"a.go,b.go"},
		"space":    {"a b.go"},
		"empty":    {""},
		"too long": {strings.Repeat("x", mergerule.MaxPattern+1)},
		"hidden":   {"a\u200b.go"},
		"absolute": {"/etc/passwd"},
		"dot dot":  {"docs/../AGENTS.md"},
		"too many": many,
	} {
		c := Default()
		c.Routing.OneAtATime = l
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "routing.one_at_a_time") {
			t.Errorf("%s: err %v, want a routing.one_at_a_time error", name, err)
		}
	}
	if err := OneAtATimeError(many[:MaxOneAtATime]); err != nil {
		t.Fatalf("%d entries: %v", MaxOneAtATime, err)
	}
}
func TestRepoRerunFailedOnMain(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, file string
		want       bool
	}{
		{"empty", "", false},
		{"no section", "flaky:\n  issues: true\n", false},
		{"other ci keys only", "ci:\n  runners: 4\n", false},
		{"on", RerunFailedOnMainLines, true},
		{"flow style", "ci: {rerun_failed_on_main: true}\n", true},
		{"other keys of a newer file", "x: 1\nci:\n  later: 2\n  rerun_failed_on_main: true\n", true},
		{"off", "ci:\n  rerun_failed_on_main: false\n", false},
		{"quoted isn't a bool", "ci:\n  rerun_failed_on_main: \"true\"\n", false},
		{"not a bool", "ci:\n  rerun_failed_on_main: maybe\n", false},
		{"broken yaml", "ci: [\n", false},
	} {
		if got := RepoRerunFailedOnMain([]byte(c.file)); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	if RepoRerunFailedOnMain(append([]byte(RerunFailedOnMainLines), make([]byte, maxRepoFile)...)) {
		t.Error("a file over the limit was read")
	}
}
func TestRerunFailedOnMainOffByDefault(t *testing.T) {
	t.Parallel()
	if Default().CI.RerunFailedOnMain {
		t.Error("ci.rerun_failed_on_main is on by default; it writes to the repository's CI")
	}
	p := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(p, []byte(RerunFailedOnMainLines), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !c.CI.RerunFailedOnMain {
		t.Error("ci.rerun_failed_on_main wasn't read from the server's file")
	}
	if err := os.WriteFile(p, []byte("ci:\n  rerun_failed_on_main: maybe\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err := Load(p); err == nil && c.CI.RerunFailedOnMain {
		t.Error("a value that isn't true or false turned the re-run on")
	}
}
func TestRepoRerunStoppedOnPulls(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, file string
		want       bool
	}{
		{"empty", "", false},
		{"no section", "flaky:\n  issues: true\n", false},
		{"other ci keys only", "ci:\n  runners: 4\n", false},
		{"the main setting alone", RerunFailedOnMainLines, false},
		{"on", RerunStoppedOnPullsLines, true},
		{"flow style", "ci: {rerun_stopped_on_pulls: true}\n", true},
		{"other keys of a newer file", "x: 1\nci:\n  later: 2\n  rerun_stopped_on_pulls: true\n", true},
		{"off", "ci:\n  rerun_stopped_on_pulls: false\n", false},
		{"quoted isn't a bool", "ci:\n  rerun_stopped_on_pulls: \"true\"\n", false},
		{"not a bool", "ci:\n  rerun_stopped_on_pulls: maybe\n", false},
		{"broken yaml", "ci: [\n", false},
	} {
		if got := RepoRerunStoppedOnPulls([]byte(c.file)); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	if RepoRerunStoppedOnPulls(append([]byte(RerunStoppedOnPullsLines), make([]byte, maxRepoFile)...)) {
		t.Error("a file over the limit was read")
	}
}
func TestRerunStoppedOnPullsOffByDefault(t *testing.T) {
	t.Parallel()
	if Default().CI.RerunStoppedOnPulls {
		t.Error("ci.rerun_stopped_on_pulls is on by default; it writes to the repository's CI")
	}
	p := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(p, []byte(RerunStoppedOnPullsLines), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !c.CI.RerunStoppedOnPulls {
		t.Error("ci.rerun_stopped_on_pulls wasn't read from the server's file")
	}
	if c.CI.RerunFailedOnMain {
		t.Error("ci.rerun_stopped_on_pulls turned ci.rerun_failed_on_main on")
	}
	if err := os.WriteFile(p, []byte("ci:\n  rerun_stopped_on_pulls: maybe\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err := Load(p); err == nil && c.CI.RerunStoppedOnPulls {
		t.Error("a value that isn't true or false turned the re-run on")
	}
}

// lock: takes routing.one_at_a_time, with "stricter".
func TestOneAtATimeLock(t *testing.T) {
	t.Parallel()
	var c struct {
		Lock Lock `yaml:"lock"`
	}
	if err := yaml.Unmarshal([]byte("lock:\n  routing.one_at_a_time: {mode: stricter}\n"), &c); err != nil {
		t.Fatal(err)
	}
	if got := c.Lock.Mode("routing.one_at_a_time"); got != LockStricter {
		t.Fatalf("mode %q, want stricter", got)
	}
}

// lock: takes merge.train (stricter allowed: off is stricter) and
// merge.train_size (open or locked), and LockedTrain keeps a repository's
// own train to what they allow (#5914).
func TestTrainLock(t *testing.T) {
	t.Parallel()
	c, err := parse(Default(), "x.yml", []byte("merge:\n  train: off\n  train_size: 3\nlock:\n  merge.train: {mode: stricter}\n  merge.train_size: {mode: locked}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Lock.Mode("merge.train") != LockStricter || c.Lock.Mode("merge.train_size") != LockLocked {
		t.Fatalf("modes %q, %q", c.Lock.Mode("merge.train"), c.Lock.Mode("merge.train_size"))
	}
	if _, err := parse(Default(), "x.yml", []byte("lock:\n  merge.train_size: {mode: stricter}\n")); err == nil {
		t.Error("merge.train_size has no stricter direction: want refused")
	}
	own := Train{Mode: TrainAuto, Size: 10}
	if got := c.LockedTrain(own); got.Mode != TrainOff || got.Size != 3 {
		t.Errorf("stricter off and locked size: %+v, want off and 3", got)
	}
	on := c
	on.Train = Train{Mode: TrainAuto, Size: 3}
	if got := on.LockedTrain(Train{Mode: TrainOff}); got.Mode != TrainOff {
		t.Errorf("stricter auto lets a repository turn it off: %+v", got)
	}
	if got := on.LockedTrain(own); got.Mode != TrainAuto {
		t.Errorf("stricter auto keeps a repository's auto: %+v", got)
	}
	locked := c
	locked.Lock.Modes = map[string]string{"merge.train": LockLocked}
	locked.Train.Mode = TrainOff
	if got := locked.LockedTrain(own); got.Mode != TrainOff || got.Size != 10 {
		t.Errorf("locked off, open size: %+v, want off and the repository's 10", got)
	}
	unreadable := c
	unreadable.Lock.Modes = map[string]string{"merge.train": LockStricter}
	unreadable.Train.Mode = "sometimes"
	if got := unreadable.LockedTrain(own); got.Mode != TrainOff {
		t.Errorf("stricter on a server value it can't read: %+v, want off", got)
	}
	open := Default()
	if got := open.LockedTrain(own); got != own {
		t.Errorf("open: %+v, want the repository's own", got)
	}
}

// lock: takes ci.rerun_failed_on_main (off is stricter), and
// LockedRerunFailedOnMain keeps a repository's own value to what it allows
// (#98): open keeps it, stricter lets it only turn off, locked is the
// server's, and a mode Mergepace can't read counts as off and held off.
func TestRerunFailedOnMainLock(t *testing.T) {
	t.Parallel()
	c, err := parse(Default(), "x.yml", []byte("ci:\n  rerun_failed_on_main: false\nlock:\n  ci.rerun_failed_on_main: {mode: locked}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Lock.Mode("ci.rerun_failed_on_main") != LockLocked {
		t.Fatalf("mode %q, want locked", c.Lock.Mode("ci.rerun_failed_on_main"))
	}
	serverOn := func(mode string, on bool) Config {
		s := Default()
		s.CI.RerunFailedOnMain = on
		s.Lock.Modes = map[string]string{"ci.rerun_failed_on_main": mode}
		return s
	}
	for _, tc := range []struct {
		name                string
		server              Config
		own, want, wantHeld bool
	}{
		{"open, own on", Default(), true, true, false},
		{"open, own off", serverOn(LockOpen, true), false, false, false},
		{"locked off, own on", c, true, false, true},
		{"locked on, own off", serverOn(LockLocked, true), false, true, false},
		{"stricter on, own on", serverOn(LockStricter, true), true, true, false},
		{"stricter on, own off", serverOn(LockStricter, true), false, false, true},
		{"stricter off, own on", serverOn(LockStricter, false), true, false, true},
		{"unreadable mode, server on, own on", serverOn("sometimes", true), true, false, true},
	} {
		on, held := tc.server.LockedRerunFailedOnMain(tc.own)
		if on != tc.want || held != tc.wantHeld {
			t.Errorf("%s: on %v held off %v, want %v and %v", tc.name, on, held, tc.want, tc.wantHeld)
		}
	}
}

// NarrowTrustedStatuses keeps only the pairs the floor lists, never adding
// one; a floor with an account ID keeps only the pair with that ID.
func TestNarrowTrustedStatuses(t *testing.T) {
	t.Parallel()
	ci, lint := TrustedStatus{Name: "ci", By: "octo"}, TrustedStatus{Name: "lint", By: "octo"}
	if got := NarrowTrustedStatuses([]TrustedStatus{ci}, []TrustedStatus{ci, lint}); !reflect.DeepEqual(got, []TrustedStatus{ci}) {
		t.Errorf("got %+v", got)
	}
	if got := NarrowTrustedStatuses(nil, []TrustedStatus{ci}); got == nil || len(got) != 0 {
		t.Errorf("an empty floor: %+v, want none (not nil)", got)
	}
	pinned := TrustedStatus{Name: "ci", By: "octo", ByID: 7}
	if got := NarrowTrustedStatuses([]TrustedStatus{pinned}, []TrustedStatus{ci}); len(got) != 0 {
		t.Errorf("dropping the floor's ID: %+v, want none", got)
	}
}
func TestFirstChecks(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	in := func(d time.Duration) time.Time { return now.Add(d) }
	ok := []FirstTask{{Ref: "#12", Until: in(time.Hour)}, {Ref: "LIN-482", Until: in(7 * 24 * time.Hour)}}
	if err := FirstError(ok, now); err != nil {
		t.Errorf("good list: %v", err)
	}
	for name, l := range map[string][]FirstTask{
		"too far":   {{Ref: "#1", Until: in(8 * 24 * time.Hour)}},
		"ended":     {{Ref: "#1", Until: in(-time.Minute)}},
		"twice":     {{Ref: "#1", Until: in(time.Hour)}, {Ref: "#1", Until: in(time.Hour)}},
		"bad ref":   {{Ref: "a b", Until: in(time.Hour)}},
		"bare zero": {{Ref: "", Until: in(time.Hour)}},
	} {
		if FirstError(l, now) == nil {
			t.Errorf("%s: no error", name)
		}
	}
	var many []FirstTask
	for i := range MaxFirst + 1 {
		many = append(many, FirstTask{Ref: "#" + strconv.Itoa(i+1), Until: in(time.Hour)})
	}
	if FirstError(many, now) == nil {
		t.Error("11 tasks: no error")
	}
	if got := ActiveFirst(append([]FirstTask{{Ref: "#9", Until: in(-time.Hour)}, {Ref: "#8", Until: in(30 * 24 * time.Hour)}}, ok...), now); len(got) != 2 || got[0].Ref != "#12" {
		t.Errorf("active = %+v, want the two good ones", got)
	}
	if NormalFirstRef(" 12 ") != "#12" || NormalFirstRef("LIN-1") != "LIN-1" {
		t.Error("NormalFirstRef")
	}
}

// merge.train and merge.train_size (#5868): read from the merge: section
// beside the rules, auto and 6 by default; a size outside 2 to 20 or a
// value that isn't auto or off is refused with what to write; anything
// Mergepace can't read counts as off.
func TestMergeTrain(t *testing.T) {
	t.Parallel()
	load := func(t *testing.T, body string) (Config, error) {
		t.Helper()
		p := filepath.Join(t.TempDir(), ".mergepace.yml")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		c, _, err := LoadFile(p, true)
		return c, err
	}
	c, err := load(t, "pace:\n  max_agents: 3\n")
	if err != nil || !c.TrainOn() || c.TrainSize() != 6 {
		t.Fatalf("default: on %v size %d, %v; want auto and 6", c.TrainOn(), c.TrainSize(), err)
	}
	c, err = load(t, "merge:\n  preset: only_docs\n  train: off\n  train_size: 9\n")
	if err != nil || c.TrainOn() || c.Train.Size != 9 || c.Merge.Preset != "only_docs" {
		t.Fatalf("off and 9: %+v preset %q, %v", c.Train, c.Merge.Preset, err)
	}
	c, err = load(t, "merge: {train: AUTO, train_size: 20}\n")
	if err != nil || !c.TrainOn() || c.TrainSize() != 20 {
		t.Fatalf("flow style: %+v, %v", c.Train, err)
	}
	for body, want := range map[string]string{
		"merge:\n  train_size: 1\n":         "from 2 to 20",
		"merge:\n  train_size: 21\n":        "from 2 to 20",
		"merge:\n  train_size: lots\n":      "whole number",
		"merge:\n  train: yes please\n":     "auto or off",
		"merge:\n  train: [auto]\n":         "auto or off",
		"merge:\n  train: auto\n  trian: 1": "trian",
		"merge:\n  rules:\n    - name: x\n      when: {train: 1}\n      then: {kind: agent}\n": "train",
	} {
		if _, err := load(t, body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err %v, want one naming %q", body, err, want)
		}
	}
	// A value that got past the file (a saved setting) still counts as off.
	for _, tr := range []Train{{Mode: "yes"}, {Mode: TrainOff}, {Mode: TrainAuto, Size: 50}, {Size: 1}} {
		if (Config{Train: tr}).TrainOn() {
			t.Errorf("%+v counts as on, want off", tr)
		}
	}
	if !(Config{}).TrainOn() || (Config{}).TrainSize() != DefaultTrainSize {
		t.Error("not set must be auto with the default size")
	}
}

// #5884: ci.trusted_statuses reads from the file as name and account
// pairs; a list it can't use is refused in the file and counts as empty
// where it is used, and the server's lock keeps a repository's own list to
// the server's pairs ("stricter": fewer) or to the server's ("locked").
func TestTrustedStatuses(t *testing.T) {
	t.Parallel()
	c, err := parse(Default(), "x.yml", []byte("ci:\n  trusted_statuses:\n    - name: ci\n      by: octo-owner\n    - {name: deploy, by: \"deploy-ci[bot]\", by_id: 15368}\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []TrustedStatus{{Name: "ci", By: "octo-owner"}, {Name: "deploy", By: "deploy-ci[bot]", ByID: 15368}}
	if !reflect.DeepEqual(c.CI.TrustedStatuses, want) {
		t.Fatalf("read %+v", c.CI.TrustedStatuses)
	}
	if len(Default().CI.TrustedStatuses) != 0 {
		t.Fatal("trusts a status by default")
	}
	for name, body := range map[string]string{
		"no name":         "ci:\n  trusted_statuses:\n    - by: octo-owner\n",
		"no account":      "ci:\n  trusted_statuses:\n    - name: ci\n",
		"bad account":     "ci:\n  trusted_statuses:\n    - {name: ci, by: \"two words\"}\n",
		"listed twice":    "ci:\n  trusted_statuses:\n    - {name: ci, by: octo-owner}\n    - {name: ci, by: OCTO-OWNER}\n",
		"hidden in name":  "ci:\n  trusted_statuses:\n    - {name: \"c\\u200bi\", by: octo-owner}\n",
		"unknown field":   "ci:\n  trusted_statuses:\n    - {name: ci, by: octo-owner, all: true}\n",
		"negative id":     "ci:\n  trusted_statuses:\n    - {name: ci, by: octo-owner, by_id: -1}\n",
		"spaces in name":  "ci:\n  trusted_statuses:\n    - {name: \" ci\", by: octo-owner}\n",
		"not a list":      "ci:\n  trusted_statuses: ci\n",
		"too long a name": "ci:\n  trusted_statuses:\n    - {name: " + strings.Repeat("c", MaxStatusName+1) + ", by: octo-owner}\n",
	} {
		if _, err := parse(Default(), "x.yml", []byte(body)); err == nil {
			t.Errorf("%s: read", name)
		}
	}
	many := make([]TrustedStatus, MaxTrustedStatuses+1)
	for i := range many {
		many[i] = TrustedStatus{Name: fmt.Sprintf("ci-%d", i), By: "octo-owner"}
	}
	if TrustedStatusesError(many) == nil || TrustedStatusesError(many[:MaxTrustedStatuses]) != nil {
		t.Fatal("limit")
	}
	bad := []TrustedStatus{{Name: "ci", By: "octo-owner"}, {Name: "", By: "x"}}
	if got := TrustedStatusesIn(bad); got != nil {
		t.Fatalf("a list it can't read counts as %+v, want none", got)
	}

	// Matching: the name exactly, the login in any case, the ID when set.
	p := TrustedStatus{Name: "ci", By: "octo-owner"}
	if !p.Matches("ci", "OCTO-OWNER", 0) || p.Matches("CI", "octo-owner", 0) || p.Matches("ci", "other", 0) {
		t.Fatal("match by name and login")
	}
	p.ByID = 42
	if !p.Matches("ci", "octo-owner", 42) || p.Matches("ci", "octo-owner", 7) || p.Matches("ci", "octo-owner", 0) {
		t.Fatal("match by ID")
	}

	server := Default()
	server.CI.TrustedStatuses = []TrustedStatus{{Name: "ci", By: "octo-owner"}}
	own := []TrustedStatus{{Name: "ci", By: "octo-owner"}, {Name: "lint", By: "octo-owner"}}
	if got := server.LockedTrustedStatuses(own); !reflect.DeepEqual(got, own) {
		t.Fatalf("open: %+v", got)
	}
	if got := server.LockedTrustedStatuses(bad); got != nil {
		t.Fatalf("open, own unreadable: %+v", got)
	}
	server.Lock.Modes = map[string]string{"ci.trusted_statuses": LockStricter}
	if got := server.LockedTrustedStatuses(own); !reflect.DeepEqual(got, server.CI.TrustedStatuses) {
		t.Fatalf("stricter keeps only the server's pairs: %+v", got)
	}
	none := Default()
	none.Lock.Modes = map[string]string{"ci.trusted_statuses": LockStricter}
	if got := none.LockedTrustedStatuses(own); len(got) != 0 {
		t.Fatalf("stricter under a server that trusts none: %+v", got)
	}
	server.CI.TrustedStatuses[0].ByID = 42
	if got := server.LockedTrustedStatuses(own); len(got) != 0 {
		t.Fatalf("stricter: a pair without the server's account ID is looser: %+v", got)
	}
	server.Lock.Modes = map[string]string{"ci.trusted_statuses": LockLocked}
	if got := server.LockedTrustedStatuses(own); !reflect.DeepEqual(got, server.CI.TrustedStatuses) {
		t.Fatalf("locked: %+v", got)
	}
	server.CI.TrustedStatuses = bad
	if got := server.LockedTrustedStatuses(own); got != nil {
		t.Fatalf("locked, server's unreadable: %+v", got)
	}

	// lock: takes it, open, locked or stricter.
	l, err := parse(Default(), "x.yml", []byte("lock:\n  ci.trusted_statuses: {mode: stricter}\n"))
	if err != nil || l.Lock.Mode("ci.trusted_statuses") != LockStricter {
		t.Fatalf("lock: %v %+v", err, l.Lock)
	}
}

// leases.quiet_minutes (#62): 0, the default, is the claim's full length
// (QuietAfter 0: nothing given back early), as is any value Mergepace
// can't read or one longer than the claim; the file refuses a value below
// MinQuietMinutes.
func TestLeasesQuietMinutes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	load := func(body string) (Config, error) {
		p := filepath.Join(dir, strconv.Itoa(len(body))+".yml")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(p)
	}
	c, err := load("pace:\n  max_agents: 3\n")
	if err != nil || c.Leases.QuietMinutes != 0 || c.QuietAfter() != 0 {
		t.Fatalf("default: %d %v %v", c.Leases.QuietMinutes, c.QuietAfter(), err)
	}
	c, err = load("leases:\n  ttl_minutes: 120\n  quiet_minutes: 30\n")
	if err != nil || c.QuietAfter() != 30*time.Minute {
		t.Fatalf("set: %v %v", c.QuietAfter(), err)
	}
	if _, err := load("leases:\n  quiet_minutes: 5\n"); err == nil || !strings.Contains(err.Error(), "leases.quiet_minutes") {
		t.Fatalf("5 minutes: %v, want a refusal naming the key", err)
	}
	for _, q := range []int{-1, 5, 120, 600} {
		c := Default()
		c.Leases.TTLMinutes, c.Leases.QuietMinutes = 120, q
		if got := c.QuietAfter(); got != 0 {
			t.Errorf("quiet %d with a 120-minute claim: %v, want 0 (the claim's full length)", q, got)
		}
	}
}

// merging.standalone_folders (#498): none by default; a list that can't be
// used is refused; the server's lock on the merge rules keeps a repository
// to the server's list; the server's minimum takes no such list.
func TestStandaloneFolders(t *testing.T) {
	t.Parallel()
	if got := Default().Merging.StandaloneFolders; len(got) != 0 {
		t.Fatalf("default %q, want none", got)
	}
	c, err := parse(Default(), "x.yml", []byte("merging:\n  standalone_folders: [docs/changes]\n"))
	if err != nil || !reflect.DeepEqual(c.Merging.StandaloneFolders, []string{"docs/changes"}) || !c.Merging.Enabled {
		t.Fatalf("set: %+v %v", c.Merging, err)
	}
	for _, bad := range []string{"merging: {standalone_folders: ['docs/**']}", "merging: {standalone_folders: ['.']}",
		"lock:\n  merge:\n    mode: stricter\n    floor: {default: {kind: agent_merges}, standalone_folders: [docs]}"} {
		if _, err := parse(Default(), "x.yml", []byte(bad+"\n")); err == nil || !strings.Contains(err.Error(), "standalone_folders") {
			t.Errorf("%s: %v, want a refusal naming it", bad, err)
		}
	}
	own := []string{"docs/changes", "notes"}
	if got := c.LockedStandaloneFolders(own); !reflect.DeepEqual(got, own) {
		t.Errorf("not locked: %q, want the repository's own", got)
	}
	if got := c.LockedStandaloneFolders([]string{"docs/**"}); got != nil {
		t.Errorf("own can't be read: %q, want none", got)
	}
	c.Lock.Merge.Mode = LockLocked
	if got := c.LockedStandaloneFolders(own); !reflect.DeepEqual(got, []string{"docs/changes"}) {
		t.Errorf("locked: %q, want the server's", got)
	}
}
