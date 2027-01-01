package events

import "testing"

// A task's Paths with square brackets cover the files of that name (#1770).
func TestCoversNamesWithBrackets(t *testing.T) {
	t.Parallel()
	for path, file := range map[string]string{
		"app/[slug]/**":       "app/[slug]/page.tsx",
		"app/[slug]":          "app/[slug]/page.tsx",
		"app/[slug]/page.tsx": "app/[slug]/page.tsx",
		"app/[slug]/*.tsx":    "app/[slug]/page.tsx",
	} {
		if !Covers([]string{path}, file) {
			t.Errorf("%s counts as outside Paths: %s", file, path)
		}
	}
	if Covers([]string{"app/[slug]/**"}, "app/[id]/page.tsx") {
		t.Error("app/[id]/page.tsx counts as inside Paths: app/[slug]/**")
	}
}
