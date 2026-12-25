package settings

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

// Only off to on is looser; values are read as config reads them.
func TestAboutCodeLooser(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		was, now string
		looser   bool
	}{
		{"off", "on", true},
		{"off", "", true}, // not set is on
		{"Off ", "ON", true},
		{"on", "off", false},
		{"", "off", false},
		{"on", "on", false},
		{"off", "garbled", false}, // a value Mergepace can't read is off
	} {
		got := AboutCodeLooser(tc.was, tc.now)
		if (len(got) > 0) != tc.looser || (tc.looser && !strings.HasPrefix(got[0], "Looser: ")) {
			t.Errorf("%q to %q: %q", tc.was, tc.now, got)
		}
	}
}

// The server's file takes on, off or nothing; anything else is refused
// with what to write instead, and reads as off.
func TestAboutCodeInFile(t *testing.T) {
	t.Parallel()
	for v, on := range map[string]bool{"": true, "on": true, "off": false, " OFF": false} {
		c := config.Default()
		c.Prompts.AboutCode = v
		if err := c.Validate(); err != nil {
			t.Errorf("%q: %v", v, err)
		}
		if c.AboutCodeIn() != on {
			t.Errorf("%q: on %v", v, c.AboutCodeIn())
		}
	}
	c := config.Default()
	c.Prompts.AboutCode = "true"
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "Leave it out for on") {
		t.Errorf("true: %v", err)
	}
	if c.AboutCodeIn() {
		t.Error("a value Mergepace can't read must count as off")
	}
}
