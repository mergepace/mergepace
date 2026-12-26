package alreadydone

import (
	"errors"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)

func pending() Claim {
	return Claim{Repo: "acme/app", Task: "#64", Agent: "octo/builder-a", StartID: "s-00000000a1",
		Why: "login already refuses bad tokens", Proof: []string{"internal/auth/login_test.go", "#12"}, At: t0, State: Pending}
}

// A give-back without a why or without proof is refused in plain words,
// and so is one whose words aren't one line of plain text.
func TestProofProblem(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", MaxLine+1)
	many := make([]string, MaxProof+1)
	for i := range many {
		many[i] = "a_test.go"
	}
	cases := []struct {
		name, why string
		proof     []string
		want      string
	}{
		{"fine", "done by #12", []string{" internal/a_test.go ", ""}, ""},
		{"no why", " ", []string{"a_test.go"}, "needs why"},
		{"long why", long, []string{"a_test.go"}, "one line of plain text"},
		{"two lines", "a\nb", []string{"a_test.go"}, "one line of plain text"},
		{"no proof", "done", nil, "needs proof"},
		{"blank proof", "done", []string{"  "}, "needs proof"},
		{"too much proof", "done", many, "at most 10 proof items"},
		{"hidden text", "done", []string{"a\u200btest.go"}, "each proof item"},
	}
	for _, c := range cases {
		got := ProofProblem(c.why, c.proof)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: ProofProblem = %q, want %q", c.name, got, c.want)
		}
		if got != "" && !strings.Contains(got, "Your claim is kept") {
			t.Errorf("%s: %q doesn't say the claim is kept", c.name, got)
		}
	}
}

// The agent that said the task is done, or its run, can never confirm it,
// and an unnamed one counts as the same (fail closed).
func TestJudgeSameAgent(t *testing.T) {
	t.Parallel()
	for name, v := range map[string]Verdict{
		"same agent":     {Agent: "OCTO/builder-a", StartID: "s-00000000b2", Done: true, Reason: "it holds"},
		"same run":       {Agent: "octo/reviewer-b", StartID: "s-00000000A1", Done: true, Reason: "it holds"},
		"unnamed agent":  {Agent: " ", StartID: "s-00000000b2", Done: true, Reason: "it holds"},
		"same, not done": {Agent: "octo/builder-a", Done: false, Reason: "missing"},
	} {
		got, err := Judge(pending(), v, t0.Add(time.Hour))
		if !errors.Is(err, ErrSameAgent) || got.State != Pending {
			t.Errorf("%s: Judge = %v, %v; want ErrSameAgent and still pending", name, got.State, err)
		}
	}
}

// Another agent's verdict decides: done or not done, with its reason;
// a decided or stale claim and a reason that isn't one line are refused.
func TestJudge(t *testing.T) {
	t.Parallel()
	v := Verdict{Agent: "octo/reviewer-b", StartID: "s-00000000b2", Done: true, Reason: " login_test covers it "}
	got, err := Judge(pending(), v, t0.Add(time.Hour))
	if err != nil || got.State != Done || got.Verdict != "login_test covers it" || got.Reviewer != "octo/reviewer-b" || !got.DecidedAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("Judge done = %+v, %v", got, err)
	}
	v.Done, v.Reason = false, "the error page isn't there"
	if got, err := Judge(pending(), v, t0.Add(time.Hour)); err != nil || got.State != NotDone {
		t.Fatalf("Judge not done = %+v, %v", got, err)
	}
	if _, err := Judge(got, v, t0.Add(time.Hour)); !errors.Is(err, ErrNotPending) {
		t.Errorf("Judge on a decided claim: %v, want ErrNotPending", err)
	}
	if _, err := Judge(pending(), v, t0.Add(Keep)); !errors.Is(err, ErrNotPending) {
		t.Errorf("Judge on a claim past Keep: %v, want ErrNotPending", err)
	}
	v.Reason = ""
	if got, err := Judge(pending(), v, t0.Add(time.Hour)); !errors.Is(err, ErrBadReason) || got.State != Pending {
		t.Errorf("Judge without a reason = %v, %v; want refused", got.State, err)
	}
}

