package settings

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

// Turning skills_only off is looser; turning it on, or leaving it, is not.
func TestSkillsOnlyLooser(t *testing.T) {
	t.Parallel()
	on, off := config.Config{SkillsOnly: true}, config.Config{}
	cases := []struct {
		name     string
		old, new config.Config
		looser   bool
	}{{"on to off", on, off, true}, {"off to on", off, on, false}, {"on to on", on, on, false}, {"off to off", off, off, false}}
	for _, c := range cases {
		got := SkillsOnlyLooser(c.old, c.new)
		if c.looser != (len(got) == 1 && strings.HasPrefix(got[0], "Looser:")) || (!c.looser && got != nil) {
			t.Errorf("%s: %q, looser=%v", c.name, got, c.looser)
		}
	}
}
