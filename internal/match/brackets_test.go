package match

import "testing"

// A name that holds square brackets matches itself (#1770), and a class of
// letters still matches what it did.
func TestBracketsMatchTheirOwnName(t *testing.T) {
	t.Parallel()
	matches := map[string][]string{ // what each pattern matches
		"app/[slug]/page.tsx":      {"app/[slug]/page.tsx", "app/s/page.tsx"}, // the second as before: a letter of the class
		"app/[slug]/**":            {"app/[slug]/page.tsx"},
		"app/[tenant]/ledger/**":   {"app/[tenant]/ledger/route.ts"},
		"app/[...rest]/*.ts":       {"app/[...rest]/a.ts"},
		"app/[[...slug]]/page.tsx": {"app/[[...slug]]/page.tsx"},
		"src/[user-id].astro":      {"src/[user-id].astro"},
		"src/[id]-[lang]*":         {"src/[id]-[lang].json"},
		"**/[slug]/*.tsx":          {"a/b/[slug]/x.tsx"},
		"db/[0-9]*.sql":            {"db/1_init.sql"},
		`app/\[slug\]/page.tsx`:    {"app/[slug]/page.tsx"},
	}
	not := map[string][]string{ // and what it doesn't
		"db/[0-9]*.sql":         {"db/a.sql"},
		"app/[slug]/page.tsx":   {"app/[id]/page.tsx"},
		`app/\[slug\]/page.tsx`: {"app/s/page.tsx"},
		"app/[slug/page.tsx":    {"app/[slug/page.tsx"}, // can't be read: never matches
	}
	for want, list := range map[bool]map[string][]string{true: matches, false: not} {
		for pattern, files := range list {
			for _, file := range files {
				if Glob(pattern, file) != want || glob(pattern, file, false) != want {
					t.Errorf("%q matches %q: %v, %v, want %v", pattern, file, Glob(pattern, file), glob(pattern, file, false), want)
				}
			}
		}
	}
	if !Within("app/[slug]/**", "app/[slug]/deep") {
		t.Error("app/[slug]/** doesn't reach into app/[slug]/deep")
	}
}

// CODEOWNERS reads brackets as plain letters.
func TestCodeownersFolderWithBrackets(t *testing.T) {
	t.Parallel()
	f := Find(Input{Tree: []string{"app/[tenant]/ledger/route.ts"}, Codeowners: "/app/[tenant]/ledger/ @acme/finance\n/app/[tenant] @acme/web\n"})
	var pats []string
	for _, e := range f.Risky {
		if e.From == "CODEOWNERS" {
			pats = append(pats, e.Pattern)
		}
	}
	for _, file := range []string{"app/[tenant]/ledger/route.ts", "app/[tenant]/page.tsx"} {
		if !Any(pats, file) {
			t.Errorf("%s has an owner and %q don't cover it", file, pats)
		}
	}
}

func TestWild(t *testing.T) {
	t.Parallel()
	for p, want := range map[string]bool{
		"app/[slug]/page.tsx": false, "app/[id].tsx": false, "app/[...rest]": false, "app/[[lang]]/x": false, "[user-id]": false, "[blog-slug]/a": false,
		"a/*.go": true, "a/?": true, "[0-9]": true, "[a-z]*": true, "[a-zA-Z0-9_]": true, "[^ab]": true, "dir/[ab].go": true, "[abc]": true, "[.]github/x": true, ".[gx]ithub/x": true, "[gi]thub/x": true,
		"app/[slug]/**": true, "app/[slug": true, "plain/file.go": false,
	} {
		if got := Wild(p); got != want {
			t.Errorf("Wild(%q) = %v, want %v", p, got, want)
		}
	}
}

// A source file in a folder with brackets has its test file beside it.
func TestTestFilesWithBrackets(t *testing.T) {
	t.Parallel()
	if got := TestFilesOf("app/[slug]/page.go"); len(got) != 1 || got[0] != "app/[slug]/page_test.go" {
		t.Errorf("TestFilesOf = %q", got)
	}
	if !IsTestFile("app/[slug]/page_test.go") {
		t.Error("app/[slug]/page_test.go isn't read as a test file")
	}
}
