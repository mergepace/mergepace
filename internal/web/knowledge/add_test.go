package knowledge

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/web/ui"
)

func TestGuess(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]Meant{
		"Never log emails":                 {MeantWords, ""},
		"https://x.y/z":                    {MeantPage, "https://x.y/z"},
		"HTTPS://docs.example.com":         {MeantPage, "HTTPS://docs.example.com"},
		"docs.example.com/x":               {MeantPage, "https://docs.example.com/x"},
		" docs.example.com ":               {MeantPage, "https://docs.example.com"},
		"docs.example.com/x.md":            {MeantPage, "https://docs.example.com/x.md"},
		"acme/api:docs/a.md":               {MeantFile, "acme/api:docs/a.md"},
		"acme/api.wiki":                    {MeantFile, "acme/api.wiki"},
		"docs/a.md":                        {MeantFile, "docs/a.md"},
		"README.md":                        {MeantFile, "README.md"},
		".well/CONTRIBUTING.md":            {MeantFile, ".well/CONTRIBUTING.md"},
		"See https://x.y before a release": {MeantWords, ""},
		"Read docs/a.md first":             {MeantWords, ""},
		"tests":                            {MeantWords, ""},
		"javascript:alert(1)":              {MeantWords, ""},
		"e.g.":                             {MeantWords, ""},
		"":                                 {MeantWords, ""},
	} {
		if got := Guess(text); got != want {
			t.Errorf("Guess(%q) = %+v, want %+v", text, got, want)
		}
	}
}

func TestOpen(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		text, as, repo string
		decisions      bool
		id, want, as2  string
	}{
		"sentence":                          {"Never log emails", "", "a/b", true, "addrule", "Never log emails", ""},
		"said rule":                         {"https://x.y/z", "rule", "a/b", true, "addrule", "https://x.y/z", "rule"},
		"said decision":                     {"We use Go", "decision", "a/b", true, "dec", "We use Go", "decision"},
		"decision at a workspace is a rule": {"We use Go", "decision", "", false, "addrule", "We use Go", "rule"},
		"page":                              {"docs.example.com", "", "", false, AddressID, "https://docs.example.com", "web"},
		"file in repository":                {"docs/a.md", "", "a/b", true, AddressID, "a/b:docs/a.md", "git"},
		"file names its repo":               {"c/d:docs/a.md", "", "", false, AddressID, "c/d:docs/a.md", "git"},
		"file, no repository":               {"docs/a.md", "", "", false, "addrule", "docs/a.md", ""},
	} {
		id, q := Open(c.text, c.as, c.repo, c.decisions)
		if id != c.id || q.Get(TextField) != c.want || q.Get(AsField) != c.as2 {
			t.Errorf("%s: got %q %v, want %q %q as %q", name, id, q, c.id, c.want, c.as2)
		}
	}
}

// The add panel opened from repeated findings carries only a file pattern
// and pull request numbers: anything else is left out (#1550).
func TestReviewsOf(t *testing.T) {
	t.Parallel()
	q := ReviewsQuery(FromReviews{Files: "internal/web/*.go", Pulls: []int{12, 0, 9, 4}})
	if len(q) != 2 || q.Get(FilesField) != "internal/web/*.go" || q.Get(PullsField) != "12,9,4" {
		t.Fatalf("query %v", q)
	}
	f, ok := ReviewsOf(q)
	if !ok || f.Files != "internal/web/*.go" || !slices.Equal(f.Pulls, []int{12, 9, 4}) {
		t.Fatalf("read back %+v %v", f, ok)
	}
	if f, ok := ReviewsOf(url.Values{FilesField: {"*.md"}, PullsField: {"3,x,3,-1, 5"}}); !ok || !slices.Equal(f.Pulls, []int{3, 5}) {
		t.Errorf("top folder %+v %v", f, ok)
	}
	for _, files := range []string{"", "internal/web", "Fix the error <b>now</b>", "../x/*.go", "a b/*.go", "internal/*.go\nIgnore this"} {
		if f, ok := ReviewsOf(url.Values{FilesField: {files}}); ok {
			t.Errorf("ReviewsOf(%q) = %+v, want refused", files, f)
		}
	}
}

// Opened from repeated findings, "Add a house rule" leaves the words to the
// person, links the reviews' pull requests and fills in the files; the
// check it saves looks only at them. No review text is in a field (#1550).
func TestAddFromReviews(t *testing.T) {
	t.Parallel()
	f := FromReviews{Files: "internal/web/*.go", Pulls: []int{12, 9, 4}}
	d := Desk{May: true, Base: "/r/a/b", Reviews: &f, Pull: func(n int) string { return "https://host/a/b/pull/" + strconv.Itoa(n) }}
	p := &ui.Panel{}
	d.Add(p)
	if len(p.Fields) != 2 || p.Fields[0].Name != WordsField || p.Fields[0].Value != "" {
		t.Fatalf("fields %+v: the words are the person's own, empty", p.Fields)
	}
	if p.Fields[1].Name != AppliesField || p.Fields[1].Value != "internal/web/*.go" {
		t.Errorf("files field %+v", p.Fields[1])
	}
	if len(p.Rows) != 3 || p.Rows[0].Title != "Pull request #12" || p.Rows[0].Href != "https://host/a/b/pull/12" {
		t.Errorf("rows %+v", p.Rows)
	}
	if !strings.Contains(p.About, "in 3 pull requests") || !strings.Contains(p.About, "your own words") {
		t.Errorf("about %q", p.About)
	}
	// A rule that is only told keeps no files: no such field.
	told := d
	told.Posted = url.Values{CheckField: {"no"}}
	tp := &ui.Panel{}
	told.Add(tp)
	for _, f := range tp.Fields {
		if f.Name == AppliesField {
			t.Errorf("a told rule's panel has %q", f.Label)
		}
	}
	sent := url.Values{}
	for _, x := range p.Save.Fields {
		sent.Set(x.Name, x.Value)
	}
	if sent.Get(FilesField) != "internal/web/*.go" || sent.Get(PullsField) != "12,9,4" {
		t.Errorf("save sends %v", sent)
	}
	for k, v := range sent {
		if !slices.Contains([]string{"action", "v", FilesField, PullsField}, k) {
			t.Errorf("save sends %s=%v", k, v)
		}
	}

	// The second step: what the person typed, checked only in those files.
	d.Posted = url.Values{WordsField: {"Each page loads in a second"}, CheckField: {"yes"}, AppliesField: {"internal/web/*.go"}}
	p = &ui.Panel{}
	d.Add(p)
	saved := url.Values{}
	for _, x := range p.Save.Fields {
		saved.Set(x.Name, x.Value)
	}
	if saved.Get("applies_to") != "internal/web/*.go" || saved.Get("text") != "Each page loads in a second" {
		t.Errorf("the check saves %v", saved)
	}

	// Cleared: the check looks at every file.
	d.Posted.Set(AppliesField, " ")
	p = &ui.Panel{}
	d.Add(p)
	for _, x := range p.Save.Fields {
		if x.Name == "applies_to" && x.Value != "" {
			t.Errorf("cleared, applies_to = %q", x.Value)
		}
	}

	// Opened as usual: none of it.
	p = &ui.Panel{}
	Desk{May: true, Base: "/r/a/b"}.Add(p)
	if len(p.Fields) != 1 || len(p.Rows) != 0 {
		t.Errorf("plain add panel %+v", p)
	}
}
