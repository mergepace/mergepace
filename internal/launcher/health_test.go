package launcher

import (
	"strings"
	"testing"
	"testing/quick"
	"time"
)

func TestStartIDFromAgent(t *testing.T) {
	cases := []struct {
		name, base, id string
		ok             bool
	}{
		{"builder-a-s-7f3c", "builder-a", "s-7f3c", true},
		{"octo/builder-a-s-7f3c01a9b2", "octo/builder-a", "s-7f3c01a9b2", true},
		{"Builder-A-S-7F3C", "Builder-A", "s-7f3c", true},
		{"reviewer-s-s-00ff", "reviewer-s", "s-00ff", true},
		{"builder-a", "", "", false},              // no suffix
		{"builder-s-7f3c-a", "", "", false},       // "-s-" in the middle
		{"builder-s-7f3c-s-x", "", "", false},     // the last "-s-" isn't hex
		{"builder-s-abc", "", "", false},          // too short
		{"builder-s-7f3g", "", "", false},         // not hex
		{"s-7f3c", "", "", false},                 // nothing before it
		{"-s-7f3c", "", "", false},                // nothing before it
		{"octo/-s-7f3c", "", "", false},           // only the owner before it
		{"builder-s-", "", "", false},             // no hex
		{"builder-s-" + hexOf(33), "", "", false}, // too long
		{"builder-s-" + hexOf(32), "builder", "s-" + hexOf(32), true},
		// Letters whose lower case has another byte length (#454): "Ⱥ" is
		// 2 bytes and "ⱥ" 3; Go lowers "İ" (2 bytes) to "i" (1).
		{strings.Repeat("Ⱥ", 10) + "-s-1234", strings.Repeat("Ⱥ", 10), "s-1234", true},
		{"Ⱥ-s-1234", "Ⱥ", "s-1234", true},
		{"octo/ȺȺ-builder-S-7F3C", "octo/ȺȺ-builder", "s-7f3c", true},
		{"İbuilder-s-1234", "İbuilder", "s-1234", true},
		{"octo/İİİ-S-7f3C", "octo/İİİ", "s-7f3c", true},
		{"ȺȺȺ-s-abc", "", "", false}, // too short
		{"İ-s-7f3g", "", "", false},  // not hex
		{"octo/Ⱥ", "", "", false},    // no suffix
	}
	for _, c := range cases {
		base, id, ok := StartIDFromAgent(c.name)
		if base != c.base || id != c.id || ok != c.ok {
			t.Errorf("StartIDFromAgent(%q) = %q, %q, %v; want %q, %q, %v", c.name, base, id, ok, c.base, c.id, c.ok)
		}
	}
	// Every ID NewStartID makes is read back.
	for range 20 {
		id := NewStartID()
		if _, got, ok := StartIDFromAgent("builder-" + id); !ok || got != id {
			t.Fatalf("%s read as %q, %v", id, got, ok)
		}
	}
}

// StartIDFromAgent never panics, and when it finds a start ID, base is
// the start of name and the rest of name lowers to "-" + the start ID
// (#454).
func checkStartIDFromAgent(name string) bool {
	base, id, ok := StartIDFromAgent(name)
	if !ok {
		return base == "" && id == ""
	}
	return base != "" && strings.HasPrefix(name, base) && strings.ToLower(name[len(base):]) == "-"+id
}

func TestStartIDFromAgentAnyName(t *testing.T) {
	if err := quick.Check(checkStartIDFromAgent, &quick.Config{MaxCount: 5000}); err != nil {
		t.Error(err)
	}
	// Random strings rarely end in a start ID, so build ones that do.
	parts := []string{"Ⱥ", "ⱥ", "İ", "i", "ſ", "K", "a", "-", "s", "S", "/", "7", "F", "é", "\xff"}
	f := func(picks []uint8, hexLen uint8) bool {
		var b strings.Builder
		for _, p := range picks {
			b.WriteString(parts[int(p)%len(parts)])
		}
		return checkStartIDFromAgent(b.String() + "-s-" + hexOf(int(hexLen)%40))
	}
	if err := quick.Check(f, &quick.Config{MaxCount: 5000}); err != nil {
		t.Error(err)
	}
}

func FuzzStartIDFromAgent(f *testing.F) {
	for _, s := range []string{"builder-a-s-7f3c", strings.Repeat("Ⱥ", 10) + "-s-1234", "İ-S-7F3C", "-s-1234", "octo/-s-1234", "\xff-s-1234"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		if !checkStartIDFromAgent(name) {
			t.Errorf("StartIDFromAgent(%q) is wrong", name)
		}
	})
}

func hexOf(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = "0123456789abcdef"[i%16]
	}
	return string(b)
}

