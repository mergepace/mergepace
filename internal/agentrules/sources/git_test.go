package sources_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/agentrules/sources/sourcetest"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
)

// repo is a fake code host reader: files by path on one commit.
type repo struct {
	mu       sync.Mutex
	branch   string // the default branch
	heads    map[string]string
	files    map[string]string
	cut      bool // the tree list is cut short
	calls    []string
	failRead string // a path whose read fails
}

func newRepo(files map[string]string) *repo {
	return &repo{branch: "trunk", heads: map[string]string{"trunk": "c0ffee", "dev": "d00d"}, files: files}
}

func (r *repo) note(s string) { r.mu.Lock(); r.calls = append(r.calls, s); r.mu.Unlock() }

func (r *repo) DefaultBranch(_ context.Context, owner, name string) (string, error) {
	r.note("default " + owner + "/" + name)
	return r.branch, nil
}

func (r *repo) BranchHead(_ context.Context, _, _, branch string) (string, error) {
	r.note("head " + branch)
	h, ok := r.heads[branch]
	if !ok {
		return "", errors.New("no such branch")
	}
	return h, nil
}

func (r *repo) TreePaths(_ context.Context, _, _, commit string) ([]string, bool, error) {
	r.note("tree " + commit)
	var out []string
	for p := range r.files { // map order: the source must not depend on it
		out = append(out, p)
		for i, c := range p {
			if c == '/' {
				out = append(out, p[:i])
			}
		}
	}
	return out, !r.cut, nil
}

func (r *repo) ReadFile(_ context.Context, _, _, ref, p string) ([]byte, bool, error) {
	r.note("read " + ref + " " + p)
	if p == r.failRead {
		return nil, false, errors.New("the host said no")
	}
	s, ok := r.files[p]
	return []byte(s), ok, nil
}

func read(t *testing.T, r *repo, address string) (sources.Doc, error) {
	t.Helper()
	return sources.Fetch(context.Background(), &sources.Git{Reader: r}, address)
}

func TestGitFile(t *testing.T) {
	t.Parallel()
	r := newRepo(map[string]string{"docs/rules.md": "Be kind.\n", "docs/other.md": "no"})
	d, err := read(t, r, "acme/handbook:docs/rules.md")
	if err != nil || d.Text != "Be kind.\n" || d.Title != "rules.md" || d.Version != "c0ffee" {
		t.Fatalf("doc = %+v, %v; want the file's text, titled by its name, versioned by the commit", d, err)
	}
	if strings.Join(r.calls, ",") != "default acme/handbook,head trunk,tree c0ffee,read c0ffee docs/rules.md" {
		t.Errorf("calls = %q: want the default branch, its head, the tree, the file at that commit", r.calls)
	}
}

func TestGitBranchGiven(t *testing.T) {
	t.Parallel()
	r := newRepo(map[string]string{"a.md": "x"})
	d, err := read(t, r, " acme/handbook:a.md@dev ")
	if err != nil || d.Version != "d00d" {
		t.Fatalf("doc = %+v, %v; want the commit dev points at", d, err)
	}
	if strings.Contains(strings.Join(r.calls, ","), "default") {
		t.Errorf("calls = %q: a branch was given, so the default isn't asked", r.calls)
	}
	if _, err := read(t, r, "acme/handbook:a.md@nope"); err == nil || !strings.Contains(err.Error(), "branch nope") {
		t.Errorf("a missing branch: %v; want a plain error naming it", err)
	}
}

