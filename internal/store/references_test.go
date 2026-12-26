package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/testdb"
)

func webRef(n int) agentrules.Reference {
	return agentrules.Reference{Source: "web", Address: fmt.Sprintf("https://docs.example.com/%d", n), Title: fmt.Sprint("Doc ", n), AddedBy: "42"}
}

// readAs answers every read with version and text.
func readAs(version, text string) ReferenceRead {
	return func(context.Context, StoredReference) (agentrules.Read, ReferenceTarget) {
		return agentrules.Read{Version: version, Text: text}, ReferenceTarget{}
	}
}

// dailyNext is the server's next read: spread over the day by ID.
func dailyNext(now time.Time) func(StoredReference, bool) time.Time {
	return func(r StoredReference, pinned bool) time.Time {
		return agentrules.NextRead(r.ID, sources.ChangesDaily, pinned, now)
	}
}

// A level's references are saved in order, due to be read at once; a save
// keeps the pins of those still listed, removes the rest, refuses more
// than ten, and keeps levels apart.
func TestSaveReferences(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	if changed, err := db.SaveReferences(ctx, RefLevelRepository, "Acme/App", []agentrules.Reference{webRef(1), webRef(2)}, now); err != nil || !changed {
		t.Fatalf("save: %v, %v", changed, err)
	}
	if _, err := db.SaveReferences(ctx, RefLevelServer, "", []agentrules.Reference{webRef(1)}, now); err != nil {
		t.Fatal(err)
	}
	refs, err := db.References(ctx, RefLevelRepository, "acme/app")
	if err != nil || len(refs) != 2 || refs[0].Address != webRef(1).Address || refs[0].Org != "acme" || refs[0].AddedBy != "42" ||
		refs[0].State != agentrules.StateNew || !refs[0].NextRead.Equal(now) {
		t.Fatalf("saved: %+v, %v", refs, err)
	}
	due, err := db.DueReferences(ctx, now, 10)
	if err != nil || len(due) != 3 {
		t.Fatalf("due: %v, %v; want all three", due, err)
	}
	if _, ok, err := db.ReadReference(ctx, refs[0].ID, readAs("v1", "one"), nil, dailyNext(now), now, true); err != nil || !ok {
		t.Fatalf("read: %v, %v", ok, err)
	}

	// A new order and a new title keep the pin; a removed one goes.
	moved := webRef(1)
	moved.Title = "Handbook"
	if _, err := db.SaveReferences(ctx, RefLevelRepository, "acme/app", []agentrules.Reference{webRef(3), moved}, now); err != nil {
		t.Fatal(err)
	}
	refs, _ = db.References(ctx, RefLevelRepository, "acme/app")
	if len(refs) != 2 || refs[0].Address != webRef(3).Address || refs[1].Title != "Handbook" || refs[1].Pin != "v1" || refs[1].PinnedText != "one" {
		t.Fatalf("saved again: %+v", refs)
	}
	if changed, err := db.SaveReferences(ctx, RefLevelRepository, "acme/app", []agentrules.Reference{webRef(3), moved}, now); err != nil || changed {
		t.Fatalf("the same save again: %v, %v; want nothing changed", changed, err)
	}
	server, _ := db.References(ctx, RefLevelServer, "")
	if len(server) != 1 || server[0].Pin != "" || server[0].Org != "" {
		t.Fatalf("the server's: %+v; want its own row, untouched", server)
	}

	var eleven []agentrules.Reference
	for i := range agentrules.MaxReferences + 1 {
		eleven = append(eleven, webRef(i))
	}
	if _, err := db.SaveReferences(ctx, RefLevelRepository, "acme/app", eleven, now); err == nil || !strings.Contains(err.Error(), "the most is 10") {
		t.Fatalf("eleven: %v", err)
	}
	if _, err := db.SaveReferences(ctx, RefLevelRepository, "acme/app", eleven[:agentrules.MaxReferences], now); err != nil {
		t.Fatalf("ten: %v", err)
	}
	if _, err := db.SaveReferences(ctx, RefLevelRepository, "acme/app", nil, now); err != nil {
		t.Fatal(err)
	}
	if refs, _ := db.References(ctx, RefLevelRepository, "acme/app"); len(refs) != 0 {
		t.Fatalf("none left: %+v", refs)
	}
	if _, err := db.SaveReferences(ctx, RefLevelRepository, "noslash", nil, now); err == nil {
		t.Fatal("a repository without an owner was taken")
	}
}

