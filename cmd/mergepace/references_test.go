package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// testDocs is a doc source for these tests: each address's text, and how
// often each was read. It's registered once in sources.Default under its
// own name, which no other test uses.
type testDocs struct {
	mu    sync.Mutex
	texts map[string]string
	reads map[string]int
}

const testDocsName = "testdocs"

func (*testDocs) Name() string { return testDocsName }
func (*testDocs) Spec() integration.Spec {
	return integration.Spec{Name: testDocsName, Title: "Test documents", Area: integration.AreaDocSource}
}
func (*testDocs) Check(string) error       { return nil }
func (*testDocs) Changes() sources.Changes { return sources.ChangesDaily }
func (d *testDocs) Read(_ context.Context, address string) (sources.Doc, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reads[address]++
	return sources.Doc{Title: address, Text: d.texts[address]}, nil
}

func (d *testDocs) set(address, text string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.texts[address] = text
}

func (d *testDocs) readsOf(address string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.reads[address]
}

var (
	docsOnce sync.Once
	docs     = &testDocs{texts: map[string]string{}, reads: map[string]int{}}
	docsSeq  atomic.Int64 // makes each address unique, see fresh
)

// fresh is an address no earlier run has read: docs is shared by the
// whole process, so a test that counts reads names its own address each
// run (go test -count runs it again with the counts kept).
func (*testDocs) fresh(name string) string {
	return fmt.Sprintf("%s-%d", name, docsSeq.Add(1))
}

func useTestDocs() *testDocs {
	docsOnce.Do(func() { sources.Default.Register(docs) })
	return docs
}

// A settings row written with references saves them (and wakes the
// reader); the reader saves the server's references, reads what is due
// once, pins it, holds a newer version, and a row cleared removes the
// repository's references.
func TestReferencesSavedAndRead(t *testing.T) {
	t.Parallel()
	d := useTestDocs()
	handbook := d.fresh("handbook")
	d.set(handbook, "one")
	d.set("server-guide", "guide")
	db := levelsDB(t, 1)[0]
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := []agentrules.Reference{{Source: testDocsName, Address: "server-guide", Title: "Guide"}}
	rr := newReferenceReader(func() *store.DB { return db }, server, log)
	rr.now = func() time.Time { return now }
	p := &persister{log: log, now: func() time.Time { return now }, refs: rr}

	st := settings.Settings{Repo: "acme/app", AgentReferences: []agentrules.Reference{{Source: testDocsName, Address: handbook, Title: "Handbook", AddedBy: "42"}}}
	p.saveReferences(ctx, db, settings.Change{Key: "acme/app", Settings: st, Saved: true})
	select {
	case <-rr.kicks:
	default:
		t.Error("a new reference didn't wake the reader")
	}
	refs, err := db.References(ctx, store.RefLevelRepository, "acme/app")
	if err != nil || len(refs) != 1 || refs[0].Title != "Handbook" || refs[0].AddedBy != "42" || refs[0].State != agentrules.StateNew {
		t.Fatalf("saved: %+v, %v", refs, err)
	}

	rr.look(ctx)
	refs, _ = db.References(ctx, store.RefLevelRepository, "acme/app")
	if refs[0].Pin != sources.VersionOf("one") || refs[0].PinnedText != "one" || refs[0].NextRead.Sub(now) < time.Hour {
		t.Fatalf("after a look: %+v; want it pinned and read again later", refs[0])
	}
	srv, _ := db.References(ctx, store.RefLevelServer, "")
	if len(srv) != 1 || srv[0].PinnedText != "guide" {
		t.Fatalf("the server's references: %+v; want saved and pinned", srv)
	}
	rr.look(ctx)
	if n := d.readsOf(handbook); n != 1 {
		t.Fatalf("read %d times by two looks; want once (the second has nothing due)", n)
	}

	// A day later a newer version is held, and the pin kept.
	d.set(handbook, "two")
	now = now.Add(25 * time.Hour)
	rr.look(ctx)
	refs, _ = db.References(ctx, store.RefLevelRepository, "acme/app")
	if refs[0].PinnedText != "one" || refs[0].HeldText != "two" || refs[0].State != agentrules.StateHeld {
		t.Fatalf("a newer version: %+v; want it held", refs[0])
	}

	// The same references again change nothing and don't wake the reader.
	p.saveReferences(ctx, db, settings.Change{Key: "acme/app", Settings: st, Saved: true})
	select {
	case <-rr.kicks:
		t.Error("an unchanged save woke the reader")
	default:
	}
	p.saveReferences(ctx, db, settings.Change{Key: "acme/app"})
	if refs, _ := db.References(ctx, store.RefLevelRepository, "acme/app"); len(refs) != 0 {
		t.Fatalf("cleared settings kept %+v", refs)
	}
}

