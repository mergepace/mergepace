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

// A repository's own rules for agents: kept through JSON (no migration),
// cleaned, refused over the limits on save in plain words naming the
// repository, and a saved row over them is kept rather than dropped.
func TestRepositoryAgentRules(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	st := good("acme/app", at)
	st.AgentRules = []agentrules.Block{{Title: " Tests first ", Text: "Every change ships with its tests.\r\n"}}
	st = st.Clean()
	if want := []agentrules.Block{{Title: "Tests first", Text: "Every change ships with its tests."}}; !reflect.DeepEqual(st.AgentRules, want) {
		t.Fatalf("cleaned: %+v", st.AgentRules)
	}
	if err := st.Validate(); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(st)
	var back Settings
	if err := json.Unmarshal(b, &back); err != nil || !reflect.DeepEqual(back.AgentRules, st.AgentRules) {
		t.Fatalf("JSON: %+v, %v", back.AgentRules, err)
	}
	if b, _ := json.Marshal(good("acme/app", at)); strings.Contains(string(b), "agent_rules") {
		t.Fatalf("no rules should leave the field out: %s", b)
	}

	long := strings.Repeat("x", 1990)
	over := good("acme/app", at)
	over.AgentRules = []agentrules.Block{{Title: "A", Text: long}, {Title: "B", Text: long}, {Title: "C", Text: long}}
	err := over.Validate()
	if err == nil || !strings.Contains(err.Error(), "House rules at acme/app would be 5,973 characters; the most is 4,000") {
		t.Fatalf("over the limit: %v", err)
	}
	if err := over.validSaved(); err != nil {
		t.Fatalf("a saved row over the limit must be kept: %v", err)
	}
}

// A repository that already has a saved row still refuses a save that puts
// its rules over the limits (Set and Update), while rules left as saved
// stay.
func TestSavedRepositoryRefusesRulesOverTheLimits(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	long := strings.Repeat("x", 1990)
	over := []agentrules.Block{{Title: "A", Text: long}, {Title: "B", Text: long}, {Title: "C", Text: long}}
	twelve := make([]agentrules.Block, 12)
	for i := range twelve {
		twelve[i] = agentrules.Block{Title: "T", Text: "t"}
	}
	for name, save := range map[string]func(s *Store, blocks []agentrules.Block) error{
		"Set": func(s *Store, blocks []agentrules.Block) error {
			st := good("acme/app", at)
			st.AgentRules = blocks
			return s.Set(st)
		},
		"Update": func(s *Store, blocks []agentrules.Block) error {
			_, _, err := s.Update("acme/app", func(st *Settings) { st.AgentRules = blocks })
			return err
		},
	} {
		s := &Store{Base: config.Default()}
		if err := s.Set(good("acme/app", at)); err != nil {
			t.Fatal(err)
		}
		if err := save(s, over); err == nil || !strings.Contains(err.Error(), "House rules at acme/app would be 5,973 characters; the most is 4,000") {
			t.Errorf("%s over the characters: %v", name, err)
		}
		if err := save(s, twelve); err == nil || !strings.Contains(err.Error(), "have 12 blocks; the most is 10") {
			t.Errorf("%s over the blocks: %v", name, err)
		}
		if st, _ := s.Get("acme/app"); len(st.AgentRules) != 0 {
			t.Errorf("%s: a refused save kept %d rules", name, len(st.AgentRules))
		}
		fine := []agentrules.Block{{Title: "Tests first", Text: "Ship tests."}}
		if err := save(s, fine); err != nil {
			t.Errorf("%s within the limits: %v", name, err)
		}
	}
}
