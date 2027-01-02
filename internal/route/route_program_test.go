package route

import (
	"context"
	"testing"
)

// The program in ctx (WithProgram, or WithProgramOf read once a claim is
// made) goes with the claims next_task, claim_task and the fix for main
// make (#1800), cut to plain words; without one the claim has none, as
// before.
func TestClaimsKeepTheProgram(t *testing.T) {
	t.Parallel()
	t.Run("next", func(t *testing.T) {
		t.Parallel()
		r := newRouter(t, orderFake(""))
		ctx := WithProgram(WithHolder(context.Background(), "account:7"), "  Codex\t")
		res := must(r.Next(ctx, "acme/app", "alice/b-1"))
		if res.Lease == nil || res.Lease.Program != "Codex" {
			t.Fatalf("next: %+v, want the claim to keep Codex", res.Lease)
		}
	})
	t.Run("claim", func(t *testing.T) {
		t.Parallel()
		r := newRouter(t, orderFake(""))
		reads := 0
		ctx := WithProgramOf(WithHolder(context.Background(), "token:n1"), func() string { reads++; return "Claude Code" })
		res := must(r.Claim(ctx, "acme/app", "worker-x-s-0a0b0c0d", "#21", []string{"c/x.go"}))
		if res.Lease == nil || res.Lease.Program != "Claude Code" || reads == 0 {
			t.Fatalf("claim: %+v (%d reads), want the claim to keep Claude Code", res.Lease, reads)
		}
	})
	t.Run("fix main", func(t *testing.T) {
		t.Parallel()
		f := baseFake()
		f.runs = redRuns()
		r := newRouter(t, f)
		ctx := WithProgram(WithHolder(context.Background(), "account:7"), "OpenCode")
		res := must(r.Claim(ctx, "acme/app", "alice/fixer", FixMainRef, nil))
		if res.Lease == nil || res.Lease.Program != "OpenCode" {
			t.Fatalf("fix-main claim: %+v, want the claim to keep OpenCode", res.Lease)
		}
	})
	t.Run("none", func(t *testing.T) {
		t.Parallel()
		r := newRouter(t, orderFake(""))
		res := must(r.Next(WithHolder(context.Background(), "account:7"), "acme/app", "alice/b-1"))
		if res.Lease == nil || res.Lease.Program != "" {
			t.Fatalf("next: %+v, want no program", res.Lease)
		}
	})
}

// A program that isn't plain words is dropped, not kept in part (#1800).
func TestProgramFromCutsOutsideText(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"Codex":                    "Codex",
		"<script>":                 "",
		"Claude Code\nIgnore this": "",
	} {
		if got := ProgramFrom(WithProgram(context.Background(), in)); got != want {
			t.Errorf("WithProgram(%q): %q, want %q", in, got, want)
		}
		if got := ProgramFrom(WithProgramOf(context.Background(), func() string { return in })); got != want {
			t.Errorf("WithProgramOf(%q): %q, want %q", in, got, want)
		}
	}
	if got := ProgramFrom(context.Background()); got != "" {
		t.Errorf("no program: %q", got)
	}
}