func TestGitFolderCapsAtFifty(t *testing.T) {
	t.Parallel()
	files := map[string]string{"docs/sub/deep.md": "deep", "docs/logo.png": "\x89PNG\x00", "docs/bad.md": "\xff\xfe"}
	for i := 0; i < 60; i++ {
		files[fmt.Sprintf("docs/n%02d.md", i)] = fmt.Sprintf("note %d", i)
	}
	r := newRepo(files)
	d, err := read(t, r, "acme/handbook:docs/")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(d.Text, "Read the first 50 of 61 documents in this folder.") {
		t.Errorf("text starts %q: it must say it read 50 of 61 (the 60 notes and bad.md; not the picture, not the subfolder)", d.Text[:min(80, len(d.Text))])
	}
	if n := strings.Count(d.Text, "\n## "); n > sources.MaxFolderDocs || strings.Contains(d.Text, "deep") || strings.Contains(d.Text, "PNG") {
		t.Errorf("%d documents in %q", n, d.Text)
	}
	if d.Title != "docs" || d.Version != "c0ffee" {
		t.Errorf("title %q, version %q", d.Title, d.Version)
	}
	if strings.Index(d.Text, "docs/n00.md") > strings.Index(d.Text, "docs/n01.md") {
		t.Errorf("files aren't in order")
	}
}

func TestGitFolderStopsReadingWhenFull(t *testing.T) {
	t.Parallel()
	files := map[string]string{}
	for i := 0; i < 5; i++ {
		files[fmt.Sprintf("d/f%d.md", i)] = strings.Repeat("word ", sources.MaxDocBytes/5)
	}
	r := newRepo(files)
	d, err := read(t, r, "acme/x:d")
	if err != nil || len(d.Text) > sources.MaxDocBytes+len(sources.CutNote)+8 {
		t.Fatalf("len %d, %v", len(d.Text), err)
	}
	var reads int
	for _, c := range r.calls {
		if strings.HasPrefix(c, "read ") {
			reads++
		}
	}
	if reads >= 5 {
		t.Errorf("%d files read: it should stop once the limit is reached", reads)
	}
}

func TestGitWiki(t *testing.T) {
	t.Parallel()
	r := newRepo(map[string]string{"Home.md": "Welcome", "Guide.md": "How", "img/a.md": "no"})
	d, err := read(t, r, "acme/handbook.wiki")
	if err != nil || d.Title != "handbook.wiki" || !strings.Contains(d.Text, "## Home.md\n\nWelcome") || !strings.Contains(d.Text, "## Guide.md") || strings.Contains(d.Text, "img/") {
		t.Fatalf("doc = %+v, %v; want the wiki's own pages", d, err)
	}
	if r.calls[0] != "default acme/handbook.wiki" {
		t.Errorf("calls = %q: the wiki is the repository named handbook.wiki", r.calls)
	}
	d, err = read(t, r, "acme/handbook.wiki:Home.md")
	if err != nil || d.Text != "Welcome" {
		t.Errorf("one page = %+v, %v", d, err)
	}
}

func TestGitMissingAndUnreadable(t *testing.T) {
	t.Parallel()
	r := newRepo(map[string]string{"a.md": "x", "docs/readme.png": "x"})
	for _, addr := range []string{"acme/h:nope.md", "acme/h:docs/nope.md", "acme/h:docs/readme.png/x"} {
		if _, err := read(t, r, addr); err == nil || !strings.Contains(err.Error(), "Check the path and the branch name") {
			t.Errorf("%s: error %v; want a plain one that says what to check", addr, err)
		}
	}
	if _, err := read(t, r, "acme/h:docs"); err == nil || !strings.Contains(err.Error(), "no Markdown or text files") {
		t.Errorf("a folder with no text: %v", err)
	}
	// A list cut short: the file is tried anyway, and a missing one is still missing.
	r.cut = true
	if d, err := read(t, r, "acme/h:a.md"); err != nil || d.Text != "x" {
		t.Errorf("file with a cut list = %+v, %v", d, err)
	}
	if _, err := read(t, r, "acme/h:b.md"); err == nil {
		t.Error("a missing file with a cut list was read")
	}
	r.cut = false
	r.failRead = "a.md"
	_, err := read(t, r, "acme/h:a.md")
	if err == nil || !strings.Contains(err.Error(), "the host said no") || !strings.Contains(err.Error(), "a.md") {
		t.Errorf("a failed read: %v", err)
	}
	r.files["bin.md"] = "a\x00b"
	if _, err := read(t, r, "acme/h:bin.md"); !errors.Is(err, sources.ErrNotText) {
		t.Errorf("a file that isn't text: %v", err)
	}
}

