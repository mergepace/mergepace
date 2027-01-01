package githubhost_test

import (
	"testing"

	"github.com/mergepace/mergepace/internal/codehost/githubhost"
)

func TestFileAt(t *testing.T) {
	t.Parallel()
	for link, want := range map[string]string{
		"https://github.com/acme/handbook/blob/main/docs/rules.md":             "acme/handbook:docs/rules.md@main",
		" https://www.github.com/acme/handbook/blob/main/README.md?plain=1#L3": "acme/handbook:README.md@main",
		"https://github.com/acme/handbook/tree/HEAD/docs/":                     "acme/handbook:docs",
		"https://github.com/acme/handbook/blob/main/a%20b.md":                  "acme/handbook:a b.md@main",
		"https://github.com/acme/handbook":                                     "",
		"https://github.com/acme/handbook/tree/main":                           "",
		"https://github.com/acme/handbook/issues/3/a/b":                        "",
		"http://github.com/acme/handbook/blob/main/README.md":                  "",
		"https://github.com.example.com/acme/handbook/blob/main/README.md":     "",
		"https://git.example.com/acme/handbook/blob/main/README.md":            "",
		"acme/handbook:README.md":                                              "",
	} {
		if got, ok := githubhost.DefaultWeb.FileAt(link); got != want || ok != (want != "") {
			t.Errorf("FileAt(%q) = %q, %v, want %q", link, got, ok, want)
		}
	}
	if got, _ := githubhost.Web("https://git.example.com/hub").FileAt("https://git.example.com/hub/acme/app/blob/main/a.md"); got != "acme/app:a.md@main" {
		t.Errorf("an Enterprise server's file: %q", got)
	}
}