// A reference whose source this server no longer knows is kept, with why
// in plain words, rather than dropped.
func TestReadReferenceUnknownSource(t *testing.T) {
	t.Parallel()
	r, _ := (&referenceReader{}).readReference(context.Background(), store.StoredReference{Reference: agentrules.Reference{Source: "gone", Address: "x"}})
	if r.Err == nil || r.Err.Error() != `Mergepace doesn't read documents from "gone" any more. Remove this reference, or add the document from another place.` {
		t.Fatalf("read: %+v", r)
	}
}

// A look that read the full batch looks again soon; one that read fewer
// waits for the timer.
func TestReferenceLookAgainAfterFullBatch(t *testing.T) {
	t.Parallel()
	d := useTestDocs()
	db := levelsDB(t, 1)[0]
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rr := newReferenceReader(func() *store.DB { return db }, nil, log)
	rr.now = func() time.Time { return now }
	var soons atomic.Int32 // how often a look asked for another look to be scheduled
	rr.soon = func() time.Duration { soons.Add(1); return time.Millisecond }
	var list []agentrules.Reference
	for i := 0; i < referenceLookMost+1; i++ {
		a := fmt.Sprintf("backlog-%d", i)
		d.set(a, a)
		list = append(list, agentrules.Reference{Source: testDocsName, Address: a})
	}
	// Ten per repository (the most), so two repositories hold 21.
	for n, repo := range []string{"acme/one", "acme/two", "acme/three"} {
		part := list[n*10 : min(len(list), n*10+10)]
		if len(part) == 0 {
			break
		}
		if _, err := db.SaveReferences(ctx, store.RefLevelRepository, repo, part, now); err != nil {
			t.Fatal(err)
		}
	}
	rr.look(ctx) // reads 20 of 21: the batch is full
	select {
	case <-rr.kicks:
	case <-time.After(time.Minute): // a safety net, far longer than the test needs
		t.Fatal("a full batch didn't ask for another look")
	}
	before := soons.Load()
	rr.look(ctx) // reads the last one: fewer than a batch
	if soons.Load() != before {
		t.Fatal("a short batch asked for another look; it waits for the timer")
	}
}

// gitHost is a fake GitHub holding acme/handbook (ID 42, owner ID 7) with
// docs/rules.md. After rename, 42 is acme/guides and a new repository (ID
// 43, another owner) has taken the name acme/handbook. It counts the
// reads of a repository by name and by ID.
type gitHost struct {
	renamed        atomic.Bool
	transferred    atomic.Bool // acme/handbook now answers as other-org's
	gone           atomic.Bool // the repository with ID 42 can't be read
	pushed         atomic.Bool // main of the repository with ID 42 moved on to c44
	files          atomic.Int64
	byName, byID   atomic.Int64
	handbookByName atomic.Int64
}

