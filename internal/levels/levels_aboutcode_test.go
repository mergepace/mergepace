package levels

import (
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

// What agents know about your code passes down the levels: nearest wins, a
// lock stops changes below, a floor of off wins over on, and a value
// Mergepace can't read counts as off.
func TestAboutCodeLevels(t *testing.T) {
	t.Parallel()
	on, off := config.AboutCodeOn, config.AboutCodeOff
	for _, tc := range []struct {
		name string
		c    Chain
		want bool
	}{
		{"server's", Chain{}, true},
		{"off at the repository", Chain{Repo: level(repoRef, one(AboutCode, set(off)))}, false},
		{"off at the workspace, inherited", Chain{Org: level(orgRef, one(AboutCode, set(off))), Repo: level(repoRef, nil)}, false},
		{"off and locked at the workspace", Chain{Org: level(orgRef, one(AboutCode, setLock(off, Locked))), Repo: level(repoRef, one(AboutCode, set(on)))}, false},
		{"a floor of off wins over on", Chain{Org: level(orgRef, one(AboutCode, setLock(off, Stricter))), Repo: level(repoRef, one(AboutCode, set(on)))}, false},
		{"a floor of on lets it be off", Chain{Org: level(orgRef, one(AboutCode, setLock(on, Stricter))), Repo: level(repoRef, one(AboutCode, set(off)))}, false},
		{"on below a workspace's off", Chain{Org: level(orgRef, one(AboutCode, set(off))), Repo: level(repoRef, one(AboutCode, set(on)))}, true},
		{"unreadable is off", Chain{Repo: level(repoRef, one(AboutCode, set("sometimes")))}, false},
	} {
		eff := resolveOK(t, tc.c, server())
		if got := AboutCodeOn(eff, config.Default()); got != tc.want {
			t.Errorf("%s: %v, want %v (%+v)", tc.name, got, tc.want, eff.Get(AboutCode))
		}
	}
	// A value of another type is refused, never dropped for the server's on.
	if _, err := Resolve(Chain{Repo: level(repoRef, one(AboutCode, set(false)))}, server()); err == nil {
		t.Error("a value of another type must be refused")
	}
	if err := level(orgRef, one(AboutCode, set("maybe"))).Validate(); err == nil || !strings.Contains(err.Error(), "on or off") {
		t.Errorf("Validate: %v", err)
	}
}

// No level sets it: the server file's value, and not set there is on.
func TestAboutCodeServerFile(t *testing.T) {
	t.Parallel()
	eff := resolveOK(t, Chain{Repo: level(repoRef, nil)}, Level{Ref: serverRef})
	fileOff := config.Default()
	fileOff.Prompts.AboutCode = "OFF"
	fileOdd := config.Default()
	fileOdd.Prompts.AboutCode = "yes"
	if !AboutCodeOn(eff, config.Default()) || AboutCodeOn(eff, fileOff) || AboutCodeOn(eff, fileOdd) {
		t.Fatal("not set is on; the file's off, or a value it can't read, is off")
	}
	onAtRepo := resolveOK(t, Chain{Repo: level(repoRef, one(AboutCode, set(config.AboutCodeOn)))}, Level{Ref: serverRef})
	if !AboutCodeOn(onAtRepo, fileOff) {
		t.Fatal("an open server file's off is only a default")
	}
}

// Turning it on again is listed as looser; turning it off, or a change
// that reads the same, isn't.
func TestAboutCodePreview(t *testing.T) {
	t.Parallel()
	srv := Level{Ref: serverRef}
	none := Chain{Repo: level(repoRef, nil)}
	off := Chain{Repo: level(repoRef, one(AboutCode, set(config.AboutCodeOff)))}
	on := Chain{Repo: level(repoRef, one(AboutCode, set(config.AboutCodeOn)))}
	for name, pair := range map[string][2]Chain{"off to on": {off, on}, "off to not set": {off, none}} {
		got, err := SettingLooser(AboutCode, pair[0], pair[1], srv)
		if err != nil || len(got) != 1 || !strings.HasPrefix(got[0], "Looser: builders and reviewers are told about this repository's code again") {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	for name, pair := range map[string][2]Chain{"on to off": {on, off}, "not set to off": {none, off}, "not set to on": {none, on}} {
		if got, err := SettingLooser(AboutCode, pair[0], pair[1], srv); err != nil || len(got) != 0 {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	p, err := MovePreview(Move{Repo: "acme/app", Before: on, After: off}, srv)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(p.Lines, "What agents know about your code: was on, now off.") {
		t.Fatalf("turning it off, in words:\n%s", strings.Join(p.Lines, "\n"))
	}
}
