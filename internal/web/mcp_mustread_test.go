package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// keptVersions is the must-read versions tasks keep, in memory
// (MustReadStore).
type keptVersions struct {
	mu   sync.Mutex
	uses map[string]map[int64]string // usedBy → reference → version
	text map[string]string           // "id@version" → text
}

func newKeptVersions() *keptVersions {
	return &keptVersions{uses: map[string]map[int64]string{}, text: map[string]string{}}
}

func versionKey(id int64, version string) string {
	b, _ := json.Marshal([]any{id, version})
	return string(b)
}

func (k *keptVersions) KeepReferenceVersions(_ context.Context, repo, usedBy string, uses []store.VersionUse, _ time.Time) ([]store.VersionMove, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	key := strings.ToLower(repo) + " " + usedBy
	if k.uses[key] == nil {
		k.uses[key] = map[int64]string{}
	}
	for _, u := range uses {
		k.uses[key][u.ReferenceID] = u.Version
		k.text[versionKey(u.ReferenceID, u.Version)] = u.Text
	}
	return nil, nil
}

func (k *keptVersions) UsedReferenceVersions(_ context.Context, repo, usedBy string) (map[int64]string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := map[int64]string{}
	for id, v := range k.uses[strings.ToLower(repo)+" "+usedBy] {
		out[id] = v
	}
	return out, nil
}

func (k *keptVersions) ReferenceVersionText(_ context.Context, id int64, version string) (string, bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	t, ok := k.text[versionKey(id, version)]
	return t, ok, nil
}

// mustReadDB is skillStartsDB (starts and saved references) that also
// keeps versions and saves reads.
type mustReadDB struct {
	skillStartsDB
	*keptVersions
}

func (d mustReadDB) SaveReferenceReceipt(ctx context.Context, r store.ReferenceReceipt) error {
	return d.refs.SaveReferenceReceipt(ctx, r)
}

// mustReadApp is refsApp (octo with write on acme/app, which hands out
// #6, Paths web/**) whose handbook (7, a public page) is must-read for
// every task and whose guides (8, a private folder) are must-read for
// web/**; a document for api/** (9) and one for reviewers only (10) are
// marked too. private says whether acme/app is private.
func mustReadApp(t *testing.T, private bool) (*Server, *refsDB, *keptVersions) {
	t.Helper()
	app, db := refsApp(t, "write")
	handbook, guide := refHandbook, refGuide
	handbook.MustRead = true
	guide.MustRead, guide.Files = true, []string{"web/**"}
	api := agentrules.Reference{Source: "web", Address: "https://docs.example.com/api", Title: "API guide", MustRead: true, Files: []string{"api/**"}}
	review := agentrules.Reference{Source: "web", Address: "https://docs.example.com/review", Title: "Review guide", MustRead: true, Roles: []string{"reviewer"}}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentReferences = []agentrules.Reference{handbook, guide, api, review}
	}); err != nil {
		t.Fatal(err)
	}
	db.mu.Lock()
	db.repo[0].Reference, db.repo[1].Reference = handbook, guide
	db.repo = append(db.repo, pinnedRepoRef(9, api, "ddd444", "API."), pinnedRepoRef(10, review, "eee555", "Review."))
	db.mu.Unlock()
	kept := newKeptVersions()
	app.Launch.Store = mustReadDB{skillStartsDB{newStartsDB(), db}, kept}
	if private {
		app.keepRepoFacts("acme/app", true, 7)
	}
	return app, db, kept
}

// pinnedRepoRef is a pinned reference of acme/app's own, as the store keeps it.
func pinnedRepoRef(id int64, r agentrules.Reference, pin, text string) store.StoredReference {
	return store.StoredReference{ID: id, Level: store.RefLevelRepository, Repo: "acme/app", Org: "acme", Reference: r,
		Pinned: agentrules.Pinned{Pin: pin, PinnedText: text, State: agentrules.StatePinned}}
}

// listedMustRead is an answer's must_read as "id@version title", in order.
func listedMustRead(part mustReadPart) []string {
	var out []string
	for _, m := range part.MustRead {
		b, _ := json.Marshal(m.ID)
		out = append(out, string(b)+"@"+m.Version+" "+m.Title)
	}
	return out
}

