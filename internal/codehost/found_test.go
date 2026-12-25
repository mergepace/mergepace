package codehost

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/match"
)

// memStore is a FoundStore in memory; one UpdateFound at a time, as the
// database's lock gives.
type memStore struct {
	mu     sync.Mutex
	saved  map[string]Found
	fail   bool
	writes int
}

func (m *memStore) LoadFound(_ context.Context, repo string) (Found, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return Found{}, false, errors.New("database down")
	}
	f, ok := m.saved[repo]
	return f, ok, nil
}

func (m *memStore) UpdateFound(_ context.Context, repo string, fn func(Found, bool) (Found, bool)) (Found, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return Found{}, errors.New("database down")
	}
	cur, ok := m.saved[repo]
	next, changed := fn(cur, ok)
	if !changed {
		return cur, nil
	}
	if m.saved == nil {
		m.saved = map[string]Found{}
	}
	m.saved[repo] = next
	m.writes++
	return next, nil
}

func patterns(es []match.Entry) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.Pattern)
	}
	slices.Sort(out)
	return out
}

func has(es []match.Entry, pattern, from string) bool {
	return slices.Contains(es, match.Entry{Pattern: pattern, From: from})
}

// withStore is a Trees on clock now saving to db.
func withStore(db *memStore, now *time.Time) *Trees {
	return &Trees{Now: func() time.Time { return *now }, Saved: func() FoundStore { return db }}
}

// A tree read in full gives its entries, with .gitattributes and
// CODEOWNERS read from the same commit, and saves them with its head.
func TestFoundFromTree(t *testing.T) {
	t.Parallel()

	db := &memStore{}
	now := t0
	c := withStore(db, &now)
	h := fileHost{&treeHost{head: "c1",
		paths: []string{"package.json", "web/app.ts", ".gitattributes", ".github/CODEOWNERS", "api/gen.go"},
		files: map[string]string{".gitattributes": "api/gen.go linguist-generated\n", ".github/CODEOWNERS": "/web/ @acme/web\n"}}}
	got := c.Found(context.Background(), h, "Acme/App", "", time.Time{})
	if !got.Saved || got.CantRead || !got.Complete || got.CutShort || got.Head != "c1" || !got.ReadAt.Equal(t0) {
		t.Fatalf("state %+v", got)
	}
	for _, want := range []match.Entry{{Pattern: "package.json", From: "package.json"}, {Pattern: ".gitattributes", From: ".gitattributes"}, {Pattern: ".github/CODEOWNERS", From: ".github/CODEOWNERS"}} {
		if !has(got.Lists.Risky, want.Pattern, want.From) {
			t.Errorf("risky lacks %+v: %+v", want, got.Lists.Risky)
		}
	}
	if !has(got.Lists.Generated, "api/gen.go", ".gitattributes") {
		t.Errorf("generated lacks api/gen.go: %+v", got.Lists.Generated)
	}
	if len(got.Lists.Risky) < 4 { // the CODEOWNERS pattern too
		t.Errorf("risky %v", patterns(got.Lists.Risky))
	}
	if saved := db.saved["acme/app"]; saved.Head != "c1" || !saved.Complete || !slices.Equal(saved.Lists.Risky, got.Lists.Risky) {
		t.Fatalf("saved %+v", saved)
	}
	if !slices.Equal(h.fileReads, []string{".gitattributes", ".github/CODEOWNERS"}) {
		t.Errorf("files read %v", h.fileReads)
	}
	// Asking again reads nothing and writes nothing.
	c.Found(context.Background(), h, "acme/app", "", time.Time{})
	if _, _, tr := h.counts(); tr != 1 || db.writes != 1 {
		t.Errorf("%d tree reads, %d writes", tr, db.writes)
	}
}

// Fail closed: nothing saved yet and the tree can't be read: no entries,
// so the lists in force are used alone.
func TestFoundNothingSavedYet(t *testing.T) {
	t.Parallel()

	now := t0
	c := withStore(&memStore{}, &now)
	got := c.Found(context.Background(), &treeHost{fail: true}, "acme/app", "", time.Time{})
	if got.Saved || !got.CantRead || len(got.Lists.Risky)+len(got.Lists.Generated) != 0 {
		t.Fatalf("got %+v", got)
	}
}

