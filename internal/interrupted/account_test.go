package interrupted

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestNextTry(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		h    AccountHold
		want time.Time
	}{
		{"no reset: 30 minutes after the stop", AccountHold{Since: t0}, t0.Add(30 * time.Minute)},
		{"no reset, tried: an hour after the try", AccountHold{Since: t0, TriedAt: t0.Add(30 * time.Minute)}, t0.Add(90 * time.Minute)},
		{"reset: at the reset", AccountHold{Since: t0, ResetsAt: t0.Add(3 * time.Hour)}, t0.Add(3 * time.Hour)},
		{"reset passed, tried: an hour after the try", AccountHold{Since: t0, ResetsAt: t0.Add(3 * time.Hour), TriedAt: t0.Add(3 * time.Hour)}, t0.Add(4 * time.Hour)},
		{"reset before the stop: at once", AccountHold{Since: t0, ResetsAt: t0.Add(-time.Minute)}, t0},
		{"reset 3 days away: a day after the stop", AccountHold{Since: t0, ResetsAt: t0.Add(72 * time.Hour)}, t0.Add(24 * time.Hour)},
		{"reset 3 days away, tried once: a day after the try", AccountHold{Since: t0, ResetsAt: t0.Add(72 * time.Hour), TriedAt: t0.Add(24 * time.Hour)}, t0.Add(48 * time.Hour)},
		{"reset 30 hours away, tried at 24: at the reset", AccountHold{Since: t0, ResetsAt: t0.Add(30 * time.Hour), TriedAt: t0.Add(24 * time.Hour)}, t0.Add(30 * time.Hour)},
	} {
		if got := c.h.NextTry(); !got.Equal(c.want) {
			t.Errorf("%s: NextTry = %v, want %v", c.name, got, c.want)
		}
	}
}

// The repository whose run stopped has a due try to itself for
// TryHeadStart; any other may take it after that and its own place.
func TestTryAtGivesTheStopsRepositoryAHeadStart(t *testing.T) {
	t.Parallel()
	h := AccountHold{Account: "octo", Repo: "acme/app", Since: t0}
	due := t0.Add(FirstTry)
	if got := h.TryAt("ACME/app"); !got.Equal(due) || !h.TryDueFor("acme/app", due) {
		t.Errorf("own repository: TryAt = %v, want %v", got, due)
	}
	at := map[time.Time]bool{}
	for _, repo := range []string{"acme/web", "acme/api", "acme/cli", "other/site"} {
		got := h.TryAt(repo)
		if got.Before(due.Add(TryHeadStart)) || !got.Before(due.Add(TryHeadStart+FollowSpread)) {
			t.Errorf("%s: TryAt = %v, want within %v after %v", repo, got, FollowSpread, due.Add(TryHeadStart))
		}
		if h.TryDueFor(repo, got.Add(-time.Second)) || !h.TryDueFor(repo, got) {
			t.Errorf("%s: TryDueFor doesn't follow TryAt", repo)
		}
		at[got] = true
	}
	if len(at) < 2 {
		t.Error("every other repository tries at the same moment")
	}
	h.FreedAt = t0.Add(time.Minute)
	if !h.TryAt("acme/web").IsZero() || h.TryDueFor("acme/app", t0.Add(48*time.Hour)) {
		t.Error("a freed hold still has a try")
	}
}

func TestTryDueAndHolds(t *testing.T) {
	t.Parallel()
	h := AccountHold{Account: "octo", Since: t0}
	if h.TryDue(t0.Add(29 * time.Minute)) {
		t.Error("a try is due before 30 minutes")
	}
	if !h.TryDue(t0.Add(30 * time.Minute)) {
		t.Error("no try at 30 minutes")
	}
	if !h.HoldsLauncher("a", t0.Add(48*time.Hour)) || h.Over(t0.Add(48*time.Hour)) {
		t.Error("a held account frees its launchers by itself")
	}
	h.FreedAt = t0.Add(time.Hour)
	if h.TryDue(t0.Add(2 * time.Hour)) {
		t.Error("a freed account still tries")
	}
	// The launchers follow over FollowSpread, not all at once.
	at := map[time.Duration]bool{}
	for _, id := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		off := FollowOffset(id)
		if off < 0 || off >= FollowSpread {
			t.Fatalf("FollowOffset(%q) = %v, outside [0, %v)", id, off, FollowSpread)
		}
		at[off] = true
		if off > 0 && !h.HoldsLauncher(id, h.FreedAt.Add(off-time.Second)) {
			t.Errorf("%q starts before its place", id)
		}
		if h.HoldsLauncher(id, h.FreedAt.Add(off)) {
			t.Errorf("%q still held at its place", id)
		}
	}
	if len(at) < 2 {
		t.Error("all launchers follow at the same moment")
	}
	if h.Over(h.FreedAt.Add(FollowSpread-time.Second)) || !h.Over(h.FreedAt.Add(FollowSpread)) {
		t.Error("Over isn't FreedAt plus FollowSpread")
	}
}

