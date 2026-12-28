package settings

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/config"
)

// A repository's principles get their ids on save (Set and Update), keep
// them on edits, and never get a deleted one again: the next number is
// kept with the blocks, even when every principle is deleted.
func TestPrinciplesNumberedOnSave(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	principle := func(title string) agentrules.Block {
		return agentrules.Block{Title: title, Text: title + " text", Principle: agentrules.Principle{CheckedBy: agentrules.ByReviewer}}
	}
	ids := func(st Settings) []string {
		var out []string
		for _, b := range st.AgentRules {
			out = append(out, b.ID)
		}
		return out
	}
	s := &Store{Base: config.Default()}
	st := good("acme/app", at)
	st.AgentRules = []agentrules.Block{principle("A"), {Title: "Plain", Text: "x"}, principle("B")}
	if err := s.Set(st); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get("acme/app")
	if want := []string{"p1", "", "p2"}; !reflect.DeepEqual(ids(got), want) || got.AgentRules[0].WhenFails != agentrules.Warn {
		t.Fatalf("first save: %v %+v", ids(got), got.AgentRules[0])
	}
	// Update: delete p2, edit p1, add one: p3.
	_, after, err := s.Update("acme/app", func(st *Settings) {
		st.AgentRules = []agentrules.Block{st.AgentRules[0], principle("C")}
		st.AgentRules[0].Text = "edited"
	})
	if err != nil {
		t.Fatal(err)
	}
	got, _ = s.Get("acme/app")
	if want := []string{"p1", "p3"}; !reflect.DeepEqual(ids(got), want) || !reflect.DeepEqual(ids(after), want) {
		t.Fatalf("after update: saved %v, returned %v", ids(got), ids(after))
	}
	// Set from a copy read earlier (p2 still in it) doesn't bring p2 back
	// for a new principle, nor lower the next number.
	stale := good("acme/app", at)
	back := principle("B again")
	back.ID = "p2"
	stale.AgentRules = []agentrules.Block{back}
	if err := s.Set(stale); err != nil {
		t.Fatal(err)
	}
	got, _ = s.Get("acme/app")
	if want := []string{"p4"}; !reflect.DeepEqual(ids(got), want) || got.AgentRulesNext != 5 {
		t.Fatalf("stale save: %v next %d", ids(got), got.AgentRulesNext)
	}
	// Delete them all, add one: still not p1.
	if _, _, err := s.Update("acme/app", func(st *Settings) { st.AgentRules = nil }); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Update("acme/app", func(st *Settings) { st.AgentRules = []agentrules.Block{principle("D")} }); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.Get("acme/app"); !reflect.DeepEqual(ids(got), []string{"p5"}) {
		t.Fatalf("after deleting all: %v", ids(got))
	}
	// Through JSON, ids, the next number and overrides stay.
	got.PrincipleOverrides = []agentrules.Override{{Principle: "server:p1", WhenFails: agentrules.SendBack}}
	b, _ := json.Marshal(got)
	var round Settings
	if err := json.Unmarshal(b, &round); err != nil || !reflect.DeepEqual(round.AgentRules, got.AgentRules) || round.AgentRulesNext != 6 || !reflect.DeepEqual(round.PrincipleOverrides, got.PrincipleOverrides) {
		t.Fatalf("JSON: %+v, %v", round, err)
	}
	// A repository with no principles saves no next number, and an update
	// that changes nothing saves no row.
	s2 := &Store{Base: config.Default()}
	if _, _, err := s2.Update("acme/web", func(*Settings) {}); err != nil {
		t.Fatal(err)
	}
	if _, saved := s2.Get("acme/web"); saved {
		t.Fatal("an update that changes nothing saved a row")
	}
	plain := good("acme/web", at)
	plain.AgentRules = []agentrules.Block{{Title: "Plain", Text: "x"}}
	if err := s2.Set(plain); err != nil {
		t.Fatal(err)
	}
	if got, _ := s2.Get("acme/web"); got.AgentRulesNext != 0 {
		t.Fatalf("no principles, next %d", got.AgentRulesNext)
	}
}

// Old saved rows (no principle fields) read unchanged as plain blocks; a
// saved row with an unknown "when it fails" is kept and reads as Send back.
func TestOldRulesRowsReadUnchanged(t *testing.T) {
	t.Parallel()
	var st Settings
	if err := json.Unmarshal([]byte(`{"repo":"acme/app","agent_rules":[{"title":"T","text":"x"}]}`), &st); err != nil {
		t.Fatal(err)
	}
	st = st.Clean()
	if want := []agentrules.Block{{Title: "T", Text: "x"}}; !reflect.DeepEqual(st.AgentRules, want) || st.AgentRules[0].Fails() != agentrules.Advise {
		t.Fatalf("old row: %+v", st.AgentRules)
	}
	if err := json.Unmarshal([]byte(`{"repo":"acme/app","agent_rules":[{"title":"T","text":"x","checked_by":"reviewer","id":"p1","when_fails":"later"}]}`), &st); err != nil {
		t.Fatal(err)
	}
	if st.AgentRules[0].Fails() != agentrules.SendBack {
		t.Fatalf("unknown when it fails = %q", st.AgentRules[0].Fails())
	}
	if st.checkAgentRules() == nil {
		t.Fatal("an unknown when it fails must not save")
	}
}