// Fail closed: after a restart (a new cache on the same database) with
// the tree unreadable, the last saved entries stay in force.
func TestFoundCantReadKeepsLastSaved(t *testing.T) {
	t.Parallel()

	db := &memStore{}
	now := t0
	ctx := context.Background()
	h := fileHost{&treeHost{head: "c1", paths: []string{"go.mod", "main.go"}}}
	first := withStore(db, &now).Found(ctx, h, "acme/app", "", time.Time{})
	if !has(first.Lists.Risky, "go.mod", "go.mod") {
		t.Fatalf("first read %+v", first.Lists.Risky)
	}
	now = now.Add(time.Hour)
	again := withStore(db, &now).Found(ctx, &treeHost{fail: true}, "acme/app", "", time.Time{})
	if !again.Saved || !again.CantRead || again.Head != "c1" || !slices.Equal(again.Lists.Risky, first.Lists.Risky) || !again.ReadAt.Equal(t0) {
		t.Fatalf("after a restart, unreadable: %+v", again)
	}
	// The database down too: nothing in this copy yet, and CantLoad says
	// so (never taken for "nothing saved"); it is asked again after FailTTL.
	db.fail = true
	c := withStore(db, &now)
	if got := c.Found(ctx, &treeHost{fail: true}, "acme/app", "", time.Time{}); got.Saved || !got.CantLoad || !got.CantRead || got.Complete {
		t.Fatalf("database down: %+v", got)
	}
	db.fail = false
	now = now.Add(FailTTL)
	if got := c.Found(ctx, &treeHost{fail: true}, "acme/app", "", time.Time{}); !got.Saved || got.CantLoad || got.Head != "c1" || !got.Complete {
		t.Fatalf("database back: %+v", got)
	}
}

// Fail closed: after a restart with the database down, a tree cut short
// is never taken as the whole truth: the saved entries it lacks may still
// be there, so it is not complete and CantLoad says so. Once the database
// is back, nothing saved was dropped.
func TestFoundDatabaseDownCutShort(t *testing.T) {
	t.Parallel()

	db := &memStore{}
	now := t0
	ctx := context.Background()
	withStore(db, &now).Found(ctx, fileHost{&treeHost{head: "c1", paths: []string{"go.mod", "main.go"}}}, "acme/app", "", time.Time{})

	db.fail = true
	now = now.Add(time.Hour)
	c := withStore(db, &now) // a restart
	h := &treeHost{head: "c2", paths: []string{"package.json"}, cut: true}
	got := c.Found(ctx, fileHost{h}, "acme/app", "", time.Time{})
	if !got.CantLoad || got.Complete || !got.CutShort || !has(got.Lists.Risky, "package.json", "package.json") {
		t.Fatalf("database down, cut short: %+v", got)
	}

	db.fail = false
	now = now.Add(FailTTL)
	got = c.Found(ctx, fileHost{h}, "acme/app", "", time.Time{})
	if got.CantLoad || !has(got.Lists.Risky, "go.mod", "go.mod") || !has(got.Lists.Risky, "package.json", "package.json") || got.Head != "c1" {
		t.Fatalf("database back: %+v", got)
	}
	if saved := db.saved["acme/app"]; !has(saved.Lists.Risky, "go.mod", "go.mod") || !has(saved.Lists.Risky, "package.json", "package.json") {
		t.Fatalf("saved %+v", saved)
	}
}

// A database that is set but not connected yet (Saved answers nil) counts
// as not loaded, not as "no database": the entries read are never
// complete until the saved ones are read.
func TestFoundDatabaseNotConnectedYet(t *testing.T) {
	t.Parallel()

	now := t0
	c := &Trees{Now: func() time.Time { return now }, Saved: func() FoundStore { return nil }}
	got := c.Found(context.Background(), fileHost{&treeHost{head: "c1", paths: []string{"go.mod"}}}, "acme/app", "", time.Time{})
	if !got.CantLoad || got.Complete || !has(got.Lists.Risky, "go.mod", "go.mod") {
		t.Fatalf("got %+v", got)
	}
}

