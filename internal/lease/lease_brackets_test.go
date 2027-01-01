package lease

import "testing"

// A name in square brackets is a folder's or a file's own name, so two tasks
// on two dynamic pages don't wait for each other (#1770). Claims that share a
// file still clash.
func TestOverlapReadsBracketNamesAsNames(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"app/blog/[slug]/page.tsx", "app/blog/[id]/edit.tsx", false},
		{"app/[slug]/**", "app/[lang]/**", false},
		{"app/[slug].tsx", "app/[lang].tsx", false},
		{"app/[slug]/*.tsx", "app/[lang]/*.tsx", false},
		{"app/[...rest]/page.tsx", "app/[[...slug]]/page.tsx", false},

		{"app/[slug]/page.tsx", "app/[slug]/page.tsx", true},
		{"app/[slug]", "app/[slug]/page.tsx", true},
		{"app/[slug]/**", "app/[slug]/page.tsx", true},
		{"app/**", "app/[slug]/page.tsx", true},
		{"app/*/page.tsx", "app/[slug]/page.tsx", true},
		{"app/[slug]/page.go", "app/[slug]/page_test.go", true},

		// Read as a class too, as the files a claim covers are.
		{"app/[slug]/page.tsx", "app/s/page.tsx", true},
		{"app/[slug]", "app/s/page.tsx", true},
		{"db/[0-9]*.sql", "db/1_init.sql", true},
		{"db/[0-9]*.sql", "db/[1-3]*.sql", true},
		{"db/[0-4]*.sql", "db/[5-9]*.sql", false},
		{"[.]github/**", ".github/workflows/ci.yml", true},
	} {
		if got := Overlap(c.a, c.b); got != c.want {
			t.Errorf("Overlap(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
		if got := Overlap(c.b, c.a); got != c.want {
			t.Errorf("Overlap(%q, %q) = %v, want %v", c.b, c.a, got, c.want)
		}
	}
}
