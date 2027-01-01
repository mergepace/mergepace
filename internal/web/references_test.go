package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// refsDB is the saved references, in memory, by level: the server's, an
// organization's or a project's by where they are saved (store.RefAt), and
// the repository's. saved records SaveReferences.
type refsDB struct {
	LauncherStore
	mu     sync.Mutex
	server []store.StoredReference
	repo   []store.StoredReference
	at     map[string][]store.StoredReference
	saved  []refsSaved
	// accept makes AcceptReference move the pin; accepted are the levels
	// it moved one for.
	accept   bool
	accepted []levels.Ref
	// receipts are the SaveReferenceReceipt calls.
	receipts []store.ReferenceReceipt
}

func (f *refsDB) SaveReferenceReceipt(_ context.Context, r store.ReferenceReceipt) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.receipts = append(f.receipts, r)
	return nil
}

// receiptsOf are the receipts saved for reference id, as "run@version".
func (f *refsDB) receiptsOf(id int64) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.receipts {
		if r.ReferenceID == id {
			out = append(out, r.Run+"@"+r.Version)
		}
	}
	return out
}

// refsSaved is one SaveReferences call.
type refsSaved struct {
	level, at string
	refs      []agentrules.Reference
}

func (f *refsDB) References(_ context.Context, level, at string) ([]store.StoredReference, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch level {
	case store.RefLevelServer:
		return append([]store.StoredReference(nil), f.server...), nil
	case store.RefLevelOrganization, store.RefLevelProject:
		return append([]store.StoredReference(nil), f.at[level+" "+at]...), nil
	}
	return append([]store.StoredReference(nil), f.repo...), nil
}

func (f *refsDB) SaveReferences(_ context.Context, level, at string, refs []agentrules.Reference, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saved = append(f.saved, refsSaved{level, at, refs})
	return true, nil
}

func (f *refsDB) savedRefs() []refsSaved {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]refsSaved(nil), f.saved...)
}

func (f *refsDB) ReferencesHeld(context.Context, string, string) (int64, string, error) {
	return 0, "acme", nil
}

// AcceptReference moves nothing unless accept is set; it records the level
// each move's audit would go in.
func (f *refsDB) AcceptReference(_ context.Context, id int64, pin string, _ store.Who, level levels.Ref) (store.StoredReference, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.accept {
		return store.StoredReference{}, false, nil
	}
	f.accepted = append(f.accepted, level)
	return store.StoredReference{ID: id, Pinned: agentrules.Pinned{Pin: pin}}, true, nil
}

var (
	refHandbook = agentrules.Reference{Source: "web", Address: "https://docs.example.com/handbook", Title: "Handbook"}
	refGuide    = agentrules.Reference{Source: "git", Address: "acme/handbook:docs", Title: "Guides"}
)

// refsApp is a connector app (octo with perm on acme/app) whose
// repository lists the handbook (a public page) and the guides (a private
// repository folder), both pinned.
func refsApp(t *testing.T, perm string) (*Server, *refsDB) {
	t.Helper()
	_, app := connectorApp(t, perm)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentReferences = []agentrules.Reference{refHandbook, refGuide}
	}); err != nil {
		t.Fatal(err)
	}
	db := &refsDB{repo: []store.StoredReference{
		{ID: 7, Level: store.RefLevelRepository, Repo: "acme/app", Org: "acme", Reference: refHandbook,
			Pinned: agentrules.Pinned{Pin: "aaa111", PinnedText: "# Handbook\n\nShip small.", State: agentrules.StatePinned}},
		{ID: 8, Level: store.RefLevelRepository, Repo: "acme/app", Org: "acme", Reference: refGuide,
			Pinned: agentrules.Pinned{Pin: "bbb222", PinnedText: "## docs/a.md\n\nFirst guide.\n\n## docs/b.md\n\nSecond guide.", State: agentrules.StatePinned}},
	}}
	app.Launch.Store = db
	return app, db
}

func refIDs(refs []referenceOut) []int64 {
	var out []int64
	for _, r := range refs {
		out = append(out, r.ID)
	}
	return out
}