// Fail closed: a tree cut short only adds entries, keeping the head last
// read in full; the next tree read in full replaces them.
func TestFoundCutShortOnlyAdds(t *testing.T) {
	t.Parallel()

	db := &memStore{}
	now := t0
	ctx := context.Background()
	c := withStore(db, &now)
	h := &treeHost{head: "c1", paths: []string{"package.json", "web/app.ts"}}
	c.Found(ctx, fileHost{h}, "acme/app", "", time.Time{})

	h.head, h.paths, h.cut = "c2", []string{"go.mod"}, true
	now = now.Add(HeadTTL)
	got := c.Found(ctx, fileHost{h}, "acme/app", "", time.Time{})
	if !has(got.Lists.Risky, "package.json", "package.json") || !has(got.Lists.Risky, "go.mod", "go.mod") {
		t.Fatalf("cut short dropped or didn't add: %v", patterns(got.Lists.Risky))
	}
	if got.Head != "c1" || !got.Complete || !got.CutShort || !got.ReadAt.Equal(now) {
		t.Fatalf("cut short state %+v", got.Found)
	}

	h.head, h.cut = "c3", false
	now = now.Add(HeadTTL)
	got = c.Found(ctx, fileHost{h}, "acme/app", "", time.Time{})
	if has(got.Lists.Risky, "package.json", "package.json") || got.Head != "c3" || got.CutShort {
		t.Fatalf("a full read didn't replace: %+v", got.Found)
	}
	if saved := db.saved["acme/app"]; saved.Head != "c3" || has(saved.Lists.Risky, "package.json", "package.json") {
		t.Fatalf("saved %+v", saved)
	}
}

// A .gitattributes or CODEOWNERS that can't be read counts as cut short:
// its entries can't be dropped by that read.
func TestFoundUnreadableFileOnlyAdds(t *testing.T) {
	t.Parallel()

	now := t0
	ctx := context.Background()
	for name, h := range map[string]TreeReader{
		"read fails":         fileHost{&treeHost{head: "c1", paths: []string{"CODEOWNERS", "go.mod"}, fileFail: true}},
		"host reads no file": &treeHost{head: "c1", paths: []string{".gitattributes", "go.mod"}},
	} {
		got := withStore(&memStore{}, &now).Found(ctx, h, "acme/app", "", time.Time{})
		if got.Complete || !got.CutShort || !has(got.Lists.Risky, "go.mod", "go.mod") {
			t.Errorf("%s: %+v", name, got.Found)
		}
	}
	// No such files: a host that reads no file still reads in full.
	got := withStore(&memStore{}, &now).Found(ctx, &treeHost{head: "c1", paths: []string{"go.mod"}}, "acme/app", "", time.Time{})
	if !got.Complete || got.CutShort {
		t.Errorf("no files to read: %+v", got.Found)
	}
}

// Several server copies share the database: a copy whose read is older
// than the one saved only adds to it, and every copy ends on the newest.
func TestFoundSeveralCopies(t *testing.T) {
	t.Parallel()

	db := &memStore{}
	ctx := context.Background()
	newer, older := t0.Add(time.Minute), t0
	a, b := withStore(db, &newer), withStore(db, &older)
	a.Found(ctx, fileHost{&treeHost{head: "c2", paths: []string{"go.mod"}}}, "acme/app", "", time.Time{})
	got := b.Found(ctx, fileHost{&treeHost{head: "c1", paths: []string{"package.json"}}}, "acme/app", "", time.Time{})
	if got.Head != "c2" || !has(got.Lists.Risky, "go.mod", "go.mod") || !has(got.Lists.Risky, "package.json", "package.json") {
		t.Fatalf("the older read replaced the newer: %+v", got.Found)
	}
	if saved := db.saved["acme/app"]; saved.Head != "c2" || !saved.ReadAt.Equal(newer) {
		t.Fatalf("saved %+v", saved)
	}
}

