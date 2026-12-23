package settings

import (
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

// Turning skills_only off is looser; turning it on, or leaving it, is not.
func TestSkillsOnlyLooser(t *testing.T) {
	t.Parallel()
	on, off := config.Config{SkillsOnly: true}, config.Config{}
	if got := SkillsOnlyLooser(on, off); len(got) != 1 || got[0][:7] != "Looser:" {
		t.Errorf("on to off: %q, want one Looser line", got)
	}
	for name, c := range map[string][2]config.Config{"off to on": {off, on}, "on to on": {on, on}, "off to off": {off, off}} {
		if got := SkillsOnlyLooser(c[0], c[1]); got != nil {
			t.Errorf("%s: %q, want nothing", name, got)
		}
	}
}