func sameIDs(a []int64, b ...int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

var (
	refOrgPage   = agentrules.Reference{Source: "web", Address: "https://docs.example.com/org", Title: "Org handbook"}
	refOrgGuides = agentrules.Reference{Source: "git", Address: "acme/handbook:design", Title: "Design notes"}
	refProject   = agentrules.Reference{Source: "git", Address: "acme/mobile:docs/arch.md", Title: "Mobile architecture"}
)

// orgRefsApp is rulesLevelsApp (acme/app in project Mobile app of acme,
// owner ID 5) with perm for octo, whose organization lists a public page
// and a private repository folder and whose project lists a repository
// file, all three pinned; acme/app is private, owned by acme (5), unless a
// test says otherwise.
func orgRefsApp(t *testing.T, perm string) (*Server, *fakeLevels, *refsDB) {
	t.Helper()
	app, fl, _ := rulesLevelsApp(t, perm)
	fl.set(&fl.org, levelsOrg, levels.References, levels.Entry{Value: []agentrules.Reference{refOrgPage, refOrgGuides}})
	fl.setWorkspace(levels.References, levels.Entry{Value: []agentrules.Reference{refProject}})
	app.LevelsChanged()
	orgAt, projectAt := store.RefAt("acme", levelsOrg.ID), store.RefAt("acme", levelsProject.ID)
	pinned := func(id int64, level, at string, r agentrules.Reference, pin string) store.StoredReference {
		return store.StoredReference{ID: id, Level: level, Repo: at, Org: "acme", Reference: r,
			Pinned: agentrules.Pinned{Pin: pin, PinnedText: r.Title + " text.", State: agentrules.StatePinned}}
	}
	db := &refsDB{at: map[string][]store.StoredReference{
		store.RefLevelOrganization + " " + orgAt: {pinned(20, store.RefLevelOrganization, orgAt, refOrgPage, "o1"), pinned(21, store.RefLevelOrganization, orgAt, refOrgGuides, "o2")},
		store.RefLevelProject + " " + projectAt:  {pinned(30, store.RefLevelProject, projectAt, refProject, "p1")},
	}}
	app.Launch.Store = db
	app.keepRepoFacts("acme/app", true, 5)
	return app, fl, db
}

// An organization's and a project's references are in force for their
// repositories, after the server's and before the repository's own, each
// with where it comes from, and served to agents with write there; their
// pins join rules_version. On a public repository only the public page is
// listed; once the repository belongs to another organization, even with
// no transfer event, nothing of acme's is listed or served.
func TestOrgAndProjectReferencesServed(t *testing.T) {
	t.Parallel()
	app, _, _ := orgRefsApp(t, "write")
	ctx := connectorCtx("octo", 1)

	rp := app.rulesFor(ctx, "acme/app")
	if !sameIDs(refIDs(rp.References), 20, 21, 30) {
		t.Fatalf("references %v, want the organization's then the project's", refIDs(rp.References))
	}
	if f := rp.References[0].From; f.Level != agentrules.LevelOrganization || f.Name != "acme" || f.ID != levelsOrg.ID {
		t.Errorf("organization's from %+v", f)
	}
	if f := rp.References[2].From; f.Level != agentrules.LevelProject || f.Name != "Mobile app" {
		t.Errorf("project's from %+v", f)
	}
	if rp.RulesVersion == agentrules.Version(rp.Rules, nil) {
		t.Error("rules_version doesn't cover the organization's and project's pins")
	}
	got, err := app.serveReference(ctx, "acme/app", 30, "", "builder-1", true)
	if err != nil || got.Text != "Mobile architecture text." || got.Note != referenceNote || got.From.Level != agentrules.LevelProject {
		t.Fatalf("get_reference of the project's: %+v, %v", got, err)
	}

	app.keepRepoFacts("acme/app", false, 5)
	if refs := app.rulesFor(ctx, "acme/app").References; !sameIDs(refIDs(refs), 20) {
		t.Errorf("public repository: %v, want only the organization's public page", refIDs(refs))
	}
	if _, err := app.serveReference(ctx, "acme/app", 21, "", "", true); err == nil {
		t.Error("a private reference was served for a public repository")
	}

	app.keepRepoFacts("acme/app", true, 6)
	if refs := app.rulesFor(ctx, "acme/app").References; len(refs) != 0 {
		t.Errorf("moved to another organization: %v listed, want none of acme's", refIDs(refs))
	}
	if _, err := app.serveReference(ctx, "acme/app", 20, "", "", true); err == nil {
		t.Error("served after the repository moved to another organization")
	}
}

// A caller without write gets none of the organization's or project's
// references, in answers or from get_reference; a read-level answer on a
// public repository carries none and its rules_version hashes only what
// it got.
func TestOrgReferencesNotForReaders(t *testing.T) {
	t.Parallel()
	app, _, _ := orgRefsApp(t, "read")
	ctx := connectorCtx("octo", 1)
	if rp := app.rulesFor(ctx, "acme/app"); len(rp.References) != 0 {
		t.Fatalf("a reader got %v", refIDs(rp.References))
	}
	var re *refError
	if _, err := app.serveReference(ctx, "acme/app", 20, "", "", true); !errors.As(err, &re) || re.code != http.StatusForbidden {
		t.Fatalf("a reader's get_reference: %v", err)
	}
	app.keepRepoFacts("acme/app", false, 5)
	rp := app.rulesFor(ctx, "acme/app")
	if len(rp.References) != 0 || rp.RulesVersion != agentrules.Version(rp.Rules, nil) {
		t.Fatalf("public repository's read-level answer: %v, version %s", refIDs(rp.References), rp.RulesVersion)
	}
}

// Answers that carry rules list the references a writer may read, with
// no text, and their pins join rules_version. A private one is listed only
// while the repository is private.
func TestRulesListReferencesForWriters(t *testing.T) {
	t.Parallel()
	app, db := refsApp(t, "write")
	ctx := connectorCtx("octo", 1)

	rp := app.rulesFor(ctx, "acme/app")
	if !sameIDs(refIDs(rp.References), 7) {
		t.Fatalf("public repository: references %v, want only the public page", refIDs(rp.References))
	}
	got := rp.References[0]
	if got.Title != "Handbook" || got.Ref != "web:https://docs.example.com/handbook" || got.Pin != "aaa111" ||
		got.From.Level != agentrules.LevelRepository || got.From.Label == "" {
		t.Fatalf("listed as %+v", got)
	}
	if b, _ := json.Marshal(rp); strings.Contains(string(b), "Ship small") {
		t.Fatalf("an answer carries a reference's text: %s", b)
	}
	if rp.RulesVersion == agentrules.Version(rp.Rules, nil) {
		t.Fatal("rules_version doesn't cover the pins")
	}

	app.keepVisibility("acme/app", true)
	private := app.rulesFor(ctx, "acme/app")
	if !sameIDs(refIDs(private.References), 7, 8) {
		t.Fatalf("private repository: references %v, want both", refIDs(private.References))
	}
	if private.RulesVersion == rp.RulesVersion {
		t.Fatal("rules_version didn't change with the references listed")
	}

	// Not read yet: nothing to serve, so not listed.
	db.mu.Lock()
	db.repo[0].Pin, db.repo[0].PinnedText = "", ""
	db.mu.Unlock()
	if refs := app.rulesFor(ctx, "acme/app").References; !sameIDs(refIDs(refs), 8) {
		t.Fatalf("unread reference listed: %v", refIDs(refs))
	}
}

// A reference its last read stopped (its repository moved to another
// organization, or its owner couldn't be told) isn't listed, served or
// counted in rules_version, even on a private repository of its own
// organization; the Rules screen shows why, with nothing under Show
// changes. A repository file public at its read still isn't sent to a
// public repository: only its owner is checked on every read.
func TestStoppedReferenceNotServed(t *testing.T) {
	t.Parallel()
	app, db := refsApp(t, "write")
	ctx := connectorCtx("octo", 1)
	app.keepVisibility("acme/app", true)
	before := app.rulesFor(ctx, "acme/app")
	if !sameIDs(refIDs(before.References), 7, 8) {
		t.Fatalf("before: references %v, want both", refIDs(before.References))
	}
	why := "Can't send git:acme/handbook:docs: it moved to another organization. Copy the document into a repository of acme, then point this reference there."
	db.mu.Lock()
	db.repo[1].State, db.repo[1].Problem = agentrules.StateStopped, why
	stopped := db.repo[1]
	db.mu.Unlock()
	after := app.rulesFor(ctx, "acme/app")
	if !sameIDs(refIDs(after.References), 7) {
		t.Fatalf("stopped: references %v, want only the page", refIDs(after.References))
	}
	if after.RulesVersion == before.RulesVersion {
		t.Error("rules_version didn't change when a reference stopped")
	}
	var re *refError
	if _, err := app.serveReference(ctx, "acme/app", 8, "", "", true); !errors.As(err, &re) || re.code != http.StatusNotFound {
		t.Fatalf("stopped reference served: %v", err)
	}
	rows := refRows([]agentrules.Reference{refGuide}, []store.StoredReference{stopped}, stopped.ID)
	if len(rows) != 1 || rows[0].Problem != why || rows[0].Held || rows[0].ShowChanges {
		t.Fatalf("Rules screen row: %+v; want why, and nothing to show changes of", rows)
	}

	// Read again and public at that read: still never sent to a public
	// repository.
	db.mu.Lock()
	db.repo[1].State, db.repo[1].Problem = agentrules.StatePinned, ""
	db.repo[1].Target = store.ReferenceTarget{Host: app.GitHub.Host(), RepoID: "42", OwnerID: "7", Public: true}
	db.mu.Unlock()
	app.keepVisibility("acme/app", false)
	if refs := app.rulesFor(ctx, "acme/app").References; !sameIDs(refIDs(refs), 7) {
		t.Fatalf("public repository: references %v, want only the page", refIDs(refs))
	}
}

// A reader (no write) gets no references in answers and can't read one; a
// key for one repository can't read another's.
func TestReferencesRefusedWithoutWrite(t *testing.T) {
	t.Parallel()
	app, _ := refsApp(t, "read")
	ctx := connectorCtx("octo", 1)
	if refs := app.rulesFor(ctx, "acme/app").References; refs != nil {
		t.Fatalf("a reader's answer lists references: %v", refs)
	}
	_, err := app.serveReference(ctx, "acme/app", 7, "", "", true)
	var re *refError
	if !errors.As(err, &re) || re.code != http.StatusForbidden || !strings.Contains(err.Error(), "write access") {
		t.Fatalf("a reader read a reference: %v", err)
	}
	if _, err := app.mcpGetReference(ctx, json.RawMessage(`{"repo":"acme/app","id":7}`)); err == nil {
		t.Fatal("get_reference served a reader")
	}

	// A key for other/x: refused for acme/app, as its maker's write there
	// doesn't count.
	key := context.WithValue(context.WithValue(context.Background(), scopeKey{}, "other/x"),
		keyClaimsKey{}, agenttoken.Claims{Repo: "other/x", By: "octo", ID: 1})
	if _, err := app.serveReference(key, "acme/app", 7, "", "", true); !errors.As(err, &re) || re.code != http.StatusForbidden {
		t.Fatalf("another repository's key read a reference: %v", err)
	}
	if refs := app.rulesFor(key, "acme/app").References; refs != nil {
		t.Fatalf("another repository's key got references listed: %v", refs)
	}
}

// The server-wide access key (MERGEPACE_API_TOKEN) is refused, over the API
// too, and gets none listed; an access key for the repository reads it, and
// one for another repository is refused before anything is read.
func TestReferencesThroughTheAPI(t *testing.T) {
	t.Parallel()
	app, _ := refsApp(t, "write")
	app.APIToken = "shared-secret"
	srv := serveApp(t, app)

	code, body := call(t, "GET", srv.URL+"/api/v1/references/7?repo=acme/app", "shared-secret", "")
	if code != http.StatusForbidden || !strings.Contains(body, "MERGEPACE_API_TOKEN") {
		t.Fatalf("server-wide key: %d %s", code, body)
	}
	if refs := app.rulesFor(context.Background(), "acme/app").References; refs != nil {
		t.Fatalf("no caller: references listed %v", refs)
	}

	tok, _, _ := listed(t, app)(app.Tokens.MakeBy("acme/app", "octo", 1, time.Now()))
	code, body = call(t, "GET", srv.URL+"/api/v1/references/7?repo=acme/app&agent=b1", tok, "")
	if code != http.StatusOK {
		t.Fatalf("own key: %d %s", code, body)
	}
	var out referenceAnswer
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	if out.Text != "# Handbook\n\nShip small." || out.Note != referenceNote || out.Pin != "aaa111" {
		t.Fatalf("answer %+v", out)
	}
	if code, body := call(t, "GET", srv.URL+"/api/v1/references/7?repo=other/x", tok, ""); code != http.StatusForbidden || !strings.Contains(body, "works only on") {
		t.Fatalf("another repository: %d %s", code, body)
	}
	if code, _ := call(t, "GET", srv.URL+"/api/v1/references/7?repo=acme/app", "", ""); code != http.StatusUnauthorized {
		t.Fatalf("no key: %d, want 401", code)
	}
}

// A private reference isn't served for a public repository, nor for one
// whose visibility can't be read (it counts as public); a kept answer
// older than 5 minutes is read again.
func TestPrivateReferenceNotServedForPublicRepo(t *testing.T) {
	t.Parallel()
	app, _ := refsApp(t, "write")
	ctx := connectorCtx("octo", 1)
	var re *refError
	if _, err := app.serveReference(ctx, "acme/app", 8, "", "", true); !errors.As(err, &re) || re.code != http.StatusNotFound {
		t.Fatalf("private reference for a public repository: %v", err)
	}

	// A kept "private" from 6 minutes ago isn't used: the code host says
	// public now.
	q := app.queue()
	q.mu.Lock()
	if q.visible == nil {
		q.visible = map[string]repoVisibility{}
	}
	q.visible["acme/app"] = repoVisibility{private: true, at: time.Now().Add(-6 * time.Minute)}
	q.mu.Unlock()
	if refs := app.rulesFor(ctx, "acme/app").References; !sameIDs(refIDs(refs), 7) {
		t.Fatalf("a stale answer was used: %v", refIDs(refs))
	}

	// The code host can't answer: public (fail closed).
	down := &Server{GitHub: &github.Client{BaseURL: "http://127.0.0.1:1", HTTP: &http.Client{Timeout: time.Minute}}, Now: time.Now}
	if private, known := down.repoPrivate(context.Background(), "acme/app"); private || known {
		t.Fatalf("unreadable visibility: private %v, known %v", private, known)
	}
}

// One answer carries one document, always with the note: a folder lists
// its documents and doc picks one; a long document is cut at 200 KB. A
// whole text read is saved as received.
func TestServeReferenceOneDocument(t *testing.T) {
	t.Parallel()
	app, db := refsApp(t, "write")
	app.keepVisibility("acme/app", true)
	ctx := connectorCtx("octo", 1)

	out, err := app.serveReference(ctx, "acme/app", 8, "", "b1", true)
	if err != nil {
		t.Fatal(err)
	}
	if out.Note != referenceNote || out.Text != "" || strings.Join(out.Docs, ",") != "docs/a.md,docs/b.md" {
		t.Fatalf("folder: %+v", out)
	}
	out, err = app.serveReference(ctx, "acme/app", 8, "docs/b.md", "b1", true)
	if err != nil || out.Note != referenceNote || out.Doc != "docs/b.md" || out.Text != "Second guide." || out.Docs != nil {
		t.Fatalf("doc=docs/b.md: %+v %v", out, err)
	}
	var re *refError
	if _, err := app.serveReference(ctx, "acme/app", 8, "docs/c.md", "", true); !errors.As(err, &re) || re.code != http.StatusNotFound {
		t.Fatalf("missing document: %v", err)
	}
	if _, err := app.serveReference(ctx, "acme/app", 7, "x.md", "", true); !errors.As(err, &re) || re.code != http.StatusUnprocessableEntity {
		t.Fatalf("doc for one document: %v", err)
	}
	if _, err := app.serveReference(ctx, "acme/app", 99, "", "", true); !errors.As(err, &re) || re.code != http.StatusNotFound {
		t.Fatalf("unknown id: %v", err)
	}

	db.mu.Lock()
	db.repo[0].PinnedText = strings.Repeat("x", sources.MaxDocBytes+500)
	db.mu.Unlock()
	out, err = app.serveReference(ctx, "acme/app", 7, "", "", true)
	if err != nil || len(out.Text) > sources.MaxDocBytes+100 || !strings.Contains(out.Text, sources.CutNote) || out.Note != referenceNote {
		t.Fatalf("long document: %d bytes, %v", len(out.Text), err)
	}

	// Only whole texts count as received: the folder's list and its second
	// document don't; the document read (cut at 200 KB, all Mergepace
	// serves of it) does, under the run it came through.
	if got := db.receiptsOf(8); len(got) != 0 {
		t.Fatalf("receipts for the folder before its first document was read: %v", got)
	}
	if got := db.receiptsOf(7); len(got) != 1 || got[0] != "agent:account:1|@aaa111" {
		t.Fatalf("receipts for the document: %v", got)
	}
	if _, err := app.serveReference(ctx, "acme/app", 8, "docs/a.md", "b1", true); err != nil {
		t.Fatal(err)
	}
	if got := db.receiptsOf(8); len(got) != 1 || got[0] != "agent:account:1|octo/b1@bbb222" {
		t.Fatalf("receipts for the folder's first document: %v", got)
	}
}

// get_reference through the connector answers as serveReference does.
func TestGetReferenceTool(t *testing.T) {
	t.Parallel()
	app, _ := refsApp(t, "write")
	ctx := connectorCtx("octo", 1)
	res, err := app.mcpGetReference(ctx, json.RawMessage(`{"repo":"acme/app","id":7}`))
	if err != nil {
		t.Fatal(err)
	}
	out, _ := res.(referenceAnswer)
	if out.ID != 7 || out.Text == "" || out.Note != referenceNote {
		t.Fatalf("get_reference: %+v", res)
	}
	if _, err := app.mcpGetReference(ctx, json.RawMessage(`{"repo":"acme/app"}`)); err == nil {
		t.Fatal("no id: answered")
	}
}

// A server-level reference that isn't public (a git one, by the
// organization its first read saved by ID) reaches only the private
// repositories of that organization: not another organization's, not a
// public one of its own. The name in its address never counts: one whose
// organization was renamed is still sent, and one naming an organization
// whose old name another took (saved owner ID not acme/app's) isn't. One
// never read (no saved repository) or read through a connection isn't
// sent at all, nor is one saved for another code host.
func TestServerPrivateReferenceOnlyWithinItsOrganization(t *testing.T) {
	t.Parallel()
	app, db := refsApp(t, "write")
	host := app.GitHub.Host()
	refOther := agentrules.Reference{Source: "git", Address: "other/handbook:rules.md", Title: "Other rules"}
	refNotion := agentrules.Reference{Source: "notion", Address: "https://www.notion.so/acme/Handbook-0123456789abcdef0123456789abcdef", Title: "Notion"}
	refRenamed := agentrules.Reference{Source: "git", Address: "acmecorp/rules:x.md", Title: "Rules"}
	refTaken := agentrules.Reference{Source: "git", Address: "acme/old:x.md", Title: "Old acme"}
	refUnread := agentrules.Reference{Source: "git", Address: "acme/new:x.md", Title: "New"}
	refElsewhere := agentrules.Reference{Source: "git", Address: "acme/ghe:x.md", Title: "Elsewhere"}
	app.Settings.Base.AgentReferences = []agentrules.Reference{refGuide, refOther, refNotion, refRenamed, refTaken, refUnread, refElsewhere}
	acme := func(owner string) store.ReferenceTarget {
		return store.ReferenceTarget{Host: host, RepoID: "4" + owner, OwnerID: owner}
	}
	pinned := agentrules.Pinned{Pin: "ccc", PinnedText: "text"}
	db.mu.Lock()
	db.server = []store.StoredReference{
		{ID: 3, Level: store.RefLevelServer, Reference: refGuide, Pinned: pinned, Target: acme("7")},
		{ID: 4, Level: store.RefLevelServer, Reference: refOther, Pinned: pinned, Target: acme("8")},
		{ID: 5, Level: store.RefLevelServer, Reference: refNotion, Pinned: pinned},
		{ID: 6, Level: store.RefLevelServer, Reference: refRenamed, Pinned: pinned, Target: acme("7")},
		{ID: 9, Level: store.RefLevelServer, Reference: refTaken, Pinned: pinned, Target: acme("9")},
		{ID: 10, Level: store.RefLevelServer, Reference: refUnread, Pinned: pinned},
		{ID: 11, Level: store.RefLevelServer, Reference: refElsewhere, Pinned: pinned,
			Target: store.ReferenceTarget{Host: "ghe.example.com", RepoID: "47", OwnerID: "7"}},
	}
	db.mu.Unlock()
	ctx := connectorCtx("octo", 1)

	app.keepRepoFacts("acme/app", true, 7)
	if refs := app.rulesFor(ctx, "acme/app").References; !sameIDs(refIDs(refs), 3, 6, 7, 8) {
		t.Fatalf("private acme repository: references %v, want acme's server references (by owner ID) and the repository's", refIDs(refs))
	}
	if _, err := app.serveReference(ctx, "acme/app", 3, "", "", true); err != nil {
		t.Fatalf("acme's server reference not served to acme/app: %v", err)
	}
	var re *refError
	for _, id := range []int64{4, 5, 9, 10, 11} {
		if _, err := app.serveReference(ctx, "acme/app", id, "", "", true); !errors.As(err, &re) || re.code != http.StatusNotFound {
			t.Fatalf("server reference %d served to acme/app: %v", id, err)
		}
	}

	// The organization now named acme isn't the one (ID 7) the references
	// were read from: none of them is sent.
	app.keepRepoFacts("acme/app", true, 9)
	if refs := app.rulesFor(ctx, "acme/app").References; !sameIDs(refIDs(refs), 9, 7, 8) {
		t.Fatalf("acme now owner 9: references %v, want only owner 9's and the repository's", refIDs(refs))
	}

	// A kept answer with no owner, and no way to read one: none is sent.
	app.keepVisibility("acme/app", true)
	if refs := app.rulesFor(ctx, "acme/app").References; !sameIDs(refIDs(refs), 7, 8) {
		t.Fatalf("owner unknown: references %v, want only the repository's", refIDs(refs))
	}

	// A public repository of acme gets none of them.
	app.keepRepoFacts("acme/app", false, 7)
	if refs := app.rulesFor(ctx, "acme/app").References; !sameIDs(refIDs(refs), 7) {
		t.Fatalf("public acme repository: references %v, want only the public page", refIDs(refs))
	}
}

// The served repository's visibility is read by its ID: a repository
// renamed away, or replaced under the same name, isn't served (it counts
// as public), nor is one whose ID or visibility can't be read.
func TestReferenceVisibilityReadByID(t *testing.T) {
	t.Parallel()
	var byName atomic.Int64
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer acme/") { // as GitHub hides a private repository without its token
			http.NotFound(w, r)
			return
		}
		switch r.URL.Path {
		case "/repositories/42":
			io.WriteString(w, `{"id": 42, "full_name": "Acme/App", "private": true}`)
		case "/repositories/43":
			io.WriteString(w, `{"id": 43, "full_name": "acme/renamed", "private": true}`)
		case "/repositories/45":
			http.Error(w, "boom", http.StatusBadGateway)
		case "/repositories/44":
			http.NotFound(w, r)
		default:
			byName.Add(1)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gh.Close)
	ids := map[string]string{"acme/app": "42", "acme/old": "43", "acme/gone": "44", "acme/down": "45"}
	var mu sync.Mutex
	fetched := map[string]int{}
	token := func(_ context.Context, owner, name string) (string, error) { return owner + "/" + name, nil }
	s := &Server{GitHub: &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh), RepoToken: token}, Now: time.Now,
		RepoIDs: &github.RepoIDs{Fetch: func(_ context.Context, owner, name string) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			fetched[owner+"/"+name]++
			if id, ok := ids[owner+"/"+name]; ok {
				return id, nil
			}
			return "", github.ErrNoRepo
		}}}
	ctx := context.Background()
	if private, known := s.repoPrivate(ctx, "acme/app"); !private || !known {
		t.Fatalf("acme/app: private %v, known %v; want private", private, known)
	}
	for _, repo := range []string{"acme/old", "acme/gone", "acme/down", "acme/none"} {
		if private, known := s.repoPrivate(ctx, repo); private || known {
			t.Fatalf("%s: private %v, known %v; want unknown (public)", repo, private, known)
		}
	}
	// The ID kept for a name that's another repository's now is read again.
	s.repoPrivate(ctx, "acme/old")
	mu.Lock()
	again := fetched["acme/old"]
	mu.Unlock()
	if again != 2 {
		t.Fatalf("acme/old's ID read %d times, want 2 (forgotten after the rename)", again)
	}
	if byName.Load() != 0 {
		t.Fatalf("visibility read by name %d times", byName.Load())
	}

	// No way to read IDs: unknown, so private references aren't served.
	noIDs := &Server{GitHub: s.GitHub, Now: time.Now}
	if private, known := noIDs.repoPrivate(ctx, "acme/app"); private || known {
		t.Fatalf("without IDs: private %v, known %v", private, known)
	}
}