// Every copy uses the saved entries: a copy that can't read the tree
// answers the last saved ones, even when another copy saved them, and a
// copy whose tree is still cached picks up what others saved within
// HeadTTL.
func TestFoundSeveralCopiesCantRead(t *testing.T) {
	t.Parallel()

	db := &memStore{}
	now := t0
	ctx := context.Background()
	a, b := withStore(db, &now), withStore(db, &now)
	ha := fileHost{&treeHost{head: "c1", paths: []string{"go.mod"}}}
	a.Found(ctx, ha, "acme/app", "", time.Time{})

	now = now.Add(time.Minute)
	b.Found(ctx, fileHost{&treeHost{head: "c2", paths: []string{"go.mod", "package.json"}}}, "acme/app", "", time.Time{})

	// A's tree is still cached (same head, within HeadTTL): nothing new yet.
	now = now.Add(HeadTTL)
	ha.head = "" // a later head read fails
	ha.fail = true
	got := a.Found(ctx, ha, "acme/app", "", time.Time{})
	if !got.CantRead || got.Head != "c2" || !has(got.Lists.Risky, "package.json", "package.json") {
		t.Fatalf("copy A can't read: answered %+v, want B's saved c2", got)
	}

	// Additions another copy saved for the same head reach a copy whose
	// tree is cached, within HeadTTL.
	ha.fail, ha.head, ha.paths = false, "c2", []string{"go.mod", "package.json"}
	now = now.Add(FailTTL)
	a.Found(ctx, ha, "acme/app", "", time.Time{})
	if err := func() error {
		_, err := db.UpdateFound(ctx, "acme/app", func(s Found, _ bool) (Found, bool) {
			s.Lists.Risky = append(slices.Clone(s.Lists.Risky), match.Entry{Pattern: "Makefile", From: "Makefile"})
			return s, true
		})
		return err
	}(); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if got := a.Found(ctx, ha, "acme/app", "", time.Time{}); has(got.Lists.Risky, "Makefile", "Makefile") {
		t.Fatalf("reloaded before HeadTTL")
	}
	now = now.Add(HeadTTL)
	if got := a.Found(ctx, ha, "acme/app", "", time.Time{}); !has(got.Lists.Risky, "Makefile", "Makefile") {
		t.Fatalf("copy A missed what was saved for its head: %v", patterns(got.Lists.Risky))
	}
}

// Found entries read before a database is there are saved once it is.
func TestFoundSavedOnceDatabaseIsThere(t *testing.T) {
	t.Parallel()

	db := &memStore{}
	now := t0
	ctx := context.Background()
	var live FoundStore
	c := &Trees{Now: func() time.Time { return now }, Saved: func() FoundStore { return live }}
	h := fileHost{&treeHost{head: "c1", paths: []string{"go.mod"}}}
	c.Found(ctx, h, "acme/app", "", time.Time{})
	live = db
	got := c.Found(ctx, h, "acme/app", "", time.Time{})
	if saved := db.saved["acme/app"]; saved.Head != "c1" || !has(got.Lists.Risky, "go.mod", "go.mod") {
		t.Fatalf("saved %+v, got %+v", saved, got)
	}
}

// When saving fails, the read is still in force in this copy, and saved
// once the database is back.
func TestFoundSaveFails(t *testing.T) {
	t.Parallel()

	db := &memStore{fail: true}
	now := t0
	ctx := context.Background()
	c := withStore(db, &now)
	h := fileHost{&treeHost{head: "c1", paths: []string{"go.mod"}}}
	if got := c.Found(ctx, h, "acme/app", "", time.Time{}); !got.Saved || !has(got.Lists.Risky, "go.mod", "go.mod") {
		t.Fatalf("database down: %+v", got)
	}
	db.fail = false
	c.Found(ctx, h, "acme/app", "", time.Time{})
	if db.writes != 0 {
		t.Fatalf("saved before FailTTL")
	}
	now = now.Add(FailTTL)
	c.Found(ctx, h, "acme/app", "", time.Time{})
	if saved := db.saved["acme/app"]; db.writes != 1 || saved.Head != "c1" {
		t.Fatalf("not saved once back: %d writes, %+v", db.writes, saved)
	}
}

// Without a database the entries live in the cache alone.
func TestFoundWithoutStore(t *testing.T) {
	t.Parallel()

	c, _ := clocked()
	got := c.Found(context.Background(), &treeHost{head: "c1", paths: []string{"go.mod"}}, "acme/app", "", time.Time{})
	if !got.Saved || got.Head != "c1" || !has(got.Lists.Risky, "go.mod", "go.mod") {
		t.Fatalf("got %+v", got)
	}
}

func entries(from string, ps ...string) []match.Entry {
	var out []match.Entry
	for _, p := range ps {
		out = append(out, match.Entry{Pattern: p, From: from})
	}
	return out
}

