package wording

import (
	"strings"
	"testing"
)

func TestPluralAndCount(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		n           int
		plural, cnt string
	}{
		{0, "tasks", "0 tasks"},
		{1, "task", "1 task"},
		{2, "tasks", "2 tasks"},
		{-1, "tasks", "-1 tasks"},
	} {
		if got := Plural(c.n, "task", "tasks"); got != c.plural {
			t.Errorf("Plural(%d) = %q, want %q", c.n, got, c.plural)
		}
		if got := Count(c.n, "task", "tasks"); got != c.cnt {
			t.Errorf("Count(%d) = %q, want %q", c.n, got, c.cnt)
		}
	}
}

func TestAndListAndMore(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		in   []string
		more int
		list string
		with string
	}{
		{nil, 0, "", ""},
		{[]string{"a"}, 0, "a", "a"},
		{[]string{"a", "b"}, 0, "a and b", "a and b"},
		{[]string{"a", "b", "c"}, 0, "a, b and c", "a, b and c"},
		{[]string{"a", "b"}, 3, "a and b", "a, b and 3 more"},
		{[]string{"a"}, 1, "a", "a and 1 more"},
	} {
		if got := AndList(c.in); got != c.list {
			t.Errorf("AndList(%q) = %q, want %q", c.in, got, c.list)
		}
		if got, want := OrList(c.in), strings.ReplaceAll(c.list, " and ", " or "); got != want {
			t.Errorf("OrList(%q) = %q, want %q", c.in, got, want)
		}
		if got := AndMore(c.in, c.more); got != c.with {
			t.Errorf("AndMore(%q, %d) = %q, want %q", c.in, c.more, got, c.with)
		}
	}
}

func TestClip(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		in   string
		n    int
		want string
	}{
		{"abc", 5, "abc"},
		{"abcdef", 3, "abc"},
		{"café", 4, "caf"}, // é is 2 bytes: never cut inside it
		{"café", 5, "café"},
		{"🚀🚀", 5, "🚀"},
		{"abc", 0, ""},
		{"abc", -1, ""},
	} {
		if got := Clip(c.in, c.n); got != c.want {
			t.Errorf("Clip(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}
}

func TestShorten(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		in   string
		n    int
		want string
	}{
		{"short", 40, "short"},
		{strings.Repeat("x", 40), 40, strings.Repeat("x", 40)},
		{strings.Repeat("x", 41), 40, strings.Repeat("x", 40) + "…"},
		{strings.Repeat("é", 41), 40, strings.Repeat("é", 40) + "…"},
	} {
		if got := Shorten(c.in, c.n); got != c.want {
			t.Errorf("Shorten(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}
}

func TestThousands(t *testing.T) {
	t.Parallel()
	for n, want := range map[int]string{
		0: "0", 999: "999", 1000: "1,000", 4600: "4,600", 1234567: "1,234,567",
		-999: "-999", -1000: "-1,000", -123456: "-123,456",
	} {
		if got := Thousands(n); got != want {
			t.Errorf("Thousands(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestShortSHA(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		in   string
		n    int
		want string
	}{
		{"0123456789abcdef", 7, "0123456"},
		{"0123456789abcdef", 12, "0123456789ab"},
		{"abc", 7, "abc"},
		{"", 7, ""},
	} {
		if got := ShortSHA(c.in, c.n); got != c.want {
			t.Errorf("ShortSHA(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}
}

// AtWord cuts at the end of a word and never inside a character.
func TestAtWord(t *testing.T) {
	t.Parallel()
	family := "👨\u200d👩\u200d👧"
	for _, c := range []struct {
		in   string
		most int
		want string
	}{
		{"short", 10, "short"},
		{"one  two\n three", 20, "one two three"},
		{"exactly ten", 11, "exactly ten"},
		{"move the files, then freeze", 16, "move the files…"},
		{"move the files, then freeze", 12, "move the…"},
		{"a " + strings.Repeat("x", 30), 10, "a xxxxxxx…"},
		{strings.Repeat("字", 12), 10, strings.Repeat("字", 9) + "…"},
		{strings.Repeat("e\u0301", 8), 8, strings.Repeat("e\u0301", 3) + "…"},
		{"aaaaaa" + family + "bbbb", 10, "aaaaaa…"},
	} {
		if got := AtWord(c.in, c.most); got != c.want {
			t.Errorf("%q in %d: %q, want %q", c.in, c.most, got, c.want)
		}
	}
}
