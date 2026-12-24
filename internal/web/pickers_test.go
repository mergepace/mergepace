package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/mergerule"
)

// pickerFake is a code host for the pickers that counts its reads.
type pickerFake struct {
	mu                          sync.Mutex
	head                        string
	paths                       []string
	truncated                   bool
	labels                      []string
	fail                        bool
	repos, heads, trees, labelN int
	treeAt                      []string // the commits trees were read at
}

// read counts one read in n, and fails it when fail is set (f.mu held).
func (f *pickerFake) read(n *int) error {
	*n++
	if f.fail {
		return errors.New("down")
	}
	return nil
}

func (f *pickerFake) DefaultBranch(context.Context, string, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return "main", f.read(&f.repos)
}

func (f *pickerFake) BranchHead(_ context.Context, _, _, branch string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.read(&f.heads); err != nil {
		return "", err
	}
	if branch != "main" {
		return "", errors.New("no such branch")
	}
	return f.head, nil
}

func (f *pickerFake) TreePaths(_ context.Context, _, _, commit string) ([]string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.treeAt = append(f.treeAt, commit)
	if err := f.read(&f.trees); err != nil {
		return nil, false, err
	}
	return f.paths, !f.truncated, nil
}

func (f *pickerFake) ListLabels(context.Context, string, string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.labelN++
	return f.labels, nil
}

func (f *pickerFake) counts() (repos, heads, trees, labels int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.repos, f.heads, f.trees, f.labelN
}

// pickerSite is settingsSite whose pickers read fake, on a clock the test
// moves.
func pickerSite(t *testing.T, fake *pickerFake) (string, *Server, *time.Time) {
	t.Helper()
	site, app := settingsSite(t)
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	app.pickerHost = fake
	return site.URL, app, &now
}

func openFolders(t *testing.T, site, query string) (int, foldersAnswer) {
	t.Helper()
	code, body := get(t, noFollow(), site+"/r/acme/app/rules/pickers/folders"+query)
	var a foldersAnswer
	if code == http.StatusOK {
		if err := json.Unmarshal([]byte(body), &a); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
	}
	return code, a
}

func names(fs []pickerFolder) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Path)
	}
	return out
}

// Opening the folder picker twice reads the code host once; it opens two
// levels, and deeper ones come on demand from the same tree.
func TestFolderPickerReadsOnce(t *testing.T) {
	t.Parallel()

	fake := &pickerFake{head: "c1", paths: []string{"README.md", "cmd", "cmd/mergepace", "cmd/mergepace/main.go", "docs/a.md", "internal/web/x/y/z.go", "internal/web/a.go"}}
	site, _, _ := pickerSite(t, fake)

	code, a := openFolders(t, site, "")
	if code != http.StatusOK {
		t.Fatalf("open: %d", code)
	}
	if got := names(a.Folders); strings.Join(got, ",") != "cmd,docs,internal" {
		t.Fatalf("top folders %v", got)
	}
	in := a.Folders[2]
	if !in.Inside || in.Value != "internal/**" || len(in.Folders) != 1 || in.Folders[0].Path != "internal/web" || !in.Folders[0].Inside || in.Folders[0].Folders != nil {
		t.Fatalf("internal opened wrong: %+v", in)
	}
	if a.Folders[1].Inside || a.More != 0 || a.AtLeast || a.Note != "" {
		t.Fatalf("docs or the counts: %+v", a)
	}
	if code, a = openFolders(t, site, "?under=internal/web"); code != http.StatusOK || strings.Join(names(a.Folders), ",") != "internal/web/x" || names(a.Folders[0].Folders)[0] != "internal/web/x/y" {
		t.Fatalf("on demand: %d %+v", code, a)
	}
	if code, _ = openFolders(t, site, "?under=nope"); code != http.StatusNotFound {
		t.Errorf("unknown folder: %d, want 404", code)
	}
	if repos, heads, trees, _ := fake.counts(); repos != 1 || heads != 1 || trees != 1 {
		t.Errorf("read the code host %d/%d/%d times (repo/head/tree), want once each", repos, heads, trees)
	}
}