func TestMerge(t *testing.T) {
	t.Parallel()

	saved := Found{Head: "c1", Complete: true, ReadAt: t0, Lists: match.Found{Risky: entries("go.mod", "go.mod"), Generated: entries("x", "dist/**")}}
	full := Found{Head: "c2", Complete: true, ReadAt: t0.Add(time.Minute), Lists: match.Found{Risky: entries("package.json", "package.json")}}
	cut := Found{Head: "c2", CutShort: true, ReadAt: t0.Add(time.Minute), Lists: match.Found{Risky: entries("package.json", "package.json")}}

	if got, changed := Merge(Found{}, false, cut); !changed || got.Head != "c2" || got.Complete {
		t.Errorf("nothing saved: %+v %v", got, changed)
	}
	if got, changed := Merge(saved, true, full); !changed || got.Head != "c2" || len(got.Lists.Risky) != 1 || len(got.Lists.Generated) != 0 {
		t.Errorf("newer full read: %+v %v", got, changed)
	}
	if _, changed := Merge(saved, true, saved); changed {
		t.Error("the same read counts as a change")
	}
	got, changed := Merge(saved, true, cut)
	if !changed || got.Head != "c1" || !got.Complete || !got.CutShort || !got.ReadAt.Equal(cut.ReadAt) ||
		!slices.Equal(patterns(got.Lists.Risky), []string{"go.mod", "package.json"}) || len(got.Lists.Generated) != 1 {
		t.Errorf("cut short: %+v", got)
	}
	stale := full
	stale.ReadAt = t0.Add(-time.Minute)
	if got, _ := Merge(saved, true, stale); got.Head != "c1" || got.CutShort || !got.ReadAt.Equal(t0) || len(got.Lists.Risky) != 2 {
		t.Errorf("older full read: %+v", got)
	}

	// Adding stops at match.MaxOwnFound, counting the rest.
	var many []string
	for i := 0; i < match.MaxOwnFound; i++ {
		many = append(many, fmt.Sprintf("p%03d/**", i))
	}
	big := Found{Head: "c1", Complete: true, ReadAt: t0, Lists: match.Found{Risky: entries("x", many...), MoreRisky: 2}}
	got, _ = Merge(big, true, cut)
	if len(got.Lists.Risky) != match.MaxOwnFound || got.Lists.MoreRisky != 2 {
		t.Errorf("past the cap: %d entries, %d more", len(got.Lists.Risky), got.Lists.MoreRisky)
	}
	// The ones closest to the root are kept, as match.Find keeps them.
	if !has(got.Lists.Risky, "package.json", "package.json") || has(got.Lists.Risky, fmt.Sprintf("p%03d/**", match.MaxOwnFound-1), "x") {
		t.Errorf("past the cap kept the deepest: %v", patterns(got.Lists.Risky)[:3])
	}
}

// #1385: past match.MaxOwnFound the entries closest to the root are kept, and
// the ones counted but not listed are never added up: either side's hidden
// ones may be the other's.
func TestAddEntriesCap(t *testing.T) {
	t.Parallel()

	var deep, shallow []string
	for i := 0; i < match.MaxOwnFound; i++ {
		deep = append(deep, fmt.Sprintf("a/b/p%03d/**", i))
	}
	for i := 0; i < 10; i++ {
		shallow = append(shallow, fmt.Sprintf("q%02d/**", i))
	}
	got, more := addEntries(entries("x", deep...), 5, entries("y", shallow...), 0)
	if len(got) != match.MaxOwnFound || !has(got, "q00/**", "y") || has(got, fmt.Sprintf("a/b/p%03d/**", match.MaxOwnFound-1), "x") {
		t.Fatalf("kept %d, the shallow ones in: %v", len(got), has(got, "q00/**", "y"))
	}
	// MaxOwnFound+10 listed between them, at least MaxOwnFound+5 on the first
	// side: 10 not kept.
	if more != 10 {
		t.Errorf("more = %d, want 10", more)
	}
	// The same entries again add nothing and count nothing twice.
	if got2, more2 := addEntries(got, more, entries("y", shallow...), 0); len(got2) != match.MaxOwnFound || more2 != more {
		t.Errorf("again: %d entries, %d more, want %d more", len(got2), more2, more)
	}
	// Hidden on both sides: the larger side, not the sum.
	if _, m := addEntries(entries("x", "a/**"), 7, entries("x", "a/**"), 3); m != 7 {
		t.Errorf("hidden on both sides: %d more, want 7", m)
	}
}

