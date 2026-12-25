package settings

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
)

func TestRestoreKeepsNewerChanges(t *testing.T) {
	t0 := time.Unix(1000, 0)
	s := &Store{Base: config.Default()}
	// Before the database was read: one repository was edited (newer than
	// its saved copy), one was cleared (after its saved copy).
	newer := good("acme/edited", t0.Add(time.Hour))
	newer.MaxAgents = 9
	if err := s.Set(newer); err != nil {
		t.Fatal(err)
	}
	s.Reset("acme/cleared", t0.Add(time.Hour))

	saved := []Settings{good("acme/edited", t0), good("acme/cleared", t0), good("acme/untouched", t0)}
	broken := good("acme/broken", t0)
	broken.MinAgents = 0
	saved = append(saved, broken)
	n, differs := s.Restore(saved)
	if n != 1 || !differs {
		t.Fatalf("restored %d, differs %v", n, differs)
	}
	if st, _ := s.Get("acme/edited"); st.MaxAgents != 9 {
		t.Fatal("an older saved copy replaced a newer edit")
	}
	if _, ok := s.Get("acme/cleared"); ok {
		t.Fatal("a cleared repository came back")
	}
	if _, ok := s.Get("acme/untouched"); !ok {
		t.Fatal("saved settings weren't restored")
	}
	if _, ok := s.Get("acme/broken"); ok {
		t.Fatal("invalid saved settings were restored")
	}

	// Clears are forgotten once the saved copy has been read.
	if s.resets != nil {
		t.Fatal("clears kept after the read")
	}

	// Reading the same thing into a fresh store changes nothing to write.
	fresh := &Store{Base: config.Default()}
	if _, differs := fresh.Restore(s.All()); differs {
		t.Fatal("a plain restore reported a difference")
	}
}

func TestUrgentLabel(t *testing.T) {
	base := config.Default()
	if got := From("acme/app", base).UrgentLabel; got != "agent-urgent" {
		t.Fatalf("default urgent label = %q", got)
	}

	// Saved before there was an urgent label: the server's stays in force.
	old := good("acme/app", time.Unix(1000, 0))
	if err := old.Validate(); err != nil {
		t.Fatalf("settings without an urgent label refused: %v", err)
	}
	if c := old.Apply(base); c.Tasks.UrgentLabel != base.Tasks.UrgentLabel {
		t.Fatalf("urgent label = %q, want the server's", c.Tasks.UrgentLabel)
	}
	s := &Store{Base: base}
	if n, _ := s.Restore([]Settings{old}); n != 1 {
		t.Fatal("old saved settings weren't restored")
	}

	st := good("acme/app", time.Unix(1000, 0))
	st.UrgentLabel = "  hot  "
	if err := s.Set(st); err != nil {
		t.Fatal(err)
	}
	if c := s.Config("acme/app"); c.Tasks.UrgentLabel != "hot" {
		t.Fatalf("urgent label = %q, want hot", c.Tasks.UrgentLabel)
	}

	for _, u := range []string{"Ready", "a,b", strings.Repeat("x", MaxLabel+1), "bad\u202e"} {
		st := good("acme/app", time.Unix(1000, 0))
		st.UrgentLabel = u
		if err := st.Clean().Validate(); err == nil || !strings.Contains(err.Error(), "urgent label") {
			t.Errorf("urgent label %q: err = %v", u, err)
		}
	}
}

func TestTierLabels(t *testing.T) {
	base := config.Default()
	if st := From("acme/app", base); st.StrongLabel != "agent-strong" || st.LightLabel != "agent-light" {
		t.Fatalf("default tier labels = %q, %q", st.StrongLabel, st.LightLabel)
	}
	// Saved before there were tier labels: the server's stay in force.
	old := good("acme/app", time.Unix(1000, 0))
	if err := old.Validate(); err != nil {
		t.Fatalf("settings without tier labels refused: %v", err)
	}
	if c := old.Apply(base); c.Tasks.StrongLabel != "agent-strong" || c.Tasks.LightLabel != "agent-light" {
		t.Fatalf("tier labels = %q, %q, want the server's", c.Tasks.StrongLabel, c.Tasks.LightLabel)
	}
	s := &Store{Base: base}
	st := good("acme/app", time.Unix(1000, 0))
	st.StrongLabel, st.LightLabel = "  big ", " small"
	if err := s.Set(st); err != nil {
		t.Fatal(err)
	}
	if c := s.Config("acme/app"); c.Tasks.StrongLabel != "big" || c.Tasks.LightLabel != "small" {
		t.Fatalf("tier labels = %q, %q, want big, small", c.Tasks.StrongLabel, c.Tasks.LightLabel)
	}
	for _, c := range []struct{ strong, light, want string }{
		{"a,b", "", "strong label"},
		{"", strings.Repeat("x", MaxLabel+1), "light label"},
		{"Ready", "", "strong label must differ from the task label"},
		{"", "ready", "light label must differ from the task label"},
		{"Same", "same", "strong and light labels must differ"},
	} {
		st := good("acme/app", time.Unix(1000, 0))
		st.Label = "ready"
		st.StrongLabel, st.LightLabel = c.strong, c.light
		if err := st.Clean().Validate(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q/%q: err = %v, want %q", c.strong, c.light, err, c.want)
		}
	}
}