// One document that starts with a heading, and has headings of the same
// name, reaches the agent whole; so does a file with headings in a folder.
// An empty document says so.
func TestReferenceServedWhole(t *testing.T) {
	t.Parallel()
	app, db := refsApp(t, "write")
	app.keepRepoFacts("acme/app", true, 5)
	plan := "## Plan\n\nShip it.\n\n## Steps\n\n1. One\n\n## Steps\n\n2. Two"
	db.repo[0].Pinned.PinnedText = plan
	db.repo[1].Pinned.PinnedText = "## docs/a.md\n\n## Setup\n\nFirst guide.\n\n## docs/b.md\n\nSecond guide."
	ctx := connectorCtx("octo", 1)
	one, err := app.serveReference(ctx, "acme/app", 7, "", "b1", true)
	if err != nil || one.Text != plan || len(one.Docs) != 0 {
		t.Errorf("one document: %+v, err %v", one, err)
	}
	folder, err := app.serveReference(ctx, "acme/app", 8, "", "b1", true)
	if err != nil || strings.Join(folder.Docs, ",") != "docs/a.md,docs/b.md" || strings.Contains(folder.Note, referenceEmpty) {
		t.Errorf("a folder: %+v, err %v", folder, err)
	}
	if file, err := app.serveReference(ctx, "acme/app", 8, "docs/a.md", "b1", true); err != nil || file.Text != "## Setup\n\nFirst guide." {
		t.Errorf("a file in it: %+v, err %v", file, err)
	}
	db.repo[0].Pinned.PinnedText = ""
	if empty, err := app.serveReference(ctx, "acme/app", 7, "", "b1", true); err != nil || !strings.Contains(empty.Note, referenceEmpty) {
		t.Errorf("an empty one: %+v, err %v", empty, err)
	}
}