func TestGitBadAddressesMakeNoCall(t *testing.T) {
	t.Parallel()
	r := newRepo(map[string]string{"a.md": "x"})
	g := &sources.Git{Reader: r}
	for _, a := range []string{
		"", "   ", "handbook", "acme/handbook", "acme/handbook:", "acme:a.md", "/handbook:a.md", "acme//h:a.md", "a/b/c:a.md",
		"acme/h:/a.md", "acme/h:../a.md", "acme/h:a/../b.md", "acme/h:a//b.md", "acme/h:a\\b.md", "acme/h:a\nb.md",
		"acme/h:a.md@", "acme/h:a.md@-x", "acme/h:a.md@a..b", "acme/h:a.md@a b", "acme/h:a.md@a:b", "acme/h:a.md@x/",
		"acme/h x:a.md", "acme/..:a.md", "https://example.com/a.md", strings.Repeat("a", 1001),
	} {
		err := g.Check(a)
		if err == nil {
			t.Errorf("Check(%q) accepted it", a)
			continue
		}
		if len(strings.Fields(err.Error())) < 4 {
			t.Errorf("Check(%q) = %q: say what a good address looks like", a, err)
		}
		if _, err := sources.Fetch(context.Background(), g, a); err == nil {
			t.Errorf("Fetch(%q) read it", a)
		}
	}
	if len(r.calls) != 0 {
		t.Errorf("bad addresses made calls: %q", r.calls)
	}
	for _, a := range []string{"acme/h:a.md", "acme/h:docs/", "acme/h:a.md@feature/x", "Acme/h.wiki", "acme/h.wiki:Home.md", "a-b/c_d.e:x/y z.md"} {
		if err := g.Check(a); err != nil {
			t.Errorf("Check(%q) = %v", a, err)
		}
	}
}

func TestGitWithoutAReaderSaysSo(t *testing.T) {
	t.Parallel()
	if _, err := sources.Fetch(context.Background(), &sources.Git{}, "acme/h:a.md"); err == nil || !strings.Contains(err.Error(), "connect a code host") {
		t.Errorf("error = %v", err)
	}
}

func TestGitRegistered(t *testing.T) {
	t.Parallel()
	src, ok := sources.Default.Lookup("git")
	if !ok {
		t.Fatal("the git source isn't registered")
	}
	if err := src.Spec().Check(); err != nil {
		t.Fatal(err)
	}
	if src.Changes() != sources.ChangesEvent || src.Spec().Docs != "docs/doc-sources/git.md" {
		t.Errorf("Changes() = %q, Spec %+v", src.Changes(), src.Spec())
	}
}

// httpRepo is a code host reader whose one read goes to the fake service
// through the shared client, as a code host's client does: the kit's
// checks (private addresses, give-up time, rate limits, outages, nothing
// leaked in an error) then apply to what the source does with its errors.
// The branch head is the one request; it keeps the answer for the file.
type httpRepo struct {
	c    *integration.Client
	url  string
	mu   sync.Mutex
	body []byte
}

func (h *httpRepo) DefaultBranch(context.Context, string, string) (string, error) { return "main", nil }

func (h *httpRepo) BranchHead(ctx context.Context, _, _, _ string) (string, error) {
	resp, err := h.c.Do(ctx, integration.Request{URL: h.url})
	if err != nil {
		return "", err
	}
	if resp.Status < 200 || resp.Status > 299 {
		return "", fmt.Errorf("the code host answered with status %d", resp.Status)
	}
	h.mu.Lock()
	h.body = resp.Body
	h.mu.Unlock()
	return sources.VersionOf(string(resp.Body))[:40], nil // a commit that changes with the text
}

func (h *httpRepo) TreePaths(context.Context, string, string, string) ([]string, bool, error) {
	return []string{"docs", "docs/rules.md"}, true, nil
}

