package dispatch

import (
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/launcher"
)

// A stop for credits that came while no server copy ran, longer ago than a
// few hours, still holds its account at the next run (#1499).
func TestAnOldCreditStopStillHolds(t *testing.T) {
	t.Parallel()
	h, cs := creditHarness(t, "l-octo000000a")
	now := h.clock.Now()
	h.store.mu.Lock()
	h.store.starts[0].At = now.Add(-21 * time.Hour)
	h.store.mu.Unlock()
	cs.stop(interrupted.AccountHold{Account: "octo", Repo: "acme/app", Start: "s-0000000c00", Since: now.Add(-20 * time.Hour), ResetsAt: now.Add(2 * time.Hour)})
	before := len(h.store.made(0))
	h.run()
	if got := h.sentSince(before); len(got) != 0 {
		t.Fatalf("started %v while octo has no credits", got)
	}
	if hold, ok := cs.Hold("octo"); !ok || hold.Freed() {
		t.Fatalf("hold: %+v, %v", hold, ok)
	}
}

// providerKind is a test kind whose agent runs one provider's models
// (launcher.ProviderKind).
type providerKind struct {
	*testKind
	provider string
}

func (k providerKind) Provider() string { return k.provider }

// The launchers of providerHarness, all of login octo: two of a kind that
// runs provider acme, one of a kind that runs provider other, and one of a
// kind that may run several providers' models (the fake kind).
const (
	acmeA = "l-acme000000a"
	acmeB = "l-acme000000b"
	other = "l-other00000a"
	many  = "l-many000000a"
)

// providerHarness is a harness with the launchers above, each with a start
// s-0000000c00 … s-0000000c03 (in that order) that called in as octo four
// hours ago, and free work for all of them.
func providerHarness(t *testing.T) (*harness, *creditStore) {
	t.Helper()
	h := newHarness(t)
	cs := &creditStore{}
	h.runner.Credits = cs
	kinds := h.runner.Kinds.(*launcher.Registry)
	kinds.Register(providerKind{&testKind{Fake: &launcher.Fake{KindName: "vendor_a"}, st: h.store}, "acme"})
	kinds.Register(providerKind{&testKind{Fake: &launcher.Fake{KindName: "vendor_b"}, st: h.store}, "other"})
	for i, l := range []struct{ id, kind string }{{acmeA, "vendor_a"}, {acmeB, "vendor_a"}, {other, "vendor_b"}, {many, "fake"}} {
		h.addLauncher(l.id, "acme/app", launcher.RoleBuilder)
		h.addStart(fmt.Sprintf("s-0000000c%02d", i), l.id, launcher.RoleBuilder, 4*time.Hour, launcher.ResultSent)
		h.store.mu.Lock()
		h.store.launchers[len(h.store.launchers)-1].Kind = l.kind
		h.store.starts[len(h.store.starts)-1].MCPLogin = "octo"
		h.store.mu.Unlock()
	}
	h.freeTask()
	h.facts.FreeTasks, h.facts.PaceTarget = 20, 20
	return h, cs
}

// started runs h a few times, 5 minutes apart (before any try is due), and
// is the launchers that started something.
func (h *harness) started() map[string]bool {
	h.t.Helper()
	before := len(h.store.made(0))
	for range 4 {
		h.run()
		h.clock.Add(5 * time.Minute)
	}
	out := map[string]bool{}
	for id, n := range h.sentSince(before) {
		out[id] = n > 0
	}
	return out
}

// #1736: a hold covers one provider's account. A run of a kind that runs
// one provider stopped for credits and its report named none: the
// connections of the same kind's provider and login are held together; the
// same login's connections of another provider, and of a kind that may run
// several, keep starting. The hold keeps no provider's key.
func TestCreditsHoldOneProvidersConnections(t *testing.T) {
	t.Parallel()
	h, cs := providerHarness(t)
	cs.stop(interrupted.AccountHold{Account: "octo", Repo: "acme/app", Start: "s-0000000c00", Since: h.clock.Now(), Launchers: []string{acmeA}})
	got := h.started()
	if want := map[string]bool{other: true, many: true}; !maps.Equal(got, want) {
		t.Fatalf("started through %v, want %v", got, want)
	}
	hold, ok := cs.HoldOf(interrupted.AccountKey{Account: "octo", Provider: "acme"})
	if !ok || hold.Freed() {
		t.Fatalf("acme's hold: %+v, %v", hold, ok)
	}
	if _, ok := cs.Hold("octo"); ok {
		t.Fatal("the whole login is held")
	}
	if strings.Contains(fmt.Sprintf("%+v", hold), testSecret) {
		t.Fatalf("the hold keeps a key: %+v", hold)
	}
	h.checkLogs()
}