// A skill's files that aren't its text are named to the admin who reads it.
func TestSkillScriptsAreNamed(t *testing.T) {
	t.Parallel()
	text := sources.EncodeSkill([]sources.SkillFile{{Path: "SKILL.md", Text: "Check."}, {Path: "scripts/check.sh", Text: "echo ok"}})
	if got := skillScripts(text); strings.Join(got, ",") != "scripts/check.sh" {
		t.Errorf("scripts %q", got)
	}
}

// A skill added for the whole server from another organization's public
// repository reaches agents (docs/design/projects, "Where skills may come
// from": any public repository at any level), on a private repository and
// on a public one. A document from that organization, and a skill with no
// saved repository or one that isn't marked as another organization's
// public one, still isn't sent (fail closed).
func TestServerPublicSkillOfAnotherOrganizationIsSent(t *testing.T) {
	t.Parallel()
	app, db := refsApp(t, "write")
	host := app.GitHub.Host()
	mk := func(name string) agentrules.Reference {
		return agentrules.Reference{Source: "git", Address: "other/skills:" + name, Kind: agentrules.KindSkill, Name: name, When: "Always."}
	}
	skill, unread, own := mk("debugging"), mk("testing"), mk("review")
	doc := agentrules.Reference{Source: "git", Address: "other/handbook:rules.md", Title: "Other rules"}
	app.Settings.Base.AgentReferences = []agentrules.Reference{skill, doc, unread, own}
	pinned := func(text string) agentrules.Pinned {
		return agentrules.Pinned{Pin: "ccc", PinnedText: text, State: agentrules.StatePinned}
	}
	foreign := store.ReferenceTarget{Host: host, RepoID: "51", OwnerID: "8", Public: true, Foreign: true}
	db.mu.Lock()
	db.server = []store.StoredReference{
		{ID: 3, Level: store.RefLevelServer, Reference: skill, Pinned: pinned(skillText("debugging")), Target: foreign},
		{ID: 4, Level: store.RefLevelServer, Reference: doc, Pinned: pinned("text"), Target: foreign},
		{ID: 5, Level: store.RefLevelServer, Reference: unread, Pinned: pinned(skillText("testing"))},
		{ID: 6, Level: store.RefLevelServer, Reference: own, Pinned: pinned(skillText("review")),
			Target: store.ReferenceTarget{Host: host, RepoID: "52", OwnerID: "8", Public: true}},
	}
	db.mu.Unlock()
	ctx := connectorCtx("octo", 1)
	for _, private := range []bool{true, false} {
		app.keepRepoFacts("acme/app", private, 7)
		if got := skillNames(app.rulesFor(ctx, "acme/app").Skills); !skillsInOrder(got, "debugging") {
			t.Errorf("private=%v: skills %v, want only the public one", private, got)
		}
		if _, err := app.serveReference(ctx, "acme/app", 3, "", "", true); err != nil {
			t.Errorf("private=%v: public skill not served: %v", private, err)
		}
		var re *refError
		for _, id := range []int64{4, 5, 6} {
			if _, err := app.serveReference(ctx, "acme/app", id, "", "", true); !errors.As(err, &re) || re.code != http.StatusNotFound {
				t.Errorf("private=%v: reference %d served: %v", private, id, err)
			}
		}
	}
}

