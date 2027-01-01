package interrupted

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/savework"
)

// A last save only ever makes starts wait, and a reset it can't vouch for
// never longer than a stop with none does, or a day at a time (#1472).
func TestHoldFromSave(t *testing.T) {
	t.Parallel()
	lines := func(start, why, resets string) savework.Stop {
		return savework.Parse("Saved work\n\n" + savework.LineStart + ": " + start + "\n" + savework.LineStopped + ": " + why + "\n" + savework.LineResetsAt + ": " + resets + "\n")
	}
	at := func(d time.Duration) string { return t0.Add(d).Format(time.RFC3339) }
	for _, c := range []struct {
		name string
		said savework.Stop
		next time.Duration // of the first try after the save; <0: no hold
	}{
		{"credits, reset known", lines("s-7f3c01a9b2", savework.Credits, at(3*time.Hour)), 3 * time.Hour},
		{"credits, no reset", lines("s-7f3c01a9b2", savework.Credits, ""), FirstTry},
		{"credits, a reset that can't be read", lines("s-7f3c01a9b2", savework.Credits, "tomorrow"), FirstTry},
		{"credits, a reset that passed", lines("s-7f3c01a9b2", savework.Credits, at(-time.Hour)), 0},
		{"credits, a reset years away", lines("s-7f3c01a9b2", savework.Credits, at(9000*time.Hour)), TryDaily},
		{"a time limit", lines("s-7f3c01a9b2", savework.TimeLimit, at(3*time.Hour)), -1},
		{"an error", lines("s-7f3c01a9b2", savework.Error, at(3*time.Hour)), -1},
		{"a reason nobody knows", lines("s-7f3c01a9b2", "holiday", at(3*time.Hour)), -1},
		{"another start", lines("s-00000000ff", savework.Credits, at(3*time.Hour)), -1},
		{"no start", lines("me", savework.Credits, at(3*time.Hour)), -1},
	} {
		h, ok := HoldFromSave(c.said, "acme/app", SavedRun{Start: "s-7f3c01a9b2", Account: "Octo"}, noProvider, t0)
		if ok != (c.next >= 0) {
			t.Errorf("%s: a hold %v", c.name, ok)
		}
		if !ok {
			continue
		}
		h, _ = MergeStop(nil, h)
		if h.Account != "octo" || h.Repo != "acme/app" || !h.NextTry().Equal(t0.Add(c.next)) {
			t.Errorf("%s: hold %+v, next try %v; want %v after the save", c.name, h, h.NextTry(), c.next)
		}
	}
	if _, ok := HoldFromSave(lines("s-7f3c01a9b2", savework.Credits, ""), "acme/app", SavedRun{Start: "s-7f3c01a9b2"}, noProvider, t0); ok {
		t.Error("a hold of nobody's account")
	}
}

func noProvider(string) string { return "" }

// A last save holds what a final report naming no provider holds: the
// provider's account of the launcher of the start Mergepace saved, else that
// launcher alone, else (no launcher known) the whole login (#1759).
func TestHoldFromSaveScope(t *testing.T) {
	t.Parallel()
	said := savework.Parse(savework.LineStart + ": s-7f3c01a9b2\n" + savework.LineStopped + ": " + savework.Credits + "\n")
	providers := map[string]string{"l-claude": "Anthropic"}
	of := func(id string) string { return providers[id] }
	for _, c := range []struct {
		name, launcher string
		want           AccountKey
	}{
		{"a launcher whose kind runs one provider", "l-claude", AccountKey{Account: "octo", Provider: "anthropic"}},
		{"a launcher whose provider can't be told", "l-hook", AccountKey{Account: "octo", Connection: "l-hook"}},
		{"no launcher known", "", AccountKey{Account: "octo"}},
	} {
		h, ok := HoldFromSave(said, "acme/app", SavedRun{Start: "s-7f3c01a9b2", Account: "Octo", Launcher: c.launcher}, of, t0)
		if !ok || h.Key() != c.want {
			t.Errorf("%s: hold %+v %v, want %+v", c.name, h.Key(), ok, c.want)
		}
		report := AccountHold{Account: "octo", Repo: "acme/app", Start: "s-7f3c01a9b2", Since: t0}
		if c.launcher != "" {
			report.Launchers = []string{c.launcher}
		}
		if got := report.Scoped(of).Key(); got != h.Key() {
			t.Errorf("%s: a report holds %+v, the save %+v", c.name, got, h.Key())
		}
	}
}

// The same stop from a report and from a last save makes one hold: the
// save adds nothing to a hold of the same start of another scope, nor to one
// already freed, and merges into one of the same scope (#1759).
func TestHeldElsewhere(t *testing.T) {
	t.Parallel()
	save := AccountHold{Account: "octo", Start: "s-7f3c01a9b2", Connection: "l-hook", Since: t0}
	report := AccountHold{Account: "Octo", Provider: "anthropic", Start: "S-7F3C01A9B2", Since: t0}
	freed := save
	freed.FreedAt = t0.Add(time.Hour)
	other := report
	other.Start = "s-00000000ff"
	mallory := report
	mallory.Account = "mallory"
	for _, c := range []struct {
		name  string
		holds []AccountHold
		want  bool
	}{
		{"none", nil, false},
		{"a report of another scope", []AccountHold{report}, true},
		{"the same scope, still held", []AccountHold{save}, false},
		{"the same scope, freed", []AccountHold{freed}, true},
		{"another start", []AccountHold{other}, false},
		{"another login", []AccountHold{mallory}, false},
	} {
		if got := save.HeldElsewhere(c.holds); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	if (AccountHold{Account: "octo"}).HeldElsewhere([]AccountHold{{Account: "octo", Provider: "x"}}) {
		t.Error("a stop of no start is held elsewhere")
	}
}
