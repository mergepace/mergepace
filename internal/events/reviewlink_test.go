package events

import (
	"strings"
	"testing"
)

func TestReviewLinkKeepsOnlyThatReview(t *testing.T) {
	t.Parallel()
	const repo, pr = "acme/app", 7
	good := "https://github.com/acme/app/pull/7#pullrequestreview-123"
	cases := []struct {
		name, raw, want string
	}{
		{"that review", good, good},
		{"empty", "", ""},
		{"http", "http://github.com/acme/app/pull/7#pullrequestreview-123", ""},
		{"javascript", "javascript:alert(1)", ""},
		{"account", "https://me@github.com/acme/app/pull/7#pullrequestreview-123", ""},
		{"query", "https://github.com/acme/app/pull/7?x=1#pullrequestreview-123", ""},
		{"other repository", "https://github.com/acme/other/pull/7#pullrequestreview-123", ""},
		{"other pull request", "https://github.com/acme/app/pull/8#pullrequestreview-123", ""},
		{"not a review anchor", "https://github.com/acme/app/pull/7#issuecomment-123", ""},
		{"no anchor", "https://github.com/acme/app/pull/7", ""},
		{"too long", good + strings.Repeat("1", LinkMax), ""},
	}
	for _, c := range cases {
		if got := ReviewLink(repo, pr, c.raw); got != c.want {
			t.Errorf("%s: ReviewLink(%q) = %q, want %q", c.name, c.raw, got, c.want)
		}
	}
}

func TestFirstLineSkipsBlankLines(t *testing.T) {
	t.Parallel()
	// Each pair is a body and the first line it must give.
	pairs := [][2]string{
		{"", ""},
		{"  \n\t\n", ""},
		{"Looks good\nmore", "Looks good"},
		{"\n  \nFix the tests\nx", "Fix the tests"},
	}
	for _, p := range pairs {
		if got := FirstLine(p[0]); got != p[1] {
			t.Errorf("FirstLine(%q) = %q, want %q", p[0], got, p[1])
		}
	}
}

func TestTitleLineIsOneShortLine(t *testing.T) {
	t.Parallel()
	if got := TitleLine("  a\n\tb  c "); got != "a b c" {
		t.Errorf("TitleLine joined = %q, want %q", got, "a b c")
	}
	long := TitleLine(strings.Repeat("é", TitleMax+10))
	if r := []rune(long); len(r) != TitleMax || !strings.HasSuffix(long, "…") {
		t.Errorf("TitleLine long = %d runes, want %d ending in …", len(r), TitleMax)
	}
}