// A Confluence page on the workspace's Rules, or on a repository's, is
// served only while the workspace's connection, as saved now, serves the
// repository with its secret and still holds the page's space: removing
// the repository, the space or the connection stops it at once, never
// falling back to the text read before, and a public repository never
// gets it.
func TestConnectedPageServedOnlyWhileItsConnectionServes(t *testing.T) {
	t.Parallel()
	app, fl, db := orgRefsApp(t, "write")
	page := agentrules.Reference{Source: "confluence", Address: "ENG:7", Title: "Team rules"}
	own := agentrules.Reference{Source: "confluence", Address: "ENG:8", Title: "App rules"}
	onProject := agentrules.Reference{Source: "confluence", Address: "ENG:9", Title: "Project rules"}
	fl.set(&fl.org, levelsOrg, levels.References, levels.Entry{Value: []agentrules.Reference{refOrgPage, page}})
	fl.setWorkspace(levels.References, levels.Entry{Value: []agentrules.Reference{refProject, onProject}})
	app.LevelsChanged()
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentReferences = []agentrules.Reference{own} }); err != nil {
		t.Fatal(err)
	}
	orgAt := store.RefAt("acme", levelsOrg.ID)
	db.mu.Lock()
	db.at[store.RefLevelOrganization+" "+orgAt] = []store.StoredReference{
		{ID: 20, Level: store.RefLevelOrganization, Repo: orgAt, Org: "acme", Reference: refOrgPage, Pinned: agentrules.Pinned{Pin: "o1", PinnedText: "Org.", State: agentrules.StatePinned}},
		{ID: 22, Level: store.RefLevelOrganization, Repo: orgAt, Org: "acme", Reference: page, Pinned: agentrules.Pinned{Pin: "3", PinnedText: "Be kind.", State: agentrules.StatePinned}},
	}
	projectAt := store.RefAt("acme", levelsProject.ID)
	db.at[store.RefLevelProject+" "+projectAt] = append(db.at[store.RefLevelProject+" "+projectAt], store.StoredReference{ID: 31, Level: store.RefLevelProject,
		Repo: projectAt, Org: "acme", Reference: onProject, Pinned: agentrules.Pinned{Pin: "5", PinnedText: "Project text.", State: agentrules.StatePinned}})
	db.repo = []store.StoredReference{{ID: 23, Level: store.RefLevelRepository, Repo: "acme/app", Org: "acme", Reference: own,
		Pinned: agentrules.Pinned{Pin: "4", PinnedText: "Ship small.", State: agentrules.StatePinned}}}
	db.mu.Unlock()
	conns := &fakeConnections{}
	conn := store.Connection{ID: "c-1", Level: string(levels.Org), LevelID: levelsOrg.ID, Integration: "confluence",
		Options: map[string]string{"url": "https://acme.atlassian.net/wiki"}, Scope: map[string]string{"spaces": "ENG"},
		Audience: store.ConnectionAudienceAdmins, MayServe: []string{"acme/app"}, SealedSecret: []byte("sealed")}
	conns.rows = map[string]store.Connection{conn.ID: conn}
	app.Connections = conns
	ctx := connectorCtx("octo", 1)
	listed := func() []int64 { return refIDs(app.rulesFor(ctx, "acme/app").References) }
	if got := listed(); !sameIDs(got, 20, 22, 30, 23) {
		t.Fatalf("listed %v, want the pages on the workspace's Rules and the repository's, not the project's", got)
	}
	if got, err := app.serveReference(ctx, "acme/app", 22, "", "", true); err != nil || got.Text != "Be kind." {
		t.Fatalf("served: %+v %v", got, err)
	}
	change := func(f func(*store.Connection)) {
		conns.mu.Lock()
		c := conn
		c.Scope = map[string]string{"spaces": "ENG"}
		f(&c)
		conns.rows = map[string]store.Connection{c.ID: c}
		conns.mu.Unlock()
	}
	for name, f := range map[string]func(*store.Connection){
		"its repository removed": func(c *store.Connection) { c.MayServe = []string{"acme/api"} },
		"its space removed":      func(c *store.Connection) { c.Scope["spaces"] = "OPS" },
		"its secret revoked":     func(c *store.Connection) { c.SealedSecret = nil },
		"removed":                func(c *store.Connection) { c.Level = "repo" },
	} {
		change(f)
		if got := listed(); !sameIDs(got, 20, 30) {
			t.Errorf("%s: listed %v, want none of the pages read through it", name, got)
		}
		if _, err := app.serveReference(ctx, "acme/app", 22, "", "", true); err == nil {
			t.Errorf("%s: still served", name)
		}
	}
	change(func(*store.Connection) {})
	app.keepRepoFacts("acme/app", false, 5)
	if got := listed(); !sameIDs(got, 20) {
		t.Errorf("public repository: listed %v, want only the public page", got)
	}
}

