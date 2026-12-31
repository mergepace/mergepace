package knowledge

import "testing"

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
