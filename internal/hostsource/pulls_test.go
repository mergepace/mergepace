package hostsource

import (
	"cmp"
	"context"
	"errors"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

// What a merge decision reads comes from the repository's own host, by its ID
// and with its group's connection.
func TestReadsForAMergeDecision(t *testing.T) {
	t.Parallel()
	s, f, k := newForge(t)
	f.AddChange("r-1", 3, "h3", codehost.Files{Paths: []string{"a.go"}})
	f.AddRun("r-1", codehost.Run{SHA: "h3", Result: codehost.RunPassed})
	ctx, r := context.Background(), s.Of("forge.example:acme/apps:web")
	if c, err := r.Change(ctx, 3); err != nil || c.HeadSHA != "h3" {
		t.Errorf("the change: %+v, %v", c, err)
	}
	if p, err := r.Patches(ctx, 3); err != nil || len(p.Files) != 1 || p.Files[0].Path != "a.go" {
		t.Errorf("its files: %+v, %v", p, err)
	}
	if runs, err := r.Runs(ctx, 3, "h3"); err != nil || len(runs) != 1 {
		t.Errorf("its runs: %v, %v", runs, err)
	}
	if got, err := r.About(ctx); err != nil || got.ID != "r-1" {
		t.Errorf("the repository: %+v, %v", got, err)
	}
	if role, err := r.RoleOf(ctx, "nobody"); err != nil || role != codehost.RoleNone {
		t.Errorf("someone unknown there is %q, %v", role, err)
	}

	// Another repository took its path since.
	f.Rename("r-1", "acme/apps/old")
	f.Rename("r-2", "acme/apps/web")
	if got, err := r.About(ctx); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("it reads another repository: %+v, %v", got, err)
	}
	k.lost = true
	if _, err := r.Change(ctx, 3); !errors.Is(err, ErrAccessLost) {
		t.Errorf("with its group's access lost: %v", err)
	}
}

// Whose change it is, is told by the account the person linked on its host.
func TestWhoOpenedAChange(t *testing.T) {
	t.Parallel()
	s, f, k := newForge(t)
	k.linked = map[string][]string{"1 on forge.example": {"70", "71"}, "71 on other.example": {"71"}}
	for n, c := range map[int]codehost.Change{3: {}, 4: {FromFork: true}, 5: {State: codehost.ChangeMerged}, 6: {AuthorID: "9"}} {
		c.Number, c.AuthorID = n, cmp.Or(c.AuthorID, "71")
		c.State = cmp.Or(c.State, codehost.ChangeOpen)
		f.Put("r-1", c, codehost.Files{})
	}
	ctx, r := context.Background(), s.Of("forge.example:acme/apps:web")
	for _, x := range []struct {
		change int
		user   int64
		want   bool
	}{{3, 1, true}, {3, 71, false}, {3, 0, false}, {4, 1, false}, {5, 1, false}, {6, 1, false}} {
		if got, err := r.OpenedBy(ctx, x.change, x.user); err != nil || got != x.want {
			t.Errorf("#%d by user %d: %v, %v; want %v", x.change, x.user, got, err, x.want)
		}
	}
	k.away = true
	if got, err := r.OpenedBy(ctx, 3, 1); err == nil || got {
		t.Errorf("when it can't be read: %v, %v", got, err)
	}
	if err := r.Merge(ctx, 3, "old"); !errors.Is(err, codehost.ErrStale) {
		t.Errorf("merging another commit: %v", err)
	}
	if err := r.ReportCheck(ctx, "h3", codehost.Check{State: codehost.CheckPass}); err != nil {
		t.Error(err)
	}
	if c, ok := f.Checks("r-1", "h3"); !ok || c.State != codehost.CheckPass {
		t.Errorf("its check: %+v, %v", c, ok)
	}
}
