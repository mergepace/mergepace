package operator

import (
	"slices"
	"testing"
)

func TestLeaks(t *testing.T) {
	t.Parallel()
	r := ReportText{
		ReportFacts: ReportFacts{Login: "bob", Owner: "acme", Names: []string{"acme/app", "#12", "ci / test"}},
		Case:        41,
		Words: []string{
			"The merge button stayed grey for an hour after every check passed on main.",
			"I expected it to merge.",
			"It happened again today with the second pull request I opened.",
		},
	}
	for _, c := range []struct {
		name, title, body string
		want              []string
	}{
		{"own words go", "Merge waits after checks pass", "The button stays grey once every check passed. Look at the merge decision.", nil},
		{"the login, any case", "Report from Bob", "", []string{"bob"}},
		{"a login inside a word isn't it", "bobcat", "the acmeish thing", nil},
		{"the owner", "", "In acme's workspace.", []string{"acme"}},
		{"names they sent", "", "Seen on acme/app in #12, and CI / Test failed.", []string{"acme", "acme/app", "#12", "ci / test"}},
		{"a longer number isn't the name", "", "See #123.", nil},
		{"the case's address", "", "See https://mp.example/admin/case/41 for more.", []string{"/admin/case/41"}},
		{"another case's address isn't it", "", "See /admin/case/410.", nil},
		{"7 words in a row are fine", "", "button stayed grey for an hour after", nil},
		{"8 words in a row are not", "", "Then: the merge button stayed grey for an hour, odd.", []string{"the merge button stayed grey for an hour"}},
		{"case and marks between words don't matter", "THE MERGE BUTTON, stayed grey -- for an HOUR!", "", []string{"THE MERGE BUTTON, stayed grey -- for an HOUR"}},
		{"the longest run, from a message", "", "again today with the second pull request I opened.", []string{"again today with the second pull request I opened"}},
		{"runs don't cross from one text to another", "", "I expected it to merge. It happened again today", nil},
	} {
		got := Leaks(c.title, c.body, r)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: Leaks = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestLeaksRunAcrossLongerStretch(t *testing.T) {
	t.Parallel()
	r := ReportText{Words: []string{"one two three four five six seven eight nine ten"}}
	got := Leaks("", "Zero one two three four five six seven eight nine ten eleven.", r)
	if want := []string{"one two three four five six seven eight nine ten"}; !slices.Equal(got, want) {
		t.Errorf("Leaks = %q, want %q", got, want)
	}
	if got := Leaks("", "one two three four five six seven nine", r); got != nil {
		t.Errorf("a gap breaks the run: Leaks = %q", got)
	}
}

func TestTaskWhy(t *testing.T) {
	t.Parallel()
	if n, ok := TaskOf(TaskWhy(17)); !ok || n != 17 {
		t.Errorf("TaskOf(TaskWhy(17)) = %d, %v", n, ok)
	}
	for _, why := range []string{"", "Mergepace task #", "Mergepace task #0", "Mergepace task #07", "Mergepace task #7 x", "Fixed"} {
		if n, ok := TaskOf(why); ok {
			t.Errorf("TaskOf(%q) = %d, want none", why, n)
		}
	}
}

func TestTaskLabels(t *testing.T) {
	t.Parallel()
	if got := TaskLabels(""); !slices.Equal(got, []string{"bug"}) {
		t.Errorf("no task label: %q", got)
	}
	if got := TaskLabels(" agent "); !slices.Equal(got, []string{"bug", "agent"}) {
		t.Errorf("with one: %q", got)
	}
}