// #1904: code under docs folders is kept outside the cap, as match.Find
// keeps it: 200 or more of a repository's own shallow entries merged from
// two heads never push it out, and it is never counted as more.
func TestAddEntriesKeepsDocsCode(t *testing.T) {
	t.Parallel()

	docs := match.DocsCodeAnywhere()
	var a, b []string
	for i := 0; i < match.MaxOwnFound; i++ {
		a = append(a, fmt.Sprintf("**/a%03d/**", i))
		b = append(b, fmt.Sprintf("**/b%03d/**", i))
	}
	have := append(entries("x", a...), entries("docs", docs...)...)
	add := append(entries("y", b...), entries("docs", docs...)...)
	got, more := addEntries(have, 0, add, 0)
	if len(got) != match.MaxFound {
		t.Errorf("kept %d entries, want %d", len(got), match.MaxFound)
	}
	for _, p := range docs {
		if !has(got, p, "docs") {
			t.Errorf("%s dropped out", p)
		}
	}
	if more != match.MaxOwnFound {
		t.Errorf("more = %d, want %d (the repository's own only)", more, match.MaxOwnFound)
	}
	// Still ordered as found lists are: shallowest first, then by pattern.
	if !slices.IsSortedFunc(got, func(x, y match.Entry) int {
		if dx, dy := match.Depth(x.Pattern), match.Depth(y.Pattern); dx != dy {
			return dx - dy
		}
		return strings.Compare(x.Pattern, y.Pattern)
	}) {
		t.Error("not in found-list order")
	}
}

// #1385: a read in full of another head replaces saved entries only when
// it was read more than MaxClockSkew after them, so two copies whose clocks
// differ can't put an older head's entries back in place of a newer one's.
func TestFoundSkewedCopies(t *testing.T) {
	t.Parallel()

	db := &memStore{}
	ctx := context.Background()
	aNow := t0
	bNow := t0.Add(2 * time.Second) // B's clock runs ahead
	a, b := withStore(db, &aNow), withStore(db, &bNow)
	// A reads the newer head c2; B, a moment later by its clock, the
	// older c1 it still knew.
	a.Found(ctx, fileHost{&treeHost{head: "c2", paths: []string{"go.mod"}}}, "acme/app", "", time.Time{})
	got := b.Found(ctx, fileHost{&treeHost{head: "c1", paths: []string{"package.json"}}}, "acme/app", "", time.Time{})
	if got.Head != "c2" || !has(got.Lists.Risky, "go.mod", "go.mod") || !has(got.Lists.Risky, "package.json", "package.json") {
		t.Fatalf("the older head replaced the newer: %+v", got.Found)
	}
	// Past MaxClockSkew, a read in full of another head replaces them.
	bNow = bNow.Add(MaxClockSkew + HeadTTL)
	got = b.Found(ctx, fileHost{&treeHost{head: "c3", paths: []string{"package.json"}}}, "acme/app", "", time.Time{})
	if got.Head != "c3" || has(got.Lists.Risky, "go.mod", "go.mod") || !has(got.Lists.Risky, "package.json", "package.json") {
		t.Fatalf("a later head didn't replace: %+v", got.Found)
	}
}

// ownersHost says where it reads CODEOWNERS from (nil: it doesn't say).
type ownersHost struct {
	fileHost
	places []string
}

func (h ownersHost) CodeownersPaths() []string { return h.places }

// CODEOWNERS is read where the code host says, first match wins; a reader
// that answers nil gets the default places.
func TestFoundCodeownersWhereTheHostSays(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		places []string
		want   string
	}{
		{[]string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"}, ".github/CODEOWNERS"},
		{nil, "CODEOWNERS"},
	} {
		now := t0
		h := ownersHost{fileHost{&treeHost{head: "c1",
			paths: []string{"CODEOWNERS", ".github/CODEOWNERS", "web/app.ts"},
			files: map[string]string{"CODEOWNERS": "/web/ @acme/web\n", ".github/CODEOWNERS": "/api/ @acme/api\n"}}}, tc.places}
		withStore(&memStore{}, &now).Found(context.Background(), h, "acme/app", "", time.Time{})
		if !slices.Equal(h.fileReads, []string{tc.want}) {
			t.Errorf("places %v: read %v, want %s", tc.places, h.fileReads, tc.want)
		}
	}
}

