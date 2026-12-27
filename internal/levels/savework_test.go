package levels

import (
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

// #1471: save_work passes down the levels, off the stricter. It is off
// unless a level, or the server's file, turns it on, and a value Mergepace
// can't read is off, never the one from above.
func TestSaveWorkLevels(t *testing.T) {
	t.Parallel()
	on, off := config.SaveWorkOn, config.SaveWorkOff
	at := func(e Entry) *Level { return level(repoRef, one(SaveWork, e)) }
	above := func(e Entry) *Level { return level(orgRef, one(SaveWork, e)) }
	for name, tc := range map[string]struct {
		c    Chain
		want bool
	}{
		"nothing set":                    {Chain{}, false},
		"on at the repository":           {Chain{Repo: at(set(on))}, true},
		"on above, inherited":            {Chain{Org: above(set(on)), Repo: level(repoRef, nil)}, true},
		"off below an on":                {Chain{Org: above(set(on)), Repo: at(set(off))}, false},
		"off and locked above":           {Chain{Org: above(setLock(off, Locked)), Repo: at(set(on))}, false},
		"a floor of off holds":           {Chain{Org: above(setLock(off, Stricter)), Repo: at(set(on))}, false},
		"a floor of on lets it be off":   {Chain{Org: above(setLock(on, Stricter)), Repo: at(set(off))}, false},
		"unreadable is off, not above's": {Chain{Org: above(set(on)), Repo: at(set("sometimes"))}, false},
	} {
		if got := SaveWorkOn(resolveOK(t, tc.c, server()), config.Default()); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	// Another type can't be read as either: no settings then, which the
	// reader takes as off.
	if _, err := Resolve(Chain{Org: above(set(on)), Repo: at(set(true))}, server()); err == nil {
		t.Error("a value that isn't text was dropped for the one from above")
	}
	if err := above(set("maybe")).Validate(); err == nil || !strings.Contains(err.Error(), "on or off") {
		t.Errorf("saving another value: %v", err)
	}
	// No level sets it: the server's file decides.
	fileOn := config.Default()
	fileOn.SaveWork = on
	bare := resolveOK(t, Chain{Repo: level(repoRef, nil)}, Level{Ref: serverRef})
	if !SaveWorkOn(bare, fileOn) || SaveWorkOn(bare, config.Default()) {
		t.Error("the server's file doesn't decide when no level sets it")
	}
}

// Turning it on is said to be looser; turning it off, or the same written
// differently, isn't.
func TestSaveWorkPreview(t *testing.T) {
	t.Parallel()
	srv := Level{Ref: serverRef}
	with := func(v string) Chain { return Chain{Repo: level(repoRef, one(SaveWork, set(v)))} }
	on, off := with(config.SaveWorkOn), with(config.SaveWorkOff)
	for name, before := range map[string]Chain{"off": off, "not set": {Repo: level(repoRef, nil)}} {
		if got, err := SettingLooser(SaveWork, before, on, srv); err != nil || !slices.Equal(got, config.SaveWorkLooser(config.SaveWorkOff, config.SaveWorkOn)) {
			t.Errorf("%s to on: %q, %v", name, got, err)
		}
	}
	for name, c := range map[string][2]Chain{"on to off": {on, off}, "not set to off": {{Repo: level(repoRef, nil)}, off}} {
		if got, err := SettingLooser(SaveWork, c[0], c[1], srv); err != nil || len(got) != 0 {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
}
