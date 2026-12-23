package route

import (
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
)

// The list read once gives each task the tier it gets on its own, whatever
// tasks came before it, and tidies the list and the label names the same.
func TestTiersReadOnce(t *testing.T) {
	t.Parallel()
	risky := append([]string{" /Internal/Web/** ", "", "deploy/prod/**"}, mergerule.Sensitive...)
	tier := newTiers(risky, " hard ", "")
	for _, c := range []struct {
		labels, paths []string
		want          string
	}{
		{nil, []string{"internal/web/page.go"}, TierStrong},
		{nil, []string{"internal/**"}, TierStrong},
		{nil, []string{"internal/w*/**"}, TierStrong},
		{nil, []string{"deploy/*"}, TierStrong},
		{nil, []string{"internals/a.go"}, TierStandard},
		{nil, []string{"docs/a.md"}, TierLight},
		{[]string{"HARD"}, []string{"docs/a.md"}, TierStrong},
		{[]string{LightLabel}, []string{"lib/a.go"}, TierLight},
		{nil, nil, TierStandard},
		{nil, []string{"."}, TierStrong},
	} {
		if got := tier.of(c.labels, c.paths); got != c.want {
			t.Errorf("of(%v, %v) = %q, want %q", c.labels, c.paths, got, c.want)
		}
		if got := TaskTier(c.labels, c.paths, risky, " hard ", ""); got != c.want {
			t.Errorf("TaskTier(%v, %v) = %q, want %q", c.labels, c.paths, got, c.want)
		}
	}
}
