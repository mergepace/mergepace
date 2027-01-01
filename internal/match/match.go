// Package match matches repository paths against glob patterns that may use
// "**" for any number of directories (e.g. "**/*.gen.ts", "migrations/**").
package match

import (
	"strings"
	"sync"
)

// DocsCode are the files under a docs folder that run code or are served as
// code, as patterns relative to that folder: what docs builds run (Sphinx,
// MkDocs hooks, VitePress, Docusaurus, Jekyll for GitHub Pages), scripts, pages
// and scripts a site publishes, and hidden files and folders (build
// settings, MkDocs settings, which can name hooks that run). Documents and
// pictures aren't here: they stay docs. The merge rules' default risky-files
// list has each as "**/docs/<pattern>" (DocsCodeAnywhere), and Find lists
// the same for every repository, whether or not it has a docs folder yet, so
// code under docs/ never counts as docs (#1653, #1858). Only add to it:
// removing a pattern loosens rules. It is an array so its length is a
// constant: found lists keep room for it (MaxFound).
var DocsCode = [...]string{
	"**/*.py", "**/*.js", "**/*.mjs", "**/*.cjs", "**/*.ts", "**/*.mts", "**/*.cts", "**/*.jsx", "**/*.tsx",
	"**/*.vue", "**/*.svelte", "**/*.astro", "**/*.mdx", "**/*.html", "**/*.htm", "**/*.sh", "**/*.rb",
	"**/*.php", "**/*.wasm", "**/_config.yml", "**/.*", "**/.*/**", "**/mkdocs.yml",
}

// DocsCodeAnywhere is DocsCode under any docs folder, at any depth:
// "**/docs/<pattern>" for each, in DocsCode's order.
func DocsCodeAnywhere() []string {
	out := make([]string, len(DocsCode))
	for i, p := range DocsCode {
		out[i] = "**/docs/" + p
	}
	return out
}

// IsDocsCode reports whether pattern is one of DocsCodeAnywhere, ignoring
// case.
func IsDocsCode(pattern string) bool {
	for _, p := range DocsCode {
		if strings.EqualFold(pattern, "**/docs/"+p) {
			return true
		}
	}
	return false
}

// Any reports whether p matches at least one pattern.
func Any(patterns []string, p string) bool {
	for _, pat := range patterns {
		if Glob(pat, p) {
			return true
		}
	}
	return false
}

// Glob reports whether p matches pattern. Segments are matched with
// path.Match, and a name in square brackets matches itself too (matchSeg);
// a "**" segment matches zero or more segments. Runs in
// time proportional to (pattern segments × path segments), whatever the
// pattern, so patterns from untrusted text can't stall it.
// For many paths, Compile the pattern once.
func Glob(pattern, p string) bool { return compiled(pattern).Match(p) }

// Glob is called with the same few patterns over and over (risky files,
// rule patterns, task Paths:), so each pattern is compiled once and kept:
// compiling on every call was about an eighth of what the server
// allocated (heap profile, 23 Nov 2026). A Matcher is never changed once
// made, so the kept ones are shared. Patterns can come from outside text,
// so what's kept is bounded: past globKeepMost patterns (or one longer
// than globKeepLongest bytes) the cache starts over, which costs only a
// compile.
const (
	globKeepMost    = 4096
	globKeepLongest = 512
)

var globKept struct {
	mu sync.RWMutex
	m  map[string]Matcher
}

// compiled is Compile(pattern), kept for the next call.
func compiled(pattern string) Matcher {
	if len(pattern) > globKeepLongest {
		return Compile(pattern)
	}
	globKept.mu.RLock()
	m, ok := globKept.m[pattern]
	globKept.mu.RUnlock()
	if ok {
		return m
	}
	m = Compile(pattern)
	globKept.mu.Lock()
	if globKept.m == nil || len(globKept.m) >= globKeepMost {
		globKept.m = make(map[string]Matcher, 64)
	}
	globKept.m[pattern] = m
	globKept.mu.Unlock()
	return m
}

// Within reports whether pattern can match dir itself or something inside
// it: "**/*.md" and "web/*/app.ts" both reach into "web/src".
func Within(pattern, dir string) bool { return glob(pattern, dir, true) }

func glob(pattern, p string, prefix bool) bool {
	pat := collapse(strings.Split(pattern, "/"))
	segs := strings.Split(p, "/")
	// memo[i][j]: 0 unknown, 1 match, 2 no match, for pat[i:] vs segs[j:].
	memo := make([][]uint8, len(pat)+1)
	for i := range memo {
		memo[i] = make([]uint8, len(segs)+1)
	}
	var m func(i, j int) bool
	m = func(i, j int) bool {
		if v := memo[i][j]; v != 0 {
			return v == 1
		}
		var ok bool
		switch {
		case prefix && j == len(segs):
			ok = true // the rest of the pattern can go on below dir
		case i == len(pat):
			ok = j == len(segs)
		case pat[i] == "**":
			ok = m(i+1, j) || (j < len(segs) && m(i, j+1))
		case j == len(segs):
			ok = false
		default:
			ok = matchSeg(pat[i], segs[j]) && m(i+1, j+1)
		}
		if ok {
			memo[i][j] = 1
		} else {
			memo[i][j] = 2
		}
		return ok
	}
	return m(0, 0)
}

// collapse turns runs of "**" into one; they mean the same thing.
func collapse(pat []string) []string {
	out := pat[:0:0]
	for _, s := range pat {
		if s == "**" && len(out) > 0 && out[len(out)-1] == "**" {
			continue
		}
		out = append(out, s)
	}
	return out
}
