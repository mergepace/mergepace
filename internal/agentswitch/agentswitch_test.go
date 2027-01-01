package agentswitch

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentswitch/agentswitchtest"
	"github.com/mergepace/mergepace/internal/store"
)

func rig() (*agentswitchtest.Facts, *Switches, func(time.Duration)) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	f := &agentswitchtest.Facts{Saved: map[string]store.ServerFact{"rotation_finished": {Value: "x"}}}
	return f, New(f, func() time.Time { return now }), func(d time.Duration) { now = now.Add(d) }
}

func TestTurnOffAndOn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, s, pass := rig()
	other := New(f, s.now) // another server copy
	if why := s.Stopped(ctx, "one", "One") + other.Stopped(ctx, "one", "One"); why != "" {
		t.Fatalf("on by default, got %q", why)
	}
	if err := s.Turn(ctx, "one", true, "It closed"); err != nil {
		t.Fatal(err)
	}
	if why := s.Stopped(ctx, "one", "One"); !strings.Contains(why, "turned One off") {
		t.Errorf("off: %q", why)
	}
	if why := s.Stopped(ctx, "two", "Two") + s.Stopped(ctx, "", ""); why != "" {
		t.Errorf("another agent, and none: %q", why)
	}
	if off, err := s.All(ctx); err != nil || len(off) != 1 || off["one"].Why != "It closed" || !off["one"].Since.Equal(s.now()) {
		t.Errorf("All = %v, %v", off, err)
	}
	if other.Stopped(ctx, "one", "One") != "" {
		t.Error("the other copy read again before its answer was old")
	}
	pass(fresh)
	if other.Stopped(ctx, "one", "One") == "" {
		t.Error("the other copy never saw the switch")
	}
	if err := s.Turn(ctx, "one", false, "It works again"); err != nil || s.Stopped(ctx, "one", "One") != "" {
		t.Errorf("on again: %v, %q", err, s.Stopped(ctx, "one", "One"))
	}
}

// What was never read stops every agent; an answer once read stays while the
// database is down.
func TestUnreadStopsEveryAgent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, s, pass := rig()
	f.Err = errors.New("down")
	if why := s.Stopped(ctx, "one", "One"); !strings.Contains(why, "couldn't read whether One is turned on") {
		t.Errorf("never read: %q", why)
	}
	if _, err := s.All(ctx); err == nil {
		t.Error("All: no error")
	}
	if f.Reads != 1 {
		t.Errorf("%d reads, want 1 until it is time to try again", f.Reads)
	}
	f.Err = nil
	pass(again)
	if why := s.Stopped(ctx, "one", "One"); why != "" {
		t.Errorf("read again: %q", why)
	}
	f.Err = errors.New("down")
	pass(fresh)
	if why := s.Stopped(ctx, "one", "One"); why != "" {
		t.Errorf("the last answer is gone: %q", why)
	}
	if err := s.Turn(ctx, "one", true, "x"); err == nil {
		t.Error("a save that failed says nothing")
	}
}

func TestNoDatabaseHasEveryAgentOn(t *testing.T) {
	t.Parallel()
	var s *Switches
	if off, err := s.All(context.Background()); off != nil || err != nil || s.Stopped(context.Background(), "one", "One") != "" {
		t.Errorf("%v %v", off, err)
	}
}