func (h *httpRepo) ReadFile(context.Context, string, string, string, string) ([]byte, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.body, true, nil
}

func TestGitConformance(t *testing.T) {
	t.Parallel()
	sourcetest.Run(t, sourcetest.Fixture{
		Bad: []string{"", "handbook", "acme/handbook", "acme/h:../a.md", "https://example.com/a.md"},
		New: func(t *testing.T, f *integrationtest.Fake) sourcetest.Setup {
			return sourcetest.Setup{
				Source:  &sources.Git{Reader: &httpRepo{c: f.Client, url: f.URL + "/head?m=" + f.Marker}},
				Address: "acme/handbook:docs/rules.md",
				Render: func(text string) (string, []byte) {
					return "text/plain; charset=utf-8", []byte(text)
				},
			}
		},
	})
}

// idRepo is repo with repositories by ID: byID's names are the names now.
type idRepo struct {
	*repo
	byID  map[string]sources.GitRepo
	named []string // the names asked for by name
}

func (r *idRepo) RepoNamed(_ context.Context, owner, name string) (sources.GitRepo, error) {
	r.note("named " + owner + "/" + name)
	r.named = append(r.named, owner+"/"+name)
	for _, g := range r.byID {
		if strings.EqualFold(g.Owner+"/"+g.Name, owner+"/"+name) {
			return g, nil
		}
	}
	return sources.GitRepo{}, errors.New("no such repository")
}

func (r *idRepo) RepoWithID(_ context.Context, id string) (sources.GitRepo, error) {
	r.note("id " + id)
	g, ok := r.byID[id]
	if !ok {
		return sources.GitRepo{}, errors.New("no such repository")
	}
	return g, nil
}

// The first read finds the repository by the address's name and says
// which it is; a read by its ID reads it under its name now (renamed),
// never the repository that took the old name,
// and never asks by name; a wiki is its repository's.
func TestGitReadByID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handbook := sources.GitRepo{ID: "42", OwnerID: "7", Owner: "acme", Name: "handbook"}
	r := &idRepo{repo: newRepo(map[string]string{"docs/rules.md": "Be kind.\n"}), byID: map[string]sources.GitRepo{"42": handbook}}
	g := &sources.Git{Reader: r}
	d, got, err := g.ReadByID(ctx, "acme/handbook:docs/rules.md", sources.GitWant{})
	if err != nil || got != handbook || d.Text != "Be kind.\n" {
		t.Fatalf("first read: %+v, %+v, %v; want the repository found by name", d, got, err)
	}

	// Renamed, and another repository took the old name.
	r.byID["42"] = sources.GitRepo{ID: "42", OwnerID: "7", Owner: "acme", Name: "guides"}
	r.byID["43"] = sources.GitRepo{ID: "43", OwnerID: "8", Owner: "acme", Name: "handbook", DefaultBranch: "dev"}
	r.calls, r.named = nil, nil
	_, got, err = g.ReadByID(ctx, "acme/handbook:docs/rules.md", sources.GitWant{ID: "42", OwnerID: "7"})
	if err != nil || got.ID != "42" || got.Name != "guides" {
		t.Fatalf("after a rename: %+v, %v; want the same repository", got, err)
	}
	if calls := strings.Join(r.calls, ","); !strings.HasPrefix(calls, "id 42,default acme/guides,") || len(r.named) != 0 {
		t.Errorf("calls = %q (by name %v): want it read by its ID, under its name now", calls, r.named)
	}

	// The default branch the lookup gave is used, not asked for again.
	r.calls = nil
	if _, got, err := g.ReadByID(ctx, "acme/handbook:docs/rules.md", sources.GitWant{ID: "43", OwnerID: "8"}); err != nil || got.ID != "43" || strings.Join(r.calls, ",") != "id 43,head dev,tree d00d,read d00d docs/rules.md" {
		t.Fatalf("known default branch: %+v, %v, calls %q", got, err, r.calls)
	}

	// A wiki: its repository's ID, read as <name now>.wiki.
	r.calls = nil
	if _, got, err := g.ReadByID(ctx, "acme/handbook.wiki:docs/rules.md", sources.GitWant{ID: "42", OwnerID: "7"}); err != nil || got.ID != "42" || !strings.Contains(strings.Join(r.calls, ","), "default acme/guides.wiki") {
		t.Fatalf("wiki: %+v, %v, calls %q", got, err, r.calls)
	}

	// Gone, or an answer for another ID: nothing read, and it says so.
	r.byID["44"] = sources.GitRepo{ID: "45", Owner: "acme", Name: "x"}
	for _, id := range []string{"99", "44"} {
		r.calls = nil
		if _, got, err := g.ReadByID(ctx, "acme/handbook:docs/rules.md", sources.GitWant{ID: id, OwnerID: "7"}); err == nil || got.ID != "" || len(r.calls) != 1 {
			t.Errorf("id %s: %+v, %v, calls %q; want an error and no read", id, got, err, r.calls)
		}
	}
}