// An organization's and a project's references are saved by the level's
// key (RefAt), apart from each other and from its repositories', and count
// against the organization's cap with its repositories'. An address with
// no key is refused.
func TestSaveLevelReferences(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	org, project := RefAt("Acme", "github.com:5"), RefAt("acme", "P1")
	if org != "acme/github.com:5" || project != "acme/p1" {
		t.Fatalf("RefAt: %q, %q", org, project)
	}
	if _, err := db.SaveReferences(ctx, RefLevelOrganization, org, []agentrules.Reference{webRef(1), webRef(2)}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveReferences(ctx, RefLevelProject, project, []agentrules.Reference{webRef(1)}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveReferences(ctx, RefLevelRepository, "acme/app", []agentrules.Reference{webRef(3)}, now); err != nil {
		t.Fatal(err)
	}
	got, err := db.References(ctx, RefLevelOrganization, org)
	if err != nil || len(got) != 2 || got[0].Org != "acme" || got[0].Level != RefLevelOrganization || got[1].Address != webRef(2).Address {
		t.Fatalf("organization's: %+v, %v", got, err)
	}
	if p, _ := db.References(ctx, RefLevelProject, project); len(p) != 1 || p[0].Level != RefLevelProject {
		t.Fatalf("project's: %+v", p)
	}
	if _, _, err := db.ReadReference(ctx, got[0].ID, readAs("v1", "four"), nil, dailyNext(now), now, true); err != nil {
		t.Fatal(err)
	}
	if held, holder, err := db.ReferencesHeld(ctx, RefLevelRepository, "acme/app"); err != nil || held != 4 || holder != "acme" {
		t.Fatalf("held: %d, %q, %v; want the organization's text counted for its repositories", held, holder, err)
	}
	if held, _, _ := db.ReferencesHeld(ctx, RefLevelProject, project); held != 4 {
		t.Fatalf("held at the project: %d", held)
	}
	for _, bad := range []string{"acme", "acme/", "/github.com:5", "acme/a/b"} {
		if _, err := db.SaveReferences(ctx, RefLevelOrganization, bad, nil, now); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}

// The first read pins; a newer version is held and the old pin kept; an
// unreadable source keeps the last pin with why; and a restart (another
// connection to the same database) serves the same pins and reads nothing
// again.
func TestReadReferencePins(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	db := openTest(t, url)
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	if _, err := db.SaveReferences(ctx, RefLevelRepository, "acme/app", []agentrules.Reference{webRef(1)}, now); err != nil {
		t.Fatal(err)
	}
	refs, _ := db.References(ctx, RefLevelRepository, "acme/app")
	id := refs[0].ID
	read := func(f ReferenceRead) StoredReference {
		t.Helper()
		r, ok, err := db.ReadReference(ctx, id, f, nil, dailyNext(now), now, true)
		if err != nil || !ok {
			t.Fatalf("read: %v, %v", ok, err)
		}
		return r
	}
	if r := read(readAs("v1", "one")); r.Pin != "v1" || r.PinnedText != "one" || r.State != agentrules.StatePinned || !r.LastRead.Equal(now) || r.NextRead.Sub(now) < time.Hour {
		t.Fatalf("first read: %+v", r)
	}
	v1 := agentrules.Version(nil, ReferencePins(refsOf(t, db)))
	if r := read(readAs("v2", "two")); r.Pin != "v1" || r.HeldPin != "v2" || r.HeldText != "two" || r.State != agentrules.StateHeld {
		t.Fatalf("a new version: %+v; want it held", r)
	}
	if got := agentrules.Version(nil, ReferencePins(refsOf(t, db))); got != v1 {
		t.Error("a held version changed rules_version")
	}
	fail := func(context.Context, StoredReference) (agentrules.Read, ReferenceTarget) {
		return agentrules.Read{Err: errors.New("the page answered 503. Try again later.")}, ReferenceTarget{}
	}
	if r := read(fail); r.Pin != "v1" || r.PinnedText != "one" || r.State != agentrules.StateUnreadable || !strings.HasPrefix(r.Problem, "can't read web:https://docs.example.com/1: ") {
		t.Fatalf("unreadable: %+v; want the last pin kept, with why", r)
	}
	// moves (the source's own reviews decided it) pins the new version.
	r, _, err := db.ReadReference(ctx, id, readAs("v3", "three"), func(StoredReference, agentrules.Read) bool { return true }, dailyNext(now), now, true)
	if err != nil || r.Pin != "v3" || r.HeldPin != "" {
		t.Fatalf("moved: %+v, %v", r, err)
	}
	if got := agentrules.Version(nil, ReferencePins(refsOf(t, db))); got == v1 {
		t.Error("a moved pin didn't change rules_version")
	}

	again := openTest(t, url)
	after, err := again.References(ctx, RefLevelRepository, "acme/app")
	if err != nil || len(after) != 1 || after[0].Pin != "v3" || after[0].PinnedText != "three" {
		t.Fatalf("after a restart: %+v, %v; want the same pin", after, err)
	}
	if due, err := again.DueReferences(ctx, now.Add(30*time.Minute), 10); err != nil || len(due) != 0 {
		t.Fatalf("after a restart, due now: %v, %v; want nothing read again", due, err)
	}
}

// Each reference keeps its own last good read: a failed or stopped read
// leaves it, the next read that works moves it, and it is read back after
// a restart. One never read well since it was saved says nothing.
func TestReadReferenceKeepsLastGood(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	db := openTest(t, url)
	c := context.Background()
	day := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	if _, err := db.SaveReferences(c, RefLevelRepository, "acme/app", []agentrules.Reference{webRef(1)}, day); err != nil {
		t.Fatal(err)
	}
	id := refsOf(t, db)[0].ID
	read := func(f ReferenceRead, at time.Time) StoredReference {
		t.Helper()
		r, ok, err := db.ReadReference(c, id, f, nil, dailyNext(at), at, true)
		if err != nil || !ok {
			t.Fatalf("read: %v, %v", ok, err)
		}
		return r
	}
	fail := func(context.Context, StoredReference) (agentrules.Read, ReferenceTarget) {
		return agentrules.Read{Err: errors.New("the sign-in was refused")}, ReferenceTarget{}
	}
	stop := func(context.Context, StoredReference) (agentrules.Read, ReferenceTarget) {
		return agentrules.Read{Err: errors.New("it's private now"), Stop: true}, ReferenceTarget{}
	}
	if r := read(fail, day); !r.LastGood.IsZero() {
		t.Fatalf("never read well: last good %v; want none", r.LastGood)
	}
	if r := read(readAs("v1", "one"), day.Add(time.Hour)); !r.LastGood.Equal(day.Add(time.Hour)) {
		t.Fatalf("read well: last good %v", r.LastGood)
	}
	if r := read(fail, day.Add(48*time.Hour)); !r.LastGood.Equal(day.Add(time.Hour)) || !r.LastRead.Equal(day.Add(48*time.Hour)) {
		t.Fatalf("a failed read moved it: last good %v, last read %v", r.LastGood, r.LastRead)
	}
	if r := read(stop, day.Add(72*time.Hour)); !r.LastGood.Equal(day.Add(time.Hour)) {
		t.Fatalf("a stopped read moved it: last good %v", r.LastGood)
	}
	after := refsOf(t, openTest(t, url))
	if len(after) != 1 || !after[0].LastGood.Equal(day.Add(time.Hour)) {
		t.Fatalf("after a restart: %+v", after)
	}
	if r := read(readAs("v1", "one"), day.Add(96*time.Hour)); !r.LastGood.Equal(day.Add(96 * time.Hour)) {
		t.Fatalf("read well again: last good %v", r.LastGood)
	}
}

func refsOf(t *testing.T, db *DB) []StoredReference {
	t.Helper()
	refs, err := db.References(ctx(), RefLevelRepository, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	return refs
}

func ctx() context.Context { return context.Background() }

// Two server copies reading one reference at once: one reads it, the other
// is told another copy has it and reads nothing.
func TestReadReferenceOneCopyAtATime(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	one, two := openTest(t, url), openTest(t, url)
	c := context.Background()
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	if _, err := one.SaveReferences(c, RefLevelServer, "", []agentrules.Reference{webRef(1)}, now); err != nil {
		t.Fatal(err)
	}
	refs, _ := one.References(c, RefLevelServer, "")
	id := refs[0].ID
	reading, release := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	reads := 0
	slow := func(context.Context, StoredReference) (agentrules.Read, ReferenceTarget) {
		mu.Lock()
		reads++
		mu.Unlock()
		close(reading)
		<-release
		return agentrules.Read{Version: "v1", Text: "one"}, ReferenceTarget{}
	}
	done := make(chan error, 1)
	go func() {
		_, ok, err := one.ReadReference(c, id, slow, nil, dailyNext(now), now, true)
		if err == nil && !ok {
			err = errors.New("the first copy didn't read it")
		}
		done <- err
	}()
	select {
	case <-reading:
	case err := <-done:
		t.Fatalf("the first copy stopped before reading: %v", err)
	}
	_, ok, err := two.ReadReference(c, id, readAs("v9", "nine"), nil, dailyNext(now), now, true)
	close(release)
	if err != nil || ok {
		t.Fatalf("second copy: read %v, %v; want it left to the first", ok, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if reads != 1 {
		t.Fatalf("read %d times; want once", reads)
	}
	if refs, _ := two.References(c, RefLevelServer, ""); refs[0].Pin != "v1" {
		t.Fatalf("pin %q; want the first copy's", refs[0].Pin)
	}
}

// The 10 MB per organization: a read past it keeps nothing new (the pin
// stays) and says so; adding a reference while full is refused and changes
// nothing; another organization isn't counted; removing one makes room.
func TestReferencesCap(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	c := context.Background()
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	if _, err := db.SaveReferences(c, RefLevelRepository, "acme/app", []agentrules.Reference{webRef(1), webRef(2)}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveReferences(c, RefLevelRepository, "other/app", []agentrules.Reference{webRef(1)}, now); err != nil {
		t.Fatal(err)
	}
	refs, _ := db.References(c, RefLevelRepository, "acme/app")
	// Fill the organization in a test without 10 MB of text: the size column
	// is what the cap counts.
	if _, err := db.pool.Exec(c, `UPDATE agent_references SET size = $2 WHERE id = $1`, refs[0].ID, agentrules.MaxReferenceBytes-3); err != nil {
		t.Fatal(err)
	}
	r, ok, err := db.ReadReference(c, refs[1].ID, readAs("v1", "four"), nil, dailyNext(now), now, true)
	if err != nil || !ok || r.Pin != "" || r.State != agentrules.StateFull || r.Problem != "References at acme already hold 10 MB. Remove one first." {
		t.Fatalf("read past the cap: %+v, %v", r, err)
	}
	if r, _, _ := db.ReadReference(c, refs[1].ID, readAs("v1", "abc"), nil, dailyNext(now), now, true); r.Pin != "v1" {
		t.Fatalf("read within the cap: %+v", r)
	}
	other, _ := db.References(c, RefLevelRepository, "other/app")
	if r, _, _ := db.ReadReference(c, other[0].ID, readAs("v1", "another organization"), nil, dailyNext(now), now, true); r.Pin != "v1" {
		t.Fatalf("another organization counted: %+v", r)
	}
	var full ErrReferencesFull
	if _, err := db.SaveReferences(c, RefLevelRepository, "acme/web", []agentrules.Reference{webRef(3)}, now); !errors.As(err, &full) ||
		err.Error() != "References at acme already hold 10 MB. Remove one first." {
		t.Fatalf("adding while full: %v", err)
	}
	if web, _ := db.References(c, RefLevelRepository, "acme/web"); len(web) != 0 {
		t.Fatalf("a refused save kept %+v", web)
	}
	if _, err := db.SaveReferences(c, RefLevelRepository, "acme/app", []agentrules.Reference{webRef(2)}, now); err != nil {
		t.Fatalf("removing while full: %v", err)
	}
	if _, err := db.SaveReferences(c, RefLevelRepository, "acme/web", []agentrules.Reference{webRef(3)}, now); err != nil {
		t.Fatalf("adding after a removal: %v", err)
	}
}

// Next reads are spread over the day by reference ID, so many references
// aren't read at once.
func TestReferencesNextReadsSpread(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	c := context.Background()
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	var refs []agentrules.Reference
	for i := range agentrules.MaxReferences {
		refs = append(refs, webRef(i))
	}
	if _, err := db.SaveReferences(c, RefLevelServer, "", refs, now); err != nil {
		t.Fatal(err)
	}
	due, err := db.DueReferences(c, now, 50)
	if err != nil || len(due) != len(refs) {
		t.Fatalf("due: %v, %v", due, err)
	}
	times := map[time.Time]bool{}
	for _, id := range due {
		r, _, err := db.ReadReference(c, id, readAs("v1", "x"), nil, dailyNext(now), now, true)
		if err != nil {
			t.Fatal(err)
		}
		times[r.NextRead] = true
	}
	if len(times) != len(refs) {
		t.Fatalf("%d references read next at only %d times; want each its own", len(refs), len(times))
	}
	if due, _ := db.DueReferences(c, now.Add(time.Hour-time.Second), 50); len(due) != 0 {
		t.Fatalf("read again within the hour: %v", due)
	}
	if due, _ := db.DueReferences(c, now.Add(25*time.Hour), 50); len(due) != len(refs) {
		t.Fatalf("a day later %d due; want all", len(due))
	}
}

// "Delete this account's data" takes its repositories', its own and
// its projects' references and the text read for them, and leaves other organizations' and the
// server's alone.
func TestDeleteOrgReferences(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	c := context.Background()
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	for _, repo := range []string{"acme/app", "Acme/Web", "acme-two/app"} {
		if _, err := db.SaveReferences(c, RefLevelRepository, repo, []agentrules.Reference{webRef(1)}, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.SaveReferences(c, RefLevelServer, "", []agentrules.Reference{webRef(1)}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveReferences(c, RefLevelOrganization, RefAt("acme", "github.com:7"), []agentrules.Reference{webRef(1)}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveReferences(c, RefLevelProject, RefAt("acme", "p1"), []agentrules.Reference{webRef(1)}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AskOrgDelete(c, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	for range orgDeleteBatchCap {
		d, _, err := db.DeleteOrgBatch(c, now, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Finished.IsZero() {
			break
		}
	}
	rows, err := db.pool.Query(c, `SELECT level || ' ' || repo FROM agent_references ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(left, []string{"repository acme-two/app", "server "}) {
		t.Fatalf("left %q, %v; want acme-two/app's and the server's", left, err)
	}
}

// Two copies given the same due list read each reference once: the second
// finds its next read moved on, unless an event asks for the read.
func TestReadReferenceSkipsOneNoLongerDue(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	if _, err := db.SaveReferences(ctx, RefLevelRepository, "acme/app", []agentrules.Reference{webRef(1)}, now); err != nil {
		t.Fatal(err)
	}
	due, err := db.DueReferences(ctx, now, 10)
	if err != nil || len(due) != 1 {
		t.Fatalf("due: %v, %v", due, err)
	}
	reads := 0
	count := func(context.Context, StoredReference) (agentrules.Read, ReferenceTarget) {
		reads++
		return agentrules.Read{Version: "v1", Text: "one"}, ReferenceTarget{}
	}
	for i := 0; i < 2; i++ { // two copies, one list
		if _, _, err := db.ReadReference(ctx, due[0], count, nil, dailyNext(now), now, false); err != nil {
			t.Fatal(err)
		}
	}
	if reads != 1 {
		t.Fatalf("read %d times; want once", reads)
	}
	if _, ok, err := db.ReadReference(ctx, due[0], count, nil, dailyNext(now), now, true); err != nil || !ok || reads != 2 {
		t.Fatalf("an event read: ok %v, reads %d, %v; want it read", ok, reads, err)
	}
}

// A held version moves the pin only when a person accepts it, and only the
// version they looked at; a newer one that came meanwhile stays held.
func TestAcceptReference(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	if _, err := db.SaveReferences(ctx, RefLevelRepository, "acme/app", []agentrules.Reference{webRef(1)}, now); err != nil {
		t.Fatal(err)
	}
	refs, _ := db.References(ctx, RefLevelRepository, "acme/app")
	id := refs[0].ID
	for _, v := range []string{"v1", "v2"} {
		if _, _, err := db.ReadReference(ctx, id, readAs(v, "text "+v), nil, dailyNext(now), now, true); err != nil {
			t.Fatal(err)
		}
	}
	by := Who{ID: "1", Login: "octo"}
	level := levels.Ref{Kind: levels.Repo, ID: RepoKey("github.com", "9"), Name: "acme/app"}
	if _, _, err := db.AcceptReference(ctx, id, "v2", Who{}, level); err == nil {
		t.Fatal("an accept by nobody was taken")
	}
	if r, moved, err := db.AcceptReference(ctx, id, "v9", by, level); err != nil || moved || r.HeldPin != "v2" || r.Pin != "v1" {
		t.Fatalf("a version nobody looked at moved: %+v, %v, %v", r, moved, err)
	}
	r, moved, err := db.AcceptReference(ctx, id, "v2", by, level)
	if err != nil || !moved || r.Pin != "v2" || r.PinnedText != "text v2" || r.HeldPin != "" || r.State != agentrules.StatePinned {
		t.Fatalf("accept: %+v, %v, %v", r, moved, err)
	}
	if _, moved, _ := db.AcceptReference(ctx, id, "v2", by, level); moved {
		t.Fatal("accepting twice moved again")
	}
	// The one move is in the audit: the reference, old and new pin, and who.
	audit, err := db.AuditFor(ctx, level, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(audit) != 1 || audit[0].What != AuditReferenceAccepted || audit[0].By != by ||
		audit[0].Summary != AcceptedSummary(webRef(1).Ref(), "v1", "v2") {
		t.Fatalf("audit: %+v", audit)
	}
	got, _ := db.References(ctx, RefLevelRepository, "acme/app")
	if got[0].Pin != "v2" || got[0].HeldText != "" || got[0].Size() != int64(len("text v2")) {
		t.Fatalf("saved: %+v", got[0])
	}
	held, holder, err := db.ReferencesHeld(ctx, RefLevelRepository, "acme/app")
	if err != nil || held != int64(len("text v2")) || holder != "acme" {
		t.Fatalf("held: %d %q %v", held, holder, err)
	}
}

// A git reference's repository is saved at its first read (host, ID,
// owner ID, visibility) and never moved by a later read, even one that
// names another repository; a later read gets it in r.Target; it is found
// by (host, ID) at every level; and a restart reads the saved columns.
func TestReadReferenceSavesTarget(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	db := openTest(t, url)
	c := context.Background()
	now := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	guide := agentrules.Reference{Source: "git", Address: "acme/handbook:docs", Title: "Guides"}
	if _, err := db.SaveReferences(c, RefLevelRepository, "acme/app", []agentrules.Reference{guide, webRef(1)}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveReferences(c, RefLevelServer, "", []agentrules.Reference{guide}, now); err != nil {
		t.Fatal(err)
	}
	repoRefs, _ := db.References(c, RefLevelRepository, "acme/app")
	serverRefs, _ := db.References(c, RefLevelServer, "")
	if repoRefs[0].Target.Known() {
		t.Fatalf("a reference never read has a repository: %+v", repoRefs[0].Target)
	}
	first := ReferenceTarget{Host: "github.com", RepoID: "42", OwnerID: "7", Public: false}
	var seen []ReferenceTarget
	readWith := func(target ReferenceTarget) ReferenceRead {
		return func(_ context.Context, r StoredReference) (agentrules.Read, ReferenceTarget) {
			seen = append(seen, r.Target)
			return agentrules.Read{Version: "c1", Text: "text"}, target
		}
	}
	for _, id := range []int64{repoRefs[0].ID, serverRefs[0].ID} {
		r, ok, err := db.ReadReference(c, id, readWith(first), nil, dailyNext(now), now, true)
		if err != nil || !ok || r.Target != first {
			t.Fatalf("first read: %+v, %v, %v", r.Target, ok, err)
		}
	}
	// A later read that names another repository changes nothing saved,
	// and is given the saved one to read from.
	other := ReferenceTarget{Host: "github.com", RepoID: "99", OwnerID: "8", Public: true}
	r, _, err := db.ReadReference(c, repoRefs[0].ID, readWith(other), nil, dailyNext(now), now, true)
	if err != nil || r.Target != first || seen[len(seen)-1] != first {
		t.Fatalf("a later read: saved %+v, given %+v, %v; want the first", r.Target, seen[len(seen)-1], err)
	}
	// An unknown read (zero target) of the web page saves none.
	if r, _, err := db.ReadReference(c, repoRefs[1].ID, readAs("v1", "one"), nil, dailyNext(now), now, true); err != nil || r.Target.Known() {
		t.Fatalf("web page: %+v, %v", r.Target, err)
	}

	again := openTest(t, url)
	after, err := again.References(c, RefLevelRepository, "acme/app")
	if err != nil || after[0].Target != first || after[1].Target.Known() {
		t.Fatalf("after a restart: %+v, %v", after, err)
	}
	to, err := again.ReferencesTo(c, "GitHub.com", "42")
	if err != nil || len(to) != 2 || to[0].ID != repoRefs[0].ID || to[1].ID != serverRefs[0].ID {
		t.Fatalf("ReferencesTo: %+v, %v; want both levels' references", to, err)
	}
	for _, q := range [][2]string{{"github.com", "99"}, {"ghe.example.com", "42"}, {"", "42"}, {"github.com", ""}} {
		if to, err := again.ReferencesTo(c, q[0], q[1]); err != nil || len(to) != 0 {
			t.Fatalf("ReferencesTo(%q, %q): %+v, %v; want none", q[0], q[1], to, err)
		}
	}
}

// A read that may not be sent (agentrules.Read.Stop) is saved as stopped:
// what was held is dropped, the pin leaves rules_version, a restart (another
// connection) finds it stopped, and it is read again at its next time even
// for a source read on events, since it serves no pin.
func TestReadReferenceStopped(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	db := openTest(t, url)
	c := context.Background()
	now := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	guide := agentrules.Reference{Source: "git", Address: "acme/handbook:docs", Title: "Guides"}
	if _, err := db.SaveReferences(c, RefLevelRepository, "acme/app", []agentrules.Reference{guide}, now); err != nil {
		t.Fatal(err)
	}
	id := refsOf(t, db)[0].ID
	onEvents := func(r StoredReference, pinned bool) time.Time {
		return agentrules.NextRead(r.ID, sources.ChangesEvent, pinned, now)
	}
	for _, v := range []string{"c1", "c2"} {
		if _, _, err := db.ReadReference(c, id, readAs(v, "text "+v), nil, onEvents, now, true); err != nil {
			t.Fatal(err)
		}
	}
	held := refsOf(t, db)[0]
	if held.Pin != "c1" || held.HeldPin != "c2" || !held.NextRead.IsZero() || len(ReferencePins([]StoredReference{held})) != 1 {
		t.Fatalf("before: %+v; want c1 pinned, c2 held, no timer", held)
	}
	stop := func(context.Context, StoredReference) (agentrules.Read, ReferenceTarget) {
		return agentrules.Read{Err: errors.New("it moved to another organization."), Stop: true}, ReferenceTarget{}
	}
	if _, ok, err := db.ReadReference(c, id, stop, nil, onEvents, now, true); err != nil || !ok {
		t.Fatalf("stop: %v, %v", ok, err)
	}
	r := refsOf(t, openTest(t, url))[0]
	if r.State != agentrules.StateStopped || r.Served() != "" || r.HeldPin != "" || r.HeldText != "" ||
		r.Problem != "Can't send git:acme/handbook:docs: it moved to another organization." {
		t.Fatalf("stopped, after a restart: %+v; want nothing served or held, and why", r)
	}
	if pins := ReferencePins([]StoredReference{r}); len(pins) != 0 {
		t.Fatalf("a stopped reference's pin counts in rules_version: %v", pins)
	}
	if r.NextRead.IsZero() || r.NextRead.Sub(now) < time.Hour {
		t.Fatalf("next read %v: a stopped reference is read again at its next time", r.NextRead)
	}
}

// A push to a branch with required reviews (NoteReferencePush with a
// head) moves the pin when the read finds that commit, with a
// reference_moved audit event in the same transaction; a push to an
// unprotected branch, or a read that finds another commit, holds the new
// version. A push noted while a read runs keeps the reference due.
func TestReferencePushMovesPin(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	db := openTest(t, url)
	c := context.Background()
	now := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	guide := agentrules.Reference{Source: "git", Address: "acme/handbook:docs/rules.md", Title: "Rules"}
	if _, err := db.SaveReferences(c, RefLevelRepository, "acme/app", []agentrules.Reference{guide, webRef(1)}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveReferences(c, RefLevelServer, "", []agentrules.Reference{guide}, now); err != nil {
		t.Fatal(err)
	}
	repoRefs, _ := db.References(c, RefLevelRepository, "acme/app")
	serverRefs, _ := db.References(c, RefLevelServer, "")
	id, web, server := repoRefs[0].ID, repoRefs[1].ID, serverRefs[0].ID
	onEvents := func(r StoredReference, pinned bool) time.Time {
		return agentrules.NextRead(r.ID, sources.ChangesEvent, pinned, now)
	}
	readOne := func(id int64, f ReferenceRead) StoredReference {
		t.Helper()
		r, ok, err := db.ReadReference(c, id, f, MovedByPush, onEvents, now, false)
		if err != nil || !ok {
			t.Fatalf("read %d: %v, %v", id, ok, err)
		}
		return r
	}
	for _, i := range []int64{id, server} {
		if r := readOne(i, readAs("c1", "one")); r.Pin != "c1" || !r.NextRead.IsZero() {
			t.Fatalf("first read: %+v", r)
		}
	}
	by := "push to protected main by octo"
	push := func(head, by string, ids ...int64) {
		t.Helper()
		if err := db.NoteReferencePush(c, ids, ReferencePush{Head: head, By: by}, now); err != nil {
			t.Fatal(err)
		}
	}
	push("c2", by, id, server, web)
	due, err := db.DueReferences(c, now, 10)
	if err != nil || !slices.Contains(due, id) || !slices.Contains(due, server) {
		t.Fatalf("due after the push: %v, %v; want the git references", due, err)
	}
	if after := refsOf(t, openTest(t, url)); after[0].PushHead != "c2" || after[0].PushBy != by || after[1].PushHead != "" {
		t.Fatalf("after a restart, the pushes are %+v; want c2 on the git reference only", after)
	}
	r := readOne(id, readAs("c2", "two"))
	if r.Pin != "c2" || r.PinnedText != "two" || r.HeldPin != "" || r.PushHead != "" || r.PushBy != "" || !r.NextRead.IsZero() {
		t.Fatalf("protected push: %+v; want c2 pinned and the push cleared", r)
	}
	if r := readOne(server, readAs("c2", "two")); r.Pin != "c2" {
		t.Fatalf("server's reference: %+v", r)
	}
	wantMoved := func(repo string, n int) {
		t.Helper()
		rows, err := db.pool.Query(c, `SELECT detail || ' @' || agent || ' ' || by_person::text FROM events WHERE repo = $1 AND kind = 'reference_moved' ORDER BY id`, repo)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		want := "Moved the pin of git:acme/handbook:docs/rules.md from c1 to c2: push to protected main. @octo true"
		if len(got) != n || (n > 0 && got[0] != want) {
			t.Fatalf("%s's reference_moved events: %q; want %d of %q", repo, got, n, want)
		}
	}
	wantMoved("acme/app", 1)
	wantMoved("acme/handbook", 1) // the server's own: on the repository it reads

	// An unprotected branch: read, and held.
	push("", "", id)
	if r := readOne(id, readAs("c3", "three")); r.Pin != "c2" || r.HeldPin != "c3" || r.State != agentrules.StateHeld {
		t.Fatalf("unprotected push: %+v; want c3 held", r)
	}
	// Protected, but the branch moved on before the read: held.
	push("c4", by, id)
	if r := readOne(id, readAs("c5", "five")); r.Pin != "c2" || r.HeldPin != "c5" {
		t.Fatalf("another commit read: %+v; want it held", r)
	}
	wantMoved("acme/app", 1)

	// A push noted while the read runs: still due, with its facts.
	push("c6", by, id)
	during := func(ctx context.Context, r StoredReference) (agentrules.Read, ReferenceTarget) {
		if err := db.NoteReferencePush(ctx, []int64{r.ID}, ReferencePush{Head: "c7", By: by}, now.Add(time.Second)); err != nil {
			t.Error(err)
		}
		return agentrules.Read{Version: "c6", Text: "six"}, ReferenceTarget{}
	}
	if r := readOne(id, during); r.Pin != "c6" || r.PushHead != "c7" || !r.NextRead.Equal(now.Add(time.Second)) {
		t.Fatalf("a push during the read: %+v; want c6 pinned, c7 still to read", r)
	}
	if due, _ := db.DueReferences(c, now.Add(time.Second), 10); !slices.Contains(due, id) {
		t.Fatalf("due: %v; want the reference read again", due)
	}
}

// A read that fails after a protected push (a temporary host error) keeps
// the push facts, so the next good read of the pushed commit still moves the
// pin; a read of another commit then holds it for Accept.
func TestReferencePushSurvivesFailedRead(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	db := openTest(t, url)
	c := context.Background()
	now := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	guide := agentrules.Reference{Source: "git", Address: "acme/handbook:docs/rules.md", Title: "Rules"}
	if _, err := db.SaveReferences(c, RefLevelRepository, "acme/app", []agentrules.Reference{guide}, now); err != nil {
		t.Fatal(err)
	}
	refs, _ := db.References(c, RefLevelRepository, "acme/app")
	id := refs[0].ID
	onEvents := func(r StoredReference, pinned bool) time.Time {
		return agentrules.NextRead(r.ID, sources.ChangesEvent, pinned, now)
	}
	readOne := func(f ReferenceRead) StoredReference {
		t.Helper()
		r, ok, err := db.ReadReference(c, id, f, MovedByPush, onEvents, now, true)
		if err != nil || !ok {
			t.Fatalf("read: %v, %v", ok, err)
		}
		return r
	}
	failing := func(context.Context, StoredReference) (agentrules.Read, ReferenceTarget) {
		return agentrules.Read{Err: errors.New("host unavailable")}, ReferenceTarget{}
	}
	by := "push to protected main by octo"
	push := func(head string) {
		t.Helper()
		if err := db.NoteReferencePush(c, []int64{id}, ReferencePush{Head: head, By: by}, now); err != nil {
			t.Fatal(err)
		}
	}
	readOne(readAs("c1", "one"))

	push("c2")
	if r := readOne(failing); r.Pin != "c1" || r.PushHead != "c2" || r.PushBy != by {
		t.Fatalf("failed read: %+v; want c1 kept and the push facts kept", r)
	}
	if r := readOne(readAs("c2", "two")); r.Pin != "c2" || r.HeldPin != "" || r.PushHead != "" || r.PushBy != "" {
		t.Fatalf("next good read: %+v; want the pin moved to c2 and the push cleared", r)
	}
	var moved int
	if err := db.pool.QueryRow(c, `SELECT count(*) FROM events WHERE repo = 'acme/app' AND kind = 'reference_moved'`).Scan(&moved); err != nil || moved != 1 {
		t.Fatalf("reference_moved events: %d, %v; want 1", moved, err)
	}

	// Another commit read after a failed read is still held for Accept.
	push("c3")
	readOne(failing)
	if r := readOne(readAs("c4", "four")); r.Pin != "c2" || r.HeldPin != "c4" || r.State != agentrules.StateHeld {
		t.Fatalf("another commit: %+v; want c4 held", r)
	}
}

// skillRef is a skill reference.
func skillRef(name string, roles ...string) agentrules.Reference {
	return agentrules.Reference{Source: "git", Address: "fabrikam/skills:" + name, Title: name, Kind: agentrules.KindSkill,
		Name: name, When: "Before fixing any bug", Roles: roles, AddedBy: "42"}
}

// A skill is saved with its kind, name, when and roles; a save that
// changes its when or roles keeps its pin; one that makes it a document
// (or a document a skill) drops the pin and reads it again, as a new one;
// and skills count in the level's 10 MB with its documents.
func TestSaveSkillReferences(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	c := context.Background()
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	debugging := skillRef("debugging", "builder", "reviewer")
	if _, err := db.SaveReferences(c, RefLevelRepository, "acme/app", []agentrules.Reference{webRef(1), debugging}, now); err != nil {
		t.Fatal(err)
	}
	refs, err := db.References(c, RefLevelRepository, "acme/app")
	if err != nil || len(refs) != 2 || !agentrules.SameReference(refs[1].Reference, debugging) || refs[0].Kind != "" || refs[0].Roles != nil {
		t.Fatalf("saved: %+v, %v", refs, err)
	}
	if _, ok, err := db.ReadReference(c, refs[1].ID, readAs("c1", "files"), nil, dailyNext(now), now, true); err != nil || !ok {
		t.Fatalf("read: %v, %v", ok, err)
	}

	changed := debugging
	changed.When, changed.Roles = "Always", []string{"planner"}
	if ok, err := db.SaveReferences(c, RefLevelRepository, "acme/app", []agentrules.Reference{webRef(1), changed}, now); err != nil || !ok {
		t.Fatalf("new when and roles: %v, %v", ok, err)
	}
	refs, _ = db.References(c, RefLevelRepository, "acme/app")
	if !agentrules.SameReference(refs[1].Reference, changed) || refs[1].Pin != "c1" || refs[1].ID == 0 {
		t.Fatalf("after new when and roles: %+v; want them saved and the pin kept", refs[1])
	}

	doc := changed
	doc.Kind, doc.Name, doc.When, doc.Roles = "", "", "", nil
	if _, err := db.SaveReferences(c, RefLevelRepository, "acme/app", []agentrules.Reference{webRef(1), doc}, now); err != nil {
		t.Fatal(err)
	}
	refs, _ = db.References(c, RefLevelRepository, "acme/app")
	if refs[1].IsSkill() || refs[1].Pin != "" || refs[1].State != agentrules.StateNew {
		t.Fatalf("a skill made a document: %+v; want it read again as new", refs[1])
	}

	// A skill counts against the cap like a document.
	if _, err := db.SaveReferences(c, RefLevelRepository, "acme/app", []agentrules.Reference{debugging}, now); err != nil {
		t.Fatal(err)
	}
	refs, _ = db.References(c, RefLevelRepository, "acme/app")
	if _, err := db.pool.Exec(c, `UPDATE agent_references SET size = $2 WHERE id = $1`, refs[0].ID, agentrules.MaxReferenceBytes); err != nil {
		t.Fatal(err)
	}
	var full ErrReferencesFull
	if _, err := db.SaveReferences(c, RefLevelRepository, "acme/web", []agentrules.Reference{webRef(3)}, now); !errors.As(err, &full) {
		t.Fatalf("a document past a full skill: %v; want it refused", err)
	}
	if held, _, err := db.ReferencesHeld(c, RefLevelRepository, "acme/web"); err != nil || held != agentrules.MaxReferenceBytes {
		t.Fatalf("held: %d, %v", held, err)
	}
}

// Another organization's skill (its first read found a public repository
// of another owner) is never moved by a push, even to a protected branch:
// the new version is held and the old pin served. Its Target says so after
// a restart.
func TestForeignSkillPushHeld(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	c := context.Background()
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	if _, err := db.SaveReferences(c, RefLevelRepository, "acme/app", []agentrules.Reference{skillRef("debugging")}, now); err != nil {
		t.Fatal(err)
	}
	refs, _ := db.References(c, RefLevelRepository, "acme/app")
	foreign := ReferenceTarget{Host: "github.com", RepoID: "50", OwnerID: "9", Public: true, Foreign: true}
	first := func(context.Context, StoredReference) (agentrules.Read, ReferenceTarget) {
		return agentrules.Read{Version: "c1", Text: "one"}, foreign
	}
	if r, _, err := db.ReadReference(c, refs[0].ID, first, MovedByPush, dailyNext(now), now, true); err != nil || r.Pin != "c1" || r.Target != foreign {
		t.Fatalf("first read: %+v, %v", r, err)
	}
	if err := db.NoteReferencePush(c, []int64{refs[0].ID}, ReferencePush{Head: "c2", By: "push to protected main by octo"}, now); err != nil {
		t.Fatal(err)
	}
	r, _, err := db.ReadReference(c, refs[0].ID, readAs("c2", "two"), MovedByPush, dailyNext(now), now, true)
	if err != nil || r.Pin != "c1" || r.Served() != "c1" || r.HeldPin != "c2" || r.State != agentrules.StateHeld {
		t.Fatalf("after a protected push: %+v, %v; want c2 held and c1 served", r, err)
	}
	if after, _ := db.ReferencesTo(c, "github.com", "50"); len(after) != 1 || !after[0].Target.Foreign {
		t.Fatalf("saved target: %+v", after)
	}
	// The same push to the level's own organization's skill moves it.
	own := r
	own.Target.Foreign, own.PushHead = false, "c2"
	if !MovedByPush(own, agentrules.Read{Version: "c2"}) {
		t.Error("a protected push of the level's own skill doesn't move it")
	}
}

// A rename moves the references of a project a repository still names even
// when the project was deleted more than 30 days ago (its row is gone from
// deleted_projects): they are found by the repository's own row.
func TestRenameMovesLongDeletedProjectReferences(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	c := context.Background()
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	const gone, other = "5d1f0a52-3c1e-4b52-9f0e-0d6f3d9a1a01", "5d1f0a52-3c1e-4b52-9f0e-0d6f3d9a1a02"
	for _, id := range []string{gone, other} {
		if _, err := db.SaveReferences(c, RefLevelProject, RefAt("fabrikam", id), []agentrules.Reference{webRef(1)}, now); err != nil {
			t.Fatal(err)
		}
	}
	// Only gone is named by a repository of the organization.
	if _, err := db.pool.Exec(c, `INSERT INTO level_settings (level_kind, level_key, setting, version, owner_id, repo_name, workspace_set_by, workspace_value, workspace_from)
		VALUES ('repo', 'github.com:900', 'references', 1, '100', 'fabrikam/app', 'workspace', '[]'::jsonb, $1)`, gone); err != nil {
		t.Fatal(err)
	}
	tx, err := db.pool.Begin(c)
	if err != nil {
		t.Fatal(err)
	}
	n, err := moveOrgReferences(c, tx, "github.com", "100", "Contoso")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(c); err != nil {
		t.Fatal(err)
	}
	rows, err := db.pool.Query(c, `SELECT repo FROM agent_references ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if want := []string{"contoso/" + gone, "fabrikam/" + other}; err != nil || n != 1 || !slices.Equal(left, want) {
		t.Fatalf("moved %d, rows %q, %v; want 1 and %q", n, left, err, want)
	}
}