// A pending or confirmed claim holds its task until Keep; a refused one
// holds nothing, keeps its reason and refuses another already_done.
func TestHoldsAndAgain(t *testing.T) {
	t.Parallel()
	c := pending()
	if !c.Holds(t0.Add(PendingWait-time.Minute)) || c.Holds(t0.Add(PendingWait)) || c.Lapsed(t0.Add(PendingWait-time.Minute)) {
		t.Error("a pending claim holds its task until PendingWait only")
	}
	if !c.BackAt().Equal(t0.Add(PendingWait)) {
		t.Errorf("BackAt = %v", c.BackAt())
	}
	if p := AgainProblem(c, true, t0.Add(time.Hour)); !strings.Contains(p, "already waits for a reviewer") {
		t.Errorf("AgainProblem while pending = %q", p)
	}
	// No verdict in time: not confirmed, the task goes back, a late
	// verdict is refused, and so is another already_done while kept.
	late := t0.Add(PendingWait)
	if !c.Lapsed(late) || c.Lapsed(t0.Add(Keep)) {
		t.Error("a pending claim lapses at PendingWait, until Keep")
	}
	if _, err := Judge(c, Verdict{Agent: "octo/reviewer-1", Done: true, Reason: "yes"}, late); !errors.Is(err, ErrNotPending) {
		t.Errorf("Judge after PendingWait: %v, want ErrNotPending", err)
	}
	if p := AgainProblem(c, true, late); !strings.Contains(p, "no reviewer could check it in time") {
		t.Errorf("AgainProblem after it lapsed = %q", p)
	}
	if p := AgainProblem(c, true, t0.Add(Keep)); p != "" {
		t.Errorf("AgainProblem past Keep = %q, want none", p)
	}
	done := c
	done.State = Done
	if !done.Holds(late) || done.Holds(t0.Add(Keep)) || done.Lapsed(late) {
		t.Error("a confirmed claim holds its task until Keep")
	}
	c.State, c.Verdict = NotDone, "the page is missing"
	if c.Holds(t0.Add(time.Hour)) {
		t.Error("a refused claim holds its task")
	}
	if p := AgainProblem(c, true, t0.Add(time.Hour)); !strings.Contains(p, "disagreed") || !strings.Contains(p, "`the page is missing`") {
		t.Errorf("AgainProblem after a refusal = %q", p)
	}
	if p := AgainProblem(c, true, t0.Add(Keep)); p != "" {
		t.Errorf("AgainProblem past Keep = %q, want none", p)
	}
	if p := AgainProblem(Claim{}, false, t0); p != "" {
		t.Errorf("AgainProblem with no claim = %q", p)
	}
}

// The close comment and the line a later builder gets quote the agents'
// words as code, so they can't mention anyone or link an issue.
func TestWordsQuoted(t *testing.T) {
	t.Parallel()
	c := pending()
	c.State, c.Verdict = Done, "see `x` @octo #9"
	got := CloseComment(c)
	for _, want := range []string{"**Closed: this task was already done.**", "`login already refuses bad tokens`", "`internal/auth/login_test.go`", "**Next:**"} {
		if !strings.Contains(got, want) {
			t.Errorf("CloseComment lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "@octo") || strings.Contains(got, " #9") || strings.Contains(got, "`x`") {
		t.Errorf("CloseComment lets outside text out of its code span:\n%s", got)
	}
	c.State = NotDone
	if l := RefusedLine(c); !strings.Contains(l, "disagreed") || strings.Contains(l, "@octo") {
		t.Errorf("RefusedLine = %q", l)
	}
}

func TestGoesBackAtIsKeepAfterClaim(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	c := Claim{At: at, State: Done}
	if got, want := c.GoesBackAt(), time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("GoesBackAt = %v, want %v", got, want)
	}
	if c.Holds(c.GoesBackAt()) {
		t.Fatal("claim still holds at its go-back time")
	}
}
