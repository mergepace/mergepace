package mergequeue

import (
	"errors"
	"testing"
)

// A pause lifts once its checks aren't required any more, or the CI fact
// was read at another commit; what isn't known lifts nothing.
func TestPauseLifted(t *testing.T) {
	t.Parallel()
	p := Pause{Train: 7, Checks: []string{"cla"}, Base: "c1"}
	is := func(still bool, err error) func() (bool, error) { return func() (bool, error) { return still, err } }
	for name, c := range map[string]struct {
		p     Pause
		ciAt  string
		still func() (bool, error)
		want  bool
	}{
		"nothing changed":        {p, "c1", is(true, nil), false},
		"CI fact not known":      {p, "", is(true, nil), false},
		"CI fact at a new head":  {p, "c2", is(true, nil), true},
		"not required any more":  {p, "c1", is(false, nil), true},
		"required checks unread": {p, "c1", is(false, errors.New("down")), false},
		"no code host to ask":    {p, "c1", nil, false},
		"a pause for no check":   {Pause{Base: "c1"}, "c1", is(true, nil), true},
	} {
		if got := c.p.Lifted(c.ciAt, c.still); got != c.want {
			t.Errorf("%s: lifted %v, want %v", name, got, c.want)
		}
	}
}

func TestPauseWhy(t *testing.T) {
	t.Parallel()
	for want, checks := range map[string][]string{
		"The required check “cla” never ran when changes were tested together (group #7), so that test ended and pull requests merge one by one. To test changes together again, run it on pushes to mergepace/train/** too, or stop requiring it.":                          {"cla"},
		"The required checks “cla”, “lint” and “title” never ran when changes were tested together (group #7), so that test ended and pull requests merge one by one. To test changes together again, run them on pushes to mergepace/train/** too, or stop requiring them.": {"cla", "lint", "title"},
	} {
		if got := (Pause{Train: 7, Checks: checks}).Why(); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}