// #1736: for an agent that runs several providers' models the provider its
// report named decides: that provider's connections of the login are held
// with it. Without a name, only the connection whose run stopped is held.
func TestCreditsNamedProviderDecides(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		provider string
		want     map[string]bool
		key      interrupted.AccountKey
	}{
		{"named", "other", map[string]bool{acmeA: true, acmeB: true}, interrupted.AccountKey{Account: "octo", Provider: "other"}},
		{"not named", "", map[string]bool{acmeA: true, acmeB: true, other: true}, interrupted.AccountKey{Account: "octo", Connection: many}},
	} {
		h, cs := providerHarness(t)
		cs.stop(interrupted.AccountHold{Account: "octo", Provider: c.provider, Repo: "acme/app", Start: "s-0000000c03", Since: h.clock.Now(), Launchers: []string{many}})
		if got := h.started(); !maps.Equal(got, c.want) {
			t.Errorf("%s: started through %v, want %v", c.name, got, c.want)
		}
		if hold, ok := cs.HoldOf(c.key); !ok || hold.Freed() {
			t.Errorf("%s: hold %+v: %+v, %v", c.name, c.key, hold, ok)
		}
	}
}

// #1736: a run of the held account that calls in frees exactly that hold;
// a run of the same login and another provider frees nothing.
func TestCreditsFreedOnlyByItsAccount(t *testing.T) {
	t.Parallel()
	h, cs := providerHarness(t)
	since := h.clock.Now()
	cs.stop(interrupted.AccountHold{Account: "octo", Repo: "acme/app", Start: "s-0000000c00", Since: since, Launchers: []string{acmeA}})
	cs.stop(interrupted.AccountHold{Account: "octo", Repo: "acme/app", Start: "s-0000000c03", Since: since, Launchers: []string{many}})
	h.run()
	acme := interrupted.AccountKey{Account: "octo", Provider: "acme"}
	one := interrupted.AccountKey{Account: "octo", Connection: many}
	callIn := func(id, launcherID string) time.Time {
		t.Helper()
		h.clock.Add(time.Minute)
		h.addStart(id, launcherID, launcher.RoleBuilder, 0, launcher.ResultSent)
		h.store.mu.Lock()
		defer h.store.mu.Unlock()
		last := &h.store.starts[len(h.store.starts)-1]
		last.CalledIn, last.MCPLogin = h.clock.Now(), "octo"
		return last.CalledIn
	}
	callIn("s-0000000d01", other)
	h.run()
	for _, k := range []interrupted.AccountKey{acme, one} {
		if hold, _ := cs.HoldOf(k); hold.Freed() {
			t.Fatalf("a run of another provider freed %+v", k)
		}
	}
	at := callIn("s-0000000d02", acmeB)
	h.run()
	if hold, _ := cs.HoldOf(acme); !hold.FreedAt.Equal(at) {
		t.Fatalf("acme freed at %v, want %v", hold.FreedAt, at)
	}
	if hold, _ := cs.HoldOf(one); hold.Freed() {
		t.Fatal("acme's run freed the other connection's hold")
	}
}

// #1736 with #1474: a run of octo's acme connection ran out of credits and
// left its task: a connection of the same login and another provider takes
// it over at once.
func TestAnotherProviderTakesOverStoppedWork(t *testing.T) {
	t.Parallel()
	h, cs := providerHarness(t)
	h.facts.LastMerge = h.clock.Now().Add(-3 * time.Hour)
	h.facts.AgentPulls, h.facts.FreeTasks, h.facts.PaceTarget = 1, 1, 5
	h.facts.StoppedRuns = []string{"s-0000000c00"}
	cs.stop(interrupted.AccountHold{Account: "octo", Repo: "acme/app", Start: "s-0000000c00", Since: h.clock.Now(), Launchers: []string{acmeA}})
	before := len(h.store.made(0))
	h.run()
	got := h.sentSince(before)
	if got[acmeA]+got[acmeB] != 0 || got[other]+got[many] != 1 {
		t.Fatalf("starts %v, want one through another provider's connection", got)
	}
}