// #1385: places set on the cache are used for a reader that doesn't say;
// a reader that says wins.
func TestFoundCodeownersSetOnTheCache(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		reader []string
		want   string
	}{
		{nil, ".github/CODEOWNERS"},
		{[]string{"docs/CODEOWNERS"}, "docs/CODEOWNERS"},
	} {
		now := t0
		h := ownersHost{fileHost{&treeHost{head: "c1",
			paths: []string{"CODEOWNERS", ".github/CODEOWNERS", "docs/CODEOWNERS"},
			files: map[string]string{"CODEOWNERS": "", ".github/CODEOWNERS": "", "docs/CODEOWNERS": ""}}}, tc.reader}
		c := withStore(&memStore{}, &now)
		c.SetCodeowners([]string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"})
		c.Found(context.Background(), h, "acme/app", "", time.Time{})
		if !slices.Equal(h.fileReads, []string{tc.want}) {
			t.Errorf("reader %v: read %v, want %s", tc.reader, h.fileReads, tc.want)
		}
	}
}

// hangStore is a FoundStore whose calls wait for release (or their ctx),
// marking entered first: a database that hangs.
type hangStore struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *hangStore) hang(ctx context.Context) error {
	s.once.Do(func() { close(s.entered) })
	select {
	case <-s.release:
		return errors.New("database down")
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *hangStore) LoadFound(ctx context.Context, _ string) (Found, bool, error) {
	return Found{}, false, s.hang(ctx)
}

func (s *hangStore) UpdateFound(ctx context.Context, _ string, _ func(Found, bool) (Found, bool)) (Found, error) {
	return Found{}, s.hang(ctx)
}

// #1583 item 2: Found says itself whether its wait ran out while another
// read held the repository's turn reading the code host (Busy), or while
// that read hung in the database (not Busy: the database is the trouble).
// Either way the saved entries are unknown: CantLoad, never complete.
func TestFoundBusy(t *testing.T) {
	t.Parallel()
	// In a synctest bubble: synctest.Wait returns once the other read waits,
	// and the 50ms waits pass on fake time.
	synctest.Test(t, func(t *testing.T) {
		short := func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 50*time.Millisecond)
		}

		// Another read holds the turn, reading the tree from the code host.
		now := t0
		c := withStore(&memStore{}, &now)
		h := fileHost{&treeHost{head: "c1", paths: []string{"go.mod"}, slow: make(chan struct{})}}
		done := make(chan struct{})
		go func() {
			defer close(done)
			c.Found(context.Background(), h, "acme/app", "", time.Time{})
		}()
		synctest.Wait()
		e := c.get("acme/app")
		e.mu.Lock()
		head := e.head
		e.mu.Unlock()
		if head == "" {
			t.Fatal("the other read isn't past the head, waiting on the tree")
		}
		ctx, cancel := short()
		got := c.Found(ctx, h, "acme/app", "", time.Time{})
		cancel()
		if !got.CantLoad || !got.Busy || got.Complete {
			t.Errorf("busy reading the code host: %+v", got)
		}
		close(h.slow)
		<-done
		if got := c.Found(context.Background(), h, "acme/app", "", time.Time{}); got.CantLoad || got.Busy {
			t.Errorf("after the other read: %+v", got)
		}

		// Another read holds the turn, hung in the database.
		db := &hangStore{entered: make(chan struct{}), release: make(chan struct{})}
		c = &Trees{Now: func() time.Time { return now }, Saved: func() FoundStore { return db }}
		h = fileHost{&treeHost{head: "c1", paths: []string{"go.mod"}}}
		done = make(chan struct{})
		go func() {
			defer close(done)
			c.Found(context.Background(), h, "acme/app", "", time.Time{})
		}()
		<-db.entered
		ctx, cancel = short()
		got = c.Found(ctx, h, "acme/app", "", time.Time{})
		cancel()
		if !got.CantLoad || got.Busy || got.Complete {
			t.Errorf("database hung: %+v", got)
		}
		close(db.release)
		<-done
	})
}

// ctxStore is a memStore whose calls, while hang is set, wait for their
// ctx to end and fail with its error: a caller that gave up, not a
// database that is down.
type ctxStore struct {
	memStore
	hang bool
	// gaveUp, when set, is the caller's cancel: a hanging call makes the
	// caller give up as it reaches the database, never earlier (a wall-clock
	// limit could also end the host's read on a busy runner).
	gaveUp context.CancelFunc
}

func (s *ctxStore) giveUp() {
	if s.gaveUp != nil {
		s.gaveUp()
	}
}

func (s *ctxStore) LoadFound(ctx context.Context, repo string) (Found, bool, error) {
	if s.hang {
		s.giveUp()
		<-ctx.Done()
		return Found{}, false, ctx.Err()
	}
	return s.memStore.LoadFound(ctx, repo)
}