// next_task lists first, under must_read, what the builder must read for
// its task (#6, web/**): the handbook for every task and the
// guides for web/**, with id, title and version and the note, never their
// text. The one for api/** and the reviewers' aren't listed. The API's
// answer lists them first too.
func TestMustReadListedFirst(t *testing.T) {
	t.Parallel()
	app, _, _ := mustReadApp(t, true)
	ctx := connectorCtx("octo", 1)
	res, err := mcpTool(t, app, "next_task")(ctx, `{"repo":"acme/app","agent":"b1"}`)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(b), `{"must_read":[`) {
		t.Fatalf("must_read isn't first: %.200s", b)
	}
	got := res.(withRepo)
	if got.Status != "assigned" || got.Task.Ref != "#6" {
		t.Fatalf("next_task: %s", b)
	}
	if want := []string{"8@bbb222 Guides", "7@aaa111 Handbook"}; strings.Join(listedMustRead(got.mustReadPart), ",") != strings.Join(want, ",") {
		t.Fatalf("must_read %v, want %v", listedMustRead(got.mustReadPart), want)
	}
	if got.MustReadNote != mustReadNote || !strings.HasPrefix(mustReadNote, "Read these before you start.") {
		t.Fatalf("note %q", got.MustReadNote)
	}
	for _, text := range []string{"Ship small", "First guide", "API.", "Review."} {
		if strings.Contains(string(b), text) {
			t.Fatalf("an answer carries a reference's text %q", text)
		}
	}

	api, err := json.Marshal(withInstructions{mustReadPart: got.mustReadPart, Result: got.Result})
	if err != nil || !strings.HasPrefix(string(api), `{"must_read":[`) {
		t.Fatalf("the API's answer doesn't list must_read first: %.200s %v", api, err)
	}
	if start, _ := json.Marshal(startInfoAnswer{mustReadPart: got.mustReadPart}); !strings.HasPrefix(string(start), `{"must_read":[`) {
		t.Fatalf("start_info doesn't list must_read first: %.200s", start)
	}

	// No must-read: nothing listed, no note.
	if out := mustReaderOf(app).list(ctx, "acme/app", agentrules.RoleBuilder, "", []string{"docs/x.md"}, false); strings.Join(listedMustRead(out), ",") != "7@aaa111 Handbook" {
		t.Fatalf("a docs task: %v", listedMustRead(out))
	}
	b, _ = json.Marshal(withRepo{})
	if strings.Contains(string(b), "must_read") {
		t.Fatalf("an answer with none lists must_read: %s", b)
	}
}