func TestMergeStop(t *testing.T) {
	t.Parallel()
	first := AccountHold{Account: "Octo", Repo: "o/r", Start: "s-1111", Since: t0}
	h, changed := MergeStop(nil, first)
	if !changed || h.Account != "octo" {
		t.Fatalf("first stop: %+v, %v", h, changed)
	}
	h.TriedAt = t0.Add(30 * time.Minute)
	// A second stop while held keeps the tries and takes a known reset.
	second := AccountHold{Account: "octo", Repo: "o/s", Start: "s-2222", Since: t0.Add(time.Minute), ResetsAt: t0.Add(5 * time.Hour)}
	got, changed := MergeStop(&h, second)
	if !changed || !got.Since.Equal(t0) || !got.TriedAt.Equal(h.TriedAt) || !got.ResetsAt.Equal(second.ResetsAt) || got.Repo != "o/r" {
		t.Fatalf("second stop: %+v, %v", got, changed)
	}
	// An earlier reset doesn't loosen it.
	if again, changed := MergeStop(&got, AccountHold{Account: "octo", Since: t0.Add(2 * time.Minute), ResetsAt: t0.Add(time.Hour)}); changed || !again.ResetsAt.Equal(second.ResetsAt) {
		t.Fatalf("an earlier reset changed the hold: %+v", again)
	}
	// After it is freed, only a newer stop makes a new hold.
	got.FreedAt = t0.Add(6 * time.Hour)
	if _, changed := MergeStop(&got, second); changed {
		t.Error("a stop from before the free held the account again")
	}
	third := AccountHold{Account: "octo", Repo: "o/t", Since: t0.Add(7 * time.Hour)}
	if fresh, changed := MergeStop(&got, third); !changed || fresh.Freed() || !fresh.TriedAt.IsZero() || fresh.Repo != "o/t" {
		t.Fatalf("a newer stop: %+v, %v", fresh, changed)
	}
	// A reset past MaxReset counts as MaxReset.
	far, _ := MergeStop(nil, AccountHold{Account: "x", Since: t0, ResetsAt: t0.Add(400 * 24 * time.Hour)})
	if !far.ResetsAt.Equal(t0.Add(MaxReset)) {
		t.Errorf("far reset = %v", far.ResetsAt)
	}
}

func TestCleanAnswer(t *testing.T) {
	t.Parallel()
	token := "sk-" + strings.Repeat("a1", 20)
	got := CleanAnswer("The platform answered 402:\n\tcredits out " + token + " \x00end https://hooks.example.com/k/abc")
	if strings.Contains(got, "hooks.example.com") {
		t.Fatalf("CleanAnswer kept an address: %q", got)
	}
	if strings.Contains(got, token) || strings.ContainsAny(got, "\n\t\x00") {
		t.Fatalf("CleanAnswer kept a token or a control character: %q", got)
	}
	if !strings.HasPrefix(got, "The platform answered 402: credits out …") {
		t.Fatalf("CleanAnswer = %q", got)
	}
	if n := len([]rune(CleanAnswer(strings.Repeat("ab ", 200)))); n > AnswerChars {
		t.Fatalf("CleanAnswer kept %d characters", n)
	}
}

func TestWithAnswerKeepsTheNewest(t *testing.T) {
	t.Parallel()
	var h AccountHold
	for i := range MaxAnswers + 3 {
		h = h.WithAnswer(Answer{At: t0.Add(time.Duration(i) * time.Minute), Result: "failed", Detail: "answered 402"})
	}
	if len(h.Answers) != MaxAnswers || !h.Answers[len(h.Answers)-1].At.Equal(t0.Add(time.Duration(MaxAnswers+2)*time.Minute)) {
		t.Fatalf("answers: %d, newest %v", len(h.Answers), h.Answers[len(h.Answers)-1].At)
	}
}

func TestAccountMemoryTakesATryOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var m AccountMemory
	h, _ := m.HoldAccount(ctx, AccountHold{Account: "Octo", Repo: "o/r", Since: t0})
	now := t0.Add(30 * time.Minute)
	if ok, _ := m.TakeAccountTry(ctx, "octo", h.Since, time.Time{}, now); !ok {
		t.Fatal("the first try wasn't taken")
	}
	if ok, _ := m.TakeAccountTry(ctx, "octo", h.Since, time.Time{}, now); ok {
		t.Fatal("the same try was taken twice")
	}
	if ok, _ := m.FreeAccount(ctx, "octo", h.Since, now.Add(time.Minute)); !ok {
		t.Fatal("not freed")
	}
	if ok, _ := m.TakeAccountTry(ctx, "octo", h.Since, now, now.Add(2*time.Hour)); ok {
		t.Fatal("a freed account took a try")
	}
	list, _ := m.AccountHolds(ctx, []string{"OCTO", "octo", "other"}, nil)
	if len(list) != 1 || !list[0].Freed() {
		t.Fatalf("holds: %+v", list)
	}
}
