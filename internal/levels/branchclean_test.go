package levels

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
)

// #1647: leftover_branches passes down the levels, off the strictest, then
// a longer wait. It is off unless a level, or the server's file, turns it
// on, and a value Mergepace can't read is off, never the one from above.
func TestLeftoverBranchesLevels(t *testing.T) {
	t.Parallel()
	week, month, off := config.Leftover7, config.Leftover30, config.LeftoverOff
	day := 24 * time.Hour
	at := func(e Entry) *Level { return level(repoRef, one(LeftoverBranches, e)) }
	above := func(e Entry) *Level { return level(orgRef, one(LeftoverBranches, e)) }
	for name, tc := range map[string]struct {
		c    Chain
		want time.Duration
	}{
		"nothing set":                      {Chain{}, 0},
		"on at the repository":             {Chain{Repo: at(set(week))}, 7 * day},
		"on above, inherited":              {Chain{Org: above(set(month)), Repo: level(repoRef, nil)}, 30 * day},
		"off below an on":                  {Chain{Org: above(set(week)), Repo: at(set(off))}, 0},
		"off and locked above":             {Chain{Org: above(setLock(off, Locked)), Repo: at(set(week))}, 0},
		"a floor of off holds":             {Chain{Org: above(setLock(off, Stricter)), Repo: at(set(week))}, 0},
		"a floor of 30 days keeps it long": {Chain{Org: above(setLock(month, Stricter)), Repo: at(set(week))}, 30 * day},
		"a floor lets it be off":           {Chain{Org: above(setLock(week, Stricter)), Repo: at(set(off))}, 0},
		"unreadable is off, not above's":   {Chain{Org: above(set(week)), Repo: at(set("always"))}, 0},
	} {
		if got := LeftoverWait(resolveOK(t, tc.c, server()), config.Default()); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	if _, err := Resolve(Chain{Org: above(set(week)), Repo: at(set(true))}, server()); err == nil {
		t.Error("a value that isn't text was dropped for the one from above")
	}
	if err := above(set("1 day")).Validate(); err == nil || !strings.Contains(err.Error(), "7 days") {
		t.Errorf("saving another value: %v", err)
	}
	fileOn := config.Default()
	fileOn.LeftoverBranches = "on"
	bare := resolveOK(t, Chain{Repo: level(repoRef, nil)}, Level{Ref: serverRef})
	if LeftoverWait(bare, fileOn) != 7*day || LeftoverWait(bare, config.Default()) != 0 {
		t.Error("the server's file doesn't decide when no level sets it")
	}
}

// Turning it on, or a shorter wait, is said to be looser; turning it off,
// or a longer wait, isn't.
func TestLeftoverBranchesPreview(t *testing.T) {
	t.Parallel()
	srv := Level{Ref: serverRef}
	with := func(v string) Chain { return Chain{Repo: level(repoRef, one(LeftoverBranches, set(v)))} }
	week, month, off := with(config.Leftover7), with(config.Leftover30), with(config.LeftoverOff)
	for name, c := range map[string][2]Chain{"off to on": {off, week}, "not set to on": {{Repo: level(repoRef, nil)}, week}, "shorter": {month, week}} {
		got, err := SettingLooser(LeftoverBranches, c[0], c[1], srv)
		if err != nil || len(got) != 1 || !strings.HasPrefix(got[0], "Looser: ") {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	if got, _ := SettingLooser(LeftoverBranches, off, week, srv); !slices.Equal(got, config.LeftoverLooser(config.LeftoverOff, config.Leftover7)) {
		t.Errorf("the preview's words aren't the config's: %q", got)
	}
	for name, c := range map[string][2]Chain{"on to off": {week, off}, "longer": {week, month}} {
		if got, err := SettingLooser(LeftoverBranches, c[0], c[1], srv); err != nil || len(got) != 0 {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
}
