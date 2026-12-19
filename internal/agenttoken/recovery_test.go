package agenttoken

import (
	"errors"
	"testing"
	"time"
)

// A recovery start key: made only for a repository with its ID, passes
// Check, allows start_info and recovery_answer and nothing else, and ends
// after RecoveryLifetime. The recovery role is never a worker's or CI
// job's, and a key that claims it on another parent is malformed.
func TestRecoveryStartKey(t *testing.T) {
	t.Parallel()
	s, err := NewSigner("0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	r := Repo{Name: "acme/app", Host: "github", ID: "42"}
	tok, c, err := s.MakeRecoveryStart(r, "l-1", "s-1", now)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Check(tok, now.Add(time.Minute))
	if err != nil || !got.Recovery() || got.Role != RoleRecovery || got.By != "" || got.Start != "s-1" || got.Repo != "acme/app" {
		t.Fatalf("%+v %v", got, err)
	}
	if !c.noWorker() {
		t.Fatal("a recovery key needs no worker key")
	}
	for tool, want := range map[string]bool{
		"start_info": true, "recovery_answer": true,
		"next_task": false, "claim_task": false, "approve_pr": false, "can_merge": false, "report_checks": false,
		"release_claim": false, "pause_everything": false, "add_task": false, "repo_status": false, "": false,
	} {
		if got.AllowsTool(tool) != want {
			t.Errorf("AllowsTool(%q) = %v", tool, !want)
		}
	}
	if _, err := s.Check(tok, now.Add(RecoveryLifetime)); !errors.Is(err, ErrExpired) {
		t.Fatalf("lasted past its lifetime: %v", err)
	}
	for _, bad := range []Repo{{Name: "acme/app"}, {Name: "acme/app", Host: "github"}, {}} {
		if _, _, err := s.MakeRecoveryStart(bad, "l-1", "s-1", now); !errors.Is(err, ErrRecoveryStart) {
			t.Fatalf("made for %+v: %v", bad, err)
		}
	}
	if _, _, err := s.MakeRecoveryStart(r, "", "s-1", now); err == nil {
		t.Fatal("made with no connection")
	}
	if ValidRole(RoleRecovery) {
		t.Fatal("recovery is a worker role")
	}
	if _, _, err := s.MakeWorkerFor([]Repo{r}, RoleRecovery, "a", 1, now); err == nil {
		t.Fatal("a worker key made in the recovery role")
	}
	if _, _, err := s.MakeCIStart(r, "l-1", "s-1", RoleRecovery, "", now); err == nil {
		t.Fatal("a CI key made in the recovery role")
	}
	// Forged mixes never pass Check, signed or not.
	for name, mut := range map[string]func(*Claims){
		"recovery role, other parent": func(c *Claims) { c.Parent = CIParentPrefix + "l-1" },
		"recovery parent, other role": func(c *Claims) { c.Role = RoleBuilder },
		"recovery key with a maker":   func(c *Claims) { c.By, c.ID = "someone", 7 },
	} {
		cc := c
		mut(&cc)
		tok, _, err := s.seal(cc)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Check(tok, now); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v", name, err)
		}
		if cc.AllowsTool("next_task") {
			t.Errorf("%s: allows next_task", name)
		}
	}
	// Other keys keep every tool.
	_, b, _ := s.MakeFor(r, "a", 1, false, now)
	if !b.AllowsTool("next_task") || !b.AllowsTool("recovery_answer") {
		t.Fatal("an access key lost a tool")
	}
}
