package match

import (
	"path"
	"slices"
	"sort"
	"strings"
)

// MaxOwnFound is the most entries kept in each found list from what a
// repository has (its dependency files, CODEOWNERS, .gitattributes …).
const MaxOwnFound = 200

// MaxFound is the most entries in each found list: MaxOwnFound plus the
// docs-code patterns every repository gets (DocsCodeAnywhere), which never
// take the place of one of the repository's own (#1858).
const MaxFound = MaxOwnFound + len(DocsCode)

// Entry is one found pattern and where it came from ("package.json",
// "CODEOWNERS", ".gitattributes"): the file that led to it.
type Entry struct {
	Pattern string `json:"pattern"`
	From    string `json:"from"`
}

// Input is everything Find reads: the default branch's file paths (files only,
// slash-separated, no leading slash) and the text of the root .gitattributes
// and of CODEOWNERS (empty when the file is missing). Nothing else is read.
type Input struct {
	Tree          []string
	GitAttributes string
	Codeowners    string
}

// Found is the result: at most MaxOwnFound entries per list from the
// repository's own files, the ones closest to the repository root kept, and
// how many more there were; the risky list also has the docs-code patterns. The lists are only
// ever added to the lists in force, so finding can only make rules stricter.
type Found struct {
	Risky         []Entry `json:"risky"`
	Generated     []Entry `json:"generated"`
	MoreRisky     int     `json:"more_risky"`
	MoreGenerated int     `json:"more_generated"`
}

// ecosystem is one small rule: a marker file name and what its folder gets.
// Patterns are relative to the marker's folder. Adding a language is adding one
// value to ecosystems.
type ecosystem struct {
	name      string
	marker    func(base string) bool
	risky     []string
	generated []string
}

func names(n ...string) func(string) bool {
	return func(b string) bool {
		for _, x := range n {
			if b == x {
				return true
			}
		}
		return false
	}
}

var ecosystems = []ecosystem{
	{"go", names("go.mod"),
		[]string{"go.mod", "go.sum", "go.work", "go.work.sum"},
		[]string{"**/*.pb.go", "**/*_generated.go"}},
	{"js", names("package.json"),
		[]string{"package.json", "package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "pnpm-lock.yaml", "bun.lock", "bun.lockb",
			"prisma/migrations/**", "prisma/schema.prisma", "schema.prisma"},
		[]string{"dist/**", "build/**", "**/__generated__/**", "**/*.min.js"}},
	{"python", func(b string) bool {
		return b == "pyproject.toml" || b == "setup.py" || b == "Pipfile" || (strings.HasPrefix(b, "requirements") && strings.HasSuffix(b, ".txt"))
	},
		[]string{"pyproject.toml", "setup.py", "setup.cfg", "requirements*.txt", "Pipfile", "Pipfile.lock", "poetry.lock", "uv.lock", "alembic/**", "alembic.ini"},
		[]string{"**/*_pb2.py", "**/*_pb2_grpc.py", "**/*_pb2.pyi", "dist/**", "build/**"}},
	{"rust", names("Cargo.toml"),
		[]string{"Cargo.toml", "Cargo.lock", "migrations/**"},
		[]string{"target/**"}},
	{"ruby", names("Gemfile"),
		[]string{"Gemfile", "Gemfile.lock", "db/migrate/**", "db/schema.rb", "db/structure.sql"},
		nil},
	{"java", names("pom.xml", "build.gradle", "build.gradle.kts", "settings.gradle", "settings.gradle.kts"),
		[]string{"pom.xml", "build.gradle", "build.gradle.kts", "settings.gradle", "settings.gradle.kts", "gradle/**", "src/main/resources/db/migration/**"},
		[]string{"target/**", "build/**"}},
	{"dotnet", func(b string) bool { return strings.HasSuffix(b, ".csproj") || strings.HasSuffix(b, ".fsproj") },
		[]string{"*.csproj", "*.fsproj", "packages.lock.json", "Directory.Packages.props", "Migrations/**"},
		[]string{"bin/**", "obj/**"}},
	{"php", names("composer.json"),
		[]string{"composer.json", "composer.lock", "database/migrations/**"},
		[]string{"vendor/**"}},
	{"elixir", names("mix.exs"),
		[]string{"mix.exs", "mix.lock", "priv/repo/migrations/**"},
		[]string{"_build/**", "deps/**"}},
}