func (h *gitHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	repo42 := `{"id": 42, "full_name": "acme/handbook", "owner": {"id": 7, "login": "acme"}, "private": true, "default_branch": "main"}`
	if h.renamed.Load() {
		repo42 = `{"id": 42, "full_name": "acme/guides", "owner": {"id": 7, "login": "acme"}, "private": true, "default_branch": "main"}`
	}
	if h.transferred.Load() {
		repo42 = `{"id": 42, "full_name": "other-org/handbook", "owner": {"id": 9, "login": "other-org"}, "private": true, "default_branch": "main"}`
	}
	repo43 := `{"id": 43, "full_name": "acme/handbook", "owner": {"id": 8, "login": "acme"}, "private": false, "default_branch": "main"}`
	file := func(text string) {
		fmt.Fprintf(w, `{"type": "file", "encoding": "base64", "size": %d, "content": %q}`, len(text), base64.StdEncoding.EncodeToString([]byte(text)))
	}
	p := r.URL.Path
	switch {
	case p == "/repositories/42" && h.gone.Load():
		h.byID.Add(1)
		http.NotFound(w, r)
	case p == "/repositories/42":
		h.byID.Add(1)
		io.WriteString(w, repo42)
	case p == "/repos/acme/handbook":
		h.byName.Add(1)
		h.handbookByName.Add(1)
		if h.renamed.Load() {
			io.WriteString(w, repo43)
		} else {
			io.WriteString(w, repo42)
		}
	case p == "/repos/acme/guides" && h.renamed.Load():
		h.byName.Add(1)
		io.WriteString(w, repo42)
	case strings.HasSuffix(p, "/branches/main"):
		h.files.Add(1)
		sha := "c42"
		if p == "/repos/acme/handbook/branches/main" && h.renamed.Load() {
			sha = "c43"
		} else if h.pushed.Load() {
			sha = "c44"
		}
		fmt.Fprintf(w, `{"commit": {"sha": %q}}`, sha)
	case strings.Contains(p, "/git/trees/"):
		h.files.Add(1)
		io.WriteString(w, `{"tree": [{"path": "docs", "type": "tree"}, {"path": "docs/rules.md", "type": "blob"}], "truncated": false}`)
	case strings.HasSuffix(p, "/contents/docs/rules.md") && r.URL.Query().Get("ref") == "c42":
		file("Be kind.")
	case strings.HasSuffix(p, "/contents/docs/rules.md") && r.URL.Query().Get("ref") == "c44":
		file("Be kinder.")
	case strings.HasSuffix(p, "/contents/docs/rules.md") && r.URL.Query().Get("ref") == "c43":
		file("Another repository's rules.")
	default:
		http.NotFound(w, r)
	}
}