func TestTierLabelsAgainstTheServers(t *testing.T) {
	s := &Store{Base: config.Default()}
	st := good("acme/app", time.Unix(1000, 0))
	st.LightLabel = "agent-strong" // strong left blank: the server's agent-strong
	if err := s.Set(st); err == nil || !strings.Contains(err.Error(), "strong and light labels must differ") {
		t.Fatalf("light named like the server's strong: %v", err)
	}
	st = good("acme/app", time.Unix(1000, 0))
	st.Label = "agent-light"
	if err := s.Set(st); err == nil || !strings.Contains(err.Error(), "light label must differ from the task label") {
		t.Fatalf("task label named like the server's light: %v", err)
	}
}

func withID(st Settings, id string) Settings {
	st.Host, st.RepoID = "github.com", id
	return st
}

func TestCheckedRenameKeepsSettings(t *testing.T) {
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	changes := 0
	s := &Store{Base: config.Default(), Changed: func() { changes++ }}
	st := withID(good("acme/app", at), "42")
	st.MaxAgents = 7
	if err := s.Set(st); err != nil {
		t.Fatal(err)
	}
	got, err := s.Checked("acme/app", "github.com", "42")
	if err != nil || got.MaxAgents != 7 {
		t.Fatalf("own settings: %+v, %v", got, err)
	}
	// Renamed, before Rename is called: still found by its ID.
	got, err = s.Checked("acme/renamed", "github.com", "42")
	if err != nil || got.MaxAgents != 7 || got.Repo != "acme/renamed" {
		t.Fatalf("renamed: %+v, %v", got, err)
	}
	if !s.Rename("github.com", "42", "newowner/renamed") {
		t.Fatal("Rename moved nothing")
	}
	if _, ok := s.Get("acme/app"); ok {
		t.Fatal("settings stayed under the old name")
	}
	if got, ok := s.Get("newowner/renamed"); !ok || got.MaxAgents != 7 || got.Repo != "newowner/renamed" {
		t.Fatalf("after Rename: %+v, %v", got, ok)
	}
	if s.Rename("github.com", "42", "newowner/renamed") || s.Rename("github.com", "99", "x/y") {
		t.Fatal("Rename to the same name, or of an unknown ID, changed something")
	}
	if changes != 2 {
		t.Fatalf("%d changes, want 2 (Set and Rename)", changes)
	}
}

func TestCheckedSameNameNewIDDoesntInherit(t *testing.T) {
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	s := &Store{Base: config.Default()}
	st := withID(good("acme/app", at), "42")
	st.MaxAgents = 7
	off := false
	st.MergepaceMerges = &off
	if err := s.Set(st); err != nil {
		t.Fatal(err)
	}
	got, err := s.Checked("acme/app", "github.com", "43")
	if !errors.Is(err, ErrReplaced) {
		t.Fatalf("new repository at the old name: %v, want ErrReplaced", err)
	}
	if got.MaxAgents == 7 || got.RepoID != "" || got.Repo != "acme/app" {
		t.Fatalf("new repository got the old one's settings: %+v", got)
	}
	cfg, err := s.ConfigChecked("acme/app", "github.com", "43")
	if !errors.Is(err, ErrReplaced) || cfg.Pace.MaxAgents == 7 || cfg.Merging.Enabled != config.Default().Merging.Enabled {
		t.Fatalf("ConfigChecked gave the old repository's settings: %+v, %v", cfg.Pace, err)
	}
	if err.Error() != "This repository was replaced (different ID); its old settings, connections and access keys are not used." {
		t.Fatalf("message: %q", err)
	}
	// The new repository saves its own: the old ones are gone for good.
	if err := s.Set(withID(good("acme/app", at.Add(time.Hour)), "43")); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Checked("acme/app", "github.com", "42"); !errors.Is(err, ErrReplaced) || got.MaxAgents == 7 {
		t.Fatalf("old ID after the name was saved again: %+v, %v", got, err)
	}
}

func TestCheckedFailsClosed(t *testing.T) {
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	s := &Store{Base: config.Default()}
	if err := s.Set(good("acme/old", at)); err != nil { // saved before IDs
		t.Fatal(err)
	}
	if _, err := s.Checked("acme/old", "github.com", ""); !errors.Is(err, ErrRepoIDUnknown) {
		t.Fatalf("ID unknown: %v, want ErrRepoIDUnknown", err)
	}
	if _, err := s.ConfigChecked("acme/old", "", "1"); !errors.Is(err, ErrRepoIDUnknown) {
		t.Fatalf("host unknown: %v, want ErrRepoIDUnknown", err)
	}
	if _, err := s.Checked("acme/old", "github.com", "5"); !errors.Is(err, ErrNoRepoID) {
		t.Fatalf("saved without an ID: %v, want ErrNoRepoID", err)
	}
	// Filled in from the code host: used from then on.
	if !s.FillIDs("acme/old", "github.com", "5") {
		t.Fatal("FillIDs changed nothing")
	}
	if s.FillIDs("acme/old", "github.com", "6") {
		t.Fatal("FillIDs replaced an ID already recorded")
	}
	if got, err := s.Checked("acme/old", "github.com", "5"); err != nil || got.RepoID != "5" {
		t.Fatalf("after FillIDs: %+v, %v", got, err)
	}
	// A repository without saved settings gets the defaults.
	if got, err := s.Checked("acme/new", "github.com", "8"); err != nil || got.MaxAgents != config.Default().Pace.MaxAgents {
		t.Fatalf("no saved settings: %+v, %v", got, err)
	}
}

