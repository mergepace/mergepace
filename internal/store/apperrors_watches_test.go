package store

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
)

// The task's page and the Report read watches in every state, of one
// repository only.
func TestAppErrorWatchesAll(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	for i, state := range []string{apperrors.Watching, apperrors.Fixed} {
		w := apperrors.Watch{Ref: "err-" + state, By: apperrors.FixBy, Kinds: []string{"err-" + state}, Commit: "c" + state,
			MergedAt: t0, State: state, Since: t0.Add(time.Duration(i) * time.Hour)}
		if _, err := db.StartErrorWatch(ctx, "acme/app", w); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.AppErrorWatchesAll(ctx, "Acme/App")
	if err != nil || len(got) != 2 || got[0].State != apperrors.Fixed || got[1].State != apperrors.Watching {
		t.Fatalf("watches: %+v %v", got, err)
	}
	if got, err := db.AppErrorWatchesAll(ctx, "acme/other"); err != nil || len(got) != 0 {
		t.Fatalf("another repository: %+v %v", got, err)
	}
}
