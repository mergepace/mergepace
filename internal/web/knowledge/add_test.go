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
		".github/CONTRIBUTING.md":          {MeantFile, ".github/CONTRIBUTING.md"},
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
