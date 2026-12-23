package match

import (
	"fmt"
	"strings"
	"testing"
)

var equivPatterns = []string{
	"", "*", "**", "**/**", "a", "a/b", "a/*", "a/**", "**/a", "**/*.go", "**/docs/**/*.py",
	"*/b/*", "a/**/b", "a/**/**/b", "**/a/**/b/**", "a?c", "[ab]*", "[!a]*", "[a-", "a\\*b", "a]b",
	"**/.*", "**/.*/**", "*.go", "a*", "a*/b", "*]", "]*", "*a*", "***", "**a", "a**", "*\\", "x/", "/x", "a//b", "migrations/**", "**/docs/_config.yml", "a\\",
	"Migrations/**", "ç/**", "**/Σ*",
	strings.Repeat("**/", 40) + "zz", strings.Repeat("*/**/", 30) + "zz", strings.Repeat("a/", 70) + "b",
}

var equivPaths = []string{
	"", "a", "b", "abc", "a/b", "a/b/c", "a/x/y/b", "a/b/b", "x", "x/", "/x", "a//b", "a/", "/",
	"docs/conf.py", "web/docs/x/y.py", "docs/.github/x", ".env", "a/.hidden/b", "a*b", "a]b", "a\\",
	"migrations", "migrations/0001.sql", "backend/migrations/x.sql", "Migrations/x", "ç/x", "Σa", "q/σa",
	strings.Repeat("a/", 60) + "b", strings.Repeat("a/", 70) + "b", "[ab]x", "ax", "cx",
}

// TestCompiledMatchesGlob checks the compiled matcher against the original
// memoized matcher on every pattern × path of a table.
func TestCompiledMatchesGlob(t *testing.T) {
	t.Parallel()
	for _, pat := range equivPatterns {
		m := Compile(pat)
		for _, p := range equivPaths {
			if got, want := m.Match(p), glob(pat, p, false); got != want {
				t.Errorf("Compile(%q).Match(%q) = %v, glob says %v", pat, p, got, want)
			}
			if got, want := Glob(pat, p), glob(pat, p, false); got != want {
				t.Errorf("Glob(%q, %q) = %v, glob says %v", pat, p, got, want)
			}
		}
	}
	s := CompileSet(equivPatterns[:12])
	for _, p := range equivPaths {
		want := false
		for _, pat := range equivPatterns[:12] {
			want = want || glob(pat, p, false)
		}
		if got := s.Any(p); got != want {
			t.Errorf("Set.Any(%q) = %v, want %v", p, got, want)
		}
	}
}

func FuzzCompiledMatchesGlob(f *testing.F) {
	for i, pat := range equivPatterns {
		f.Add(pat, equivPaths[i%len(equivPaths)])
	}
	f.Fuzz(func(t *testing.T, pat, p string) {
		if got, want := Compile(pat).Match(p), glob(pat, p, false); got != want {
			t.Errorf("Compile(%q).Match(%q) = %v, glob says %v", pat, p, got, want)
		}
	})
}

// Not parallel: AllocsPerRun refuses to run in a parallel test.
func TestCompiledMatchDoesNotAllocate(t *testing.T) {
	m := Compile("**/docs/**/*.py")
	if n := testing.AllocsPerRun(100, func() { m.Match("web/docs/a/b/conf.py") }); n != 0 {
		t.Errorf("Match allocates %v times, want 0", n)
	}
}

func BenchmarkGlob(b *testing.B) {
	pats, paths := benchInput()
	b.ReportAllocs()
	for b.Loop() {
		for _, p := range paths {
			for _, pat := range pats {
				glob(pat, p, false)
			}
		}
	}
}

func BenchmarkSetAny(b *testing.B) {
	pats, paths := benchInput()
	b.ReportAllocs()
	for b.Loop() {
		s := CompileSet(pats)
		for _, p := range paths {
			s.Any(p)
		}
	}
}

func benchInput() (pats, paths []string) {
	pats = []string{"go.mod", "go.sum", "**/*.pb.go", "migrations/**", "**/docs/**/*.py",
		"**/.*", "**/.*/**", ".github/**", "internal/store/migrations/**", "**/Dockerfile"}
	for i := range 2000 {
		paths = append(paths, fmt.Sprintf("internal/pkg%d/sub/file%d.go", i%50, i))
	}
	return pats, paths
}
