package settings

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/mergerule"
)

func TestUsagePresetValues(t *testing.T) {
	want := map[string][3]int{UsageSmall: {2, 10, 1}, UsageMedium: {8, 24, 2}, UsageLarge: {20, 200, 3}}
	for k, w := range want {
		p, ok := UsageByKey(k)
		if !ok || [3]int{p.MaxAgents, p.DailyStarts, p.Reviewers} != w {
			t.Errorf("%s: %+v", k, p)
		}
	}
	if _, ok := UsageByKey(UsageCustom); ok {
		t.Error("custom is no preset")
	}
	// Medium is today's defaults.
	d := config.Default()
	if got := UsageOf(d, DefaultReviewParallel); got != UsageMedium {
		t.Errorf("defaults are %q, want medium", got)
	}
}

func TestUsageChooseChangesOnlyItsSettings(t *testing.T) {
	base := config.Default()
	st := From("o/r", base)
	st.Label = "mine"
	st.ClaimMinutes = 77
	before := st
	small, _ := UsageByKey(UsageSmall)
	small.Choose(&st)
	if st.MaxAgents != 2 || st.DailyStarts != 10 || st.ReviewParallel != 1 {
		t.Errorf("%+v", st)
	}
	st.MaxAgents, st.DailyStarts, st.ReviewParallel = before.MaxAgents, before.DailyStarts, before.ReviewParallel
	if !reflect.DeepEqual(st, before) {
		t.Errorf("changed more than its three settings:\n%+v\n%+v", st, before)
	}
	if err := func() error { s := before; small.Choose(&s); return s.Validate() }(); err != nil {
		t.Errorf("small is not valid: %v", err)
	}
	// The fewest agents follows the most down, so the result stays valid.
	hi := before
	hi.MinAgents = 5
	small.Choose(&hi)
	if hi.MinAgents != 2 || hi.Validate() != nil {
		t.Errorf("min %d, %v", hi.MinAgents, hi.Validate())
	}
}

func TestUsageOfCustom(t *testing.T) {
	cfg := config.Default()
	cfg.Pace.MaxAgents, cfg.Pace.DailyStarts = 2, 10
	if got := UsageOf(cfg, 1); got != UsageSmall {
		t.Errorf("got %q", got)
	}
	if got := UsageOf(cfg, 2); got != UsageCustom {
		t.Errorf("other reviewers: %q", got)
	}
	cfg.Pace.DailyStarts = 11
	if got := UsageOf(cfg, 1); got != UsageCustom {
		t.Errorf("other starts: %q", got)
	}
}

func TestUsageLooser(t *testing.T) {
	small, medium, large := cfgFor(UsageSmall), cfgFor(UsageMedium), cfgFor(UsageLarge)
	if got := UsageLooser(large, 3, small, 1); got != nil {
		t.Errorf("stricter: %q", got)
	}
	got := UsageLooser(small, 1, medium, 2)
	if len(got) != 3 {
		t.Fatalf("small to medium: %q", got)
	}
	for _, l := range got {
		if !strings.HasPrefix(l, "Looser: ") {
			t.Errorf("%q", l)
		}
	}
	if got := UsageLooser(medium, 2, large, 3); len(got) != 3 {
		t.Errorf("medium to large: %q", got)
	}
	if got := UsageLooser(medium, 2, medium, 2); got != nil {
		t.Errorf("same: %q", got)
	}
}

func cfgFor(key string) config.Config {
	p, _ := UsageByKey(key)
	c := config.Default()
	c.Pace.MaxAgents, c.Pace.DailyStarts = p.MaxAgents, p.DailyStarts
	return c
}

func TestUsageLine(t *testing.T) {
	t.Parallel()
	if got := UsageLine(2, 1, 10); got != "2 at once · 1 reviewer · 10 agent starts a day" {
		t.Error(got)
	}
	if got := UsageLine(8, 2, 24); got != "8 at once · 2 reviewers · 24 agent starts a day" {
		t.Error(got)
	}
}

