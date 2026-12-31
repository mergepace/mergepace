package web

import "testing"

func TestOrgNeedsOrder(t *testing.T) {
	t.Parallel()
	needs := []orgNeed{{Text: "plain"}, {Text: "red", red: true}, {Text: "security"}}
	needs[2].item.First = true
	orgNeedsOrder(needs)
	for i, want := range []string{"security", "red", "plain"} {
		if needs[i].Text != want {
			t.Fatalf("position %d: %q, want %q (%+v)", i, needs[i].Text, want, needs)
		}
	}
}
