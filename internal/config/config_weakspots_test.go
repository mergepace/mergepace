package config

import (
	"strings"
	"testing"
)

func TestWeakSpots(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		w   WeakSpots
		on  bool
		err string
	}{
		"nothing set":      {},
		"our own":          {w: WeakSpots{Own: []string{"Acme Inc"}, Tasks: true}, on: true},
		"everyone":         {w: WeakSpots{Everyone: true}, on: true},
		"a repository":     {w: WeakSpots{Own: []string{"acme/app"}}, on: true, err: "never a repository"},
		"an empty name":    {w: WeakSpots{Own: []string{" "}}, err: "weak_spots.own"},
		"tasks of nothing": {w: WeakSpots{Tasks: true}, err: "weak_spots.tasks needs"},
		"too many":         {w: WeakSpots{Own: make([]string, MaxWeakSpotsOwn+1)}, err: "can list 100"},
	} {
		if got := c.w.On(); got != c.on {
			t.Errorf("%s: on %v", name, got)
		}
		err := WeakSpotsError(c.w)
		if (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: %v, want %q", name, err, c.err)
		}
	}
	if Default().WeakSpots.On() {
		t.Error("a server counts weak spots without being asked")
	}
}