func TestUsageNamesAreLowNormalHigh(t *testing.T) {
	t.Parallel()
	var got []string
	for _, p := range UsagePresets {
		got = append(got, p.Name)
	}
	if !reflect.DeepEqual(got, []string{"Low", "Normal", "High"}) {
		t.Errorf("names %v", got)
	}
}

func TestSetUsage(t *testing.T) {
	t.Parallel()
	st := Settings{MinAgents: 3, MaxAgents: 10, DailyStarts: 24, ReviewParallel: 2}
	// Lowering Most lowers Fewest with it.
	if err := SetUsage(&st, UsageMost, 2, MostInForce{}); err != nil || st.MaxAgents != 2 || st.MinAgents != 2 {
		t.Fatalf("most: %v %+v", err, st)
	}
	// Fewest can't go above Most.
	if err := SetUsage(&st, UsageFewest, 5, MostInForce{}); err == nil || !strings.Contains(err.Error(), "Raise Most first") || st.MinAgents != 2 {
		t.Fatalf("fewest above most: %v %+v", err, st)
	}
	// A Most from a higher level is named, even when the repository's own
	// Most is the same number (#4408).
	if err := SetUsage(&st, UsageFewest, 5, MostInForce{Most: 2, From: "this server"}); err == nil || !strings.Contains(err.Error(), "Most (2 from this server). Pick 2 or less.") || st.MinAgents != 2 {
		t.Fatalf("fewest above the Most in force: %v %+v", err, st)
	}
	for _, c := range []struct {
		key string
		n   int
	}{{UsageMost, 0}, {UsageMost, MaxAgents + 1}, {UsageReviewers, 0}, {UsageReviewers, MaxReviewParallel + 1}, {UsageStarts, 0}, {UsageStarts, MaxDailyStarts + 1}, {"nope", 1}} {
		before := st
		if err := SetUsage(&st, c.key, c.n, MostInForce{}); err == nil || !strings.Contains(err.Error(), "Nothing was saved") || !reflect.DeepEqual(st, before) {
			t.Errorf("%s=%d: %v", c.key, c.n, err)
		}
	}
	if err := SetUsage(&st, UsageReviewers, 4, MostInForce{}); err != nil || st.ReviewParallel != 4 {
		t.Errorf("reviewers: %v", err)
	}
	if err := SetUsage(&st, UsageStarts, 50, MostInForce{}); err != nil || st.DailyStarts != 50 {
		t.Errorf("starts: %v", err)
	}
}

// A Fewest above the Most a project holds is refused, naming the level; the
// repository's own bigger Most doesn't loosen it.
func TestSetUsageFewestChecksMostInForce(t *testing.T) {
	t.Parallel()
	st := Settings{MinAgents: 1, MaxAgents: 10, DailyStarts: 24, ReviewParallel: 2}
	cap := MostInForce{Most: 4, From: "project Core"}
	before := st
	err := SetUsage(&st, UsageFewest, 6, cap)
	if err == nil || !strings.Contains(err.Error(), "Nothing was saved") || !strings.Contains(err.Error(), "Most (4 from project Core)") || !reflect.DeepEqual(st, before) {
		t.Fatalf("fewest above the project's Most: %v %+v", err, st)
	}
	if err := SetUsage(&st, UsageFewest, 4, cap); err != nil || st.MinAgents != 4 {
		t.Fatalf("fewest at the project's Most: %v %+v", err, st)
	}
}

