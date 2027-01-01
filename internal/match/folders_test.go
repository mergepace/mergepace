package match

import (
	"slices"
	"testing"
)

// A folder in a list covers the folder and everything in it, however it is
// typed (#1770). Glob reads the same text as written.
func TestCoversReadsAFolderAsEverythingInIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		pattern, file string
		want          bool
	}{
		{"internal/ledger", "internal/ledger/post.go", true},
		{"internal/ledger", "internal/ledger/deep/post.go", true},
		{"internal/ledger/", "internal/ledger/post.go", true},
		{"./internal/ledger/**", "internal/ledger/post.go", true},
		{"/internal/ledger/**", "internal/ledger/post.go", true},
		{"/internal/ledger", "internal/ledger/post.go", true},
		{"internal//ledger", "internal/ledger/post.go", true},
		{`internal\ledger\**`, "internal/ledger/post.go", true},
		{`internal\ledger`, "internal/ledger/post.go", true},
		{"internal/ledger/**", "internal/ledger/post.go", true},
		{"packages/*/ledger", "packages/a/ledger/post.go", true},
		{"**/ledger", "packages/a/ledger/post.go", true},
		{"app/[slug]", "app/[slug]/page.tsx", true},
		{"docs.v2", "docs.v2/a.md", true},
		{".github", ".github/workflows/ci.yml", true},
		{"go.mod", "go.mod", true},
		{"/", "a/b.go", true},
		{".", "a.go", true},

		{"internal/ledger", "internal/ledgers/post.go", false},
		{"internal/ledger", "internal/ledger.go", false},
		{"ledger", "internal/ledger/post.go", false},
		{"internal/*", "internal/ledger/post.go", false}, // as written: what is right inside
		{"*.go", "x.go/readme", false},
		{"", "a.go", false},
	} {
		if got := Covers(c.pattern, c.file); got != c.want {
			t.Errorf("Covers(%q, %q) = %v, want %v", c.pattern, c.file, got, c.want)
		}
		if got := CompileFolders([]string{c.pattern}).Any(c.file); got != c.want {
			t.Errorf("CompileFolders(%q).Any(%q) = %v, want %v", c.pattern, c.file, got, c.want)
		}
	}
	if Glob("internal/ledger", "internal/ledger/post.go") {
		t.Error("Glob reads a folder's name as everything in it: lists where more files is looser use it")
	}
	// Whatever Glob matches, Covers does too.
	for _, p := range []string{"**/*.go", "a/**", "a/*", "a/b.go", "**", "[a-c]/b.go"} {
		if Glob(p, "a/b.go") && !Covers(p, "a/b.go") {
			t.Errorf("%q: Glob matches a/b.go and Covers doesn't", p)
		}
	}
	// Past the allocation-free matcher's longest pattern too.
	long := "d"
	for range maxFast + 1 {
		long += "/d"
	}
	if !Covers(long, long+"/x.go") || Covers(long, long+"x.go") {
		t.Error("a very deep folder isn't read as everything in it")
	}
}

// What is saved for folders typed in the app says what it covers.
func TestFolderPatterns(t *testing.T) {
	t.Parallel()
	in := []string{"internal/ledger", "internal/ledger/", "./internal/pay/**", "/web", "docs.v2/", "go.mod", "**/*.sql", "app/[slug]", "app/[...rest]/", "src/*", "app/[id].tsx", "/"}
	want := []string{"internal/ledger/**", "internal/pay/**", "web/**", "docs.v2/**", "go.mod", "**/*.sql", "app/[slug]/**", "app/[...rest]/**", "src/*", "app/[id].tsx", "**"}
	if got := FolderPatterns(in); !slices.Equal(got, want) {
		t.Errorf("FolderPatterns:\n got %q\nwant %q", got, want)
	}
}

func TestHolds(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		wide, narrow string
		want         bool
	}{
		{"src/**", "src/", true}, {"src/", "src/**", true}, {"src", "./src/**", true}, {"src/**", "src/a/b.go", true}, {"src/**", "src/*.go", true},
		{"**", "a/b.go", true}, {"app/[slug]/**", "app/[slug]/page.tsx", true},
		{"src/a/**", "src/**", false}, {"src/**", "srcs/a.go", false}, {"*.go", "a.go", false}, {"src/*", "src/a/b.go", false}, {"", "a", false}, {"**", "", false},
	} {
		if got := Holds(c.wide, c.narrow); got != c.want {
			t.Errorf("Holds(%q, %q) = %v, want %v", c.wide, c.narrow, got, c.want)
		}
	}
}