// Stricter overrides are checked on save: only for a level above, never
// Advise; a bad one is refused in plain words, Set and Update both.
func TestPrincipleOverridesChecked(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	s := &Store{Base: config.Default()}
	st := good("acme/app", at)
	st.PrincipleOverrides = []agentrules.Override{{Principle: " Server:P1 ", WhenFails: "Block merge"}}
	if err := s.Set(st); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get("acme/app")
	if want := []agentrules.Override{{Principle: "server:p1", WhenFails: agentrules.BlockMerge}}; !reflect.DeepEqual(got.PrincipleOverrides, want) {
		t.Fatalf("saved: %+v", got.PrincipleOverrides)
	}
	if _, _, err := s.Update("acme/app", func(st *Settings) {
		st.PrincipleOverrides = []agentrules.Override{{Principle: "repo:p1", WhenFails: agentrules.SendBack}}
	}); err == nil || !strings.Contains(err.Error(), "isn't from a level above") {
		t.Fatalf("own level: %v", err)
	}
	bad := good("acme/app", at)
	bad.PrincipleOverrides = []agentrules.Override{{Principle: "server:p1", WhenFails: agentrules.Advise}}
	if err := s.Set(bad); err == nil || !strings.Contains(err.Error(), "never stricter") {
		t.Fatalf("advise: %v", err)
	}
}

// AgentRulesLooser lists a removed principle and a removed override, and
// nothing for an added one.
func TestAgentRulesLooser(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	was := good("acme/app", at)
	was.AgentRules = []agentrules.Block{{Title: "Tests", Text: "x", Principle: agentrules.Principle{ID: "p1", CheckedBy: agentrules.ByReviewer, WhenFails: agentrules.BlockMerge}}}
	was.PrincipleOverrides = []agentrules.Override{{Principle: "server:p2", WhenFails: agentrules.SendBack}}
	now := good("acme/app", at)
	got := AgentRulesLooser(was, now)
	want := []string{`Looser: repo:p1 "Tests" is removed.`, "Looser: the stricter override of server:p2 (Send back) is removed."}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
	if got := AgentRulesLooser(now, was); got != nil {
		t.Fatalf("adding: %q", got)
	}
}

// Removing or changing a plain rule is Looser: in the words a move between
// levels uses (RulesNotSentLine); adding one is not.
func TestAgentRulesLooserPlainRule(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	was := good("acme/app", at)
	was.AgentRules = []agentrules.Block{{Title: "Be kind", Text: "x"}, {Title: "Keep it short", Text: "y"}}
	now := good("acme/app", at)
	now.AgentRules = []agentrules.Block{{Title: "Keep it short", Text: "y"}}
	want := []string{RulesNotSentLine("this repository", []string{"Be kind"})}
	if got := RulesPageLooser(was, now, []string{"Be kind"}, nil); !reflect.DeepEqual(got, want) {
		t.Fatalf("removing: got %q, want %q", got, want)
	}
	if got := RulesPageLooser(now, was, nil, nil); got != nil {
		t.Fatalf("adding: %q", got)
	}
	// Editing a rule: the rule as it was is no longer sent, the same line
	// as removing it (as an edit at an organization or project shows).
	edit := good("acme/app", at)
	edit.AgentRules = []agentrules.Block{{Title: "Be gentle", Text: "z"}, {Title: "Keep it short", Text: "y"}}
	if got := RulesPageLooser(was, edit, []string{"Be kind"}, nil); !reflect.DeepEqual(got, want) {
		t.Fatalf("editing: got %q, want %q", got, want)
	}
	if got := RulesNotSentLine("this repository", nil); got != "" {
		t.Fatalf("empty list: %q", got)
	}
	// The older helper (used by undo and setup) is unchanged.
	if got := AgentRulesLooser(was, now); got != nil {
		t.Fatalf("AgentRulesLooser: %q", got)
	}
}

func TestResetKeepsNextPrincipleNumber(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	principle := func(title string) agentrules.Block {
		return agentrules.Block{Title: title, Text: title + " text", Principle: agentrules.Principle{CheckedBy: agentrules.ByReviewer}}
	}
	s := &Store{Base: config.Default()}
	st := good("acme/app", at)
	st.AgentRules = []agentrules.Block{principle("A"), principle("B")}
	if err := s.Set(st); err != nil {
		t.Fatal(err)
	}
	if err := s.Reset("acme/app", at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get("acme/app"); len(got.AgentRules) != 0 {
		t.Fatalf("reset kept principles: %+v", got.AgentRules)
	}
	if _, _, err := s.Update("acme/app", func(st *Settings) { st.AgentRules = []agentrules.Block{principle("C")} }); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get("acme/app")
	if len(got.AgentRules) != 1 || got.AgentRules[0].ID != "p3" {
		t.Fatalf("after reset want p3, got %+v", got.AgentRules)
	}
}

// ReferencesNotSentLine is the one wording for references no longer sent.
func TestReferencesNotSentLine(t *testing.T) {
	t.Parallel()
	if got := ReferencesNotSentLine("this repository", nil); got != "" {
		t.Fatalf("no titles: %q", got)
	}
	got := ReferencesNotSentLine("this repository", []string{"Handbook"})
	if want := `Looser: documents and skills: 1 reference is no longer sent to agents (from this repository): "Handbook".`; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