// The tree is read once per head: a push gives the new head without asking
// for it; after codehost.HeadTTL the head is asked again, and the tree is read
// again only when it moved.
func TestFolderPickerCachesPerHead(t *testing.T) {
	t.Parallel()

	fake := &pickerFake{head: "c1", paths: []string{"a/x.go"}}
	site, app, now := pickerSite(t, fake)
	open := func() {
		t.Helper()
		if code, _ := openFolders(t, site, ""); code != http.StatusOK {
			t.Fatalf("open: %d", code)
		}
	}
	open()
	*now = now.Add(9 * time.Minute)
	open()
	if _, heads, trees, _ := fake.counts(); heads != 1 || trees != 1 {
		t.Fatalf("within 10 minutes: %d head reads, %d tree reads", heads, trees)
	}

	// Past 10 minutes, same head: the head is asked, the tree isn't.
	*now = now.Add(2 * time.Minute)
	open()
	if _, heads, trees, _ := fake.counts(); heads != 2 || trees != 1 {
		t.Fatalf("same head: %d head reads, %d tree reads", heads, trees)
	}

	// A push to the default branch: the tree at the pushed head, no head read.
	app.trees().Pushed("acme/app", "refs/heads/main", "main", "c2", *now)
	fake.mu.Lock()
	fake.paths = []string{"a/x.go", "b/y.go"}
	fake.mu.Unlock()
	open()
	_, heads, trees, _ := fake.counts()
	if heads != 2 || trees != 2 || fake.treeAt[1] != "c2" {
		t.Fatalf("after a push: %d head reads, trees at %v", heads, fake.treeAt)
	}
	if _, a := openFolders(t, site, ""); strings.Join(names(a.Folders), ",") != "a,b" {
		t.Fatalf("new tree not shown: %+v", a)
	}

	// Pushes elsewhere, and a deleted branch, change nothing.
	app.trees().Pushed("acme/app", "refs/heads/other", "main", "c9", *now)
	app.trees().Pushed("acme/app", "refs/heads/main", "main", "0000000000000000000000000000000000000000", *now)
	open()
	if _, _, trees, _ := fake.counts(); trees != 2 {
		t.Errorf("a push elsewhere read the tree again: %d", trees)
	}

	// Past 10 minutes and the head moved: read once more.
	*now = now.Add(11 * time.Minute)
	fake.mu.Lock()
	fake.head = "c3"
	fake.mu.Unlock()
	open()
	open()
	if _, heads, trees, _ := fake.counts(); heads != 3 || trees != 3 || fake.treeAt[2] != "c3" {
		t.Errorf("moved head: %d head reads, trees at %v", heads, fake.treeAt)
	}
}

// A push webhook gives the pickers the head.
func TestWebhookPushGivesPickersTheHead(t *testing.T) {
	t.Parallel()

	fake := &pickerFake{head: "c1", paths: []string{"a/x.go"}}
	site, app, _ := pickerSite(t, fake)
	app.WebhookSecret = "s3"
	body := `{"ref":"refs/heads/main","after":"c7","repository":{"full_name":"acme/app","default_branch":"main"}}`
	if code := deliver(t, site, "push", body, sign("s3", body)); code != http.StatusNoContent {
		t.Fatalf("webhook: %d", code)
	}
	if code, _ := openFolders(t, site, ""); code != http.StatusOK {
		t.Fatalf("open: %d", code)
	}
	if repos, heads, trees, _ := fake.counts(); repos != 0 || heads != 0 || trees != 1 || fake.treeAt[0] != "c7" {
		t.Errorf("after a push: %d/%d head reads, trees at %v", repos, heads, fake.treeAt)
	}
}

