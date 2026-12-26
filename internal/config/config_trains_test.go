package config

import (
	"strings"
	"testing"
)

// merge.trains_at_once (#1170): auto (2) or 1 to 4, read from the file; a
// value that isn't one is refused, and one that can't be read counts as 1.
func TestTrainsAtOnce(t *testing.T) {
	t.Parallel()
	if got := Default().TrainsAtOnce(); got != AutoTrainsAtOnce {
		t.Errorf("default: %d at once, want %d", got, AutoTrainsAtOnce)
	}
	for _, c := range []struct {
		file string
		want int
		bad  bool
	}{
		{"merge:\n  trains_at_once: auto\n", 2, false},
		{"merge:\n  trains_at_once: 1\n", 1, false},
		{"merge:\n  trains_at_once: 4\n", 4, false},
		{"merge:\n  trains_at_once: 5\n", 0, true},
		{"merge:\n  trains_at_once: many\n", 0, true},
		{"merge:\n  trains_at_once: [2]\n", 0, true},
	} {
		cfg, err := parse(Default(), ".mergepace.yml", []byte(c.file))
		if err == nil {
			err = cfg.Validate()
		}
		if c.bad {
			if err == nil || !strings.Contains(err.Error(), "trains_at_once") {
				t.Errorf("%q: %v, want it refused", c.file, err)
			}
			continue
		}
		if err != nil || cfg.TrainsAtOnce() != c.want {
			t.Errorf("%q: %d at once (%v), want %d", c.file, cfg.TrainsAtOnce(), err, c.want)
		}
	}
	for v, want := range map[string]int{"": 2, " AUTO ": 2, "3": 3, "0": 1, "9": 1, "x": 1} {
		if got := TrainsAtOnceOf(v); got != want {
			t.Errorf("TrainsAtOnceOf(%q) = %d, want %d", v, got, want)
		}
	}
}

// The server's lock: locked keeps the server's value; stricter lets a
// repository only run fewer at once.
func TestLockedTrainsAtOnce(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		mode, server, own, want string
	}{
		{"open", "2", "4", "4"},
		{"locked", "2", "1", "2"},
		{"stricter", "2", "1", "1"},
		{"stricter", "2", "4", "2"},
		{"stricter", "auto", "3", "auto"},
	} {
		base := Default()
		base.Train.AtOnce = c.server
		base.Lock = Lock{Modes: map[string]string{"merge.trains_at_once": c.mode}}
		if got := base.LockedTrain(Train{AtOnce: c.own}).AtOnce; got != c.want {
			t.Errorf("%s, server %s, own %s: %s, want %s", c.mode, c.server, c.own, got, c.want)
		}
	}
}
