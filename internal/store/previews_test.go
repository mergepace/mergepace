package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/deploy"
)

// A commit's preview is saved with its commit, so a restart reads it back
// with no other read (#1523): per repository and commit, in any case, and
// saved again it is replaced.
func TestPreviews(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	head := strings.Repeat("a", 40)
	if _, found, err := db.Preview(ctx, "acme/app", head); err != nil || found {
		t.Fatalf("nothing saved yet: %v %v", found, err)
	}
	p := deploy.Preview{Repo: "Acme/App", Commit: head, State: deploy.PreviewBuilding, Source: "github", At: t0}
	if err := db.SavePreview(ctx, p); err != nil {
		t.Fatal(err)
	}
	p = deploy.Preview{Repo: "Acme/App", Commit: head, State: deploy.PreviewReady, URL: "https://pr-7.example.com", Environment: "preview", Source: "github", At: t0.Add(time.Minute)}
	if err := db.SavePreview(ctx, p); err != nil {
		t.Fatal(err)
	}
	got, found, err := db.Preview(ctx, "ACME/app", strings.ToUpper(head))
	if want := (deploy.Preview{Repo: "ACME/app", Commit: head, State: deploy.PreviewReady, URL: "https://pr-7.example.com", Environment: "preview", Source: "github", At: t0.Add(time.Minute)}); err != nil || !found || got != want {
		t.Fatalf("read back: %+v %v %v", got, found, err)
	}
	other := strings.Repeat("b", 40)
	if err := db.SavePreview(ctx, deploy.Preview{Repo: "acme/app", Commit: other, State: deploy.PreviewFailed, At: t0}); err != nil {
		t.Fatal(err)
	}
	all, err := db.Previews(ctx, "acme/app", []string{strings.ToUpper(head), other, strings.Repeat("c", 40)})
	if err != nil || len(all) != 2 || all[head].State != deploy.PreviewReady || all[other].State != deploy.PreviewFailed {
		t.Fatalf("both: %+v %v", all, err)
	}
	if _, found, _ := db.Preview(ctx, "acme/other", head); found {
		t.Fatal("another repository has the preview")
	}
	if err := db.SavePreview(ctx, deploy.Preview{Repo: "acme/app"}); err == nil {
		t.Fatal("a preview without a commit was saved")
	}
	// A preview that hasn't changed for PreviewKeep is forgotten by the
	// next save of its repository.
	if _, err := db.pool.Exec(ctx, `UPDATE previews SET updated_at = now() - interval '31 days' WHERE commit_sha = $1`, other); err != nil {
		t.Fatal(err)
	}
	if err := db.SavePreview(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := db.Preview(ctx, "acme/app", other); found {
		t.Fatal("an old preview was kept")
	}
}