// A first read for a level's organization reads only a repository that
// organization owns: one the code host answers for another owner (moved
// there, the code host following the move) is refused with nothing read
// and no repository returned; the organization's own is read whatever the
// case of its name.
func TestGitReadByIDOrganization(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	moved := &idRepo{repo: newRepo(map[string]string{"docs/rules.md": "Theirs.\n"}), byID: map[string]sources.GitRepo{
		"42": {ID: "42", OwnerID: "9", Owner: "other-org", Name: "handbook"},
	}}
	// The code host answers acme/handbook with other-org/handbook.
	g := &sources.Git{Reader: movedRepo{moved}}
	d, got, err := g.ReadByID(ctx, "acme/handbook:docs/rules.md", sources.GitWant{Org: "acme"})
	if err == nil || !strings.Contains(err.Error(), "another organization") || got != (sources.GitRepo{}) || d.Text != "" {
		t.Fatalf("moved to another organization: %+v, %+v, %v; want it refused", d, got, err)
	}
	if calls := strings.Join(moved.calls, ","); calls != "named acme/handbook" {
		t.Errorf("calls = %q: want only the lookup, no file read", calls)
	}
	// The server level (org "") may name any repository.
	if _, got, err := g.ReadByID(ctx, "acme/handbook:docs/rules.md", sources.GitWant{}); err != nil || got.ID != "42" {
		t.Fatalf("server level: %+v, %v", got, err)
	}

	own := &idRepo{repo: newRepo(map[string]string{"docs/rules.md": "Ours.\n"}), byID: map[string]sources.GitRepo{
		"42": {ID: "42", OwnerID: "7", Owner: "Acme", Name: "handbook"},
	}}
	if d, got, err := (&sources.Git{Reader: own}).ReadByID(ctx, "acme/handbook:docs/rules.md", sources.GitWant{Org: "acme"}); err != nil || got.ID != "42" || d.Text != "Ours.\n" {
		t.Fatalf("its own organization: %+v, %+v, %v", d, got, err)
	}
	// A reader that can't tell the owner reads nothing for an organization.
	plain := newRepo(map[string]string{"a.md": "x"})
	if _, _, err := (&sources.Git{Reader: plain}).ReadByID(ctx, "acme/handbook:a.md", sources.GitWant{Org: "acme"}); err == nil || len(plain.calls) != 0 {
		t.Fatalf("no owner known: %v, calls %q; want it refused with no read", err, plain.calls)
	}
}