func (s *ctxStore) UpdateFound(ctx context.Context, repo string, fn func(Found, bool) (Found, bool)) (Found, error) {
	if s.hang {
		s.giveUp()
		<-ctx.Done()
		return Found{}, ctx.Err()
	}
	return s.memStore.UpdateFound(ctx, repo, fn)
}

// #1601 item 1: a save or read of the saved entries that fails only
// because the caller's ctx ended holds nobody else off the database:
// the next caller saves and reads at once. Until then the saved entries
// are unknown (CantLoad, never complete).
func TestFoundCallerGaveUp(t *testing.T) {
	t.Parallel()

	// The caller gives up as the database is reached (ctxStore.gaveUp), not
	// after a fixed 50ms that a busy runner's host read could use up (main
	// red, 2026-12-15).
	ctx, cancel := context.WithCancel(context.Background())
	db := &ctxStore{hang: true, gaveUp: cancel}
	now := t0
	c := &Trees{Now: func() time.Time { return now }, Saved: func() FoundStore { return db }}
	h := fileHost{&treeHost{head: "c1", paths: []string{"go.mod"}}}
	got := c.Found(ctx, h, "acme/app", "", time.Time{})
	cancel()
	if !got.CantLoad || got.Complete || !has(got.Lists.Risky, "go.mod", "go.mod") {
		t.Fatalf("caller gave up: %+v", got)
	}
	e := c.get("acme/app")
	e.mu.Lock()
	saveFail, loadFail := e.found.saveFailAt, e.found.loadFailAt
	e.mu.Unlock()
	if !saveFail.IsZero() || !loadFail.IsZero() {
		t.Fatalf("counted as failed: save %v, load %v", saveFail, loadFail)
	}

	db.hang = false // same time: well before FailTTL
	got = c.Found(context.Background(), h, "acme/app", "", time.Time{})
	if got.CantLoad || db.writes != 1 || db.saved["acme/app"].Head != "c1" {
		t.Fatalf("next caller held off: %+v, %d writes", got, db.writes)
	}
}

// A database that really fails, while the caller still waits, still holds
// others off for FailTTL.
func TestFoundFailureStillCounts(t *testing.T) {
	t.Parallel()

	db := &memStore{fail: true}
	now := t0
	c := withStore(db, &now)
	c.Found(context.Background(), fileHost{&treeHost{head: "c1", paths: []string{"go.mod"}}}, "acme/app", "", time.Time{})
	e := c.get("acme/app")
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.found.saveFailAt.IsZero() {
		t.Fatalf("a failed save wasn't counted")
	}
}

// KeptFound gives the entries in force from memory: no read of the code
// host or the database, and no wait for a read under way.
func TestKeptFoundWaitsForNothing(t *testing.T) {
	t.Parallel()

	db := &memStore{}
	now := t0
	c := withStore(db, &now)
	if _, ok := c.KeptFound("acme/app"); ok {
		t.Fatal("entries kept before any read")
	}
	h := fileHost{&treeHost{head: "c1", paths: []string{"package.json"}}}
	want := c.Found(context.Background(), h, "acme/app", "", time.Time{})
	now = now.Add(time.Hour) // due again
	e := c.get("acme/app")
	e.sem <- struct{}{} // another read holds the turn
	defer func() { <-e.sem }()
	got, ok := c.KeptFound("Acme/App")
	if !ok || !got.Saved || got.CantRead || got.CantLoad || !slices.Equal(got.Lists.Risky, want.Lists.Risky) {
		t.Fatalf("kept %+v %v; want %+v", got, ok, want)
	}
	if _, _, tr := h.counts(); tr != 1 {
		t.Errorf("%d tree reads", tr)
	}
}

// Fail closed: while the saved entries can't be read, what this copy read
// may lack some, so none are given as kept.
func TestKeptFoundNeedsTheSavedOnes(t *testing.T) {
	t.Parallel()

	now := t0
	c := &Trees{Now: func() time.Time { return now }, Saved: func() FoundStore { return nil }}
	h := fileHost{&treeHost{head: "c1", paths: []string{"package.json"}}}
	if got := c.Found(context.Background(), h, "acme/app", "", time.Time{}); !got.CantLoad {
		t.Fatalf("not a copy without its database: %+v", got)
	}
	if got, ok := c.KeptFound("acme/app"); ok {
		t.Fatalf("given as kept: %+v", got)
	}
}