func TestBroken(t *testing.T) {
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	start := func(ago time.Duration, r Result, calledIn bool) Start {
		s := Start{At: now.Add(-ago), Result: r}
		if calledIn {
			s.CalledIn = s.At.Add(time.Minute)
		}
		return s
	}
	missed := func(ago time.Duration) Start { return start(ago, ResultSent, false) }
	try := func(ago time.Duration) Start {
		s := missed(ago)
		s.Reason = "Starts a builder for new work." + CreditsTryNote
		return s
	}
	cases := []struct {
		name   string
		starts []Start
		want   bool
	}{
		{"no starts", nil, false},
		{"two missed", []Start{missed(time.Hour), missed(2 * time.Hour)}, false},
		{"three missed", []Start{missed(time.Hour), missed(2 * time.Hour), missed(3 * time.Hour)}, true},
		{"three missed, any order", []Start{missed(2 * time.Hour), missed(3 * time.Hour), missed(time.Hour)}, true},
		{"pending counts", []Start{start(time.Hour, ResultPending, false), missed(2 * time.Hour), start(3*time.Hour, ResultPending, false)}, true},
		{"a call-in resets", []Start{start(time.Hour, ResultSent, true), missed(2 * time.Hour), missed(3 * time.Hour), missed(4 * time.Hour)}, false},
		{"a call-in after three resets", []Start{missed(time.Hour), missed(2 * time.Hour), start(3*time.Hour, ResultSent, true), missed(4 * time.Hour)}, false},
		{"failed and limited don't count", []Start{missed(time.Hour), start(90*time.Minute, ResultFailed, false), missed(2 * time.Hour), start(150*time.Minute, ResultLimited, false)}, false},
		{"failed between three missed", []Start{missed(time.Hour), start(90*time.Minute, ResultFailed, false), missed(2 * time.Hour), missed(3 * time.Hour)}, true},
		{"still within the window", []Start{missed(9 * time.Minute), missed(2 * time.Hour), missed(3 * time.Hour)}, false},
		{"just past the window", []Start{missed(CallInWindow), missed(2 * time.Hour), missed(3 * time.Hour)}, true},
		// #1468: an account held for credits never marks its launchers as
		// stopped: its tries that didn't call in don't count.
		{"credits tries don't count", []Start{try(time.Hour), try(2 * time.Hour), try(3 * time.Hour), missed(4 * time.Hour)}, false},
		{"credits tries between three missed", []Start{missed(time.Hour), try(90 * time.Minute), missed(2 * time.Hour), missed(3 * time.Hour)}, true},
		{"a recent call-in within the window resets", []Start{start(time.Minute, ResultSent, true), missed(time.Hour), missed(2 * time.Hour), missed(3 * time.Hour)}, false},
	}
	for _, c := range cases {
		got, reason := Broken(c.starts, now)
		if got != c.want {
			t.Errorf("%s: Broken = %v, want %v", c.name, got, c.want)
		}
		if got && reason != BrokenReason || !got && reason != "" {
			t.Errorf("%s: reason %q", c.name, reason)
		}
	}
}

// #2447: when start_info refused the runs of a launcher's last 3 starts,
// the reason names the refusal and its fix; a mix with a start that never
// called keeps BrokenReason, and the reason never names a start ID.
func TestBrokenRefused(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	start := func(ago time.Duration, r Refusal) Start {
		return Start{ID: "s-7f3c01a9b2", Repo: "acme/app", At: now.Add(-ago), Result: ResultSent, Refused: r}
	}
	noAccess := "Its last 3 starts were refused: the account the run signs in as has no write access to the repository it was started for. Fix: give that account write access, or sign the run in as one that has it."
	cases := []struct {
		name   string
		starts []Start
		want   string
	}{
		{"three refused, no access", []Start{start(time.Hour, RefusedNoAccess), start(2*time.Hour, RefusedNoAccess), start(3*time.Hour, RefusedNoAccess)}, noAccess},
		{"the newest refusal names it", []Start{start(time.Hour, RefusedNoAccess), start(2*time.Hour, RefusedClosed), start(3*time.Hour, RefusedTaken)}, noAccess},
		{"three refused, too late", []Start{start(time.Hour, RefusedClosed), start(2*time.Hour, RefusedClosed), start(3*time.Hour, RefusedClosed)}, RefusedReason(RefusedClosed)},
		{"one never called", []Start{start(time.Hour, RefusedNoAccess), start(2*time.Hour, ""), start(3*time.Hour, RefusedNoAccess)}, BrokenReason},
		{"an unknown refusal counts as never called", []Start{start(time.Hour, "other"), start(2*time.Hour, RefusedNoAccess), start(3*time.Hour, RefusedNoAccess)}, BrokenReason},
		{"three never called", []Start{start(time.Hour, ""), start(2*time.Hour, ""), start(3*time.Hour, "")}, BrokenReason},
	}
	for _, c := range cases {
		got, reason := Broken(c.starts, now)
		if !got || reason != c.want {
			t.Errorf("%s: Broken = %v %q, want true %q", c.name, got, reason, c.want)
		}
		if strings.Contains(reason, "s-7f3c") {
			t.Errorf("%s: the reason names a start ID: %q", c.name, reason)
		}
	}
	// Two refused starts aren't enough, and a call-in still resets.
	if got, _ := Broken([]Start{start(time.Hour, RefusedNoAccess), start(2*time.Hour, RefusedNoAccess)}, now); got {
		t.Error("two refused starts: broken")
	}
	called := start(30*time.Minute, "")
	called.CalledIn = called.At
	if got, _ := Broken([]Start{called, start(time.Hour, RefusedNoAccess), start(2*time.Hour, RefusedNoAccess), start(3*time.Hour, RefusedNoAccess)}, now); got {
		t.Error("a call-in after refused starts: broken")
	}
	for _, r := range []Refusal{RefusedNoAccess, RefusedClosed, RefusedTaken} {
		if why := RefusedReason(r); !strings.HasPrefix(why, "Its last 3 starts were refused: ") || !strings.Contains(why, "Fix: ") {
			t.Errorf("%s: %q", r, why)
		}
	}
	if !HasOwnFix(RefusedReason(RefusedClosed)) || HasOwnFix(BrokenReason) {
		t.Error("HasOwnFix")
	}
}

