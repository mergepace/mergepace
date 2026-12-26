package keep

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/weakspot"
)

type saves struct {
	days   []weakspot.Day
	starts []launcher.Start
}

func (s *saves) WeakDays(context.Context, store.WeakWho, time.Time, time.Time, time.Time) ([]weakspot.Day, error) {
	return s.days, nil
}

func (s *saves) RecentStarts(_ context.Context, _ string, since time.Time) (out []launcher.Start, _ error) {
	for _, x := range s.starts {
		if !x.At.Before(since) {
			out = append(out, x)
		}
	}
	return out, nil
}

func TestForImprover(t *testing.T) {
	t.Parallel()
	wed := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	st := launcher.Start{ID: "s-2", Repo: "acme/app", Role: launcher.RoleImprover, At: wed}
	before := func(days int) launcher.Start { x := st; x.ID, x.At = "s-1", wed.AddDate(0, 0, -days); return x }
	builder := before(1)
	builder.Role = launcher.RoleBuilder
	for name, c := range map[string]struct {
		who    store.WeakWho
		ours   string
		starts []launcher.Start
		want   int
	}{
		"the first of the week":  {store.WeakWho{Everyone: true}, "Acme/App", []launcher.Start{st, before(3), builder}, 1},
		"the second":             {store.WeakWho{Everyone: true}, "acme/app", []launcher.Start{before(2), st}, 0},
		"another repository":     {store.WeakWho{Everyone: true}, "acme/server", nil, 0},
		"no repository is named": {store.WeakWho{Everyone: true}, "", nil, 0},
		"nothing is counted":     {store.WeakWho{}, "acme/app", nil, 0},
	} {
		db := &saves{starts: c.starts, days: []weakspot.Day{{Workspace: "ws", Repo: "secret/app", Date: weakspot.Today(wed).AddDate(0, 0, -1),
			Spot: weakspot.Spot{Kind: weakspot.PromiseBroken, What: "idle_team"}, Count: 2, Chances: 9}}}
		if got, err := ForImprover(context.Background(), db, db, c.who, st, c.ours); err != nil || len(got) != c.want {
			t.Errorf("%s: %+v, %v; want %d", name, got, err, c.want)
		}
	}
}

func TestLookShape(t *testing.T) {
	t.Parallel()
	got := Kept{Cfg: config.Default(), Files: []string{"a.go", "a_test.go"}, Host: "Some Host"}.Look()
	if want := []string{"host Some Host", "language Go", "no_queue", "small", "tests"}; !slices.Equal(got.Shape.Types(), want) || got.Moved != nil {
		t.Errorf("%q, moved %v; want %q", got.Shape.Types(), got.Moved, want)
	}
}