// A failed read answers with words and isn't retried at once; a later one
// works.
func TestFolderPickerFailure(t *testing.T) {
	t.Parallel()

	fake := &pickerFake{head: "c1", paths: []string{"a/x.go"}, fail: true}
	site, _, now := pickerSite(t, fake)
	code, body := get(t, noFollow(), site+"/r/acme/app/rules/pickers/folders")
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "couldn't read this repository's folders") {
		t.Fatalf("down: %d %s", code, body)
	}
	openFolders(t, site, "")
	if repos, _, _, _ := fake.counts(); repos != 1 {
		t.Fatalf("retried at once: %d reads", repos)
	}
	fake.mu.Lock()
	fake.fail = false
	fake.mu.Unlock()
	*now = now.Add(pickerFailTTL)
	if code, _ := openFolders(t, site, ""); code != http.StatusOK {
		t.Errorf("after the pause: %d", code)
	}
}

// ctxPickerFake is a pickerFake whose reads end when their ctx does, as
// a real code host's do. onRead, when set, runs first in each read.
type ctxPickerFake struct {
	*pickerFake
	onRead func()
}

func (f ctxPickerFake) DefaultBranch(ctx context.Context, owner, name string) (string, error) {
	if f.onRead != nil {
		f.onRead()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return f.pickerFake.DefaultBranch(ctx, owner, name)
}

// #2275: a caller that gives up (a page closed, or "Set for you"'s short
// wait running out) doesn't make the next caller fail for pickerFailTTL.
func TestPickerTreeCancelledCallerNotFailure(t *testing.T) {
	t.Parallel()

	fake := &pickerFake{head: "c1", paths: []string{"a/x.go"}}
	_, app, _ := pickerSite(t, fake)
	// The caller gives up during the read (not before it, where the wait
	// for the read in Trees.Tree could end first), so every run reaches
	// the code host and the failure check.
	var reads atomic.Int32
	goneDuringRead := func() context.Context {
		gone, cancel := context.WithCancel(context.Background())
		app.pickerHost = ctxPickerFake{fake, func() { reads.Add(1); cancel() }}
		return gone
	}
	if _, ok := app.pickerTree(goneDuringRead(), "acme/app"); ok {
		t.Fatal("a cancelled caller got a tree")
	}
	if _, ok := app.cachedRiskyTree(goneDuringRead(), "acme/app"); ok {
		t.Fatal("a cancelled caller got a tree for Set for you")
	}
	if n := reads.Load(); n != 2 {
		t.Fatalf("the code host was asked %d times, want 2: a caller gave up before the read", n)
	}
	app.pickerHost = ctxPickerFake{fake, nil}
	tr, ok := app.pickerTree(context.Background(), "acme/app")
	if !ok || strings.Join(tr.Folders, ",") != "a" {
		t.Fatalf("the next caller, on the same clock: %v %v", tr, ok)
	}
}

// A tree over the cut keeps every top-level folder in the picker.
func TestFolderPickerCutKeepsTopFolders(t *testing.T) {
	t.Parallel()

	var paths []string
	for i := 0; i < maxPickerEntries; i++ {
		paths = append(paths, fmt.Sprintf("a/d%05d/f.go", i))
	}
	paths = append(paths, "zz/x.go")
	site, _, _ := pickerSite(t, &pickerFake{head: "c1", paths: paths})
	_, a := openFolders(t, site, "")
	if got := strings.Join(names(a.Folders), ","); got != "a,zz" || a.More != 2 || !a.Folders[0].Inside {
		t.Fatalf("top folders %q, %d more", got, a.More)
	}
}

// At most maxPickerEntries are kept, folders first, with the rest counted;
// a list the host cut short says "at least".
func TestPickerTreeTruncation(t *testing.T) {
	t.Parallel()

	var paths []string
	for i := 0; i < maxPickerEntries+20; i++ {
		paths = append(paths, fmt.Sprintf("d%05d/f.go", i))
	}
	tr := &pickerTree{codehost.NewTree(paths, true)}
	if len(tr.Folders) != maxPickerEntries || len(tr.Files) != 0 || tr.MoreFolders() != 20 || tr.AllFiles != maxPickerEntries+20 {
		t.Fatalf("kept %d folders, %d files, %d more", len(tr.Folders), len(tr.Files), tr.MoreFolders())
	}
	if _, atLeast := (&Server{}).riskyCount("o/r", tr, mergerule.Policy{}); !atLeast {
		t.Error("files were dropped but the count isn't 'at least'")
	}

	// Folders first, then files up to the cap, shallower ones first.
	paths = []string{"z.go", "a/b.go", "a/c/d.go"}
	for i := 0; i < maxPickerEntries; i++ {
		paths = append(paths, fmt.Sprintf("f%05d.go", i))
	}
	tr = &pickerTree{codehost.NewTree(paths, true)}
	if strings.Join(tr.Folders, ",") != "a,a/c" || len(tr.Files) != maxPickerEntries-2 || tr.Files[0] != "f00000.go" || tr.MoreFolders() != 0 {
		t.Fatalf("folders %v, %d files, first %q", tr.Folders, len(tr.Files), tr.Files[0])
	}

	// Through the picker: "and N more", and "at least" when cut short.
	var many []string
	for i := 0; i < maxPickerEntries+3; i++ {
		many = append(many, fmt.Sprintf("d%05d", i), fmt.Sprintf("d%05d/f.go", i))
	}
	fake := &pickerFake{head: "c1", paths: many}
	site, app, _ := pickerSite(t, fake)
	if _, a := openFolders(t, site, ""); a.More != 3 || a.AtLeast || a.Note != "and 3 more folders" || len(a.Folders) != maxPickerEntries {
		t.Fatalf("cut by Mergepace: more %d, at least %v, %q, %d folders", a.More, a.AtLeast, a.Note, len(a.Folders))
	}
	fake2 := &pickerFake{head: "c1", paths: []string{"a/x.go"}, truncated: true}
	app.pickerHost = fake2
	app.pickers = pickerCache{}
	if _, a := openFolders(t, site, ""); !a.AtLeast || !strings.Contains(a.Note, "some folders may be missing") {
		t.Fatalf("cut by the host: %+v", a)
	}
}

// "Set for you" counts the files the risky-files list matches from the
// same cached tree, "at least" when cut short.
func TestRiskyFilesCount(t *testing.T) {
	t.Parallel()

	fake := &pickerFake{head: "c1", paths: []string{".github/workflows/ci.yml", "internal/auth/login.go", "docs/readme.md", "web/app.ts", "internal/auth"}}
	_, app, _ := pickerSite(t, fake)
	p := policyOf(t, app, "acme/app")
	want := p.RiskyFiles(codehost.NewTree(fake.paths, true).Files)
	if want == 0 {
		t.Fatal("the risky-files list matches none of the fake's files: pick others")
	}
	row := app.riskyRow(context.Background(), "acme/app", p)
	if row.Text != fmt.Sprintf("Found %s in this repository that the risky-files list matches: %s", plural(want, "file", "files"), riskyGroups) {
		t.Fatalf("row: %q", row.Text)
	}
	app.riskyRow(context.Background(), "acme/app", p)
	if _, _, trees, _ := fake.counts(); trees != 1 {
		t.Errorf("tree read %d times for two rows", trees)
	}
	fake2 := &pickerFake{head: "c1", paths: fake.paths, truncated: true}
	app.pickerHost, app.pickers = fake2, pickerCache{}
	if row := app.riskyRow(context.Background(), "acme/app", p); !strings.HasPrefix(row.Text, "Found at least ") {
		t.Errorf("cut short: %q", row.Text)
	}
}

// Labels are cached for 10 minutes: opening the picker twice reads once.
func TestLabelPickerCached(t *testing.T) {
	t.Parallel()

	fake := &pickerFake{labels: []string{"bug", "docs"}}
	site, _, now := pickerSite(t, fake)
	read := func() []string {
		t.Helper()
		code, body := get(t, noFollow(), site+"/r/acme/app/rules/pickers/labels")
		var a struct{ Labels []string }
		if code != http.StatusOK || json.Unmarshal([]byte(body), &a) != nil {
			t.Fatalf("labels: %d %s", code, body)
		}
		return a.Labels
	}
	if got := read(); strings.Join(got, ",") != "bug,docs" {
		t.Fatalf("labels %v", got)
	}
	*now = now.Add(9 * time.Minute)
	read()
	if _, _, _, n := fake.counts(); n != 1 {
		t.Fatalf("labels read %d times within 10 minutes, want 1", n)
	}
	*now = now.Add(2 * time.Minute)
	read()
	if _, _, _, n := fake.counts(); n != 2 {
		t.Errorf("labels read %d times after 11 minutes, want 2", n)
	}
}

// Only admins use the pickers: anyone else gets words, and nothing is read.
func TestPickersNeedAdmin(t *testing.T) {
	t.Parallel()

	site, app := connectorApp(t, "write")
	fake := &pickerFake{head: "c1", paths: []string{"a/x.go"}, labels: []string{"bug"}}
	app.pickerHost = fake
	browser, _ := signIn(t, site, "good")
	for _, p := range []string{"folders", "labels"} {
		code, body := get(t, browser, site.URL+"/r/acme/app/rules/pickers/"+p)
		if code != http.StatusForbidden || !strings.Contains(body, "Only the repository's admins") {
			t.Errorf("%s: %d %s", p, code, body)
		}
	}
	if repos, heads, trees, labels := fake.counts(); repos+heads+trees+labels != 0 {
		t.Errorf("read the code host for someone who can't use it")
	}
}

// The pages and routing read one tree cache: the router's, so a tree the
// pickers read is the router's too, and pushes reach it.
func TestPickersShareTheRoutersTrees(t *testing.T) {
	t.Parallel()

	fake := &pickerFake{head: "c1", paths: []string{"a/x.go"}}
	site, app, now := pickerSite(t, fake)
	if app.Router == nil {
		t.Fatal("the test site has no router")
	}
	if code, _ := openFolders(t, site, ""); code != http.StatusOK {
		t.Fatalf("open: %d", code)
	}
	shared := app.Router.TreeCache()
	if app.trees() != shared {
		t.Fatal("the pickers and the router use different tree caches")
	}
	if tr, ok := shared.Tree(context.Background(), pickerTrees{fake}, "acme/app", "", time.Time{}); !ok || tr.Commit != "c1" {
		t.Fatalf("router's cache: %+v %v", tr, ok)
	}
	app.trees().Pushed("acme/app", "refs/heads/main", "main", "c2", *now)
	if tr, _ := shared.Tree(context.Background(), pickerTrees{fake}, "acme/app", "", time.Time{}); tr.Commit != "c2" {
		t.Fatalf("a push didn't reach the router's cache: tree at %s", tr.Commit)
	}
	if repos, heads, trees, _ := fake.counts(); repos != 1 || heads != 1 || trees != 2 {
		t.Errorf("%d/%d/%d reads (repo/head/tree), want 1/1/2", repos, heads, trees)
	}
}

// Without a router the pickers keep their own cache, and a push before the
// first page still reaches it.
func TestPickersOwnTreesWithoutRouter(t *testing.T) {
	t.Parallel()

	fake := &pickerFake{head: "c1", paths: []string{"a/x.go"}}
	site, app, now := pickerSite(t, fake)
	app.Router = nil
	app.pickers = pickerCache{}
	app.trees().Pushed("acme/app", "refs/heads/main", "main", "c5", *now)
	if code, _ := openFolders(t, site, ""); code != http.StatusOK {
		t.Fatalf("open: %d", code)
	}
	if repos, heads, trees, _ := fake.counts(); repos != 0 || heads != 0 || trees != 1 || fake.treeAt[0] != "c5" {
		t.Errorf("%d/%d reads (repo/head), trees at %v", repos, heads, fake.treeAt)
	}
}

// A push before the first page reaches the router's cache when routing
// made it first (memory only: nothing settled the cache at start).
func TestEarlyPushReachesTheRoutersTrees(t *testing.T) {
	t.Parallel()

	fake := &pickerFake{head: "c1", paths: []string{"a/x.go"}}
	site, app, _ := pickerSite(t, fake)
	if app.Router == nil {
		t.Fatal("the test site has no router")
	}
	app.Router.Now = app.Now         // one clock for pages and routing
	shared := app.Router.TreeCache() // routing made the cache first
	app.WebhookSecret = "s3"
	body := `{"ref":"refs/heads/main","after":"c7","repository":{"full_name":"acme/app","default_branch":"main"}}`
	if code := deliver(t, site, "push", body, sign("s3", body)); code != http.StatusNoContent {
		t.Fatalf("webhook: %d", code)
	}
	if code, _ := openFolders(t, site, ""); code != http.StatusOK {
		t.Fatalf("open: %d", code)
	}
	if app.trees() != shared {
		t.Fatal("the pickers don't use the router's cache")
	}
	if repos, heads, trees, _ := fake.counts(); repos != 0 || heads != 0 || trees != 1 || fake.treeAt[0] != "c7" {
		t.Errorf("the push was lost: %d/%d head reads, trees at %v", repos, heads, fake.treeAt)
	}
}

// ownersPickerFake says where its host reads CODEOWNERS.
type ownersPickerFake struct{ *pickerFake }

func (ownersPickerFake) CodeownersPaths() []string { return []string{".github/CODEOWNERS"} }

// The tree cache sees where the pickers' source reads CODEOWNERS from, and
// the default places when it doesn't say.
func TestPickerTreesPassesCodeownersPaths(t *testing.T) {
	t.Parallel()

	var rd codehost.TreeReader = pickerTrees{ownersPickerFake{&pickerFake{}}}
	cr, ok := rd.(codehost.CodeownersReader)
	if !ok || !slices.Equal(cr.CodeownersPaths(), []string{".github/CODEOWNERS"}) {
		t.Fatalf("the source's CODEOWNERS places didn't come through: %v", ok)
	}
	if got := (pickerTrees{&pickerFake{}}).CodeownersPaths(); got != nil {
		t.Fatalf("a source that doesn't say gave %v, want nil (the default places)", got)
	}
}

// ownersHost is a code host adapter that says where it reads CODEOWNERS.
type ownersHost struct {
	codehost.Permissions
	places []string
}

func (h ownersHost) CodeownersPaths() []string { return h.places }

// #1431: the CODEOWNERS places come from the code host's adapter, through
// the code host lookup; without an adapter (or one that doesn't say), from
// the host's web pages; the web wiring names no vendor.
func TestHostCodeowners(t *testing.T) {
	t.Parallel()

	if got := hostCodeowners(ownersHost{places: []string{"x/CODEOWNERS"}}); !slices.Equal(got, []string{"x/CODEOWNERS"}) {
		t.Fatalf("the adapter's places didn't come through: %v", got)
	}
	want := codehost.CodeownersPaths(hostWeb(defaultWebBase))
	if len(want) == 0 {
		t.Fatal("the host's web pages name no CODEOWNERS places")
	}
	for _, h := range []codehost.Permissions{nil, ownersHost{}} {
		if got := hostCodeowners(h); !slices.Equal(got, want) {
			t.Fatalf("hostCodeowners(%v) = %v, want %v", h, got, want)
		}
	}
}

// filesPickerFake also reads files, recording which.
type filesPickerFake struct {
	*pickerFake
	read []string
}

func (f *filesPickerFake) ReadFile(_ context.Context, _, _, _, path string) ([]byte, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.read = append(f.read, path)
	return []byte("/web/ @acme/web\n"), true, nil
}

// #1385: the server's tree cache reads CODEOWNERS where the code host
// does (GitHub: .github/ first), even when the source doesn't say.
func TestTreeCacheReadsCodeownersWhereTheHostDoes(t *testing.T) {
	t.Parallel()

	fake := &filesPickerFake{pickerFake: &pickerFake{head: "c1", paths: []string{"CODEOWNERS", ".github/CODEOWNERS", "web/app.ts"}}}
	_, app, _ := pickerSite(t, fake.pickerFake)
	app.trees().Found(context.Background(), pickerTrees{fake}, "acme/app", "", time.Time{})
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if !slices.Equal(fake.read, []string{".github/CODEOWNERS"}) {
		t.Fatalf("read %v, want .github/CODEOWNERS", fake.read)
	}
}

// #1385: a late or redelivered push to the default branch (pushed_at
// before the head held) doesn't set the pickers' head back.
func TestLatePushDoesntSetTheHeadBack(t *testing.T) {
	t.Parallel()

	fake := &pickerFake{head: "c1", paths: []string{"a/x.go"}}
	site, app, now := pickerSite(t, fake)
	app.WebhookSecret = "s3"
	push := func(after string, at time.Time) {
		t.Helper()
		body := fmt.Sprintf(`{"ref":"refs/heads/main","after":%q,"repository":{"full_name":"acme/app","default_branch":"main","pushed_at":%d}}`, after, at.Unix())
		if code := deliver(t, site, "push", body, sign("s3", body)); code != http.StatusNoContent {
			t.Fatalf("webhook: %d", code)
		}
	}
	push("c2", now.Add(-time.Second))
	push("c1", now.Add(-time.Minute)) // made earlier, delivered again now
	if code, _ := openFolders(t, site, ""); code != http.StatusOK {
		t.Fatalf("open: %d", code)
	}
	if repos, heads, _, _ := fake.counts(); repos != 0 || heads != 0 || fake.treeAt[len(fake.treeAt)-1] != "c2" {
		t.Fatalf("trees at %v (%d/%d head reads), want the last at c2", fake.treeAt, repos, heads)
	}
}

func TestPushTime(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_800_000_000, 0)
	for _, tc := range []struct {
		raw  string
		want time.Time
	}{
		{"", now},
		{`"2026-11-10T12:00:00Z"`, now}, // other events: a time in words
		{"1799999000", time.Unix(1799999000, 0)},
		{"1800000500", now}, // never later than now
	} {
		if got := pushTime(&webhookRepo{PushedAt: json.RawMessage(tc.raw)}, now); !got.Equal(tc.want) {
			t.Errorf("pushed_at %s: %v, want %v", tc.raw, got, tc.want)
		}
	}
}