// #2447 review: a launcher shared by an organization or a project is
// handed the starts of every repository using it, and its one reason shows
// in each of them, so a refusal names no repository: 3 refused starts
// across two repositories give a reason naming neither.
func TestBrokenRefusedNamesNoRepository(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	starts := []Start{
		{ID: "s-a1", Repo: "acme/app", At: now.Add(-3 * time.Hour), Result: ResultSent, Refused: RefusedNoAccess},
		{ID: "s-b1", Repo: "acme/secret", At: now.Add(-2 * time.Hour), Result: ResultSent, Refused: RefusedNoAccess},
		{ID: "s-b2", Repo: "acme/secret", At: now.Add(-time.Hour), Result: ResultSent, Refused: RefusedNoAccess},
	}
	got, reason := Broken(starts, now)
	if !got || !HasOwnFix(reason) {
		t.Fatalf("Broken = %v %q, want a refusal", got, reason)
	}
	for _, name := range []string{"acme", "app", "secret"} {
		if strings.Contains(reason, name) {
			t.Errorf("the reason names %q: %q", name, reason)
		}
	}
	for _, r := range []Refusal{RefusedNoAccess, RefusedClosed, RefusedTaken} {
		if why := RefusedReason(r); len(why) > MaxReason {
			t.Errorf("%s: %d characters, more than MaxReason", r, len(why))
		}
	}
}

// One run that couldn't open the code stops its launcher at once, and only a
// Test whose run ended without saying so again starts it.
func TestNoCodeStopsAtOnce(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	run := Start{At: now.Add(-time.Minute), Rule: "review", Result: ResultSent, CalledIn: now.Add(-30 * time.Second), Refused: RefusedNoCode}
	if broken, why := Broken([]Start{run}, now); !broken || why != NoCodeReason || !HasOwnFix(why) {
		t.Fatalf("after a run with no code: %v %q", broken, why)
	}
	test := Start{At: now, Rule: TestRule, Result: ResultSent, CalledIn: now.Add(time.Second)}
	if FixedByTest([]Start{run, test}, NoCodeReason) {
		t.Error("a Test that only called in counts as fixed")
	}
	if !FixedByTest([]Start{run, test}, BrokenReason) {
		t.Error("for another reason, its call-in is enough")
	}
	if !CheckingCode(test, now.Add(time.Minute)) || CheckingCode(test, now.Add(CodeCheck+time.Second)) || CheckingCode(run, now) {
		t.Error("a Test checks the code from its call-in for CodeCheck, a work start never")
	}
	failed := test
	failed.Refused, failed.Ended = RefusedNoCode, now.Add(time.Minute)
	if FixedByTest([]Start{run, failed}, NoCodeReason) || FixedByTest([]Start{run, failed}, BrokenReason) {
		t.Error("a Test that couldn't open the code counts as fixed")
	}
	passed := test
	passed.Ended = now.Add(time.Minute)
	if !FixedByTest([]Start{run, passed}, NoCodeReason) {
		t.Error("a Test that opened the code doesn't count")
	}
	if broken, _ := Broken([]Start{run, passed}, now.Add(time.Hour)); broken {
		t.Error("still broken after it")
	}
}
