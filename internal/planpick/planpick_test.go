package planpick

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/integration/plans/planstest"
)

// chooser is a provider that lists its plans, some it can't show.
type chooser struct{ *planstest.Fake }

func (chooser) Choices() []plans.Choice {
	return []plans.Choice{{Key: "pro", Label: "Pro monthly"}, {Key: "team_yearly", Label: "Team yearly"},
		{Key: "long", Label: strings.Repeat("x", LabelMax+1)}, {Key: "odd", Label: "Team\nyearly"},
		{Key: "hidden", Label: "Te\u202eam"}, {Key: "", Label: "No key"}, {Key: "blank"}}
}

var pinned = time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)

// Only a plan the provider lists, with a label it can show, is found,
// with the provider's own label.
func TestFindOnlyOffered(t *testing.T) {
	t.Parallel()
	p := chooser{planstest.NewFake("whsec")}
	if c, ok := Find(p, "team_yearly"); !ok || c.Label != "Team yearly" {
		t.Fatalf("team_yearly: %+v %v; want Team yearly", c, ok)
	}
	for _, key := range []string{"", "gold", "long", "odd", "hidden", "blank", strings.Repeat("p", KeyMax+1)} {
		if c, ok := Find(p, key); ok {
			t.Errorf("%q found as %+v; want it ignored", key, c)
		}
	}
	if _, ok := Find(planstest.NewFake("whsec"), "pro"); ok {
		t.Error("a plan found with a provider that lists none")
	}
	if _, ok := Find(nil, "pro"); ok {
		t.Error("a plan found with no provider")
	}
}

// A kept plan reads back within the hour, and never after it, from the
// future, from a value it didn't write, or once the provider stops
// offering it.
func TestReadForgetsAfterAnHour(t *testing.T) {
	t.Parallel()
	p := chooser{planstest.NewFake("whsec")}
	v := Value("pro", pinned)
	if c, ok := Read(p, v, pinned.Add(59*time.Minute)); !ok || c.Key != "pro" {
		t.Fatalf("within the hour: %+v %v; want pro", c, ok)
	}
	if _, ok := Read(p, v, pinned.Add(61*time.Minute)); ok {
		t.Error("kept after an hour")
	}
	if _, ok := Read(p, v, pinned.Add(-time.Minute)); ok {
		t.Error("kept when picked in the future")
	}
	for _, bad := range []string{"", "pro", "!!.1", Value("gold", pinned), "cHJv.soon"} {
		if c, ok := Read(p, bad, pinned); ok {
			t.Errorf("%q read as %+v; want nothing", bad, c)
		}
	}
	if _, ok := Read(planstest.NewFake("whsec"), v, pinned); ok {
		t.Error("kept once the provider no longer offers it")
	}
}

// First moves the picked item to the front and keeps the others' order.
func TestFirst(t *testing.T) {
	t.Parallel()
	items := []string{"a", "b", "c", "d"}
	id := func(s string) string { return s }
	if !First(items, id, "c") || strings.Join(items, "") != "cabd" {
		t.Fatalf("items %v; want cabd", items)
	}
	if First(items, id, "z") || strings.Join(items, "") != "cabd" {
		t.Fatalf("items %v; want unchanged without the key", items)
	}
}
