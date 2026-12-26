package levels

import (
	"maps"
	"slices"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

func effectiveOf(set map[Setting]any) Effective {
	e := Effective{Settings: map[Setting]Resolved{}}
	for s, v := range set {
		e.Settings[s] = Resolved{Value: v, Set: true}
	}
	return e
}

func TestMoves(t *testing.T) {
	t.Parallel()
	base := config.Default()
	server := values(base, nil)
	got := Moves(base, effectiveOf(map[Setting]any{
		ReviewParallel: server[ReviewParallel].(int) + 1, MaxWaiting: server[MaxWaiting].(int) - 1,
		ClaimMinutes: server[ClaimMinutes], FreshBase: !server[FreshBase].(bool), StartsPaused: true, Label: "ours",
	}))
	want := map[Setting]string{ReviewParallel: "up", MaxWaiting: "down", FreshBase: "on"}
	if server[FreshBase].(bool) {
		want[FreshBase] = "off"
	}
	if !maps.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}

func TestNoEffect(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Leases.TTLMinutes = 90
	eff := effectiveOf(map[Setting]any{ClaimMinutes: 90, Label: cfg.Tasks.Label, QAURL: "", ReviewParallel: 9})
	if differ, compared := NoEffect(eff, cfg); len(differ) != 0 || len(compared) != 3 {
		t.Errorf("%v differ of %v, want none of the claim, label and address", differ, compared)
	}
	eff = effectiveOf(map[Setting]any{ClaimMinutes: 45, QAURL: "https://app.example"})
	if differ, _ := NoEffect(eff, cfg); !slices.Equal(differ, []Setting{ClaimMinutes, QAURL}) {
		t.Errorf("%v, want the claim length and the address", differ)
	}
}