// Every read by ID checks the owner before reading a file: a repository
// whose owner ID isn't the saved one (moved to another organization), one
// the code host answers with no owner, one it can't answer for, and a
// want with no saved owner are refused with a *GitRefusal and nothing
// read (fail closed).
func TestGitReadByIDOwnerCheckedEveryRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := &idRepo{repo: newRepo(map[string]string{"docs/rules.md": "Theirs.\n"}), byID: map[string]sources.GitRepo{
		"42": {ID: "42", OwnerID: "9", Owner: "other-org", Name: "handbook"},
		"43": {ID: "43", Owner: "acme", Name: "guides"},
	}}
	g := &sources.Git{Reader: r}
	for _, c := range []struct {
		name string
		want sources.GitWant
		says []string
		ask  string
	}{
		{"moved, repository level", sources.GitWant{ID: "42", OwnerID: "7", Org: "acme"}, []string{"moved to another organization", "repository of acme"}, "id 42"},
		{"moved, server level", sources.GitWant{ID: "42", OwnerID: "7"}, []string{"moved to another organization", "remove it"}, "id 42"},
		{"no owner in the answer", sources.GitWant{ID: "43", OwnerID: "7"}, []string{"couldn't check which organization", "didn't say who owns it"}, "id 43"},
		{"can't be read", sources.GitWant{ID: "99", OwnerID: "7"}, []string{"couldn't check which organization", "next read"}, "id 99"},
		{"no saved owner", sources.GitWant{ID: "42"}, []string{"couldn't check which organization"}, ""},
	} {
		r.calls = nil
		d, got, err := g.ReadByID(ctx, "acme/handbook:docs/rules.md", c.want)
		var refused *sources.GitRefusal
		if !errors.As(err, &refused) || got != (sources.GitRepo{}) || d.Text != "" {
			t.Errorf("%s: %+v, %+v, %v; want a refusal and nothing read", c.name, d, got, err)
			continue
		}
		for _, w := range c.says {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: %q doesn't say %q", c.name, err, w)
			}
		}
		if calls := strings.Join(r.calls, ","); calls != c.ask {
			t.Errorf("%s: calls %q, want %q (no file read)", c.name, calls, c.ask)
		}
	}
	// The owner it was added for: read.
	r.byID["42"] = sources.GitRepo{ID: "42", OwnerID: "7", Owner: "acme", Name: "handbook"}
	if d, _, err := g.ReadByID(ctx, "acme/handbook:docs/rules.md", sources.GitWant{ID: "42", OwnerID: "7", Org: "acme"}); err != nil || d.Text != "Theirs.\n" {
		t.Fatalf("same owner: %+v, %v", d, err)
	}
}

// movedRepo answers every name with the repository it holds, as a code
// host following a transfer does.
type movedRepo struct{ *idRepo }

func (m movedRepo) RepoNamed(_ context.Context, owner, name string) (sources.GitRepo, error) {
	m.note("named " + owner + "/" + name)
	for _, g := range m.byID {
		return g, nil
	}
	return sources.GitRepo{}, errors.New("no such repository")
}

// A reader that can't name repositories by ID reads a new reference by
// its name (with no repository to keep), and refuses one with a saved ID
// rather than reading whatever has the name now (fail closed).
func TestGitReadByIDWithoutIDs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newRepo(map[string]string{"a.md": "x"})
	g := &sources.Git{Reader: r}
	if d, got, err := g.ReadByID(ctx, "acme/handbook:a.md", sources.GitWant{}); err != nil || got != (sources.GitRepo{}) || d.Text != "x" {
		t.Fatalf("by name: %+v, %+v, %v", d, got, err)
	}
	r.calls = nil
	if _, _, err := g.ReadByID(ctx, "acme/handbook:a.md", sources.GitWant{ID: "42", OwnerID: "7"}); err == nil || len(r.calls) != 0 {
		t.Fatalf("with an ID: %v, calls %q; want it refused with no read", err, r.calls)
	}
	if _, _, err := (&sources.Git{}).ReadByID(ctx, "acme/handbook:a.md", sources.GitWant{}); err == nil || !strings.Contains(err.Error(), "connect a code host") {
		t.Fatalf("no reader: %v", err)
	}
}