// #1448: a repository the app was just installed on starts on Small; one
// with saved settings keeps them, and doing it again changes nothing.
func TestStartNew(t *testing.T) {
	at := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)
	s := &Store{Base: config.Default()}
	done, err := s.StartNew("acme/new", "Mergepace (new repository)", at)
	if err != nil || !done {
		t.Fatalf("StartNew = %v, %v", done, err)
	}
	st, ok := s.Get("acme/new")
	if !ok || UsageOf(st.Apply(s.Base), st.Reviewers()) != UsageSmall || !st.UpdatedAt.Equal(at) {
		t.Fatalf("saved %+v, %v; want Small", st, ok)
	}
	// Again (a redelivery): nothing changes.
	if done, err := s.StartNew("acme/new", "Mergepace (new repository)", at.Add(time.Hour)); err != nil || done {
		t.Errorf("again: %v, %v", done, err)
	}
	if again, _ := s.Get("acme/new"); !again.UpdatedAt.Equal(at) {
		t.Error("again changed the saved settings")
	}
	// Saved settings are kept, whatever they are.
	if _, _, err := s.Update("acme/old", func(st *Settings) { st.MaxAgents, st.DailyStarts = 9, 50 }); err != nil {
		t.Fatal(err)
	}
	if done, err := s.StartNew("acme/old", "Mergepace (new repository)", at); err != nil || done {
		t.Errorf("saved: %v, %v", done, err)
	}
	if old, _ := s.Get("acme/old"); old.MaxAgents != 9 || old.DailyStarts != 50 {
		t.Errorf("saved settings changed: %+v", old)
	}
	// A repository nothing happens to keeps the defaults (Medium).
	if _, ok := s.Get("acme/quiet"); ok {
		t.Fatal("a repository without an installation got settings")
	}
	if got := UsageOf(s.Config("acme/quiet"), s.For("acme/quiet").Reviewers()); got != UsageMedium {
		t.Errorf("defaults are %q, want medium", got)
	}
}

// Small never loosens anything: on a server whose own defaults are
// smaller, nothing is saved.
// WithWatchOnly is saved with the preset, in one save (#1771).
func TestStartNewWatchOnly(t *testing.T) {
	t.Parallel()
	s := &Store{Base: config.Default()}
	if done, err := s.StartNew("acme/app", StartedBy, time.Now(), WithWatchOnly()); err != nil || !done {
		t.Fatal(done, err)
	}
	if st, _ := s.Get("acme/app"); st.ModeNow() != ModeWatch || UsageOf(s.Config("acme/app"), st.Reviewers()) != NewRepoUsage {
		t.Errorf("saved %+v", st)
	}
}

func TestStartNewNeverLooser(t *testing.T) {
	base := config.Default()
	base.Pace.MaxAgents, base.Pace.MinAgents = 1, 1
	s := &Store{Base: base}
	if done, err := s.StartNew("acme/new", "Mergepace (new repository)", time.Now()); err != nil || done {
		t.Fatalf("StartNew = %v, %v; want nothing saved", done, err)
	}
	if _, ok := s.Get("acme/new"); ok {
		t.Error("settings saved that are looser than the server's")
	}
}

// #1319: a new repository can also start with an approval carrying over;
// without the option, or with saved settings, nothing about it changes.
func TestStartNewCarryOver(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	s := &Store{Base: config.Default()}
	if done, err := s.StartNew("acme/plain", "Mergepace (new repository)", at); err != nil || !done {
		t.Fatalf("plain: %v, %v", done, err)
	}
	if st, _ := s.Get("acme/plain"); st.Apply(s.Base).Merge.CarryOn() {
		t.Error("without the option the repository carries approvals over")
	}
	if done, err := s.StartNew("acme/new", "Mergepace (new repository)", at, WithCarryOver()); err != nil || !done {
		t.Fatalf("new: %v, %v", done, err)
	}
	st, _ := s.Get("acme/new")
	got := st.Apply(s.Base)
	if !got.Merge.CarryOn() || UsageOf(got, st.Reviewers()) != UsageSmall {
		t.Errorf("saved %+v: want carry-over on beside Small", st)
	}
	if got.Merge.MaxPerHour != s.Base.Merge.MaxPerHour || got.Merge.Preset != s.Base.Merge.Preset {
		t.Errorf("the rest of the merge rules changed: %+v", got.Merge)
	}
	// Saved settings (or a redelivery) are kept.
	if _, _, err := s.Update("acme/old", func(st *Settings) { st.MaxAgents = 9 }); err != nil {
		t.Fatal(err)
	}
	if done, _ := s.StartNew("acme/old", "x", at, WithCarryOver()); done {
		t.Error("saved settings were replaced")
	}
	if old, _ := s.Get("acme/old"); old.Merge != nil {
		t.Errorf("saved settings changed: %+v", old.Merge)
	}
	if done, _ := s.StartNew("acme/new", "x", at.Add(time.Hour), WithCarryOver()); done {
		t.Error("again changed it")
	}
	// Not set stays off.
	if s.Config("acme/never").Merge.CarryOn() {
		t.Error("a repository nothing happened to carries approvals over")
	}
}