func TestReviewerPicksListRecentReviewers(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	rev := func(login string, ago time.Duration) events.Event {
		return events.Event{At: now.Add(-ago), Repo: "acme/app", Kind: events.Review, PR: 1, Agent: login, Detail: "approved abc"}
	}
	day := 24 * time.Hour
	kept := []events.Event{
		rev("lead", day), rev("helper[bot]", 2*day), rev("Helper[bot]", 3*day),
		rev("old", 31*day), rev("builder-owner", day), rev("maker", day),
		{At: now, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "builder-owner/b1", Maker: "maker"},
		{At: now, Repo: "acme/app", Kind: events.PROpened, Agent: "other"},
	}
	got := reviewerPicks(kept, nil, []string{"saved-one", "Lead"}, now)
	var names []string
	for _, p := range got {
		names = append(names, p.Login+map[bool]string{true: "*", false: ""}[p.Saved])
	}
	// Saved first, ticked; then apps, then people; no duplicates, nobody
	// older than 30 days, no builder's account.
	if want := []string{"saved-one*", "Lead*", "helper[bot]"}; !slices.Equal(names, want) {
		t.Fatalf("got %v, want %v", names, want)
	}

	var many []events.Event
	for i := 0; i < 30; i++ {
		many = append(many, rev(fmt.Sprintf("p%02d", i), time.Hour), rev(fmt.Sprintf("a%02d[bot]", i), time.Hour))
	}
	got = reviewerPicks(many, nil, []string{"saved-one"}, now)
	if len(got) != 1+maxReviewerPicks || !got[0].Saved || !strings.HasSuffix(got[1].Login, "[bot]") || !strings.HasSuffix(got[20].Login, "[bot]") {
		t.Fatalf("cap or order wrong: %d %v", len(got), got)
	}
}

