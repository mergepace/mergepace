package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// save_work is off unless it says on: left out, or a value Mergepace can't
// read, is off, and the server's file is refused with such a value.
func TestSaveWorkIsOffUnlessOn(t *testing.T) {
	t.Parallel()
	for v, want := range map[string]struct{ on, ok bool }{
		"": {ok: true}, "off": {ok: true}, "OFF": {ok: true}, "on": {on: true, ok: true}, " On ": {on: true, ok: true},
		"true": {}, "yes": {}, "sometimes": {},
	} {
		c := Default()
		c.SaveWork = v
		if c.SaveWorkIn() != want.on {
			t.Errorf("save_work %q: on = %v, want %v", v, c.SaveWorkIn(), want.on)
		}
		if err := SaveWorkError(v); (err == nil) != want.ok || err != nil && !strings.Contains(err.Error(), "on or off") {
			t.Errorf("save_work %q: %v", v, err)
		}
	}
	file := func(text string) (Config, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), ".mergepace.yml")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	c, err := file("save_work: on\n")
	if err != nil || !c.SaveWorkIn() {
		t.Errorf("a file with save_work: on: on = %v, %v", c.SaveWorkIn(), err)
	}
	if _, err := file("save_work: maybe\n"); err == nil {
		t.Error("a file with a value that isn't one was taken")
	}
}

// Only turning it on is looser.
func TestSaveWorkLooser(t *testing.T) {
	t.Parallel()
	if got := SaveWorkLooser("", SaveWorkOn); len(got) != 1 || !strings.HasPrefix(got[0], "Looser: ") || !strings.Contains(got[0], "public repository") {
		t.Errorf("off to on: %q", got)
	}
	for _, p := range [][2]string{{SaveWorkOn, ""}, {SaveWorkOn, "on "}, {SaveWorkOff, "yes"}, {"maybe", SaveWorkOff}} {
		if got := SaveWorkLooser(p[0], p[1]); got != nil {
			t.Errorf("%q to %q: %q", p[0], p[1], got)
		}
	}
}
