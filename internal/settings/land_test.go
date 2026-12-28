package settings

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

// Turning the landing label on, or another one, is looser; turning it off
// or changing only its case isn't.
func TestLandLooser(t *testing.T) {
	t.Parallel()
	with := func(l string) config.Config {
		c := config.Default()
		c.Merging.LandLabel = l
		return c
	}
	for _, tc := range []struct {
		from, to string
		looser   bool
	}{{"", "land", true}, {"land", "ship", true}, {"land", "", false}, {"land", "Land", false}, {"", "", false}} {
		got := LandLooser(with(tc.from), with(tc.to))
		if (len(got) == 1) != tc.looser || tc.looser && (!strings.HasPrefix(got[0], "Looser: ") || !strings.Contains(got[0], tc.to)) {
			t.Errorf("%q to %q: %q, want looser %v", tc.from, tc.to, got, tc.looser)
		}
	}
}

// merging.land_label is off unless set, by the server or the repository;
// "" turns the server's off, the server's lock keeps its own, and a label
// that can't be used, or is the question label, is off.
func TestLandLabelInForce(t *testing.T) {
	t.Parallel()
	p := func(s string) *string { return &s }
	for name, tc := range map[string]struct {
		server string
		own    *string
		locked bool
		st     Settings
		want   string
	}{
		"off by default":            {},
		"the server's":              {server: "land", want: "land"},
		"its own":                   {own: p(" Ship it "), want: "Ship it"},
		"off for the repository":    {server: "land", own: p("")},
		"the server's lock":         {server: "land", own: p("ship"), locked: true, want: "land"},
		"off under the lock":        {own: p("ship"), locked: true},
		"with a comma":              {own: p("a,b")},
		"too long":                  {own: p(strings.Repeat("x", 51))},
		"the question label":        {own: p("Needs-Answer")},
		"the repository's question": {own: p("ask"), st: Settings{QuestionLabel: "ask"}},
	} {
		base := config.Default()
		base.Merging.LandLabel = tc.server
		if tc.locked {
			base.Lock.Merge.Mode = config.LockLocked
		}
		st := From("acme/app", base)
		if tc.st.QuestionLabel != "" {
			st.QuestionLabel = tc.st.QuestionLabel
		}
		st.LandLabel = tc.own
		if got := st.Clean().Apply(base).Merging.LandLabel; got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

// A label that can't be used is refused when a person saves it.
func TestLandLabelRefused(t *testing.T) {
	t.Parallel()
	for label, ok := range map[string]bool{"land": true, "": true, "a,b": false, "needs-answer": false} {
		st := From("acme/app", config.Default())
		st.LandLabel = &label
		if err := st.Clean().Validate(); (err == nil) != ok {
			t.Errorf("%q: %v, want it saved %v", label, err, ok)
		}
	}
}
