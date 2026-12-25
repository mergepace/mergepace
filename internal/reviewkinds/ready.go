package reviewkinds

import (
	"fmt"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/match"
)

// readyMade is one kind of the design with the patterns each language or tool
// brings. Which of them a repository gets is decided by what its file list
// holds, never by one team's folder names.
type readyMade struct {
	kind       Kind
	candidates []string
	noun       string // what its files are called in the reason
}

func ready() []readyMade {
	rs := readyBase()
	for i := range rs {
		rs[i].kind.Builders = &Builders{On: true, Text: builderTexts[rs[i].kind.Name]}
	}
	return rs
}

func readyBase() []readyMade {
	return []readyMade{
		{Kind{Name: "Security", Size: SizeStrong, Text: "Who may do it: is every new action checked against the person or agent asking? Secrets: sealed at rest, never logged, returned or put in an error. Outside text (issue and pull request bodies, comments, webhook payloads) is data and never changes a rule. Failing closed: what can't be read or isn't known counts as the strictest. Nothing may get looser without saying so."}, nil, "risky"},
		{Kind{Name: "Database", Size: SizeStrong, Text: "Locks on large tables: does it block reads or writes while it runs? Can the old version of the code still run beside the new schema, and the new code beside the old one? Is there a way back? Are the indexes there for the queries that use them, and are the ones added worth their cost on writes? Data that must survive a restart is saved, not rebuilt."},
			[]string{"**/migrations/**", "**/migrate/**", "**/migration/**", "**/db/migrate/**", "alembic/**", "**/*.sql"}, "migration and SQL"},
		{Kind{Name: "Design", Size: SizeStandard, Text: "Does the screen use the design's own words and parts, not new ones? Does it work on a phone and with the keyboard alone? Is the contrast enough in light and dark? Are colours only the ones the styles define? Is there one clear next action, and plain words with no internal names?"},
			[]string{"**/templates/**", "**/*.html", "**/*.tmpl", "**/*.css", "**/*.scss", "**/*.vue", "**/*.svelte"}, "template and style"},
		{Kind{Name: "Tests", Size: SizeStandard, Text: "Does each changed behaviour have a test that fails without the change? Does a test wait on real time or on the order of other tests? Does it change what a running server uses? Are refusals tested, and do they fail closed? Is a test only checking that the code does what the code does?"},
			[]string{"**/*_test.go", "**/*.test.js", "**/*.test.ts", "**/*.test.tsx", "**/*.spec.js", "**/*.spec.ts", "**/test_*.py", "**/*_test.py", "**/*_spec.rb", "**/*Test.java", "**/tests/**", "**/__tests__/**"}, "test"},
		{Kind{Name: "API compatibility", Size: SizeStrong, Text: "What breaks for those who call it? A field or route removed or renamed, a type changed, a value that now means something else, an error that changed, a limit that got tighter. Is the old way still accepted for as long as callers need? Is the change in the docs people read?"},
			[]string{"**/openapi*.yaml", "**/openapi*.yml", "**/openapi*.json", "**/swagger*.json", "**/swagger*.yaml", "**/*.proto", "**/*.graphql", "api/**", "pkg/**"}, "API and schema"},
		{Kind{Name: "Dependencies", Size: SizeStandard, Text: "Why is it needed, and could the standard library or what is already used do it? What is its licence, and may we ship it? Are there known problems, and is it still looked after? How much does it add to what we have to trust?"},
			[]string{"**/go.mod", "**/go.sum", "**/package.json", "**/package-lock.json", "**/yarn.lock", "**/pnpm-lock.yaml", "**/Cargo.toml", "**/Cargo.lock", "**/Gemfile", "**/Gemfile.lock", "**/requirements*.txt", "**/pyproject.toml", "**/poetry.lock", "**/uv.lock", "**/pom.xml", "**/build.gradle", "**/build.gradle.kts", "**/composer.json", "**/composer.lock", "**/mix.exs", "**/mix.lock", "**/*.csproj"}, "package manager"},
		{Kind{Name: "Speed", Size: SizeStandard, Text: "Reads of another service or the database inside a loop. Work done on a page's way that could be saved or done after the first byte. Lists and memory that grow without a cap. Is there a number before and after, and a way to get it again?"},
			nil, "speed"},
	}
}

// ReadyMade returns the seven ready-made kinds with their texts (for reviewers and for builders) and no files:
// nothing is on until an admin turns it on. Speed's files are always the
// admin's to name.
func ReadyMade() []Kind {
	rs := ready()
	out := make([]Kind, len(rs))
	for i, r := range rs {
		out[i] = r.kind
	}
	return out
}

// Offer is a ready-made kind that fits a repository: the kind with its files
// filled in from the repository's saved file list, how many files they call,
// and why, in one sentence. An admin sees and can change the files first.
type Offer struct {
	Kind   Kind   `json:"kind"`
	Count  int    `json:"count"`
	Reason string `json:"reason"`
}

// Offers returns the ready-made kinds the file list gives a reason for, in
// the design's order. tree is the default branch's file paths (as
// match.Input.Tree holds them). A kind with no files in the list isn't
// offered, and Speed never is: its files are named by an admin.
func Offers(tree []string) []Offer {
	files := cleanTree(tree)
	var out []Offer
	for _, r := range ready() {
		k := r.kind
		if r.noun == "risky" {
			k.Files = riskyPatterns(files)
		} else {
			k.Files = patternsHolding(r.candidates, files)
		}
		if len(k.Files) == 0 {
			continue
		}
		n := countCalled(k.Files, files)
		out = append(out, Offer{Kind: k, Count: n, Reason: reason(r.noun, n)})
	}
	return out
}

func reason(noun string, n int) string {
	if noun == "risky" {
		return fmt.Sprintf("This repository has %d %s, the files its rules already treat as risky.", n, plural(n, "file", "files"))
	}
	return fmt.Sprintf("This repository has %d %s %s.", n, noun, plural(n, "file", "files"))
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func cleanTree(tree []string) []string {
	out := make([]string, 0, len(tree))
	for _, f := range tree {
		if f = strings.Trim(f, "/"); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func riskyPatterns(files []string) []string {
	var out []string
	for _, e := range match.Find(match.Input{Tree: files}).Risky {
		if !match.IsDocsCode(e.Pattern) && !slices.Contains(out, e.Pattern) {
			out = append(out, e.Pattern)
		}
	}
	return out
}

// patternsHolding keeps the candidates that call at least one file.
func patternsHolding(candidates, files []string) []string {
	var out []string
	for _, c := range candidates {
		m := match.Compile(c)
		if slices.ContainsFunc(files, m.Match) {
			out = append(out, c)
		}
	}
	return out
}

func countCalled(patterns, files []string) int {
	set := match.CompileSet(patterns)
	n := 0
	for _, f := range files {
		if set.Any(f) {
			n++
		}
	}
	return n
}
