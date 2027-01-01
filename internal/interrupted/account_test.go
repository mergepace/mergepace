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
	octo := AccountKey{Account: "octo"}
	if ok, _ := m.TakeAccountTry(ctx, octo, h.Since, time.Time{}, now); !ok {
		t.Fatal("the first try wasn't taken")
	}
	if ok, _ := m.TakeAccountTry(ctx, octo, h.Since, time.Time{}, now); ok {
		t.Fatal("the same try was taken twice")
	}
	if ok, _ := m.FreeAccount(ctx, octo, h.Since, now.Add(time.Minute)); !ok {
		t.Fatal("not freed")
	}
	if ok, _ := m.TakeAccountTry(ctx, octo, h.Since, now, now.Add(2*time.Hour)); ok {
		t.Fatal("a freed account took a try")
	}
	list, _ := m.AccountHolds(ctx, []string{"OCTO", "octo", "other"}, nil)
	if len(list) != 1 || !list[0].Freed() {
		t.Fatalf("holds: %+v", list)
	}
}

// #1736: a hold covers one provider's account of a login: that login's
// launchers whose kind runs the provider, and those it keeps. A launcher of
// the same login and another provider, or of a kind that can't tell, isn't
// covered; a hold of one connection covers that launcher only; a hold saved
// before #1736 (neither) covers every launcher of its login, as it did.
func TestCoversOneProvidersAccount(t *testing.T) {
	t.Parallel()
	provider := AccountHold{Account: "octo", Provider: "acme", Launchers: []string{"l-kept"}}
	connection := AccountHold{Account: "octo", Connection: "l-mine", Launchers: []string{"l-mine"}}
	whole := AccountHold{Account: "octo"}
	for _, c := range []struct {
		name                string
		h                   AccountHold
		id, login, provider string
		want                bool
	}{
		{"same provider and login", provider, "l-a", "Octo", "acme", true},
		{"same provider, another login", provider, "l-a", "someone", "acme", false},
		{"same login, another provider", provider, "l-a", "octo", "other", false},
		{"same login, a kind that can't tell", provider, "l-a", "octo", "", false},
		{"kept, no newer start", provider, "l-kept", "", "", true},
		{"kept, its runs of the login", provider, "l-kept", "octo", "", true},
		{"kept, now another login", provider, "l-kept", "someone", "", false},
		{"no login known", provider, "l-a", "", "acme", false},
		{"the connection", connection, "l-mine", "octo", "", true},
		{"the connection, no start", connection, "l-mine", "", "", true},
		{"another connection of the login", connection, "l-a", "octo", "", false},
		{"another connection, same provider", connection, "l-a", "octo", "acme", false},
		{"the connection, now another login", connection, "l-mine", "someone", "", false},
		{"saved before: any provider", whole, "l-a", "octo", "other", true},
		{"saved before: no provider", whole, "l-a", "octo", "", true},
		{"saved before: another login", whole, "l-a", "someone", "acme", false},
	} {
		if got := c.h.Covers(c.id, c.login, c.provider); got != c.want {
			t.Errorf("%s: Covers = %v, want %v", c.name, got, c.want)
		}
	}
}

