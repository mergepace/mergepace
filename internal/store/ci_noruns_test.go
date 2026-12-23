package store

import (
	"context"
	"testing"
	"time"
)

// An app noted for a repository is read back for it alone, by host and
// repository in any case, keeps its first time, and a clear removes it.
func TestNoRunApps(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	read := func(host, repo string) []NoRunApp {
		t.Helper()
		got, err := db.NoRunApps(ctx, host, repo)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := read("github.com", "acme/app"); len(got) != 0 {
		t.Fatalf("before any note: %+v", got)
	}
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	apps := []NoRunApp{{ID: 7, Slug: "pages", Name: "Cloudflare Pages"}, {ID: 0, Slug: "nobody"}, {ID: 3, Slug: "lint"}}
	if err := db.NoteNoRunApps(ctx, "GitHub.com", "Acme/App", apps, t0); err != nil {
		t.Fatal(err)
	}
	if err := db.NoteNoRunApps(ctx, "github.com", "acme/app", apps[:1], t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got := read("github.com", "acme/app")
	if len(got) != 2 || got[0].ID != 3 || got[1].ID != 7 || got[1].Name != "Cloudflare Pages" || !got[1].At.Equal(t0) {
		t.Fatalf("noted: %+v, want apps 3 and 7, 7 noted at %v", got, t0)
	}
	if got := read("github.com", "acme/web"); len(got) != 0 {
		t.Fatalf("another repository: %+v", got)
	}
	if got := read("ghe.example.com", "acme/app"); len(got) != 0 {
		t.Fatalf("another host: %+v", got)
	}
	if err := db.ClearNoRunApps(ctx, "github.com", "ACME/app", []int64{7, 99}); err != nil {
		t.Fatal(err)
	}
	if got := read("github.com", "acme/app"); len(got) != 1 || got[0].ID != 3 {
		t.Fatalf("after clearing 7: %+v, want only 3", got)
	}
}

// A repository keeps at most MaxNoRunApps notes: the rest are still
// waited for.
func TestNoRunAppsCapped(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	var apps []NoRunApp
	for i := range MaxNoRunApps + 5 {
		apps = append(apps, NoRunApp{ID: int64(i + 1)})
	}
	if err := db.NoteNoRunApps(ctx, "github.com", "acme/app", apps, time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	got, err := db.NoRunApps(ctx, "github.com", "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != MaxNoRunApps {
		t.Fatalf("kept %d, want %d", len(got), MaxNoRunApps)
	}
}
