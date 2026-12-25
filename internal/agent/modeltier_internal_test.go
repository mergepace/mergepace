package agent

import "testing"

// tierAdapter is an adapter that reads every model as one tier.
type tierAdapter struct {
	Adapter
	tier string
}

func (a tierAdapter) ModelTier(string) string { return a.tier }

// Two adapters that read one model as different tiers: not known, so the
// connection counts as standard rather than the stronger reading (#21).
// An adapter that doesn't know the model, or answers something that isn't
// a tier, leaves the others' answer.
func TestTierOfModelAgreesOrUnknown(t *testing.T) {
	t.Parallel()
	light, strong, unknown, odd := tierAdapter{tier: "light"}, tierAdapter{tier: "strong"}, tierAdapter{}, tierAdapter{tier: "huge"}
	for _, c := range []struct {
		adapters []Adapter
		want     string
	}{
		{[]Adapter{light}, "light"},
		{[]Adapter{light, unknown, odd}, "light"},
		{[]Adapter{light, light}, "light"},
		{[]Adapter{light, strong}, ""},
		{[]Adapter{unknown}, ""},
		{nil, ""},
	} {
		if got := tierOfModel("some-model", c.adapters); got != c.want {
			t.Errorf("%v: got %q, want %q", c.adapters, got, c.want)
		}
	}
	if got := tierOfModel("  ", []Adapter{light}); got != "" {
		t.Errorf("an empty model read as %q", got)
	}
}