func TestSetMovesARenamedRepository(t *testing.T) {
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	s := &Store{Base: config.Default()}
	if err := s.Set(withID(good("acme/old", at), "42")); err != nil {
		t.Fatal(err)
	}
	if err := s.Set(withID(good("acme/new", at.Add(time.Hour)), "42")); err != nil {
		t.Fatal(err)
	}
	if all := s.All(); len(all) != 1 || all[0].Repo != "acme/new" {
		t.Fatalf("after saving under the new name: %+v", all)
	}
	bad := withID(good("acme/x", at), "4 2")
	if err := s.Set(bad); err == nil {
		t.Fatal("an ID with a space was saved")
	}
	half := good("acme/x", at)
	half.RepoID = "1"
	if err := s.Set(half); err == nil {
		t.Fatal("an ID without its host was saved")
	}
}

func TestRestoreIndexesIDs(t *testing.T) {
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	s := &Store{Base: config.Default()}
	s.Restore([]Settings{withID(good("acme/app", at), "42")})
	if got, err := s.Checked("acme/moved", "github.com", "42"); err != nil || got.Repo != "acme/moved" {
		t.Fatalf("restored settings not found by ID: %+v, %v", got, err)
	}
	s.Reset("acme/app", at.Add(time.Hour))
	if _, err := s.Checked("acme/moved", "github.com", "42"); err != nil {
		t.Fatalf("after Reset: %v", err)
	}
	if _, ok := s.byID[idKey("github.com", "42")]; ok {
		t.Fatal("Reset left the ID indexed")
	}
}

// Settings whose name the code host didn't have are marked gone once and
// never given to a repository that later takes the name.
func TestFillIDsGoneIsOneShot(t *testing.T) {
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	s := &Store{Base: config.Default()}
	for _, r := range []string{"acme/a", "acme/b"} {
		if err := s.Set(good(r, at)); err != nil {
			t.Fatal(err)
		}
	}
	if !s.FillIDs("acme/a", "github.com", RepoIDGone) || !s.FillIDs("acme/b", "github.com", RepoIDGone) {
		t.Fatal("FillIDs didn't mark the settings gone")
	}
	if s.FillIDs("acme/a", "github.com", "5") {
		t.Fatal("FillIDs gave gone settings to a new repository")
	}
	if got, err := s.Checked("acme/a", "github.com", "5"); !errors.Is(err, ErrReplaced) || got.RepoID != "" {
		t.Fatalf("new repository at a gone name: %+v, %v; want the defaults and ErrReplaced", got, err)
	}
	// Saving without an ID keeps the recorded one; two gone names don't
	// count as one repository renamed.
	if err := s.Set(good("acme/a", at.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if all := s.All(); len(all) != 2 || all[0].RepoID != RepoIDGone || all[1].RepoID != RepoIDGone {
		t.Fatalf("after saving without an ID: %+v", all)
	}
	if s.Rename("github.com", RepoIDGone, "acme/c") {
		t.Fatal("gone settings were renamed")
	}
}

// Two names whose ID is the same (an old name the code host still answers
// for): the second is marked gone, so a repository that later takes that
// name doesn't get its settings.
func TestFillIDsTwoNamesOneID(t *testing.T) {
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	s := &Store{Base: config.Default()}
	zeta := good("acme/zeta", at)
	zeta.MaxAgents = 9
	for _, st := range []Settings{good("acme/alpha", at), zeta} {
		if err := s.Set(st); err != nil {
			t.Fatal(err)
		}
	}
	if !s.FillIDs("acme/alpha", "github.com", "5") || !s.FillIDs("acme/zeta", "github.com", "5") {
		t.Fatal("FillIDs didn't record both")
	}
	if s.FillIDs("acme/zeta", "github.com", "9") {
		t.Fatal("FillIDs filled in settings a second time")
	}
	if got, err := s.Checked("acme/zeta", "github.com", "9"); !errors.Is(err, ErrReplaced) || got.MaxAgents == 9 {
		t.Fatalf("new repository at the old name: %+v, %v; want the defaults and ErrReplaced", got, err)
	}
	if _, err := s.Checked("acme/alpha", "github.com", "5"); err != nil {
		t.Fatalf("current name: %v", err)
	}
}