// A skill or must-read document naming builder/<kind> is offered only on a
// task given that kind: a task of no kind or of another, and a reviewer, get
// neither; builder still means every task (#1249).
func TestBuilderKindSkillsAndMustRead(t *testing.T) {
	t.Parallel()
	app, db, kept := mustReadApp(t, true)
	kindSkill := agentrules.Reference{Source: "git", Address: "acme/skills:migrations", Kind: agentrules.KindSkill, Name: "migrations", When: "Before a migration.", Roles: []string{"builder/database"}}
	kindDoc := agentrules.Reference{Source: "web", Address: "https://docs.example.com/db", Title: "Database guide", MustRead: true, Roles: []string{"builder/database"}}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentReferences = append(st.AgentReferences, kindSkill, kindDoc)
	}); err != nil {
		t.Fatal(err)
	}
	db.mu.Lock()
	db.repo = append(db.repo, pinnedRepoRef(20, kindSkill, "sss", "---\nname: migrations\n---\n"), pinnedRepoRef(21, kindDoc, "ddd", "Add first."))
	db.mu.Unlock()
	ctx := connectorCtx("octo", 1)

	for name, c := range map[string]struct {
		kinds []string
		want  bool
	}{"no kind": {nil, false}, "another kind": {[]string{"Design"}, false}, "its kind": {[]string{"Design", "Database"}, true}} {
		skills := skillNames(app.rulesForKinds(ctx, "acme/app", nil, false, c.kinds).Skills)
		if got := strings.Contains(strings.Join(skills, ","), "migrations"); got != c.want {
			t.Errorf("%s: skills %v", name, skills)
		}
		list := strings.Join(listedMustRead(mustReaderOf(app).listKinds(ctx, "acme/app", agentrules.RoleBuilder, "#6", []string{"docs/x.md"}, false, c.kinds)), ",")
		if got := strings.Contains(list, "Database guide"); got != c.want {
			t.Errorf("%s: must_read %s", name, list)
		}
		if !strings.Contains(list, "Handbook") {
			t.Errorf("%s: builder's own must-read lost: %s", name, list)
		}
	}
	if skills := skillNames(app.rulesFor(ctx, "acme/app").Skills); strings.Contains(strings.Join(skills, ","), "migrations") {
		t.Fatalf("a reviewer got the builder kind's skill: %v", skills)
	}
	// The versions of a task given the kind are kept, so its reviewers read the same.
	mustReaderOf(app).listKinds(ctx, "acme/app", agentrules.RoleBuilder, "#6", []string{"docs/x.md"}, true, []string{"Database"})
	if _, ok := kept.uses["acme/app "+mustReadUsedBy("#6")][21]; !ok {
		t.Fatalf("the kind's document isn't kept for the task: %v", kept.uses)
	}
}