// #1359: a new repository's merge rules follow the server's, stricter or
// looser, with only its approval carrying over its own; so do rows
// Mergepace started before the marker. Once a person changes the merge
// rules they are the repository's own: a later change on the server never
// reaches them, so none gets looser.
func TestStartNewMergeRulesFollowServer(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	preset := func(name string) mergerule.Policy { p, _ := mergerule.Preset(name); return p }
	s := &Store{Base: config.Default()}
	if done, err := s.StartNew("acme/new", StartedBy, at, WithCarryOver()); err != nil || !done {
		t.Fatalf("start: %v, %v", done, err)
	}
	// Saved before the marker: the whole rules in force then, by Mergepace.
	old := s.Base.Merge
	old.ApprovalCarriesOver = boolPtr(true)
	legacy := From("acme/legacy", s.Base)
	legacy.MinAgents, legacy.MaxAgents, legacy.DailyStarts = 1, 2, 10
	legacy.Merge, legacy.UpdatedBy, legacy.UpdatedAt = &old, StartedBy, at
	person := legacy
	person.Repo, person.UpdatedBy = "acme/person", "octo"
	if n, _ := s.Restore([]Settings{legacy, person}); n != 2 {
		t.Fatalf("restored %d rows, want 2", n)
	}
	was := s.Base.Merge.Preset
	for _, name := range []string{"people_approve", "tests_pass"} { // stricter, then looser
		s.Base.Merge = preset(name)
		for _, repo := range []string{"acme/new", "acme/legacy"} {
			got := s.Config(repo).Merge
			if got.Preset != name || !got.CarryOn() {
				t.Errorf("%s after %s on the server: preset %q, carry-over %v", repo, name, got.Preset, got.CarryOn())
			}
			if row, _ := s.Get(repo); row.Merge == nil || row.Merge.Preset != name {
				t.Errorf("%s: the page would show other rules than those in force: %+v", repo, row.Merge)
			}
		}
		if got := s.Config("acme/person").Merge.Preset; got != was {
			t.Errorf("a person's merge rules changed with the server's to %q", got)
		}
	}
	// A save of something else, or of the carry-over alone, keeps following.
	if _, _, err := s.Update("acme/new", func(st *Settings) { st.MaxAgents, st.UpdatedBy = 1, "octo" }); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Update("acme/legacy", func(st *Settings) {
		m := *st.Merge
		m.ApprovalCarriesOver = boolPtr(false)
		st.Merge, st.UpdatedBy = &m, "octo"
	}); err != nil {
		t.Fatal(err)
	}
	s.Base.Merge = preset("people_approve")
	if got := s.Config("acme/new").Merge; got.Preset != "people_approve" || !got.CarryOn() {
		t.Errorf("after another save: preset %q, carry-over %v", got.Preset, got.CarryOn())
	}
	if got := s.Config("acme/legacy").Merge; got.Preset != "people_approve" || got.CarryOn() {
		t.Errorf("after turning carry-over off: preset %q, carry-over %v", got.Preset, got.CarryOn())
	}
	// A person changes the merge rules: they are its own from then on.
	if _, _, err := s.Update("acme/new", func(st *Settings) {
		p := preset("small_changes")
		p.ApprovalCarriesOver = st.Merge.ApprovalCarriesOver
		st.Merge, st.UpdatedBy = &p, "octo"
	}); err != nil {
		t.Fatal(err)
	}
	s.Base.Merge = preset("tests_pass")
	if got := s.Config("acme/new").Merge; got.Preset != "small_changes" || !got.CarryOn() {
		t.Errorf("a person's merge rules: preset %q, carry-over %v", got.Preset, got.CarryOn())
	}
	if row, _ := s.Get("acme/new"); row.FollowsMerge() {
		t.Error("still follows the server's after a person changed the rules")
	}
}