// The versions listed are kept with the claim's task: after the source
// moved, the builder's next answer, get_reference (with the version, and
// without it for the claim's own agent) and the reviewers of the pull
// request that closes the task all get the version first listed, and the
// read is saved at it. Anyone else gets the version pinned now, and a
// version that isn't kept is refused.
func TestMustReadOneVersionForATask(t *testing.T) {
	t.Parallel()
	app, db, _ := mustReadApp(t, true)
	ctx := connectorCtx("octo", 1)
	next := mcpTool(t, app, "next_task")
	if _, err := next(ctx, `{"repo":"acme/app","agent":"b1"}`); err != nil {
		t.Fatal(err)
	}

	db.mu.Lock()
	db.repo[0].Pin, db.repo[0].PinnedText = "ccc333", "# Handbook\n\nShip smaller."
	db.mu.Unlock()

	res, err := next(ctx, `{"repo":"acme/app","agent":"b1"}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := listedMustRead(res.(withRepo).mustReadPart); strings.Join(got, ",") != "8@bbb222 Guides,7@aaa111 Handbook" {
		t.Fatalf("the claim's next answer after the source moved: %v", got)
	}

	get := mcpTool(t, app, "get_reference")
	read := func(args string) referenceAnswer {
		t.Helper()
		out, err := get(ctx, args)
		if err != nil {
			t.Fatalf("get_reference %s: %v", args, err)
		}
		return out.(referenceAnswer)
	}
	if a := read(`{"repo":"acme/app","id":7,"version":"aaa111"}`); a.Pin != "aaa111" || !strings.Contains(a.Text, "Ship small.") {
		t.Fatalf("with the version: %+v", a)
	}
	if a := read(`{"repo":"acme/app","id":7,"agent":"b1"}`); a.Pin != "aaa111" || !strings.Contains(a.Text, "Ship small.") {
		t.Fatalf("the claim's agent without a version: %+v", a)
	}
	if a := read(`{"repo":"acme/app","id":7,"agent":"someone-else"}`); a.Pin != "ccc333" || !strings.Contains(a.Text, "Ship smaller.") {
		t.Fatalf("another agent: %+v", a)
	}
	if _, err := get(ctx, `{"repo":"acme/app","id":7,"version":"zzz999"}`); err == nil || !strings.Contains(err.Error(), "isn't kept") {
		t.Fatalf("a version not kept: %v", err)
	}
	var re *refError
	if _, err := app.serveReferenceAt(ctx, "acme/app", 7, "", "zzz999", "", true); !errors.As(err, &re) || re.code != http.StatusNotFound {
		t.Fatalf("a version not kept, through the API: %v", err)
	}
	if got := db.receiptsOf(7); !containsAll(got, "agent:account:1|octo/b1@aaa111") {
		t.Fatalf("receipts %v, want the read at the kept version", got)
	}

	// A reviewer of the pull request that closes #6 (whose files it
	// doesn't know) gets the same versions, and the reviewers' own one.
	rev := mustReaderOf(app).start(ctx, launcher.Start{Repo: "acme/app", Role: launcher.RoleReviewer}, startWhy{PR: 2, PRTasks: &[]string{"#6"}})
	if got := listedMustRead(rev); strings.Join(got, ",") != "8@bbb222 Guides,7@aaa111 Handbook,10@eee555 Review guide" {
		t.Fatalf("reviewer: %v", got)
	}
	// A start with no task yet gets those for every task, at the pin now.
	if got := listedMustRead(mustReaderOf(app).start(ctx, launcher.Start{Repo: "acme/app", Role: launcher.RoleBuilder}, startWhy{Rule: "new_work"})); strings.Join(got, ",") != "7@ccc333 Handbook" {
		t.Fatalf("a new builder start: %v", got)
	}
}

func containsAll(got []string, want ...string) bool {
	for _, w := range want {
		found := false
		for _, g := range got {
			found = found || g == w
		}
		if !found {
			return false
		}
	}
	return true
}

// A public repository is never sent a private must-read, nor its title:
// not in next_task, not to a reviewer whose task kept its version, and
// get_reference refuses it.
func TestMustReadPrivateNeverToPublicRepo(t *testing.T) {
	t.Parallel()
	app, _, kept := mustReadApp(t, false)
	ctx := connectorCtx("octo", 1)
	if _, err := kept.KeepReferenceVersions(ctx, "acme/app", mustReadUsedBy("#6"), []store.VersionUse{{ReferenceID: 8, Version: "bbb222", Text: "x"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	res, err := mcpTool(t, app, "next_task")(ctx, `{"repo":"acme/app","agent":"b1"}`)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	if got := listedMustRead(res.(withRepo).mustReadPart); strings.Join(got, ",") != "7@aaa111 Handbook" {
		t.Fatalf("public repository: %v", got)
	}
	rev := mustReaderOf(app).start(ctx, launcher.Start{Repo: "acme/app", Role: launcher.RoleReviewer}, startWhy{PR: 2, PRTasks: &[]string{"#6"}})
	for _, out := range []string{string(b), strings.Join(listedMustRead(rev), ",")} {
		if strings.Contains(out, "Guides") || strings.Contains(out, "bbb222") {
			t.Fatalf("a private must-read reached a public repository: %.300s", out)
		}
	}
	var re *refError
	if _, err := app.serveReferenceAt(ctx, "acme/app", 8, "", "bbb222", "", true); !errors.As(err, &re) || re.code != http.StatusNotFound {
		t.Fatalf("get_reference of a private one for a public repository: %v", err)
	}
}