// #1736: what a stop holds: the provider its report named; else the one its
// launcher's kind runs; else that launcher alone; a stop whose launcher
// isn't known holds the whole login.
func TestScoped(t *testing.T) {
	t.Parallel()
	kinds := map[string]string{"l-one": "acme"}
	of := func(id string) string { return kinds[id] }
	for _, c := range []struct {
		name string
		stop AccountHold
		want AccountKey
	}{
		{"named", AccountHold{Account: "octo", Provider: "Other", Launchers: []string{"l-one"}}, AccountKey{Account: "octo", Provider: "other"}},
		{"named, no launcher", AccountHold{Account: "octo", Provider: "other"}, AccountKey{Account: "octo", Provider: "other"}},
		{"the kind's", AccountHold{Account: "octo", Launchers: []string{"l-one"}}, AccountKey{Account: "octo", Provider: "acme"}},
		{"can't tell", AccountHold{Account: "octo", Launchers: []string{"l-many"}}, AccountKey{Account: "octo", Connection: "l-many"}},
		{"no launcher", AccountHold{Account: "Octo"}, AccountKey{Account: "octo"}},
	} {
		if got := c.stop.Scoped(of).Key(); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}

// #1736: holds of one login and two providers are two holds: freeing one
// leaves the other held, and a stop keeps its launcher on its own hold.
func TestAccountMemoryKeepsEachProviderApart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var m AccountMemory
	acme := AccountKey{Account: "octo", Provider: "acme"}
	other := AccountKey{Account: "octo", Provider: "other"}
	a, _ := m.HoldAccount(ctx, AccountHold{Account: "Octo", Provider: "acme", Repo: "o/r", Since: t0, Launchers: []string{"l-a"}})
	o, _ := m.HoldAccount(ctx, AccountHold{Account: "octo", Provider: "other", Repo: "o/r", Since: t0, Launchers: []string{"l-b"}})
	if a.Key() != acme || o.Key() != other || len(a.Launchers) != 1 || a.Launchers[0] != "l-a" {
		t.Fatalf("holds: %+v, %+v", a, o)
	}
	// A later stop of the same account keeps its launcher too.
	again, _ := m.HoldAccount(ctx, AccountHold{Account: "octo", Provider: "acme", Repo: "o/r", Since: t0.Add(time.Minute), Launchers: []string{"l-c"}})
	if !again.Since.Equal(t0) || len(again.Launchers) != 2 {
		t.Fatalf("second stop of acme: %+v", again)
	}
	if ok, _ := m.FreeAccount(ctx, acme, t0, t0.Add(time.Hour)); !ok {
		t.Fatal("acme not freed")
	}
	if h, _ := m.HoldOf(other); h.Freed() {
		t.Fatal("freeing acme freed other too")
	}
	if list, _ := m.AccountHolds(ctx, []string{"octo"}, nil); len(list) != 2 {
		t.Fatalf("holds of octo: %+v", list)
	}
}

// widenHolds is a memory with the hold a run's last save made for start
// s-1 of connection l-many (no provider told, a try taken and its answer
// kept), as the report that names the provider finds it (#1763).
func widenHolds(t *testing.T) (*AccountMemory, AccountKey) {
	t.Helper()
	ctx := context.Background()
	m := &AccountMemory{}
	one := AccountKey{Account: "octo", Connection: "l-many"}
	if _, err := m.HoldAccount(ctx, AccountHold{Account: "octo", Connection: "l-many", Repo: "o/r", Start: "s-1", Since: t0,
		ResetsAt: t0.Add(2 * time.Hour), Launchers: []string{"l-many"}}); err != nil {
		t.Fatal(err)
	}
	if ok, _ := m.TakeAccountTry(ctx, one, t0, time.Time{}, t0.Add(30*time.Minute)); !ok {
		t.Fatal("no try")
	}
	_ = m.NoteAccountAnswer(ctx, one, t0, Answer{At: t0.Add(30 * time.Minute), Start: "s-2", Result: "failed", Detail: "Answered 402."})
	_ = m.NoteAccountLaunchers(ctx, one, t0, []string{"l-kept"})
	return m, one
}

// report is the final report of start that names provider acme, received
// at at, with its reset (zero: none).
func report(start string, at time.Time, resets time.Time) AccountHold {
	return AccountHold{Account: "Octo", Provider: "acme", Repo: "o/r", Start: start, Since: at, ResetsAt: resets, Launchers: []string{"l-many"}}
}

// #1763: the report that names the provider of a stop whose last save held
// one connection makes that hold the provider's: one is left, with the
// earlier time, the later reset, the try, the answer and every launcher.
func TestAReportWidensItsSavesHold(t *testing.T) {
	t.Parallel()
	m, one := widenHolds(t)
	later := t0.Add(5 * time.Hour)
	h, err := m.HoldAccount(context.Background(), report("S-1", t0.Add(10*time.Minute), later))
	if err != nil {
		t.Fatal(err)
	}
	acme := AccountKey{Account: "octo", Provider: "acme"}
	if _, ok := m.HoldOf(one); ok {
		t.Fatal("the connection's hold is still there: two holds for one stop")
	}
	got, ok := m.HoldOf(acme)
	if !ok || h.Key() != acme || !got.Since.Equal(t0) || !got.ResetsAt.Equal(later) || !got.TriedAt.Equal(t0.Add(30*time.Minute)) ||
		len(got.Answers) != 1 || strings.Join(got.Launchers, ",") != "l-kept,l-many" || got.Freed() || got.Start != "s-1" {
		t.Fatalf("hold kept: %+v, %v", got, ok)
	}
	if !got.Covers("l-many", "octo", "") || !got.Covers("l-other-acme", "octo", "acme") {
		t.Fatal("the hold doesn't cover the connection and the provider's account")
	}
	// Read again, the report changes nothing.
	if _, drop, changed := HoldStop(&got, report("s-1", t0.Add(10*time.Minute), later), nil); changed || len(drop) != 0 {
		t.Fatal("the same report changed the hold again")
	}
}

