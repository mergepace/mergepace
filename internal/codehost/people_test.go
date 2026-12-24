package codehost_test

import (
	"slices"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

func TestStandingOrder(t *testing.T) {
	t.Parallel()

	got := []codehost.Standing{codehost.StandingOutsider, "new", codehost.StandingListed, codehost.StandingContributor}
	slices.SortStableFunc(got, func(a, b codehost.Standing) int { return a.Order() - b.Order() })
	want := []codehost.Standing{codehost.StandingListed, codehost.StandingContributor, "new", codehost.StandingOutsider}
	if !slices.Equal(got, want) {
		t.Errorf("order %q, want %q", got, want)
	}
}

func TestAccountNumber(t *testing.T) {
	t.Parallel()

	for id, want := range map[string]int64{"5": 5, "": 0, "0": 0, "-5": 0, "{aaaa-bbbb}": 0, "99999999999999999999": 0} {
		if got := codehost.AccountNumber(id); got != want {
			t.Errorf("AccountNumber(%q) = %d, want %d", id, got, want)
		}
	}
}
