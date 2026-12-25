package store

import (
	"bytes"
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// #3162: stored answers are read back by API address, installation and
// path only; an older answer never replaces a newer one; uses are noted;
// rows unused for a while go; the table stays within its bounds, least
// recently used dropped first.
func TestGitHubAnswersSaveAndRead(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	bounds := GitHubCacheBounds{Rows: 100, Bytes: 1 << 20, Unused: 24 * time.Hour}
	save := func(at time.Time, put, used []GitHubAnswer) {
		t.Helper()
		if err := db.SaveGitHubAnswers(ctx, put, used, at, bounds); err != nil {
			t.Fatal(err)
		}
	}
	get := func(api, inst, path string) (string, string, bool) {
		t.Helper()
		etag, body, ok, err := db.GitHubAnswer(ctx, api, inst, path)
		if err != nil {
			t.Fatal(err)
		}
		return etag, string(body), ok
	}
	const api = "https://api.github.com"
	a := GitHubAnswer{API: api, Installation: "installation:acme", Path: "/repos/acme/app", ETag: `"v2"`, Body: []byte(`{"v":2}`), Saved: now, Used: now}
	save(now, []GitHubAnswer{a}, nil)
	if etag, body, ok := get(api, "installation:acme", "/repos/acme/app"); !ok || etag != `"v2"` || body != `{"v":2}` {
		t.Fatalf("read back %q %q %v", etag, body, ok)
	}
	// Another installation, API address or path: nothing.
	for _, k := range [][3]string{{api, "installation:other", a.Path}, {api, "token", a.Path}, {"https://ghe.example/api/v3", a.Installation, a.Path}, {api, a.Installation, a.Path + "?page=2"}} {
		if _, _, ok := get(k[0], k[1], k[2]); ok {
			t.Fatalf("%v answered with acme's row", k)
		}
	}
	// An older answer (another copy's, written late) doesn't replace it.
	old := a
	old.ETag, old.Body, old.Saved = `"v1"`, []byte(`{"v":1}`), now.Add(-time.Minute)
	save(now, []GitHubAnswer{old}, nil)
	if etag, _, _ := get(api, a.Installation, a.Path); etag != `"v2"` {
		t.Fatalf("an older answer replaced a newer one: %q", etag)
	}
	newer := a
	newer.ETag, newer.Body, newer.Saved = `"v3"`, []byte(`{"v":3}`), now.Add(time.Minute)
	save(now, []GitHubAnswer{newer}, nil)
	if etag, body, _ := get(api, a.Installation, a.Path); etag != `"v3"` || body != `{"v":3}` {
		t.Fatalf("a newer answer wasn't saved: %q %q", etag, body)
	}

	// A use keeps a row past the unused time; the other goes.
	b := GitHubAnswer{API: api, Installation: "installation:acme", Path: "/repos/acme/b", ETag: `"b"`, Body: []byte(`{}`), Saved: now, Used: now}
	save(now, []GitHubAnswer{b}, nil)
	later := now.Add(20 * time.Hour)
	save(later, nil, []GitHubAnswer{{API: api, Installation: a.Installation, Path: a.Path, Used: later}})
	save(now.Add(25*time.Hour), nil, nil)
	if _, _, ok := get(api, a.Installation, a.Path); !ok {
		t.Fatal("a row used 5 hours ago was deleted")
	}
	if _, _, ok := get(api, b.Installation, b.Path); ok {
		t.Fatal("a row unused for 25 hours was kept")
	}

	// Bounds: rows, then bytes, the least recently used dropped first.
	at := now.Add(30 * time.Hour)
	var many []GitHubAnswer
	for i := 0; i < 120; i++ {
		u := at.Add(time.Duration(i) * time.Second)
		many = append(many, GitHubAnswer{API: api, Installation: "installation:acme", Path: "/repos/acme/r" + strconv.Itoa(i), ETag: `"e"`, Body: []byte(`{}`), Saved: u, Used: u})
	}
	save(at.Add(time.Hour), many, nil)
	var n, size int
	if err := db.pool.QueryRow(ctx, `SELECT count(*), coalesce(sum(size), 0) FROM github_cache`).Scan(&n, &size); err != nil {
		t.Fatal(err)
	}
	if n != 100 {
		t.Fatalf("%d rows kept; want 100", n)
	}
	if _, _, ok := get(api, "installation:acme", "/repos/acme/r19"); ok {
		t.Fatal("a least recently used row was kept over the bound")
	}
	if _, _, ok := get(api, "installation:acme", "/repos/acme/r20"); !ok {
		t.Fatal("a row within the bound was dropped")
	}
	big := bytes.Repeat([]byte("x"), 400<<10)
	at = at.Add(2 * time.Hour)
	var bigs []GitHubAnswer
	for i := 0; i < 3; i++ {
		u := at.Add(time.Duration(i) * time.Second)
		bigs = append(bigs, GitHubAnswer{API: api, Installation: "installation:acme", Path: "/repos/acme/big" + strconv.Itoa(i), ETag: `"e"`, Body: big, Saved: u, Used: u})
	}
	save(at, bigs, nil)
	if err := db.pool.QueryRow(ctx, `SELECT count(*), coalesce(sum(size), 0) FROM github_cache`).Scan(&n, &size); err != nil {
		t.Fatal(err)
	}
	if size > bounds.Bytes {
		t.Fatalf("%d bytes kept; want at most %d", size, bounds.Bytes)
	}
	if _, _, ok := get(api, "installation:acme", "/repos/acme/big0"); ok {
		t.Fatal("the least recently used large answer was kept over the byte bound")
	}
	if _, _, ok := get(api, "installation:acme", "/repos/acme/big2"); !ok {
		t.Fatal("the most recently used answer was dropped")
	}
}

// #3239: "Delete this account's data" removes the organization's
// cached GitHub answers, in batches, and leaves other organizations' alone.
func TestDeleteOrgGitHubAnswers(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	var put []GitHubAnswer
	for _, inst := range []string{"installation:acme", "installation:acme-two", "token"} {
		for i := range 5 {
			put = append(put, GitHubAnswer{API: "https://api.github.com", Installation: inst, Path: "/repos/x/app/pulls/" + strconv.Itoa(i),
				ETag: `"e"`, Body: []byte(`{}`), Saved: now, Used: now})
		}
	}
	bounds := GitHubCacheBounds{Rows: 100, Bytes: 1 << 20, Unused: 24 * time.Hour}
	if err := db.SaveGitHubAnswers(ctx, put, nil, now, bounds); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "Acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	for range orgDeleteBatchCap {
		d, _, err := db.DeleteOrgBatch(ctx, now, 2)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Finished.IsZero() {
			break
		}
	}
	rows, err := db.pool.Query(ctx, `SELECT installation, count(*) FROM github_cache GROUP BY installation ORDER BY installation`)
	if err != nil {
		t.Fatal(err)
	}
	type c struct {
		inst string
		n    int
	}
	got, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (c, error) {
		var x c
		return x, r.Scan(&x.inst, &x.n)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != (c{"installation:acme-two", 5}) || got[1] != (c{"token", 5}) {
		t.Errorf("left %v, want only installation:acme-two's and token's 5 each", got)
	}
}
