package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
)

// The must-read mark, version choice and files are saved with a level's
// references, read back after a restart, and changed by a later save.
func TestReferencesSaveTheMark(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	doc := webRef(1)
	doc.MustRead, doc.Version, doc.Files, doc.Roles = true, agentrules.VersionStay, []string{"internal/store/**"}, []string{"builder"}
	for _, level := range []struct{ level, at string }{{RefLevelRepository, "acme/app"}, {RefLevelServer, ""}, {RefLevelOrganization, RefAt("acme", "github.com:5")}} {
		if _, err := db.SaveReferences(ctx, level.level, level.at, []agentrules.Reference{doc, webRef(2)}, now); err != nil {
			t.Fatalf("%s: %v", level.level, err)
		}
		got, err := db.References(ctx, level.level, level.at)
		if err != nil || len(got) != 2 {
			t.Fatalf("%s: %v, %v", level.level, got, err)
		}
		if r := got[0].Reference; !r.MustRead || !r.Stays() || !slices.Equal(r.Files, doc.Files) || !slices.Equal(r.Roles, doc.Roles) {
			t.Fatalf("%s: saved %+v; want the mark, stay, its files and roles", level.level, r)
		}
		if r := got[1].Reference; r.MustRead || r.Stays() || r.Files != nil {
			t.Fatalf("%s: an unmarked one is %+v", level.level, r)
		}
	}
	off := doc
	off.MustRead, off.Version, off.Files = false, "", nil
	if changed, err := db.SaveReferences(ctx, RefLevelRepository, "acme/app", []agentrules.Reference{off}, now); err != nil || !changed {
		t.Fatalf("unmark: %v, %v", changed, err)
	}
	got, _ := db.References(ctx, RefLevelRepository, "acme/app")
	if len(got) != 1 || got[0].MustRead || got[0].Stays() || got[0].Files != nil {
		t.Fatalf("after unmarking: %+v", got)
	}
}

// A reference that stays on its version is never moved by a push, even to
// a protected branch: the newer version is held, offered to a person.
func TestReferenceStayNeverMoves(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	c := context.Background()
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	guide := agentrules.Reference{Source: "git", Address: "acme/handbook:docs/rules.md", Title: "Rules", MustRead: true, Version: agentrules.VersionStay}
	if _, err := db.SaveReferences(c, RefLevelRepository, "acme/app", []agentrules.Reference{guide}, now); err != nil {
		t.Fatal(err)
	}
	refs, _ := db.References(c, RefLevelRepository, "acme/app")
	id := refs[0].ID
	next := func(r StoredReference, pinned bool) time.Time {
		return agentrules.NextRead(r.ID, sources.ChangesEvent, pinned, now)
	}
	if _, _, err := db.ReadReference(c, id, readAs("c1", "one"), MovedByPush, next, now, true); err != nil {
		t.Fatal(err)
	}
	if err := db.NoteReferencePush(c, []int64{id}, ReferencePush{Head: "c2", By: "push to protected main by octo"}, now); err != nil {
		t.Fatal(err)
	}
	r, _, err := db.ReadReference(c, id, readAs("c2", "two"), MovedByPush, next, now, true)
	if err != nil || r.Pin != "c1" || r.HeldPin != "c2" || r.State != agentrules.StateHeld {
		t.Fatalf("stay after a protected push: %+v, %v; want c1 served and c2 offered", r.Pinned, err)
	}
}