// A document or skill whose role names a kind that isn't on is refused on
// save, with the kinds that are; one saved before keeps its roles, and a
// kind that is on passes (#1249).
func TestReferenceKindRolesRefusedOnSave(t *testing.T) {
	t.Parallel()
	app, _ := refsApp(t, "write")
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.Kinds = []reviewkinds.Kind{{Name: "Database", Files: []string{"**/*.sql"}, Text: "Locks.", Size: reviewkinds.SizeStandard}}
	}); err != nil {
		t.Fatal(err)
	}
	c := &levelCall{repo: "acme/app", own: &store.StoredLevel{}}
	doc := func(roles ...string) []agentrules.Reference {
		return []agentrules.Reference{{Source: "web", Address: "https://docs.example.com/db", Title: "Database guide", Roles: roles}}
	}
	p := app.checkReferenceKinds(context.Background(), c, doc("builder/databse"))
	if p == nil || p.code != http.StatusUnprocessableEntity || !strings.Contains(p.detail, "Kinds on: Database") {
		t.Fatalf("an unknown kind: %+v", p)
	}
	for _, ok := range []string{"builder/database", "reviewer/Database", "builder"} {
		if p := app.checkReferenceKinds(context.Background(), c, doc(ok)); p != nil {
			t.Errorf("%s refused: %s", ok, p.detail)
		}
	}
	// Saved before, unchanged: not refused even though no kind is on now.
	c.own = &store.StoredLevel{Level: levels.Level{Settings: map[levels.Setting]levels.Entry{levels.References: {Value: doc("builder/gone")}}}}
	if p := app.checkReferenceKinds(context.Background(), c, doc("builder/gone")); p != nil {
		t.Fatalf("an unchanged role was refused: %s", p.detail)
	}
}

// A repository's own save of references checks kinds too, not only an
// organization's or a project's (#1249).
func TestRepoReferenceKindRolesRefusedOnSave(t *testing.T) {
	t.Parallel()
	app, _ := refsApp(t, "write")
	c := &levelCall{ref: levels.Ref{Kind: levels.Repo}, repo: "acme/app", own: &store.StoredLevel{}}
	save := func(role string) *levelProblem {
		ck := &checkedChange{change: store.Change{Setting: levels.References, Op: store.SetValue, Value: []agentrules.Reference{
			{Source: "web", Address: "https://docs.example.com/db", Title: "Database guide", Roles: []string{role}},
		}}}
		return app.checkLevelReferences(httptest.NewRequest(http.MethodPut, "/", nil), c, ck)
	}
	if p := save("builder/databse"); p == nil || p.code != http.StatusUnprocessableEntity {
		t.Fatalf("an unknown kind on a repository: %+v", p)
	}
	if p := save("builder"); p != nil {
		t.Fatalf("builder refused: %s", p.detail)
	}
}
