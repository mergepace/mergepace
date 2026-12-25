package hostsource

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// mainFiles is the main host's files: everything it answers says so.
type mainFiles struct{}

func (mainFiles) DefaultHead(_ context.Context, owner, name string) (string, string, error) {
	return "main host", owner + "/" + name, nil
}

func (mainFiles) ReadFile(context.Context, string, string, string, string) ([]byte, bool, error) {
	return []byte("main host"), true, nil
}

func (mainFiles) DirList(context.Context, string, string, string, string) ([]string, []string, bool, error) {
	return []string{"main host"}, nil, true, nil
}

// treeForge is forge with a tree.
type treeForge struct {
	*forge
	paths    []string
	complete bool
}

func (f treeForge) TreePaths(context.Context, string, string, string) ([]string, bool, error) {
	return f.paths, f.complete, nil
}

func TestIdent(t *testing.T) {
	t.Parallel()
	s, f, _ := newForge(t)
	ctx := context.Background()
	host, id, err := s.Of("forge.example:acme/apps:web").Ident(ctx)
	if host != "forge.example" || id != "r-1" || err != nil {
		t.Errorf("%s, %s, %v", host, id, err)
	}
	if len(f.asked) != 0 {
		t.Errorf("the host was asked: %q", f.asked)
	}
	for repo, want := range map[string]error{"forge.example:acme/unpicked": ErrNotConnected, "gone.example:acme/web": errNotListed} {
		if host, id, err := s.Of(repo).Ident(ctx); host != "" || id != "" || !errors.Is(err, want) {
			t.Errorf("%s: %s, %s, %v; want %v", repo, host, id, err, want)
		}
	}
}

// Whose a repository is comes from its connection; the host isn't asked.
func TestOwner(t *testing.T) {
	t.Parallel()
	s, f, _ := newForge(t)
	ctx := context.Background()
	if host, owner, id, err := s.Of("forge.example:acme/apps:web").Owner(ctx); host != "forge.example" || owner != "4" || id != "r-1" || err != nil {
		t.Errorf("%s, %s, %s, %v", host, owner, id, err)
	}
	if len(f.asked) != 0 {
		t.Errorf("the host was asked: %q", f.asked)
	}
	for repo, want := range map[string]error{"forge.example:acme/unpicked": ErrNotConnected, "gone.example:acme/web": errNotListed, "forge.example:other/web": errNoOwner} {
		if _, owner, _, err := s.Of(repo).Owner(ctx); owner != "" || !errors.Is(err, want) {
			t.Errorf("%s: %s, %v; want %v", repo, owner, err, want)
		}
	}
}

// Each repository's files come from its own host.
func TestFilesFromTheirOwnHost(t *testing.T) {
	t.Parallel()
	s, f, _ := newForge(t)
	tree := &treeForge{forge: f, complete: true, paths: []string{"README.md", "docs", "docs/a.md", "docs/deep", "docs/deep/b.md", "docsy.md"}}
	s.Hosts["forge.example"] = tree
	files, ctx := Files{Main: mainFiles{}, Sources: s}, context.Background()

	if b, head, err := files.DefaultHead(ctx, "acme", "web"); b != "main host" || head != "acme/web" || err != nil {
		t.Errorf("the main host's: %s, %s, %v", b, head, err)
	}
	if b, _, _ := files.ReadFile(ctx, "acme", "web", "main", "x.yml"); string(b) != "main host" {
		t.Errorf("the main host's file: %s", b)
	}
	if got, _, _, _ := files.DirList(ctx, "acme", "web", "main", ""); !slices.Equal(got, []string{"main host"}) {
		t.Errorf("the main host's folder: %q", got)
	}

	const owner, name = "forge.example:acme", "apps:web"
	if b, head, err := files.DefaultHead(ctx, owner, name); b != "main" || head != "acme/apps|web|main" || err != nil {
		t.Errorf("default head: %s, %s, %v", b, head, err)
	}
	if b, _, err := files.ReadFile(ctx, owner, name, "c1", "x.yml"); string(b) != "acme/apps|web|c1|x.yml" || err != nil {
		t.Errorf("file: %s, %v", b, err)
	}
	for dir, want := range map[string][2][]string{
		"":      {{"README.md", "docsy.md"}, {"docs"}},
		"docs/": {{"a.md"}, {"deep"}},
		"none":  {},
	} {
		in, dirs, found, err := files.DirList(ctx, owner, name, "c1", dir)
		if err != nil || !slices.Equal(in, want[0]) || !slices.Equal(dirs, want[1]) || found != (want[0] != nil) {
			t.Errorf("%q: files %q, folders %q, found %v, %v", dir, in, dirs, found, err)
		}
	}
	tree.complete = false
	if _, _, _, err := files.DirList(ctx, owner, name, "c1", "docs"); err == nil {
		t.Error("a folder was listed from a list cut short")
	}
}
