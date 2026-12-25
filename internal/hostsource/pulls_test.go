package hostsource

import (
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