// At most 3 versions of a reference are kept, and only while a claim or
// pull request uses them: past 3, the oldest one's uses move to the newest
// and say so; once nothing uses a version, its text goes.
func TestReferenceVersionsKeptWhileUsed(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	c := context.Background()
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	keep := func(by, version string, at time.Time) []VersionMove {
		t.Helper()
		moves, err := db.KeepReferenceVersions(c, "Acme/App", by, []VersionUse{{ReferenceID: 7, Version: version, Text: "text " + version}}, at)
		if err != nil {
			t.Fatal(err)
		}
		return moves
	}
	for i, v := range []string{"v1", "v2", "v3"} {
		if moves := keep("claim:"+v, v, now.Add(time.Duration(i)*time.Minute)); len(moves) != 0 {
			t.Fatalf("%s: moves %+v; want none under the cap", v, moves)
		}
	}
	keep("pr:12", "v1", now.Add(3*time.Minute)) // v1 used again: now v2 is the oldest
	moves := keep("claim:v4", "v4", now.Add(4*time.Minute))
	if len(moves) != 1 || moves[0] != (VersionMove{Repo: "acme/app", UsedBy: "claim:v2", ReferenceID: 7, From: "v2", To: "v4"}) {
		t.Fatalf("past the cap: moves %+v; want claim:v2 moved from v2 to v4", moves)
	}
	if _, ok, _ := db.ReferenceVersionText(c, 7, "v2"); ok {
		t.Fatal("v2 is still kept past the cap")
	}
	if used, err := db.UsedReferenceVersions(c, "acme/app", "claim:v2"); err != nil || used[7] != "v4" {
		t.Fatalf("claim:v2 uses %v, %v; want v4", used, err)
	}
	if text, ok, err := db.ReferenceVersionText(c, 7, "v3"); err != nil || !ok || text != "text v3" {
		t.Fatalf("v3: %q, %v, %v; want its text kept", text, ok, err)
	}
	if err := db.EndTaskReferenceUses(c, "ACME/app", "claim:v3"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := db.ReferenceVersionText(c, 7, "v3"); ok {
		t.Fatal("v3 is kept after its last use ended")
	}
	if _, ok, _ := db.ReferenceVersionText(c, 7, "v1"); !ok {
		t.Fatal("v1 went while pr:12 and claim:v1 still use it")
	}
}

// A task's kept versions end when its task closes, unless the pull request
// that uses them is still open; that pull request merged or closed ends
// them (by the keys it names, or by its number), and a use kept after the
// pull request was noted joins it.
func TestReferenceUsesEndWithTheirTask(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	c := context.Background()
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	keep := func(by string, id int64, version string) {
		t.Helper()
		if _, err := db.KeepReferenceVersions(c, "acme/app", by, []VersionUse{{ReferenceID: id, Version: version, Text: "text " + version}}, now); err != nil {
			t.Fatal(err)
		}
	}
	kept := func(id int64, version string) bool {
		t.Helper()
		_, ok, err := db.ReferenceVersionText(c, id, version)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	keep("task:#5", 1, "a1")
	keep("task:#6", 2, "b1")
	keep("task:#7", 3, "c1")
	if err := db.NoteReferencePull(c, "Acme/App", 40, []string{"task:#5", "task:fix/5-x"}); err != nil {
		t.Fatal(err)
	}
	keep("task:#5", 4, "d1") // a later claim of #5 keeps one more: it joins #40
	if err := db.EndTaskReferenceUses(c, "acme/app", "task:#5"); err != nil {
		t.Fatal(err)
	}
	if !kept(1, "a1") || !kept(4, "d1") {
		t.Fatal("#5 closed while its pull request is open: its versions went")
	}
	if err := db.EndTaskReferenceUses(c, "ACME/app", "task:#6"); err != nil {
		t.Fatal(err)
	}
	if kept(2, "b1") {
		t.Fatal("#6 closed with no open pull request: its version is still kept")
	}
	if err := db.EndPullReferenceUses(c, "acme/app", 40, nil); err != nil {
		t.Fatal(err)
	}
	if kept(1, "a1") || kept(4, "d1") {
		t.Fatal("#40 closed: the versions it used are still kept")
	}
	if !kept(3, "c1") {
		t.Fatal("#7's version went with another pull request")
	}
	// A pull request never noted ends its tasks by the keys it names.
	if err := db.EndPullReferenceUses(c, "acme/app", 41, []string{"task:#7"}); err != nil {
		t.Fatal(err)
	}
	if kept(3, "c1") {
		t.Fatal("#41 merged: #7's version is still kept")
	}
	if used, err := db.UsedReferenceVersions(c, "acme/app", "task:#5"); err != nil || len(used) != 0 {
		t.Fatalf("#5 still uses %v, %v", used, err)
	}
	// A key the pull request no longer names lets go of it.
	keep("task:#8", 5, "e1")
	if err := db.NoteReferencePull(c, "acme/app", 42, []string{"task:#8"}); err != nil {
		t.Fatal(err)
	}
	if err := db.NoteReferencePull(c, "acme/app", 42, []string{"task:#9"}); err != nil {
		t.Fatal(err)
	}
	if err := db.EndTaskReferenceUses(c, "acme/app", "task:#8"); err != nil {
		t.Fatal(err)
	}
	if kept(5, "e1") {
		t.Fatal("#8 closed after #42 stopped naming it: its version is still kept")
	}
	if err := db.NoteReferencePull(c, "acme/app", 0, nil); err == nil {
		t.Fatal("a pull request with no number was noted")
	}
}

// A read is saved once for each run and version; another version is
// another receipt, and the counts for the stats count runs.
func TestReferenceReceiptsOncePerRunAndVersion(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	c := context.Background()
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	for i, r := range []ReferenceReceipt{
		{Repo: "Acme/App", Run: "s-1", ReferenceID: 7, Version: "v1", At: now},
		{Repo: "acme/app", Run: "s-1", ReferenceID: 7, Version: "v1", At: now.Add(time.Minute)},
		{Repo: "acme/app", Run: "s-1", ReferenceID: 7, Version: "v2", How: ReadInPlace, At: now.Add(2 * time.Minute)},
		{Repo: "acme/app", Run: "s-2", ReferenceID: 7, Version: "v2", At: now.Add(3 * time.Minute)},
	} {
		if err := db.SaveReferenceReceipt(c, r); err != nil {
			t.Fatalf("receipt %d: %v", i, err)
		}
	}
	got, err := db.ReferenceReceipts(c, "acme/app", "s-1")
	if err != nil || len(got) != 2 || !got[0].At.Equal(now) || got[0].How != ReadByCall || got[1].Version != "v2" || got[1].How != ReadInPlace {
		t.Fatalf("receipts of s-1: %+v, %v; want v1 once (the first) and v2 in place", got, err)
	}
	got2, err := db.ReferenceUses(c, []string{"Acme/App", "acme/quiet"}, now)
	if u := got2["acme/app"]; err != nil || u.Sent[7] != 2 || u.Runs != 2 {
		t.Fatalf("uses: %+v, %v; want 2 runs that got reference 7", got2, err)
	}
	if _, ok := got2["acme/quiet"]; ok {
		t.Fatalf("a repository with no receipt has a use: %+v", got2)
	}
	if err := db.SaveReferenceReceipt(c, ReferenceReceipt{Repo: "acme/app", ReferenceID: 7, Version: "v1"}); err == nil {
		t.Fatal("a receipt with no run was saved")
	}
	if n, err := db.DeleteOldReferenceReceipts(c, now.Add(90*time.Second)); err != nil || n != 1 {
		t.Fatalf("old receipts deleted: %d, %v; want 1", n, err)
	}
}

// Deleting an organization's data takes its repositories' receipts, the
// uses of kept versions and the texts nothing uses any more; another
// organization's stay.
func TestDeleteOrgTakesMustRead(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	c := context.Background()
	now := time.Now().UTC()
	for _, repo := range []string{"Acme/app", "other/app"} {
		if err := db.SaveReferenceReceipt(c, ReferenceReceipt{Repo: repo, Run: "s-1", ReferenceID: 7, Version: "v1", At: now}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.KeepReferenceVersions(c, "acme/app", "claim:1", []VersionUse{{ReferenceID: 8, Version: "a", Text: "acme's"}}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.KeepReferenceVersions(c, "other/app", "claim:1", []VersionUse{{ReferenceID: 9, Version: "b", Text: "other's"}}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AskOrgDelete(c, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	for range 200 {
		d, _, err := db.DeleteOrgBatch(c, now, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Finished.IsZero() {
			break
		}
	}
	count := func(q string) int {
		t.Helper()
		var n int
		if err := db.pool.QueryRow(c, q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(`SELECT count(*) FROM reference_reads WHERE repo = 'acme/app'`); n != 0 {
		t.Fatalf("acme's receipts left: %d", n)
	}
	if n := count(`SELECT count(*) FROM reference_version_uses WHERE repo = 'acme/app'`); n != 0 {
		t.Fatalf("acme's uses left: %d", n)
	}
	if _, ok, _ := db.ReferenceVersionText(c, 8, "a"); ok {
		t.Fatal("the text acme's claim used is still kept")
	}
	if n := count(`SELECT count(*) FROM reference_reads WHERE repo = 'other/app'`); n != 1 {
		t.Fatalf("other's receipts: %d; want 1 kept", n)
	}
	if _, ok, _ := db.ReferenceVersionText(c, 9, "b"); !ok {
		t.Fatal("another organization's kept text went")
	}
}