// Find works out the extra risky and generated entries for a repository. It is
// pure: no I/O, and odd lines in .gitattributes or CODEOWNERS are ignored,
// never an error. The same input always gives the same output.
func Find(in Input) Found {
	files := map[string]bool{}        // every file path
	dirs := map[string]bool{"": true} // every folder, "" is the root
	inDir := map[string][]string{}    // folder -> base names of the files directly in it
	for _, f := range in.Tree {
		f = strings.Trim(f, "/")
		if f == "" || files[f] {
			continue
		}
		files[f] = true
		d, b := splitPath(f)
		inDir[d] = append(inDir[d], b)
		for ; d != ""; d, _ = splitPath(d) {
			dirs[d] = true
		}
	}

	sorted := make([]string, 0, len(files))
	for f := range files {
		sorted = append(sorted, f)
	}
	sort.Strings(sorted)

	risky, gen := newList(), newList()

	for dir, bases := range inDir {
		for _, eco := range ecosystems {
			marker := ""
			for _, b := range bases {
				if eco.marker(b) && (marker == "" || b < marker) {
					marker = b
				}
			}
			if marker == "" {
				continue
			}
			from := join(dir, marker)
			for _, p := range eco.risky {
				if present(p, dir, sorted, files, dirs, inDir) {
					risky.add(join(dir, p), from)
				}
			}
			for _, p := range eco.generated {
				if present(p, dir, sorted, files, dirs, inDir) {
					gen.add(join(dir, p), from)
				}
			}
		}
	}

	if files[".gitattributes"] {
		risky.add(".gitattributes", ".gitattributes")
	}
	for _, c := range []string{"CODEOWNERS", ".github/CODEOWNERS", "docs/CODEOWNERS"} {
		if files[c] {
			risky.add(c, c)
		}
	}
	for _, p := range generatedAttrs(in.GitAttributes) {
		gen.add(p, ".gitattributes")
	}
	for _, p := range ownedPatterns(in.Codeowners) {
		risky.add(p, "CODEOWNERS")
	}

	// Code under any docs folder, once each and whether or not the
	// repository has one yet: a pull request may add a docs folder, at any
	// depth, or code in one (DocsCode). These are the default risky-files
	// list's own patterns, so under it nothing is added. They are added
	// after the cap, so they never push out one of the repository's own
	// entries, and MoreRisky counts only those.
	docs := DocsCodeAnywhere()
	for _, p := range docs {
		delete(risky.seen, p)
	}
	var f Found
	f.Risky, f.MoreRisky = risky.result()
	f.Generated, f.MoreGenerated = gen.result()
	for _, p := range docs {
		f.Risky = append(f.Risky, Entry{p, "docs"})
	}
	SortEntries(f.Risky)
	return f
}

// present reports whether a marker-relative pattern matches anything under dir,
// so nothing is listed for folders the repository doesn't have.
func present(p, dir string, sorted []string, files, dirs map[string]bool, inDir map[string][]string) bool {
	switch {
	case strings.HasPrefix(p, "**/"):
		for _, f := range under(sorted, dir) {
			if Glob(join(dir, p), f) {
				return true
			}
		}
		return false
	case strings.HasSuffix(p, "/**"):
		return dirs[join(dir, strings.TrimSuffix(p, "/**"))]
	case strings.ContainsAny(p, "*?["):
		d, b := splitPath(join(dir, p))
		for _, x := range inDir[d] {
			if ok, _ := path.Match(b, x); ok {
				return true
			}
		}
		return false
	}
	return files[join(dir, p)]
}

// under returns the files of a sorted list that are inside dir ("" is all).
func under(sorted []string, dir string) []string {
	if dir == "" {
		return sorted
	}
	pre := dir + "/"
	i := sort.SearchStrings(sorted, pre)
	j := i
	for j < len(sorted) && strings.HasPrefix(sorted[j], pre) {
		j++
	}
	return sorted[i:j]
}

func splitPath(p string) (dir, base string) {
	i := strings.LastIndex(p, "/")
	if i < 0 {
		return "", p
	}
	return p[:i], p[i+1:]
}

func join(dir, p string) string {
	if dir == "" {
		return p
	}
	return dir + "/" + p
}

// list collects entries, first source wins, and keeps the shallowest.
type list struct{ seen map[string]Entry }

func newList() *list { return &list{seen: map[string]Entry{}} }

