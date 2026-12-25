package store

import (
	"context"
	"fmt"
	"github.com/mergepace/mergepace/internal/levels"
	"strings"
	"testing"
	"time"
)

// AuditPage lists one level's entries of the last 400 days, newest first,
// in pages that join up (entries at the same time told apart by ID), with
// the other levels each change wrote its entry at.
func TestAuditPage(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	org := orgRef(appRepo)
	p, err := db.MakeProject(ctx, appRepo.Host, appRepo.OwnerID, "fabrikam", "Mobile app", alice)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddRepo(ctx, p.ID, appRepo, bob); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteProject(ctx, p.ID, alice); err != nil {
		t.Fatal(err)
	}
	// Another level's entries never show.
	if _, err := db.SetSetting(ctx, repoRef(webRepo), alice, levels.ClaimMinutes, 90, 0, "Not the organization's."); err != nil {
		t.Fatal(err)
	}
	list, next, err := db.AuditPage(ctx, org, "", 0)
	if err != nil || next != "" || len(list) != 2 {
		t.Fatalf("organization: %d entries, next %q, %v; want 2 and no next", len(list), next, err)
	}
	if list[0].What != "project deleted" || list[0].By != alice || list[1].What != "project made" {
		t.Fatalf("organization, newest first = %+v", list)
	}
	if len(list[0].Also) != 1 || list[0].Also[0].Kind != levels.Group || list[0].Also[0].Name != "Mobile app" {
		t.Fatalf("the delete's other levels = %+v, want the project", list[0].Also)
	}
	list, _, err = db.AuditPage(ctx, p.Ref(), "", 0)
	if err != nil || len(list) != 3 || list[1].What != "repository added" || list[1].By != bob {
		t.Fatalf("project = %+v, %v", list, err)
	}
	if a := list[1].Also; len(a) != 1 || a[0] != repoRef(appRepo) {
		t.Fatalf("the add's other levels = %+v, want fabrikam/app", a)
	}

	// 120 entries at one level, three of them at the same time: pages of
	// 50, 50 and 20 with no entry twice or missing.
	ref := orgRef(webRepo)
	ref.ID = OrgKey("github.com", "777")
	same := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	for i := range 120 {
		at := time.Now().Add(-time.Duration(i) * time.Minute)
		if i >= 60 && i < 63 {
			at = same
		}
		if _, err := db.pool.Exec(ctx, `INSERT INTO audit (at, by_id, by_login, level_kind, level_key, level_name, what, summary)
			VALUES ($1, '1001', 'alice', 'org', $2, 'acme', 'merge', $3)`, at, ref.ID, fmt.Sprintf("Change %d.", i)); err != nil {
			t.Fatal(err)
		}
	}
	// One past 400 days is left out.
	if _, err := db.pool.Exec(ctx, `INSERT INTO audit (at, by_id, by_login, level_kind, level_key, level_name, what, summary)
		VALUES (now() - interval '401 days', '1001', 'alice', 'org', $1, 'acme', 'merge', 'Too old.')`, ref.ID); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	var sizes []int
	var cursor AuditCursor
	for range 5 {
		page, n, err := db.AuditPage(ctx, ref, cursor, 500)
		if err != nil {
			t.Fatal(err)
		}
		sizes = append(sizes, len(page))
		for i, a := range page {
			if seen[a.Summary] {
				t.Fatalf("%s twice", a.Summary)
			}
			seen[a.Summary] = true
			if i > 0 && (a.At.After(page[i-1].At) || a.At.Equal(page[i-1].At) && a.ID > page[i-1].ID) {
				t.Fatalf("not newest first at %d: %+v after %+v", i, a, page[i-1])
			}
		}
		if cursor = n; cursor == "" {
			break
		}
	}
	if fmt.Sprint(sizes) != "[50 50 20]" || len(seen) != 120 || seen["Too old."] {
		t.Fatalf("pages %v, %d entries (too old shown: %v); want [50 50 20] and 120", sizes, len(seen), seen["Too old."])
	}
	// limit is capped at 50, and the next page goes on from its last.
	first, n, _ := db.AuditPage(ctx, ref, "", 61)
	rest, _, _ := db.AuditPage(ctx, ref, n, 2)
	if len(first) != 50 || first[49].Summary != "Change 49." {
		t.Fatalf("first page: %d, last %q", len(first), first[len(first)-1].Summary)
	}
	if rest[0].Summary != "Change 50." {
		t.Fatalf("next page starts at %q", rest[0].Summary)
	}
	// Pages of one across the entries at the same time.
	var at []AuditLine
	var c AuditCursor
	for {
		page, n, err := db.AuditPage(ctx, ref, c, 1)
		if err != nil {
			t.Fatal(err)
		}
		at = append(at, page...)
		if c = n; c == "" || len(at) > 70 {
			break
		}
	}
	got := map[string]bool{}
	for _, a := range at[59:63] {
		got[a.Summary] = true
	}
	if !got["Change 60."] || !got["Change 61."] || !got["Change 62."] {
		t.Fatalf("pages of one around the same time miss some: %+v", at[58:64])
	}
	// A cursor AuditPage didn't give starts from the newest.
	if page, _, err := db.AuditPage(ctx, ref, "x-y", 1); err != nil || len(page) != 1 || page[0].Summary != "Change 0." {
		t.Fatalf("bad cursor: %+v, %v", page, err)
	}
}

