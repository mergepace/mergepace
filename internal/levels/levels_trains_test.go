package levels

import (
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/settings"
)

// merge.trains_at_once at every level (#1170): a repository's own value
// wins while the level above leaves it open; under "stricter" it may only
// run fewer at once; one Mergepace can't read counts as 1.
func TestTrainsAtOnceLevels(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		org, own Entry
		want     string
	}{
		{"own value", set("auto"), set("4"), "4"},
		{"stricter above, fewer", setLock("2", Stricter), set("1"), "1"},
		{"stricter above, more", setLock("2", Stricter), set("4"), "2"},
		{"stricter above auto, 2", setLock(config.TrainsAtOnceAuto, Stricter), set("2"), config.TrainsAtOnceAuto},
		{"locked above", setLock("1", Locked), set("3"), "1"},
	} {
		chain := Chain{Org: level(orgRef, one(TrainsAtOnce, c.org)), Repo: level(repoRef, one(TrainsAtOnce, c.own))}
		if got := resolveOK(t, chain, server()).Get(TrainsAtOnce).Value; got != c.want {
			t.Errorf("%s: %v, want %s", c.name, got, c.want)
		}
	}
	d, ok := Lookup(TrainsAtOnce)
	if !ok || d.fix("many") != "1" || d.fix(" 3 ") != "3" {
		t.Errorf("a value that can't be read: %v", d.fix("many"))
	}
}

// What a level holds for a server's file, and what a repository's saved
// settings get from its level.
func TestTrainsAtOnceInForce(t *testing.T) {
	t.Parallel()
	c := config.Default()
	for v, want := range map[string]string{"": config.TrainsAtOnceAuto, "auto": config.TrainsAtOnceAuto, "3": "3", "7": "1"} {
		c.Train.AtOnce = v
		if got := TrainsAtOnceInForce(c); got != want {
			t.Errorf("%q: %q, want %q", v, got, want)
		}
	}
	lvl := Level{Ref: repoRef, Settings: one(TrainsAtOnce, set("3"))}
	if st := Overlay(settings.Settings{}, lvl, config.Default()); st.TrainsAtOnce != "3" {
		t.Errorf("overlaid: %q, want 3", st.TrainsAtOnce)
	}
}
