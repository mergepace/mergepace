package taskhelp

import "testing"

func TestPlaces(t *testing.T) {
	t.Parallel()
	for p, want := range map[Place]string{
		{Key: "ENG", Name: "Engine"}:   "Engine (ENG)",
		{Key: "ENG", Name: "eng"}:      "ENG",
		{Key: "ENG"}:                   "ENG",
		{Key: "ENG", Name: "a\u202eb"}: "ENG",
	} {
		if got := p.String(); got != want {
			t.Errorf("%+v = %q, want %q", p, got, want)
		}
	}
	many := make([]Place, 12)
	for i := range many {
		many[i].Key = string(rune('A' + i))
	}
	for want, places := range map[string][]Place{
		"It can't see any team.":                                     nil,
		"Teams it can see: A, B.":                                    many[:2],
		"Teams it can see: A, B, C, D, E, F, G, H, I, J and 2 more.": many,
	} {
		if got := CanSee("team", places); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