// AuditCursorBefore starts a page at the newest entry before its time: one
// at that very time is left out, one a microsecond earlier is in.
func TestAuditCursorBefore(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	ref := orgRef(appRepo)
	to := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	for i, at := range []time.Time{to.Add(time.Minute), to, to.Add(-time.Microsecond), to.Add(-time.Hour)} {
		if _, err := db.pool.Exec(ctx, `INSERT INTO audit (at, by_id, by_login, level_kind, level_key, level_name, what, summary)
			VALUES ($1, '1001', 'alice', 'org', $2, 'fabrikam', 'merge', $3)`, at, ref.ID, fmt.Sprintf("Change %d.", i)); err != nil {
			t.Fatal(err)
		}
	}
	list, _, err := db.AuditPage(ctx, ref, AuditCursorBefore(to), 0)
	if err != nil || len(list) != 2 || list[0].Summary != "Change 2." || list[1].Summary != "Change 3." {
		t.Fatalf("before %s: %+v, %v; want changes 2 and 3", to, list, err)
	}
}

// A launcher removed with its secret (the app uninstalled) leaves an
// entry that says how many, never the secret.
func TestAuditPageNoSecret(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	fabrikamOrg(t, db)
	if _, err := db.pool.Exec(ctx, `INSERT INTO launchers (id, repo, kind, role, url, secret, created, created_by, host, repo_id, level_kind, level_key)
		VALUES ('l-org', 'fabrikam', 'webhook', 'builder', 'https://hooks.example.com/start', 's3cret-of-l-org'::bytea, now(), 'octo', 'github.com', '', 'org', $1)`,
		OrgKey(appRepo.Host, appRepo.OwnerID)); err != nil {
		t.Fatal(err)
	}
	if err := db.UninstallHostOrg(ctx, appRepo.Host, appRepo.OwnerID, "fabrikam", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	list, _, err := db.AuditPage(ctx, orgRef(appRepo), "", 0)
	if err != nil || len(list) != 2 || list[0].What != "launcher secrets deleted" {
		t.Fatalf("audit = %+v, %v", list, err)
	}
	for _, a := range list {
		if strings.Contains(a.Summary, "s3cret") {
			t.Fatalf("a secret in the audit: %q", a.Summary)
		}
	}
	if !strings.Contains(list[0].Summary, "1 ") {
		t.Fatalf("summary %q doesn't say how many", list[0].Summary)
	}
}