// A git reference is read through the GitHub client: the first read finds
// the repository by the address's name and saves its ID, owner ID and
// visibility; after a rename (and another repository taking the old name)
// it is read by that ID, under the new name, never by name, so it still
// reads the same repository; and a restart serves the saved pin and
// columns with nothing read again.
func TestGitReferenceReadByRepositoryID(t *testing.T) {
	t.Parallel()
	host := &gitHost{}
	srv := githubtest.NewServer(t, host)
	gh := &github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	dbs := levelsDB(t, 2)
	db := dbs[0]
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rr := newReferenceReader(func() *store.DB { return db }, nil, log)
	rr.now = func() time.Time { return now }
	rr.readGitThrough(gitDocs{gh}, gh.Host())
	guide := agentrules.Reference{Source: "git", Address: "acme/handbook:docs/rules.md", Title: "Rules"}
	if _, err := db.SaveReferences(ctx, store.RefLevelRepository, "acme/app", []agentrules.Reference{guide}, now); err != nil {
		t.Fatal(err)
	}

	rr.look(ctx)
	refs, err := db.References(ctx, store.RefLevelRepository, "acme/app")
	want := store.ReferenceTarget{Host: gh.Host(), RepoID: "42", OwnerID: "7", Public: false}
	if err != nil || len(refs) != 1 || refs[0].Pin != "c42" || refs[0].PinnedText != "Be kind." || refs[0].Target != want {
		t.Fatalf("first read: %+v, %v; want it pinned with the repository's ID, owner and visibility", refs, err)
	}
	if !refs[0].NextRead.IsZero() {
		t.Errorf("next read %v: a git reference is read again on a push, not on a timer", refs[0].NextRead)
	}

	// Renamed; another repository took the old name. A read (as a push
	// would ask for) reads the same repository, by its ID.
	host.renamed.Store(true)
	host.byName.Store(0)
	r, read, err := db.ReadReference(ctx, refs[0].ID, rr.readReference, nil, referenceNext(now), now, true)
	if err != nil || !read || r.Pin != "c42" || r.PinnedText != "Be kind." || r.HeldPin != "" || r.Problem != "" || r.Target != want {
		t.Fatalf("after the rename: %+v, %v, %v; want the same repository read", r, read, err)
	}
	if host.byName.Load() != 0 {
		t.Errorf("after the rename, read by name %d times; want none", host.byName.Load())
	}
	if host.handbookByName.Load() != 1 {
		t.Errorf("acme/handbook read by name %d times; want only at the first read", host.handbookByName.Load())
	}
	if host.byID.Load() != 1 {
		t.Errorf("read by ID %d times; want once", host.byID.Load())
	}

	// A restart (another server copy) has the saved columns and reads
	// nothing again.
	again := newReferenceReader(func() *store.DB { return dbs[1] }, nil, log)
	again.now = func() time.Time { return now.Add(48 * time.Hour) }
	again.readGitThrough(gitDocs{gh}, gh.Host())
	calls := host.byID.Load() + host.byName.Load()
	again.look(ctx)
	after, err := dbs[1].References(ctx, store.RefLevelRepository, "acme/app")
	if err != nil || len(after) != 1 || after[0].Target != want || after[0].Pin != "c42" {
		t.Fatalf("after a restart: %+v, %v", after, err)
	}
	if got := host.byID.Load() + host.byName.Load(); got != calls {
		t.Errorf("a restart read the repository %d times; want none", got-calls)
	}

	// Saved for another code host: never read here by the same ID.
	other := r
	other.Target.Host = "ghe.example.com"
	if res, target := rr.readReference(ctx, other); res.Err == nil || !strings.Contains(res.Err.Error(), "ghe.example.com") || target.Known() {
		t.Fatalf("another code host: %+v, %+v; want it refused", res, target)
	}
	// Without a code host, a git reference says so and keeps nothing.
	if res, _ := (&referenceReader{}).readReference(ctx, store.StoredReference{Reference: guide}); res.Err == nil {
		t.Fatal("read with no code host")
	}
}