// The Rules page offers recent reviewers as tick boxes; ticking a new one
// asks "Looser:" first, and unticking a saved one saves at once.
func TestRulesTrustedReviewersPicked(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.Review, PR: 5, Agent: "helper[bot]", Detail: "approved abc"})
	c := noFollow()
	_, body := get(t, c, srv.URL+"/r/acme/app/rules")
	if !strings.Contains(body, `name="reviewer" value="helper[bot]" `) || strings.Contains(body, `name="reviewer" value="helper[bot]" checked`) {
		t.Fatalf("recent reviewer not offered unticked:\n%s", body)
	}
	if !strings.Contains(body, "Type an account") {
		t.Fatalf("no typing fallback:\n%s", body)
	}

	v := rulesForm()
	v.Set("action", "save")
	v.Set("reviewer_pick", "1")
	v.Add("reviewer", "helper[bot]")
	resp, b := sendMerge(t, c, srv.URL, v)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(b, "Looser:") || !strings.Contains(b, "helper[bot]") {
		t.Fatalf("adding didn't ask: %d\n%s", resp.StatusCode, b)
	}
	if st, ok := app.Settings.Get("acme/app"); ok && st.Merge != nil && len(st.Merge.Reviewers) > 0 {
		t.Fatalf("saved before confirming: %v", st.Merge.Reviewers)
	}
	if resp, b := sendMergeConfirmed(t, c, srv.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("confirmed save: %d\n%s", resp.StatusCode, b)
	}
	if st, _ := app.Settings.Get("acme/app"); !slices.Equal(st.Merge.Reviewers, []string{"helper[bot]"}) {
		t.Fatalf("saved: %v", st.Merge.Reviewers)
	}
	_, body = get(t, c, srv.URL+"/r/acme/app/rules")
	if !strings.Contains(body, `name="reviewer" value="helper[bot]" checked`) {
		t.Fatalf("saved account not ticked:\n%s", body)
	}

	// Unticked: removed, no question.
	v = rulesForm()
	v.Set("action", "save")
	v.Set("reviewer_pick", "1")
	resp, b = sendMerge(t, c, srv.URL, v)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("removing: %d\n%s", resp.StatusCode, b)
	}
	if st, _ := app.Settings.Get("acme/app"); len(st.Merge.Reviewers) != 0 {
		t.Fatalf("still saved: %v", st.Merge.Reviewers)
	}
}

// A repository the switcher labels counts the same things home counts as
// "needs you": looser changes, conflicts and alerts too (#5674).
func TestMenuStatusCountsWhatHomeCounts(t *testing.T) {
	t.Parallel()

	s, _, clock := pwServer(t)
	s.orgLast.put("acme/busy", orgRow{hasData: true, needs: 2, looserN: 1, conflictN: 1, alertN: 3}, nil, clock.Now())
	s.orgLast.put("acme/looser", orgRow{hasData: true, looserN: 1}, nil, clock.Now())
	if got, want := s.menuStatus(nil, "acme/busy", 0), (menuLabel{"5 need you", toneAmber}); got != want {
		t.Errorf("busy = %+v, want %+v", got, want)
	}
	if got := s.menuStatus(nil, "acme/looser", 0); got.Text == "All good" {
		t.Errorf("a repository with a looser change waiting is %+v", got)
	}
}