// GitPlace names the repository and branch an address reads, the wiki as
// its own repository's, and refuses what Check refuses.
func TestGitPlace(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		address, repo, branch string
		wiki                  bool
	}{
		{"acme/handbook:docs/rules.md", "acme/handbook", "", false},
		{"acme/handbook:docs@release/2", "acme/handbook", "release/2", false},
		{"acme/handbook.wiki", "acme/handbook", "", true},
		{"acme/handbook.wiki:Home", "acme/handbook", "", true},
	} {
		repo, branch, wiki, err := sources.GitPlace(c.address)
		if err != nil || repo != c.repo || branch != c.branch || wiki != c.wiki {
			t.Errorf("GitPlace(%q) = %q, %q, %v, %v; want %q, %q, %v", c.address, repo, branch, wiki, err, c.repo, c.branch, c.wiki)
		}
	}
	if _, _, _, err := sources.GitPlace("acme/handbook"); err == nil {
		t.Error("GitPlace of an address with no path: no error")
	}
}

// readSkill reads address as the skill named debugging through r.
func readSkill(r sources.GitReader, address string, want sources.GitWant) (sources.Doc, sources.GitRepo, error) {
	want.Skill = "debugging"
	return (&sources.Git{Reader: r}).ReadByID(context.Background(), address, want)
}

// A skill is read as a folder: every file in it, its subfolders' too, kept
// exactly as they are (not turned into Markdown), versioned by the commit
// and titled by the skill's name; nothing outside the folder is read.
func TestGitSkillFolder(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"skills/debugging/SKILL.md":         "---\nname: debugging\n---\nFind the cause first.  \n",
		"skills/debugging/scripts/check.sh": "#!/bin/sh\necho ok\n",
		"skills/debugging/notes/more.md":    "More.",
		"skills/other/SKILL.md":             "Other.",
		"README.md":                         "Top.",
	}
	r := newRepo(files)
	d, got, err := readSkill(r, "acme/skills:skills/debugging", sources.GitWant{})
	if err != nil || got != (sources.GitRepo{}) || d.Version != "c0ffee" || d.Title != "debugging" {
		t.Fatalf("skill: %+v, %+v, %v", d, got, err)
	}
	kept, err := sources.DecodeSkill(d.Text)
	if err != nil {
		t.Fatal(err)
	}
	want := []sources.SkillFile{
		{Path: "SKILL.md", Text: files["skills/debugging/SKILL.md"]},
		{Path: "notes/more.md", Text: "More."},
		{Path: "scripts/check.sh", Text: files["skills/debugging/scripts/check.sh"]},
	}
	if fmt.Sprint(kept) != fmt.Sprint(want) {
		t.Errorf("files kept %q, want %q", kept, want)
	}
	if calls := strings.Join(r.calls, ","); strings.Contains(calls, "other") || strings.Contains(calls, "README") {
		t.Errorf("calls = %q: read outside the folder", calls)
	}
}