// #1763: with the provider's hold there already (another start's), the
// connection's hold of the report's start is merged into it.
func TestAReportWidensIntoTheProvidersHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, one := widenHolds(t)
	acme := AccountKey{Account: "octo", Provider: "acme"}
	if _, err := m.HoldAccount(ctx, AccountHold{Account: "octo", Provider: "acme", Repo: "o/web", Start: "s-0", Since: t0.Add(time.Minute), Launchers: []string{"l-one"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.HoldAccount(ctx, report("s-1", t0.Add(10*time.Minute), time.Time{})); err != nil {
		t.Fatal(err)
	}
	list, _ := m.AccountHolds(ctx, []string{"octo"}, nil)
	if len(list) != 1 || list[0].Key() != acme {
		t.Fatalf("holds: %+v", list)
	}
	got := list[0]
	if !got.Since.Equal(t0) || got.Repo != "o/r" || !got.ResetsAt.Equal(t0.Add(2*time.Hour)) || !got.TriedAt.Equal(t0.Add(30*time.Minute)) ||
		strings.Join(got.Launchers, ",") != "l-kept,l-many,l-one" || len(got.Answers) != 1 {
		t.Fatalf("merged hold: %+v", got)
	}
	if _, ok := m.HoldOf(one); ok {
		t.Fatal("the connection's hold is left")
	}
}

// #1763: the report first and the save later still make one hold, and the
// save's connection stays covered.
func TestASaveAfterTheReportMakesNoHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var m AccountMemory
	if _, err := m.HoldAccount(ctx, report("s-1", t0, time.Time{})); err != nil {
		t.Fatal(err)
	}
	h, err := m.HoldAccount(ctx, AccountHold{Account: "octo", Connection: "l-many", Repo: "o/r", Start: "s-1", Since: t0.Add(time.Minute), Launchers: []string{"l-many"}})
	if err != nil || h.Key() != (AccountKey{Account: "octo", Provider: "acme"}) {
		t.Fatalf("save: %+v, %v", h, err)
	}
	if list, _ := m.AccountHolds(ctx, []string{"octo"}, nil); len(list) != 1 || !list[0].Covers("l-many", "octo", "") {
		t.Fatalf("holds: %+v", list)
	}
}

// #1763: stops of different starts are never merged this way, and a hold
// freed (its connection's run called in) isn't brought back by the older
// stop's report, read once or again.
func TestWidenKeepsOtherStartsAndFreedHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, one := widenHolds(t)
	acme := AccountKey{Account: "octo", Provider: "acme"}
	if _, err := m.HoldAccount(ctx, report("s-2", t0.Add(10*time.Minute), time.Time{})); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.HoldOf(one); !ok {
		t.Fatal("another start's report took in the connection's hold")
	}
	m, one = widenHolds(t)
	freed := t0.Add(40 * time.Minute)
	if ok, _ := m.FreeAccount(ctx, one, t0, freed); !ok {
		t.Fatal("not freed")
	}
	for range 2 {
		if _, err := m.HoldAccount(ctx, report("s-1", t0.Add(time.Hour), time.Time{})); err != nil {
			t.Fatal(err)
		}
		list, _ := m.AccountHolds(ctx, []string{"octo"}, nil)
		if len(list) != 1 || list[0].Key() != acme || !list[0].FreedAt.Equal(freed) {
			t.Fatalf("holds after the report: %+v", list)
		}
	}
	// A provider's hold freed after the stop isn't brought back either.
	m, _ = widenHolds(t)
	if _, err := m.HoldAccount(ctx, AccountHold{Account: "octo", Provider: "acme", Repo: "o/r", Start: "s-0", Since: t0.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if ok, _ := m.FreeAccount(ctx, acme, t0.Add(-time.Hour), freed); !ok {
		t.Fatal("acme not freed")
	}
	for range 2 {
		_, _ = m.HoldAccount(ctx, report("s-1", t0.Add(time.Hour), time.Time{}))
		if list, _ := m.AccountHolds(ctx, []string{"octo"}, nil); len(list) != 1 || !list[0].FreedAt.Equal(freed) {
			t.Fatalf("holds after the report: %+v", list)
		}
	}
}
