package lease

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A claim keeps the program its agent runs and the machine it runs on
// (#1800): from the grant, through a renewal and a restart of the lease
// file, and a take-over keeps the new agent's, not the old one's. Neither is
// in the claim's JSON.
func TestClaimKeepsProgram(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "leases.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	l, err := s.GrantReserved("acme/app", "alice/b-1", By{Holder: "account:7", Program: "Codex", Machine: "build-1"}, "#12", []string{"a.go"}, time.Hour, now, nil, nil)
	if err != nil || l.Program != "Codex" || l.Machine != "build-1" {
		t.Fatalf("granted %+v, %v: want the program and machine kept", l, err)
	}
	if b, _ := json.Marshal(l); strings.Contains(string(b), "Codex") || strings.Contains(string(b), "build-1") {
		t.Errorf("the claim's JSON names its program or machine: %s", b)
	}
	if nl, err := s.RenewBy(l.ID, "account:7", time.Hour, now.Add(time.Minute)); err != nil || nl.Program != "Codex" || nl.Machine != "build-1" {
		t.Errorf("renewed %+v, %v: want the program kept", nl, err)
	}
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := again.Get(l.ID, now.Add(2*time.Minute)); !ok || got.Program != "Codex" || got.Machine != "build-1" {
		t.Errorf("after a restart: %+v, %v: want the program and machine kept", got, ok)
	}
	nl, err := s.TakeOverReserved([]string{l.ID}, "acme/app", "alice/b-2", By{Holder: "account:7", Program: "Claude Code"}, "#12", []string{"a.go"}, time.Hour, 0, now.Add(3*time.Minute), nil, nil)
	if err != nil || nl.Program != "Claude Code" || nl.Machine != "" {
		t.Errorf("taken over %+v, %v: want the new agent's program and no machine", nl, err)
	}
}

// The program and machine are only shown: two claims that differ only in
// them are the same to whoever holds them (#1800).
func TestProgramDecidesNothing(t *testing.T) {
	t.Parallel()
	a := Lease{Agent: "alice/b-1", Holder: "account:7", Program: "Codex"}
	b := a
	b.Program, b.Machine = "Something else", "build-1"
	for _, h := range []string{"account:7", "account:8", ""} {
		if a.MayBeHeldBy(h) != b.MayBeHeldBy(h) {
			t.Errorf("MayBeHeldBy(%q) differs by program", h)
		}
	}
	if a.HeldByPerson(7, "alice") != b.HeldByPerson(7, "alice") || a.HeldByPerson(8, "bob") != b.HeldByPerson(8, "bob") {
		t.Error("HeldByPerson differs by program")
	}
}