// A repository-level git reference whose repository was transferred to
// another organization before its first read (GitHub answers the old name
// with the moved repository) is refused: nothing is read or pinned, and no
// organization is saved as the one the rule allows.
func TestGitReferenceFirstReadOtherOrganization(t *testing.T) {
	t.Parallel()
	host := &gitHost{}
	host.transferred.Store(true)
	srv := githubtest.NewServer(t, host)
	gh := &github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	db := levelsDB(t, 1)[0]
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	rr := newReferenceReader(func() *store.DB { return db }, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	rr.now = func() time.Time { return now }
	rr.readGitThrough(gitDocs{gh}, gh.Host())
	guide := agentrules.Reference{Source: "git", Address: "acme/handbook:docs/rules.md", Title: "Rules"}
	if _, err := db.SaveReferences(ctx, store.RefLevelRepository, "acme/app", []agentrules.Reference{guide}, now); err != nil {
		t.Fatal(err)
	}

	rr.look(ctx)
	refs, err := db.References(ctx, store.RefLevelRepository, "acme/app")
	if err != nil || len(refs) != 1 {
		t.Fatalf("references: %+v, %v", refs, err)
	}
	if r := refs[0]; r.Pin != "" || r.PinnedText != "" || r.Target.Known() || r.Target.OwnerID != "" || !strings.Contains(r.Problem, "another organization") {
		t.Fatalf("transferred away: %+v; want nothing pinned, no repository saved, and the problem said", r)
	}
	if n := host.files.Load(); n != 0 {
		t.Errorf("read %d branches or file lists of the moved repository; want none", n)
	}
}

// A git reference's owner is checked on every read, at each level, with no
// event about the move: after acme/handbook moved to another organization
// the next read reads no file, keeps nothing, drops what was held and stops
// the reference ("Can't send …: it moved to another organization"), and it
// is read again at its next time; one whose owner can't be read is stopped
// the same way (fail closed); and once the owner is the one saved again,
// the pin is served again.
func TestGitReferenceOwnerCheckedOnEveryRead(t *testing.T) {
	t.Parallel()
	for _, level := range []struct{ name, repo string }{{store.RefLevelRepository, "acme/app"}, {store.RefLevelServer, ""}} {
		t.Run(level.name, func(t *testing.T) {
			t.Parallel()
			host := &gitHost{}
			srv := githubtest.NewServer(t, host)
			gh := &github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
			db := levelsDB(t, 1)[0]
			ctx := context.Background()
			now := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
			guide := agentrules.Reference{Source: "git", Address: "acme/handbook:docs/rules.md", Title: "Rules"}
			var server []agentrules.Reference // the server's file's, saved by the reader
			if level.name == store.RefLevelServer {
				server = []agentrules.Reference{guide}
			} else if _, err := db.SaveReferences(ctx, level.name, level.repo, []agentrules.Reference{guide}, now); err != nil {
				t.Fatal(err)
			}
			rr := newReferenceReader(func() *store.DB { return db }, server, slog.New(slog.NewTextHandler(io.Discard, nil)))
			rr.now = func() time.Time { return now }
			rr.readGitThrough(gitDocs{gh}, gh.Host())
			rr.look(ctx)
			refs, err := db.References(ctx, level.name, level.repo)
			if err != nil || len(refs) != 1 || refs[0].Served() != "c42" || refs[0].Target.OwnerID != "7" {
				t.Fatalf("first read: %+v, %v", refs, err)
			}
			id := refs[0].ID
			read := func() store.StoredReference {
				t.Helper()
				r, ok, err := db.ReadReference(ctx, id, rr.readReference, nil, referenceNext(now), now, true)
				if err != nil || !ok {
					t.Fatalf("read: %v, %v", ok, err)
				}
				return r
			}

			host.transferred.Store(true)
			files := host.files.Load()
			r := read()
			if r.State != agentrules.StateStopped || r.Served() != "" || r.HeldPin != "" ||
				!strings.HasPrefix(r.Problem, "Can't send git:acme/handbook:docs/rules.md: it moved to another organization") {
				t.Fatalf("moved: %+v; want it stopped, with why", r)
			}
			if n := host.files.Load() - files; n != 0 {
				t.Errorf("read %d branches or file lists of the moved repository; want none", n)
			}
			if r.NextRead.IsZero() {
				t.Error("a stopped reference isn't read again at its next time")
			}
			if pins := store.ReferencePins([]store.StoredReference{r}); len(pins) != 0 {
				t.Errorf("a stopped reference counts in rules_version: %v", pins)
			}

			host.transferred.Store(false)
			host.gone.Store(true)
			if r := read(); r.State != agentrules.StateStopped || r.Served() != "" || !strings.Contains(r.Problem, "couldn't check which organization") {
				t.Fatalf("owner can't be read: %+v; want it stopped (fail closed)", r)
			}

			host.gone.Store(false)
			if r := read(); r.Served() != "c42" || r.State != agentrules.StatePinned || r.Problem != "" {
				t.Fatalf("back with its organization: %+v; want the pin served again", r)
			}
		})
	}
}

// Without a code host, a git reference that was pinned is stopped: who
// owns its repository can't be checked (fail closed).
func TestGitReferenceStoppedWithoutCodeHost(t *testing.T) {
	t.Parallel()
	r := store.StoredReference{Reference: agentrules.Reference{Source: "git", Address: "acme/handbook:docs/rules.md", Title: "Rules"},
		Target: store.ReferenceTarget{Host: "github.com", RepoID: "42", OwnerID: "7"}}
	res, target := (&referenceReader{}).readReference(context.Background(), r)
	if !res.Stop || res.Err == nil || target.Known() {
		t.Fatalf("no code host: %+v, %+v; want it stopped", res, target)
	}
}

// A push to a protected branch, noted through the server's store
// (launcherDB, as the webhook notes it), wakes the reader, whose read moves
// the pin to the pushed commit (its reference_moved event: the store's
// TestReferencePushMovesPin); the
// next push, to a branch that isn't protected, is read and held.
func TestGitReferencePushMovesPin(t *testing.T) {
	t.Parallel()
	host := &gitHost{}
	srv := githubtest.NewServer(t, host)
	gh := &github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	db := levelsDB(t, 1)[0]
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rr := newReferenceReader(func() *store.DB { return db }, nil, log)
	rr.now = func() time.Time { return now }
	rr.readGitThrough(gitDocs{gh}, gh.Host())
	p := &persister{refs: rr}
	p.conn.Store(db)
	l := launcherDB{p}
	guide := agentrules.Reference{Source: "git", Address: "acme/handbook:docs/rules.md", Title: "Rules"}
	if _, err := db.SaveReferences(ctx, store.RefLevelRepository, "acme/app", []agentrules.Reference{guide}, now); err != nil {
		t.Fatal(err)
	}
	rr.look(ctx)
	refs, err := l.ReferencesTo(ctx, gh.Host(), "42")
	if err != nil || len(refs) != 1 || refs[0].Pin != "c42" {
		t.Fatalf("first read: %+v, %v", refs, err)
	}

	host.pushed.Store(true)
	push := store.ReferencePush{Head: "c44", By: "push to protected main by octo"}
	if err := l.NoteReferencePush(ctx, []int64{refs[0].ID}, push, now); err != nil {
		t.Fatal(err)
	}
	select {
	case <-rr.kicks:
	default:
		t.Fatal("a noted push didn't wake the reader")
	}
	rr.look(ctx)
	after, _ := db.References(ctx, store.RefLevelRepository, "acme/app")
	if after[0].Pin != "c44" || after[0].PinnedText != "Be kinder." || after[0].HeldPin != "" || after[0].PushHead != "" {
		t.Fatalf("after the push: %+v; want c44 pinned", after[0])
	}

	// Unprotected: read at once, and held.
	host.pushed.Store(false) // main is back at c42
	if err := l.NoteReferencePush(ctx, []int64{refs[0].ID}, store.ReferencePush{}, now); err != nil {
		t.Fatal(err)
	}
	rr.look(ctx)
	after, _ = db.References(ctx, store.RefLevelRepository, "acme/app")
	if after[0].Pin != "c44" || after[0].HeldPin != "c42" {
		t.Fatalf("an unprotected push: %+v; want c42 held", after[0])
	}
}

// skillHost is a fake GitHub holding fabrikam/skills (ID 50, owner ID 9,
// public unless private is set) with the skill folder debugging; after
// pushed, main is at s2 with a new SKILL.md.
type skillHost struct {
	private, pushed atomic.Bool
}

func (h *skillHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	repo := fmt.Sprintf(`{"id": 50, "full_name": "fabrikam/skills", "owner": {"id": 9, "login": "fabrikam"}, "private": %t, "default_branch": "main"}`, h.private.Load())
	file := func(text string) {
		fmt.Fprintf(w, `{"type": "file", "encoding": "base64", "size": %d, "content": %q}`, len(text), base64.StdEncoding.EncodeToString([]byte(text)))
	}
	ref := r.URL.Query().Get("ref")
	switch p := r.URL.Path; {
	case p == "/repos/fabrikam/skills" || p == "/repositories/50":
		io.WriteString(w, repo)
	case p == "/repos/fabrikam/skills/branches/main":
		sha := "s1"
		if h.pushed.Load() {
			sha = "s2"
		}
		fmt.Fprintf(w, `{"commit": {"sha": %q}}`, sha)
	case strings.Contains(p, "/git/trees/"):
		io.WriteString(w, `{"tree": [{"path": "debugging", "type": "tree"}, {"path": "debugging/SKILL.md", "type": "blob"},
			{"path": "debugging/scripts", "type": "tree"}, {"path": "debugging/scripts/check.sh", "type": "blob"}], "truncated": false}`)
	case strings.HasSuffix(p, "/contents/debugging/SKILL.md"):
		file("Find the cause first (" + ref + ").\n")
	case strings.HasSuffix(p, "/contents/debugging/scripts/check.sh"):
		file("#!/bin/sh\necho ok\n")
	default:
		http.NotFound(w, r)
	}
}

// A skill from another organization's public repository is read as a
// folder, its files kept whole, with its repository saved as another
// organization's. A push to its protected branch is held, the old pin
// served (that organization's reviews didn't decide for this one); once
// the repository turns private it is not served at the next read, with no
// fallback to the pin. The server level has no organization, so a public
// skill it names is held the same way.
func TestPublicSkillOtherOrganization(t *testing.T) {
	t.Parallel()
	for _, level := range []struct{ name, repo string }{{store.RefLevelRepository, "acme/app"}, {store.RefLevelServer, ""}} {
		t.Run(level.name, func(t *testing.T) {
			t.Parallel()
			host := &skillHost{}
			srv := githubtest.NewServer(t, host)
			gh := &github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
			db := levelsDB(t, 1)[0]
			ctx := context.Background()
			now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
			skill := agentrules.Reference{Source: "git", Address: "fabrikam/skills:debugging", Title: "debugging", Kind: agentrules.KindSkill,
				Name: "debugging", When: "Before fixing any bug", Roles: []string{"builder"}}
			var server []agentrules.Reference // the server's file's, saved by the reader
			if level.name == store.RefLevelServer {
				server = []agentrules.Reference{skill}
			} else if _, err := db.SaveReferences(ctx, level.name, level.repo, []agentrules.Reference{skill}, now); err != nil {
				t.Fatal(err)
			}
			rr := newReferenceReader(func() *store.DB { return db }, server, slog.New(slog.NewTextHandler(io.Discard, nil)))
			rr.now = func() time.Time { return now }
			rr.readGitThrough(gitDocs{gh}, gh.Host())
			rr.look(ctx)
			refs, err := db.References(ctx, level.name, level.repo)
			want := store.ReferenceTarget{Host: gh.Host(), RepoID: "50", OwnerID: "9", Public: true, Foreign: true}
			if err != nil || len(refs) != 1 || refs[0].Served() != "s1" || refs[0].Target != want || refs[0].Problem != "" {
				t.Fatalf("first read: %+v, %v; want s1 pinned, saved as another organization's", refs, err)
			}
			files, err := sources.DecodeSkill(refs[0].PinnedText)
			if err != nil || len(files) != 2 || files[0].Text != "Find the cause first (s1).\n" || files[1].Path != "scripts/check.sh" {
				t.Fatalf("files kept: %+v, %v", files, err)
			}
			if got := agentrules.HasScripts([]string{files[0].Path, files[1].Path}); len(got) != 1 || got[0] != "scripts/check.sh" {
				t.Errorf("HasScripts = %q", got)
			}

			host.pushed.Store(true)
			if err := db.NoteReferencePush(ctx, []int64{refs[0].ID}, store.ReferencePush{Head: "s2", By: "push to protected main by octo"}, now); err != nil {
				t.Fatal(err)
			}
			rr.look(ctx)
			refs, _ = db.References(ctx, level.name, level.repo)
			if r := refs[0]; r.Served() != "s1" || r.HeldPin != "s2" || r.State != agentrules.StateHeld {
				t.Fatalf("after a protected push: %+v; want s2 held, s1 served", r)
			}

			host.private.Store(true)
			r, ok, err := db.ReadReference(ctx, refs[0].ID, rr.readReference, store.MovedByPush, referenceNext(now), now, true)
			if err != nil || !ok || r.Served() != "" || r.HeldPin != "" || r.State != agentrules.StateStopped ||
				!strings.HasPrefix(r.Problem, "Can't send debugging: it's private now.") {
				t.Fatalf("private now: %+v, %v, %v; want it stopped, nothing served", r, ok, err)
			}
			if pins := store.ReferencePins([]store.StoredReference{r}); len(pins) != 0 {
				t.Errorf("a private skill counts in rules_version: %v", pins)
			}
		})
	}
}