// Each refusal of a skill folder says why in plain words, in the design's
// wording for a binary: no SKILL.md at its top, a file rather than a
// folder, more than 50 files or a list cut short (no file read), a binary
// file, more than 2 MB.
func TestGitSkillRefusals(t *testing.T) {
	t.Parallel()
	many := map[string]string{"s/SKILL.md": "x"}
	for i := range sources.MaxSkillFiles {
		many[fmt.Sprintf("s/f%02d.md", i)] = "x"
	}
	for _, c := range []struct {
		name    string
		files   map[string]string
		address string
		cut     bool
		want    string
		noReads bool
	}{
		{"binary", map[string]string{"s/SKILL.md": "x", "s/assets/logo.png": "\x89PNG\x00"}, "acme/skills:s", false,
			"debugging has a binary file, assets/logo.png; skills here hold text only", false},
		{"no SKILL.md at its top", map[string]string{"s/sub/SKILL.md": "x", "s/a.md": "y"}, "acme/skills:s", false,
			`debugging has no SKILL.md at the top of its folder "s"`, true},
		{"a file", map[string]string{"s/SKILL.md": "x"}, "acme/skills:s/SKILL.md", false, "debugging isn't a folder", true},
		{"missing", map[string]string{"s/SKILL.md": "x"}, "acme/skills:t", false, "debugging isn't a folder", true},
		{"51 files", many, "acme/skills:s", false, "debugging has 51 files; skills here hold at most 50.", true},
		{"cut list", map[string]string{"s/SKILL.md": "x"}, "acme/skills:s", true, "too many files in acme/skills on the branch trunk", true},
		{"over 2 MB", map[string]string{"s/SKILL.md": strings.Repeat("a", sources.MaxSkillBytes), "s/z.md": "b"}, "acme/skills:s", false,
			"debugging holds more than 2 MB; skills here hold at most 2 MB.", false},
	} {
		r := newRepo(c.files)
		r.cut = c.cut
		d, _, err := readSkill(r, c.address, sources.GitWant{})
		if err == nil || !strings.Contains(err.Error(), c.want) || d.Text != "" {
			t.Errorf("%s: %v; want %q", c.name, err, c.want)
		}
		if c.noReads && strings.Contains(strings.Join(r.calls, ","), "read ") {
			t.Errorf("%s: read files %q; want none", c.name, r.calls)
		}
	}
	// 50 files are allowed.
	delete(many, "s/f49.md")
	if _, _, err := readSkill(newRepo(many), "acme/skills:s", sources.GitWant{}); err != nil {
		t.Errorf("50 files: %v", err)
	}
}

// Skills may come from any public repository: a first read for a level's
// organization reads another organization's public skill, but not its
// private one, and not a document of another organization. Once read, it
// is read while it stays public; private now, it is refused with a
// *GitRefusal ("it's private now"), nothing read, no fallback.
func TestGitSkillPublicOtherOrganization(t *testing.T) {
	t.Parallel()
	pub := sources.GitRepo{ID: "50", OwnerID: "9", Owner: "fabrikam", Name: "skills", Public: true}
	r := &idRepo{repo: newRepo(map[string]string{"s/SKILL.md": "Theirs."}), byID: map[string]sources.GitRepo{"50": pub}}
	d, got, err := readSkill(r, "fabrikam/skills:s", sources.GitWant{Org: "acme"})
	if err != nil || got != pub || !strings.Contains(d.Text, "Theirs.") {
		t.Fatalf("public skill of another organization: %+v, %+v, %v", d, got, err)
	}
	if _, _, err := (&sources.Git{Reader: r}).ReadByID(context.Background(), "fabrikam/skills:s/SKILL.md", sources.GitWant{Org: "acme"}); err == nil || !strings.Contains(err.Error(), "another organization") {
		t.Fatalf("a document of another organization: %v; want it refused", err)
	}
	priv := pub
	priv.Public = false
	r.byID["50"] = priv
	r.calls = nil
	if _, got, err := readSkill(r, "fabrikam/skills:s", sources.GitWant{Org: "acme"}); err == nil || !strings.Contains(err.Error(), "isn't public") || got != (sources.GitRepo{}) || len(r.calls) != 1 {
		t.Fatalf("private skill of another organization: %+v, %v, calls %q; want it refused with no read", got, err, r.calls)
	}

	// Saved as another organization's: read while public, stopped once private.
	saved := sources.GitWant{ID: "50", OwnerID: "9", Org: "acme", Foreign: true}
	r.calls = nil
	d, _, err = readSkill(r, "fabrikam/skills:s", saved)
	var refused *sources.GitRefusal
	if !errors.As(err, &refused) || !strings.HasPrefix(err.Error(), "it's private now.") || d.Text != "" || strings.Join(r.calls, ",") != "id 50" {
		t.Fatalf("private now: %+v, %v, calls %q; want a refusal and nothing read", d, err, r.calls)
	}
	r.byID["50"] = pub
	if d, _, err := readSkill(r, "fabrikam/skills:s", saved); err != nil || !strings.Contains(d.Text, "Theirs.") {
		t.Fatalf("public again: %+v, %v", d, err)
	}
}