func (l *list) add(pattern, from string) {
	cur, ok := l.seen[pattern]
	if !ok || from < cur.From {
		l.seen[pattern] = Entry{pattern, from}
	}
}

// Depth counts the plain folders before the first wildcard: "**/x" is 0.
// Found lists are ordered by it, shallowest first, then by pattern.
func Depth(p string) int {
	n := 0
	segs := strings.Split(p, "/")
	for _, s := range segs[:len(segs)-1] {
		if strings.ContainsAny(s, "*?[") {
			break
		}
		n++
	}
	return n
}

func (l *list) result() ([]Entry, int) {
	out := make([]Entry, 0, len(l.seen))
	for _, e := range l.seen {
		out = append(out, e)
	}
	SortEntries(out)
	more := 0
	if len(out) > MaxOwnFound {
		more = len(out) - MaxOwnFound
		out = out[:MaxOwnFound]
	}
	return out, more
}

// SortEntries orders es as found lists are: shallowest first (Depth), then
// by pattern. It is the one place that order is defined.
func SortEntries(es []Entry) {
	slices.SortStableFunc(es, func(a, b Entry) int {
		if da, db := Depth(a.Pattern), Depth(b.Pattern); da != db {
			return da - db
		}
		return strings.Compare(a.Pattern, b.Pattern)
	})
}

// generatedAttrs returns the paths a .gitattributes marks linguist-generated
// (set, or =true; not -linguist-generated, !linguist-generated or =false). A
// later line for the same pattern wins. Lines it can't read are skipped.
func generatedAttrs(text string) []string {
	state := map[string]bool{}
	var order []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == '"' || strings.HasPrefix(line, "[attr]") {
			continue
		}
		f := strings.Fields(line)
		set, seen := false, false
		for _, a := range f[1:] {
			switch a {
			case "linguist-generated", "linguist-generated=true":
				set, seen = true, true
			case "-linguist-generated", "!linguist-generated", "linguist-generated=false":
				set, seen = false, true
			}
		}
		if !seen {
			continue
		}
		pats := toGlobs(f[0], false)
		if pats == nil {
			continue
		}
		for _, p := range pats {
			if _, ok := state[p]; !ok {
				order = append(order, p)
			}
			state[p] = set
		}
	}
	var out []string
	for _, p := range order {
		if state[p] {
			out = append(out, p)
		}
	}
	return out
}

// ownedPatterns returns the path patterns of CODEOWNERS lines that name at
// least one owner (@name, @org/team or an email). Catch-all patterns ("*",
// "**", "/") are skipped: they would make every file risky. Anything else odd
// is skipped, never an error.
func ownedPatterns(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if i := strings.Index(line, " #"); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == '!' {
			continue
		}
		f := strings.Fields(line)
		owned := false
		for _, o := range f[1:] {
			if strings.HasPrefix(o, "@") || strings.Contains(o, "@") {
				owned = true
				break
			}
		}
		if !owned {
			continue
		}
		switch f[0] {
		case "*", "**", "/", "/*", "/**", "**/*":
			continue
		}
		out = append(out, toGlobs(f[0], true)...)
	}
	return out
}

// toGlobs turns a gitignore-style pattern into this package's globs, or nil
// when it can't be read. withDir also matches a folder's contents when the
// pattern names a folder without a trailing slash (CODEOWNERS: "docs").
func toGlobs(p string, withDir bool) []string {
	if p == "" || len(p) > 300 || strings.ContainsAny(p, "\\\x00\t") || strings.HasPrefix(p, "!") {
		return nil
	}
	anchored := strings.HasPrefix(p, "/")
	p = strings.TrimPrefix(p, "/")
	dir := strings.HasSuffix(p, "/")
	p = strings.TrimSuffix(p, "/")
	if p == "" {
		return nil
	}
	if !anchored && !strings.Contains(p, "/") {
		p = "**/" + p
	}
	for _, s := range strings.Split(p, "/") {
		if s == "" {
			return nil
		}
		if _, err := path.Match(s, ""); err != nil {
			return nil
		}
	}
	last := p[strings.LastIndex(p, "/")+1:]
	switch {
	case dir:
		return []string{p + "/**"}
	case withDir && !strings.ContainsAny(last, "*?"):
		return []string{p, p + "/**"}
	case withDir && last == "*":
		return []string{p}
	}
	return []string{p}
}
